package blockchain

import (
	"math/bits"
	"sort"
)

// Fees are a market: a transaction pays whatever fee its sender chooses, miners
// fill blocks with the highest fee rate (base units per byte) first, and each
// node only relays transactions paying at least its minimum rate. Nothing about
// the fee amount is a consensus rule, except the 1 VYRN agent-registration fee.

// TxSize is the serialized size of t once signed (fields are fixed-width, so
// the size does not depend on the fee value).
func TxSize(t *Tx) int {
	vb := func(n int) int { return uvarintLen(uint64(n)) + n }
	pub, sig := len(t.PubKey), len(t.Sig)
	if pub == 0 {
		pub = 32
	}
	if sig == 0 {
		sig = 64
	}
	switch t.Kind {
	case TxTransfer: // version, kind, chain, pubkey, to, amount, fee, nonce, memo, sig
		return 2 + 4 + vb(pub) + 20 + 24 + vb(len(t.Message)) + vb(sig)
	case TxAgent, TxSpace, TxQuantum, TxLock:
		c := *t
		c.PubKey, c.Sig = make([]byte, pub), make([]byte, sig)
		return len(c.Bytes())
	}
	return len(t.Bytes())
}

func uvarintLen(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// FeeFor is the fee t needs at rate units per byte.
func FeeFor(t *Tx, rate uint64) uint64 { return uint64(TxSize(t)) * rate }

// FeeRate of t in units per byte (rounded down).
func FeeRate(t *Tx) uint64 {
	if sz := TxSize(t); sz > 0 {
		return t.Fee / uint64(sz)
	}
	return 0
}

// higherRate reports whether a pays a strictly higher fee rate than b.
func higherRate(a, b *Tx) bool {
	ah, al := bits.Mul64(a.Fee, uint64(TxSize(b)))
	bh, bl := bits.Mul64(b.Fee, uint64(TxSize(a)))
	return ah > bh || (ah == bh && al > bl)
}

// FeeEstimate is the fee rate needed to confirm within `blocks` blocks, from
// what is waiting in the mempool: if the pool fits in those blocks the node's
// minimum rate is enough, otherwise the rate of the last transaction that fits.
func (m *Mempool) FeeEstimate(blocks int) uint64 {
	if blocks < 1 {
		blocks = 1
	}
	floor := m.MinRate()
	m.mu.Lock()
	txs := make([]*Tx, 0, len(m.txs))
	for _, t := range m.txs {
		txs = append(txs, t)
	}
	m.mu.Unlock()
	sort.Slice(txs, func(i, j int) bool { return higherRate(txs[i], txs[j]) })
	room := blocks * (MaxBlockBytes - 2000)
	for _, t := range txs {
		if room -= TxSize(t); room < 0 {
			if r := FeeRate(t) + 1; r > floor {
				return r
			}
			break
		}
	}
	return floor
}
