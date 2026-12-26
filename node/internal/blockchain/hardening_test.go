package blockchain

import (
	"fmt"
	"testing"
)

// Many zero-balance signers racing to settle one lock: the mempool keeps a
// single settlement, so they can neither fill the pool nor stall templates.
func TestLockSettlementFloodKeepsOne(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, int(Regtest.LockHeight)+1)
	secret, hash := secretPair("flood")
	lk := lockTx(alice, 0, bobA, aliceA, 2*Coin, hash, f.c.Height()+20, f.mtp()+3600)
	if err := f.inBlock(t, lk); err != nil {
		t.Fatal(err)
	}
	if err := f.mp.Add(send(alice, bobA, Coin, 1)); err != nil {
		t.Fatal(err)
	}
	accepted := 0
	for i := 0; i < 300; i++ {
		k := KeyFromPhrase(fmt.Sprint("flood-signer", i))
		if f.mp.Add(claimTx(k, 0, lk.ID(), secret, 50_000)) == nil {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("%d settlements of one lock accepted, want 1", accepted)
	}
	if f.mp.Size() != 2 {
		t.Fatalf("mempool holds %d txs, want 2", f.mp.Size())
	}
	tpl := f.c.NewTemplate(aliceA, nil, f.mp)
	if len(tpl.Txs) != 2 {
		t.Fatalf("template has %d txs, want the transfer and one claim", len(tpl.Txs))
	}
	f.mine(t, aliceA, 1)
	if l, _, _, _ := f.c.Lock(lk.ID()); l.Status != LockClaimed {
		t.Fatal("lock not claimed")
	}
}

// A claim whose fee would take a large part of the lock is not relayed.
func TestLockSettlementFeeCap(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, int(Regtest.LockHeight)+1)
	secret, hash := secretPair("cap")
	lk := lockTx(alice, 0, bobA, aliceA, 2*Coin, hash, f.c.Height()+20, f.mtp()+3600)
	if err := f.inBlock(t, lk); err != nil {
		t.Fatal(err)
	}
	greedy := claimTx(carol, 0, lk.ID(), secret, 2*Coin-1)
	if err := f.mp.Add(greedy); err == nil {
		t.Fatal("a claim paying almost the whole lock as fee was accepted")
	}
	fair := claimTx(carol, 0, lk.ID(), secret, 50_000)
	if err := f.mp.Add(fair); err != nil {
		t.Fatal(err)
	}
	if c := LockSpendFeeCap(TxSize(fair), 2*Coin, MinRelayFeeRate); c < 2*uint64(TxSize(fair))*MinRelayFeeRate || c > Coin/5 {
		t.Fatalf("cap %d out of range", c)
	}
	// Tiny lock: the cap never falls below twice the relay floor.
	if c := LockSpendFeeCap(8000, MinLockAmount, MinRelayFeeRate); c < 2*8000*MinRelayFeeRate {
		t.Fatalf("cap %d below the relay floor", c)
	}
}
