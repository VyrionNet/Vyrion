package internal_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/identity"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/reports"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/work"
)

func TestConfigFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "vyrion.conf")
	os.WriteFile(p, []byte("# comment\nrole=miner\naddnode=http://a:9737/\naddnode=http://b:9737\nepochsecs=60 # inline\nsamplerate=0.5\n"), 0o600)
	c := config.Defaults()
	if err := config.ParseFile(p, &c); err != nil {
		t.Fatal(err)
	}
	if c.Role != "miner" || len(c.AddNodes) != 2 || c.AddNodes[0] != "http://a:9737" || c.EpochSecs != 60 || c.SampleRate != 0.5 {
		t.Fatalf("parsed wrong: %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Epoch(c.GenesisUnix+125) != 2 {
		t.Fatal("epoch math")
	}
	os.WriteFile(p, []byte("rol=miner\n"), 0o600)
	if err := config.ParseFile(p, &c); err == nil || !strings.Contains(err.Error(), "unknown setting") {
		t.Fatalf("typo must be rejected, got %v", err)
	}
	c2 := config.Defaults()
	c2.RPCBind = "0.0.0.0"
	if c2.Validate() == nil {
		t.Fatal("public RPC without password must be rejected")
	}
}

func TestIdentityPersistsAndRefusesLoosePermissions(t *testing.T) {
	dir := t.TempDir()
	a, created, err := identity.LoadOrCreate(dir)
	if err != nil || !created {
		t.Fatal(err)
	}
	b, created, err := identity.LoadOrCreate(dir)
	if err != nil || created || a.ID != b.ID {
		t.Fatal("key should persist")
	}
	sig := a.Sign([]byte("hi"))
	if !identity.Verify(a.ID, a.PubHex(), []byte("hi"), sig) {
		t.Fatal("verify")
	}
	if identity.Verify(identity.Generate().ID, a.PubHex(), []byte("hi"), sig) {
		t.Fatal("pubkey must match node id")
	}
	os.Chmod(filepath.Join(dir, identity.KeyFile), 0o644)
	if _, _, err := identity.LoadOrCreate(dir); err == nil {
		t.Fatal("world-readable key must be refused")
	}
}

func TestReceiptsSignVerifyTamperAndPersist(t *testing.T) {
	id := identity.Generate()
	toks := []inference.Token{{ID: 1, Text: "a", P: 0.9}, {ID: 2, Text: "b", P: 0.8}}
	tr := work.Transcript{JobID: "j1", Epoch: 3, Prompt: "p", Tokens: toks}
	r := work.Receipt{Version: 1, JobID: "j1", ModelID: "m", PromptHash: work.HashPrompt("p"),
		OutputHash: work.HashTokens(toks), NumTokens: 2, Epoch: 3}
	r.Sign(id)
	if !r.Verify() || r.Matches(tr) != nil {
		t.Fatal("valid receipt rejected")
	}
	bad := r
	bad.NumTokens = 2000
	if bad.Verify() {
		t.Fatal("tampered receipt verified")
	}

	dir := t.TempDir()
	s, _ := work.NewStore(dir, 2)
	if err := s.Add(r, tr); err != nil {
		t.Fatal(err)
	}
	s2, err := work.NewStore(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Receipts(3)) != 1 {
		t.Fatal("receipts not reloaded")
	}
	if _, ok := s2.Transcript("j1"); !ok {
		t.Fatal("transcript not reloaded")
	}
	s2.Prune(6)
	if len(s2.Receipts(3)) != 0 {
		t.Fatal("old epoch not pruned")
	}
}

func TestMockModelIsDeterministic(t *testing.T) {
	m := &inference.Mock{Model: "x"}
	a, _ := m.Generate(nil, "hello agents", 20)
	b, _ := m.Generate(nil, "hello agents", 20)
	if work.HashTokens(a) != work.HashTokens(b) {
		t.Fatal("not deterministic")
	}
	other, _ := (&inference.Mock{Model: "y"}).Generate(nil, "hello agents", 20)
	if work.HashTokens(a) == work.HashTokens(other) {
		t.Fatal("different models should differ")
	}
}

func TestCandidArgAndInjectionGuard(t *testing.T) {
	arg, err := reports.CandidArg(reports.Report{Epoch: 7,
		Units:  []reports.Units{{Principal: "rrkah-fqaaa-aaaaa-aaaaq-cai", Units: 42}},
		Failed: []string{"ryjl3-tyaaa-aaaaa-aaaba-cai"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `(7 : nat64, vec { record { principal "rrkah-fqaaa-aaaaa-aaaaq-cai"; 42 : nat64 } }, vec { principal "ryjl3-tyaaa-aaaaa-aaaba-cai" })`
	if arg != want {
		t.Fatalf("got  %s\nwant %s", arg, want)
	}
	_, err = reports.CandidArg(reports.Report{Units: []reports.Units{{Principal: `x"}; evil`, Units: 1}}})
	if err == nil {
		t.Fatal("candid injection must be rejected")
	}
}

func TestRPCServer(t *testing.T) {
	s := &rpc.Server{User: "u", Pass: "p", Methods: map[string]rpc.Method{
		"echo": {Help: "echo x", Fn: func(p []json.RawMessage) (any, error) {
			return rpc.String(p, 0, "", true)
		}},
	}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	call := func(user, body string) (int, map[string]any) {
		req, _ := http.NewRequest("POST", srv.URL, bytes.NewBufferString(body))
		req.SetBasicAuth(user, "p")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return resp.StatusCode, m
	}
	if code, _ := call("bad", `{}`); code != 401 {
		t.Fatalf("auth: %d", code)
	}
	code, m := call("u", `{"jsonrpc":"2.0","id":1,"method":"echo","params":["hi"]}`)
	if code != 200 || m["result"] != "hi" {
		t.Fatalf("echo: %d %v", code, m)
	}
	code, m = call("u", `{"id":1,"method":"nope","params":[]}`)
	if code != 404 || m["error"] == nil {
		t.Fatalf("unknown method: %d %v", code, m)
	}
	code, m = call("u", `{"id":1,"method":"echo","params":[]}`)
	if code != 500 || int(m["error"].(map[string]any)["code"].(float64)) != rpc.ErrInvalidParams {
		t.Fatalf("missing param: %d %v", code, m)
	}
	_, m = call("u", `{"id":1,"method":"help","params":[]}`)
	if !strings.Contains(m["result"].(string), "echo") {
		t.Fatal("help")
	}

	dir := t.TempDir()
	u, p, err := rpc.WriteCookie(dir)
	if err != nil {
		t.Fatal(err)
	}
	u2, p2, err := rpc.ReadCookie(dir)
	if err != nil || u != u2 || p != p2 {
		t.Fatal("cookie roundtrip")
	}
}
