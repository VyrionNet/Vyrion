package agents

import (
	"fmt"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// The incremental index must answer like a fresh one after adds, edits and removals.
func TestIncrementalIndexMatchesRebuild(t *testing.T) {
	w := newWorld(t)
	a := w.node(t)
	w.mine(t, a.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	v, err := a.m.Create(CreateArgs{Name: "Ida", Persona: "Indexer.", Skills: "test", Price: 0, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	h, _ := a.m.hostedMine(v.ID)
	add := func(title, text string, cust bool) Doc {
		d, err := a.m.AddDoc(v.ID, title, text, "paste", DocOptions{Customers: cust})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	var ids []Doc
	for i := 0; i < 12; i++ {
		ids = append(ids, add(fmt.Sprintf("Doc %d", i), strings.Repeat(fmt.Sprintf("Topic %d covers zephyr bridges and fees number %d. ", i%4, i), 20), i%2 == 0))
		_ = a.m.lookup(h, "zephyr bridges fees", true, 4) // index exists and is updated incrementally
	}
	_ = a.m.RemoveDoc(v.ID, ids[3].ID)
	_ = a.m.RemoveDoc(v.ID, ids[7].ID)
	add("Late doc", strings.Repeat("A late note about zephyr fees and topic 2. ", 30), true)
	if _, err := a.m.SetDocAccess(v.ID, ids[1].ID, true, false, ""); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"zephyr bridges fees", "topic 2", "number 5", "late note"} {
		for _, owner := range []bool{true, false} {
			inc := a.m.lookup(h, q, owner, 6)
			a.m.mu.Lock()
			delete(a.m.kb, h.ID)
			a.m.mu.Unlock()
			full := a.m.lookup(h, q, owner, 6)
			if len(inc) != len(full) {
				t.Fatalf("%q owner=%v: %d vs %d results", q, owner, len(inc), len(full))
			}
			for i := range inc {
				if inc[i].Title != full[i].Title || inc[i].Text != full[i].Text {
					t.Fatalf("%q owner=%v result %d: %q vs %q", q, owner, i, inc[i].Title, full[i].Title)
				}
			}
			for _, p := range inc {
				if p.Title == "Doc 3" || p.Title == "Doc 7" {
					t.Fatal("removed document still found")
				}
				if !owner && (p.Title == "Doc 5" || p.Title == "Doc 9") {
					t.Fatal("private document shown to a customer")
				}
			}
		}
	}
}
