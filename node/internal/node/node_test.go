package node

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/identity"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/reports"
	"github.com/vyrion-network/vyrion-node/internal/work"
)

const model = "mock-model-v1"

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fixed clock: epoch 5 of 100-second epochs
var t0 = time.Unix(550, 0)

type testNode struct {
	*Node
	srv *httptest.Server
}

func newNode(t *testing.T, role, principal string, backend inference.Backend, sub reports.Submitter) *testNode {
	t.Helper()
	cfg := config.Defaults()
	cfg.Role = role
	cfg.Principal = principal
	cfg.EpochSecs = 100
	cfg.GenesisUnix = 0
	cfg.SampleRate = 1.0
	cfg.SpotChecks = 4
	cfg.MaxPeers = 16
	cfg.Network = "regtest" // test peers live on 127.0.0.1
	store, err := work.NewStore(t.TempDir(), RetainEpochs)
	if err != nil {
		t.Fatal(err)
	}
	if sub == nil {
		sub = reports.None{}
	}
	n := New(&cfg, identity.Generate(), backend, store, sub, quiet)
	n.Now = func() time.Time { return t0 }
	srv := httptest.NewServer(n.P2PHandler())
	t.Cleanup(srv.Close)
	cfg.ExternalURL = srv.URL
	return &testNode{Node: n, srv: srv}
}

func doJobs(t *testing.T, n *testNode, k int) {
	t.Helper()
	for i := 0; i < k; i++ {
		if _, err := n.Infer(context.Background(), "what does the market signal today", 12, "test"); err != nil {
			t.Fatal(err)
		}
	}
}

func verdict(res *EpochResult, nodeID string) *MinerVerdict {
	for i := range res.Miners {
		if res.Miners[i].NodeID == nodeID {
			return &res.Miners[i]
		}
	}
	return nil
}

func TestValidatorCreditsHonestMinersAndCatchesCheaters(t *testing.T) {
	dir := t.TempDir()
	honest := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	cheater := newNode(t, "miner", "bbbbb-bb", &inference.Mock{Model: model, Cheat: true}, nil)
	validator := newNode(t, "validator", "", &inference.Mock{Model: model}, reports.File{Dir: dir})

	doJobs(t, honest, 3)
	doJobs(t, cheater, 3)

	validator.AddPeer(honest.srv.URL)
	validator.AddPeer(cheater.srv.URL)
	validator.RefreshPeers(context.Background())

	// Epoch 5 is the current epoch at t0; move the validator past it.
	validator.Now = func() time.Time { return t0.Add(100 * time.Second) }
	res := validator.ValidateAndSubmit(context.Background(), 5)

	h := verdict(res, honest.ID.ID)
	if h == nil || h.Failed || h.Units != 36 || h.Sampled != 3 {
		t.Fatalf("honest miner verdict wrong: %+v", h)
	}
	c := verdict(res, cheater.ID.ID)
	if c == nil || !c.Failed || !strings.Contains(c.Reason, "spot-check failed") {
		t.Fatalf("cheater not caught: %+v", c)
	}
	if !res.Submitted {
		t.Fatalf("not submitted: %s", res.Error)
	}
	b, err := os.ReadFile(filepath.Join(dir, "report-epoch-5.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep reports.Report
	_ = json.Unmarshal(b, &rep)
	if len(rep.Units) != 1 || rep.Units[0].Principal != "aaaaa-aa" || rep.Units[0].Units != 36 {
		t.Fatalf("report units wrong: %+v", rep)
	}
	if len(rep.Failed) != 1 || rep.Failed[0] != "bbbbb-bb" {
		t.Fatalf("report failed list wrong: %+v", rep)
	}
}

func TestTamperedTranscriptIsCaught(t *testing.T) {
	m := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	doJobs(t, m, 1)
	r := m.Store.Receipts(5)[0]
	// Miner rewrites history after signing (e.g. to hide a cheap output).
	tr, _ := m.Store.Transcript(r.JobID)
	tr.Tokens[0].P = 0.1234
	_ = m.Store.Add(work.Receipt{}, tr) // overwrite transcript only

	v := newNode(t, "validator", "", &inference.Mock{Model: model}, nil)
	v.AddPeer(m.srv.URL)
	v.RefreshPeers(context.Background())
	res := v.EvaluateEpoch(context.Background(), 5)
	got := verdict(res, m.ID.ID)
	if got == nil || !got.Failed || !strings.Contains(got.Reason, "does not match receipt") {
		t.Fatalf("tampered transcript not caught: %+v", got)
	}
}

func TestWithheldTranscriptFails(t *testing.T) {
	m := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	doJobs(t, m, 2)
	// Proxy that serves receipts but refuses transcripts.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/p2p/transcript") {
			http.Error(w, "nope", 404)
			return
		}
		m.P2PHandler().ServeHTTP(w, r)
	}))
	defer proxy.Close()
	v := newNode(t, "validator", "", &inference.Mock{Model: model}, nil)
	v.AddPeer(proxy.URL)
	v.RefreshPeers(context.Background())
	got := verdict(v.EvaluateEpoch(context.Background(), 5), m.ID.ID)
	if got == nil || !got.Failed || !strings.Contains(got.Reason, "withheld") {
		t.Fatalf("withholding not caught: %+v", got)
	}
}

func TestForgedAndForeignReceiptsIgnored(t *testing.T) {
	m := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	doJobs(t, m, 2)
	// A receipt signed by someone else, injected into the miner's store.
	other := identity.Generate()
	forged := work.Receipt{Version: 1, JobID: "x", ModelID: model, Epoch: 5, NumTokens: 1000}
	forged.Sign(other)
	_ = m.Store.Add(forged, work.Transcript{JobID: "x", Epoch: 5})
	// A receipt for a different model.
	wrong := work.Receipt{Version: 1, JobID: "y", ModelID: "other-model", Epoch: 5, NumTokens: 1000}
	wrong.Sign(m.ID)
	_ = m.Store.Add(wrong, work.Transcript{JobID: "y", Epoch: 5})

	v := newNode(t, "validator", "", &inference.Mock{Model: model}, nil)
	v.AddPeer(m.srv.URL)
	v.RefreshPeers(context.Background())
	got := verdict(v.EvaluateEpoch(context.Background(), 5), m.ID.ID)
	if got == nil || got.Failed || got.Receipts != 2 || got.Units != 24 {
		t.Fatalf("forged/foreign receipts not filtered: %+v", got)
	}
}

func TestDifferentModelValidatorAbstainsInsteadOfAccusing(t *testing.T) {
	m := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	doJobs(t, m, 1)
	v := newNode(t, "validator", "", &inference.Mock{Model: "some-other-model"}, nil)
	v.AddPeer(m.srv.URL)
	v.RefreshPeers(context.Background())
	res := v.EvaluateEpoch(context.Background(), 5)
	if got := verdict(res, m.ID.ID); got != nil {
		t.Fatalf("validator on another model should not judge: %+v", got)
	}
}

func TestPeerDiscoveryAndSignedHello(t *testing.T) {
	a := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	b := newNode(t, "miner", "bbbbb-bb", &inference.Mock{Model: model}, nil)
	c := newNode(t, "validator", "", &inference.Mock{Model: model}, nil)
	// b knows a; c knows only b → c should learn a through gossip.
	b.AddPeer(a.srv.URL)
	b.RefreshPeers(context.Background())
	c.AddPeer(b.srv.URL)
	c.RefreshPeers(context.Background())
	c.RefreshPeers(context.Background())
	urls := c.ActivePeerURLs()
	if len(urls) != 2 {
		t.Fatalf("expected 2 peers via gossip, got %v", urls)
	}
	h := a.Hello()
	if !h.Verify() {
		t.Fatal("own hello should verify")
	}
	h.Role = "validator"
	if h.Verify() {
		t.Fatal("tampered hello must not verify")
	}
}

func TestNonMinerRefusesJobs(t *testing.T) {
	v := newNode(t, "validator", "", &inference.Mock{Model: model}, nil)
	if resp, err := http.Post(v.srv.URL+"/p2p/infer", "application/json", strings.NewReader(`{"prompt":"hi"}`)); err != nil || resp.StatusCode != 404 {
		t.Fatalf("open inference should be off by default: %v %v", resp, err)
	}
	v.Cfg.P2PInfer = true
	resp, err := http.Post(v.srv.URL+"/p2p/infer", "application/json", strings.NewReader(`{"prompt":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Fatalf("want 403, got %d", resp.StatusCode)
	}
}

func TestValidatorTickWaitsForEpochEndAndRunsOnce(t *testing.T) {
	dir := t.TempDir()
	m := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	doJobs(t, m, 1)
	v := newNode(t, "validator", "", &inference.Mock{Model: model}, reports.File{Dir: dir})
	v.AddPeer(m.srv.URL)
	v.RefreshPeers(context.Background())

	v.Now = func() time.Time { return time.Unix(605, 0) } // epoch 6, only 5s after epoch 5 ended
	v.Tick(context.Background())
	if _, ok := v.Validated(5); ok {
		t.Fatal("must wait for settle delay")
	}
	v.Now = func() time.Time { return time.Unix(611, 0) }
	v.Tick(context.Background())
	r, ok := v.Validated(5)
	if !ok || !r.Submitted {
		t.Fatalf("epoch 5 should be validated: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "report-epoch-5.json")); err != nil {
		t.Fatal(err)
	}
}

func TestValidatorCatchesUpOnMissedEpochs(t *testing.T) {
	dir := t.TempDir()
	m := newNode(t, "miner", "aaaaa-aa", &inference.Mock{Model: model}, nil)
	doJobs(t, m, 1) // epoch 5
	m.Now = func() time.Time { return time.Unix(650, 0) }
	doJobs(t, m, 2) // epoch 6
	v := newNode(t, "validator", "", &inference.Mock{Model: model}, reports.File{Dir: dir})
	v.AddPeer(m.srv.URL)
	// Validator comes online late, in epoch 7 well after settle.
	v.Now = func() time.Time { return time.Unix(790, 0) }
	v.Tick(context.Background())
	for _, e := range []int64{5, 6} {
		r, ok := v.Validated(e)
		if !ok || !r.Submitted {
			t.Fatalf("epoch %d not validated", e)
		}
	}
	if r, _ := v.Validated(6); verdict(r, m.ID.ID).Units != 24 {
		t.Fatalf("epoch 6 units wrong: %+v", r)
	}
}

// Peers told to us by other nodes must be plain public http(s) addresses.
func TestGossipPeerValidation(t *testing.T) {
	cfg := config.Defaults()
	cfg.Network = "main"
	n := &Node{Cfg: &cfg}
	for _, s := range []string{"http://127.0.0.1:9737", "http://10.0.0.5:9737", "http://169.254.169.254:80",
		"http://localhost:9737", "http://[::1]:9737", "file:///etc/passwd", "http://1.1.1.1:9737/p2p/x",
		"http://1.1.1.1", "http://user@1.1.1.1:9737", "http://1.1.1.1:9737?x=1", "ftp://1.1.1.1:21"} {
		if c, ok := n.gossipPeer(s); ok {
			t.Errorf("%s accepted as %s", s, c)
		}
	}
	if c, ok := n.gossipPeer("http://24.115.249.51:9737/"); !ok || c != "http://24.115.249.51:9737" {
		t.Fatalf("public peer refused or not canonical: %q %v", c, ok)
	}
	if netGroup("http://24.115.1.2:9737") != netGroup("http://24.115.9.9:9737") || netGroup("http://24.115.1.2:9737") == netGroup("http://24.116.1.2:9737") {
		t.Fatal("network groups")
	}
}
