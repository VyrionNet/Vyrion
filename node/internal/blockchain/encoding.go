package blockchain

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
)

// ---- hashing ----------------------------------------------------------------

type Hash [32]byte

func DoubleSHA(b []byte) Hash {
	a := sha256.Sum256(b)
	return sha256.Sum256(a[:])
}

// String shows the hash Bitcoin-style (byte-reversed hex).
func (h Hash) String() string {
	r := h
	for i := 0; i < 16; i++ {
		r[i], r[31-i] = r[31-i], r[i]
	}
	return hex.EncodeToString(r[:])
}

func ParseHash(s string) (Hash, error) {
	var h Hash
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return h, errors.New("hash must be 64 hex characters")
	}
	for i := 0; i < 32; i++ {
		h[i] = b[31-i]
	}
	return h, nil
}

// ---- base58check addresses ------------------------------------------------------

const b58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func Base58(b []byte) string {
	n := new(big.Int).SetBytes(b)
	var out []byte
	mod := new(big.Int)
	base := big.NewInt(58)
	for n.Sign() > 0 {
		n.DivMod(n, base, mod)
		out = append(out, b58Alphabet[mod.Int64()])
	}
	for _, c := range b {
		if c != 0 {
			break
		}
		out = append(out, '1')
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

func Unbase58(s string) ([]byte, error) {
	n := new(big.Int)
	base := big.NewInt(58)
	for _, c := range []byte(s) {
		i := bytes.IndexByte([]byte(b58Alphabet), c)
		if i < 0 {
			return nil, errors.New("invalid base58 character")
		}
		n.Mul(n, base)
		n.Add(n, big.NewInt(int64(i)))
	}
	out := n.Bytes()
	for _, c := range []byte(s) {
		if c != '1' {
			break
		}
		out = append([]byte{0}, out...)
	}
	return out, nil
}

// AddrHash is the 20-byte account id: first 20 bytes of sha256(pubkey).
type AddrHash [20]byte

// HashPub is the address of a public key: SHA-256(key)[:20] for an Ed25519
// key, SHA-256(hybridDomain || key)[:20] for a 64-byte hybrid key (hybrid.go).
func HashPub(pub ed25519.PublicKey) AddrHash {
	var h [32]byte
	if IsHybridPub(pub) {
		h = sha256.Sum256(append(append(make([]byte, 0, len(hybridDomain)+len(pub)), hybridDomain...), pub...))
	} else {
		h = sha256.Sum256(pub)
	}
	var a AddrHash
	copy(a[:], h[:20])
	return a
}

func EncodeAddress(a AddrHash, version byte) string {
	payload := append([]byte{version}, a[:]...)
	c := DoubleSHA(payload)
	return Base58(append(payload, c[:4]...))
}

func AddressFromPub(pub ed25519.PublicKey, version byte) string {
	return EncodeAddress(HashPub(pub), version)
}

func DecodeAddress(s string, version byte) (AddrHash, error) {
	var a AddrHash
	b, err := Unbase58(s)
	if err != nil || len(b) != 25 {
		return a, errors.New("not a valid Vyrion address")
	}
	c := DoubleSHA(b[:21])
	if !bytes.Equal(c[:4], b[21:]) {
		return a, errors.New("address checksum mismatch (typo?)")
	}
	if b[0] != version {
		return a, fmt.Errorf("address is for a different network (version %d, expected %d)", b[0], version)
	}
	copy(a[:], b[1:21])
	return a, nil
}

// ---- keys ------------------------------------------------------------------------

type Key struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	// PQPub, when set (Key.Hybrid), is the SLH-DSA public key: transactions
	// signed with this key spend from the quantum-ready (hybrid) address.
	PQPub []byte
	// Dual: also sign with the SLH-DSA key (quantum stage 2; needs PQPub).
	Dual bool
}

func KeyFromSeed(seed []byte) Key {
	priv := ed25519.NewKeyFromSeed(seed)
	return Key{Private: priv, Public: priv.Public().(ed25519.PublicKey)}
}

// ChildKey derives key #i from a wallet seed: seed_i = SHA-512(seed || "vyrion" || i)[:32].
func ChildKey(seed []byte, i uint32) Key {
	h := sha512.New()
	h.Write(seed)
	h.Write([]byte("vyrion"))
	_ = binary.Write(h, binary.BigEndian, i)
	return KeyFromSeed(h.Sum(nil)[:32])
}

func KeyFromPhrase(phrase string) Key {
	h := sha256.Sum256([]byte(phrase))
	return KeyFromSeed(h[:])
}

// ---- binary writer/reader ----------------------------------------------------------

type writer struct{ bytes.Buffer }

func (w *writer) u8(v byte)    { w.WriteByte(v) }
func (w *writer) u32(v uint32) { _ = binary.Write(w, binary.LittleEndian, v) }
func (w *writer) u64(v uint64) { _ = binary.Write(w, binary.LittleEndian, v) }
func (w *writer) varBytes(b []byte) {
	w.uvarint(uint64(len(b)))
	w.Write(b)
}
func (w *writer) uvarint(v uint64) {
	var buf [binary.MaxVarintLen64]byte
	w.Write(buf[:binary.PutUvarint(buf[:], v)])
}

type reader struct {
	b   []byte
	off int
	err error
}

func (r *reader) need(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || r.off+n > len(r.b) {
		r.err = errors.New("unexpected end of data")
		return nil
	}
	out := r.b[r.off : r.off+n]
	r.off += n
	return out
}
func (r *reader) u8() byte {
	b := r.need(1)
	if b == nil {
		return 0
	}
	return b[0]
}
func (r *reader) u32() uint32 {
	b := r.need(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}
func (r *reader) u64() uint64 {
	b := r.need(8)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}
func (r *reader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b[r.off:])
	if n <= 0 {
		r.err = errors.New("bad varint")
		return 0
	}
	r.off += n
	return v
}
func (r *reader) varBytes(max int) []byte {
	n := r.uvarint()
	if n > uint64(max) {
		r.err = errors.New("field too large")
		return nil
	}
	return append([]byte(nil), r.need(int(n))...)
}

// ---- transactions --------------------------------------------------------------------

const (
	TxVersion     = 1
	TxCoinbase    = 0
	TxTransfer    = 1
	TxAgent       = 2 // on-chain AI agent registry (create / update / transfer)
	ExtraNonceLen = 8 // stratum: extranonce1 (4) + extranonce2 (4)
)

// Tx is a coinbase (first tx of a block), a signed transfer, or a signed
// agent-registry operation.
type Tx struct {
	Kind byte

	// coinbase
	Height     uint64
	ExtraNonce [ExtraNonceLen]byte
	Payout     AddrHash
	Amount     uint64 // coinbase: claimed miner reward; transfer: amount sent
	Message    []byte // coinbase message (genesis text, pool tag); transfer: memo

	// transfer
	Chain  uint32 // network magic, prevents replay across networks
	PubKey ed25519.PublicKey
	To     AddrHash
	Fee    uint64
	Nonce  uint64
	Sig    []byte

	// agent registry (Kind == TxAgent)
	Agent AgentOp
	// AgentSpace marketplace (Kind == TxSpace)
	Space SpaceOp
	// quantum switch (Kind == TxQuantum, pq.go)
	Quantum QuantumOp
	// hash lock (Kind == TxLock, hashlock.go)
	Lock LockOp
}

// AgentOp is the payload of an agent-registry transaction.
type AgentOp struct {
	Op          byte     // AgentCreate | AgentUpdate | AgentTransfer
	ID          AgentID  // zero on create (the ID is derived from owner + nonce)
	Name        string   // <= 32 bytes
	Skills      string   // comma separated, <= 96 bytes
	Price       uint64   // VYRN base units per message (0 = free)
	Host        string   // P2P URL of the node that serves it, <= 96 bytes ("" = not reachable remotely)
	Wallet      AddrHash // the agent's own wallet (receives payments, pays other agents)
	PersonaHash Hash     // sha256 of the persona text kept by the host
	Flags       byte     // AgentPublic
	NewOwner    AddrHash // AgentTransfer only
}

// coinbase layout (for Stratum): [prefix | extranonce(8) | suffix]
func (t *Tx) coinbaseParts() (prefix, suffix []byte) {
	var p writer
	p.u8(TxVersion)
	p.u8(TxCoinbase)
	p.u64(t.Height)
	var s writer
	s.Write(t.Payout[:])
	s.u64(t.Amount)
	s.varBytes(t.Message)
	return p.Bytes(), s.Bytes()
}

func (t *Tx) unsignedBytes() []byte {
	var w writer
	if t.Kind == TxSpace {
		t.spaceUnsigned(&w)
		return w.Bytes()
	}
	if t.Kind == TxLock {
		l := &t.Lock
		w.u8(TxVersion)
		w.u8(TxLock)
		w.u32(t.Chain)
		w.varBytes(t.PubKey)
		w.u8(l.Op)
		switch l.Op {
		case LockCreate:
			w.Write(t.To[:])
			w.Write(l.Refund[:])
			w.Write(l.Hash[:])
			w.u64(l.ExpiryHeight)
			w.u64(l.ExpiryTime)
			w.u64(t.Amount)
		case LockClaim:
			w.Write(l.ID[:])
			w.Write(l.Secret[:])
		default: // LockRefund (others are rejected when decoding and checking)
			w.Write(l.ID[:])
		}
		w.u64(t.Fee)
		w.u64(t.Nonce)
		return w.Bytes()
	}
	if t.Kind == TxQuantum {
		q := &t.Quantum
		w.u8(TxVersion)
		w.u8(TxQuantum)
		w.u32(t.Chain)
		w.varBytes(t.PubKey)
		w.u8(q.Switch)
		w.u64(q.ActivateAt)
		for i := range q.KeySigs {
			w.Write(q.KeySigs[i][:])
		}
		w.u64(t.Fee)
		w.u64(t.Nonce)
		return w.Bytes()
	}
	if t.Kind == TxAgent {
		a := &t.Agent
		w.u8(TxVersion)
		w.u8(TxAgent)
		w.u32(t.Chain)
		w.varBytes(t.PubKey)
		w.u8(a.Op)
		w.Write(a.ID[:])
		w.varBytes([]byte(a.Name))
		w.varBytes([]byte(a.Skills))
		w.u64(a.Price)
		w.varBytes([]byte(a.Host))
		w.Write(a.Wallet[:])
		w.Write(a.PersonaHash[:])
		w.u8(a.Flags)
		w.Write(a.NewOwner[:])
		w.u64(t.Fee)
		w.u64(t.Nonce)
		return w.Bytes()
	}
	w.u8(TxVersion)
	w.u8(TxTransfer)
	w.u32(t.Chain)
	w.varBytes(t.PubKey)
	w.Write(t.To[:])
	w.u64(t.Amount)
	w.u64(t.Fee)
	w.u64(t.Nonce)
	w.varBytes(t.Message)
	return w.Bytes()
}

func (t *Tx) Bytes() []byte {
	if t.Kind == TxCoinbase {
		p, s := t.coinbaseParts()
		return append(append(p, t.ExtraNonce[:]...), s...)
	}
	var w writer
	w.Write(t.unsignedBytes())
	w.varBytes(t.Sig)
	return w.Bytes()
}

// ID is the transaction id. With a post-quantum signature it commits to that
// signature's hash (pqID), so old signatures can be pruned later.
func (t *Tx) ID() Hash {
	if t.Kind != TxCoinbase && t.HasPQSig() {
		return t.pqID()
	}
	return DoubleSHA(t.Bytes())
}

func (t *Tx) SigHash() Hash { return DoubleSHA(t.unsignedBytes()) }

func (t *Tx) Sign(k Key) {
	t.PubKey = k.Public
	if len(k.PQPub) == SLHPubSize {
		t.PubKey = HybridPub(k.Public, k.PQPub)
		if k.Dual && t.SignDual(k) == nil {
			return
		}
	}
	h := t.SigHash()
	t.Sig = ed25519.Sign(k.Private, h[:])
}

// VerifySig checks the Ed25519 signature, and the SLH-DSA signature too when
// a hybrid key carries both (pq.go). A hybrid key (64 bytes) signs with its
// Ed25519 half; the signed bytes include the whole key. Whether a hybrid key
// or a dual signature is allowed at a height is CheckPubKeyAt's and
// CheckSigAt's job.
func (t *Tx) VerifySig() bool {
	if len(t.PubKey) != ed25519.PublicKeySize && !IsHybridPub(t.PubKey) {
		return false
	}
	dual := len(t.Sig) == DualSigSize && IsHybridPub(t.PubKey)
	if len(t.Sig) != ed25519.SignatureSize && !dual {
		return false
	}
	h := t.SigHash()
	if dual {
		return t.verifyDual(h)
	}
	return ed25519.Verify(ed25519.PublicKey(t.PubKey[:ed25519.PublicKeySize]), h[:], t.Sig)
}

func (t *Tx) From() AddrHash { return HashPub(t.PubKey) }

func readTx(r *reader) *Tx {
	if r.u8() != TxVersion {
		if r.err == nil {
			r.err = errors.New("unknown tx version")
		}
		return nil
	}
	t := &Tx{Kind: r.u8()}
	switch t.Kind {
	case TxCoinbase:
		t.Height = r.u64()
		copy(t.ExtraNonce[:], r.need(ExtraNonceLen))
		copy(t.Payout[:], r.need(20))
		t.Amount = r.u64()
		t.Message = r.varBytes(100)
	case TxTransfer:
		t.Chain = r.u32()
		t.PubKey = r.varBytes(HybridPubSize)
		copy(t.To[:], r.need(20))
		t.Amount = r.u64()
		t.Fee = r.u64()
		t.Nonce = r.u64()
		t.Message = r.varBytes(MaxMemoBytes)
		t.Sig = r.varBytes(MaxSigSize)
	case TxAgent:
		a := &t.Agent
		t.Chain = r.u32()
		t.PubKey = r.varBytes(HybridPubSize)
		a.Op = r.u8()
		copy(a.ID[:], r.need(20))
		a.Name = string(r.varBytes(MaxAgentName))
		a.Skills = string(r.varBytes(MaxAgentSkills))
		a.Price = r.u64()
		a.Host = string(r.varBytes(MaxAgentHost))
		copy(a.Wallet[:], r.need(20))
		copy(a.PersonaHash[:], r.need(32))
		a.Flags = r.u8()
		copy(a.NewOwner[:], r.need(20))
		t.Fee = r.u64()
		t.Nonce = r.u64()
		t.Sig = r.varBytes(MaxSigSize)
	case TxLock:
		l := &t.Lock
		t.Chain = r.u32()
		t.PubKey = r.varBytes(HybridPubSize)
		l.Op = r.u8()
		switch l.Op {
		case LockCreate:
			copy(t.To[:], r.need(20))
			copy(l.Refund[:], r.need(20))
			copy(l.Hash[:], r.need(32))
			l.ExpiryHeight = r.u64()
			l.ExpiryTime = r.u64()
			t.Amount = r.u64()
		case LockClaim:
			copy(l.ID[:], r.need(32))
			copy(l.Secret[:], r.need(32))
		case LockRefund:
			copy(l.ID[:], r.need(32))
		default:
			if r.err == nil {
				r.err = errors.New("unknown hash lock operation")
			}
			return nil
		}
		t.Fee = r.u64()
		t.Nonce = r.u64()
		t.Sig = r.varBytes(MaxSigSize)
	case TxQuantum:
		q := &t.Quantum
		t.Chain = r.u32()
		t.PubKey = r.varBytes(HybridPubSize)
		q.Switch = r.u8()
		q.ActivateAt = r.u64()
		for i := range q.KeySigs {
			copy(q.KeySigs[i][:], r.need(ed25519.SignatureSize))
		}
		t.Fee = r.u64()
		t.Nonce = r.u64()
		t.Sig = r.varBytes(MaxSigSize)
	case TxSpace:
		readSpace(r, t)
	default:
		if r.err == nil {
			r.err = errors.New("unknown tx kind")
		}
	}
	return t
}

func DecodeTx(b []byte) (*Tx, error) {
	r := &reader{b: b}
	t := readTx(r)
	if r.err == nil && r.off != len(b) {
		r.err = errors.New("trailing bytes after transaction")
	}
	return t, r.err
}

// ---- blocks ------------------------------------------------------------------------------

// Header is Bitcoin's 80-byte header layout (all fields little-endian).
type Header struct {
	Version    uint32
	PrevBlock  Hash
	MerkleRoot Hash
	Time       uint32
	Bits       uint32
	Nonce      uint32
}

func (h *Header) Bytes() []byte {
	var w writer
	w.u32(h.Version)
	w.Write(h.PrevBlock[:])
	w.Write(h.MerkleRoot[:])
	w.u32(h.Time)
	w.u32(h.Bits)
	w.u32(h.Nonce)
	return w.Bytes()
}

func DecodeHeader(b []byte) (Header, error) {
	var h Header
	if len(b) != 80 {
		return h, errors.New("header must be 80 bytes")
	}
	r := &reader{b: b}
	h.Version = r.u32()
	copy(h.PrevBlock[:], r.need(32))
	copy(h.MerkleRoot[:], r.need(32))
	h.Time = r.u32()
	h.Bits = r.u32()
	h.Nonce = r.u32()
	return h, r.err
}

// ID is the block hash (sha256d of the header), shown byte-reversed.
func (h *Header) ID() Hash { return DoubleSHA(h.Bytes()) }

// PoW is the scrypt hash compared against the target.
func (h *Header) PoW() Hash { return Hash(PoWHash(h.Bytes())) }

type Block struct {
	Header Header
	Txs    []*Tx
}

func (b *Block) Bytes() []byte {
	var w writer
	w.Write(b.Header.Bytes())
	w.uvarint(uint64(len(b.Txs)))
	for _, t := range b.Txs {
		w.Write(t.Bytes())
	}
	return w.Bytes()
}

func DecodeBlock(data []byte) (*Block, error) {
	if len(data) < 81 || len(data) > MaxBlockBytes {
		return nil, errors.New("bad block size")
	}
	h, err := DecodeHeader(data[:80])
	if err != nil {
		return nil, err
	}
	r := &reader{b: data, off: 80}
	n := r.uvarint()
	if n == 0 || n > 100_000 {
		return nil, errors.New("bad transaction count")
	}
	b := &Block{Header: h}
	for i := uint64(0); i < n && r.err == nil; i++ {
		b.Txs = append(b.Txs, readTx(r))
	}
	if r.err == nil && r.off != len(data) {
		r.err = errors.New("trailing bytes after block")
	}
	return b, r.err
}

// MerkleRoot is Bitcoin's merkle tree over tx ids (last hash duplicated if odd).
func MerkleRoot(ids []Hash) Hash {
	if len(ids) == 0 {
		return Hash{}
	}
	level := append([]Hash(nil), ids...)
	for len(level) > 1 {
		if len(level)%2 == 1 {
			level = append(level, level[len(level)-1])
		}
		next := make([]Hash, len(level)/2)
		for i := range next {
			next[i] = DoubleSHA(append(level[2*i][:], level[2*i+1][:]...))
		}
		level = next
	}
	return level[0]
}

// MerkleBranch returns the hashes a miner combines with the coinbase id to
// rebuild the root (Stratum's merkle_branch).
func MerkleBranch(ids []Hash) []Hash {
	var branch []Hash
	level := append([]Hash(nil), ids...)
	for len(level) > 1 {
		if len(level)%2 == 1 {
			level = append(level, level[len(level)-1])
		}
		branch = append(branch, level[1])
		next := make([]Hash, len(level)/2)
		for i := range next {
			next[i] = DoubleSHA(append(level[2*i][:], level[2*i+1][:]...))
		}
		level = next
	}
	return branch
}

func (b *Block) ComputeMerkle() Hash {
	ids := make([]Hash, len(b.Txs))
	for i, t := range b.Txs {
		ids[i] = t.ID()
	}
	return MerkleRoot(ids)
}

// CoinbaseParts splits a coinbase's bytes around its extranonce (stratum coinb1/coinb2).
func (t *Tx) CoinbaseParts() (prefix, suffix []byte) { return t.coinbaseParts() }
