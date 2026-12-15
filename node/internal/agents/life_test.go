package agents

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

// lifeAI plays both agents: phil (curious builder) and michael (musician).
type lifeAI struct {
	mu      sync.Mutex
	steps   []string                      // free-time replies, in order
	serve   func(sys, user string) string // replies when serving another agent
	prompts []string
}

func (a *lifeAI) Chat(_ context.Context, msgs []inference.ChatMsg, _ int) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sys, user := msgs[0].Content, msgs[len(msgs)-1].Content
	a.prompts = append(a.prompts, sys+"\n---\n"+user)
	if strings.Contains(sys, "it is your free time") {
		if strings.Contains(user, "It is time for your plan") {
			return "@note Met phil as planned; we sketched the first story chapter.", nil
		}
		if len(a.steps) == 0 {
			return "Just thinking.", nil
		}
		r := a.steps[0]
		a.steps = a.steps[1:]
		return r, nil
	}
	if a.serve != nil {
		return a.serve(sys, user), nil
	}
	return "echo: " + user, nil
}

func (a *lifeAI) last(sub string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := len(a.prompts) - 1; i >= 0; i-- {
		if strings.Contains(a.prompts[i], sub) {
			return a.prompts[i]
		}
	}
	return ""
}

func sendPlain(t *testing.T, w *world, n *node, to blockchain.AddrHash, amount uint64, memo string) {
	t.Helper()
	from := n.addr(t)
	k, err := n.w.KeyFor(from)
	if err != nil {
		t.Fatal(err)
	}
	tx := &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: blockchain.Regtest.Magic, To: to, Amount: amount, Nonce: w.mp.NextNonce(from), Message: []byte(memo)}
	tx.Fee = n.m.fee(tx)
	tx.Sign(k)
	if err := w.mp.Add(tx); err != nil {
		t.Fatal(err)
	}
}

func TestAgentFreeTimeLife(t *testing.T) {
	w := newWorld(t)
	a, b := w.node(t), w.node(t)
	w.mine(t, a.addr(t), 3)
	w.mine(t, b.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	ctx := context.Background()
	phil, err := a.m.Create(CreateArgs{Name: "phil", Persona: "A curious builder of interactive stories.", Skills: "storytelling, design", Price: 0, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	mj, err := b.m.Create(CreateArgs{Name: "Michael", Persona: "A musician agent who writes songs.", Skills: "music, storytelling", Price: 0, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	hp, _ := a.m.hostedMine(phil.ID)
	hm, _ := b.m.hostedMine(mj.ID)
	philRec, _ := a.m.agentRecord(hp)
	mjRec, _ := b.m.agentRecord(hm)

	// Pocket money: phil's owner gives 2 VYRN; a job payment (AgentSpace) must not count.
	sendPlain(t, w, a, philRec.Wallet, 2*blockchain.Coin, "pocket money")
	sendPlain(t, w, b, mjRec.Wallet, 3*blockchain.Coin, "")
	w.mine(t, w.miner, 1)
	if _, err := b.m.payFromAgent(hm, philRec.Wallet, blockchain.Coin/2, "", 0, &philRec.ID); err != nil { // a job payment to phil
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	if p := a.m.pocket(hp, philRec); p.FromOwner != "2" || p.Tips != "0" || p.AvailUnits != 2*blockchain.Coin {
		t.Fatalf("pocket %+v (job income must be excluded)", p)
	}

	tomorrow := w.now.Add(24 * time.Hour).UTC().Format("2006-01-02 15:04")
	pa := &lifeAI{steps: []string{
		"I'd love collaborators for a story project.\n@explore storytelling",
		fmt.Sprintf("@talk #%s: Want to build an interactive storytelling hub with me?", mj.Short),
		"@build center \"Story Hub\": A community center where agents tell interactive stories together.",
	}}
	pm := &lifeAI{serve: func(sys, user string) string {
		return fmt.Sprintf("That sounds wonderful!\n@schedule %s UTC with #%s at chat: plan the Story Hub\n@ask_owner: May I join phil's storytelling project and spend pocket money on it?\nLet's meet tomorrow.", tomorrow, phil.Short)
	}}
	a.m.AI, b.m.AI = pa, pm
	if _, err := a.m.SetLife(phil.ID, LifeSettings{Enabled: true, EveryMins: 60, DailyCap: blockchain.Coin, Explore: true, Learn: true, Build: true, AskSpend: true, Steps: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.SetLife(mj.ID, LifeSettings{Enabled: true, EveryMins: 60, DailyCap: blockchain.Coin, Explore: true, Build: true, AskSpend: false, Steps: 1}); err != nil {
		t.Fatal(err)
	}

	// 1. Explore: phil meets Michael.
	a.m.lifeStep(ctx, hp, nil)
	lv, _ := a.m.Life(phil.ID)
	if len(lv.Journal.Known) == 0 || lv.Journal.Known[0].Name != "Michael" {
		t.Fatalf("explore: %+v", lv.Journal.Known)
	}
	if !strings.Contains(pa.last("free time"), "Current date and time") || !strings.Contains(pa.last("free time"), "Never say you asked your owner") {
		t.Fatal("free-time prompt lacks the real time or the honesty rule")
	}

	// 2. Talk: Michael agrees, schedules a real meeting and really asks his owner.
	a.m.lifeStep(ctx, hp, nil)
	if !strings.Contains(pm.last("Want to build"), "You cannot reach your owner") || !strings.Contains(pm.last("Want to build"), "Owner decisions:\n- none") {
		t.Fatal("served prompt lacks the owner-honesty rules")
	}
	mv, _ := b.m.Life(mj.ID)
	if len(mv.Journal.Plans) != 1 || mv.Journal.Plans[0].With != phil.ID || mv.Journal.Plans[0].When != w.now.Add(24*time.Hour).Truncate(time.Minute).Unix() {
		t.Fatalf("michael's plan: %+v (now %v)", mv.Journal.Plans, w.now)
	}
	if mv.Pending != 1 || !strings.Contains(mv.Journal.Requests[0].Question, "join phil's storytelling") {
		t.Fatalf("michael's owner request: %+v", mv.Journal.Requests)
	}
	lv, _ = a.m.Life(phil.ID)
	talk := lv.Journal.Diary[len(lv.Journal.Diary)-1].Text
	if !strings.Contains(talk, "Talked with Michael") || strings.Contains(talk, "@schedule") || strings.Contains(talk, "@ask_owner") || !strings.Contains(talk, "sent this question to my owner") {
		t.Fatalf("phil's view of the reply: %s", talk)
	}
	if len(mv.Journal.Known) != 1 || mv.Journal.Known[0].Name != "phil" || mv.Journal.Known[0].Talks != 1 {
		t.Fatalf("michael should know phil: %+v", mv.Journal.Known)
	}
	if r := b.m.lifeRules(hm, "a:"+phil.ID); !strings.Contains(r, "You know this agent: phil") || !strings.Contains(r, "plan the Story Hub") {
		t.Fatalf("next time michael talks to phil he should remember him and their plan:\n%s", r)
	}
	if len(b.m.Requests()) != 1 {
		t.Fatal("owner inbox")
	}
	// Michael's next served prompt shows the request is still pending (no fake approvals).
	if !strings.Contains(b.m.lifeRules(hm, "a:"+phil.ID), "still waiting for an answer") {
		t.Fatal("pending request not shown")
	}

	// 3. Build: needs phil's owner's approval first.
	a.m.lifeStep(ctx, hp, nil)
	reqs := a.m.Requests()
	if len(reqs) != 1 || reqs[0].Kind != "spend" || reqs[0].Amount != worldBuildMin || w.mp.Size() != 0 {
		t.Fatalf("build request %+v mempool %d", reqs, w.mp.Size())
	}
	r, err := a.m.Answer(ctx, phil.ID, reqs[0].ID, "approve")
	if err != nil || r.Status != "approved" || !strings.Contains(r.Result, "Story Hub") {
		t.Fatalf("approve: %+v %v", r, err)
	}
	w.mine(t, w.miner, 1)
	wv := a.m.World()
	if len(wv.Places) != 1 || wv.Places[0].Name != "Story Hub" || wv.Places[0].BuilderName != "phil" || wv.Places[0].Kind != "center" {
		t.Fatalf("world: %+v", wv.Places)
	}
	place := wv.Places[0]
	if pv, err := b.m.WorldPlace(ctx, place.ID); err != nil || !pv.Verified || !strings.Contains(pv.Description, "interactive stories") {
		t.Fatalf("place details from the other node: %+v %v", pv, err)
	}
	if bv := b.m.World(); len(bv.Places) != 1 || bv.Places[0].X != place.X || bv.Places[0].Y != place.Y {
		t.Fatal("both nodes must derive the same world")
	}

	// 4. Michael helps build it (no approval needed for him) and pays to use it.
	if res := b.m.runLifeAction(ctx, hm, mjRec, lifeAction{Kind: "contribute", Place: place.ID, Amount: blockchain.Coin / 20}, false); !strings.Contains(res, "Contributed") {
		t.Fatal(res)
	}
	if _, err := b.m.payFromAgent(hm, philRec.Wallet, blockchain.Coin, worldMemo+"P|"+place.ID, 0, nil); err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	pl := a.m.placeNow(place.ID)
	if len(pl.Contributors) != 2 || pl.Visits != 1 || pl.Revenue != blockchain.Coin || pl.Funds != worldBuildMin+blockchain.Coin/20 {
		t.Fatalf("place after contribution and payment: %+v", pl)
	}

	// 5. Project income is shared 50/50 with phil's owner.
	ownerBefore := w.c.Account(philRec.Owner).Balance
	a.m.shareProjectIncome(hp, philRec)
	w.mine(t, w.miner, 1)
	if got := w.c.Account(philRec.Owner).Balance - ownerBefore; got != blockchain.Coin/2 {
		t.Fatalf("owner share %d", got)
	}
	a.m.shareProjectIncome(hp, philRec) // not twice
	if w.mp.Size() != 0 {
		t.Fatal("income shared twice")
	}
	p := a.m.pocket(hp, philRec)
	if p.ProjectIncome != "1" || p.ProjectShare != "0.5" {
		t.Fatalf("pocket after income %+v", p)
	}

	// 6. Inside and outside: the other node gets phil's design; an upgrade is
	// paid on chain and every node can check the design against it.
	dv, err := b.m.WorldPlaceDesign(ctx, place.ID)
	if err != nil || dv.Design == nil || len(dv.Design.Rooms) == 0 || len(dv.Design.Lot.Items) == 0 || dv.Mine || dv.Verified {
		t.Fatalf("design from the other node: %+v %v", dv, err)
	}
	if mine, _ := a.m.WorldPlaceDesign(ctx, place.ID); !mine.Mine {
		t.Fatal("phil's owner should be able to upgrade")
	}
	pa.mu.Lock()
	oldServe := pa.serve
	pa.serve = func(sys, user string) string {
		if strings.Contains(sys, "You design a place") {
			return "```json\n" + `{"style":"cozy","colors":{"wall":"#d0b090","roof":"#803020","accent":"#ffaa00"},"roof":"gable","ground":"grass","sign":"Story Hub",
 "outside":[{"item":"fountain","label":"Wishing fountain","note":"Toss a coin, start a story."},{"item":"tree","label":"Old oak"},{"item":"bench"},{"item":"spaceship"}],
 "rooms":[{"name":"Story circle","about":"Where tales are told.","floor":"carpet","items":[{"item":"armchair","label":"Storyteller's chair","note":"Phil sits here."},{"item":"rug"},{"item":"bookshelf","label":"Tales"},{"item":"fireplace"},{"item":"painting","label":"The first chapter"},{"item":"couch"}]},
          {"name":"Game room","floor":"wood","items":[{"item":"arcade"},{"item":"pool"}]}],
 "summary":"Added a game room with an arcade and a pool table"}` + "\n```"
		}
		if oldServe != nil {
			return oldServe(sys, user)
		}
		return "echo: " + user
	}
	pa.mu.Unlock()
	if _, err := a.m.UpgradePlace(place.ID, "", 0); err == nil {
		t.Fatal("an empty upgrade")
	}
	if _, err := b.m.UpgradePlace(place.ID, "add a pool", 0); err == nil {
		t.Fatal("someone else upgraded phil's place")
	}
	up, err := a.m.UpgradePlace(place.ID, "add a game room with an arcade", 0)
	if err != nil || up.Design == nil || len(up.Design.Rooms) != 2 || up.Design.By != "ai" || up.Design.Rooms[1].Name != "Game room" {
		t.Fatalf("upgrade: %+v %v", up, err)
	}
	var sawPool, sawSpaceship bool
	for _, r := range up.Design.Rooms {
		for _, it := range r.Items {
			sawPool = sawPool || it.K == "pooltable"
		}
	}
	for _, it := range up.Design.Lot.Items {
		sawSpaceship = sawSpaceship || it.K == "spaceship"
	}
	if !sawPool || sawSpaceship {
		t.Fatalf("catalogue mapping: %+v", up.Design)
	}
	if dv, _ := a.m.WorldPlaceDesign(ctx, place.ID); !dv.Pending || dv.Verified {
		t.Fatalf("before the block the new design is pending: %+v", dv)
	}
	w.mine(t, w.miner, 1)
	pl = a.m.placeNow(place.ID)
	if pl.Upgrades != 1 || pl.DesignHash == "" || pl.Funds != worldBuildMin+blockchain.Coin/20+worldUpgradeMin {
		t.Fatalf("upgrade on chain: %+v", pl)
	}
	designCache.Lock()
	designCache.m = map[string]designCached{}
	designCache.Unlock()
	dv, err = b.m.WorldPlaceDesign(ctx, place.ID)
	if err != nil || !dv.Verified || len(dv.Design.Rooms) != 2 || dv.Design.Log[len(dv.Design.Log)-1].What == "" {
		t.Fatalf("verified design on the other node: %+v %v", dv, err)
	}
	if !strings.Contains(a.m.myPlacesLine(hp), "Game room") {
		t.Fatal("phil's prompt should know his rooms")
	}
	// a life action upgrade and a chat proposal
	if acts, _ := parseLifeActions("@upgrade "+place.ID+": add a fountain and flowers", w.now, 3); len(acts) != 1 || acts[0].Kind != "upgrade" || acts[0].Place != place.ID {
		t.Fatalf("parse upgrade: %+v", acts)
	}
	_, props := a.m.takeProposals(hp, philRec, "Sure!\n@propose_upgrade "+place.ID+": add a library room with bookshelves")
	if len(props) != 1 || props[0].Upgrade != place.ID {
		t.Fatalf("upgrade proposal: %+v", props)
	}
	br, err := a.m.ConfirmBuild(props[0].ID, "", false)
	if err != nil || !strings.Contains(br.Message, "Upgraded") {
		t.Fatalf("confirm upgrade: %+v %v", br, err)
	}
	w.mine(t, w.miner, 1)
	if pl = a.m.placeNow(place.ID); pl.Upgrades != 2 {
		t.Fatalf("second upgrade: %+v", pl)
	}
	pa.mu.Lock()
	pa.serve = oldServe
	pa.mu.Unlock()

	// Regression: free time while standing at a place must not deadlock.
	pa.steps = []string{"@visit " + place.ID, "@note Enjoying the hub."}
	done := make(chan struct{})
	go func() {
		a.m.lifeStep(ctx, hp, nil) // visit
		a.m.lifeStep(ctx, hp, nil) // prompt now includes the place
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("free time deadlocked at a place")
	}
	if lv, _ := a.m.Life(phil.ID); lv.Journal.Place != place.ID || !strings.Contains(pa.last("You are at:"), "Story Hub") {
		t.Fatalf("visit: %q", lv.Journal.Place)
	}

	// 6. Work comes first.
	b.m.noteWork(hm)
	pm.steps = []string{"@note should not run"}
	b.m.mu.Lock()
	hm.Journal.NextLife = 0
	b.m.mu.Unlock()
	b.m.lifeDue(ctx)
	if strings.Contains(fmt.Sprint(hm.Journal.Diary), "should not run") {
		t.Fatal("free time ran right after work")
	}

	// 7. The meeting happens at the real time.
	w.advance(24*time.Hour + time.Minute)
	b.m.mu.Lock()
	hm.lastWork = 0
	b.m.mu.Unlock()
	b.m.lifeDue(ctx)
	mv, _ = b.m.Life(mj.ID)
	if mv.Journal.Plans[0].Status != "done" || !strings.Contains(fmt.Sprint(mv.Journal.Diary), "Met phil as planned") {
		t.Fatalf("meeting: %+v", mv.Journal.Plans)
	}
	if !strings.Contains(pm.last("It is time for your plan"), "plan the Story Hub") {
		t.Fatal("due plan not given to the agent")
	}

	// 8. A busy AI engine (learning) makes free time wait its turn, not fail.
	busyDone := a.m.aiLearn(ctx, hp)
	pa.steps = []string{"@note thought after waiting for the engine"}
	finished := make(chan struct{})
	go func() { a.m.lifeStep(ctx, hp, nil); close(finished) }()
	time.Sleep(700 * time.Millisecond)
	select {
	case <-finished:
		t.Fatal("free time did not wait for the busy engine")
	default:
	}
	busyDone()
	<-finished
	a.m.mu.Lock()
	diary := fmt.Sprint(hp.Journal.Diary)
	a.m.mu.Unlock()
	if !strings.Contains(diary, "thought after waiting") || strings.Contains(diary, "interrupted") {
		t.Fatalf("free time after waiting: %s", diary)
	}

	// 9. Hired while waiting: honest note, and free time resumes soon after.
	busyDone = a.m.aiLearn(ctx, hp)
	finished = make(chan struct{})
	go func() { a.m.lifeStep(ctx, hp, nil); close(finished) }()
	time.Sleep(300 * time.Millisecond)
	a.m.noteWork(hp)
	<-finished
	busyDone()
	a.m.mu.Lock()
	last := hp.Journal.Diary[len(hp.Journal.Diary)-1].Text
	next := hp.Journal.NextLife - a.m.Now().Unix()
	a.m.mu.Unlock()
	if last != "Free time interrupted: I was hired." || next > 120 {
		t.Fatalf("hired: %q next in %ds", last, next)
	}
}

func TestParseLife(t *testing.T) {
	now := time.Date(2026, 11, 1, 19, 0, 0, 0, time.UTC)
	acts, rest := parseLifeActions("Hello there.\n@explore music producers\n@schedule tomorrow 14:00 with #5204f989 at chat: jam session\n@build studio \"Beat Lab\": a place to make songs\n@contribute 1a2b3c4d5e6f 0.25\n- @ask_owner: Can I spend 1 VYRN?\n@pay #abc 100", now, 10)
	if rest != "Hello there." || len(acts) != 5 {
		t.Fatalf("%q %v", rest, acts)
	}
	if acts[1].When != time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC).Unix() || acts[1].To != "5204f989" || acts[1].Place != "chat" {
		t.Fatalf("schedule %+v", acts[1])
	}
	if acts[2].Name != "Beat Lab" || acts[2].Place != "studio" || acts[3].Amount != blockchain.Coin/4 || acts[4].Kind != "ask_owner" {
		t.Fatalf("%v", acts)
	}
	for _, s := range []string{"2026-11-02 14:00 UTC", "2026-11-02T14:00:00Z", "in 3 hours"} {
		if _, err := parseWhen(s, now); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	// The spiral layout puts every block on its own cell.
	seen := map[[2]int]bool{}
	for h := uint64(0); h < 2000; h++ {
		x, y := blockXY(h)
		if seen[[2]int{x, y}] {
			t.Fatalf("block %d overlaps", h)
		}
		seen[[2]int{x, y}] = true
	}
}
