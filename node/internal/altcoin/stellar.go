package altcoin

// Stellar (XLM): ed25519 accounts ("G..." StrKey addresses), transactions
// in XDR, and the few operations a swap needs (CreateAccount, Payment,
// SetOptions, AccountMerge, BumpSequence). The encoding follows
// stellar-xdr (Stellar-transaction.x, Stellar-ledger-entries.x) and SEP-23
// (StrKey); stellar_test.go checks it against signed envelopes from the
// Stellar Go SDK's own tests.
//
// A swap lock on Stellar is an escrow account (see EscrowOps):
//
//   - the funder creates a new account E holding the swap amount plus its
//     reserve, and in the same transaction E's own key gives up all power:
//     master weight 0, thresholds 2/2/2, and three signers:
//       - hashX(swap hash), weight 1: the secret itself is the signature;
//       - the receiver's key, weight 1;
//       - a pre-authorized transaction, weight 2: E's refund (AccountMerge
//         back to the funder) that is valid only from the deadline on;
//   - the receiver claims with the secret and its own signature (2 of 2),
//     paying the amount to itself and merging what is left (the reserve)
//     back to the funder: that publishes the secret on the ledger;
//   - after the deadline anyone can submit the refund.
//
// Without the receiver's signature, the secret alone (public once the other
// side is claimed) cannot move anything.

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Network passphrases (network/main.go in the Stellar SDKs).
const (
	XLMPublicPassphrase = "Public Global Stellar Network ; September 2015"
	XLMTestPassphrase   = "Test SDF Network ; September 2015"
)

// UnitsPerStroop: amounts stay in 8-decimal units; XLM has 7 (stroops).
const UnitsPerStroop = 10

// ---- StrKey (SEP-23) ----------------------------------------------------------

const (
	strkeyAccount = 6 << 3  // G...
	strkeySeed    = 18 << 3 // S...
	strkeyPreAuth = 19 << 3 // T...
	strkeyHashX   = 23 << 3 // X...
	strkeyMuxed   = 12 << 3 // M...
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func crc16xmodem(b []byte) uint16 {
	var crc uint16
	for _, c := range b {
		crc ^= uint16(c) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func strkeyEncode(version byte, data []byte) string {
	p := append([]byte{version}, data...)
	c := crc16xmodem(p)
	p = append(p, byte(c), byte(c>>8))
	return b32.EncodeToString(p)
}

func strkeyDecode(version byte, s string) ([]byte, error) {
	if len(s) != 56 || strings.ToUpper(s) != s {
		return nil, errors.New("not a Stellar key")
	}
	p, err := b32.DecodeString(s)
	if err != nil || len(p) != 35 {
		return nil, errors.New("not a Stellar key")
	}
	// canonical: re-encoding gives the same text (no stray low bits)
	if b32.EncodeToString(p) != s {
		return nil, errors.New("not a Stellar key")
	}
	if crc16xmodem(p[:33]) != uint16(p[33])|uint16(p[34])<<8 {
		return nil, errors.New("Stellar address checksum mismatch (typo?)")
	}
	if p[0] != version {
		return nil, errors.New("not a Stellar account address")
	}
	return p[1:33], nil
}

// XLMAddress is the "G..." address of an ed25519 public key.
func XLMAddress(pub [32]byte) string { return strkeyEncode(strkeyAccount, pub[:]) }

// DecodeXLMAddress reads a "G..." address. Muxed "M..." addresses are
// refused with a message (use the base G address and a memo).
func DecodeXLMAddress(s string) ([32]byte, error) {
	var k [32]byte
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "M") && len(s) == 69 {
		return k, errors.New("muxed (M...) Stellar addresses are not supported: use the G... address and a memo")
	}
	b, err := strkeyDecode(strkeyAccount, s)
	if err != nil {
		if strings.HasPrefix(s, "G") {
			return k, err
		}
		return k, errors.New("not a Stellar address (they start with G)")
	}
	copy(k[:], b)
	return k, nil
}

// XLMSeedKey reads an "S..." secret seed (tests and tools).
func XLMSeedKey(s string) (ed25519.PrivateKey, error) {
	b, err := strkeyDecode(strkeySeed, s)
	if err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(b), nil
}

// XLMPreAuthKey / XLMHashXKey are the StrKey forms of those signer keys.
func XLMPreAuthKey(h [32]byte) string { return strkeyEncode(strkeyPreAuth, h[:]) }
func XLMHashXKey(h [32]byte) string   { return strkeyEncode(strkeyHashX, h[:]) }

// XLMPub is the ed25519 public key of a private key.
func XLMPub(k ed25519.PrivateKey) [32]byte {
	var p [32]byte
	copy(p[:], k.Public().(ed25519.PublicKey))
	return p
}

// Ed25519 is the coin key's Stellar (ed25519) key, derived from it so the
// wallet backup recovers it too.
func (k Key) Ed25519() ed25519.PrivateKey {
	m := hmac.New(sha256.New, k.priv.Serialize())
	m.Write([]byte("vyrion stellar ed25519 v1"))
	return ed25519.NewKeyFromSeed(m.Sum(nil))
}

// XLMEscrowKey is the throwaway key of a swap's escrow account: derived from
// the funder's key and the swap, so a lock signed again after a crash uses
// the same account. It has no power once the escrow is set up.
func XLMEscrowKey(funder ed25519.PrivateKey, swapHash [32]byte, t0 int64) ed25519.PrivateKey {
	m := hmac.New(sha256.New, funder.Seed())
	m.Write([]byte("vyrion stellar escrow v1"))
	m.Write(swapHash[:])
	var tb [8]byte
	binary.BigEndian.PutUint64(tb[:], uint64(t0))
	m.Write(tb[:])
	return ed25519.NewKeyFromSeed(m.Sum(nil))
}

// ---- amounts --------------------------------------------------------------------

// ParseXLMAmount reads Horizon's "123.4567890" into stroops.
func ParseXLMAmount(s string) (int64, error) {
	s = strings.TrimSpace(s)
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" || len(frac) > 7 || strings.HasPrefix(whole, "-") {
		return 0, fmt.Errorf("bad amount %q", s)
	}
	frac += strings.Repeat("0", 7-len(frac))
	w, err1 := strconv.ParseInt(whole, 10, 64)
	f, err2 := strconv.ParseInt(frac, 10, 64)
	if err1 != nil || err2 != nil || w > 900_000_000_000 {
		return 0, fmt.Errorf("bad amount %q", s)
	}
	return w*10_000_000 + f, nil
}

// FormatXLMAmount writes stroops as Horizon does ("10.0000000").
func FormatXLMAmount(stroops int64) string {
	return fmt.Sprintf("%d.%07d", stroops/10_000_000, stroops%10_000_000)
}

// ---- transactions -----------------------------------------------------------------

// Operation types (OperationType in Stellar-transaction.x).
const (
	XLMCreateAccount = 0
	XLMPayment       = 1
	XLMSetOptions    = 5
	XLMAccountMerge  = 8
	XLMBumpSequence  = 11
)

// Signer key types (SignerKeyType).
const (
	XLMSignerEd25519 = 0
	XLMSignerPreAuth = 1
	XLMSignerHashX   = 2
)

type XLMSigner struct {
	Type   int32
	Key    [32]byte
	Weight uint32
}

// XLMOp is one operation. Source nil means the transaction's source.
type XLMOp struct {
	Type   int32
	Source *[32]byte
	Dest   [32]byte // CreateAccount, Payment (native XLM), AccountMerge
	Amount int64    // stroops: CreateAccount's starting balance, Payment
	BumpTo int64
	// SetOptions
	MasterWeight, Low, Med, High *uint32
	Signer                       *XLMSigner
}

type XLMSig struct {
	Hint [4]byte
	Sig  []byte
}

// XLMTx is a v1 transaction (ENVELOPE_TYPE_TX) with time bounds.
type XLMTx struct {
	Source           [32]byte
	Fee              uint32 // total, in stroops
	Seq              int64
	MinTime, MaxTime uint64 // 0 = none
	MemoID           *uint64
	MemoText         string // up to 28 bytes (used when MemoID is nil)
	Ops              []XLMOp
	Sigs             []XLMSig
}

type xdrW struct{ b []byte }

func (w *xdrW) u32(v uint32) { w.b = binary.BigEndian.AppendUint32(w.b, v) }
func (w *xdrW) i32(v int32)  { w.u32(uint32(v)) }
func (w *xdrW) u64(v uint64) { w.b = binary.BigEndian.AppendUint64(w.b, v) }
func (w *xdrW) i64(v int64)  { w.u64(uint64(v)) }
func (w *xdrW) fixed(b []byte) {
	w.b = append(w.b, b...)
	for len(w.b)%4 != 0 {
		w.b = append(w.b, 0)
	}
}
func (w *xdrW) opaque(b []byte) { w.u32(uint32(len(b))); w.fixed(b) }
func (w *xdrW) account(k [32]byte) {
	w.i32(0) // PUBLIC_KEY_TYPE_ED25519 / KEY_TYPE_ED25519
	w.fixed(k[:])
}
func (w *xdrW) optU32(v *uint32) {
	if v == nil {
		w.u32(0)
		return
	}
	w.u32(1)
	w.u32(*v)
}

func (op *XLMOp) write(w *xdrW) {
	if op.Source == nil {
		w.u32(0)
	} else {
		w.u32(1)
		w.account(*op.Source)
	}
	w.i32(op.Type)
	switch op.Type {
	case XLMCreateAccount:
		w.account(op.Dest)
		w.i64(op.Amount)
	case XLMPayment:
		w.account(op.Dest)
		w.i32(0) // ASSET_TYPE_NATIVE
		w.i64(op.Amount)
	case XLMSetOptions:
		w.u32(0) // inflationDest
		w.u32(0) // clearFlags
		w.u32(0) // setFlags
		w.optU32(op.MasterWeight)
		w.optU32(op.Low)
		w.optU32(op.Med)
		w.optU32(op.High)
		w.u32(0) // homeDomain
		if op.Signer == nil {
			w.u32(0)
		} else {
			w.u32(1)
			w.i32(op.Signer.Type)
			w.fixed(op.Signer.Key[:])
			w.u32(op.Signer.Weight)
		}
	case XLMAccountMerge:
		w.account(op.Dest)
	case XLMBumpSequence:
		w.i64(op.BumpTo)
	default:
		panic("unsupported Stellar operation")
	}
}

// TxXDR is the Transaction (what is hashed and signed).
func (t *XLMTx) TxXDR() []byte {
	var w xdrW
	w.account(t.Source)
	w.u32(t.Fee)
	w.i64(t.Seq)
	w.i32(1) // PRECOND_TIME
	w.u64(t.MinTime)
	w.u64(t.MaxTime)
	if t.MemoID != nil {
		w.i32(2) // MEMO_ID
		w.u64(*t.MemoID)
	} else if t.MemoText != "" {
		w.i32(1) // MEMO_TEXT
		w.opaque([]byte(t.MemoText))
	} else {
		w.i32(0) // MEMO_NONE
	}
	w.u32(uint32(len(t.Ops)))
	for i := range t.Ops {
		t.Ops[i].write(&w)
	}
	w.i32(0) // ext
	return w.b
}

// Hash is the transaction's id and signing hash on a network:
// SHA256(SHA256(passphrase) || ENVELOPE_TYPE_TX || Transaction).
func (t *XLMTx) Hash(passphrase string) [32]byte {
	nid := sha256.Sum256([]byte(passphrase))
	var w xdrW
	w.fixed(nid[:])
	w.i32(2) // ENVELOPE_TYPE_TX
	w.b = append(w.b, t.TxXDR()...)
	return sha256.Sum256(w.b)
}

// Sign adds an ed25519 signature.
func (t *XLMTx) Sign(passphrase string, k ed25519.PrivateKey) {
	h := t.Hash(passphrase)
	pub := XLMPub(k)
	var s XLMSig
	copy(s.Hint[:], pub[28:])
	s.Sig = ed25519.Sign(k, h[:])
	t.Sigs = append(t.Sigs, s)
}

// SignHashX adds a hashX "signature": the preimage itself, with the last
// four bytes of its SHA-256 as the hint.
func (t *XLMTx) SignHashX(preimage []byte) {
	h := sha256.Sum256(preimage)
	var s XLMSig
	copy(s.Hint[:], h[28:])
	s.Sig = append([]byte(nil), preimage...)
	t.Sigs = append(t.Sigs, s)
}

// Envelope is the TransactionEnvelope (ENVELOPE_TYPE_TX).
func (t *XLMTx) Envelope() []byte {
	var w xdrW
	w.i32(2)
	w.b = append(w.b, t.TxXDR()...)
	w.u32(uint32(len(t.Sigs)))
	for _, s := range t.Sigs {
		w.fixed(s.Hint[:])
		w.opaque(s.Sig)
	}
	return w.b
}

func (t *XLMTx) EnvelopeB64() string { return base64.StdEncoding.EncodeToString(t.Envelope()) }

// ---- reading envelopes (for checks and the test ledger) ---------------------------

type xdrR struct {
	b   []byte
	off int
	err error
}

func (r *xdrR) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b)-r.off {
		r.err = errors.New("truncated Stellar transaction")
		return nil
	}
	p := r.b[r.off : r.off+n]
	r.off += n
	return p
}
func (r *xdrR) u32() uint32 {
	p := r.take(4)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint32(p)
}
func (r *xdrR) i32() int32 { return int32(r.u32()) }
func (r *xdrR) u64() uint64 {
	p := r.take(8)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint64(p)
}
func (r *xdrR) i64() int64 { return int64(r.u64()) }
func (r *xdrR) fixed(n int) []byte {
	p := r.take(n)
	if pad := (4 - n%4) % 4; pad > 0 {
		r.take(pad)
	}
	return p
}
func (r *xdrR) opaque(max int) []byte {
	n := r.u32()
	if r.err == nil && int64(n) > int64(max) {
		r.err = errors.New("Stellar transaction field too long")
		return nil
	}
	return r.fixed(int(n))
}
func (r *xdrR) bool() bool {
	v := r.u32()
	if v > 1 && r.err == nil {
		r.err = errors.New("bad Stellar boolean")
	}
	return v == 1
}
func (r *xdrR) key() (k [32]byte) {
	copy(k[:], r.fixed(32))
	return
}

// account reads an AccountID (ed25519 only).
func (r *xdrR) accountID() [32]byte {
	if t := r.i32(); t != 0 && r.err == nil {
		r.err = errors.New("unsupported Stellar key type")
	}
	return r.key()
}

// muxed reads a MuxedAccount (the id of an M... account is dropped).
func (r *xdrR) muxed() [32]byte {
	switch t := r.i32(); t {
	case 0:
	case 0x100: // KEY_TYPE_MUXED_ED25519: id then key
		r.u64()
	default:
		if r.err == nil {
			r.err = errors.New("unsupported Stellar account type")
		}
	}
	return r.key()
}

func (r *xdrR) optU32() *uint32 {
	if !r.bool() {
		return nil
	}
	v := r.u32()
	return &v
}

// ParseXLMEnvelope reads a v1 envelope with the operations a swap uses;
// anything else is an error.
func ParseXLMEnvelope(b []byte) (*XLMTx, error) {
	r := &xdrR{b: b}
	if typ := r.i32(); typ != 2 && r.err == nil {
		return nil, fmt.Errorf("unsupported Stellar envelope type %d", typ)
	}
	t := &XLMTx{}
	t.Source = r.muxed()
	t.Fee = r.u32()
	t.Seq = r.i64()
	switch c := r.i32(); c {
	case 0:
	case 1:
		t.MinTime, t.MaxTime = r.u64(), r.u64()
	default:
		if r.err == nil {
			return nil, errors.New("unsupported Stellar preconditions")
		}
	}
	switch m := r.i32(); m {
	case 0:
	case 1:
		t.MemoText = string(r.opaque(28))
	case 2:
		v := r.u64()
		t.MemoID = &v
	case 3, 4:
		r.fixed(32)
	default:
		if r.err == nil {
			return nil, errors.New("bad Stellar memo")
		}
	}
	n := r.u32()
	if n > 100 && r.err == nil {
		return nil, errors.New("too many Stellar operations")
	}
	for i := 0; i < int(n) && r.err == nil; i++ {
		var op XLMOp
		if r.bool() {
			k := r.muxed()
			op.Source = &k
		}
		op.Type = r.i32()
		switch op.Type {
		case XLMCreateAccount:
			op.Dest = r.accountID()
			op.Amount = r.i64()
		case XLMPayment:
			op.Dest = r.muxed()
			if a := r.i32(); a != 0 && r.err == nil {
				return nil, errors.New("only native XLM payments are supported")
			}
			op.Amount = r.i64()
		case XLMSetOptions:
			if r.bool() {
				r.accountID()
				return nil, errors.New("unsupported SetOptions field")
			}
			if r.optU32() != nil || r.optU32() != nil {
				return nil, errors.New("unsupported SetOptions field")
			}
			op.MasterWeight, op.Low, op.Med, op.High = r.optU32(), r.optU32(), r.optU32(), r.optU32()
			if r.bool() {
				return nil, errors.New("unsupported SetOptions field")
			}
			if r.bool() {
				s := &XLMSigner{Type: r.i32()}
				if s.Type < 0 || s.Type > 2 {
					return nil, errors.New("unsupported signer type")
				}
				s.Key = r.key()
				s.Weight = r.u32()
				op.Signer = s
			}
		case XLMAccountMerge:
			op.Dest = r.muxed()
		case XLMBumpSequence:
			op.BumpTo = r.i64()
		default:
			if r.err == nil {
				return nil, fmt.Errorf("unsupported Stellar operation %d", op.Type)
			}
		}
		t.Ops = append(t.Ops, op)
	}
	if ext := r.i32(); ext != 0 && r.err == nil {
		return nil, errors.New("unsupported Stellar transaction extension")
	}
	ns := r.u32()
	if ns > 20 && r.err == nil {
		return nil, errors.New("too many signatures")
	}
	for i := 0; i < int(ns) && r.err == nil; i++ {
		var s XLMSig
		copy(s.Hint[:], r.fixed(4))
		s.Sig = r.opaque(64)
		t.Sigs = append(t.Sigs, s)
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.off != len(b) {
		return nil, errors.New("extra bytes after the Stellar transaction")
	}
	return t, nil
}

// ---- the swap escrow -----------------------------------------------------------------

// XLMEscrow describes one swap lock.
type XLMEscrow struct {
	Funder, Receiver [32]byte
	Escrow           [32]byte // the escrow account E
	Hash             [32]byte // swap hash (hashX signer)
	Deadline         int64    // unix time from which the refund is valid
	Seq              int64    // E's sequence after setup (the refund uses Seq+1)
}

// XLMRefundFee is the fee written into the pre-signed refund (paid by the
// escrow account from its reserve): high enough to get in during busy
// times, since it cannot be changed later. Actual charge is the network's
// going rate, normally 100 stroops.
const XLMRefundFee = 100_000 // 0.01 XLM

// EscrowSigners: hashX + receiver (claim), refund pre-auth (weight 2).
const xlmEscrowSigners = 3

// XLMEscrowReserve is what an escrow account holds besides the swap amount:
// its minimum balance ((2 + 3 signers) base reserves) and the refund fee.
func XLMEscrowReserve(baseReserve int64) int64 {
	return (2+xlmEscrowSigners)*baseReserve + XLMRefundFee
}

// RefundTx is the escrow's pre-authorized refund: from the deadline on,
// merge everything back to the funder.
func (e *XLMEscrow) RefundTx() *XLMTx {
	return &XLMTx{Source: e.Escrow, Fee: XLMRefundFee, Seq: e.Seq + 1, MinTime: uint64(e.Deadline),
		Ops: []XLMOp{{Type: XLMAccountMerge, Dest: e.Funder}}}
}

func u32p(v uint32) *uint32 { return &v }

// FundTx is the funder's lock: create E with amount+reserve, bump its
// sequence to e.Seq (known in advance, so the refund can be pre-signed),
// add the three signers and take away its own key's power. maxTime and the
// ledger E is created in must keep e.Seq above E's starting sequence
// (ledger << 32): the caller picks e.Seq = (ledger + margin) << 32 and a
// short maxTime.
func (e *XLMEscrow) FundTx(passphrase string, funderSeq int64, feePerOp uint32, amount, reserve int64, maxTime uint64) *XLMTx {
	esc := e.Escrow
	refund := e.RefundTx().Hash(passphrase)
	return &XLMTx{Source: e.Funder, Fee: 5 * feePerOp, Seq: funderSeq, MaxTime: maxTime, Ops: []XLMOp{
		{Type: XLMCreateAccount, Dest: esc, Amount: amount + reserve},
		{Type: XLMBumpSequence, Source: &esc, BumpTo: e.Seq},
		{Type: XLMSetOptions, Source: &esc, Signer: &XLMSigner{Type: XLMSignerPreAuth, Key: refund, Weight: 2}},
		{Type: XLMSetOptions, Source: &esc, Signer: &XLMSigner{Type: XLMSignerHashX, Key: e.Hash, Weight: 1}},
		{Type: XLMSetOptions, Source: &esc, Signer: &XLMSigner{Type: XLMSignerEd25519, Key: e.Receiver, Weight: 1},
			MasterWeight: u32p(0), Low: u32p(2), Med: u32p(2), High: u32p(2)},
	}}
}

// ClaimTx: the receiver takes amount and (if the funder's account still
// exists) merges the rest back to the funder. Signed by the receiver and
// with the secret.
func (e *XLMEscrow) ClaimTx(passphrase string, receiverSeq int64, feePerOp uint32, amount int64, merge bool, maxTime uint64) *XLMTx {
	esc := e.Escrow
	t := &XLMTx{Source: e.Receiver, Seq: receiverSeq, MaxTime: maxTime, Ops: []XLMOp{
		{Type: XLMPayment, Source: &esc, Dest: e.Receiver, Amount: amount}}}
	if merge {
		t.Ops = append(t.Ops, XLMOp{Type: XLMAccountMerge, Source: &esc, Dest: e.Funder})
	}
	t.Fee = feePerOp * uint32(len(t.Ops))
	return t
}

// ParseXLMMemo reads a memo as the user typed it: a whole number is a
// memo id, anything else text of up to 28 bytes.
func ParseXLMMemo(m string) (id *uint64, text string, err error) {
	m = strings.TrimSpace(m)
	if m == "" {
		return nil, "", nil
	}
	if v, err := strconv.ParseUint(m, 10, 64); err == nil {
		return &v, "", nil
	}
	if len(m) > 28 {
		return nil, "", errors.New("a Stellar memo is a number or a text of at most 28 bytes")
	}
	return nil, m, nil
}

// XLMSecretFromSigs finds the preimage of hash among a transaction's
// signatures.
func XLMSecretFromSigs(sigs [][]byte, hash [32]byte) ([32]byte, bool) {
	var s [32]byte
	for _, b := range sigs {
		if len(b) == 32 && sha256.Sum256(b) == hash {
			copy(s[:], b)
			return s, true
		}
	}
	return s, false
}
