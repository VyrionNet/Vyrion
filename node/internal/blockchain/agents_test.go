package blockchain

import (
	"crypto/sha256"
	"strings"
	"testing"
)

func agentTx(k Key, nonce uint64, op AgentOp, fee uint64) *Tx {
	t := &Tx{Kind: TxAgent, Chain: Regtest.Magic, Fee: fee, Nonce: nonce, Agent: op}
	t.Sign(k)
	return t
}

func createOp(name string, wallet AddrHash) AgentOp {
	return AgentOp{Op: AgentCreate, Name: name, Skills: "research, markets", Price: Coin / 100,
		Host: "http://203.0.113.5:9737", Wallet: wallet, PersonaHash: sha256.Sum256([]byte("persona")), Flags: AgentPublic}
}

func TestAgentRegistryLifecycle(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, CoinbaseMaturity+2)
	walletKey := KeyFromPhrase("agent wallet")
	wallet := HashPub(walletKey.Public)

	// Fee below 1 VYRN is refused for a create.
	if err := f.mp.Add(agentTx(alice, 0, createOp("Ava", wallet), testFee)); err == nil || !strings.Contains(err.Error(), "fee") {
		t.Fatalf("cheap create accepted: %v", err)
	}
	create := agentTx(alice, 0, createOp("Ava", wallet), AgentCreateFee)
	if err := f.mp.Add(create); err != nil {
		t.Fatal(err)
	}
	id := NewAgentID(aliceA, 0)
	// An update in the same pending chain (create + update in one block).
	up := createOp("Ava v2", wallet)
	up.Op, up.ID, up.Price = AgentUpdate, id, 0
	if err := f.mp.Add(agentTx(alice, 1, up, testFee)); err != nil {
		t.Fatal(err)
	}
	// Bob cannot update Alice's agent.
	bad := up
	bad.Name = "hijack"
	if err := f.mp.Add(agentTx(bob, 0, bad, testFee)); err == nil {
		t.Fatal("non-owner update accepted")
	}
	balBefore := f.c.Account(aliceA).Available()
	blocks := f.mine(t, aliceA, 1)
	if len(blocks[0].Txs) != 3 {
		t.Fatalf("block should carry create + update, has %d txs", len(blocks[0].Txs))
	}
	r, ok := f.c.Agent(id)
	if !ok || r.Name != "Ava v2" || r.Owner != aliceA || r.Price != 0 || r.Wallet != wallet || !r.Public() {
		t.Fatalf("registry %+v", r)
	}
	_ = balBefore

	// Transfer ownership to Bob, then only Bob can update.
	tr := AgentOp{Op: AgentTransfer, ID: id, NewOwner: bobA}
	if err := f.mp.Add(agentTx(alice, 2, tr, testFee)); err != nil {
		t.Fatal(err)
	}
	f.mine(t, aliceA, 1)
	if r, _ := f.c.Agent(id); r.Owner != bobA {
		t.Fatal("ownership not transferred")
	}
	up2 := up
	up2.Name = "Alice again"
	if err := f.mp.Add(agentTx(alice, 3, up2, testFee)); err == nil {
		t.Fatal("old owner can still update")
	}
	if len(f.c.Agents()) != 1 {
		t.Fatal("directory")
	}

	// Invalid agent fields are rejected statelessly.
	for _, op := range []AgentOp{
		{Op: AgentCreate, Name: "", Wallet: wallet},
		{Op: AgentCreate, Name: strings.Repeat("x", 33), Wallet: wallet},
		{Op: AgentCreate, Name: "ok", Wallet: wallet, Host: "ftp://x"},
		{Op: AgentCreate, Name: "ok"},
		{Op: 9, Name: "ok", Wallet: wallet},
	} {
		if err := CheckTxStateless(Regtest, agentTx(alice, 9, op, AgentCreateFee)); err == nil {
			t.Fatalf("invalid op accepted: %+v", op)
		}
	}
	// Encoding round trip.
	dec, err := DecodeTx(create.Bytes())
	if err != nil || dec.ID() != create.ID() || dec.Agent.Name != "Ava" || !dec.VerifySig() {
		t.Fatalf("round trip: %v", err)
	}
}

func TestAgentRegistryReorgUndo(t *testing.T) {
	a := newFixture(t, "")
	b := newFixture(t, "")
	shared := a.mine(t, aliceA, CoinbaseMaturity+2)
	b.now = a.now
	for _, blk := range shared {
		if _, err := b.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	w := HashPub(KeyFromPhrase("w").Public)
	a.mp.Add(agentTx(alice, 0, createOp("Fork A agent", w), AgentCreateFee))
	a.mine(t, aliceA, 1)
	id := NewAgentID(aliceA, 0)
	if _, ok := a.c.Agent(id); !ok {
		t.Fatal("agent missing on A")
	}
	for _, blk := range b.mine(t, bobA, 3) {
		if _, err := a.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := a.c.Agent(id); ok {
		t.Fatal("agent from the orphaned fork must disappear after the reorg")
	}
	if a.c.Tip().Hash != b.c.Tip().Hash {
		t.Fatal("no reorg")
	}
}
