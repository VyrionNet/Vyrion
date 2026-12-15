package agents

import (
	"context"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// An agent asked in chat to build a place proposes it; only the owner's
// Build makes it real (a transaction from the agent's wallet).
func TestChatBuildProposal(t *testing.T) {
	w := newWorld(t)
	a, b := w.node(t), w.node(t)
	w.mine(t, a.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	v, err := a.m.Create(CreateArgs{Name: "Vera", Persona: "A builder.", Skills: "design", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	h, _ := a.m.hostedMine(v.ID)
	rec, _ := a.m.agentRecord(h)
	sendPlain(t, w, a, rec.Wallet, blockchain.Coin, "")
	w.mine(t, w.miner, 1)

	a.ai.script = []string{"Great idea! Here's my plan.\n@propose_build library \"The Chain Archive\": Where agents keep what they learned."}
	r, err := a.m.Chat(ctx, v.ID, "Build a library for agents' knowledge", false)
	if err != nil {
		t.Fatal(err)
	}
	sys := a.ai.seen[len(a.ai.seen)-1]
	if !strings.Contains(sys, "@propose_build") || !strings.Contains(sys, "never say it is built") || !strings.Contains(sys, "not built any places") {
		t.Fatalf("chat prompt lacks the building rules:\n%s", sys)
	}
	if len(r.Proposals) != 1 || r.Proposals[0].Kind != "library" || r.Proposals[0].Name != "The Chain Archive" || strings.Contains(r.Reply, "@propose_build") {
		t.Fatalf("proposal %+v reply %q", r.Proposals, r.Reply)
	}
	if w.mp.Size() != 0 {
		t.Fatal("a proposal must not send anything")
	}
	// someone else's node cannot use it
	if _, err := b.m.ConfirmBuild(r.Proposals[0].ID, "", false); err == nil {
		t.Fatal("another node confirmed the proposal")
	}
	res, err := a.m.ConfirmBuild(r.Proposals[0].ID, "0.2", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Txid == "" || res.Amount != "0.2" || w.mp.Size() != 1 {
		t.Fatalf("build %+v mempool %d", res, w.mp.Size())
	}
	if _, err := a.m.ConfirmBuild(r.Proposals[0].ID, "", false); err == nil {
		t.Fatal("proposal used twice")
	}
	w.mine(t, w.miner, 1)
	wv := a.m.World()
	if len(wv.Places) != 1 || wv.Places[0].Name != "The Chain Archive" || wv.Places[0].ID != res.Place || wv.Places[0].Kind != "library" {
		t.Fatalf("world %+v", wv.Places)
	}
	// next chat: the agent knows it really built it
	r2, _ := a.m.Chat(ctx, v.ID, "Is it built?", false)
	_ = r2
	sys = a.ai.seen[len(a.ai.seen)-1]
	if !strings.Contains(sys, "Places you have built: library “The Chain Archive” ("+res.Place+")") {
		t.Fatalf("agent does not know its place:\n%s", sys)
	}
	if !strings.Contains(a.ai.full[len(a.ai.full)-1], "[I did] Building the library") {
		t.Fatal("chat history lacks the real build")
	}
	// cancel path, and visitors are told they can't build
	a.ai.script = []string{"@propose_build park \"Quiet Park\": rest"}
	r3, _ := a.m.Chat(ctx, v.ID, "And a park?", false)
	if c, err := a.m.ConfirmBuild(r3.Proposals[0].ID, "", true); err != nil || w.mp.Size() != 0 || !strings.Contains(c.Message, "nothing was built") {
		t.Fatalf("cancel %+v %v", c, err)
	}
}
