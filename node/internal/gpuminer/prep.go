// Package gpuminer is Vyrion's built-in GPU miner: an OpenCL scrypt kernel
// (scrypt.cl) driven from Go without cgo. It mines the node's own block
// templates directly (no Stratum round trip), checks every GPU result on the
// CPU, auto-tunes each card, and keeps a feed of real miner events for the
// wallet's live view.
package gpuminer

import (
	"crypto/sha256"
	_ "embed"
	"encoding"
	"encoding/binary"
	"math/big"
)

//go:embed scrypt.cl
var kernelSource string

// headerWords returns the 80-byte header as 20 big-endian words (the form
// SHA-256 consumes). Word 19 holds the nonce and is replaced on the GPU.
func headerWords(hdr []byte) [20]uint32 {
	var w [20]uint32
	for i := range w {
		w[i] = binary.BigEndian.Uint32(hdr[i*4:])
	}
	return w
}

// midstate is the SHA-256 state after the first 64 header bytes.
func midstate(hdr []byte) [8]uint32 {
	h := sha256.New()
	h.Write(hdr[:64])
	st, _ := h.(encoding.BinaryMarshaler).MarshalBinary() // "sha\x03" + 8 state words + …
	var m [8]uint32
	for i := range m {
		m[i] = binary.BigEndian.Uint32(st[4+i*4:])
	}
	return m
}

// splitTarget returns the top 64 bits of a 256-bit target as (hi, lo) words.
func splitTarget(t *big.Int) (hi, lo uint32) {
	if t.Sign() <= 0 {
		return 0, 0
	}
	if t.BitLen() > 256 {
		return ^uint32(0), ^uint32(0)
	}
	top := new(big.Int).Rsh(t, 192).Uint64()
	return uint32(top >> 32), uint32(top)
}
