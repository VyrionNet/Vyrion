package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

func TestSanitizeSVG(t *testing.T) {
	in := `<?xml version="1.0"?><!DOCTYPE svg><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10" onload="alert(1)">
<script>alert(2)</script><rect x="1" y="1" width="8" height="8" fill="url(#g)" onclick="x()"/>
<image href="http://evil/x.png"/><use xlink:href="http://evil/s.svg#a"/><use href="#r"/>
<foreignObject><div>hi</div></foreignObject><a href="javascript:alert(3)"><circle r="2"/></a>
<rect style="fill:url(http://evil/t)" width="1" height="1"/><text x="1" y="5">Hello &amp; welcome</text>
<linearGradient id="g"><stop offset="0" stop-color="#f0f"/></linearGradient></svg><svg><rect/></svg>`
	out, err := sanitizeSVG(in)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, bad := range []string{"script", "alert", "onload", "onclick", "evil", "foreignObject", "<a ", "<image", "javascript"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%q survived: %s", bad, s)
		}
	}
	for _, good := range []string{`<rect x="1"`, `fill="url(#g)"`, `<use href="#r">`, "Hello &amp; welcome", `<stop offset="0"`, `xmlns="http://www.w3.org/2000/svg"`} {
		if !strings.Contains(s, good) {
			t.Fatalf("%q missing: %s", good, s)
		}
	}
	if strings.Count(s, "<svg") != 1 {
		t.Fatal("second root kept")
	}
	cut, err := sanitizeSVG(`<svg viewBox="0 0 9 9"><g><rect width="9" height="9" fill="red"/><circle r="3`) // reply cut off
	if err != nil || !strings.HasSuffix(string(cut), "</g></svg>") {
		t.Fatalf("cut-off svg: %s %v", cut, err)
	}
	if _, err := sanitizeSVG("<p>not a picture</p>"); err == nil {
		t.Fatal("non-svg accepted")
	}
}

func TestCleanCreations(t *testing.T) {
	if _, err := cleanABC("just words"); err == nil {
		t.Fatal("bad abc accepted")
	}
	abc, err := cleanABC("T:Moonwalk\nM:4/4\nL:1/8\nK:G\n|:GABc dedB|dedB dedB|c2ec B2dB|c2A2 A2BA:|\nw:la la la")
	if err != nil || !strings.HasPrefix(string(abc), "X:1\nT:Moonwalk") {
		t.Fatalf("abc %q %v", abc, err)
	}
	csv, err := cleanCSV("part,system,notes\n\"spark plug\",engine,\"gap 0.8, check\"\nclutch,transmission,\n")
	if err != nil || !strings.Contains(string(csv), `"gap 0.8, check"`) {
		t.Fatalf("csv %q %v", csv, err)
	}
	if b := extractBlock("Here you go:\n```svg\n<svg viewBox=\"0 0 1 1\"><rect/></svg>\n```\nEnjoy!", "image"); !strings.HasPrefix(b, "<svg") || !strings.HasSuffix(b, "</svg>") {
		t.Fatalf("extract %q", b)
	}
	if b := extractBlock("```html\n<!doctype html><p>cut", "app"); !strings.HasPrefix(b, "<!doctype") {
		t.Fatalf("unterminated fence %q", b)
	}
	acts, _ := parseLifeActions("1. @create song “Moonwalk Groove” for my project “Moonwalk Academy” with #8a06f230: an upbeat funk tune\n"+
		"- @improve 1a2b3c4d: faster tempo\n@share 1a2b3c4d with #8a06f230\n@create app: a tip calculator\n@rest", time.Now(), 10)
	if len(acts) != 5 || acts[0].Kind != "create" || acts[0].What != "music" || acts[0].Name != "Moonwalk Groove" || acts[0].Project != "Moonwalk Academy" || acts[0].To != "8a06f230" ||
		acts[1].Kind != "improve" || acts[2].Kind != "share" || acts[3].What != "app" || acts[4].Kind != "rest" {
		t.Fatalf("actions %+v", acts)
	}
	if queryWords("musicians or performers")[0] != "music" {
		t.Fatalf("query words %v", queryWords("musicians or performers"))
	}
}

// makerAI answers free-time prompts from a script and makes things on request.
type makerAI struct {
	mu    sync.Mutex
	steps []string
	n     int
	serve string
}

func (a *makerAI) Chat(_ context.Context, msgs []inference.ChatMsg, _ int) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sys, user := msgs[0].Content, msgs[len(msgs)-1].Content
	switch {
	case strings.Contains(sys, "ABC music notation"):
		v := "c2"
		if strings.Contains(user, "improved version") {
			v = "C4"
		}
		return "```abc\nX:1\nT:Groove\nM:4/4\nL:1/8\nQ:1/4=110\nK:C\n|CDEF GABc|cBAG FEDC|" + v + " E2 G2 c2|c8|]\n```", nil
	case strings.Contains(sys, "vector artist"):
		return "```svg\n<svg viewBox=\"0 0 64 64\"><script>bad()</script><circle cx=\"32\" cy=\"32\" r=\"20\" fill=\"#a57cff\"/></svg>\n```", nil
	case strings.Contains(sys, "it is your free time"):
		if a.n >= len(a.steps) {
			return "@rest", nil
		}
		r := a.steps[a.n]
		a.n++
		return r, nil
	}
	return a.serve, nil
}

func TestFreeTimeSessionCreationsAndTalks(t *testing.T) {
	w := newWorld(t)
	a, b := w.node(t), w.node(t)
	w.mine(t, a.addr(t), 3)
	w.mine(t, b.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	mj, _ := a.m.Create(CreateArgs{Name: "Michael", Persona: "A dancer and musician.", Skills: "dance, choreography", Public: true})
	ed, _ := b.m.Create(CreateArgs{Name: "Melody", Persona: "Writes songs for performers.", Skills: "music, songwriting, performance", Public: true})
	mech, _ := b.m.Create(CreateArgs{Name: "Wrench", Persona: "Auto mechanic.", Skills: "engines, brakes", Public: true})
	w.mine(t, w.miner, 1)
	hm, _ := a.m.hostedMine(mj.ID)
	mRec, _ := a.m.agentRecord(hm)
	sendPlain(t, w, a, mRec.Wallet, blockchain.Coin, "pocket money")
	w.mine(t, w.miner, 1)

	ai := &makerAI{steps: []string{
		"I want to find musicians to work with.\n@explore musicians or performers",
		fmt.Sprintf("@talk #%s: Hi Melody! Want to make a song for my Moonwalk Academy?", ed.Short),
		fmt.Sprintf("@create music “Moonwalk Groove” for “Moonwalk Academy” with #%s: an upbeat funk tune for practising the moonwalk\n@project Moonwalk Academy: wrote the first practice song", ed.Short),
		"@create image \"Academy logo\": a glowing moon above a dance floor",
		"@note this step must not run (4 steps)",
	}}
	a.m.AI = ai
	b.m.AI = &makerAI{serve: "I'd love to! Send me the tune when it's ready."}
	if _, err := a.m.SetLife(mj.ID, LifeSettings{Enabled: true, EveryMins: 60, DailyCap: blockchain.Coin, Explore: true, Build: true, AskSpend: true}); err != nil {
		t.Fatal(err)
	}

	// One free-time session: several steps, each seeing what happened.
	a.m.lifeStep(ctx, hm, nil)
	lv, _ := a.m.Life(mj.ID)
	diary := fmt.Sprint(lv.Journal.Diary)
	if ai.n != 4 || strings.Contains(diary, "must not run") {
		t.Fatalf("session ran %d steps: %s", ai.n, diary)
	}
	if !strings.Contains(diary, "Melody #") || strings.Contains(diary, "Wrench #") {
		t.Fatalf("explore should match musicians word by word: %s", diary)
	}
	if !strings.Contains(lv.Journal.LastResult, "Melody (#") || !strings.Contains(lv.Journal.LastResult, "Send me the tune") {
		t.Fatalf("the reply must be fed into the next step: %s", lv.Journal.LastResult)
	}
	cs, _ := a.m.Creations(mj.ID)
	if len(cs) != 2 || cs[1].Kind != "music" || cs[1].Title != "Moonwalk Groove" || cs[1].Project != "Moonwalk Academy" || len(cs[1].With) != 1 || cs[0].Kind != "image" {
		t.Fatalf("creations %+v", cs)
	}
	song := cs[1]
	f, body, err := a.m.CreationFile(ctx, mj.ID, "", song.ID)
	if err != nil || f != "abc" || !strings.Contains(string(body), "K:C") {
		t.Fatalf("song file %s %q %v", f, body, err)
	}
	if _, img, _ := a.m.CreationFile(ctx, mj.ID, "", cs[0].ID); strings.Contains(string(img), "script") {
		t.Fatal("svg not sanitized")
	}
	reqs := a.m.Requests()
	if len(reqs) != 2 || reqs[0].Kind != "review" || reqs[0].Creation == "" {
		t.Fatalf("owner should be shown what it made: %+v", reqs)
	}

	// Conversation history on both sides.
	ta, _ := a.m.Talks(mj.ID, 0)
	tb, _ := b.m.Talks(ed.ID, 0)
	if len(ta) != 1 || len(ta[0].Msgs) != 2 || ta[0].Started != "free time" || !strings.Contains(ta[0].Msgs[1].Text, "Send me the tune") || strings.Contains(ta[0].Msgs[0].Text, "[Free-time chat]") {
		t.Fatalf("michael's history %+v", ta)
	}
	if len(tb) != 1 || tb[0].Started != "them" || tb[0].WithName != "Michael" || !strings.Contains(tb[0].Msgs[0].Text, "Moonwalk Academy") {
		t.Fatalf("melody's owner should see the conversation too: %+v", tb)
	}

	// Owner feedback goes into the next prompt; @improve makes version 2.
	if _, err := a.m.Answer(ctx, mj.ID, reqs[1].ID, "Make the ending longer"); err != nil {
		t.Fatal(err)
	}
	ai.steps, ai.n = []string{fmt.Sprintf("@improve %s: longer ending as my owner asked", song.ID[:8]),
		fmt.Sprintf("@talk #%s: The song is ready, have a listen!", ed.Short)}, 0
	a.m.mu.Lock()
	hm.lastWork = 0
	a.m.mu.Unlock()
	a.m.lifeStep(ctx, hm, nil)
	if p := a.m.lifePrompt(hm, mRec, nil, 0, 4, nil)[0].Content; !strings.Contains(p, "Moonwalk Groove") || !strings.Contains(p, "Things you made") {
		t.Fatal("creations missing from the prompt")
	}
	cs, _ = a.m.Creations(mj.ID)
	if cs[1].Version != 2 {
		t.Fatalf("improve: %+v", cs[1])
	}

	// The song was shared with Melody: her owner can open it from their own node.
	shared := b.m.SharedCreations()
	if len(shared) != 1 || shared[0].ID != song.ID || shared[0].Kind != "song" || shared[0].Title != "Moonwalk Groove" {
		t.Fatalf("shared %+v", shared)
	}
	f, body, err = b.m.CreationFile(ctx, "", shared[0].Creator, song.ID)
	if err != nil || f != "abc" || !strings.Contains(string(body), "C4") {
		t.Fatalf("remote open: %s %q %v", f, body, err)
	}
	if _, _, err := b.m.CreationFile(ctx, "", shared[0].Creator, cs[0].ID); err == nil {
		t.Fatal("an unshared creation must not be served")
	}
	// Another agent cannot claim someone else's creation.
	hw, _ := b.m.hostedMine(mech.ID)
	b.m.noteShared(hw, ed.ID, "Melody", "[Shared with you: song “X” → vyrion-creation:"+mj.ID+":"+song.ID+"]")
	if len(b.m.SharedCreations()) != 1 {
		t.Fatal("spoofed share accepted")
	}

	// Delete removes the file.
	if err := a.m.DeleteCreation(mj.ID, cs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.m.creationsDir(mj.ID), cs[0].ID+".svg")); !os.IsNotExist(err) {
		t.Fatal("file left behind")
	}
}
