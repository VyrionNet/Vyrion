package altcoin

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
)

// Tx is a Bitcoin-format transaction. The wallet only builds legacy ones
// (Dogecoin and Dash have no SegWit; on Litecoin legacy P2SH and P2PKH are
// standard). Witness data of a parsed SegWit transaction (Litecoin) is kept
// in Witness but left out of Bytes, so TxID is the right txid either way.
type Tx struct {
	Version  int32
	In       []TxIn
	Out      []TxOut
	LockTime uint32
	Witness  [][][]byte // per input, only from ParseTx of a SegWit transaction
}

type TxIn struct {
	Prev     OutPoint
	Script   []byte // scriptSig
	Sequence uint32
}

// OutPoint names an output; Hash is in internal (little-endian) byte order.
type OutPoint struct {
	Hash  [32]byte
	Index uint32
}

type TxOut struct {
	Value  int64 // koinu
	Script []byte
}

const (
	SequenceFinal  = 0xffffffff
	SequenceLocked = 0xfffffffe // lets nLockTime apply (refunds)
	SigHashAll     = 1
	SigHashForkID  = 0x40 // Bitcoin Cash replay protection
)

func writeVarInt(w *bytes.Buffer, n uint64) {
	switch {
	case n < 0xfd:
		w.WriteByte(byte(n))
	case n <= 0xffff:
		w.WriteByte(0xfd)
		binary.Write(w, binary.LittleEndian, uint16(n))
	case n <= 0xffffffff:
		w.WriteByte(0xfe)
		binary.Write(w, binary.LittleEndian, uint32(n))
	default:
		w.WriteByte(0xff)
		binary.Write(w, binary.LittleEndian, n)
	}
}

func writeVarBytes(w *bytes.Buffer, b []byte) {
	writeVarInt(w, uint64(len(b)))
	w.Write(b)
}

// Bytes serializes the transaction.
func (t *Tx) Bytes() []byte {
	var w bytes.Buffer
	binary.Write(&w, binary.LittleEndian, t.Version)
	writeVarInt(&w, uint64(len(t.In)))
	for _, in := range t.In {
		w.Write(in.Prev.Hash[:])
		binary.Write(&w, binary.LittleEndian, in.Prev.Index)
		writeVarBytes(&w, in.Script)
		binary.Write(&w, binary.LittleEndian, in.Sequence)
	}
	writeVarInt(&w, uint64(len(t.Out)))
	for _, o := range t.Out {
		binary.Write(&w, binary.LittleEndian, o.Value)
		writeVarBytes(&w, o.Script)
	}
	binary.Write(&w, binary.LittleEndian, t.LockTime)
	return w.Bytes()
}

// Hash is the transaction hash in internal byte order.
func (t *Tx) Hash() [32]byte { return DoubleSHA256(t.Bytes()) }

// TxID is the usual hex transaction id (byte-reversed hash).
func (t *Tx) TxID() string { return HashToID(t.Hash()) }

// HashToID / IDToHash convert between internal order and display hex.
func HashToID(h [32]byte) string {
	var r [32]byte
	for i := range h {
		r[i] = h[31-i]
	}
	return hex.EncodeToString(r[:])
}

func IDToHash(id string) ([32]byte, error) {
	var h [32]byte
	b, err := hex.DecodeString(id)
	if err != nil || len(b) != 32 {
		return h, errors.New("not a transaction id")
	}
	for i := range b {
		h[i] = b[31-i]
	}
	return h, nil
}

type reader struct {
	b   []byte
	off int
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b)-r.off { // no r.off+n: it could overflow
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	b := r.b[r.off : r.off+n]
	r.off += n
	return b
}

// takeVar reads a varint length and then that many bytes, refusing lengths
// beyond the data left (before converting to int, so a huge value from an
// untrusted server cannot wrap around).
func (r *reader) takeVar() []byte {
	n := r.varint()
	if r.err != nil {
		return nil
	}
	if n > uint64(len(r.b)-r.off) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	return r.take(int(n))
}

func (r *reader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

func (r *reader) u64() uint64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

func (r *reader) varint() uint64 {
	b := r.take(1)
	if b == nil {
		return 0
	}
	switch b[0] {
	case 0xfd:
		x := r.take(2)
		if x == nil {
			return 0
		}
		return uint64(binary.LittleEndian.Uint16(x))
	case 0xfe:
		return uint64(r.u32())
	case 0xff:
		return r.u64()
	}
	return uint64(b[0])
}

// ParseTx decodes a serialized transaction: legacy, or SegWit (BIP 144:
// marker 0, flag 1). Litecoin MWEB transactions (flag 8) are refused.
func ParseTx(b []byte) (*Tx, error) {
	r := &reader{b: b}
	t := &Tx{Version: int32(r.u32())}
	n := r.varint()
	segwit := false
	if n == 0 && r.err == nil {
		flag := r.take(1)
		if r.err == nil && flag[0] == 1 {
			segwit = true
			n = r.varint()
		} else if r.err == nil && flag[0]&8 != 0 {
			return nil, errors.New("MWEB transaction (not supported)")
		} else {
			return nil, errors.New("empty or unknown transaction format")
		}
	}
	if n > 10000 {
		return nil, errors.New("too many inputs")
	}
	if n == 0 {
		return nil, errors.New("transaction without inputs")
	}
	for i := uint64(0); i < n && r.err == nil; i++ {
		var in TxIn
		copy(in.Prev.Hash[:], r.take(32))
		in.Prev.Index = r.u32()
		in.Script = append([]byte(nil), r.takeVar()...)
		in.Sequence = r.u32()
		t.In = append(t.In, in)
	}
	m := r.varint()
	if m == 0 && r.err == nil {
		return nil, errors.New("transaction without outputs")
	}
	if m > 10000 {
		return nil, errors.New("too many outputs")
	}
	for i := uint64(0); i < m && r.err == nil; i++ {
		var o TxOut
		o.Value = int64(r.u64())
		o.Script = append([]byte(nil), r.takeVar()...)
		t.Out = append(t.Out, o)
	}
	if segwit {
		t.Witness = make([][][]byte, len(t.In))
		for i := range t.In {
			k := r.varint()
			if k > 10000 {
				return nil, errors.New("too many witness items")
			}
			for j := uint64(0); j < k && r.err == nil; j++ {
				t.Witness[i] = append(t.Witness[i], append([]byte(nil), r.takeVar()...))
			}
		}
	}
	t.LockTime = r.u32()
	if r.err != nil {
		return nil, r.err
	}
	if r.off != len(b) {
		return nil, errors.New("trailing bytes after transaction")
	}
	return t, nil
}

// removeCodeSeparators drops OP_CODESEPARATOR opcodes (not pushed data),
// as the legacy signature hash does.
func removeCodeSeparators(s []byte) []byte {
	var out []byte
	for i := 0; i < len(s); {
		op := s[i]
		n, hdr := pushLen(s, i)
		if n < 0 {
			return append(out, s[i:]...) // malformed tail: keep as is
		}
		if op == opCodeSeparator {
			i++
			continue
		}
		out = append(out, s[i:i+hdr+n]...)
		i += hdr + n
	}
	return out
}

// SigHash is the legacy signature hash of input idx with scriptCode.
func (t *Tx) SigHash(idx int, scriptCode []byte, hashType uint32) [32]byte {
	var one [32]byte
	one[0] = 1
	if idx >= len(t.In) {
		return one
	}
	base := hashType & 0x1f
	if base == 3 && idx >= len(t.Out) { // SIGHASH_SINGLE without a matching output
		return one
	}
	c := Tx{Version: t.Version, LockTime: t.LockTime}
	sc := removeCodeSeparators(scriptCode)
	anyone := hashType&0x80 != 0
	for i, in := range t.In {
		if anyone && i != idx {
			continue
		}
		n := TxIn{Prev: in.Prev, Sequence: in.Sequence}
		if i == idx {
			n.Script = sc
		} else if base == 2 || base == 3 { // NONE, SINGLE: others' sequences are zeroed
			n.Sequence = 0
		}
		c.In = append(c.In, n)
	}
	switch base {
	case 2: // NONE
	case 3: // SINGLE
		for i := 0; i <= idx; i++ {
			if i == idx {
				c.Out = append(c.Out, t.Out[i])
			} else {
				c.Out = append(c.Out, TxOut{Value: -1})
			}
		}
	default:
		c.Out = t.Out
	}
	b := c.Bytes()
	var ht [4]byte
	binary.LittleEndian.PutUint32(ht[:], hashType)
	return DoubleSHA256(append(b, ht[:]...))
}

// SigHashForkID is Bitcoin Cash's signature hash (replay-protected, BIP143
// layout; Bitcoin Cash Node script/interpreter.cpp SignatureHash with
// SCRIPT_ENABLE_SIGHASH_FORKID): it commits to the amount of the coin being
// spent. hashType must have the fork bit (0x40). SIGHASH_UTXOS (0x20) is not
// used here and is only serialized as part of the type.
func (t *Tx) SigHashForkID(idx int, scriptCode []byte, amount int64, hashType uint32) [32]byte {
	base := hashType & 0x1f
	anyone := hashType&0x80 != 0
	var hashPrevouts, hashSequence, hashOutputs [32]byte
	if !anyone {
		var w bytes.Buffer
		for _, in := range t.In {
			w.Write(in.Prev.Hash[:])
			binary.Write(&w, binary.LittleEndian, in.Prev.Index)
		}
		hashPrevouts = DoubleSHA256(w.Bytes())
	}
	if !anyone && base != 2 && base != 3 {
		var w bytes.Buffer
		for _, in := range t.In {
			binary.Write(&w, binary.LittleEndian, in.Sequence)
		}
		hashSequence = DoubleSHA256(w.Bytes())
	}
	writeOut := func(w *bytes.Buffer, o TxOut) {
		binary.Write(w, binary.LittleEndian, o.Value)
		writeVarBytes(w, o.Script)
	}
	if base != 2 && base != 3 {
		var w bytes.Buffer
		for _, o := range t.Out {
			writeOut(&w, o)
		}
		hashOutputs = DoubleSHA256(w.Bytes())
	} else if base == 3 && idx < len(t.Out) {
		var w bytes.Buffer
		writeOut(&w, t.Out[idx])
		hashOutputs = DoubleSHA256(w.Bytes())
	}
	var w bytes.Buffer
	binary.Write(&w, binary.LittleEndian, t.Version)
	w.Write(hashPrevouts[:])
	w.Write(hashSequence[:])
	w.Write(t.In[idx].Prev.Hash[:])
	binary.Write(&w, binary.LittleEndian, t.In[idx].Prev.Index)
	writeVarBytes(&w, scriptCode)
	binary.Write(&w, binary.LittleEndian, amount)
	binary.Write(&w, binary.LittleEndian, t.In[idx].Sequence)
	w.Write(hashOutputs[:])
	binary.Write(&w, binary.LittleEndian, t.LockTime)
	binary.Write(&w, binary.LittleEndian, hashType)
	return DoubleSHA256(w.Bytes())
}

// sigHashFor is the hash a signature on chain c commits to.
func (c *Chain) sigHashFor(t *Tx, idx int, scriptCode []byte, amount int64, hashType uint32) [32]byte {
	if c != nil && c.ForkID && hashType&SigHashForkID != 0 {
		return t.SigHashForkID(idx, scriptCode, amount, hashType)
	}
	return t.SigHash(idx, scriptCode, hashType)
}

// SigHashType the wallet signs with on chain c.
func (c *Chain) SigHashType() uint32 {
	if c != nil && c.ForkID {
		return SigHashAll | SigHashForkID
	}
	return SigHashAll
}
