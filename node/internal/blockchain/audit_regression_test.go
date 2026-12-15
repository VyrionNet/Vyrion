package blockchain

import (
	"fmt"
	"testing"
	"time"
)

// F-1: CVE-2012-2459-style merkle mutation. A block with its last tx
// duplicated has the same merkle root and header hash. If a node sees the
// mutated copy first, it marks the header hash invalid and then refuses the
// honest block as a duplicate -> chain split.
func TestAuditMerkleMutation(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, CoinbaseMaturity+2)
	f.mp.Add(send(alice, bobA, Coin, 0))
	f.mp.Add(send(alice, bobA, Coin, 1)) // 3 txs total: cb, t0, t1 (odd)
	f.now = f.now.Add(60 * time.Second)
	good := f.c.MineBlock(aliceA, f.mp, 1<<22)
	if len(good.Txs) != 3 {
		t.Fatalf("need 3 txs, have %d", len(good.Txs))
	}
	mut := &Block{Header: good.Header, Txs: append(append([]*Tx{}, good.Txs...), good.Txs[2])}
	if mut.ComputeMerkle() != good.Header.MerkleRoot {
		t.Fatal("mutation should keep the merkle root")
	}
	_, errMut := f.c.ProcessBlock(mut.Bytes())
	ok, errGood := f.c.ProcessBlock(good.Bytes())
	t.Logf("mutated: %v | honest block afterwards: accepted=%v err=%v", errMut, ok, errGood)
	if !ok {
		t.Errorf("VULNERABLE: honest block rejected after mutated copy (%v)", errGood)
	}
}

// F-2: blocks forking far below the tip are accepted and stored (no max fork
// depth / checkpoint), so cheap min-difficulty side chains can fill memory and disk.
func TestAuditDeepForkStored(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, MaxForkDepth+20)
	g := f.c.NodeAt(0)
	b := &Block{Header: Header{Version: 1, PrevBlock: g.Hash, Time: uint32(f.now.Unix()), Bits: f.c.P.PowLimitBits},
		Txs: []*Tx{{Kind: TxCoinbase, Height: 1, Payout: bobA}}}
	b.Header.MerkleRoot = b.ComputeMerkle()
	mineHeader(b)
	_, err := f.c.ProcessBlock(b.Bytes())
	stored := f.c.Node(b.Header.ID()) != nil
	t.Logf("fork at height 1 while tip=%d: err=%v stored=%v", f.c.Height(), err, stored)
	if stored {
		t.Errorf("VULNERABLE: deep fork block stored (tip %d, fork point 0)", f.c.Height())
	}
}

// F-5: Mempool.Add rebuilds the per-sender index over the whole pool, so
// Revalidate (run on every new block) is quadratic in mempool size.
func TestAuditMempoolQuadratic(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, CoinbaseMaturity+2)
	keys := make([]Key, 0, 4000)
	for i := 0; i < 4000; i++ {
		keys = append(keys, KeyFromPhrase(fmt.Sprint("spam", i)))
	}
	// fund spam keys in a few blocks
	nonce := uint64(0)
	for i, k := range keys {
		if err := f.mp.Add(send(alice, HashPub(k.Public), 1000*testFee, nonce)); err != nil {
			t.Fatal(i, err)
		}
		nonce++
		if f.mp.Size() >= MaxPendingPerTx {
			f.mine(t, aliceA, 1)
		}
	}
	f.mine(t, aliceA, 2)
	for _, k := range keys {
		f.mp.Add(send(k, aliceA, testFee, 0))
	}
	n := f.mp.Size()
	start := time.Now()
	f.mp.Revalidate()
	el := time.Since(start)
	t.Logf("Revalidate with %d pending txs took %v", n, el)
	if el > 500*time.Millisecond {
		t.Errorf("VULNERABLE: revalidation too slow (%v for %d txs)", el, n)
	}
}
