package blockchain

// Quantum stage 2 readiness (consensus 6).
//
// From Params.PQHeight a spend from a quantum-ready (hybrid) address may carry
// two signatures: the Ed25519 signature (64 bytes) and an SLH-DSA-SHA2-128s
// signature (7,856 bytes), stored one after the other in Tx.Sig. When both are
// present both must verify, and both sign DualMessage(SigHash) rather than
// SigHash: the Ed25519 half of a dual signature is not valid on its own, so
// nobody can strip the post-quantum half and get a different transaction id
// mined (malleability).
//
// The quantum switch is a transaction (TxQuantum) whose payload is a start
// height signed by every key in Params.PQSwitchKeys. Once it is in the chain,
// every spend from a quantum-ready address must carry both signatures from
// that height on, so coins on those addresses stay safe even if Ed25519 is
// broken by a quantum computer. The switch can only be set once and never
// unset; the start height must lie PQSwitchMinDelay..PQSwitchMaxDelay blocks
// after the block that carries it. Anyone may pay for and broadcast it.
//
// A transaction's ID commits to SHA-256 of its SLH-DSA signature instead of
// the signature itself, so a later storage upgrade can drop old post-quantum
// signatures and still check every block's merkle root.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/cloudflare/circl/sign/slhdsa"
)

const (
	TxQuantum   = 4    // quantum switch (stage 2)
	SLHSigSize  = 7856 // SLH-DSA-SHA2-128s signature
	DualSigSize = ed25519.SignatureSize + SLHSigSize
	MaxSigSize  = DualSigSize

	QuantumSwitchRequire = 1 // the only switch: require both signatures
	NumSwitchKeys        = 3
)

var (
	// slhTxContext is the FIPS 205 context string of transaction signatures.
	slhTxContext = []byte("VYRION/TX/v1")
	pqIDTag      = []byte("VYRION/PQSIG/v1")
	dualTag      = []byte("VYRION/DUAL-SIG/v1")
	switchDomain = []byte("VYRION/QUANTUM-SWITCH/v1")
)

// QuantumOp is the payload of a quantum switch transaction.
type QuantumOp struct {
	Switch     byte   // QuantumSwitchRequire
	ActivateAt uint64 // first block that requires both signatures
	// KeySigs are the Ed25519 signatures of SwitchDigest by Params.PQSwitchKeys,
	// in the same order.
	KeySigs [NumSwitchKeys][ed25519.SignatureSize]byte
}

// SwitchDigest is what each switch key signs.
func SwitchDigest(chain uint32, sw byte, activateAt uint64) []byte {
	b := append([]byte(nil), switchDomain...)
	b = binary.LittleEndian.AppendUint32(b, chain)
	b = append(b, sw)
	b = binary.LittleEndian.AppendUint64(b, activateAt)
	h := sha256.Sum256(b)
	return h[:]
}

// PQActive reports whether post-quantum signatures and the switch are valid
// in a block at height.
func (p *Params) PQActive(height uint64) bool {
	return p.PQHeight > 0 && height >= p.PQHeight
}

// HasPQSig reports whether t carries an SLH-DSA signature too.
func (t *Tx) HasPQSig() bool { return len(t.Sig) == DualSigSize }

// verifySwitchKeys checks the switch keys' signatures (no chain context).
func verifySwitchKeys(keys []string, chain uint32, q *QuantumOp) error {
	if len(keys) != NumSwitchKeys {
		return errors.New("quantum switch is not enabled on this network")
	}
	d := SwitchDigest(chain, q.Switch, q.ActivateAt)
	for i, k := range keys {
		pub, err := hex.DecodeString(k)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return errors.New("bad switch key in parameters")
		}
		if !ed25519.Verify(pub, d, q.KeySigs[i][:]) {
			return fmt.Errorf("quantum switch: signature %d of %d is not valid", i+1, NumSwitchKeys)
		}
	}
	return nil
}

// checkQuantumStateless checks a switch transaction's own fields.
func checkQuantumStateless(p *Params, t *Tx) error {
	q := &t.Quantum
	if q.Switch != QuantumSwitchRequire {
		return errors.New("unknown quantum switch")
	}
	if q.ActivateAt == 0 {
		return errors.New("quantum switch needs a start height")
	}
	return verifySwitchKeys(p.PQSwitchKeys, t.Chain, q)
}

// CheckQuantumAt checks a switch carried in a block at height, given the
// switch height already in the chain (0 = not set).
func CheckQuantumAt(p *Params, t *Tx, height, requiredAt uint64) error {
	if !p.PQActive(height) {
		return errors.New("the quantum switch is valid from block " + itoa(p.PQHeight))
	}
	if requiredAt != 0 {
		return fmt.Errorf("the quantum switch is already set (both signatures required from block %d)", requiredAt)
	}
	q := &t.Quantum
	if q.ActivateAt < height+p.PQSwitchMinDelay {
		return fmt.Errorf("the switch starts at block %d: too soon for block %d (at least %d blocks later)", q.ActivateAt, height, p.PQSwitchMinDelay)
	}
	if q.ActivateAt > height+p.PQSwitchMaxDelay {
		return fmt.Errorf("the switch starts at block %d: too far after block %d (at most %d blocks later)", q.ActivateAt, height, p.PQSwitchMaxDelay)
	}
	return nil
}

// PQRequired reports whether a block at height needs both signatures from
// quantum-ready addresses, given the switch height (0 = not set).
func PQRequired(height, requiredAt uint64) bool { return requiredAt != 0 && height >= requiredAt }

// CheckSigAt checks the size of t's signature for a block at height:
// 64 bytes always; both signatures only from a hybrid key from PQHeight; and
// both signatures required from a hybrid key once the switch has started.
func CheckSigAt(p *Params, t *Tx, height, requiredAt uint64) error {
	if t.Kind == TxCoinbase {
		return nil
	}
	switch len(t.Sig) {
	case ed25519.SignatureSize:
		if IsHybridPub(t.PubKey) && PQRequired(height, requiredAt) {
			return fmt.Errorf("from block %d quantum-ready addresses must also sign with their post-quantum key", requiredAt)
		}
		return nil
	case DualSigSize:
		if !IsHybridPub(t.PubKey) {
			return errors.New("only quantum-ready addresses carry a post-quantum signature")
		}
		if !p.PQActive(height) {
			return errors.New("post-quantum signatures are accepted from block " + itoa(p.PQHeight))
		}
		return nil
	}
	return errors.New("bad signature size")
}

// DualMessage is what both keys sign in a dual signature: the SigHash,
// tagged so that an Ed25519 signature made for a dual signature never
// verifies as a lone Ed25519 signature (and the other way round).
func DualMessage(h Hash) []byte {
	d := sha256.Sum256(append(append([]byte(nil), dualTag...), h[:]...))
	return d[:]
}

// verifyDual checks both halves of a dual signature over DualMessage(h).
func (t *Tx) verifyDual(h Hash) bool {
	m := DualMessage(h)
	if !ed25519.Verify(ed25519.PublicKey(t.PubKey[:ed25519.PublicKeySize]), m, t.Sig[:ed25519.SignatureSize]) {
		return false
	}
	var pk slhdsa.PublicKey
	pk.ID = SLHParams
	if pk.UnmarshalBinary(t.PubKey[ed25519.PublicKeySize:]) != nil {
		return false
	}
	return slhdsa.Verify(&pk, slhdsa.NewMessage(m), t.Sig[ed25519.SignatureSize:], slhTxContext)
}

// SignDual signs t with both keys of a quantum-ready address (about a third
// of a second: SLH-DSA signing is slow by design).
func (t *Tx) SignDual(k Key) error {
	if len(k.Private) != ed25519.PrivateKeySize {
		return errors.New("no private key")
	}
	pqPub, sk, err := SLHKeyFromEdSeed(k.Private.Seed())
	if err != nil {
		return err
	}
	t.PubKey = HybridPub(k.Public, pqPub)
	m := DualMessage(t.SigHash())
	pq, err := slhdsa.SignDeterministic(&sk, slhdsa.NewMessage(m), slhTxContext)
	if err != nil {
		return err
	}
	if len(pq) != SLHSigSize {
		return errors.New("SLH-DSA signature has the wrong size")
	}
	t.Sig = append(ed25519.Sign(k.Private, m), pq...)
	return nil
}

// pqID is the ID of a transaction with a post-quantum signature: like
// DoubleSHA(Bytes()) but committing to SHA-256 of the SLH-DSA signature.
func (t *Tx) pqID() Hash {
	var w writer
	w.Write(t.unsignedBytes())
	w.varBytes(t.Sig[:ed25519.SignatureSize])
	w.Write(pqIDTag)
	d := sha256.Sum256(t.Sig[ed25519.SignatureSize:])
	w.Write(d[:])
	return DoubleSHA(w.Bytes())
}

// SignSwitch adds key i's signature to a switch (vyrion-release).
func (q *QuantumOp) SignSwitch(chain uint32, i int, priv ed25519.PrivateKey) {
	copy(q.KeySigs[i][:], ed25519.Sign(priv, SwitchDigest(chain, q.Switch, q.ActivateAt)))
}

// SwitchFile is the quantum switch as passed between the switch-key holders
// (vyrion-release quantum-switch) and a node (RPC quantumswitch).
type SwitchFile struct {
	Network    string   `json:"network"`     // main | test | regtest
	Switch     byte     `json:"switch"`      // QuantumSwitchRequire
	ActivateAt uint64   `json:"activate_at"` // first block requiring both signatures
	Sigs       []string `json:"sigs"`        // hex Ed25519 signatures, in PQSwitchKeys order ("" = not yet signed)
	Note       string   `json:"note,omitempty"`
}

// Op checks the file against p and returns the switch payload.
func (f *SwitchFile) Op(p *Params) (QuantumOp, error) {
	q := QuantumOp{Switch: f.Switch, ActivateAt: f.ActivateAt}
	if f.Network != p.Name {
		return q, fmt.Errorf("this switch is for network %q, not %q", f.Network, p.Name)
	}
	if len(f.Sigs) != NumSwitchKeys {
		return q, fmt.Errorf("the switch needs %d signatures", NumSwitchKeys)
	}
	for i, h := range f.Sigs {
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != ed25519.SignatureSize {
			return q, fmt.Errorf("signature %d of %d is missing", i+1, NumSwitchKeys)
		}
		copy(q.KeySigs[i][:], b)
	}
	if q.Switch != QuantumSwitchRequire || q.ActivateAt == 0 {
		return q, errors.New("not a valid quantum switch")
	}
	return q, verifySwitchKeys(p.PQSwitchKeys, p.Magic, &q)
}
