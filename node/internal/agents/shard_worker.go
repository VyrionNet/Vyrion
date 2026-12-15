package agents

// SIA's pooled model, worker side.
//
// A node that mines SIA can lend memory (and optionally its graphics card) to
// SIA's pooled model: one large model whose layers are spread over many nodes.
// Each worker downloads only the layers it serves (HTTP range requests on the
// model file), keeps them in memory, and computes them when a coordinator
// sends it the hidden state of a conversation. Workers pick the layers that
// the pool has the fewest copies of, so every layer ends up on two or more
// nodes: all parts are used, no single part is needed.
//
// Only the typed operations of a transformer run here (see internal/shard);
// sessions are opened with a signed handshake and then encrypted end to end.
// Limits on memory, sessions and request sizes keep a worker safe from
// careless or hostile callers. The pool picks the largest model of the ladder
// it can hold twice over, so it grows with the network.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/shard"
)

const (
	shardMaxCtx      = 4096
	shardMaxN        = 512 // positions per forward call
	shardMaxTop      = 64
	shardIdle        = 3 * time.Minute
	shardStatusTTL   = 45 * time.Second
	shardMaxBody     = 12 << 20
	shardUpgradeWait = 10 * time.Minute
	shardReplicas    = 2.0 // pooled memory per model byte needed to keep spares
)

// Test hooks: a failing or a dishonest worker; no background planning.
var (
	shardAutoTick = true
	shardFault    atomic.Pointer[func(m *Manager) error]
	shardTamper   atomic.Pointer[func(m *Manager, y [][]float32)]
)

// shardStatus is what a worker tells the pool about itself (signed).
type shardStatus struct {
	Addr     string  `json:"addr"`
	PubKey   string  `json:"pubkey"`
	Host     string  `json:"host"`
	Model    string  `json:"model"` // ladder id ("" = none)
	FP       string  `json:"fp"`    // model header fingerprint
	Layers   int     `json:"layers"`
	A        int     `json:"a"`
	B        int     `json:"b"`
	Embed    bool    `json:"embed"`
	Head     bool    `json:"head"`
	State    string  `json:"state"` // off | waiting | downloading | loading | ready | error
	Progress float64 `json:"progress"`
	LentMB   int     `json:"lent_mb"`
	GPU      string  `json:"gpu,omitempty"`
	Sessions int     `json:"sessions"`
	MaxSess  int     `json:"max_sessions"`
	Busy     bool    `json:"busy"`
	Price    uint64  `json:"price_per_1k"`
	Version  string  `json:"version"`
	Unix     int64   `json:"unix"`
	Sig      string  `json:"sig"`
}

func (s *shardStatus) digest() []byte {
	h := sha256.Sum256([]byte(fmt.Sprintf("vyrion-shard-status-v1|%s|%s|%s|%s|%d|%d|%d|%t|%t|%s|%d|%d|%d|%d|%s|%d",
		s.Addr, s.Host, s.Model, s.FP, s.Layers, s.A, s.B, s.Embed, s.Head, s.State, s.LentMB, s.Sessions, s.MaxSess, s.Price, s.Version, s.Unix)))
	return h[:]
}

// usable: the worker can serve sessions now.
func (s *shardStatus) usable() bool { return s.State == "ready" && s.FP != "" && s.B > s.A }

// claims: the worker counts toward its layers' coverage (serving or getting there).
func (s *shardStatus) claims() bool {
	return (s.State == "ready" || s.State == "downloading" || s.State == "loading") && s.FP != "" && s.B > s.A
}

type shardSess struct {
	mu       sync.Mutex
	id       string
	ch       *shard.Channel
	s        *shard.Session
	part     *shard.Model
	from     string
	a, b     int
	embed    bool
	head     bool
	priority bool
	free     bool
	price    uint64
	work     float64 // token-layers computed
	charged  uint64  // what the session cost so far (what the caller pays)
	net      uint64  // our share of it (business: minus the treasury fee)
	biz      bool    // a business customer's session
	feeBps   int
	lastNs   atomic.Int64 // last use (read without the session lock)
}

type prioLock struct {
	mu     sync.Mutex
	cond   *sync.Cond
	busy   bool
	hiWait int
}

func (l *prioLock) lock(hi bool) {
	l.mu.Lock()
	if l.cond == nil {
		l.cond = sync.NewCond(&l.mu)
	}
	if hi {
		l.hiWait++
	}
	for l.busy || (!hi && l.hiWait > 0) {
		l.cond.Wait()
	}
	if hi {
		l.hiWait--
	}
	l.busy = true
	l.mu.Unlock()
}

func (l *prioLock) unlock() {
	l.mu.Lock()
	l.busy = false
	if l.cond != nil {
		l.cond.Broadcast()
	}
	l.mu.Unlock()
}

func (l *prioLock) isBusy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.busy
}

// shardRT is a node's worker state (in memory).
type shardRT struct {
	mu        sync.Mutex
	state     string
	detail    string
	model     shard.Source
	fp        string
	file      *shard.File
	store     *shard.Store
	part      *shard.Model
	a, b      int
	layers    int
	embed     bool
	head      bool
	have      int64
	total     int64
	gpu       *shard.GPU
	gpuName   string
	gpuLayers int
	sessions  map[string]*shardSess
	opens     map[string][]int64
	compute   prioLock
	busyWork  bool // a download or load is running
	upSince   time.Time
	upTarget  string
	planAt    time.Time
	tokens    int64 // token-layers served (all time, this run)

	statusMu sync.Mutex
	status   map[blockchain.AddrHash]*shardStatusCache
	planMu   sync.Mutex // one plan (download/load) at a time
}

type shardStatusCache struct {
	st shardStatus
	ok bool
	at time.Time
}

var shardRTs = map[*Manager]*shardRT{}
var shardRTMu sync.Mutex

func (m *Manager) shardrt() *shardRT {
	shardRTMu.Lock()
	defer shardRTMu.Unlock()
	r := shardRTs[m]
	if r == nil {
		r = &shardRT{state: "off", sessions: map[string]*shardSess{}, opens: map[string][]int64{}, status: map[blockchain.AddrHash]*shardStatusCache{}}
		shardRTs[m] = r
	}
	return r
}

func (m *Manager) dataDir() string { return filepath.Dir(m.path) }

// shardContributing: this node holds (or is fetching) part of the pooled model.
func (m *Manager) shardContributing() bool {
	if _, on := m.shardOn(); !on {
		return false
	}
	r := m.shardrt()
	r.mu.Lock()
	defer r.mu.Unlock()
	return (r.state == "ready" || r.state == "downloading" || r.state == "loading") && r.b > r.a
}

// shardOn: this node lends memory to the pooled model.
func (m *Manager) shardOn() (SIASettings, bool) {
	m.mu.Lock()
	set := m.sia().Settings
	m.mu.Unlock()
	return set, set.Enabled && set.ShardMB > 0
}

func (m *Manager) shardLocalStatus() shardStatus {
	k := m.siaKey()
	set, on := m.shardOn()
	r := m.shardrt()
	r.mu.Lock()
	s := shardStatus{Addr: m.addr(blockchain.HashPub(k.Public)), PubKey: hex.EncodeToString(k.Public), Host: m.self(), State: r.state,
		Model: r.model.ID, FP: r.fp, A: r.a, B: r.b, Embed: r.embed, Head: r.head, GPU: r.gpuName, Sessions: len(r.sessions),
		MaxSess: m.shardMaxSessLocked(r), Price: set.PricePer1k, Version: SIAVersion, Unix: m.Now().Unix()}
	s.Layers = r.layers
	if r.total > 0 {
		s.Progress = math.Round(float64(r.have)/float64(r.total)*1000) / 1000
	}
	r.mu.Unlock()
	s.Busy = r.compute.isBusy()
	if on {
		s.LentMB = set.ShardMB
	} else {
		s.State = "off"
	}
	if s.State != "ready" && s.State != "downloading" && s.State != "loading" {
		s.A, s.B, s.Embed, s.Head = 0, 0, false, false
	}
	s.Sig = hex.EncodeToString(ed25519.Sign(k.Private, s.digest()))
	return s
}

// shardMaxSessLocked: how many sessions fit in the memory left for caches.
func (m *Manager) shardMaxSessLocked(r *shardRT) int {
	if r.part == nil {
		return 0
	}
	set, _ := m.shardOn()
	free := int64(set.ShardMB)<<20 - r.part.Bytes
	per := r.part.CacheBytes(shardMaxCtx)
	if per <= 0 {
		return 16
	}
	return int(min(16, max(1, free/per)))
}

// shardStatusOf fetches a member's worker status (cached; old nodes have none).
func (m *Manager) shardStatusOf(ctx context.Context, mb siaMember, fresh bool) (shardStatus, bool) {
	r := m.shardrt()
	r.statusMu.Lock()
	c := r.status[mb.Addr]
	r.statusMu.Unlock()
	if c != nil && !fresh && time.Since(c.at) < shardStatusTTL {
		return c.st, c.ok
	}
	var st shardStatus
	ok := false
	if mb.Addr == m.siaAddr() {
		st, ok = m.shardLocalStatus(), true
	} else {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		req, _ := http.NewRequestWithContext(cctx, "GET", mb.Host+"/p2p/agent/shard/status", nil)
		if resp, err := m.Client.Do(req); err == nil {
			if resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&st) == nil {
				pub, _ := hex.DecodeString(st.PubKey)
				sig, _ := hex.DecodeString(st.Sig)
				ok = len(pub) == ed25519.PublicKeySize && string(pub) == string(mb.PubKey) && ed25519.Verify(pub, st.digest(), sig) &&
					absI64(m.Now().Unix()-st.Unix) < 900 && st.A >= 0 && st.B >= st.A && st.B <= 1000 && st.LentMB >= 0
			}
			resp.Body.Close()
		}
		cancel()
	}
	r.statusMu.Lock()
	r.status[mb.Addr] = &shardStatusCache{st: st, ok: ok, at: time.Now()}
	r.statusMu.Unlock()
	return st, ok
}

type shardPeer struct {
	mb siaMember
	st shardStatus
}

// shardPeers: workers of the pool (status fetched in parallel; big pools are sampled).
func (m *Manager) shardPeers(ctx context.Context) []shardPeer {
	mbs := m.siaMembersNow()
	if len(mbs) > 150 {
		shuffle(mbs)
		mbs = mbs[:150]
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var out []shardPeer
	sem := make(chan struct{}, 16)
	for _, mb := range mbs {
		wg.Add(1)
		go func(mb siaMember) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if st, ok := m.shardStatusOf(ctx, mb, false); ok && st.State != "off" {
				mu.Lock()
				out = append(out, shardPeer{mb, st})
				mu.Unlock()
			}
		}(mb)
	}
	wg.Wait()
	sort.Slice(out, func(a, b int) bool { return out[a].st.Addr < out[b].st.Addr })
	return out
}

// ---- choosing the model and the layers --------------------------------------------------

// shardPickModel chooses the ladder model the pool should run: the largest
// whose size the pooled memory covers shardReplicas times over (so every layer
// can have a spare), following the pool's current majority so nodes converge,
// and moving up only after the room has been there for a while (hysteresis).
func shardPickModel(peers []shardStatus, current string, upSince *time.Time, now time.Time) string {
	var capMB float64
	byModel := map[string]float64{}
	for _, p := range peers {
		capMB += float64(p.LentMB)
		if p.claims() && p.Model != "" {
			byModel[p.Model] += float64(p.LentMB)
		}
	}
	fits := func(s shard.Source, f float64) bool { return capMB*(1<<20) >= float64(s.Size)*f }
	idx := func(id string) int {
		for i, s := range shard.Ladder {
			if s.ID == id {
				return i
			}
		}
		return -1
	}
	if i := idx(current); i >= 0 && fits(shard.Ladder[i], shardReplicas) {
		up := -1
		for j := len(shard.Ladder) - 1; j > i; j-- {
			if fits(shard.Ladder[j], shardReplicas*1.3) {
				up = j
				break
			}
		}
		if up < 0 {
			*upSince = time.Time{}
			return current
		}
		if upSince.IsZero() {
			*upSince = now
		}
		if now.Sub(*upSince) >= shardUpgradeWait {
			*upSince = time.Time{}
			return shard.Ladder[up].ID
		}
		return current
	}
	*upSince = time.Time{}
	// follow the majority if it is sound
	best, bestMB := "", 0.0
	for id, mb := range byModel {
		if mb > bestMB || (mb == bestMB && id < best) {
			best, bestMB = id, mb
		}
	}
	if i := idx(best); i >= 0 && fits(shard.Ladder[i], shardReplicas) {
		return best
	}
	for j := len(shard.Ladder) - 1; j >= 0; j-- {
		if fits(shard.Ladder[j], shardReplicas*1.15) {
			return shard.Ladder[j].ID
		}
	}
	if len(shard.Ladder) > 0 && fits(shard.Ladder[0], 1.15) {
		return shard.Ladder[0].ID // a small pool: one copy, no spares yet
	}
	return ""
}

// shardPickSpan chooses the contiguous layers [a, b) this node should hold:
// the window (that fits its memory) covering the layers with the fewest
// copies elsewhere. seed spreads nodes that see the same picture.
func shardPickSpan(layerBytes []int64, embedB, headB, budget int64, cov []int, seed uint64) (int, int) {
	L := len(layerBytes)
	cap := (L*6 + 9) / 10 // no node holds the whole model: at least two take part
	if L <= 2 {
		cap = L
	}
	benefit := func(c int) float64 {
		switch c {
		case 0:
			return 1000
		case 1:
			return 100
		case 2:
			return 10
		}
		return 1
	}
	bestA, bestB, bestScore := 0, 0, -1.0
	for a := 0; a < L; a++ {
		used := int64(0)
		if a == 0 {
			used += embedB
		}
		b := a
		for b < L && b-a < cap {
			add := layerBytes[b]
			if b+1 == L {
				add += headB
			}
			if used+add > budget {
				break
			}
			used += add
			b++
		}
		if b == a {
			continue
		}
		score := 0.0
		k := b - a
		for l := a; l < b; l++ {
			// layers near the ends fit in fewer windows: weigh them up so they get spares too
			wins := min(l+1, k, L-l, L-k+1)
			score += benefit(cov[l]) * float64(k) / float64(max(wins, 1))
		}
		// a little deterministic jitter so equal choices spread out
		h := sha256.Sum256(binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, seed), uint64(a)))
		score += float64(binary.LittleEndian.Uint16(h[:])) / 65536 * 0.5
		if score > bestScore {
			bestA, bestB, bestScore = a, b, score
		}
	}
	return bestA, bestB
}

// shardTick runs the worker: picks the model and layers, downloads, loads,
// and closes idle sessions. Called periodically (and when settings change).
func (m *Manager) shardTick(ctx context.Context) {
	r := m.shardrt()
	m.shardJanitor()
	set, on := m.shardOn()
	if !on {
		m.shardStop("off", "")
		return
	}
	r.mu.Lock()
	if r.busyWork || time.Since(r.planAt) < 50*time.Second && r.state != "off" && r.state != "error" {
		r.mu.Unlock()
		return
	}
	r.busyWork = true
	r.planAt = time.Now()
	r.mu.Unlock()
	go func() {
		defer func() { r.mu.Lock(); r.busyWork = false; r.mu.Unlock() }()
		if err := m.shardPlan(ctx, set); err != nil {
			m.Log.Warn("SIA pooled model", "err", err)
			r.mu.Lock()
			if r.state != "ready" {
				r.state, r.detail = "error", clip(err.Error(), 200)
			} else {
				r.detail = clip(err.Error(), 200)
			}
			r.mu.Unlock()
		}
	}()
}

func (m *Manager) shardStop(state, detail string) {
	r := m.shardrt()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == state && r.part == nil {
		return
	}
	r.state, r.detail = state, detail
	r.part, r.file, r.fp, r.model = nil, nil, "", shard.Source{}
	r.a, r.b, r.layers, r.embed, r.head, r.have, r.total = 0, 0, 0, false, false, 0, 0
	r.sessions = map[string]*shardSess{}
	if r.gpu != nil {
		r.gpu.Close()
		r.gpu, r.gpuName, r.gpuLayers = nil, "", 0
	}
	if r.store != nil {
		r.store.Close()
		r.store = nil
	}
}

func (m *Manager) shardPlan(ctx context.Context, set SIASettings) error {
	r := m.shardrt()
	r.planMu.Lock()
	defer r.planMu.Unlock()
	peers := m.shardPeers(ctx)
	me := m.addr(m.siaAddr())
	var views []shardStatus
	selfSeen := false
	for _, p := range peers {
		views = append(views, p.st)
		if p.st.Addr == me {
			selfSeen = true
		}
	}
	if !selfSeen { // not registered yet: count ourselves anyway
		views = append(views, m.shardLocalStatus())
	}
	r.mu.Lock()
	current := r.model.ID
	target := shardPickModel(views, current, &r.upSince, time.Now())
	r.mu.Unlock()
	if target == "" {
		m.shardStop("waiting", "The pool does not have enough memory for any model yet.")
		return nil
	}
	src, _ := shard.SourceByID(target)
	if target != current {
		m.shardStop("waiting", "")
		m.Log.Info("SIA pooled model", "model", src.Name)
	}
	r.mu.Lock()
	st := r.store
	r.mu.Unlock()
	if st == nil {
		var err error
		if st, err = shard.NewStore(filepath.Join(m.dataDir(), "sia-models", src.ID), src.URL, &http.Client{Timeout: 0}); err != nil {
			return err
		}
		m.shardPruneOtherModels(src.ID)
	}
	f, fp, err := st.Header(ctx)
	if err != nil {
		return fmt.Errorf("model %s: %v", src.Name, err)
	}
	cfg, err := shard.ConfigOf(f)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.model, r.store, r.fp, r.layers = src, st, fp, cfg.Layers
	r.mu.Unlock()

	// coverage by the others
	L := cfg.Layers
	cov := make([]int, L)
	for _, v := range views {
		if v.Addr == me || v.FP != fp || !v.claims() {
			continue
		}
		for l := v.A; l < v.B && l < L; l++ {
			cov[l]++
		}
	}
	lb := make([]int64, L)
	for i := range lb {
		lb[i] = shard.LayerBytes(f, i)
	}
	eb, hb := shard.EndBytes(f)
	budget := int64(float64(int64(set.ShardMB)<<20) * 0.8)
	sa := m.siaAddr()
	seed := binary.LittleEndian.Uint64(sa[:8])
	r.mu.Lock()
	ca, cb, loaded := r.a, r.b, r.part != nil && r.fp == fp
	r.mu.Unlock()
	a, b := shardPickSpan(lb, eb, hb, budget, cov, seed)
	if b <= a {
		m.shardStop("waiting", fmt.Sprintf("The lent memory is too small for one layer of %s (needs about %d MB). Lend more memory.", src.Name, (lb[0]+eb)*5/4>>20))
		return nil
	}
	if loaded {
		// stay put unless we would fill a hole the others leave
		holes, mineMin := 0, 1<<30
		for l := 0; l < L; l++ {
			if cov[l] == 0 && (l < ca || l >= cb) {
				holes++
			}
		}
		for l := ca; l < cb; l++ {
			mineMin = min(mineMin, cov[l])
		}
		fills, spares := 0, 0
		for l := a; l < b; l++ {
			if l < ca || l >= cb {
				if cov[l] == 0 {
					fills++
				}
				if cov[l] <= 1 {
					spares++
				}
			}
		}
		switch {
		case a == ca && b == cb:
			return nil
		case holes > 0 && fills > 0 && mineMin >= 1 && randUint64()%2 == 0:
			// fill a hole (leaving creates none); a coin flip so two nodes
			// holding the same layers don't both move to the same place
		case spares > 0 && mineMin >= 2 && randUint64()%2 == 0:
			// we are a third copy everywhere: become the spare of layers that have none
			// (only now and then, so redundant nodes don't all move at once)
		default:
			return nil
		}
	}
	embed, head := a == 0, b == L
	rs := shard.Ranges(f, a, b, embed, head)
	r.mu.Lock()
	r.state, r.detail, r.a, r.b, r.embed, r.head, r.file = "downloading", "", a, b, embed, head, f
	r.total, r.have = shard.Total(rs), st.HaveBytes(rs)
	r.mu.Unlock()
	if err := st.Download(ctx, rs, func(have, total int64) {
		r.mu.Lock()
		r.have, r.total = have, total
		r.mu.Unlock()
	}); err != nil {
		return fmt.Errorf("downloading layers %d-%d of %s: %v", a, b, src.Name, err)
	}
	r.mu.Lock()
	r.state = "loading"
	r.part, r.sessions = nil, map[string]*shardSess{} // free the old part first
	if r.gpu != nil {
		r.gpu.Close()
		r.gpu, r.gpuName, r.gpuLayers = nil, "", 0
	}
	r.mu.Unlock()
	part, err := shard.Load(f, st.Reader(), a, b, embed, head)
	if err != nil {
		return fmt.Errorf("loading %s: %v", src.Name, err)
	}
	st.Prune(rs)
	var gpu *shard.GPU
	gpuName, gpuN := "", 0
	if set.ShardGPU {
		if g, err := shard.OpenGPU(0); err == nil {
			budgetMB := min(uint64(set.ShardMB), g.MemMB*7/10)
			if n, err := g.Offload(part, budgetMB); err == nil && n > 0 {
				gpu, gpuName, gpuN = g, g.Name, n
			} else {
				g.Close()
			}
		} else {
			m.Log.Info("SIA pooled model: no graphics card", "err", err)
		}
	}
	r.mu.Lock()
	r.part, r.gpu, r.gpuName, r.gpuLayers, r.state, r.detail = part, gpu, gpuName, gpuN, "ready", ""
	r.mu.Unlock()
	m.Log.Info("SIA pooled model ready", "model", src.Name, "layers", fmt.Sprintf("%d-%d of %d", a+1, b, L), "MB", part.Bytes>>20, "gpu", gpuName)
	return nil
}

// shardPruneOtherModels deletes downloaded pieces of models the pool left.
func (m *Manager) shardPruneOtherModels(keep string) {
	dir := filepath.Join(m.dataDir(), "sia-models")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() && e.Name() != keep {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// shardJanitor closes idle sessions. It must never wait for a session's
// lock while holding r.mu: a forward holds the session lock for its whole
// computation and takes r.mu inside it (lock order: session, then r.mu).
func (m *Manager) shardJanitor() {
	r := m.shardrt()
	r.mu.Lock()
	defer r.mu.Unlock()
	cut := time.Now().Add(-shardIdle).UnixNano()
	for id, s := range r.sessions {
		if s.lastNs.Load() < cut {
			delete(r.sessions, id)
		}
	}
	now := m.Now().Unix()
	for k, ts := range r.opens {
		var keep []int64
		for _, t := range ts {
			if now-t < 3600 {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(r.opens, k)
		} else {
			r.opens[k] = keep
		}
	}
}

// ---- serving sessions ------------------------------------------------------------------

func (m *Manager) shardOpen(h *shard.Hello) (*shard.Welcome, error) {
	if _, on := m.shardOn(); !on {
		return nil, errors.New("this node is not lending memory to the pooled model")
	}
	pub, err := shard.VerifyHello(h)
	if err != nil {
		return nil, err
	}
	from := blockchain.HashPub(pub)
	if m.addr(from) != h.From {
		return nil, errors.New("address does not match the key")
	}
	if absI64(m.Now().Unix()-h.Unix) > 600 {
		return nil, errors.New("the request is too old (check the computer's clock)")
	}
	if len(h.Nonce) != 32 || m.seenNonce("shard|"+h.Nonce) {
		return nil, errors.New("replayed request")
	}
	if h.MaxCtx < 16 || h.MaxCtx > shardMaxCtx {
		return nil, errors.New("bad context size")
	}
	r := m.shardrt()
	r.mu.Lock()
	part, fp := r.part, r.fp
	nSess := len(r.sessions)
	maxSess := m.shardMaxSessLocked(r)
	perFrom := 0
	for _, s := range r.sessions {
		if s.from == h.From {
			perFrom++
		}
	}
	recent := len(r.opens[h.From])
	r.mu.Unlock()
	if part == nil || r.state != "ready" {
		return nil, errors.New("this node's part of the pooled model is not ready")
	}
	if h.Model != fp {
		return nil, errors.New("this node runs a different model")
	}
	if h.MaxCtx > part.Cfg.Ctx && part.Cfg.Ctx > 0 {
		return nil, errors.New("context longer than the model's")
	}
	sub, err := part.Sub(h.A, h.B, h.Embed, h.Head)
	if err != nil {
		return nil, err
	}
	if nSess >= maxSess {
		return nil, errors.New("this node is serving as many conversations as its memory allows")
	}
	if perFrom >= 4 || recent >= 300 {
		return nil, errors.New("too many sessions from you")
	}
	// Business mode: listed customers get opted-in nodes' reserved capacity;
	// everyone else leaves that capacity free.
	set, terms, serving := m.bizServing()
	biz := serving && terms.Customer(h.From) != nil
	if serving && !biz && terms.Reserved() > 0 && nSess >= max(1, maxSess-terms.Reserved()) {
		return nil, errors.New("this node's remaining capacity is reserved for business customers")
	}
	free, err := m.siaCredit(from, h.Priority && !biz)
	if err != nil {
		return nil, err
	}
	price := set.PricePer1k
	if h.Priority && free {
		price /= 2
	}
	feeBps := 0
	if biz {
		price, free, feeBps = bizPrice(set, terms), false, terms.FeeBps
	}
	eph, ephHex := shard.NewEphemeral()
	w := &shard.Welcome{Session: randHex(16), Eph: ephHex, Unix: m.Now().Unix(), Price: price, Free: free && !h.Priority && !biz}
	k := m.siaKey()
	w.Sig = hex.EncodeToString(ed25519.Sign(k.Private, w.Digest(h.Digest())))
	ch, err := shard.WorkerChannel(eph, h, w)
	if err != nil {
		return nil, err
	}
	s := &shardSess{id: w.Session, ch: ch, s: sub.NewSession(h.MaxCtx), part: sub, from: h.From, a: h.A, b: h.B, embed: h.Embed, head: h.Head,
		priority: h.Priority, free: w.Free, price: price, biz: biz, feeBps: feeBps}
	s.lastNs.Store(time.Now().UnixNano())
	r.mu.Lock()
	r.sessions[s.id] = s
	r.opens[h.From] = append(r.opens[h.From], m.Now().Unix())
	r.mu.Unlock()
	return w, nil
}

// shardReq is a forward request (inside the encrypted channel).
type shardReq struct {
	Op   string `json:"op"` // fwd | close
	Pos  int    `json:"pos"`
	N    int    `json:"n"`
	In   string `json:"in"`  // tok | f16 | q8
	Out  string `json:"out"` // f16 | q8 | top
	K    int    `json:"k"`
	Rows string `json:"rows"` // all | last (for top)
}

type shardRep struct {
	OK     bool    `json:"ok"`
	Error  string  `json:"error,omitempty"`
	N      int     `json:"n"`
	Out    string  `json:"out"`
	K      int     `json:"k,omitempty"`
	Charge uint64  `json:"charge"` // all of this session so far
	MS     float64 `json:"ms"`
}

func (m *Manager) shardServe(id string, body []byte) ([]byte, int, error) {
	r := m.shardrt()
	r.mu.Lock()
	s := r.sessions[id]
	r.mu.Unlock()
	if s == nil {
		return nil, 404, errors.New("no such session")
	}
	if f := shardFault.Load(); f != nil {
		if err := (*f)(m); err != nil {
			return nil, 500, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	msg, seq, err := s.ch.Open(body, 0)
	if err != nil {
		return nil, 403, err
	}
	s.lastNs.Store(time.Now().UnixNano())
	var q shardReq
	blob, err := shard.Unframe(msg, &q)
	rep := shardRep{}
	var out []byte
	if err == nil {
		out, err = m.shardDo(r, s, &q, blob, &rep)
	}
	if err != nil {
		rep = shardRep{Error: clip(err.Error(), 200), Charge: s.charged}
		out = nil
	} else {
		rep.OK = true
	}
	return s.ch.Seal(shard.Frame(rep, out), seq), 200, nil
}

func (m *Manager) shardDo(r *shardRT, s *shardSess, q *shardReq, blob []byte, rep *shardRep) ([]byte, error) {
	switch q.Op {
	case "close":
		r.mu.Lock()
		delete(r.sessions, s.id)
		r.mu.Unlock()
		rep.Charge = s.charged
		return nil, nil
	case "fwd":
	default:
		return nil, errors.New("unknown operation")
	}
	cfg := s.part.Cfg
	if q.N <= 0 || q.N > shardMaxN {
		return nil, errors.New("bad batch size")
	}
	var x [][]float32
	var err error
	switch {
	case q.In == "tok" && s.embed:
		var toks []int32
		if toks, err = shard.DecodeTokens(blob, q.N, cfg.Vocab); err == nil {
			x, err = s.part.Embed(toks)
		}
	case (q.In == shard.EncF16 || q.In == shard.EncQ8) && !s.embed:
		x, err = shard.DecodeHidden(blob, q.In, q.N, cfg.Embd)
	default:
		err = errors.New("bad input kind")
	}
	if err != nil {
		return nil, err
	}
	if q.Out == "top" && (!s.head || q.K <= 0 || q.K > shardMaxTop) || q.Out != "top" && (s.head || q.Out != shard.EncF16 && q.Out != shard.EncQ8) {
		return nil, errors.New("bad output kind")
	}
	// The owner's own agents come first: wait a little while they use the computer.
	for i := 0; i < 40 && m.ownerBusy(); i++ {
		time.Sleep(500 * time.Millisecond)
	}
	t0 := time.Now()
	r.compute.lock(s.priority || s.biz)
	y, err := s.s.Forward(q.Pos, x)
	if f := shardTamper.Load(); err == nil && f != nil {
		(*f)(m, y)
	}
	var top [][]shard.Cand
	if err == nil && s.head {
		rows := y
		if q.Rows == "last" {
			rows = y[len(y)-1:]
		}
		var lg [][]float32
		if lg, err = s.part.Logits(rows); err == nil {
			for _, l := range lg {
				top = append(top, shard.TopK(l, q.K))
			}
		}
	}
	r.compute.unlock()
	if err != nil {
		return nil, err
	}
	rep.MS = float64(time.Since(t0).Microseconds()) / 1000
	// bill: tokens × share of the model's layers, at the worker's price per 1,000 tokens
	layers := float64(s.b - s.a)
	if s.embed {
		layers += 0.25
	}
	if s.head {
		layers += 0.5
	}
	s.work += float64(q.N) * layers
	r.mu.Lock()
	r.tokens += int64(float64(q.N) * layers)
	r.mu.Unlock()
	if !s.free {
		mult := 1.0
		if s.priority && !s.biz {
			mult = 2
		}
		owed := uint64(s.work / float64(cfg.Layers) * float64(s.price) / 1000 * mult)
		if owed > s.charged {
			s.charged = owed
			net, _ := bizSplit(owed, s.feeBps) // business: the treasury fee is paid to the treasury, not us
			if net > s.net {
				delta := net - s.net
				s.net = net
				m.mu.Lock()
				st := m.sia()
				st.Billed += delta
				st.Debt[s.from] += delta
				m.saveLocked()
				m.mu.Unlock()
			}
		}
	}
	rep.Charge = s.charged
	if s.head {
		rep.N, rep.Out, rep.K = len(top), "top", q.K
		return shard.EncodeTop(top), nil
	}
	rep.N, rep.Out = len(y), q.Out
	return shard.EncodeHidden(y, q.Out), nil
}

func (m *Manager) ownerBusy() bool {
	m.gate.mu.Lock()
	defer m.gate.mu.Unlock()
	return m.gate.work > 0
}

func (m *Manager) shardHandlers(mux *http.ServeMux) {
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /p2p/agent/shard/status", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, m.shardLocalStatus())
	})
	mux.HandleFunc("POST /p2p/agent/shard/open", func(w http.ResponseWriter, r *http.Request) {
		var h shard.Hello
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&h) != nil {
			reply(w, 400, shard.Welcome{Error: "bad request"})
			return
		}
		wl, err := m.shardOpen(&h)
		if err != nil {
			reply(w, 403, shard.Welcome{Error: err.Error()})
			return
		}
		reply(w, 200, wl)
	})
	mux.HandleFunc("POST /p2p/agent/shard/fwd", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("s")
		if !reCID.MatchString(id) {
			reply(w, 400, map[string]string{"error": "bad session"})
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, shardMaxBody))
		if err != nil {
			reply(w, 413, map[string]string{"error": "request too large"})
			return
		}
		out, code, err := m.shardServe(id, body)
		if err != nil {
			reply(w, code, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(200)
		_, _ = w.Write(out)
	})
}

// ShardWorkerView is this node's part of the pooled model, for the wallet.
type ShardWorkerView struct {
	State    string  `json:"state"`
	Detail   string  `json:"detail,omitempty"`
	Model    string  `json:"model,omitempty"`
	Layers   string  `json:"layers,omitempty"`
	Total    int     `json:"total_layers,omitempty"`
	Progress float64 `json:"progress"`
	HaveMB   int64   `json:"have_mb"`
	NeedMB   int64   `json:"need_mb"`
	GPU      string  `json:"gpu,omitempty"`
	GPUMats  int     `json:"gpu_matrices,omitempty"`
	Sessions int     `json:"sessions"`
	Served   int64   `json:"token_layers"`
}

func (m *Manager) shardWorkerView() ShardWorkerView {
	r := m.shardrt()
	r.mu.Lock()
	defer r.mu.Unlock()
	v := ShardWorkerView{State: r.state, Detail: r.detail, Model: r.model.Name, GPU: r.gpuName, GPUMats: r.gpuLayers, Sessions: len(r.sessions), Served: r.tokens,
		HaveMB: r.have >> 20, NeedMB: r.total >> 20}
	if r.file != nil && r.b > r.a {
		if c, err := shard.ConfigOf(r.file); err == nil {
			v.Total = c.Layers
		}
		v.Layers = fmt.Sprintf("%d–%d", r.a+1, r.b)
		if r.embed {
			v.Layers += " + input"
		}
		if r.head {
			v.Layers += " + output"
		}
	}
	if r.total > 0 {
		v.Progress = float64(r.have) / float64(r.total)
	}
	return v
}

func shuffle[T any](s []T) {
	for i := len(s) - 1; i > 0; i-- {
		j := int(randUint64() % uint64(i+1))
		s[i], s[j] = s[j], s[i]
	}
}

func randUint64() uint64 {
	b, _ := hex.DecodeString(randHex(8))
	return binary.LittleEndian.Uint64(b)
}
