package agents

// SIA's pooled model, coordinator side: the asking node runs the conversation.
//
// It plans a route through the workers so that every layer of the model is
// covered once (the first worker takes token ids, the last returns the
// most likely next tokens), opens an encrypted session with each, and then
// generates the answer by passing the hidden state along the route. To go
// faster it guesses several tokens ahead from the conversation itself and has
// the route check all guesses in one pass (speculative decoding).
//
// It keeps a log of what it sent each worker. If a worker drops out, another
// route over the same layers replays the log to rebuild the attention cache
// and the answer carries on (failover). After some answers it replays a
// worker's part on other workers and compares the results (a spot check):
// a worker that returns wrong numbers is caught, not paid, and avoided.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/shard"
)

const (
	shardDirectBudget  = 4 << 20  // request bytes for directly reachable workers
	shardRelayBudget   = 44 << 10 // through relays (they take 64 KB requests)
	shardMaxNew        = 1024
	shardDraft         = 6
	shardTopK          = 40
	shardAuditTol      = 0.015 // relative error; honest workers differ by ~1e-4 (GPU vs CPU) plus storage rounding
	shardMaxFailover   = 4
	shardBanSecs       = 24 * 3600
	shardLocalAuditMax = 1536 << 20 // bytes of layers this node will fetch to settle a dispute
)

// Tunables (tests change them).
var (
	shardTemp        = 0.7
	shardAuditChance = 0.25
	shardAuditSync   = false
	shardAuditPick   = func(c []*shardSeg) *shardSeg { return c[mrand.Intn(len(c))] }
	shardForceRelay  = false // tests: treat every worker as reached through a relay
)

// SIAPooled describes how the pooled model answered.
type SIAPooled struct {
	Model     string        `json:"model"`
	Layers    int           `json:"layers"`
	Route     []SIARouteHop `json:"route"`
	Tokens    int           `json:"tokens"`
	Prompt    int           `json:"prompt_tokens"`
	TokPerSec float64       `json:"tokens_per_sec"`
	Guessed   int           `json:"guessed"`  // draft tokens proposed
	Accepted  int           `json:"accepted"` // draft tokens that were right
	Passes    int           `json:"passes"`   // trips through the route
	Failovers int           `json:"failovers"`
	Audit     string        `json:"audit,omitempty"`
	Business  bool          `json:"business,omitempty"` // served by business-mode nodes
}

// SIARouteHop is one worker on the route.
type SIARouteHop struct {
	Node   string  `json:"node"`
	Layers string  `json:"layers"`
	MS     float64 `json:"ms"`
	Charge string  `json:"charge"`
	Via    string  `json:"via,omitempty"` // "relay" when reached through a relay
	Note   string  `json:"note,omitempty"`
}

type segEntry struct {
	pos  int
	n    int
	rows string // head only: results for all rows or the last
	kind string // tok | f16 | q8
	data []byte
	out  []byte // the worker's answer (q8 hidden, or candidates)
}

type shardSeg struct {
	peer    shardPeer
	a, b    int
	embed   bool
	head    bool
	ch      *shard.Channel
	sid     string
	enc     string
	budget  int
	price   uint64
	free    bool
	charge  uint64 // as reported by the worker
	work    float64
	ms      float64
	log     []segEntry
	relayed bool
}

type shardRoute struct {
	m        *Manager
	src      shard.Source
	fp       string
	cfg      shard.Config
	segs     []*shardSeg
	priority bool
	maxCtx   int
	failover int
	banned   map[string]bool
	peers    []shardPeer
	biz      bool   // a business customer's route (opted-in nodes only)
	feeBps   int    // business: the treasury fee
	treasury string // business: where the fee goes
}

// shardModelCache: headers and tokenizers of pooled models (coordinator side).
type shardModelCache struct {
	mu  sync.Mutex
	src shard.Source
	fp  string
	f   *shard.File
	tok *shard.Tokenizer
}

var shardModels = map[*Manager]*shardModelCache{}
var shardModelsMu sync.Mutex

func (m *Manager) shardModel(ctx context.Context, src shard.Source) (*shard.File, string, *shard.Tokenizer, error) {
	shardModelsMu.Lock()
	c := shardModels[m]
	if c == nil {
		c = &shardModelCache{}
		shardModels[m] = c
	}
	shardModelsMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.src.ID == src.ID && c.f != nil {
		return c.f, c.fp, c.tok, nil
	}
	st, err := shard.NewStore(filepath.Join(m.dataDir(), "sia-models", src.ID), src.URL, &http.Client{Timeout: 2 * time.Minute})
	if err != nil {
		return nil, "", nil, err
	}
	f, fp, err := st.Header(ctx)
	if err != nil {
		return nil, "", nil, err
	}
	tok, err := shard.NewTokenizer(f)
	if err != nil {
		return nil, "", nil, err
	}
	c.src, c.f, c.fp, c.tok = src, f, fp, tok
	return f, fp, tok, nil
}

// ShardPoolView is the pooled model as the wallet shows it.
type ShardPoolView struct {
	Model    string  `json:"model,omitempty"`
	Params   int     `json:"params_b,omitempty"`
	Layers   int     `json:"layers,omitempty"`
	Workers  int     `json:"workers"`
	Ready    int     `json:"ready"`
	Coverage []int   `json:"coverage,omitempty"` // copies of each layer on ready workers
	Complete bool    `json:"complete"`
	Spares   bool    `json:"spares"` // every layer has two or more copies
	LentGB   float64 `json:"lent_gb"`
	Online   bool    `json:"online"` // usable for questions
}

// shardPool groups the pool's workers by model and returns the best usable one.
func (m *Manager) shardPool(ctx context.Context) (ShardPoolView, []shardPeer, shard.Source) {
	peers := m.shardPeers(ctx)
	v := ShardPoolView{}
	byFP := map[string][]shardPeer{}
	for _, p := range peers {
		v.Workers++
		v.LentGB += float64(p.st.LentMB) / 1024
		if p.st.usable() {
			v.Ready++
			byFP[p.st.FP] = append(byFP[p.st.FP], p)
		}
	}
	v.LentGB = math.Round(v.LentGB*10) / 10
	var bestSrc shard.Source
	var best []shardPeer
	bestCov := []int(nil)
	for _, ps := range byFP {
		src, ok := shard.SourceByID(ps[0].st.Model)
		L := ps[0].st.Layers
		if !ok || L <= 0 || L > 1000 {
			continue
		}
		cov := make([]int, L)
		for _, p := range ps {
			if p.st.Layers != L {
				continue
			}
			for l := p.st.A; l < p.st.B && l < L; l++ {
				cov[l]++
			}
		}
		complete := true
		for _, c := range cov {
			complete = complete && c > 0
		}
		better := best == nil || (complete && (bestCov == nil || src.Size > bestSrc.Size)) || (!completeOf(bestCov) && src.Size > bestSrc.Size)
		if better {
			bestSrc, best, bestCov = src, ps, cov
		}
	}
	if best != nil {
		v.Model, v.Params, v.Layers, v.Coverage = bestSrc.Name, bestSrc.Params, len(bestCov), bestCov
		v.Complete = completeOf(bestCov)
		v.Spares = v.Complete
		for _, c := range bestCov {
			v.Spares = v.Spares && c >= 2
		}
		v.Online = v.Complete && len(best) >= siaMinNodes
	} else {
		r := m.shardrt()
		r.mu.Lock()
		if r.model.ID != "" {
			v.Model, v.Params = r.model.Name, r.model.Params
		}
		r.mu.Unlock()
	}
	return v, best, bestSrc
}

func completeOf(cov []int) bool {
	if len(cov) == 0 {
		return false
	}
	for _, c := range cov {
		if c == 0 {
			return false
		}
	}
	return true
}

func (m *Manager) shardBanned() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	now := m.Now().Unix()
	for a, r := range m.sia().Rel {
		if r.Bad > 0 && now-r.BadAt < shardBanSecs {
			out[a] = true
		}
	}
	return out
}

// plan picks workers covering layers [from, to), avoiding exclude.
func (rt *shardRoute) plan(from, to int, exclude map[string]bool) ([]*shardSeg, error) {
	m := rt.m
	m.mu.Lock()
	rel := map[string]float64{}
	for k, r := range m.sia().Rel {
		if r.Sent > 0 {
			rel[k] = float64(r.OK+1) / float64(r.Sent+1)
		}
	}
	m.mu.Unlock()
	var segs []*shardSeg
	c := from
	for c < to {
		var best *shardPeer
		bestScore := math.Inf(-1)
		for i := range rt.peers {
			p := &rt.peers[i]
			if exclude[p.st.Addr] || rt.banned[p.st.Addr] || !(p.st.A <= c && c < p.st.B) || p.st.FP != rt.fp {
				continue
			}
			if c == 0 && !p.st.Embed || min(p.st.B, to) == rt.cfg.Layers && !p.st.Head {
				continue
			}
			if p.st.Sessions >= p.st.MaxSess && p.st.MaxSess > 0 {
				continue
			}
			r, ok := rel[p.st.Addr]
			if !ok {
				r = 0.8
			}
			reach := float64(min(p.st.B, to)-c) / float64(max(to-from, 1))
			load := float64(p.st.Sessions) / float64(max(p.st.MaxSess, 1))
			score := reach*3 + r*2 - load - map[bool]float64{true: 0.3}[p.st.Busy] + mrand.Float64()*0.3
			if score > bestScore {
				best, bestScore = p, score
			}
		}
		if best == nil {
			return nil, fmt.Errorf("no worker holds layer %d", c+1)
		}
		e := min(best.st.B, to)
		segs = append(segs, &shardSeg{peer: *best, a: c, b: e, embed: c == 0, head: e == rt.cfg.Layers, enc: shard.EncF16, budget: shardDirectBudget,
			relayed: shardForceRelay || strings.Contains(best.mb.Host, "/p2p/relay/")})
		c = e
	}
	for _, s := range segs {
		if s.relayed {
			s.enc, s.budget = shard.EncQ8, shardRelayBudget
		}
	}
	return segs, nil
}

// open starts an encrypted session with each segment's worker.
func (rt *shardRoute) open(ctx context.Context, segs []*shardSeg) error {
	m := rt.m
	k := m.siaKey()
	errs := make([]error, len(segs))
	var wg sync.WaitGroup
	for i, s := range segs {
		wg.Add(1)
		go func(i int, s *shardSeg) {
			defer wg.Done()
			if s.peer.mb.Addr == m.siaAddr() {
				errs[i] = rt.openLocal(s)
				return
			}
			priv, eph := shard.NewEphemeral()
			h := &shard.Hello{From: m.addr(blockchain.HashPub(k.Public)), Eph: eph, Unix: m.Now().Unix(), Model: rt.fp, A: s.a, B: s.b,
				Embed: s.embed, Head: s.head, MaxCtx: rt.maxCtx, Priority: rt.priority}
			shard.SignHello(h, k.Private)
			body, _ := json.Marshal(h)
			cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(cctx, "POST", s.peer.mb.Host+"/p2p/agent/shard/open", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := m.Client.Do(req)
			if err != nil {
				errs[i] = errors.New("worker offline")
				return
			}
			defer resp.Body.Close()
			var w shard.Welcome
			if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&w); err != nil || resp.StatusCode != 200 {
				errs[i] = errors.New(orWord(w.Error, resp.Status))
				return
			}
			ch, err := shard.CoordChannel(priv, h, &w, s.peer.mb.PubKey)
			if err != nil || !reCID.MatchString(w.Session) {
				errs[i] = errors.New("worker failed the handshake")
				return
			}
			s.ch, s.sid, s.price, s.free = ch, w.Session, w.Price, w.Free
		}(i, s)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			m.siaNoteRel(segs[i].peer.st.Addr, false)
			return fmt.Errorf("worker %s: %v", shortAddr(segs[i].peer.st.Addr), e)
		}
	}
	return nil
}

// openLocal: this node is on its own route (no network, same code path).
func (rt *shardRoute) openLocal(s *shardSeg) error {
	m := rt.m
	k := m.siaKey()
	priv, eph := shard.NewEphemeral()
	h := &shard.Hello{From: m.addr(blockchain.HashPub(k.Public)), Eph: eph, Unix: m.Now().Unix(), Model: rt.fp, A: s.a, B: s.b,
		Embed: s.embed, Head: s.head, MaxCtx: rt.maxCtx, Priority: rt.priority}
	shard.SignHello(h, k.Private)
	w, err := m.shardOpen(h)
	if err != nil {
		return err
	}
	ch, err := shard.CoordChannel(priv, h, w, k.Public)
	if err != nil {
		return err
	}
	s.ch, s.sid, s.price, s.free = ch, w.Session, w.Price, w.Free
	return nil
}

var errRelayLimit = errors.New("request too large for the relay")

// call sends one request to a segment's worker.
func (rt *shardRoute) call(ctx context.Context, s *shardSeg, q shardReq, blob []byte, timeout time.Duration) (shardRep, []byte, error) {
	m := rt.m
	msg := s.ch.Seal(shard.Frame(q, blob), 0)
	seq := s.ch.Seq()
	var raw []byte
	if s.peer.mb.Addr == m.siaAddr() {
		out, _, err := m.shardServe(s.sid, msg)
		if err != nil {
			return shardRep{}, nil, err
		}
		raw = out
	} else {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req, _ := http.NewRequestWithContext(cctx, "POST", s.peer.mb.Host+"/p2p/agent/shard/fwd?s="+s.sid, bytes.NewReader(msg))
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := m.Client.Do(req)
		if err != nil {
			return shardRep{}, nil, errors.New("worker offline")
		}
		defer resp.Body.Close()
		raw, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if err != nil {
			return shardRep{}, nil, err
		}
		if resp.StatusCode == 413 {
			return shardRep{}, nil, errRelayLimit
		}
		if resp.StatusCode != 200 {
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(raw, &e)
			return shardRep{}, nil, errors.New(orWord(e.Error, resp.Status))
		}
	}
	plain, _, err := s.ch.Open(raw, seq)
	if err != nil {
		return shardRep{}, nil, err
	}
	var rep shardRep
	out, err := shard.Unframe(plain, &rep)
	if err != nil {
		return shardRep{}, nil, err
	}
	if !rep.OK {
		return rep, nil, errors.New(orWord(rep.Error, "worker error"))
	}
	if rep.Charge > s.charge {
		s.charge = rep.Charge
	}
	s.ms += rep.MS
	return rep, out, nil
}

// segInput is what flows into a segment: token ids (first segment) or hidden vectors.
type segInput struct {
	toks []int32
	x    [][]float32
}

func (in segInput) n() int {
	if in.toks != nil {
		return len(in.toks)
	}
	return len(in.x)
}

func (in segInput) slice(a, b int) segInput {
	if in.toks != nil {
		return segInput{toks: in.toks[a:b]}
	}
	return segInput{x: in.x[a:b]}
}

// runSeg runs positions pos.. through one segment (split to fit its request
// budget) and returns hidden vectors, or candidates from the head.
func (rt *shardRoute) runSeg(ctx context.Context, s *shardSeg, pos int, in segInput, rows string, record bool) ([][]float32, [][]shard.Cand, error) {
	per := 4
	if in.toks == nil {
		per = shard.HiddenBytes(s.enc, 1, rt.cfg.Embd)
	}
	outPer := shard.HiddenBytes(s.enc, 1, rt.cfg.Embd)
	if s.relayed {
		outPer = max(outPer, 1) // replies through relays are limited to 1 MB
	}
	chunk := max(1, min(shardMaxN, (s.budget-512)/per))
	if s.relayed && !s.head {
		chunk = min(chunk, (900<<10)/outPer)
	}
	var xs [][]float32
	var tops [][]shard.Cand
	for off := 0; off < in.n(); off += chunk {
		end := min(off+chunk, in.n())
		part := in.slice(off, end)
		q := shardReq{Op: "fwd", Pos: pos + off, N: end - off}
		var blob []byte
		if part.toks != nil {
			q.In, blob = "tok", shard.EncodeTokens(part.toks)
		} else {
			q.In, blob = s.enc, shard.EncodeHidden(part.x, s.enc)
		}
		if s.head {
			q.Out, q.K, q.Rows = "top", shardTopK, rows
		} else {
			q.Out = s.enc
		}
		timeout := time.Duration(30+q.N/4) * time.Second
		rep, out, err := rt.call(ctx, s, q, blob, timeout)
		if errors.Is(err, errRelayLimit) && s.budget > shardRelayBudget {
			s.relayed, s.enc, s.budget = true, shard.EncQ8, shardRelayBudget
			return rt.runSeg(ctx, s, pos, in, rows, record)
		}
		if err != nil {
			return nil, nil, err
		}
		if s.head {
			want := q.N
			if rows == "last" {
				want = 1
			}
			if rep.N != want || rep.K != shardTopK {
				return nil, nil, errors.New("worker sent the wrong number of results")
			}
			c, err := shard.DecodeTop(out, rep.N, rep.K, rt.cfg.Vocab)
			if err != nil {
				return nil, nil, err
			}
			tops = append(tops, c...)
			if record {
				s.log = append(s.log, segEntry{pos: q.Pos, n: q.N, rows: rows, kind: q.In, data: blob, out: out})
			}
		} else {
			if rep.N != q.N || rep.Out != q.Out {
				return nil, nil, errors.New("worker sent the wrong number of results")
			}
			y, err := shard.DecodeHidden(out, q.Out, q.N, rt.cfg.Embd)
			if err != nil {
				return nil, nil, err
			}
			if !saneHidden(y) {
				return nil, nil, errors.New("worker sent impossible values")
			}
			xs = append(xs, y...)
			if record {
				s.log = append(s.log, segEntry{pos: q.Pos, n: q.N, kind: q.In, data: blob, out: shard.EncodeHidden(y, shard.EncQ8)})
			}
		}
		layers := float64(s.b - s.a)
		if s.embed {
			layers += 0.25
		}
		if s.head {
			layers += 0.5
		}
		s.work += float64(q.N) * layers
	}
	return xs, tops, nil
}

func saneHidden(y [][]float32) bool {
	for _, v := range y {
		for _, f := range v {
			if f > 1e6 || f < -1e6 {
				return false
			}
		}
	}
	return true
}

// forward runs positions through the whole route, with failover.
func (rt *shardRoute) forward(ctx context.Context, pos int, toks []int32, rows string) ([][]shard.Cand, error) {
	in := segInput{toks: toks}
	for i := 0; i < len(rt.segs); i++ {
		s := rt.segs[i]
		xs, tops, err := rt.runSeg(ctx, s, pos, in, rows, true)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			rt.m.siaNoteRel(s.peer.st.Addr, false)
			if ferr := rt.replace(ctx, i, err); ferr != nil {
				return nil, ferr
			}
			i-- // rerun this part on the replacement
			continue
		}
		if s.head {
			return tops, nil
		}
		in = segInput{x: xs}
	}
	return nil, errors.New("route has no output head")
}

// replace swaps segment i for another route over the same layers and
// replays its log there, so the new workers have the same attention cache.
func (rt *shardRoute) replace(ctx context.Context, i int, cause error) error {
	if rt.failover >= shardMaxFailover {
		return fmt.Errorf("too many workers dropped out (last: %v)", cause)
	}
	rt.failover++
	old := rt.segs[i]
	rt.banned[old.peer.st.Addr] = true // not again in this answer
	exclude := map[string]bool{}
	for _, s := range rt.segs {
		exclude[s.peer.st.Addr] = true
	}
	subs, err := rt.plan(old.a, old.b, exclude)
	if err != nil {
		return fmt.Errorf("worker %s failed (%v) and no other worker holds its layers", shortAddr(old.peer.st.Addr), cause)
	}
	if err := rt.open(ctx, subs); err != nil {
		return err
	}
	if err := rt.replay(ctx, subs, old.log, true); err != nil {
		return err
	}
	rt.m.Log.Info("SIA pooled model: failover", "from", shortAddr(old.peer.st.Addr), "layers", fmt.Sprintf("%d-%d", old.a, old.b), "to", len(subs))
	rt.closeSegs([]*shardSeg{old})
	segs := append([]*shardSeg{}, rt.segs[:i]...)
	segs = append(segs, subs...)
	rt.segs = append(segs, rt.segs[i+1:]...)
	return nil
}

// replay feeds a segment's logged inputs through subs (a route over the same
// layers) and returns, per entry, the last part's outputs.
func (rt *shardRoute) replay(ctx context.Context, subs []*shardSeg, log []segEntry, record bool) error {
	_, err := rt.replayOut(ctx, subs, log, record, nil)
	return err
}

func (rt *shardRoute) replayOut(ctx context.Context, subs []*shardSeg, log []segEntry, record bool, keep map[int]bool) (map[int][]byte, error) {
	outs := map[int][]byte{}
	for ei, e := range log {
		var in segInput
		if e.kind == "tok" {
			t, err := shard.DecodeTokens(e.data, e.n, rt.cfg.Vocab)
			if err != nil {
				return nil, err
			}
			in.toks = t
		} else {
			x, err := shard.DecodeHidden(e.data, e.kind, e.n, rt.cfg.Embd)
			if err != nil {
				return nil, err
			}
			in.x = x
		}
		rows := e.rows
		if rows == "" {
			rows = "all"
		}
		for _, s := range subs {
			xs, tops, err := rt.runSeg(ctx, s, e.pos, in, rows, record)
			if err != nil {
				return nil, err
			}
			if s.head {
				if keep[ei] {
					outs[ei] = shard.EncodeTop(tops)
				}
				break
			}
			in = segInput{x: xs}
			if keep[ei] && s == subs[len(subs)-1] {
				outs[ei] = shard.EncodeHidden(xs, shard.EncQ8)
			}
		}
	}
	return outs, nil
}

func (rt *shardRoute) closeSegs(segs []*shardSeg) {
	for _, s := range segs {
		if s.ch == nil {
			continue
		}
		go func(s *shardSeg) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _, _ = rt.call(ctx, s, shardReq{Op: "close"}, nil, 15*time.Second)
		}(s)
	}
}

// bill records what each worker on the route is owed (never more than the
// work could cost at its price).
func (rt *shardRoute) bill(segs []*shardSeg, ans *SIAAnswer) {
	for _, s := range segs {
		if s.free || s.peer.mb.Addr == rt.m.siaAddr() {
			continue
		}
		mult := 1.0
		if rt.priority && !rt.biz {
			mult = 2
		}
		ceiling := uint64(s.work/float64(rt.cfg.Layers)*float64(s.price)/1000*mult) + 1
		owe := min(s.charge, ceiling)
		if owe == 0 {
			continue
		}
		ans.FeeUnits += owe
		if rt.biz { // the node gets its share, the treasury its fee
			node, fee := bizSplit(owe, rt.feeBps)
			rt.m.siaOwe(s.peer.st.Addr, node)
			if fee > 0 {
				rt.m.siaOwe(rt.treasury, fee)
			}
			continue
		}
		rt.m.siaOwe(s.peer.st.Addr, owe)
	}
}

// ---- the answer ------------------------------------------------------------------------

const shardSystem = "You are SIA, Vyrion's pooled AI: one large language model running across many independent computers. " +
	"Answer helpfully, accurately and concisely. Say plainly when you are not sure."

// shardAsk answers with the pooled model. It returns an error (and the caller
// falls back to the panel) when no complete route can be set up.
func (m *Manager) shardAsk(ctx context.Context, msgs []inference.ChatMsg, priority bool, maxNew int, ans *SIAAnswer) (string, error) {
	view, peers, src := m.shardPool(ctx)
	if !view.Online {
		return "", errors.New("the pooled model is not online")
	}
	f, fp, tok, err := m.shardModel(ctx, src)
	if err != nil {
		return "", err
	}
	cfg, err := shard.ConfigOf(f)
	if err != nil {
		return "", err
	}
	var usable []shardPeer
	for _, p := range peers {
		if p.st.FP == fp {
			usable = append(usable, p)
		}
	}
	rt := &shardRoute{m: m, src: src, fp: fp, cfg: cfg, priority: priority, maxCtx: shardMaxCtx, banned: m.shardBanned(), peers: usable}
	if cfg.Ctx > 0 {
		rt.maxCtx = min(rt.maxCtx, cfg.Ctx)
	}
	maxNew = min(maxNew, shardMaxNew)
	// the prompt, trimmed from the oldest history to fit the context
	chat := append([]shard.ChatMsg{{Role: "system", Content: shardSystem}}, toShardMsgs(msgs)...)
	prompt := tok.Chat(chat)
	for len(prompt)+maxNew > rt.maxCtx && len(chat) > 2 {
		chat = append(chat[:1], chat[2:]...)
		prompt = tok.Chat(chat)
	}
	if len(prompt)+maxNew > rt.maxCtx {
		maxNew = rt.maxCtx - len(prompt)
		if maxNew < 32 {
			return "", errors.New("the question is too long for the pooled model")
		}
	}
	// Business customers are served by the nodes that opted in (with the
	// capacity they keep free); if those can't cover the model, as anyone.
	if t := m.bizOn(); t != nil && t.Customer(m.addr(m.siaAddr())) != nil {
		var opted []shardPeer
		for _, p := range usable {
			if m.bizOfferOf(ctx, p.mb) {
				opted = append(opted, p)
			}
		}
		saved := rt.peers
		rt.peers = opted
		if _, err := rt.plan(0, cfg.Layers, nil); err == nil && len(opted) > 0 {
			rt.biz, rt.priority, rt.feeBps, rt.treasury = true, true, t.FeeBps, bizTreasury(m, t)
		} else {
			rt.peers = saved
			ans.Note = "Not enough nodes serving business customers are online, so this answer used the regular pool."
		}
	}
	segs, err := rt.plan(0, cfg.Layers, nil)
	if err != nil {
		return "", err
	}
	rt.segs = segs
	ans.prog.Stage(fmt.Sprintf("connecting to the %d computers that hold the pooled model…", len(segs)))
	if err := rt.open(ctx, segs); err != nil {
		// one more try avoiding the worker that refused
		for _, s := range segs {
			if s.ch == nil {
				rt.banned[s.peer.st.Addr] = true
			}
		}
		rt.closeSegs(segs)
		if segs, err = rt.plan(0, cfg.Layers, nil); err != nil {
			return "", err
		}
		rt.segs = segs
		if err := rt.open(ctx, segs); err != nil {
			rt.closeSegs(segs)
			return "", err
		}
	}
	pooled := &SIAPooled{Model: src.Name, Layers: cfg.Layers, Prompt: len(prompt), Business: rt.biz}
	if rt.biz {
		ans.Free = false // business use is always paid
	}
	ans.Pooled = pooled
	all := append([]*shardSeg{}, rt.segs...)
	defer func() {
		rt.closeSegs(rt.segs)
	}()

	seed := int64(randUint64() >> 1)
	smp := shard.NewSampler(shardTemp, 0.9, seed)
	hist := append([]int32{}, prompt...)
	recent := map[int32]bool{}
	ans.prog.Stage(fmt.Sprintf("the pooled model (%s) is reading your question…", src.Name))
	tops, err := rt.forward(ctx, 0, prompt, "last")
	if err != nil {
		return "", err
	}
	pooled.Passes++
	pos := len(prompt)
	next := smp.Pick(tops[len(tops)-1], recent)
	var gen []int32
	tGen := time.Now()
	lastShow, speedChecked := time.Now(), false
	ans.prog.Stage(fmt.Sprintf("the pooled model (%s) is writing…", src.Name))
	add := func(t int32) {
		gen = append(gen, t)
		hist = append(hist, t)
		recent[t] = true
		if len(gen) > 64 {
			delete(recent, gen[len(gen)-65])
		}
	}
	for !tok.IsStop(next) {
		add(next)
		if len(gen) >= maxNew || pos+2 >= rt.maxCtx {
			break
		}
		draft := shard.Draft(hist, max(0, min(shardDraft, maxNew-len(gen)-1, rt.maxCtx-pos-2)))
		batch := append([]int32{next}, draft...)
		tops, err := rt.forward(ctx, pos, batch, "all")
		if err != nil {
			if len(gen) > 20 { // keep what we have
				ans.Note = "The pooled model lost its workers near the end of this answer, so it may be cut short."
				next = -1
				break
			}
			return "", err
		}
		pooled.Passes++
		pooled.Guessed += len(draft)
		pos++ // next is now in every worker's cache
		// tops[i] is the model's choice after batch[i]: keep the guesses it agrees with
		for i := 0; ; i++ {
			t := smp.Pick(tops[i], recent)
			if i < len(draft) && t == draft[i] && !tok.IsStop(t) && len(gen) < maxNew {
				add(t)
				pooled.Accepted++
				pos++
				continue
			}
			next = t
			break
		}
		if len(gen) >= maxNew {
			break
		}
		el := time.Since(tGen)
		rate := float64(len(gen)) / max(el.Seconds(), 0.001)
		if time.Since(lastShow) > 800*time.Millisecond {
			lastShow = time.Now()
			ans.prog.Partial(tok.Decode(gen))
			ans.prog.Stage(fmt.Sprintf("the pooled model (%s) is writing… %.1f tokens/s", src.Name, rate))
		}
		// Far too slow for this answer: let the panel answer instead, if there is one.
		if !speedChecked && el > shardSlowCheck {
			speedChecked = true
			if rate < shardMinRate && len(gen) < maxNew/3 && len(m.siaLiveNodes(ctx)) >= siaMinNodes {
				return "", fmt.Errorf("it is running too slowly right now (%.1f tokens/s)", rate)
			}
		}
		// Keep the wait reasonable: end the answer at a sentence.
		if el > shardGenBudget && len(gen) >= 16 {
			gen = trimToSentence(tok, gen)
			ans.Note = fmt.Sprintf("SIA kept this answer short because the pooled model is running slowly right now (%.1f tokens/s). Ask a follow-up to hear more.", rate)
			next = -1
			break
		}
	}
	text := strings.TrimSpace(tok.Decode(gen))
	pooled.Tokens = len(gen)
	if d := time.Since(tGen).Seconds(); d > 0 {
		pooled.TokPerSec = math.Round(float64(len(gen))/d*10) / 10
	}
	pooled.Failovers = rt.failover
	// the route as it ended (plus the workers replaced on the way)
	seen := map[*shardSeg]bool{}
	for _, s := range append(all, rt.segs...) {
		if seen[s] {
			continue
		}
		seen[s] = true
		hop := SIARouteHop{Node: shortAddr(s.peer.st.Addr), Layers: fmt.Sprintf("%d–%d", s.a+1, s.b), MS: math.Round(s.ms), Charge: fmtAmt(s.charge)}
		if s.free || s.peer.mb.Addr == m.siaAddr() {
			hop.Charge = "0"
		}
		if s.relayed {
			hop.Via = "relay"
		}
		if rt.banned[s.peer.st.Addr] {
			hop.Note = "dropped out; replaced"
		}
		pooled.Route = append(pooled.Route, hop)
		m.siaNoteRel(s.peer.st.Addr, !rt.banned[s.peer.st.Addr])
	}
	var billed []*shardSeg
	for s := range seen {
		billed = append(billed, s)
	}
	rt.bill(billed, ans)
	ans.Nodes = len(seen)
	// spot check one worker now and then (in the background; it costs the asker a little)
	if mrand.Float64() < shardAuditChance {
		if shardAuditSync {
			m.shardAudit(rt, ans.T, ans)
		} else {
			go m.shardAudit(rt, ans.T, nil)
		}
	}
	if text == "" {
		return "", errors.New("the pooled model gave an empty answer")
	}
	return text, nil
}

func toShardMsgs(msgs []inference.ChatMsg) []shard.ChatMsg {
	out := make([]shard.ChatMsg, 0, len(msgs))
	for _, x := range msgs {
		if x.Role == "system" || x.Role == "user" || x.Role == "assistant" {
			out = append(out, shard.ChatMsg{Role: x.Role, Content: x.Content})
		}
	}
	return out
}

// ---- spot checks ----------------------------------------------------------------------

// shardAudit replays one worker's part of a finished answer on other workers
// and compares. A mismatch is settled by a third route; the worker that
// disagrees with the other two is marked bad (not paid, avoided for a day).
func (m *Manager) shardAudit(rt *shardRoute, t int64, ans *SIAAnswer) {
	defer func() { _ = recover() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var cands []*shardSeg
	for _, s := range rt.segs {
		if s.peer.mb.Addr != m.siaAddr() && len(s.log) > 0 {
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		return
	}
	s := shardAuditPick(cands)
	result := m.auditSeg(ctx, rt, s)
	if ans != nil && ans.Pooled != nil {
		ans.Pooled.Audit = result
	}
	m.mu.Lock()
	for i := range m.sia().History {
		h := &m.sia().History[i]
		if h.T == t && h.Pooled != nil {
			h.Pooled.Audit = result
		}
	}
	m.saveLocked()
	m.mu.Unlock()
	m.Log.Info("SIA pooled model: spot check", "worker", shortAddr(s.peer.st.Addr), "result", result)
}

// auditSeg returns a short description of the outcome.
func (m *Manager) auditSeg(ctx context.Context, rt *shardRoute, s *shardSeg) string {
	keep := map[int]bool{len(s.log) - 1: true}
	for i := 0; i < 3 && len(s.log) > 1; i++ {
		keep[mrand.Intn(len(s.log))] = true
	}
	run := func(exclude map[string]bool) (map[int][]byte, []string, error) {
		subs, err := rt.plan(s.a, s.b, exclude)
		if err != nil {
			return nil, nil, err
		}
		var who []string
		for _, x := range subs {
			who = append(who, x.peer.st.Addr)
		}
		if err := rt.open(ctx, subs); err != nil {
			return nil, who, err
		}
		defer rt.closeSegs(subs)
		outs, err := rt.replayOut(ctx, subs, s.log, false, keep)
		if err == nil {
			rt.bill(subs, &SIAAnswer{})
		}
		return outs, who, err
	}
	orig := map[int][]byte{}
	for i := range keep {
		orig[i] = s.log[i].out
	}
	ex := map[string]bool{s.peer.st.Addr: true, rt.m.addr(rt.m.siaAddr()): true}
	a, whoA, err := run(ex)
	if err != nil {
		return "skipped (no other workers for those layers)"
	}
	if m.auditAgree(rt, s, orig, a) {
		return "passed: " + shortAddr(s.peer.st.Addr) + " matched another worker"
	}
	for _, w := range whoA {
		ex[w] = true
	}
	b, _, err := run(ex)
	if err != nil {
		// no third worker: settle it here if those layers are small enough to fetch
		if b, err = m.auditLocal(ctx, rt, s, keep); err != nil {
			return "disputed (no third worker to settle it)"
		}
	}
	switch {
	case m.auditAgree(rt, s, a, b):
		m.shardMarkBad(s.peer.st.Addr, s.charge)
		return "FAILED: " + shortAddr(s.peer.st.Addr) + " returned wrong results; it is not paid and is avoided"
	case m.auditAgree(rt, s, orig, b):
		if len(whoA) == 1 {
			m.shardMarkBad(whoA[0], 0)
			return "passed on a second check (the checking worker " + shortAddr(whoA[0]) + " was wrong and is avoided)"
		}
		return "passed on a second check"
	}
	return "disputed (three different results)"
}

// auditLocal computes a segment's logged inputs on this computer (fetching
// those layers once) to settle a dispute when no third worker holds them.
func (m *Manager) auditLocal(ctx context.Context, rt *shardRoute, s *shardSeg, keep map[int]bool) (map[int][]byte, error) {
	f, _, _, err := m.shardModel(ctx, rt.src)
	if err != nil {
		return nil, err
	}
	rs := shard.Ranges(f, s.a, s.b, s.embed, s.head)
	if shard.Total(rs) > shardLocalAuditMax {
		return nil, errors.New("too large to check here")
	}
	dir := filepath.Join(m.dataDir(), "sia-models", "_audit-"+randHex(4))
	defer os.RemoveAll(dir)
	st, err := shard.NewStore(dir, rt.src.URL, &http.Client{Timeout: 10 * time.Minute})
	if err != nil {
		return nil, err
	}
	defer st.Close()
	if err := st.Download(ctx, rs, nil); err != nil {
		return nil, err
	}
	part, err := shard.Load(f, st.Reader(), s.a, s.b, s.embed, s.head)
	if err != nil {
		return nil, err
	}
	sess := part.NewSession(rt.maxCtx)
	outs := map[int][]byte{}
	for i, e := range s.log {
		var x [][]float32
		if e.kind == "tok" {
			t, err := shard.DecodeTokens(e.data, e.n, rt.cfg.Vocab)
			if err != nil {
				return nil, err
			}
			if x, err = part.Embed(t); err != nil {
				return nil, err
			}
		} else if x, err = shard.DecodeHidden(e.data, e.kind, e.n, rt.cfg.Embd); err != nil {
			return nil, err
		}
		y, err := sess.Forward(e.pos, x)
		if err != nil {
			return nil, err
		}
		if !keep[i] {
			continue
		}
		if s.head {
			rows := y
			if e.rows == "last" {
				rows = y[len(y)-1:]
			}
			lg, err := part.Logits(rows)
			if err != nil {
				return nil, err
			}
			var top [][]shard.Cand
			for _, l := range lg {
				top = append(top, shard.TopK(l, shardTopK))
			}
			outs[i] = shard.EncodeTop(top)
		} else {
			outs[i] = shard.EncodeHidden(y, shard.EncQ8)
		}
	}
	return outs, nil
}

func (m *Manager) auditAgree(rt *shardRoute, s *shardSeg, x, y map[int][]byte) bool {
	for i, a := range x {
		b, ok := y[i]
		if !ok {
			return false
		}
		e := s.log[i]
		n := e.n
		if s.head {
			if e.rows == "last" {
				n = 1
			}
			ca, err1 := shard.DecodeTop(a, n, shardTopK, rt.cfg.Vocab)
			cb, err2 := shard.DecodeTop(b, n, shardTopK, rt.cfg.Vocab)
			if err1 != nil || err2 != nil {
				return false
			}
			for r := range ca {
				if !topAgree(ca[r], cb[r]) {
					return false
				}
			}
			continue
		}
		ha, err1 := shard.DecodeHidden(a, shard.EncQ8, n, rt.cfg.Embd)
		hb, err2 := shard.DecodeHidden(b, shard.EncQ8, n, rt.cfg.Embd)
		if err1 != nil || err2 != nil {
			return false
		}
		for r := range ha {
			var num, den float64
			for j := range ha[r] {
				d := float64(ha[r][j] - hb[r][j])
				num += d * d
				den += float64(ha[r][j]) * float64(ha[r][j])
			}
			if den == 0 || math.Sqrt(num/den) > shardAuditTol {
				return false
			}
		}
	}
	return true
}

// topAgree: the same leading candidates with close scores. The inputs are
// replayed byte for byte, so honest workers agree almost exactly.
func topAgree(a, b []shard.Cand) bool {
	if len(a) == 0 || len(b) == 0 || a[0].ID != b[0].ID {
		return false
	}
	lb := map[int32]float32{}
	for _, c := range b {
		lb[c.ID] = c.Logit
	}
	shared := 0
	for i := 0; i < min(10, len(a)); i++ {
		l, ok := lb[a[i].ID]
		if !ok {
			continue
		}
		shared++
		if math.Abs(float64(l-a[i].Logit)) > 0.05+0.005*math.Abs(float64(l)) {
			return false
		}
	}
	return shared >= min(8, len(a))
}

// shardMarkBad records a failed spot check: the worker is avoided for a day
// and what we owe it for that answer is cancelled.
func (m *Manager) shardMarkBad(addr string, unpaid uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.sia()
	r := st.Rel[addr]
	if r == nil {
		r = &siaRel{}
		st.Rel[addr] = r
	}
	r.Bad++
	r.BadAt = m.Now().Unix()
	if unpaid > 0 {
		st.Owe[addr] -= min(st.Owe[addr], unpaid)
		if st.Owe[addr] == 0 {
			delete(st.Owe, addr)
			delete(st.OweAt, addr)
		}
	}
	m.saveLocked()
}

var (
	shardGenBudget = 3 * time.Minute  // longest the pooled model writes one answer
	shardSlowCheck = 40 * time.Second // when it checks its speed
	shardMinRate   = 0.6              // tokens/s below which the panel answers instead
)

// trimToSentence cuts generated tokens back to the last sentence end (if one
// is in the second half), so a time-limited answer doesn't stop mid-word.
func trimToSentence(tok *shard.Tokenizer, gen []int32) []int32 {
	for i := len(gen); i > len(gen)/2; i-- {
		t := strings.TrimRight(tok.Decode(gen[:i]), " ")
		if strings.HasSuffix(t, ".") || strings.HasSuffix(t, "!") || strings.HasSuffix(t, "?") || strings.HasSuffix(t, "\n") {
			return gen[:i]
		}
	}
	return gen
}
