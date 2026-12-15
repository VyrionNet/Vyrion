package blockchain

import (
	"reflect"
	"testing"
	"time"
)

// stateSnapshot captures everything consensus state and indexes hold.
func stateSnapshot(c *Chain) (map[AddrHash]Account, StateInfo, map[Hash]TxLoc, map[AddrHash][]Hash, map[uint64][]credit) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	accts := map[AddrHash]Account{}
	for a, v := range c.state.Accounts {
		if *v != (Account{}) {
			accts[a] = *v
		}
	}
	tx := map[Hash]TxLoc{}
	for k, v := range c.txIndex {
		tx[k] = v
	}
	at := map[AddrHash][]Hash{}
	for k, v := range c.addrTxs {
		at[k] = append([]Hash(nil), v...)
	}
	ul := map[uint64][]credit{}
	for k, v := range c.state.unlocks {
		if len(v) > 0 {
			ul[k] = append([]credit(nil), v...)
		}
	}
	s := c.state
	return accts, StateInfo{s.Height, s.Minted, s.DevPaid, s.Liquidity, s.PoIAllowance, s.Fees, s.TxCount, 0}, tx, at, ul
}

// Undo-based reorgs must leave exactly the state a full rebuild would.
func TestReorgUndoMatchesRebuild(t *testing.T) {
	a := newFixture(t, "")
	b := newFixture(t, "")
	shared := a.mine(t, aliceA, CoinbaseMaturity+3)
	b.now = a.now
	for _, blk := range shared {
		if _, err := b.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	// fork A: transfers alice->bob; fork B: different miner, other transfers
	a.mp.Add(send(alice, bobA, 3*Coin, 0))
	a.mine(t, aliceA, 2)
	b.mp.Add(send(alice, bobA, 7*Coin, 0))
	b.mp.Add(send(alice, bobA, 1*Coin, 1))
	bFork := b.mine(t, bobA, 4)
	for _, blk := range bFork {
		if _, err := a.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if a.c.Tip().Hash != b.c.Tip().Hash {
		t.Fatalf("A should be on B's chain: A h=%d B h=%d", a.c.Height(), b.c.Height())
	}
	gotA, infoA, txA, atA, ulA := stateSnapshot(a.c)
	a.c.mu.Lock()
	if _, err := a.c.rebuild(a.c.best); err != nil {
		t.Fatal(err)
	}
	a.c.mu.Unlock()
	wantA, winfo, wtx, wat, wul := stateSnapshot(a.c)
	if !reflect.DeepEqual(gotA, wantA) || infoA != winfo || !reflect.DeepEqual(txA, wtx) || !reflect.DeepEqual(atA, wat) || !reflect.DeepEqual(ulA, wul) {
		t.Fatalf("undo reorg state differs from rebuild\naccts %v\nvs    %v\ninfo %+v vs %+v", gotA, wantA, infoA, winfo)
	}
	if a.c.Account(bobA).Balance != b.c.Account(bobA).Balance {
		t.Fatal("balances differ between nodes")
	}
}

// A reorg onto a branch with an invalid block must restore the old chain intact.
func TestReorgInvalidBranchRestores(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, CoinbaseMaturity+2)
	fork := f.c.Tip()
	f.mp.Add(send(alice, bobA, 2*Coin, 0))
	f.mine(t, aliceA, 2)
	before, binfo, btx, bat, bul := stateSnapshot(f.c)
	tip := f.c.Tip().Hash

	// Build a heavier side branch from fork whose 2nd block overspends.
	prev := fork
	ts := f.now
	for i := 0; i < 3; i++ {
		ts = ts.Add(60 * time.Second)
		cb := &Tx{Kind: TxCoinbase, Height: prev.Height + 1, Payout: bobA}
		txs := []*Tx{cb}
		if i == 1 {
			txs = append(txs, send(bob, aliceA, 1000*Coin, 0)) // bob has nothing spendable
		}
		blk := &Block{Header: Header{Version: 1, PrevBlock: prev.Hash, Time: uint32(ts.Unix()), Bits: f.c.P.PowLimitBits}, Txs: txs}
		blk.Header.MerkleRoot = blk.ComputeMerkle()
		mineHeader(blk)
		f.c.ProcessBlock(blk.Bytes())
		prev = f.c.Node(blk.Header.ID())
		if prev == nil {
			break
		}
	}
	after, ainfo, atx, aat, aul := stateSnapshot(f.c)
	if f.c.Tip().Hash != tip || !reflect.DeepEqual(before, after) || binfo != ainfo ||
		!reflect.DeepEqual(btx, atx) || !reflect.DeepEqual(bat, aat) || !reflect.DeepEqual(bul, aul) {
		t.Fatal("old chain not restored after failed reorg")
	}
}
