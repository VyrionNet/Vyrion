package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

func callPost(t *testing.T, url string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func callGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Call links: a stranger opens the link, talks to the agent as a visitor,
// and the owner's limits (free minutes, calls at once, paid minutes, off
// switch) hold.
func TestCallLinks(t *testing.T) {
	callRT.mu.Lock()
	callRT.sessions, callRT.hits = map[string]*callSession{}, map[string][]int64{}
	callRT.mu.Unlock()
	w := newWorld(t)
	a := w.node(t)
	w.mine(t, a.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	v, err := a.m.Create(CreateArgs{Name: "Hana", Persona: "A help-desk agent for a bike shop.", Skills: "bikes", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)

	// free help-desk link
	l, err := a.m.CreateCallLink(ctx, v.ID, CallArgs{Label: "Help desk", MaxCalls: 1, Greeting: "Hi, bike shop, Hana speaking.", Notes: "We are open 9 to 5. Repairs take two days."})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.URL, a.srv.URL+"/p2p/agent/call/") || l.Secure || l.MaxMinDay != 60 || l.QR == "" {
		t.Fatalf("link %+v", l)
	}
	code, page := callGet(t, l.URL)
	if code != 200 || !strings.Contains(page, "<html") {
		t.Fatalf("page %d", code)
	}
	if c, _ := callGet(t, a.srv.URL+"/p2p/agent/call/"+strings.Repeat("0", 32)); c != 404 {
		t.Fatalf("unknown token %d", c)
	}
	code, body := callGet(t, l.URL+"/info")
	var info callInfo
	_ = json.Unmarshal([]byte(body), &info)
	if code != 200 || !info.Open || info.Agent != "Hana" || info.Greeting != "Hi, bike shop, Hana speaking." || info.Paid {
		t.Fatalf("info %d %s", code, body)
	}
	_, st := callPost(t, l.URL+"/start", map[string]string{"mode": "keyboard"})
	sess, _ := st["session"].(string)
	if sess == "" || st["greeting"] != "Hi, bike shop, Hana speaking." {
		t.Fatalf("start %v", st)
	}
	// one call at once
	if c, busy := callPost(t, l.URL+"/start", nil); c != 403 || !strings.Contains(busy["error"].(string), "busy") {
		t.Fatalf("second call %d %v", c, busy)
	}
	a.ai.script = []string{"We're open nine to five.\n@pay 5 to someone"}
	_, say := callPost(t, l.URL+"/say", map[string]string{"session": sess, "text": "When are you open?"})
	if say["reply"] != "We're open nine to five." {
		t.Fatalf("say %v", say)
	}
	sys := a.ai.seen[len(a.ai.seen)-1]
	if !strings.Contains(sys, "voice call") || !strings.Contains(sys, "Repairs take two days") {
		t.Fatalf("call prompt:\n%s", sys)
	}
	full := a.ai.full[len(a.ai.full)-1]
	if !strings.Contains(full, "Hi, bike shop") || !strings.Contains(full, "[Caller] When are you open?") {
		t.Fatalf("call history: %s", full)
	}
	// wrong session / wrong link
	if _, r := callPost(t, l.URL+"/say", map[string]string{"session": "nope", "text": "hi"}); r["ended"] != true {
		t.Fatalf("bad session %v", r)
	}
	callPost(t, l.URL+"/end", map[string]string{"session": sess})
	cv, _ := a.m.Calls(ctx, v.ID)
	if len(cv.Log) != 1 || cv.Log[0].End == 0 || len(cv.Log[0].Turns) != 3 || cv.Log[0].Mode != "keyboard" || cv.Links[0].Calls != 1 {
		t.Fatalf("log %+v", cv)
	}

	// switched off
	off := true
	if err := a.m.UpdateCallLink(v.ID, l.ID, &CallArgs{Disabled: &off}, false); err != nil {
		t.Fatal(err)
	}
	cv, _ = a.m.Calls(ctx, v.ID)
	if !cv.Links[0].Disabled || cv.Links[0].Label != "Help desk" || cv.Links[0].Notes == "" {
		t.Fatalf("toggle changed other settings: %+v", cv.Links[0])
	}
	if c, r := callPost(t, l.URL+"/start", nil); c != 403 || !strings.Contains(r["error"].(string), "switched off") {
		t.Fatalf("disabled %d %v", c, r)
	}
	on := false
	_ = a.m.UpdateCallLink(v.ID, l.ID, &CallArgs{Disabled: &on}, false)

	// daily minutes used up
	h, _ := a.m.hostedMine(v.ID)
	a.m.mu.Lock()
	h.Calls.Links[0].UsedSecs = 60 * 60
	h.Calls.Links[0].Day = a.m.Now().Unix() / 86400
	a.m.mu.Unlock()
	if c, r := callPost(t, l.URL+"/start", nil); c != 403 || !strings.Contains(r["error"].(string), "today") {
		t.Fatalf("daily limit %d %v", c, r)
	}

	// paid link: pay with the memo first
	pl, err := a.m.CreateCallLink(ctx, v.ID, CallArgs{Label: "Paid", Paid: true, PerMin: "0.5", MaxCalls: 2})
	if err != nil {
		t.Fatal(err)
	}
	_, body = callGet(t, pl.URL+"/info")
	_ = json.Unmarshal([]byte(body), &info)
	rec, _ := a.m.agentRecord(h)
	if !info.Paid || info.PerMin != "0.5" || info.PayTo != a.m.addr(rec.Wallet) {
		t.Fatalf("paid info %s", body)
	}
	ref := "0123456789ab"
	if c, r := callPost(t, pl.URL+"/start", map[string]string{"ref": ref}); c != 403 || !strings.Contains(r["error"].(string), "CALL|"+ref) {
		t.Fatalf("unpaid %d %v", c, r)
	}
	sendPlain(t, w, a, rec.Wallet, blockchain.Coin, "CALL|"+ref) // 1 VYRN = 2 minutes
	_, pay := callGet(t, pl.URL+"/pay?ref="+ref)
	if !strings.Contains(pay, `"minutes":2`) {
		t.Fatalf("pay %s", pay)
	}
	c, st := callPost(t, pl.URL+"/start", map[string]string{"ref": ref, "mode": "hands-free"})
	if c != 200 || st["limit_secs"] != float64(120) {
		t.Fatalf("paid start %d %v", c, st)
	}
	psess := st["session"].(string)
	if c, r := callPost(t, pl.URL+"/start", map[string]string{"ref": ref}); c != 403 || !strings.Contains(r["error"].(string), "already used") {
		t.Fatalf("payment reused %d %v", c, r)
	}
	// time runs out
	callRT.mu.Lock()
	callRT.sessions[psess].start = time.Now().Add(-3 * time.Minute)
	callRT.mu.Unlock()
	if _, r := callPost(t, pl.URL+"/say", map[string]string{"session": psess, "text": "Still there?"}); r["ended"] != true {
		t.Fatalf("over time %v", r)
	}

	// someone else's node can't see or change the links
	b := w.node(t)
	if _, err := b.m.Calls(ctx, v.ID); err == nil {
		t.Fatal("another node listed the links")
	}
	if !a.m.HasCallLinks() || b.m.HasCallLinks() {
		t.Fatal("HasCallLinks")
	}
	if err := a.m.UpdateCallLink(v.ID, pl.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	if c, _ := callGet(t, pl.URL+"/info"); c != 404 {
		t.Fatalf("deleted link %d", c)
	}
}
