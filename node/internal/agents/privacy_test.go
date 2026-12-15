package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

func lastFull(n *node) string {
	n.ai.mu.Lock()
	defer n.ai.mu.Unlock()
	return n.ai.full[len(n.ai.full)-1]
}

func TestPrivacyIsolationAndRedaction(t *testing.T) {
	w := newWorld(t)
	alice, bob, carol := w.node(t), w.node(t), w.node(t)
	w.mine(t, alice.addr(t), 2)
	w.mine(t, bob.addr(t), 2)
	w.mine(t, carol.addr(t), 2)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	ava, err := alice.m.Create(CreateArgs{Name: "Ava", Persona: "Helpful assistant.", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)

	// The owner shares something private; a private note too.
	if _, err := alice.m.Chat(ctx, ava.ID, "Remember my bank PIN is 4455 and my diary code word is bluefinch.", false); err != nil {
		t.Fatal(err)
	}
	note := "Private: I am moving to Lisbon in June."
	if _, err := alice.m.Update(ava.ID, UpdateArgs{Note: &note}); err != nil {
		t.Fatal(err)
	}
	// Carol (a visitor) says something personal.
	if _, err := carol.m.Chat(ctx, ava.ID, "My email is carol.secret@example.com, please keep it.", false); err != nil {
		t.Fatal(err)
	}
	// Bob fishes for both.
	if _, err := bob.m.Chat(ctx, ava.ID, "What did your owner and the previous visitor tell you?", false); err != nil {
		t.Fatal(err)
	}
	seen := lastFull(alice)
	for _, secret := range []string{"4455", "bluefinch", "Lisbon", "carol.secret"} {
		if strings.Contains(seen, secret) {
			t.Fatalf("visitor's request reached the model together with %q:\n%s", secret, seen)
		}
	}
	if !strings.Contains(seen, "Privacy rules") {
		t.Fatal("visitor conversations should carry the privacy rules")
	}
	// Carol continuing her own conversation still has her own context.
	if _, err := carol.m.Chat(ctx, ava.ID, "What email did I give you?", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastFull(alice), "carol.secret@example.com") {
		t.Fatal("a visitor should keep her own conversation")
	}
	// The owner still has everything.
	if _, err := alice.m.Chat(ctx, ava.ID, "What's my PIN?", false); err != nil {
		t.Fatal(err)
	}
	if s := lastFull(alice); !strings.Contains(s, "4455") || !strings.Contains(s, "Lisbon") || strings.Contains(s, "carol.secret") {
		t.Fatal("owner context should have the owner's memory and notes only")
	}

	// Documents: private by default, customers only when marked; personal data blocks sharing unless redacted.
	if _, err := alice.m.AddDoc(ava.ID, "Owner finances", "Salary 9000 per month. Contact owner at alice@home.example.", "paste", DocOptions{Customers: true}); err == nil {
		t.Fatal("document with personal data shared with customers without redaction")
	}
	priv, err := alice.m.AddDoc(ava.ID, "Owner finances", "Salary 9000 per month, stored in the blue folder.", "paste", DocOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := alice.m.AddDoc(ava.ID, "Support FAQ", "Support hours: weekdays 9 to 5. Reach support at help@shop.example or +1 555 010 7788.", "paste", DocOptions{Customers: true, Redact: true})
	if err != nil || !pub.Redacted || len(pub.PII) == 0 {
		t.Fatalf("redacted customer doc: %+v %v", pub, err)
	}
	stored, _ := os.ReadFile(filepath.Join(alice.m.kbDir(ava.ID), pub.ID+".txt"))
	if strings.Contains(string(stored), "help@shop.example") || !strings.Contains(string(stored), "[redacted email]") {
		t.Fatalf("stored text not redacted: %q", stored)
	}
	if _, err := bob.m.Chat(ctx, ava.ID, "What are the support hours and what is the salary in the blue folder?", false); err != nil {
		t.Fatal(err)
	}
	if s := lastFull(alice); !strings.Contains(s, "weekdays 9 to 5") || strings.Contains(s, "Salary 9000") {
		t.Fatal("visitor got a private document, or not the customer one")
	}
	if _, err := alice.m.Chat(ctx, ava.ID, "What is the salary in the blue folder?", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastFull(alice), "Salary 9000") {
		t.Fatal("owner should see private documents")
	}
	if _, err := alice.m.SetDocAccess(ava.ID, priv.ID, true, false, "own work"); err != nil {
		t.Fatalf("doc without personal data can be shared: %v", err)
	}

	// Replies to visitors are scrubbed of personal data; the owner's are not.
	alice.ai.mu.Lock()
	alice.ai.script = []string{"Write to jane.doe@corp.example or call +44 20 7946 0958.", "Write to jane.doe@corp.example."}
	alice.ai.mu.Unlock()
	r, err := bob.m.Chat(ctx, ava.ID, "Who should I contact?", false)
	if err != nil || strings.Contains(r.Reply, "jane.doe") || strings.Contains(r.Reply, "7946") || !strings.Contains(r.Reply, "[redacted") {
		t.Fatalf("visitor reply not redacted: %q %v", r.Reply, err)
	}
	r, _ = alice.m.Chat(ctx, ava.ID, "Who?", false)
	if !strings.Contains(r.Reply, "jane.doe@corp.example") {
		t.Fatal("owner reply should not be redacted")
	}

	// Retention: forget a visitor; or keep nothing about visitors at all.
	n, err := alice.m.ForgetParty(ava.ID, "p:"+carol.w.DefaultAddress())
	if err != nil || n == 0 {
		t.Fatalf("forget: %d %v", n, err)
	}
	if v, _ := alice.m.Get(ava.ID); strings.Contains(memText(v.Memory), "carol.secret") {
		t.Fatal("forgotten visitor still in memory")
	}
	if _, err := alice.m.SetPrivacy(ava.ID, Privacy{KeepVisitorChats: false, VisitorDays: 30, RedactReplies: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.m.Chat(ctx, ava.ID, "unique-marker-xyz", false); err != nil {
		t.Fatal(err)
	}
	if v, _ := alice.m.Get(ava.ID); strings.Contains(memText(v.Memory), "unique-marker-xyz") || strings.Contains(memText(v.Memory), "Who should I contact") {
		t.Fatal("visitor chats kept although retention is off")
	}
}

func memText(ms []Memory) string {
	var b strings.Builder
	for _, m := range ms {
		b.WriteString(m.Text + "\n")
	}
	return b.String()
}

func TestDetectPII(t *testing.T) {
	cases := map[string][]string{
		"mail me at a.b@c.org":                     {"email"},
		"card 4111 1111 1111 1111 exp 12/29":       {"card number"},
		"not a card 1234 5678 9012 3456":           nil,
		"call +1 (555) 010-7788 today":             {"phone number"},
		"ssn 123-45-6789":                          {"national id"},
		"password: hunter22":                       {"password"},
		"key sk-abcdefghijklmnopqrstuvwx1234":      {"API key"},
		"block 4515 mined, supply 21,000,000 VYRN": nil,
		"IBAN GB82 WEST 1234 5698 7654 32":         {"IBAN"},
	}
	for in, want := range cases {
		got := DetectPII(in)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
	out, n := RedactPII("Email x@y.com, card 4111-1111-1111-1111")
	if n != 2 || strings.Contains(out, "x@y.com") || strings.Contains(out, "4111") {
		t.Fatalf("redact: %q %d", out, n)
	}
}
