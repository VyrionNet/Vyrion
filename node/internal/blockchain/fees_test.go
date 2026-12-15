package blockchain

import "testing"

func TestTxSizeMatchesEncoding(t *testing.T) {
	k := KeyFromSeed(make([]byte, 32))
	for _, memo := range []string{"", "x", string(make([]byte, MaxMemoBytes))} {
		tx := &Tx{Kind: TxTransfer, Chain: 1, Amount: 5, Fee: 123456789, Nonce: 300, Message: []byte(memo)}
		before := TxSize(tx)
		tx.Sign(k)
		if got := len(tx.Bytes()); got != before || TxSize(tx) != got {
			t.Fatalf("memo %d: TxSize %d/%d, encoded %d", len(memo), before, TxSize(tx), got)
		}
	}
	a := &Tx{Kind: TxAgent, Chain: 1, Fee: AgentCreateFee, Agent: AgentOp{Op: AgentCreate, Name: "Ava", Host: "http://x"}}
	before := TxSize(a)
	a.Sign(k)
	if before != len(a.Bytes()) {
		t.Fatalf("agent: %d vs %d", before, len(a.Bytes()))
	}
}

func TestMempoolFeeMarket(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, 2)
	f.mine(t, bobA, CoinbaseMaturity+2)
	mp := f.mp
	carol := HashPub(KeyFromPhrase("carol").Public)
	pay := func(k Key, nonce, fee uint64) error {
		tx := &Tx{Kind: TxTransfer, Chain: Regtest.Magic, To: carol, Amount: 1, Fee: fee, Nonce: nonce}
		tx.Sign(k)
		return mp.Add(tx)
	}
	min := FeeFor(&Tx{Kind: TxTransfer}, MinRelayFeeRate)
	if err := pay(alice, 0, min-1); err == nil {
		t.Fatal("fee below the relay minimum accepted")
	}
	if err := pay(alice, 0, min); err != nil {
		t.Fatalf("minimum fee refused: %v", err)
	}
	if err := pay(bob, 0, min*50); err != nil {
		t.Fatal(err)
	}
	// a replacement needs +10% and at least another relay fee
	if err := pay(alice, 0, min+min/2); err == nil {
		t.Fatal("cheap replacement accepted")
	}
	if err := pay(alice, 0, 2*min); err != nil {
		t.Fatalf("replacement refused: %v", err)
	}
	f.c.mu.RLock()
	sel := mp.selectFor(f.c.state, MaxBlockBytes)
	f.c.mu.RUnlock()
	if len(sel) != 2 || sel[0].Fee != min*50 {
		t.Fatalf("selection not by fee rate: %+v", sel)
	}
	if got := mp.FeeEstimate(1); got != MinRelayFeeRate {
		t.Fatalf("estimate with a near-empty pool = %d", got)
	}
	mp.SetMinRate(100)
	if err := pay(bob, 1, min); err == nil {
		t.Fatal("node minimum not applied")
	}
	// fees are not consensus: a block may carry a low-fee transaction
	mp.SetMinRate(0)
	if err := pay(bob, 1, 0); err != nil {
		t.Fatalf("zero-fee tx with zero node minimum: %v", err)
	}
	blk := f.mine(t, aliceA, 1)[0]
	if len(blk.Txs) != 4 {
		t.Fatalf("block has %d txs", len(blk.Txs))
	}
}
