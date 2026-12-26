// Package wallet holds the user's VYRN keys: one secret seed from which every
// receive address's Ed25519 key is derived (Vyrion chain addresses, "V..." on
// mainnet, "t..." on testnet), an address book, labels, optional passphrase
// encryption (PBKDF2-SHA256 + AES-256-GCM) and message signing. The seed's
// root key also gives an identity used by the agents preview.
package wallet

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/safefile"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

const (
	FileName      = "wallet.dat"
	kdfIterations = 210_000
	msgPrefix     = "Vyrion Signed Message:\n"
	maxLabel      = 100
)

var (
	ErrLocked       = errors.New("wallet is locked: unlock it with your passphrase first")
	ErrWrongPass    = errors.New("the passphrase entered was incorrect")
	ErrNotEncrypted = errors.New("wallet is not encrypted")
	ErrAlreadyCrypt = errors.New("wallet is already encrypted")
	ErrNotMine      = errors.New("address does not belong to this wallet")
)

type AddressEntry struct {
	Index   uint32 `json:"index"`
	Label   string `json:"label"`
	Created int64  `json:"created"`
	Pub     string `json:"pub,omitempty"` // child public key (hex), so addresses work while locked
	// PQ is the SLH-DSA public key (hex) of this address's quantum-ready twin
	// (blockchain/hybrid.go), derived from the child key's seed on demand.
	PQ string `json:"pq,omitempty"`
}

type BookEntry struct {
	Address string `json:"address"`
	Label   string `json:"label"`
}

type fileFormat struct {
	Version   int               `json:"version"`
	Pub       string            `json:"pub"`
	Encrypted bool              `json:"encrypted"`
	Seed      string            `json:"seed,omitempty"` // hex, only when not encrypted
	Salt      string            `json:"salt,omitempty"`
	Nonce     string            `json:"nonce,omitempty"`
	Cipher    string            `json:"cipher,omitempty"`
	Iter      int               `json:"iter,omitempty"`
	Addresses []AddressEntry    `json:"addresses"`
	Book      []BookEntry       `json:"address_book"`
	TxLabels  map[string]string `json:"tx_labels"`
	Created   int64             `json:"created"`
	// DualSign: sign spends from quantum-ready addresses with both keys
	// (Ed25519 + SLH-DSA) once the chain accepts it (quantum stage 2).
	DualSign bool `json:"dual_sign,omitempty"`
	// SecretNext: the next hash lock secret index (secrets are derived from
	// the seed, so a backup of the seed recovers every one; see LockSecret).
	SecretNext uint32 `json:"secret_next,omitempty"`
}

type Wallet struct {
	mu          sync.Mutex
	secretMu    sync.Mutex // NewLockSecret: one index allocation at a time
	path        string
	f           fileFormat
	pub         ed25519.PublicKey
	seed        []byte // nil while locked
	unlockUntil time.Time
	// Recovered names the copy loaded when wallet.dat itself was damaged.
	Recovered string
	Now       func() time.Time
	version   byte // chain address version (network)
}

// Open loads datadir/wallet.dat, creating a new unencrypted wallet if absent.
func Open(dataDir string) (*Wallet, bool, error) {
	return openPath(filepath.Join(dataDir, FileName), true)
}

// OpenFile loads an existing wallet file at path (any name, e.g. a copy
// called hive-wallet.dat). It never creates one.
func OpenFile(path string) (*Wallet, error) {
	w, _, err := openPath(path, false)
	return w, err
}

// Path is the wallet file.
func (w *Wallet) Path() string { return w.path }

func openPath(path string, create bool) (*Wallet, bool, error) {
	w := &Wallet{path: path, Now: time.Now}
	b, from, err := safefile.Read(w.path, func(b []byte) error {
		var f fileFormat
		if err := json.Unmarshal(b, &f); err != nil {
			return err
		}
		if len(f.Pub) != 2*ed25519.PublicKeySize {
			return errors.New("no public key")
		}
		return nil
	})
	if errors.Is(err, safefile.ErrNotExist) && !create {
		return nil, false, fmt.Errorf("no wallet file at %s", path)
	}
	if errors.Is(err, safefile.ErrNotExist) {
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, false, err
		}
		w.seed = seed
		w.pub = ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
		w.f = fileFormat{Version: 1, Pub: hex.EncodeToString(w.pub), Seed: hex.EncodeToString(seed),
			Addresses: []AddressEntry{{Index: 0, Label: "Default", Created: time.Now().Unix()}},
			TxLabels:  map[string]string{}, Created: time.Now().Unix()}
		w.fillPubs()
		return w, true, w.save()
	}
	if err != nil {
		// Never create a new wallet over a damaged one: stop and say where it is.
		return nil, false, fmt.Errorf("%w. Your wallet file is damaged and no intact copy was found next to it; "+
			"do NOT delete it. Restore wallet.dat from your backup (Settings → Back up wallet) into %s", err, filepath.Dir(w.path))
	}
	if err := json.Unmarshal(b, &w.f); err != nil {
		return nil, false, fmt.Errorf("%s is corrupt: %w", from, err)
	}
	if from != w.path {
		w.Recovered = from
		_ = w.save() // put the good copy back in place
	}
	pub, err := hex.DecodeString(w.f.Pub)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, false, fmt.Errorf("%s: bad public key", w.path)
	}
	w.pub = pub
	if w.f.TxLabels == nil {
		w.f.TxLabels = map[string]string{}
	}
	if !w.f.Encrypted {
		seed, err := hex.DecodeString(w.f.Seed)
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, false, fmt.Errorf("%s: bad key", w.path)
		}
		w.seed = seed
		if w.fillPubs() {
			_ = w.save()
		}
	}
	return w, false, nil
}

func (w *Wallet) save() error {
	b, _ := json.MarshalIndent(w.f, "", "  ")
	return safefile.Write(w.path, b, 0o600)
}

// ---- key state ------------------------------------------------------------

func (w *Wallet) lockedLocked() bool {
	if w.f.Encrypted && w.seed != nil && !w.unlockUntil.IsZero() && w.Now().After(w.unlockUntil) {
		w.seed = nil // auto-relock
	}
	return w.seed == nil
}

func (w *Wallet) Principal() []byte { return SelfAuthenticating(w.pub) }

func (w *Wallet) PrincipalText() string { return PrincipalText(w.Principal()) }

func (w *Wallet) PublicKey() ed25519.PublicKey { return w.pub }

// Signer returns the private key (only while unlocked).
func (w *Wallet) Signer() (ed25519.PrivateKey, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return nil, ErrLocked
	}
	return ed25519.NewKeyFromSeed(w.seed), nil
}

type Info struct {
	Principal   string `json:"principal"`
	Encrypted   bool   `json:"encrypted"`
	Locked      bool   `json:"locked"`
	UnlockedFor int64  `json:"unlocked_until"`
	Addresses   int    `json:"addresses"`
	BookEntries int    `json:"address_book_entries"`
	Created     int64  `json:"created"`
}

func (w *Wallet) Info() Info {
	w.mu.Lock()
	defer w.mu.Unlock()
	locked := w.lockedLocked()
	var until int64
	if !locked && w.f.Encrypted {
		until = w.unlockUntil.Unix()
	}
	return Info{Principal: w.PrincipalText(), Encrypted: w.f.Encrypted, Locked: locked, UnlockedFor: until,
		Addresses: len(w.f.Addresses), BookEntries: len(w.f.Book), Created: w.f.Created}
}

// ---- encryption -----------------------------------------------------------

func pbkdf2(pass, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, pass)
	var out []byte
	for block := 1; len(out) < keyLen; block++ {
		prf.Reset()
		prf.Write(salt)
		prf.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := prf.Sum(nil)
		t := append([]byte{}, u...)
		for i := 1; i < iter; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func gcmFor(pass string, salt []byte, iter int) (cipher.AEAD, error) {
	key := pbkdf2([]byte(pass), salt, iter, 32)
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func (w *Wallet) seal(pass string, seed []byte) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	g, err := gcmFor(pass, salt, kdfIterations)
	if err != nil {
		return err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	w.f.Encrypted = true
	w.f.Seed = ""
	w.f.Salt = hex.EncodeToString(salt)
	w.f.Nonce = hex.EncodeToString(nonce)
	w.f.Iter = kdfIterations
	w.f.Cipher = hex.EncodeToString(g.Seal(nil, nonce, seed, []byte(w.f.Pub)))
	return nil
}

func (w *Wallet) open(pass string) ([]byte, error) {
	salt, _ := hex.DecodeString(w.f.Salt)
	nonce, _ := hex.DecodeString(w.f.Nonce)
	ct, _ := hex.DecodeString(w.f.Cipher)
	g, err := gcmFor(pass, salt, w.f.Iter)
	if err != nil {
		return nil, err
	}
	seed, err := g.Open(nil, nonce, ct, []byte(w.f.Pub))
	if err != nil {
		return nil, ErrWrongPass
	}
	return seed, nil
}

func checkPass(p string) error {
	if len(p) < 8 {
		return errors.New("passphrase must be at least 8 characters")
	}
	return nil
}

// Encrypt protects the key with a passphrase and locks the wallet.
func (w *Wallet) Encrypt(pass string) error {
	if err := checkPass(pass); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f.Encrypted {
		return ErrAlreadyCrypt
	}
	if err := w.seal(pass, w.seed); err != nil {
		return err
	}
	w.seed = nil
	return w.save()
}

// Unlock decrypts the key in memory for `secs` seconds (max 1 day).
func (w *Wallet) Unlock(pass string, secs int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.f.Encrypted {
		return ErrNotEncrypted
	}
	if secs <= 0 || secs > 86400 {
		return errors.New("timeout must be 1..86400 seconds")
	}
	seed, err := w.open(pass)
	if err != nil {
		return err
	}
	w.seed = seed
	w.unlockUntil = w.Now().Add(time.Duration(secs) * time.Second)
	if w.fillPubs() {
		_ = w.save()
	}
	return nil
}

func (w *Wallet) Lock() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.f.Encrypted {
		return ErrNotEncrypted
	}
	w.seed = nil
	return nil
}

func (w *Wallet) ChangePassphrase(old, nw string) error {
	if err := checkPass(nw); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.f.Encrypted {
		return ErrNotEncrypted
	}
	seed, err := w.open(old)
	if err != nil {
		return err
	}
	if err := w.seal(nw, seed); err != nil {
		return err
	}
	return w.save()
}

// Addresses, the address book and message signing live in addresses.go.

func (w *Wallet) SetTxLabel(txid, label string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if label = cleanLabel(label); label == "" {
		delete(w.f.TxLabels, txid)
	} else {
		w.f.TxLabels[txid] = label
	}
	return w.save()
}

func (w *Wallet) TxLabel(txid string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.TxLabels[txid]
}

// ---- messages, backup --------------------------------------------------------

// Backup copies wallet.dat (encrypted if the wallet is encrypted).
func (w *Wallet) Backup(dest string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if fi, err := os.Stat(dest); err == nil && fi.IsDir() {
		dest = filepath.Join(dest, fmt.Sprintf("vyrion-wallet-backup-%s.dat", w.Now().UTC().Format("20060102-150405")))
	}
	b, _ := json.MarshalIndent(w.f, "", "  ")
	return os.WriteFile(dest, b, 0o600)
}

// BackupBytes returns the wallet file contents (for the UI's download button).
func (w *Wallet) BackupBytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, _ := json.MarshalIndent(w.f, "", "  ")
	return b
}

// Seed returns the hex secret key (unlocked only) for paper backups.
func (w *Wallet) Seed() (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return "", ErrLocked
	}
	return hex.EncodeToString(w.seed), nil
}

// ---- hash lock secrets -------------------------------------------------------

// LockSecret derives hash lock secret #i from the wallet seed: HMAC-SHA256 of
// the seed with a fixed tag and i. Nothing needs saving to keep it: the seed
// (the wallet backup) recovers it. Returns the secret and its SHA-256 hash.
func (w *Wallet) LockSecret(i uint32) (secret, hash [32]byte, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return secret, hash, ErrLocked
	}
	m := hmac.New(sha256.New, w.seed)
	m.Write([]byte("vyrion hash lock secret v1"))
	m.Write([]byte{byte(i >> 24), byte(i >> 16), byte(i >> 8), byte(i)})
	copy(secret[:], m.Sum(nil))
	hash = sha256.Sum256(secret[:])
	return secret, hash, nil
}

// NewLockSecret returns the next unused secret index and its secret, and
// saves the counter. used reports a hash already seen (on chain), so an index
// is never handed out twice even if the counter was lost.
func (w *Wallet) NewLockSecret(used func(hash [32]byte) bool) (idx uint32, secret, hash [32]byte, err error) {
	w.secretMu.Lock() // held until the counter is saved, so two callers never get one index
	defer w.secretMu.Unlock()
	w.mu.Lock()
	i := w.f.SecretNext
	w.mu.Unlock()
	for tries := 0; ; tries++ {
		if tries > 10_000 {
			return 0, secret, hash, errors.New("no unused secret index found")
		}
		secret, hash, err = w.LockSecret(i)
		if err != nil {
			return 0, secret, hash, err
		}
		if used == nil || !used(hash) {
			break
		}
		i++
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if i+1 > w.f.SecretNext {
		w.f.SecretNext = i + 1
	}
	return i, secret, hash, w.save()
}

// FindLockSecret looks for the wallet secret whose hash is h (indexes up to
// the counter plus a margin, for a counter lost with an old wallet file).
func (w *Wallet) FindLockSecret(h [32]byte) (idx uint32, secret [32]byte, ok bool, err error) {
	w.mu.Lock()
	n := w.f.SecretNext + 1000
	w.mu.Unlock()
	for i := uint32(0); i < n; i++ {
		s, hh, err := w.LockSecret(i)
		if err != nil {
			return 0, s, false, err
		}
		if hh == h {
			return i, s, true, nil
		}
	}
	return 0, secret, false, nil
}

// DogeKey is the wallet's Dogecoin key #i (atomic swaps), derived from the
// seed so the wallet backup recovers it too. Needs the wallet unlocked.
func (w *Wallet) DogeKey(i uint32) (altcoin.Key, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return altcoin.Key{}, ErrLocked
	}
	return altcoin.KeyFromSeed(w.seed, i)
}

// AltKey is the wallet's key #i for another swap coin (its Chain.KeyTag),
// derived from the seed like DogeKey. Needs the wallet unlocked.
func (w *Wallet) AltKey(tag string, i uint32) (altcoin.Key, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return altcoin.Key{}, ErrLocked
	}
	return altcoin.KeyFromSeedTag(w.seed, tag, i)
}
