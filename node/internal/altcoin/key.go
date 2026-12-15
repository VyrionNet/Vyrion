package altcoin

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// Key is a secp256k1 key (compressed public key).
type Key struct {
	priv *secp256k1.PrivateKey
}

// KeyFromSeed derives Dogecoin key #i from a Vyrion wallet seed, so the
// wallet backup also recovers its coins: HMAC-SHA256(seed, tag || i),
// re-hashed in the (astronomically unlikely) case it is not a valid key.
func KeyFromSeed(seed []byte, i uint32) (Key, error) {
	return KeyFromSeedTag(seed, "vyrion dogecoin key v1", i)
}

// KeyFromSeedTag is KeyFromSeed for another coin's tag (Chain.KeyTag), so
// each coin has its own keys.
func KeyFromSeedTag(seed []byte, tag string, i uint32) (Key, error) {
	if len(seed) < 16 {
		return Key{}, errors.New("wallet seed too short")
	}
	m := hmac.New(sha256.New, seed)
	m.Write([]byte(tag))
	var ib [4]byte
	binary.BigEndian.PutUint32(ib[:], i)
	m.Write(ib[:])
	d := m.Sum(nil)
	for {
		var s secp256k1.ModNScalar
		overflow := s.SetByteSlice(d)
		if !overflow && !s.IsZero() {
			return Key{priv: secp256k1.NewPrivateKey(&s)}, nil
		}
		h := sha256.Sum256(d)
		d = h[:]
	}
}

// KeyFromBytes is a key from a 32-byte private scalar (tests).
func KeyFromBytes(b []byte) Key { return Key{priv: secp256k1.PrivKeyFromBytes(b)} }

// PubKey is the 33-byte compressed public key.
func (k Key) PubKey() []byte { return k.priv.PubKey().SerializeCompressed() }

// PKH is HASH160 of the compressed public key.
func (k Key) PKH() [20]byte { return Hash160(k.PubKey()) }

// Sign signs a 32-byte digest: DER signature with low S (RFC 6979 nonce).
func (k Key) Sign(digest [32]byte) []byte { return ecdsa.Sign(k.priv, digest[:]).Serialize() }

// verifySig checks a DER signature (without the hash-type byte) over digest.
func verifySig(pub, der []byte, digest [32]byte) bool {
	pk, err := secp256k1.ParsePubKey(pub)
	if err != nil {
		return false
	}
	sig, err := ecdsa.ParseDERSignature(der)
	if err != nil {
		return false
	}
	return sig.Verify(digest[:], pk)
}

func parseStrict(der []byte) (*ecdsa.Signature, error) { return ecdsa.ParseDERSignature(der) }
