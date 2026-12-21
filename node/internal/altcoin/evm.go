package altcoin

// Ethereum-style primitives for Base (an Ethereum layer 2): Keccak-256,
// addresses (with the EIP-55 checksum), RLP, EIP-1559 (type 2)
// transactions signed with secp256k1, and the bits of the contract ABI the
// swap contract needs. evm_test.go checks them against the ethers.js test
// vectors (MIT).

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// ---- Keccak-256 (the original Keccak padding, as Ethereum uses) ------------------------

var keccakRC = [24]uint64{
	0x0000000000000001, 0x0000000000008082, 0x800000000000808A, 0x8000000080008000,
	0x000000000000808B, 0x0000000080000001, 0x8000000080008081, 0x8000000000008009,
	0x000000000000008A, 0x0000000000000088, 0x0000000080008009, 0x000000008000000A,
	0x000000008000808B, 0x800000000000008B, 0x8000000000008089, 0x8000000000008003,
	0x8000000000008002, 0x8000000000000080, 0x000000000000800A, 0x800000008000000A,
	0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008,
}

var keccakRot = [25]uint{0, 1, 62, 28, 27, 36, 44, 6, 55, 20, 3, 10, 43, 25, 39, 41, 45, 15, 21, 8, 18, 2, 61, 56, 14}

func keccakF(a *[25]uint64) {
	var b [25]uint64
	var c, d [5]uint64
	for r := 0; r < 24; r++ {
		for x := 0; x < 5; x++ {
			c[x] = a[x] ^ a[x+5] ^ a[x+10] ^ a[x+15] ^ a[x+20]
		}
		for x := 0; x < 5; x++ {
			d[x] = c[(x+4)%5] ^ (c[(x+1)%5]<<1 | c[(x+1)%5]>>63)
		}
		for i := 0; i < 25; i++ {
			a[i] ^= d[i%5]
		}
		// rho and pi: b[y, 2x+3y] = rot(a[x, y])
		for x := 0; x < 5; x++ {
			for y := 0; y < 5; y++ {
				v, n := a[x+5*y], keccakRot[x+5*y]
				if n != 0 {
					v = v<<n | v>>(64-n)
				}
				b[y+5*((2*x+3*y)%5)] = v
			}
		}
		for y := 0; y < 5; y++ {
			for x := 0; x < 5; x++ {
				a[x+5*y] = b[x+5*y] ^ (^b[(x+1)%5+5*y] & b[(x+2)%5+5*y])
			}
		}
		a[0] ^= keccakRC[r]
	}
}

// Keccak256 hashes data with Keccak-256 (not the later SHA3-256 padding).
func Keccak256(data ...[]byte) [32]byte {
	const rate = 136
	var st [25]uint64
	var buf []byte
	for _, d := range data {
		buf = append(buf, d...)
	}
	buf = append(buf, 0x01)
	for len(buf)%rate != 0 {
		buf = append(buf, 0)
	}
	buf[len(buf)-1] |= 0x80
	for off := 0; off < len(buf); off += rate {
		for i := 0; i < rate/8; i++ {
			st[i] ^= binary.LittleEndian.Uint64(buf[off+8*i:])
		}
		keccakF(&st)
	}
	var out [32]byte
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint64(out[8*i:], st[i])
	}
	return out
}

// ---- addresses ------------------------------------------------------------------------

// EVMAddress is a 20-byte account address.
type EVMAddress [20]byte

// EVMKeyAddress is the address of a secp256k1 key: the last 20 bytes of
// Keccak-256 of its uncompressed public key (without the 0x04 prefix).
func EVMKeyAddress(pub *secp256k1.PublicKey) EVMAddress {
	h := Keccak256(pub.SerializeUncompressed()[1:])
	var a EVMAddress
	copy(a[:], h[12:])
	return a
}

// EVMAddress is this key's Base address.
func (k Key) EVMAddress() EVMAddress { return EVMKeyAddress(k.priv.PubKey()) }

// String is the EIP-55 mixed-case checksum form.
func (a EVMAddress) String() string {
	h := hex.EncodeToString(a[:])
	sum := Keccak256([]byte(h))
	out := []byte(h)
	for i, c := range out {
		if c >= 'a' && c <= 'f' && (sum[i/2]>>(4*(1-uint(i%2))))&0xf >= 8 {
			out[i] = c - 32
		}
	}
	return "0x" + string(out)
}

func (a EVMAddress) IsZero() bool { return a == EVMAddress{} }

// ParseEVMAddress reads "0x…" (40 hex digits). All-lower or all-upper
// addresses are accepted as they are; mixed case must match the EIP-55
// checksum (catches typos).
func ParseEVMAddress(s string) (EVMAddress, error) {
	var a EVMAddress
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "0x") && !strings.HasPrefix(s, "0X") {
		return a, errors.New("not a Base address (they start with 0x)")
	}
	h := s[2:]
	if len(h) != 40 {
		return a, errors.New("a Base address has 40 hex digits after 0x")
	}
	b, err := hex.DecodeString(h)
	if err != nil {
		return a, errors.New("a Base address has 40 hex digits after 0x")
	}
	copy(a[:], b)
	if h != strings.ToLower(h) && h != strings.ToUpper(h) && a.String()[2:] != h {
		return a, errors.New("Base address checksum mismatch (typo?)")
	}
	if a.IsZero() {
		return a, errors.New("that is the zero address")
	}
	return a, nil
}

// ---- RLP ----------------------------------------------------------------------------------

// rlpItem is a byte string or a list (exactly one of them).
type rlpItem struct {
	str  []byte
	list []rlpItem
	isL  bool
}

func rlpStr(b []byte) rlpItem      { return rlpItem{str: b} }
func rlpList(l ...rlpItem) rlpItem { return rlpItem{list: l, isL: true} }

// rlpUint encodes an integer as a minimal big-endian byte string.
func rlpUint(v uint64) rlpItem {
	if v == 0 {
		return rlpStr(nil)
	}
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	i := 0
	for b[i] == 0 {
		i++
	}
	return rlpStr(append([]byte(nil), b[i:]...))
}

func rlpBig(v *big.Int) rlpItem {
	if v == nil || v.Sign() == 0 {
		return rlpStr(nil)
	}
	return rlpStr(v.Bytes())
}

func rlpLen(n int, short, long byte) []byte {
	if n < 56 {
		return []byte{short + byte(n)}
	}
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(n))
	i := 0
	for b[i] == 0 {
		i++
	}
	return append([]byte{long + byte(8-i)}, b[i:]...)
}

func (it rlpItem) encode() []byte {
	if !it.isL {
		if len(it.str) == 1 && it.str[0] < 0x80 {
			return []byte{it.str[0]}
		}
		return append(rlpLen(len(it.str), 0x80, 0xb7), it.str...)
	}
	var body []byte
	for _, e := range it.list {
		body = append(body, e.encode()...)
	}
	return append(rlpLen(len(body), 0xc0, 0xf7), body...)
}

// ---- EIP-1559 transactions ------------------------------------------------------------------

// EVMTx is a type-2 (EIP-1559) transaction without an access list.
type EVMTx struct {
	ChainID   uint64
	Nonce     uint64
	TipCap    *big.Int // maxPriorityFeePerGas (wei)
	FeeCap    *big.Int // maxFeePerGas (wei)
	Gas       uint64
	To        EVMAddress
	Value     *big.Int // wei
	Data      []byte
	V         byte // y parity
	R, S      *big.Int
	signedSet bool
}

func (t *EVMTx) fields() []rlpItem {
	return []rlpItem{rlpUint(t.ChainID), rlpUint(t.Nonce), rlpBig(t.TipCap), rlpBig(t.FeeCap), rlpUint(t.Gas),
		rlpStr(t.To[:]), rlpBig(t.Value), rlpStr(t.Data), rlpList()}
}

// SigHash is what is signed: Keccak-256(0x02 || rlp(fields)).
func (t *EVMTx) SigHash() [32]byte {
	return Keccak256([]byte{2}, rlpList(t.fields()...).encode())
}

// Sign signs with k (deterministic, RFC 6979, low S).
func (t *EVMTx) Sign(k Key) {
	h := t.SigHash()
	sig := ecdsa.SignCompact(k.priv, h[:], false) // [27+recid] || R || S
	t.V = sig[0] - 27
	t.R = new(big.Int).SetBytes(sig[1:33])
	t.S = new(big.Int).SetBytes(sig[33:65])
	t.signedSet = true
}

// Raw is the signed transaction as sent to the network.
func (t *EVMTx) Raw() []byte {
	if !t.signedSet {
		panic("unsigned Base transaction")
	}
	f := append(t.fields(), rlpUint(uint64(t.V)), rlpBig(t.R), rlpBig(t.S))
	return append([]byte{2}, rlpList(f...).encode()...)
}

// Hash is the transaction id: Keccak-256 of the raw signed transaction.
func (t *EVMTx) Hash() [32]byte { return Keccak256(t.Raw()) }

// RecoverEVMSigner returns the address that signed hash with the 65-byte
// signature r || s || v (v 0/1 or 27/28): for EIP-191 messages and tests.
func RecoverEVMSigner(hash [32]byte, sig []byte) (EVMAddress, error) {
	if len(sig) != 65 {
		return EVMAddress{}, errors.New("bad signature length")
	}
	v := sig[64]
	if v >= 27 {
		v -= 27
	}
	if v > 1 {
		return EVMAddress{}, errors.New("bad signature recovery id")
	}
	c := make([]byte, 65)
	c[0] = 27 + v
	copy(c[1:], sig[:64])
	pub, _, err := ecdsa.RecoverCompact(c, hash[:])
	if err != nil {
		return EVMAddress{}, err
	}
	return EVMKeyAddress(pub), nil
}

// EIP191Hash is the hash personal_sign signs: Keccak-256 of
// "\x19Ethereum Signed Message:\n" + len + message.
func EIP191Hash(msg []byte) [32]byte {
	return Keccak256([]byte(fmt.Sprintf("\x19Ethereum Signed Message:\n%d", len(msg))), msg)
}

// ---- contract ABI (static types only) ---------------------------------------------------------

// Selector is the 4-byte function id of a signature like "transfer(address,uint256)".
func Selector(sig string) [4]byte {
	h := Keccak256([]byte(sig))
	return [4]byte(h[:4])
}

// ABIWord helpers: each argument is one 32-byte word.
func abiAddr(a EVMAddress) []byte { w := make([]byte, 32); copy(w[12:], a[:]); return w }
func abiUint(v *big.Int) []byte   { w := make([]byte, 32); v.FillBytes(w); return w }
func abiU64(v uint64) []byte      { return abiUint(new(big.Int).SetUint64(v)) }
func abiB32(b [32]byte) []byte    { return append([]byte(nil), b[:]...) }

// ABICall builds call data: selector then one word per argument
// (EVMAddress, *big.Int, uint64 or [32]byte).
func ABICall(sig string, args ...any) []byte {
	s := Selector(sig)
	out := append([]byte(nil), s[:]...)
	for _, a := range args {
		out = append(out, abiWord(a)...)
	}
	return out
}

func abiWord(a any) []byte {
	switch v := a.(type) {
	case EVMAddress:
		return abiAddr(v)
	case *big.Int:
		return abiUint(v)
	case uint64:
		return abiU64(v)
	case [32]byte:
		return abiB32(v)
	}
	panic(fmt.Sprintf("abi: unsupported %T", a))
}

// ABIEncode is abi.encode(args...) for static types (no selector).
func ABIEncode(args ...any) []byte {
	var out []byte
	for _, a := range args {
		out = append(out, abiWord(a)...)
	}
	return out
}

// ABIWords splits a return value into 32-byte words.
func ABIWords(b []byte) ([][32]byte, error) {
	if len(b)%32 != 0 {
		return nil, errors.New("bad contract reply")
	}
	w := make([][32]byte, len(b)/32)
	for i := range w {
		copy(w[i][:], b[32*i:])
	}
	return w, nil
}

// WordAddr / WordUint read words.
func WordAddr(w [32]byte) (EVMAddress, error) {
	for _, b := range w[:12] {
		if b != 0 {
			return EVMAddress{}, errors.New("bad address in contract reply")
		}
	}
	return EVMAddress(w[12:]), nil
}

func WordUint(w [32]byte) *big.Int { return new(big.Int).SetBytes(w[:]) }

// SignEIP191 signs msg as personal_sign does: 65 bytes r || s || v (27/28).
func (k Key) SignEIP191(msg []byte) []byte {
	h := EIP191Hash(msg)
	c := ecdsa.SignCompact(k.priv, h[:], false)
	return append(append([]byte(nil), c[1:]...), c[0])
}

// SignHash signs a 32-byte hash: 65 bytes r || s || v (27/28).
func (k Key) SignHash(h [32]byte) []byte {
	c := ecdsa.SignCompact(k.priv, h[:], false)
	return append(append([]byte(nil), c[1:]...), c[0])
}
