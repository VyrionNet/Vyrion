package agents

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/bizterms"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/shard"
	"github.com/vyrion-network/vyrion-node/internal/shard/shardtest"
)

func resetShardCaches(ms ...*Manager) {
	for _, m := range ms {
		r := m.shardrt()
		r.statusMu.Lock()
		r.status = map[blockchain.AddrHash]*shardStatusCache{}
		r.statusMu.Unlock()
		r.mu.Lock()
		r.planAt = time.Time{}
		r.mu.Unlock()
	}
}

// localGreedy runs the whole test model in one place (the reference answer).
func localGreedy(t *testing.T, path string, prompt []int32, n int, tok *shard.Tokenizer) []int32 {
	fh, _ := os.Open(path)
	defer fh.Close()
	f, _ := shard.ReadHeader(fh)
	m, err := shard.Load(f, func(off, k int64) ([]byte, error) { b := make([]byte, k); _, err := fh.ReadAt(b, off); return b, err }, 0, shardtest.Default.Layers, true, true)
	if err != nil {
		t.Fatal(err)
	}
	s := m.NewSession(4096)
	smp := shard.NewSampler(0, 0.9, 1)
	recent := map[int32]bool{}
	var gen []int32
	in, pos := prompt, 0
	for len(gen) < n {
		x, _ := m.Embed(in)
		y, err := s.Forward(pos, x)
		if err != nil {
			t.Fatal(err)
		}
		pos += len(in)
		lg, _ := m.Logits(y[len(y)-1:])
		next := smp.Pick(shard.TopK(lg[0], shardTopK), recent)
		if tok.IsStop(next) {
			break
		}
		gen = append(gen, next)
		recent[next] = true
		if len(gen) > 64 {
			delete(recent, gen[len(gen)-65])
		}
		in = []int32{next}
	}
	return gen
}

func TestSIAPooledModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tiny.gguf")
	if err := shardtest.Write(path, shardtest.Default); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	var served atomic.Int64
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _ := os.Open(path)
		defer f.Close()
		cw := &countRW{ResponseWriter: w}
		http.ServeContent(cw, r, "tiny.gguf", fi.ModTime(), f)
		served.Add(cw.n)
	}))
	defer files.Close()
	oldLadder := shard.Ladder
	shard.Ladder = []shard.Source{{ID: "tiny", Name: "Tiny Test", URL: files.URL + "/tiny.gguf", Size: fi.Size(), Params: 1}}
	oldTemp, oldChance, oldSync, oldPick := shardTemp, shardAuditChance, shardAuditSync, shardAuditPick
	shardTemp, shardAuditChance, shardAuditSync, shardAutoTick = 0, 0, true, false
	defer func() {
		shard.Ladder, shardTemp, shardAuditChance, shardAuditSync, shardAuditPick, shardAutoTick = oldLadder, oldTemp, oldChance, oldSync, oldPick, true
		shardFault.Store(nil)
		shardTamper.Store(nil)
	}()

	w := newWorld(t)
	names := []string{"A", "B", "C", "D", "E"}
	nodes := map[string]*node{}
	var all []*Manager
	for _, n := range names {
		nd := w.node(t)
		nodes[n] = nd
		all = append(all, nd.m)
		w.mine(t, nd.addr(t), 2)
	}
	w.mine(t, w.miner, blockchain.CoinbaseMaturity)
	for _, n := range names {
		sendPlain(t, w, nodes[n], nodes[n].m.siaAddr(), blockchain.Coin, "fund SIA")
	}
	w.mine(t, w.miner, 1)
	ctx := context.Background()
	join := func(ns ...string) {
		t.Helper()
		for _, n := range ns {
			nodes[n].m.AI = nil // pooled-model workers only: no AI engine needed
			if _, err := nodes[n].m.SetSIA(SIASettings{Enabled: true, Slots: 1, PricePer1k: siaDefaultPrice, ShardMB: 2048}); err != nil {
				t.Fatal(err)
			}
			nodes[n].m.siaMaintain()
		}
		w.mine(t, w.miner, 1)
	}
	plan := func(ns ...string) {
		t.Helper()
		for _, n := range ns {
			resetShardCaches(all...)
			set, _ := nodes[n].m.shardOn()
			if err := nodes[n].m.shardPlan(ctx, set); err != nil {
				t.Fatalf("%s: %v", n, err)
			}
		}
		resetShardCaches(all...)
	}
	d := nodes["D"].m // D only asks

	// 1. Workers pick layers the pool lacks, and download only those.
	join("A", "B")
	served.Store(0)
	plan("A", "B")
	for _, n := range []string{"A", "B"} {
		v := nodes[n].m.shardWorkerView()
		if v.State != "ready" || v.Total != shardtest.Default.Layers {
			t.Fatalf("%s: %+v", n, v)
		}
	}
	for _, n := range []string{"A", "B"} {
		var have int64
		ents, _ := os.ReadDir(filepath.Join(nodes[n].m.dataDir(), "sia-models", "tiny"))
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "r-") {
				i, _ := e.Info()
				have += i.Size()
			}
		}
		if have == 0 || have >= fi.Size()*9/10 {
			t.Fatalf("%s keeps %d of %d bytes: not just its layers", n, have, fi.Size())
		}
	}
	sa, sb := nodes["A"].m.shardLocalStatus(), nodes["B"].m.shardLocalStatus()
	if sa.B-sa.A >= shardtest.Default.Layers || (sa.A == sb.A && sa.B == sb.B) {
		t.Fatalf("spans A %d-%d B %d-%d", sa.A, sa.B, sb.A, sb.B)
	}
	pv, _, _ := d.shardPool(ctx)
	if pv.Online || pv.Ready != 2 {
		t.Fatalf("two workers must not be enough: %+v", pv)
	}
	join("C", "E")
	plan("C", "E")
	pv, _, _ = d.shardPool(ctx)
	if !pv.Online || !pv.Complete || pv.Ready != 4 || pv.Model != "Tiny Test" {
		t.Fatalf("pool %+v", pv)
	}
	t.Logf("coverage %v (spares %v)", pv.Coverage, pv.Spares)

	// 2. D (not a member) asks: the pooled model answers, D pays the workers.
	q := "what is the answer to the question of the chain?"
	ans, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: q})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Pooled == nil || ans.Pooled.Tokens == 0 || ans.Answer == "" || ans.Free || ans.FeeUnits == 0 || len(ans.Pooled.Route) < 2 {
		t.Fatalf("answer %+v pooled %+v", ans, ans.Pooled)
	}
	covered := 0
	for _, h := range ans.Pooled.Route {
		var a, b int
		if _, err := fmtSscanf(h.Layers, &a, &b); err == nil {
			covered += b - a + 1
		}
	}
	if covered != shardtest.Default.Layers {
		t.Fatalf("route covers %d layers: %+v", covered, ans.Pooled.Route)
	}
	_, _, tok, _ := d.shardModel(ctx, shard.Ladder[0])
	prompt := tok.Chat([]shard.ChatMsg{{Role: "system", Content: shardSystem}, {Role: "user", Content: q}})
	ref := tok.Decode(localGreedy(t, path, prompt, ans.Pooled.Tokens, tok))
	t.Logf("pooled: %q\nlocal:  %q\n%+v", ans.Answer, strings.TrimSpace(ref), *ans.Pooled)
	if agree := prefixAgree(ans.Answer, strings.TrimSpace(ref)); agree < 0.6 {
		t.Fatalf("pooled answer differs from the model run in one place (%.0f%% agree)", agree*100)
	}
	d.siaSettle(true)
	w.mine(t, w.miner, 1)
	var paid uint64
	for _, n := range []string{"A", "B", "C", "E"} {
		paid += nodes[n].m.siaPaidTotal(d.siaAddr(), nodes[n].m.siaAddr())
	}
	if paid != ans.FeeUnits {
		t.Fatalf("paid %d of %d", paid, ans.FeeUnits)
	}
	shardForceRelay = false

	// 2b. Through relays (small requests, compact encoding): the same answer, more or less.
	shardForceRelay = true
	resetShardCaches(all...)
	ansR, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: q})
	shardForceRelay = false
	if err != nil || ansR.Pooled == nil || ansR.Pooled.Route[0].Via != "relay" {
		t.Fatalf("relayed: %+v %v", ansR.Pooled, err)
	}
	t.Logf("relayed answer agrees %.0f%% (compact encoding)", prefixAgree(ansR.Answer, ans.Answer)*100)
	if ansR.Pooled.Tokens == 0 || ansR.Answer == "" {
		t.Fatal("no relayed answer")
	}

	// 2c. A slow pool keeps the wait short: the answer ends early (at a
	// sentence if it can), says why, and progress shows what it is doing.
	resetShardCaches(all...)
	shardGenBudget = 0
	prog := &SIAProgress{}
	ansT, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: q, Progress: prog})
	shardGenBudget = 3 * time.Minute
	if err != nil || ansT.Pooled == nil || !strings.Contains(ansT.Note, "kept this answer short") || ansT.Pooled.Tokens >= ans.Pooled.Tokens || ansT.Pooled.Tokens < 8 {
		t.Fatalf("time budget: %+v %+v %v (full answer had %d tokens)", ansT, ansT.Pooled, err, ans.Pooled.Tokens)
	}
	if !strings.Contains(prog.stage, "pooled model") {
		t.Fatalf("progress stage %q", prog.stage)
	}
	// far too slow and a panel is online: the panel answers instead
	shardSlowCheck, shardMinRate = 0, 1e9
	resetShardCaches(all...)
	ansS, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: q})
	shardSlowCheck, shardMinRate = 40*time.Second, 0.6
	panel := len(d.siaLiveNodes(ctx)) >= siaMinNodes
	t.Logf("slow pool (panel online: %v): err=%v note=%q pooled=%v", panel, err, ansS.Note, ansS.Pooled != nil)
	if panel && err == nil && ansS.Pooled != nil {
		t.Fatal("a far too slow pooled model answered although the panel could")
	}
	if !panel && (err != nil || ansS.Pooled == nil) { // no panel: slow is better than nothing
		t.Fatalf("no panel, slow pool: %v", err)
	}

	// 3. A member asks free.
	resetShardCaches(all...)
	ansA, err := nodes["A"].m.SIAAsk(ctx, SIAAskArgs{Prompt: "how is the pool?"})
	if err != nil || ansA.Pooled == nil || !ansA.Free || ansA.FeeUnits != 0 {
		t.Fatalf("member: %+v %v", ansA, err)
	}

	// 4. A worker drops out in the middle of an answer: another takes over
	// its layers (replaying the conversation) and the answer is the same.
	var calls sync.Map
	var dropped atomic.Value
	fault := func(m *Manager) error {
		if m == d {
			return nil
		}
		v, _ := calls.LoadOrStore(m, new(atomic.Int32))
		n := v.(*atomic.Int32).Add(1)
		if dropped.Load() == nil && n == 3 {
			dropped.Store(m)
		}
		if dropped.Load() == m {
			return errors.New("crashed")
		}
		return nil
	}
	shardFault.Store(&fault)
	resetShardCaches(all...)
	ans2, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: q})
	shardFault.Store(nil)
	if err != nil {
		t.Fatal(err)
	}
	if ans2.Pooled == nil || ans2.Pooled.Failovers == 0 {
		t.Fatalf("no failover happened: %+v", ans2.Pooled)
	}
	if agree := prefixAgree(ans2.Answer, ans.Answer); agree < 0.6 {
		t.Fatalf("answer after failover differs: %q vs %q", ans2.Answer, ans.Answer)
	}
	t.Logf("failover: %+v", ans2.Pooled.Route)

	// 5. A dishonest worker (returns wrong numbers) is caught by a spot check:
	// not paid and avoided.
	evil := nodes["C"].m
	evilAddr := evil.addr(evil.siaAddr())
	tamper := func(m *Manager, y [][]float32) {
		if m == evil {
			for _, v := range y {
				for i := range v {
					v[i] = v[i]*1.3 + 0.5
				}
			}
		}
	}
	shardTamper.Store(&tamper)
	shardAuditChance = 1
	shardAuditPick = func(c []*shardSeg) *shardSeg {
		for _, s := range c {
			if s.peer.st.Addr == evilAddr {
				return s
			}
		}
		return c[0]
	}
	// make the dishonest worker look reliable so routes pick it
	d.mu.Lock()
	for _, n := range []string{"A", "B", "C", "E"} {
		a := nodes[n].m.addr(nodes[n].m.siaAddr())
		if a == evilAddr {
			d.sia().Rel[a] = &siaRel{Sent: 40, OK: 40}
		} else {
			d.sia().Rel[a] = &siaRel{Sent: 40, OK: 20}
		}
	}
	d.mu.Unlock()
	caught := false
	for i := 0; i < 8 && !caught; i++ {
		resetShardCaches(all...)
		a3, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: "why is the block ten?"})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("try %d: evil %s route %+v audit %q", i, shortAddr(evilAddr), a3.Pooled.Route, a3.Pooled.Audit)
		caught = d.shardBanned()[evilAddr]
	}
	shardTamper.Store(nil)
	shardAuditChance = 0
	if !caught {
		t.Fatal("the dishonest worker was not caught")
	}
	if !d.shardBanned()[evilAddr] {
		t.Fatal("dishonest worker not avoided")
	}
	resetShardCaches(all...)
	a4, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: q})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range a4.Pooled.Route {
		if h.Node == shortAddr(evilAddr) {
			t.Fatal("route still uses the dishonest worker")
		}
	}

	// 7. Business mode: a 2-of-3 signed announcement lists D as a customer;
	// only nodes that opted in serve it, and 10% goes to the treasury.
	var bkeys []ed25519.PrivateKey
	var bpubs []string
	for i := 0; i < 3; i++ {
		pub, priv, _ := ed25519.GenerateKey(nil)
		bkeys, bpubs = append(bkeys, priv), append(bpubs, hex.EncodeToString(pub))
	}
	oldKeys := bizterms.TrustedKeys
	bizterms.TrustedKeys = bpubs
	defer func() { bizterms.TrustedKeys = oldKeys }()
	treasury := d.addr(w.miner)
	terms := &bizterms.Terms{Network: "regtest", Seq: 1, Enabled: true, FeeBps: 1000, Treasury: treasury, MinPrice: "0.004", Issued: w.clock().Unix(),
		Customers: []bizterms.Customer{{ID: "dco", Name: "D Company", Addr: d.addr(d.siaAddr()), Reserved: 1}}}
	terms.Sign(bkeys[0])
	raw, _ := json.Marshal(terms)
	if _, err := d.SetBizTerms(raw); err == nil {
		t.Fatal("terms with one signature accepted")
	}
	terms.Sign(bkeys[2])
	raw, _ = json.Marshal(terms)
	pub := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.Write(raw) }))
	defer pub.Close()
	oldURL := BizURL
	BizURL = pub.URL
	defer func() { BizURL = oldURL }()
	nodes["A"].m.bizSync(ctx) // from the published file
	BizURL = "http://127.0.0.1:1/none"
	for _, n := range []string{"B", "C", "D", "E"} {
		nodes[n].m.bizSync(ctx) // passed on by pool members
	}
	for _, n := range names {
		if v := nodes[n].m.bizView(); !v.Enabled || v.Seq != 1 || v.Fee != "10%" {
			t.Fatalf("%s did not get the terms: %+v", n, v)
		}
	}
	if d.bizView().Customer == nil || nodes["A"].m.bizView().Customer != nil {
		t.Fatal("customer not recognised")
	}
	d.mu.Lock()
	d.sia().Rel[evilAddr] = &siaRel{Sent: 40, OK: 40} // forgive C for this part
	d.mu.Unlock()
	opted := map[string]bool{}
	for _, n := range []string{"A", "B", "E"} {
		set, _ := nodes[n].m.shardOn()
		set.Business, set.BusinessMin = true, blockchain.Coin/200 // 0.005 per 1k
		if _, err := nodes[n].m.SetSIA(set); err != nil {
			t.Fatal(err)
		}
		opted[shortAddr(nodes[n].m.addr(nodes[n].m.siaAddr()))] = true
	}
	resetShardCaches(all...)
	oweBefore := map[string]uint64{}
	d.mu.Lock()
	for k, v := range d.sia().Owe {
		oweBefore[k] = v
	}
	d.mu.Unlock()
	ab, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: "a business question"})
	if err != nil {
		t.Fatal(err)
	}
	if ab.Pooled == nil {
		t.Fatalf("no pooled answer: %+v", ab)
	}
	if ab.Pooled.Business {
		for _, h := range ab.Pooled.Route {
			if !opted[h.Node] {
				t.Fatalf("business route used %s, which did not opt in", h.Node)
			}
		}
		d.mu.Lock()
		fee := d.sia().Owe[treasury] - oweBefore[treasury]
		d.mu.Unlock()
		if ab.Free || ab.FeeUnits == 0 || fee != ab.FeeUnits/10 && fee != ab.FeeUnits/10-1 && fee+uint64(len(ab.Pooled.Route)) < ab.FeeUnits/10 {
			t.Fatalf("business fee: answer %d treasury %d", ab.FeeUnits, fee)
		}
		t.Logf("business answer: %s VYRN, treasury fee %s VYRN, route %+v", ab.Fee, fmtAmt(fee), ab.Pooled.Route)
	} else if !strings.Contains(ab.Note, "regular pool") {
		t.Fatalf("customer neither served by business nodes nor told why: %+v", ab)
	} else {
		t.Log("opted-in nodes did not cover every layer: regular pool used")
	}
	// nobody opted in: the customer is served as anyone
	for _, n := range []string{"A", "B", "E"} {
		set, _ := nodes[n].m.shardOn()
		set.Business = false
		nodes[n].m.SetSIA(set)
	}
	resetShardCaches(all...)
	bizOffers.mu.Lock()
	bizOffers.m = map[*Manager]map[blockchain.AddrHash]bizOfferCache{}
	bizOffers.mu.Unlock()
	ab2, err := d.SIAAsk(ctx, SIAAskArgs{Prompt: "another business question"})
	if err != nil || ab2.Pooled == nil || ab2.Pooled.Business || !strings.Contains(ab2.Note, "regular pool") {
		t.Fatalf("fallback: %+v %v", ab2, err)
	}
	// an older announcement is ignored, a newer one replaces it
	old := *terms
	old.Seq = 0
	if ok, _ := d.SetBizTerms(raw); ok {
		t.Fatal("same announcement adopted twice")
	}
	off := &bizterms.Terms{Network: "regtest", Seq: 2, Enabled: false, Issued: w.clock().Unix()}
	off.Sign(bkeys[1])
	off.Sign(bkeys[2])
	rawOff, _ := json.Marshal(off)
	if ok, err := d.SetBizTerms(rawOff); !ok || err != nil || d.bizOn() != nil {
		t.Fatalf("switching off: %v %v", ok, err)
	}

	// 6. The wallet's view.
	st := d.SIAStatus(ctx)
	if !st.Pooled.Online || st.Pooled.Model != "Tiny Test" {
		t.Fatalf("status %+v", st.Pooled)
	}
	billed := 0
	for _, n := range []string{"A", "B", "C", "E"} {
		v := nodes[n].m.SIAStatus(ctx)
		if v.Worker.State != "ready" || !v.You.Contributing || v.You.Problem != "" {
			t.Fatalf("worker view %+v %+v", v.Worker, v.You)
		}
		if v.You.Billed != "0" {
			billed++
		}
	}
	if billed < 2 {
		t.Fatal("workers did not bill")
	}
}

type countRW struct {
	http.ResponseWriter
	n int64
}

func (c *countRW) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// prefixAgree: the share of words two answers have in common, in order, from the start.
func prefixAgree(a, b string) float64 {
	wa, wb := strings.Fields(a), strings.Fields(b)
	n := max(len(wa), len(wb))
	if n == 0 {
		return 1
	}
	k := 0
	for k < len(wa) && k < len(wb) && wa[k] == wb[k] {
		k++
	}
	return float64(k) / float64(n)
}

func fmtSscanf(s string, a, b *int) (int, error) {
	p := strings.SplitN(s, "–", 2)
	if len(p) != 2 {
		return 0, errors.New("bad range")
	}
	var err error
	if *a, err = atoiStrict(p[0]); err != nil {
		return 0, err
	}
	if *b, err = atoiStrict(p[1]); err != nil {
		return 0, err
	}
	return 2, nil
}

func atoiStrict(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, errors.New("empty")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}
