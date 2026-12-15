// Package identity manages the node's Ed25519 key. The node ID is derived from
// the public key, so peers can verify every receipt a node signs.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const KeyFile = "node.key"

type Identity struct {
	Priv ed25519.PrivateKey
	Pub  ed25519.PublicKey
	ID   string
}

// NodeID is "vyr" + first 20 bytes of sha256(pubkey), hex.
func NodeID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "vyr" + hex.EncodeToString(h[:20])
}

func fromSeed(seed []byte) *Identity {
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return &Identity{Priv: priv, Pub: pub, ID: NodeID(pub)}
}

// LoadOrCreate reads datadir/node.key, creating it (mode 0600) if missing.
func LoadOrCreate(dataDir string) (*Identity, bool, error) {
	path := filepath.Join(dataDir, KeyFile)
	b, err := os.ReadFile(path)
	if err == nil {
		seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, false, fmt.Errorf("%s is corrupt", path)
		}
		// Unix permission bits only; on Windows the data folder is protected
		// with an ACL by the installer (Go reports 0666 for every file there).
		if fi, err := os.Stat(path); err == nil && runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
			return nil, false, fmt.Errorf("%s is readable by other users; run: chmod 600 %s", path, path)
		}
		return fromSeed(seed), false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(seed)+"\n"), 0o600); err != nil {
		return nil, false, err
	}
	return fromSeed(seed), true, nil
}

// Generate makes an in-memory identity (tests).
func Generate() *Identity {
	seed := make([]byte, ed25519.SeedSize)
	_, _ = rand.Read(seed)
	return fromSeed(seed)
}

func (i *Identity) Sign(msg []byte) []byte { return ed25519.Sign(i.Priv, msg) }

func (i *Identity) PubHex() string { return hex.EncodeToString(i.Pub) }

// Verify checks a signature and that pubHex really belongs to nodeID.
func Verify(nodeID, pubHex string, msg, sig []byte) bool {
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	if NodeID(pub) != nodeID {
		return false
	}
	return ed25519.Verify(pub, msg, sig)
}
