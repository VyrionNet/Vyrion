package wallet

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// DefaultVersion is the testnet/regtest address version ("t...").
const DefaultVersion = 127

type Address struct {
	Index   uint32 `json:"index"`
	Address string `json:"address"`
	// Quantum is the quantum-ready twin of Address: same key, plus an SLH-DSA
	// key committed in the address (spendable from Params.HybridHeight).
	// Empty until derived (QuantumAddress; needs the wallet unlocked once).
	Quantum string `json:"quantum_address,omitempty"`
	Label   string `json:"label"`
	Created int64  `json:"created"`
}

// SetNetwork selects the chain address version (blockchain.Params.AddrVersion).
func (w *Wallet) SetNetwork(version byte) {
	w.mu.Lock()
	w.version = version
	w.mu.Unlock()
}

func (w *Wallet) ver() byte {
	if w.version == 0 {
		return DefaultVersion
	}
	return w.version
}

// AccountFor is the agents-preview account (Internet Computer format).
func (w *Wallet) AccountFor(i uint32) Account {
	return Account{Owner: w.Principal(), Subaccount: SubaccountFor(i)}
}

// fillPubs derives missing child public keys (needs the seed). Caller holds mu
// or owns w exclusively. Reports whether anything changed.
func (w *Wallet) fillPubs() bool {
	if w.seed == nil {
		return false
	}
	changed := false
	for i, e := range w.f.Addresses {
		if e.Pub == "" {
			w.f.Addresses[i].Pub = hex.EncodeToString(blockchain.ChildKey(w.seed, e.Index).Public)
			changed = true
		}
		// The default address's quantum-ready twin is always available (one
		// SLH-DSA key generation, ~40 ms); others are derived when asked for.
		if e.Index == 0 && e.PQ == "" && w.derivePQLocked(i) == nil {
			changed = true
		}
	}
	return changed
}

// derivePQLocked derives entry i's SLH-DSA public key (needs the seed).
func (w *Wallet) derivePQLocked(i int) error {
	if w.seed == nil {
		return ErrLocked
	}
	k := blockchain.ChildKey(w.seed, w.f.Addresses[i].Index)
	pub, _, err := blockchain.SLHKeyFromEdSeed(k.Private.Seed())
	if err != nil {
		return err
	}
	w.f.Addresses[i].PQ = hex.EncodeToString(pub)
	return nil
}

// qhash is the quantum-ready twin's address hash (if its key is known).
func (e AddressEntry) qhash() (blockchain.AddrHash, bool) {
	pub, err := hex.DecodeString(e.Pub)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return blockchain.AddrHash{}, false
	}
	pq, err := hex.DecodeString(e.PQ)
	if err != nil || len(pq) != blockchain.SLHPubSize {
		return blockchain.AddrHash{}, false
	}
	return blockchain.HashPub(blockchain.HybridPub(pub, pq)), true
}

func (w *Wallet) entryQAddr(e AddressEntry) string {
	h, ok := e.qhash()
	if !ok {
		return ""
	}
	return blockchain.EncodeAddress(h, w.ver())
}

// QuantumAddress returns (deriving and saving it if needed) the
// quantum-ready twin of receive address #index. Deriving needs the seed, so
// an encrypted wallet must be unlocked the first time.
func (w *Wallet) QuantumAddress(index uint32) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, e := range w.f.Addresses {
		if e.Index != index {
			continue
		}
		if s := w.entryQAddr(e); s != "" {
			return s, nil
		}
		if w.lockedLocked() {
			return "", ErrLocked
		}
		if err := w.derivePQLocked(i); err != nil {
			return "", err
		}
		if err := w.save(); err != nil {
			return "", err
		}
		return w.entryQAddr(w.f.Addresses[i]), nil
	}
	return "", ErrNotMine
}

// PlainHashes is Hashes without the quantum-ready twins: the regular
// (Ed25519-only) addresses. AI-agent payments and signed agent requests use
// these (their protocols identify a payer by a 32-byte key).
func (w *Wallet) PlainHashes() map[blockchain.AddrHash]uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[blockchain.AddrHash]uint32{}
	for _, a := range w.f.Addresses {
		if h, ok := a.hash(); ok {
			out[h] = a.Index
		}
	}
	return out
}

// DefaultQuantumAddress is the quantum-ready twin of address #0 ("" until derived).
func (w *Wallet) DefaultQuantumAddress() string {
	for _, a := range w.Addresses() {
		if a.Index == 0 {
			return a.Quantum
		}
	}
	return ""
}

// QuantumHashes is the set of our quantum-ready address hashes.
func (w *Wallet) QuantumHashes() map[blockchain.AddrHash]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[blockchain.AddrHash]bool{}
	for _, e := range w.f.Addresses {
		if q, ok := e.qhash(); ok {
			out[q] = true
		}
	}
	return out
}

// IsQuantum reports whether h is one of our quantum-ready addresses.
func (w *Wallet) IsQuantum(h blockchain.AddrHash) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.f.Addresses {
		if q, ok := e.qhash(); ok && q == h {
			return true
		}
	}
	return false
}

func (e AddressEntry) hash() (blockchain.AddrHash, bool) {
	pub, err := hex.DecodeString(e.Pub)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return blockchain.AddrHash{}, false
	}
	return blockchain.HashPub(pub), true
}

func (w *Wallet) entryAddr(e AddressEntry) string {
	h, ok := e.hash()
	if !ok {
		return ""
	}
	return blockchain.EncodeAddress(h, w.ver())
}

func cleanLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxLabel {
		s = s[:maxLabel]
	}
	return s
}

// ParseAddress checks a chain address for this wallet's network.
func (w *Wallet) ParseAddress(s string) (blockchain.AddrHash, error) {
	return blockchain.DecodeAddress(strings.TrimSpace(s), w.ver())
}

// NewAddress derives the next receive address (needs the wallet unlocked if encrypted).
func (w *Wallet) NewAddress(label string) (Address, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return Address{}, ErrLocked
	}
	var next uint32
	for _, a := range w.f.Addresses {
		if a.Index >= next {
			next = a.Index + 1
		}
	}
	e := AddressEntry{Index: next, Label: cleanLabel(label), Created: w.Now().Unix(),
		Pub: hex.EncodeToString(blockchain.ChildKey(w.seed, next).Public)}
	w.f.Addresses = append(w.f.Addresses, e)
	if err := w.save(); err != nil {
		return Address{}, err
	}
	return Address{Index: e.Index, Address: w.entryAddr(e), Label: e.Label, Created: e.Created}, nil
}

// Addresses lists receive addresses (ones whose key isn't derived yet are skipped).
func (w *Wallet) Addresses() []Address {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]Address, 0, len(w.f.Addresses))
	for _, a := range w.f.Addresses {
		if s := w.entryAddr(a); s != "" {
			out = append(out, Address{Index: a.Index, Address: s, Quantum: w.entryQAddr(a), Label: a.Label, Created: a.Created})
		}
	}
	return out
}

// Hashes returns every wallet address hash with its key index, including
// the quantum-ready twins that have been derived.
func (w *Wallet) Hashes() map[blockchain.AddrHash]uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[blockchain.AddrHash]uint32{}
	for _, a := range w.f.Addresses {
		if h, ok := a.hash(); ok {
			out[h] = a.Index
		}
		if q, ok := a.qhash(); ok {
			out[q] = a.Index
		}
	}
	return out
}

// DefaultAddress is receive address #0.
func (w *Wallet) DefaultAddress() string {
	for _, a := range w.Addresses() {
		if a.Index == 0 {
			return a.Address
		}
	}
	if as := w.Addresses(); len(as) > 0 {
		return as[0].Address
	}
	return ""
}

// Owns reports whether an address belongs to this wallet (and its key index).
func (w *Wallet) Owns(address string) (uint32, bool) {
	h, err := w.ParseAddress(address)
	if err != nil {
		return 0, false
	}
	i, ok := w.Hashes()[h]
	return i, ok
}

// DualPolicy decides whether a quantum-ready key signs with both keys, given
// the wallet's own setting (the node sets it: the chain must accept dual
// signatures, and once the quantum switch is near they are always used).
var DualPolicy atomic.Pointer[func(walletWants bool) bool]

// DualSign is the wallet's "sign with both keys" setting.
func (w *Wallet) DualSign() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.DualSign
}

// SetDualSign changes and saves the "sign with both keys" setting.
func (w *Wallet) SetDualSign(on bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.f.DualSign = on
	return w.save()
}

// DualNow reports whether this wallet's quantum-ready keys sign with both
// keys right now.
func (w *Wallet) DualNow() bool {
	if f := DualPolicy.Load(); f != nil {
		return (*f)(w.DualSign())
	}
	return false
}

// KeyFor returns the signing key for a wallet address (unlocked only). For a
// quantum-ready address the key carries its SLH-DSA public key, so what it
// signs spends from that address, with both signatures when DualNow says so.
func (w *Wallet) KeyFor(h blockchain.AddrHash) (blockchain.Key, error) {
	k, err := w.keyFor(h)
	if err == nil && len(k.PQPub) > 0 {
		k.Dual = w.DualNow() // outside w.mu: the policy reads the chain
	}
	return k, err
}

func (w *Wallet) keyFor(h blockchain.AddrHash) (blockchain.Key, error) {
	idx, ok := w.Hashes()[h]
	if !ok {
		return blockchain.Key{}, ErrNotMine
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lockedLocked() {
		return blockchain.Key{}, ErrLocked
	}
	k := blockchain.ChildKey(w.seed, idx)
	for _, e := range w.f.Addresses {
		if q, ok := e.qhash(); ok && q == h {
			pq, _ := hex.DecodeString(e.PQ)
			k.PQPub = pq
			// Never sign for a twin whose stored key isn't this seed's.
			if want, _, err := blockchain.SLHKeyFromEdSeed(k.Private.Seed()); err != nil || hex.EncodeToString(want) != e.PQ {
				return blockchain.Key{}, errors.New("stored quantum-ready key does not match this wallet's seed")
			}
		}
	}
	return k, nil
}

// SetLabel labels one of our addresses or an address-book entry.
func (w *Wallet) SetLabel(address, label string) error {
	h, err := w.ParseAddress(address)
	if err != nil {
		return err
	}
	label = cleanLabel(label)
	canon := blockchain.EncodeAddress(h, w.ver())
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, e := range w.f.Addresses {
		eh, ok := e.hash()
		qh, qok := e.qhash()
		if (ok && eh == h) || (qok && qh == h) {
			w.f.Addresses[i].Label = label
			return w.save()
		}
	}
	for i, b := range w.f.Book {
		if b.Address == canon {
			w.f.Book[i].Label = label
			return w.save()
		}
	}
	return ErrNotMine
}

// ---- address book -----------------------------------------------------------

func (w *Wallet) Book() []BookEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []BookEntry{}
	for _, b := range w.f.Book {
		if _, err := blockchain.DecodeAddress(b.Address, w.ver()); err == nil {
			out = append(out, b) // hide entries from other networks / old formats
		}
	}
	sort.Slice(out, func(a, b int) bool { return strings.ToLower(out[a].Label) < strings.ToLower(out[b].Label) })
	return out
}

func (w *Wallet) AddBook(address, label string) (BookEntry, error) {
	h, err := w.ParseAddress(address)
	if err != nil {
		return BookEntry{}, err
	}
	e := BookEntry{Address: blockchain.EncodeAddress(h, w.ver()), Label: cleanLabel(label)}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, b := range w.f.Book {
		if b.Address == e.Address {
			w.f.Book[i].Label = e.Label
			return e, w.save()
		}
	}
	w.f.Book = append(w.f.Book, e)
	return e, w.save()
}

func (w *Wallet) RemoveBook(address string) error {
	address = strings.TrimSpace(address)
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, b := range w.f.Book {
		if b.Address == address {
			w.f.Book = append(w.f.Book[:i], w.f.Book[i+1:]...)
			return w.save()
		}
	}
	return errors.New("address not in address book")
}

// LabelFor finds a label for any address (ours or the book's).
func (w *Wallet) LabelFor(address string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range w.f.Book {
		if b.Address == address {
			return b.Label
		}
	}
	for _, e := range w.f.Addresses {
		if w.entryAddr(e) == address || (e.PQ != "" && w.entryQAddr(e) == address) {
			return e.Label
		}
	}
	return ""
}

// ---- messages ----------------------------------------------------------------

// SignMessage proves control of one of our addresses. The signature carries
// the public key: base64(pubkey || ed25519 signature).
func (w *Wallet) SignMessage(address, message string) (string, error) {
	h, err := w.ParseAddress(address)
	if err != nil {
		return "", err
	}
	k, err := w.KeyFor(h)
	if err != nil {
		return "", err
	}
	sig := ed25519.Sign(k.Private, []byte(msgPrefix+message))
	pub := []byte(k.Public)
	if len(k.PQPub) == blockchain.SLHPubSize { // quantum-ready address: carry both keys
		pub = blockchain.HybridPub(k.Public, k.PQPub)
	}
	return base64.StdEncoding.EncodeToString(append(append([]byte{}, pub...), sig...)), nil
}

// VerifyMessage checks a signature against any address of this network.
func (w *Wallet) VerifyMessage(address, signature, message string) (bool, error) {
	h, err := w.ParseAddress(address)
	if err != nil {
		return false, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signature))
	if err != nil || (len(raw) != ed25519.PublicKeySize+ed25519.SignatureSize && len(raw) != blockchain.HybridPubSize+ed25519.SignatureSize) {
		return false, errors.New("malformed signature")
	}
	keyLen := len(raw) - ed25519.SignatureSize // 32, or 64 for a quantum-ready address
	if blockchain.HashPub(raw[:keyLen]) != h {
		return false, nil
	}
	return ed25519.Verify(ed25519.PublicKey(raw[:ed25519.PublicKeySize]), []byte(msgPrefix+message), raw[keyLen:]), nil
}

// PubFor returns the public key that spends from wallet address h (the
// 64-byte hybrid key for a quantum-ready twin), without unlocking.
func (w *Wallet) PubFor(h blockchain.AddrHash) ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.f.Addresses {
		if a, ok := e.hash(); ok && a == h {
			pub, _ := hex.DecodeString(e.Pub)
			return pub, true
		}
		if q, ok := e.qhash(); ok && q == h {
			pub, _ := hex.DecodeString(e.Pub)
			pq, _ := hex.DecodeString(e.PQ)
			return blockchain.HybridPub(pub, pq), true
		}
	}
	return nil, false
}
