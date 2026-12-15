// Package stratum is a Stratum v1 mining server built into vyriond, so
// standard miners (minerd/cpuminer, cgminer, bfgminer, Scrypt ASICs,
// mining rigs) can mine Vyrion blocks directly:
//
//	minerd -a scrypt -o stratum+tcp://<node>:<port> -u <your Vyrion address> -p x
//
// The worker name is the payout address (an optional ".rig1" suffix is allowed).
package stratum

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

const (
	extranonce1Len = 4
	extranonce2Len = 4
	maxJobsPerConn = 16
	refreshEvery   = 30 * time.Second
)

type Server struct {
	Chain   *blockchain.Chain
	Mempool *blockchain.Mempool
	Log     *slog.Logger
	// Share difficulty in Scrypt stratum units (minerd divides by 65536).
	Difficulty float64
	// VarDiff adjusts each miner's share difficulty toward one share per
	// ShareSecs seconds (Difficulty is then the starting/minimum value).
	VarDiff   bool
	ShareSecs float64
	// Connection limits (0 = defaults: 1024 total, 64 per IP address).
	MaxConns      int
	MaxConnsPerIP int
	// Tag written into coinbases mined through this server.
	Tag     string
	OnBlock func(*blockchain.Block)
	// Pool mode: when PoolAddr is set, every block mined through this server
	// pays PoolAddr (the pool shares it out); the worker name is still the
	// miner's own address, which OnShare reports with each accepted share.
	PoolAddr *blockchain.AddrHash
	// OnShare is called for every accepted share: the miner's address, the
	// worker name, the share's difficulty and the block's (both stratum units).
	OnShare func(miner blockchain.AddrHash, worker string, diff, netDiff float64)
	// OnPoolBlock is called after a block found through this server is
	// accepted, with the miner (worker address) whose share solved it.
	OnPoolBlock func(b *blockchain.Block, finder blockchain.AddrHash, worker string)
	// Ready reports whether the node is connected and synced; shares are not
	// accepted while it returns an error (nil = always ready).
	Ready func() error

	mu      sync.Mutex
	conns   map[*conn]bool
	ln      net.Listener
	jobSeq  atomic.Uint64
	enSeq   atomic.Uint32
	enBase  uint32
	perIP   map[string]int
	bans    map[string]time.Time
	stats   Stats
	started time.Time
}

type Stats struct {
	Connections    int               `json:"connections"`
	Workers        []Worker          `json:"workers"`
	SharesAccepted uint64            `json:"shares_accepted"`
	SharesRejected uint64            `json:"shares_rejected"`
	RejectReasons  map[string]uint64 `json:"reject_reasons,omitempty"`
	BlocksFound    uint64            `json:"blocks_found"`
	HashrateEst    float64           `json:"hashrate_estimate"` // hashes/s from accepted shares
	Difficulty     float64           `json:"share_difficulty"`
}

type Worker struct {
	Name      string    `json:"name"`
	Address   string    `json:"address"`
	Accepted  uint64    `json:"accepted"`
	Rejected  uint64    `json:"rejected"`
	Blocks    uint64    `json:"blocks"`
	LastShare time.Time `json:"last_share"`
	Remote    string    `json:"remote"`
	// Hashrate is this connection's speed (hashes/s) estimated from the
	// work in its accepted shares over the last 10 minutes.
	Hashrate   float64 `json:"hashrate"`
	Difficulty float64 `json:"difficulty"` // current share difficulty
}

type job struct {
	id     string
	tpl    *blockchain.Template
	prefix []byte
	suffix []byte
	branch []blockchain.Hash
	ntime  uint32
	diff   float64
	seen   map[string]bool
}

type conn struct {
	s      *Server
	c      net.Conn
	w      *bufio.Writer
	wmu    sync.Mutex
	en1    [extranonce1Len]byte
	payout blockchain.AddrHash
	worker Worker
	authed bool
	subbed bool
	diff   float64
	jobs   map[string]*job
	order  []string
	// Accepted share work in 10-second buckets over the last 10 minutes
	// (a bucket per slot, so any share rate is counted in full).
	workBuckets [shareBuckets]workBucket
	firstShare  time.Time

	mu         sync.Mutex // guards worker, diff, vardiff state, jobs creation
	vdiff      float64
	retargetAt time.Time
	since      int
	sinceWork  float64
	invalid    int // invalid (non-stale) shares // sum of share difficulties since the last retarget
	lastPrev   blockchain.Hash
}

const (
	shareBucketSecs = 10
	shareBuckets    = 60 // 10 minutes
)

type workBucket struct {
	slot int64 // unix time / shareBucketSecs
	work float64
}

type request struct {
	ID     any               `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

// Listen starts serving on addr (e.g. "0.0.0.0:3333").
func (s *Server) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	s.mu.Lock()
	s.ln = ln
	s.conns = map[*conn]bool{}
	s.perIP = map[string]int{}
	s.bans = map[string]time.Time{}
	s.enBase = randU32()
	s.started = time.Now()
	s.mu.Unlock()
	s.Chain.OnNewTip(func(*blockchain.Block) { go s.broadcast(true) })
	go func() {
		t := time.NewTicker(refreshEvery)
		defer t.Stop()
		for range t.C {
			s.mu.Lock()
			closed := s.ln == nil
			s.mu.Unlock()
			if closed {
				return
			}
			s.broadcast(false)
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !s.admit(c) {
				c.Close()
				continue
			}
			go s.serve(c)
		}
	}()
	return nil
}

func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		s.ln.Close()
		s.ln = nil
	}
	for c := range s.conns {
		c.c.Close()
	}
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.RejectReasons = map[string]uint64{}
	for k, v := range s.stats.RejectReasons {
		st.RejectReasons[k] = v
	}
	st.Connections = len(s.conns)
	st.Difficulty = s.Difficulty
	var rate float64
	for c := range s.conns {
		c.mu.Lock()
		if c.authed {
			wk := c.worker
			wk.Hashrate, wk.Difficulty = c.hashrate(), c.diff
			st.Workers = append(st.Workers, wk)
			rate += wk.Hashrate
		}
		c.mu.Unlock()
	}
	st.HashrateEst = rate
	return st
}

// shareTarget for a stratum difficulty: diff1 * 65536 / d (Scrypt convention).
func shareTarget(d float64) *big.Int {
	diff1 := new(big.Int).Lsh(big.NewInt(0xFFFF), 208)
	r := new(big.Rat).SetFrac(new(big.Int).Mul(diff1, big.NewInt(65536)), big.NewInt(1))
	r.Quo(r, new(big.Rat).SetFloat64(d))
	t := new(big.Int).Quo(r.Num(), r.Denom())
	max := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	if t.Cmp(max) > 0 {
		return max
	}
	return t
}

// netDifficulty is the stratum difficulty at which a share is a block.
func netDifficulty(bits uint32) float64 {
	diff1 := new(big.Int).Lsh(big.NewInt(0xFFFF), 208)
	r := new(big.Rat).SetFrac(new(big.Int).Mul(diff1, big.NewInt(65536)), blockchain.CompactToBig(bits))
	f, _ := r.Float64()
	return f
}

func (c *conn) send(v any) {
	b, _ := json.Marshal(v)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	c.w.Write(append(b, '\n'))
	c.w.Flush()
}

func (c *conn) reply(id any, result any, errCode int, msg string) {
	var e any
	if errCode != 0 {
		e = []any{errCode, msg, nil}
	}
	c.send(map[string]any{"id": id, "result": result, "error": e})
}

const (
	banFor          = 10 * time.Minute
	invalidTolerate = 32 // invalid shares allowed before the ratio check bans
)

func ipOf(a net.Addr) string {
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return host
}

// admit applies the ban list and connection caps; on success it counts the
// connection (released in serve).
func (s *Server) admit(nc net.Conn) bool {
	ip := ipOf(nc.RemoteAddr())
	s.mu.Lock()
	defer s.mu.Unlock()
	maxAll, maxIP := s.MaxConns, s.MaxConnsPerIP
	if maxAll <= 0 {
		maxAll = 1024
	}
	if maxIP <= 0 {
		maxIP = 64
	}
	if until, ok := s.bans[ip]; ok {
		if time.Now().Before(until) {
			return false
		}
		delete(s.bans, ip)
	}
	if len(s.conns) >= maxAll || s.perIP[ip] >= maxIP {
		s.Log.Warn("stratum connection refused (limit)", "ip", ip)
		return false
	}
	s.perIP[ip]++
	return true
}

// ban blocks an address for banFor and drops the connection.
func (s *Server) ban(c *conn, why string) {
	ip := ipOf(c.c.RemoteAddr())
	if ip != "127.0.0.1" && ip != "::1" {
		s.mu.Lock()
		s.bans[ip] = time.Now().Add(banFor)
		s.mu.Unlock()
	}
	s.Log.Warn("stratum miner disconnected", "ip", ip, "worker", c.worker.Name, "reason", why)
	c.c.Close()
}

func (s *Server) serve(nc net.Conn) {
	c := &conn{s: s, c: nc, w: bufio.NewWriter(nc), jobs: map[string]*job{}}
	// Unique per connection on this server: base + counter.
	binary.BigEndian.PutUint32(c.en1[:], s.enBase+s.enSeq.Add(1))
	c.worker.Remote = nc.RemoteAddr().String()
	s.mu.Lock()
	s.conns[c] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		ip := ipOf(nc.RemoteAddr())
		if s.perIP[ip]--; s.perIP[ip] <= 0 {
			delete(s.perIP, ip)
		}
		s.mu.Unlock()
		nc.Close()
	}()
	sc := bufio.NewScanner(nc)
	sc.Buffer(make([]byte, 4096), 64<<10)
	for {
		_ = nc.SetReadDeadline(time.Now().Add(10 * time.Minute))
		if !sc.Scan() {
			return
		}
		var req request
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			return
		}
		s.handle(c, &req)
	}
}

func randU32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

func str(p []json.RawMessage, i int) string {
	if i >= len(p) {
		return ""
	}
	var s string
	_ = json.Unmarshal(p[i], &s)
	return s
}

func (s *Server) handle(c *conn, r *request) {
	switch r.Method {
	case "mining.subscribe":
		c.subbed = true
		c.reply(r.ID, []any{
			[]any{[]any{"mining.set_difficulty", "vyr"}, []any{"mining.notify", "vyr"}},
			hex.EncodeToString(c.en1[:]), extranonce2Len,
		}, 0, "")
	case "mining.authorize":
		user := str(r.Params, 0)
		addrStr, _, _ := strings.Cut(user, ".")
		a, err := blockchain.DecodeAddress(addrStr, s.Chain.P.AddrVersion)
		if err != nil {
			c.reply(r.ID, false, 24, "worker name must be your Vyrion payout address: "+err.Error())
			return
		}
		c.mu.Lock()
		c.payout, c.authed = a, true
		c.worker.Name, c.worker.Address = user, addrStr
		c.mu.Unlock()
		c.reply(r.ID, true, 0, "")
		s.Log.Info("stratum worker connected", "worker", user, "remote", c.worker.Remote)
		c.sendJob(true)
	case "mining.submit":
		s.submit(c, r)
	case "mining.extranonce.subscribe", "mining.suggest_difficulty", "mining.suggest_target":
		c.reply(r.ID, true, 0, "")
	case "mining.configure":
		c.reply(r.ID, map[string]any{}, 0, "")
	default:
		c.reply(r.ID, nil, 20, "unsupported method "+r.Method)
	}
}

func (s *Server) broadcast(clean bool) {
	s.mu.Lock()
	var list []*conn
	for c := range s.conns {
		c.mu.Lock()
		if c.authed {
			list = append(list, c)
		}
		c.mu.Unlock()
	}
	s.mu.Unlock()
	for _, c := range list {
		c.sendJob(clean)
	}
}

func swapWords(h blockchain.Hash) string {
	var out [32]byte
	for i := 0; i < 8; i++ {
		for j := 0; j < 4; j++ {
			out[i*4+j] = h[i*4+3-j]
		}
	}
	return hex.EncodeToString(out[:])
}

func be32(v uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return hex.EncodeToString(b[:])
}

func (c *conn) sendJob(clean bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.idleVardiffLocked()
	s := c.s
	tag := s.Tag
	if tag == "" {
		tag = "vyriond stratum"
	}
	pay := c.payout
	if s.PoolAddr != nil {
		pay = *s.PoolAddr
	}
	tpl := s.Chain.NewTemplate(pay, []byte(tag), s.Mempool)
	ntime := uint32(time.Now().Unix())
	if int64(ntime) < tpl.MinTime {
		ntime = uint32(tpl.MinTime)
	}
	pre, suf := tpl.Coinbase.CoinbaseParts()
	ids := make([]blockchain.Hash, 0, len(tpl.Txs)+1)
	ids = append(ids, blockchain.Hash{}) // placeholder for the coinbase
	for _, t := range tpl.Txs {
		ids = append(ids, t.ID())
	}
	j := &job{id: fmt.Sprintf("%x", s.jobSeq.Add(1)), tpl: tpl, prefix: pre, suffix: suf,
		branch: blockchain.MerkleBranch(ids), ntime: ntime, seen: map[string]bool{}}
	branch := make([]string, len(j.branch))
	for i, h := range j.branch {
		branch[i] = hex.EncodeToString(h[:])
	}
	c.wmu.Lock()
	if clean && tpl.Prev != c.lastPrev {
		// New block: old work is stale. (A clean job for a difficulty change
		// keeps old jobs valid so in-flight shares still count.)
		c.lastPrev = tpl.Prev
		c.jobs = map[string]*job{}
		c.order = nil
	}
	c.jobs[j.id] = j
	c.order = append(c.order, j.id)
	if len(c.order) > maxJobsPerConn {
		delete(c.jobs, c.order[0])
		c.order = c.order[1:]
	}
	c.wmu.Unlock()

	d := s.Difficulty
	if c.vdiff > 0 {
		d = c.vdiff
	}
	if nd := netDifficulty(tpl.Bits); d <= 0 || d > nd {
		d = nd // never make shares harder than a block
	}
	j.diff = d
	if d != c.diff {
		c.diff = d
		c.send(map[string]any{"id": nil, "method": "mining.set_difficulty", "params": []any{d}})
	}
	s.Log.Debug("notify", "job", j.id, "clean", clean, "diff", j.diff, "remote", c.worker.Remote)
	c.send(map[string]any{"id": nil, "method": "mining.notify", "params": []any{
		j.id, swapWords(tpl.Prev), hex.EncodeToString(j.prefix), hex.EncodeToString(j.suffix),
		branch, be32(1), be32(tpl.Bits), be32(ntime), clean,
	}})
}

// addWork records an accepted share of difficulty d (caller holds c.mu).
func (c *conn) addWork(now time.Time, d float64) {
	if c.firstShare.IsZero() {
		c.firstShare = now
	}
	slot := now.Unix() / shareBucketSecs
	b := &c.workBuckets[slot%shareBuckets]
	if b.slot != slot {
		b.slot, b.work = slot, 0
	}
	b.work += d
}

// hashrate estimates hashes/s from accepted shares in the last 10 minutes
// (caller holds c.mu). For a miner connected less than 10 minutes it divides
// by the time since its first share, not by the full 10 minutes.
func (c *conn) hashrate() float64 {
	if c.firstShare.IsZero() {
		return 0
	}
	now := time.Now()
	cur := now.Unix() / shareBucketSecs
	var work float64
	for _, b := range c.workBuckets {
		if b.slot > cur-shareBuckets && b.slot <= cur {
			work += b.work
		}
	}
	span := float64(shareBuckets * shareBucketSecs)
	if el := now.Sub(c.firstShare).Seconds(); el < span {
		span = math.Max(el, 30) // at least 30 s, so one early share is not a huge number
	}
	// A share at Scrypt stratum difficulty d takes ~ d * 65536 hashes.
	return work * 65536 / span
}

// vardiffLocked retargets this miner's share difficulty; reports a change.
func (c *conn) vardiffLocked(shareDiff float64) bool {
	s := c.s
	if !s.VarDiff {
		return false
	}
	target := s.ShareSecs
	if target <= 0 {
		target = 15
	}
	now := time.Now()
	if c.retargetAt.IsZero() {
		c.retargetAt = now
	}
	c.since++
	c.sinceWork += shareDiff
	el := now.Sub(c.retargetAt).Seconds()
	spacing := math.Max(4*target, 2)
	flood := c.since >= 30 && el >= 0.5 // far too easy: react fast
	if el < spacing && !flood {
		return false
	}
	cur := c.diff
	if cur <= 0 {
		return false
	}
	// Work-weighted: shares at an older, lower difficulty count for less.
	workRate := c.sinceWork / math.Max(el, 0.1)
	step := 4.0
	if flood && el < spacing {
		step = 64
	}
	nd := math.Max(cur/step, math.Min(cur*step, workRate*target))
	if s.Difficulty > 0 && nd < s.Difficulty {
		nd = s.Difficulty
	}
	c.retargetAt, c.since, c.sinceWork = now, 0, 0
	if math.Abs(nd-cur)/cur < 0.2 {
		return false
	}
	c.vdiff = nd
	return true
}

// idleVardiffLocked lowers difficulty for a miner that has gone quiet
// (its difficulty is too high to find shares).
func (c *conn) idleVardiffLocked() {
	s := c.s
	if !s.VarDiff || c.retargetAt.IsZero() || c.since > 0 || c.diff <= 0 {
		return
	}
	target := s.ShareSecs
	if target <= 0 {
		target = 15
	}
	if time.Since(c.retargetAt).Seconds() > 8*math.Max(4*target, 2) {
		c.vdiff = math.Max(c.diff/4, s.Difficulty)
		c.retargetAt = time.Now()
	}
}

func (s *Server) submit(c *conn, r *request) {
	reject := func(code int, msg string) {
		s.mu.Lock()
		s.stats.SharesRejected++
		if s.stats.RejectReasons == nil {
			s.stats.RejectReasons = map[string]uint64{}
		}
		s.stats.RejectReasons[msg]++
		s.mu.Unlock()
		c.mu.Lock()
		c.worker.Rejected++
		bad := false
		if code != 21 { // stale shares are normal around new blocks
			c.invalid++
			bad = c.invalid > invalidTolerate && c.invalid > 2*int(c.worker.Accepted)
		}
		c.mu.Unlock()
		s.Log.Debug("share rejected", "worker", c.worker.Name, "reason", msg)
		c.reply(r.ID, false, code, msg)
		if bad {
			s.ban(c, "too many invalid shares")
		}
	}
	if !c.authed {
		reject(24, "unauthorized worker")
		return
	}
	if s.Ready != nil {
		if err := s.Ready(); err != nil {
			reject(21, "node not synced with the network yet") // code 21 never counts toward a ban
			return
		}
	}
	jobID, en2Hex, ntimeHex, nonceHex := str(r.Params, 1), str(r.Params, 2), str(r.Params, 3), str(r.Params, 4)
	c.wmu.Lock()
	j := c.jobs[jobID]
	c.wmu.Unlock()
	if j == nil {
		if s.Log.Enabled(nil, slog.LevelDebug) {
			c.wmu.Lock()
			s.Log.Debug("stale job", "job", jobID, "known", fmt.Sprint(c.order), "remote", c.worker.Remote)
			c.wmu.Unlock()
		}
		reject(21, "job not found (stale)")
		return
	}
	en2, err1 := hex.DecodeString(en2Hex)
	ntimeB, err2 := hex.DecodeString(ntimeHex)
	nonceB, err3 := hex.DecodeString(nonceHex)
	if err1 != nil || err2 != nil || err3 != nil || len(en2) != extranonce2Len || len(ntimeB) != 4 || len(nonceB) != 4 {
		reject(20, "malformed submit")
		return
	}
	key := en2Hex + ntimeHex + nonceHex
	if j.seen[key] {
		reject(22, "duplicate share")
		return
	}
	j.seen[key] = true
	ntime := binary.BigEndian.Uint32(ntimeB)
	if int64(ntime) < j.tpl.MinTime || int64(ntime) > time.Now().Unix()+s.Chain.P.MaxFutureSecs {
		reject(20, "ntime out of range")
		return
	}
	var extra [blockchain.ExtraNonceLen]byte
	copy(extra[:4], c.en1[:])
	copy(extra[4:], en2)
	b := j.tpl.Assemble(extra, ntime, binary.BigEndian.Uint32(nonceB))
	pow := blockchain.HashToBig(b.Header.PoW())
	if pow.Cmp(shareTarget(j.diff)) > 0 {
		reject(23, "low difficulty share")
		return
	}
	s.mu.Lock()
	s.stats.SharesAccepted++
	s.mu.Unlock()
	c.mu.Lock()
	c.worker.Accepted++
	c.worker.LastShare = time.Now()
	c.addWork(time.Now(), j.diff)
	retarget := c.vardiffLocked(j.diff)
	miner, wname := c.payout, c.worker.Name
	c.mu.Unlock()
	c.reply(r.ID, true, 0, "")
	if s.OnShare != nil {
		s.OnShare(miner, wname, j.diff, netDifficulty(j.tpl.Bits))
	}
	if retarget {
		c.sendJob(true) // new difficulty: switch the miner to fresh work now
	}

	if pow.Cmp(blockchain.CompactToBig(j.tpl.Bits)) <= 0 {
		ok, err := s.Chain.ProcessBlock(b.Bytes())
		if err != nil || !ok {
			s.Log.Debug("block candidate not on best chain", "height", j.tpl.Height, "err", err)
			return
		}
		s.mu.Lock()
		s.stats.BlocksFound++
		s.mu.Unlock()
		c.mu.Lock()
		c.worker.Blocks++
		c.mu.Unlock()
		s.Log.Info("BLOCK FOUND via stratum", "height", j.tpl.Height, "hash", b.Header.ID().String(), "worker", c.worker.Name)
		if s.OnBlock != nil {
			s.OnBlock(b)
		}
		if s.OnPoolBlock != nil {
			s.OnPoolBlock(b, miner, wname)
		}
	}
}
