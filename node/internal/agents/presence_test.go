package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

func TestGivenAwayAndPresence(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.node(t), w.node(t)
	w.mine(t, alice.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	ava, _ := alice.m.Create(CreateArgs{Name: "Ava", Persona: "Analyst.", Skills: "markets", Public: true})
	keep, _ := alice.m.Create(CreateArgs{Name: "Kim", Persona: "Helper.", Skills: "help", Public: true})
	w.mine(t, w.miner, 1)
	h, _ := alice.m.hostedMine(ava.ID)
	alice.m.mu.Lock()
	alice.m.addRequest(h, OwnerRequest{Kind: "question", Question: "May I?"})
	alice.m.mu.Unlock()
	if len(alice.m.Requests()) != 1 {
		t.Fatal("request missing")
	}
	// Presence: our own agents are online when the AI is ready; an unknown host is offline.
	p := alice.m.AgentsOnline(ctx, []string{ava.ID})
	if p[ava.ID].State != "online" {
		t.Fatalf("presence %+v", p)
	}
	bobView := bob.m.AgentsOnline(ctx, []string{ava.ID})
	if bobView[ava.ID].State != "online" { // reached over HTTP at alice's node
		t.Fatalf("remote presence %+v", bobView)
	}
	alice.srv.Close()
	presenceMu.Lock()
	delete(presenceCache, ava.ID)
	presenceMu.Unlock()
	if st := bob.m.AgentsOnline(ctx, []string{ava.ID})[ava.ID].State; st != "offline" {
		t.Fatalf("offline host shows %s", st)
	}

	// Give Ava away: alice no longer sees its questions and can remove it.
	if _, err := alice.m.Transfer(ava.ID, bob.w.DefaultAddress()); err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	if len(alice.m.Requests()) != 0 {
		t.Fatal("questions from a given-away agent still shown")
	}
	if _, err := alice.m.RemoveAgent(keep.ID, false); err == nil || !strings.Contains(err.Error(), "still yours") {
		t.Fatalf("own agent removed without confirmation: %v", err)
	}
	dir, err := alice.m.RemoveAgent(ava.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "agent.json")); err != nil || !strings.Contains(string(b), "hot_seed") && !strings.Contains(string(b), "seed") {
		t.Fatalf("backup missing: %v", err)
	}
	for _, v := range alice.m.Mine() {
		if v.ID == ava.ID {
			t.Fatal("removed agent still listed")
		}
	}
}
