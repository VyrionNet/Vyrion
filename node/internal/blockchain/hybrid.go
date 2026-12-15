package blockchain

// Quantum-ready ("hybrid") addresses, stage 1 (consensus 5).
//
// A hybrid public key is 64 bytes: an Ed25519 public key followed by an
// SLH-DSA-SHA2-128s public key (NIST FIPS 205; 32 bytes). Its address is
// SHA-256(hybridDomain || both keys)[:20], so the address commits to the
// SLH-DSA key as well. From Params.HybridHeight a transaction may carry such
// a 64-byte key; its Ed25519 signature covers both keys (they are part of the
// signed bytes).
//
// Stage 1 checks only the Ed25519 signature (64 bytes, same size as today).
// Stage 2, a later upgrade, will also require an SLH-DSA signature from these
// addresses, so coins held on them stay safe if Ed25519 is ever broken by a
// quantum computer. The SLH-DSA key is derived from the address's Ed25519
// *seed*, which a quantum attacker cannot recover from a public key.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha512"
	"errors"

	"github.com/cloudflare/circl/sign/slhdsa"
)

const (
	SLHPubSize    = 32                                 // SLH-DSA-SHA2-128s public key
	HybridPubSize = ed25519.PublicKeySize + SLHPubSize // Ed25519 + SLH-DSA
)

// SLHParams is the SLH-DSA parameter set committed in hybrid addresses. It can
// never change for existing addresses.
var SLHParams = slhdsa.SHA2_128s

var (
	hybridDomain = []byte("VYRION/HYBRID/ED25519+SLH-DSA-SHA2-128s/v1")
	slhKeyDomain = []byte("VYRION/SLH-DSA-SHA2-128s/keygen/v1")
)

// SLHKeyFromEdSeed derives the SLH-DSA key pair of an address from its 32-byte
// Ed25519 seed: HMAC-SHA512(slhKeyDomain, seed) gives SK.seed, SK.prf and
// PK.seed (16 bytes each, in that order), then FIPS 205 key generation.
func SLHKeyFromEdSeed(edSeed []byte) (pub []byte, priv slhdsa.PrivateKey, err error) {
	if len(edSeed) != ed25519.SeedSize {
		return nil, priv, errors.New("bad Ed25519 seed")
	}
	mac := hmac.New(sha512.New, slhKeyDomain)
	mac.Write(edSeed)
	material := mac.Sum(nil)[:48]
	pk, sk, err := slhdsa.GenerateKey(bytes.NewReader(material), SLHParams)
	if err != nil {
		return nil, priv, err
	}
	pub, err = pk.MarshalBinary()
	if err != nil || len(pub) != SLHPubSize {
		return nil, priv, errors.New("SLH-DSA key generation failed")
	}
	return pub, sk, nil
}

// Hybrid returns k with its SLH-DSA public key filled in (signing with it
// produces a hybrid transaction from the hybrid address).
func (k Key) Hybrid() (Key, error) {
	if len(k.Private) != ed25519.PrivateKeySize {
		return k, errors.New("no private key")
	}
	pub, _, err := SLHKeyFromEdSeed(k.Private.Seed())
	if err != nil {
		return k, err
	}
	k.PQPub = pub
	return k, nil
}

// HybridPub joins an Ed25519 and an SLH-DSA public key.
func HybridPub(ed ed25519.PublicKey, slh []byte) []byte {
	return append(append(make([]byte, 0, HybridPubSize), ed...), slh...)
}

// IsHybridPub reports whether pub is a 64-byte hybrid key.
func IsHybridPub(pub []byte) bool { return len(pub) == HybridPubSize }

// HybridActive reports whether hybrid keys are valid in a block at height.
func (p *Params) HybridActive(height uint64) bool {
	return p.HybridHeight > 0 && height >= p.HybridHeight
}

// CheckPubKeyAt checks the size of a transaction's public key for a block at
// height: 32 bytes always, 64 bytes (hybrid) from HybridHeight on.
func CheckPubKeyAt(p *Params, t *Tx, height uint64) error {
	switch {
	case t.Kind == TxCoinbase:
		return nil
	case len(t.PubKey) == ed25519.PublicKeySize:
		return nil
	case IsHybridPub(t.PubKey) && p.HybridActive(height):
		return nil
	case IsHybridPub(t.PubKey):
		return errors.New("quantum-ready addresses can be spent from block " + itoa(p.HybridHeight))
	}
	return errors.New("bad public key size")
}

func itoa(v uint64) string {
	if v == 0 {
		return "(not enabled on this network)"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// DevAddressAt is the dev fund address paid in a block at height.
func (p *Params) DevAddressAt(height uint64) string {
	if p.DevAddressHybrid != "" && p.HybridActive(height) {
		return p.DevAddressHybrid
	}
	return p.DevAddress
}

// LiquidityAddrAt is the launch liquidity address paid in a block at height.
func (p *Params) LiquidityAddrAt(height uint64) string {
	if p.LiquidityAddrHybrid != "" && p.HybridActive(height) {
		return p.LiquidityAddrHybrid
	}
	return p.LiquidityAddr
}
