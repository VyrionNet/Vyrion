package agents

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// wire records every request and response body between two nodes, and can
// tamper with responses (a hostile relay in the middle).
type wire struct {
	mu     sync.Mutex
	bodies []string
	tamper func(path string, body []byte) []byte
}

func (w *wire) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		w.bodies = append(w.bodies, string(b))
		w.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return resp, err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if w.tamper != nil {
		b = w.tamper(r.URL.Path, b)
	}
	w.mu.Lock()
	w.bodies = append(w.bodies, string(b))
	w.mu.Unlock()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	return resp, nil
}

func (w *wire) all() string { w.mu.Lock(); defer w.mu.Unlock(); return strings.Join(w.bodies, "\n") }

func TestEncryptedChatAndForgetMe(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.node(t), w.node(t)
	w.mine(t, alice.addr(t), 2)
	w.mine(t, bob.addr(t), 2)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	ava, err := alice.m.Create(CreateArgs{Name: "Ava", Persona: "Assistant.", Price: blockchain.Coin / 100, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)

	tap := &wire{}
	bob.m.Client = &http.Client{Transport: tap}
	secret := "my medical question about condition-zebra-42"
	r, err := bob.m.Chat(ctx, ava.ID, secret, false)
	if err != nil || !r.Encrypted || !strings.Contains(r.Reply, "condition-zebra-42") {
		t.Fatalf("encrypted chat: %+v %v", r, err)
	}
	if strings.Contains(tap.all(), "zebra") {
		t.Fatal("message or reply visible on the network")
	}
	// The host decrypted it (it is in the agent's memory for that visitor).
	if v, _ := alice.m.Get(ava.ID); !strings.Contains(memText(v.Memory), "zebra") {
		t.Fatal("host did not receive the message")
	}

	// A relay in the middle swapping in its own key is detected; nothing is sent.
	evil := hex.EncodeToString(bytes.Repeat([]byte{7}, 32))
	tap.tamper = func(path string, b []byte) []byte {
		if strings.HasSuffix(path, "/p2p/agent/status") {
			s := string(b)
			i := strings.Index(s, `"kex_pub":"`)
			if i >= 0 {
				return []byte(s[:i+11] + evil + s[i+11+64:])
			}
		}
		return b
	}
	before := len(tap.bodies)
	if _, err := bob.m.Chat(ctx, ava.ID, "second secret", false); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("substituted key accepted: %v", err)
	}
	for _, b := range tap.bodies[before:] {
		if strings.Contains(b, "second secret") {
			t.Fatal("message sent despite a bad key")
		}
	}
	tap.tamper = nil

	// Forget me: the visitor asks the host to delete their conversations.
	n, err := bob.m.ForgetMe(ctx, ava.ID)
	if err != nil || n == 0 {
		t.Fatalf("forget me: %d %v", n, err)
	}
	if v, _ := alice.m.Get(ava.ID); strings.Contains(memText(v.Memory), "zebra") {
		t.Fatal("host still remembers after forget-me")
	}
}

func TestSignedDataCard(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.node(t), w.node(t)
	w.mine(t, alice.addr(t), 2)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	ava, err := alice.m.Create(CreateArgs{Name: "Ava", Persona: "Assistant.", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	if _, err := alice.m.AddDoc(ava.ID, "Product manual", "How to set up the device.", "paste", DocOptions{Customers: true, License: "own work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.m.AddDoc(ava.ID, "My tax notes", "private stuff", "paste", DocOptions{}); err != nil {
		t.Fatal(err)
	}
	tap := &wire{}
	bob.m.Client = &http.Client{Transport: tap}
	c, err := bob.m.DataCard(ctx, ava.ID)
	if err != nil || !c.Verified || len(c.CustomerDocs) != 1 || c.CustomerDocs[0].Title != "Product manual" || c.CustomerDocs[0].License != "own work" ||
		c.CustomerDocs[0].SHA256 == "" || c.PrivateDocs != 1 || !c.Encrypted || !c.Isolated || !c.RedactsPII {
		t.Fatalf("card %+v %v", c, err)
	}
	if strings.Contains(tap.all(), "My tax notes") {
		t.Fatal("private document title published")
	}
	// A changed card (e.g. by a relay) fails verification.
	tap.tamper = func(path string, b []byte) []byte {
		return bytes.Replace(b, []byte("Product manual"), []byte("Medical records"), 1)
	}
	c, err = bob.m.DataCard(ctx, ava.ID)
	if err != nil || c.Verified || c.Problem == "" {
		t.Fatalf("tampered card verified: %+v %v", c, err)
	}
}
