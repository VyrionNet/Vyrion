// Package chainnode runs the Vyrion blockchain inside vyriond: block and
// transaction sync with peers, relay, the built-in CPU miner, the Stratum
// server for external miners, and bitcoind-style RPC.
package chainnode

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/pool"
	"github.com/vyrion-network/vyrion-node/internal/stratum"
	"github.com/vyrion-network/vyrion-node/internal/swap"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

const (
	syncEvery      = 15 * time.Second
	maxBlocksBatch = 500
	maxBatchBytes  = 32 << 20
	// maxRelayTxBytes: largest relayed transaction (a dual-signed spend from a
	// quantum-ready address is about 8 KB; 0.20 and older took 4 KB).
	maxRelayTxBytes = 16 << 10
)

type Service struct {
	P       *blockchain.Params
	Chain   *blockchain.Chain
	Mempool *blockchain.Mempool
	Stratum *stratum.Server // nil if disabled
	// Swaps runs VYRN <-> DOGE atomic swaps for the main wallet (nil if none).
	Swaps *swap.Engine
	// Pool is the shared mining pool (nil if disabled); PoolStratum its server.
	Pool        *pool.Pool
	PoolStratum *stratum.Server
	Wallet      *wallet.Wallet
	Log         *slog.Logger
	// Peers returns peer base URLs (e.g. http://1.2.3.4:9737).
	Peers func() []string
	// Self is our external URL, sent so peers can sync back from us (set
	// before Run; later changes go through SetSelf).
	Self     string
	selfDyn  atomic.Value // string
	txqMu    sync.Mutex
	txq      map[string]chan []byte // per-peer ordered transaction relay
	relMu    sync.Mutex
	relSt    map[blockchain.Hash]*RelayStatus // what peers said about our pending transactions
	repaired map[string]time.Time
	lastReb  time.Time
	Client   *http.Client

	StratumURL string // advertised to the UI
	Version    string // node version, sent to peers

	// MineOffline allows mining before any peer has answered (first node of a
	// network, or regtest). Otherwise mining waits until the node has reached
	// the network and caught up, so nobody mines a separate chain by accident.
	MineOffline bool
	// WalletNotify / BlockNotify: commands run on wallet transactions and
	// new best blocks ("%s" = txid / block hash; see notify.go).
	WalletNotify, BlockNotify string
	// IsSeed is set when this node is one of the network's built-in seeds:
	// it may mine with no peers (it is where everybody else connects).
	IsSeed atomic.Bool
	// Halt, when it returns a reason, pauses mining and new transactions from
	// this wallet (a required update has taken effect).
	Halt func() string

	// PayTxFee is the wallet's fee rate in units per byte; 0 = automatic
	// (the mempool's estimate for confirmation within 2 blocks).
	PayTxFee atomic.Uint64
	// LockMaxAmount caps one hash lock made by this wallet unless allow_large
	// is passed (units; 0 = DefaultLockMaxAmount). Setting lockmaxamount.
	LockMaxAmount atomic.Uint64

	mu        sync.Mutex
	peerTips  map[string]PeerTip
	syncKick  chan struct{}
	relayed   map[blockchain.Hash]bool
	syncing   map[string]bool
	serveSem  chan struct{}
	lastBlock time.Time
	mineWait  string
	tipSeen   blockchain.Hash // MiningReady: the tip when it last changed
	tipAt     time.Time       // ...and when that was
	staleWarn bool
	inbound   map[string]*InboundPeer // nodes that connect to us (often behind NAT)
	netc      netCache                // NetworkNodes cache
	started   time.Time

	// built-in CPU miner
	genMu      sync.Mutex
	genCancel  context.CancelFunc
	genThreads int
	genAddr    string
	hashes     atomic.Uint64
	rateMu     sync.Mutex
	rateAt     time.Time
	rateHashes uint64
	rate       float64
	genBlocks  atomic.Uint64
	genOn      atomic.Bool
}

type PeerTip struct {
	URL     string    `json:"url"`
	Height  uint64    `json:"height"`
	Hash    string    `json:"hash"`
	Work    string    `json:"chainwork"`
	Seen    time.Time `json:"seen"`
	Error   string    `json:"error,omitempty"`
	work    *big.Int
	network bool
}

type tipMsg struct {
	Network string `json:"network"`
	Magic   uint32 `json:"magic"`
	Genesis string `json:"genesis"`
	Height  uint64 `json:"height"`
	Hash    string `json:"hash"`
	Work    string `json:"chainwork"`
}

// New wires the service; call Start to begin syncing.
func New(p *blockchain.Params, c *blockchain.Chain, mp *blockchain.Mempool, w *wallet.Wallet, log *slog.Logger) *Service {
	s := &Service{P: p, Chain: c, Mempool: mp, Wallet: w, Log: log,
		Client:   &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		peerTips: map[string]PeerTip{}, syncKick: make(chan struct{}, 1),
		relayed: map[blockchain.Hash]bool{}, started: time.Now(),
		syncing: map[string]bool{}, serveSem: make(chan struct{}, 8), Peers: func() []string { return nil }}
	c.OnNewTip(func(b *blockchain.Block) {
		s.mu.Lock()
		s.lastBlock = time.Now()
		s.mu.Unlock()
		go s.relayBlock(b)
	})
	return s
}

func (s *Service) genesisHash() blockchain.Hash { return s.Chain.NodeAt(0).Hash }

func (s *Service) tip() tipMsg {
	t := s.Chain.Tip()
	return tipMsg{Network: s.P.Name, Magic: s.P.Magic, Genesis: s.genesisHash().String(),
		Height: t.Height, Hash: t.Hash.String(), Work: t.Work.Text(16)}
}

// ---- P2P HTTP endpoints ----------------------------------------------------------

// Handler serves /p2p/chain/*.
//
//	GET  /p2p/chain/tip        our best block
//	POST /p2p/chain/getblocks  {"locator":[hash...],"max":n} -> length-prefixed raw blocks
//	POST /p2p/chain/block      raw block (announce)
//	POST /p2p/chain/tx         raw transaction (relay)
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p2p/chain/tip", func(w http.ResponseWriter, r *http.Request) {
		s.noteInbound(r)
		writeJSON(w, 200, s.tip())
	})
	// Nodes that connect to us, IPs partly hidden (see netnodes.go).
	mux.HandleFunc("GET /p2p/chain/nodes", s.netNodesHandler)
	// Our block locator, so a peer that is ahead of us (but which we cannot
	// reach, e.g. behind NAT) can push us exactly the blocks we are missing.
	mux.HandleFunc("GET /p2p/chain/locator", func(w http.ResponseWriter, r *http.Request) {
		s.noteInbound(r)
		var loc []string
		for _, h := range s.Chain.Locator() {
			loc = append(loc, h.String())
		}
		writeJSON(w, 200, map[string]any{"locator": loc, "height": s.Chain.Height()})
	})
	mux.HandleFunc("POST /p2p/chain/getblocks", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Locator []string `json:"locator"`
			Max     int      `json:"max"`
		}
		s.noteInbound(r)
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req) != nil || len(req.Locator) > 200 {
			writeJSON(w, 400, map[string]string{"error": "bad request"})
			return
		}
		var loc []blockchain.Hash
		for _, h := range req.Locator {
			if x, err := blockchain.ParseHash(h); err == nil {
				loc = append(loc, x)
			}
		}
		if req.Max <= 0 || req.Max > maxBlocksBatch {
			req.Max = maxBlocksBatch
		}
		select { // bound concurrent bulk downloads served to peers
		case s.serveSem <- struct{}{}:
			defer func() { <-s.serveSem }()
		default:
			writeJSON(w, 503, map[string]string{"error": "busy, retry"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		size := 0
		for _, b := range s.Chain.BlocksAfter(loc, req.Max) {
			if size+len(b) > maxBatchBytes {
				break
			}
			size += len(b)
			var lb [4]byte
			binary.LittleEndian.PutUint32(lb[:], uint32(len(b)))
			w.Write(lb[:])
			w.Write(b)
		}
	})
	blocksIn, txsIn := defaultBlockIntake(), defaultTxIntake()
	mux.HandleFunc("POST /p2p/chain/block", blocksIn.guard(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, blockchain.MaxBlockBytes+1024))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "too large"})
			return
		}
		s.noteInbound(r)
		ok, err := s.Chain.ProcessBlock(data)
		res := map[string]any{"accepted": ok}
		switch {
		case errors.Is(err, blockchain.ErrOrphan):
			res["orphan"] = true
			// Sync from the sender only if it is a peer we already know:
			// never fetch a URL chosen by whoever posted the block (SSRF).
			if from := r.Header.Get("X-Vyrion-Peer"); from != "" && s.isPeer(from) {
				s.syncOnce(from)
			} else {
				s.kick()
			}
		case errors.Is(err, blockchain.ErrDuplicate):
			res["duplicate"] = true
		case err != nil:
			res["error"] = err.Error()
		}
		writeJSON(w, 200, res)
	}))
	mux.HandleFunc("POST /p2p/chain/tx", txsIn.guard(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRelayTxBytes))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "too large"})
			return
		}
		t, err := blockchain.DecodeTx(data)
		if err == nil {
			err = s.Mempool.Add(t)
		}
		if err != nil {
			writeJSON(w, 200, map[string]any{"accepted": false, "error": err.Error()})
			return
		}
		s.relayTx(t)
		writeJSON(w, 200, map[string]any{"accepted": true, "txid": t.ID().String()})
	}))
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- relay -------------------------------------------------------------------------

func (s *Service) post(ctx context.Context, url string, body []byte) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	s.tagRequest(req)
	if self := s.self(); self != "" {
		req.Header.Set("X-Vyrion-Peer", self)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out)
	return out, nil
}

func (s *Service) isPeer(u string) bool {
	for _, p := range s.Peers() {
		if p == u {
			return true
		}
	}
	return false
}

// syncOnce starts a sync from u unless one is already running.
func (s *Service) syncOnce(u string) {
	s.mu.Lock()
	if s.syncing[u] {
		s.mu.Unlock()
		return
	}
	s.syncing[u] = true
	s.mu.Unlock()
	go func() {
		defer func() { s.mu.Lock(); delete(s.syncing, u); s.mu.Unlock() }()
		s.syncFrom(context.Background(), u)
	}()
}

func (s *Service) chainPeers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, u := range s.Peers() {
		if pt, ok := s.peerTips[u]; ok && !pt.network {
			continue // different network
		}
		out = append(out, u)
	}
	return out
}

func (s *Service) relayBlock(b *blockchain.Block) {
	id := b.Header.ID()
	s.mu.Lock()
	if s.relayed[id] {
		s.mu.Unlock()
		return
	}
	s.relayed[id] = true
	if len(s.relayed) > 5000 {
		s.relayed = map[blockchain.Hash]bool{id: true}
	}
	s.mu.Unlock()
	raw := b.Bytes()
	for _, u := range s.chainPeers() {
		go func(u string) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, _ = s.post(ctx, u+"/p2p/chain/block", raw)
		}(u)
	}
}

// relayTx sends a transaction to every peer. Each peer gets transactions in
// the order we accepted them (one queue per peer): several transactions from
// the same address must arrive in nonce order, or the peer drops the later ones.
func (s *Service) relayTx(t *blockchain.Tx) {
	raw := t.Bytes()
	for _, u := range s.chainPeers() {
		select {
		case s.txQueue(u) <- raw:
		default: // that peer is far behind (offline?): it catches up from blocks
		}
	}
}

func (s *Service) txQueue(peer string) chan []byte {
	s.txqMu.Lock()
	defer s.txqMu.Unlock()
	if s.txq == nil {
		s.txq = map[string]chan []byte{}
	}
	q := s.txq[peer]
	if q == nil {
		q = make(chan []byte, 512)
		s.txq[peer] = q
		go s.txSender(peer, q)
	}
	return q
}

func (s *Service) txSender(peer string, q chan []byte) {
	idle := time.NewTimer(5 * time.Minute)
	defer idle.Stop()
	for {
		select {
		case raw := <-q:
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			out, err := s.post(ctx, peer+"/p2p/chain/tx", raw)
			cancel()
			s.noteRelay(peer, raw, out, err)
			if !idle.Stop() {
				<-idle.C
			}
			idle.Reset(5 * time.Minute)
		case <-idle.C:
			s.txqMu.Lock()
			if len(q) == 0 {
				delete(s.txq, peer)
				s.txqMu.Unlock()
				return
			}
			s.txqMu.Unlock()
			idle.Reset(5 * time.Minute)
		}
	}
}

// RelayStatus is what the network said about a transaction we relayed.
type RelayStatus struct {
	Accepted  int       // peers that took it (or already had or confirmed it)
	Rejected  int       // peers that refused it
	LastError string    // the last refusal
	Tried     time.Time // last time we sent it
}

// noteRelay records a peer's answer; a peer that is missing earlier
// transactions of the same sender ("bad nonce") is sent those first.
func (s *Service) noteRelay(peer string, raw []byte, out map[string]any, err error) {
	t, derr := blockchain.DecodeTx(raw)
	if derr != nil {
		return
	}
	id := t.ID()
	ok := err == nil && out["accepted"] == true
	msg, _ := out["error"].(string)
	if !ok && err == nil && (strings.Contains(msg, "already in mempool") || strings.Contains(msg, "already confirmed")) {
		ok = true
	}
	s.relMu.Lock()
	if s.relSt == nil {
		s.relSt = map[blockchain.Hash]*RelayStatus{}
	}
	st := s.relSt[id]
	if st == nil {
		if len(s.relSt) > 5000 {
			s.relSt = map[blockchain.Hash]*RelayStatus{}
		}
		st = &RelayStatus{}
		s.relSt[id] = st
	}
	st.Tried = time.Now()
	if ok {
		st.Accepted++
	} else {
		st.Rejected++
		if err != nil {
			st.LastError = "could not reach " + peer
		} else {
			st.LastError = msg
		}
	}
	s.relMu.Unlock()
	var want uint64
	gap := false
	if !ok && err == nil && strings.Contains(msg, "bad nonce") {
		if i := strings.Index(msg, "expected "); i >= 0 {
			if _, e := fmt.Sscanf(msg[i:], "expected %d", &want); e == nil && want < t.Nonce {
				gap = true
			}
		}
	}
	key := peer + "|" + id.String()
	s.relMu.Lock()
	if gap && time.Since(s.repaired[key]) < 2*time.Minute {
		gap = false // repaired recently: don't loop
	}
	if gap {
		if s.repaired == nil || len(s.repaired) > 5000 {
			s.repaired = map[string]time.Time{}
		}
		s.repaired[key] = time.Now()
	}
	s.relMu.Unlock()
	if gap {
		// the peer lacks this sender's earlier pending transactions: send them in order
		for _, p := range s.senderChain(t.From()) {
			if p.Nonce < t.Nonce {
				select {
				case s.txQueue(peer) <- p.Bytes():
				default:
				}
			}
		}
		select {
		case s.txQueue(peer) <- raw:
		default:
		}
	}
}

// senderChain is a sender's pending transactions in nonce order.
func (s *Service) senderChain(from blockchain.AddrHash) []*blockchain.Tx {
	var out []*blockchain.Tx
	for _, t := range s.Mempool.All() {
		if t.From() == from {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Nonce < out[b].Nonce })
	return out
}

// TxRelayStatus says how far a pending transaction got.
func (s *Service) TxRelayStatus(id blockchain.Hash) (RelayStatus, bool) {
	s.relMu.Lock()
	defer s.relMu.Unlock()
	st := s.relSt[id]
	if st == nil {
		return RelayStatus{}, false
	}
	return *st, true
}

// rebroadcast sends pending transactions again (in each sender's nonce
// order), so one that a busy, offline or out-of-date peer missed still
// reaches the miners. Called from the sync loop every few minutes.
func (s *Service) rebroadcast() {
	if time.Since(s.lastReb) < 2*time.Minute {
		return
	}
	s.lastReb = time.Now()
	all := s.Mempool.All()
	sort.SliceStable(all, func(a, b int) bool {
		fa, fb := all[a].From(), all[b].From()
		if fa != fb {
			return bytes.Compare(fa[:], fb[:]) < 0
		}
		return all[a].Nonce < all[b].Nonce
	})
	n := 0
	for _, t := range all {
		if time.Since(s.Mempool.Added(t.ID())) < time.Minute {
			continue // just relayed
		}
		if n++; n > 300 {
			break
		}
		s.relayTx(t)
	}
}

// SubmitTx adds a local transaction to the mempool and relays it.
func (s *Service) SubmitTx(t *blockchain.Tx) error {
	if s.Halt != nil {
		if why := s.Halt(); why != "" {
			return errors.New(why)
		}
	}
	if err := s.Mempool.Add(t); err != nil {
		return err
	}
	s.relayTx(t) // in order (it only queues)
	return nil
}

// ---- sync --------------------------------------------------------------------------

func (s *Service) kick() {
	select {
	case s.syncKick <- struct{}{}:
	default:
	}
}

// Run syncs with peers until ctx ends.
func (s *Service) Run(ctx context.Context) {
	go s.notifyLoop(ctx)
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	s.syncAll(ctx)
	for {
		select {
		case <-ctx.Done():
			s.SetGenerate(false, 0, "")
			return
		case <-t.C:
		case <-s.syncKick:
		}
		s.syncAll(ctx)
		s.rebroadcast()
	}
}

func (s *Service) syncAll(ctx context.Context) {
	var wg sync.WaitGroup
	for _, u := range s.Peers() {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			s.syncFrom(ctx, u)
		}(u)
	}
	wg.Wait()
}

func (s *Service) fetchTip(ctx context.Context, u string) (tipMsg, error) {
	var t tipMsg
	req, _ := http.NewRequestWithContext(ctx, "GET", u+"/p2p/chain/tip", nil)
	s.tagRequest(req)
	resp, err := s.Client.Do(req)
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return t, fmt.Errorf("peer has no chain endpoint (HTTP %d; old version?)", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&t)
	return t, err
}

func (s *Service) setPeer(u string, pt PeerTip) {
	s.mu.Lock()
	s.peerTips[u] = pt
	s.mu.Unlock()
}

// syncFrom downloads blocks from u while it has more work than us.
func (s *Service) syncFrom(ctx context.Context, u string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for round := 0; round < 10_000; round++ {
		t, err := s.fetchTip(ctx, u)
		if err != nil {
			s.setPeer(u, PeerTip{URL: u, Seen: time.Now(), Error: err.Error(), network: true})
			return
		}
		pt := PeerTip{URL: u, Height: t.Height, Hash: t.Hash, Work: t.Work, Seen: time.Now()}
		if t.Magic != s.P.Magic || t.Genesis != s.genesisHash().String() {
			pt.Error = "peer is on a different network (" + t.Network + ")"
			s.setPeer(u, pt)
			return
		}
		pt.network = true
		pt.work, _ = new(big.Int).SetString(t.Work, 16)
		s.setPeer(u, pt)
		if pt.work != nil && pt.work.Cmp(s.Chain.Tip().Work) < 0 {
			s.pushTo(ctx, u) // the peer is behind: send what it lacks
			return
		}
		if pt.work == nil || pt.work.Cmp(s.Chain.Tip().Work) <= 0 {
			return
		}
		n, err := s.fetchBlocks(ctx, u)
		if err != nil {
			s.Log.Warn("block download failed", "peer", u, "err", err)
			return
		}
		if n == 0 {
			return
		}
	}
}

func (s *Service) fetchBlocks(ctx context.Context, u string) (int, error) {
	var loc []string
	for _, h := range s.Chain.Locator() {
		loc = append(loc, h.String())
	}
	body, _ := json.Marshal(map[string]any{"locator": loc, "max": maxBlocksBatch})
	req, _ := http.NewRequestWithContext(ctx, "POST", u+"/p2p/chain/getblocks", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	s.tagRequest(req)
	resp, err := s.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	r := io.LimitReader(resp.Body, maxBatchBytes+maxBlocksBatch*4+1024)
	applied, got := 0, 0
	before := s.Chain.Height()
	for {
		var lb [4]byte
		if _, err := io.ReadFull(r, lb[:]); err != nil {
			break
		}
		n := binary.LittleEndian.Uint32(lb[:])
		if n > blockchain.MaxBlockBytes {
			return applied, errors.New("oversized block from peer")
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return applied, err
		}
		got++
		_, err := s.Chain.ProcessBlock(data)
		switch {
		case err == nil, errors.Is(err, blockchain.ErrDuplicate):
			applied++
		case errors.Is(err, blockchain.ErrOrphan):
			return applied, errors.New("peer sent a block we cannot connect")
		default:
			return applied, fmt.Errorf("peer sent an invalid block: %w", err)
		}
	}
	if got > 0 {
		s.Log.Info("synced blocks", "peer", u, "received", got, "height", s.Chain.Height(), "was", before)
	}
	return got, nil
}

// PeerTips is a snapshot of what each peer reported.
func (s *Service) PeerTips() []PeerTip {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PeerTip, 0, len(s.peerTips))
	for _, p := range s.peerTips {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URL < out[j].URL })
	return out
}

// BestPeerHeight is the highest height a same-network peer reported.
func (s *Service) BestPeerHeight() uint64 {
	var h uint64
	for _, p := range s.PeerTips() {
		if p.network && p.Error == "" && p.Height > h {
			h = p.Height
		}
	}
	return h
}

// Syncing reports whether a peer has a longer chain than ours.
func (s *Service) Syncing() bool {
	tip := s.Chain.Tip()
	for _, p := range s.PeerTips() {
		if p.work != nil && p.Error == "" && p.work.Cmp(tip.Work) > 0 {
			return true
		}
	}
	return false
}

// ---- built-in CPU miner ---------------------------------------------------------------

// SetGenerate starts/stops CPU mining to addr with threads (0 = all cores - 1).
func (s *Service) SetGenerate(on bool, threads int, addr string) error {
	s.genMu.Lock()
	defer s.genMu.Unlock()
	if s.genCancel != nil {
		s.genCancel()
		s.genCancel = nil
		s.genThreads = 0
		s.genOn.Store(false)
	}
	if !on {
		return nil
	}
	if addr == "" && s.Wallet != nil {
		addr = s.Wallet.DefaultAddress()
	}
	payout, err := blockchain.DecodeAddress(addr, s.P.AddrVersion)
	if err != nil {
		return fmt.Errorf("mining address: %w", err)
	}
	if threads <= 0 {
		threads = runtime.NumCPU() - 1
		if threads < 1 {
			threads = 1
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.genCancel, s.genThreads, s.genAddr = cancel, threads, addr
	s.genOn.Store(true)
	for i := 0; i < threads; i++ {
		go s.mineLoop(ctx, payout, uint32(i))
	}
	s.Log.Info("CPU mining started", "threads", threads, "address", addr)
	return nil
}

func (s *Service) mineLoop(ctx context.Context, payout blockchain.AddrHash, thread uint32) {
	var round uint32
	for ctx.Err() == nil {
		if err := s.MiningReady(); err != nil {
			s.setMineWait(err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		s.setMineWait("")
		tpl := s.Chain.NewTemplate(payout, []byte("vyriond cpu"), s.Mempool)
		tip := tpl.Prev
		ts := uint32(time.Now().Unix())
		if int64(ts) < tpl.MinTime {
			ts = uint32(tpl.MinTime)
		}
		var extra [blockchain.ExtraNonceLen]byte
		binary.BigEndian.PutUint32(extra[:4], 0xC0000000|thread)
		binary.BigEndian.PutUint32(extra[4:], round)
		round++
		b := tpl.Assemble(extra, ts, 0)
		target := blockchain.CompactToBig(tpl.Bits)
		deadline := time.Now().Add(5 * time.Second)
		for n := uint32(0); ; n++ {
			b.Header.Nonce = n
			pow := b.Header.PoW()
			s.hashes.Add(1)
			if blockchain.HashToBig(pow).Cmp(target) <= 0 {
				if ok, err := s.Chain.ProcessBlock(b.Bytes()); ok && err == nil {
					s.genBlocks.Add(1)
					s.Log.Info("BLOCK FOUND (cpu miner)", "height", tpl.Height, "hash", b.Header.ID().String())
				}
				break
			}
			if n&63 == 63 {
				if ctx.Err() != nil || time.Now().After(deadline) || s.Chain.Tip().Hash != tip {
					break
				}
			}
			if n == ^uint32(0) {
				break
			}
		}
	}
}

// Generate reports CPU-miner state.
func (s *Service) Generate() (on bool, threads int, addr string, hps float64, blocks uint64) {
	s.genMu.Lock()
	on, threads, addr = s.genCancel != nil, s.genThreads, s.genAddr
	s.genMu.Unlock()
	return on, threads, addr, s.HashRate(), s.genBlocks.Load()
}

// HashRate of the built-in miner (hashes/s, smoothed).
func (s *Service) HashRate() float64 {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	now := time.Now()
	h := s.hashes.Load()
	if s.rateAt.IsZero() {
		s.rateAt, s.rateHashes = now, h
		return 0
	}
	if dt := now.Sub(s.rateAt).Seconds(); dt >= 2 {
		inst := float64(h-s.rateHashes) / dt
		if s.rate == 0 {
			s.rate = inst
		} else {
			s.rate = 0.5*s.rate + 0.5*inst
		}
		s.rateAt, s.rateHashes = now, h
	}
	if !s.genOn.Load() {
		s.rate = 0
	}
	return s.rate
}

// ---- helpers ----------------------------------------------------------------------

// FormatAmount renders base units as a VYRN decimal string.
func FormatAmount(v uint64) string {
	return fmt.Sprintf("%d.%08d", v/blockchain.Coin, v%blockchain.Coin)
}

// ParseAmount reads "1.5" (VYRN, up to 8 decimals) into base units.
func ParseAmount(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("amount required")
	}
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if len(frac) > 8 {
		return 0, errors.New("at most 8 decimal places")
	}
	for _, r := range whole + frac {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid amount %q", s)
		}
	}
	if len(whole) > 9 {
		return 0, errors.New("amount too large")
	}
	var w, f uint64
	for _, r := range whole {
		w = w*10 + uint64(r-'0')
	}
	frac += strings.Repeat("0", 8-len(frac))
	for _, r := range frac {
		f = f*10 + uint64(r-'0')
	}
	v := w*blockchain.Coin + f
	if v > blockchain.MaxSupply {
		return 0, errors.New("amount exceeds max supply")
	}
	return v, nil
}

func hexOrText(b []byte) string {
	for _, c := range b {
		if c < 32 || c > 126 {
			return "hex:" + hex.EncodeToString(b)
		}
	}
	return string(b)
}

// ProbePeer reports whether u answers as a Vyrion node on our network (used
// by peers' reachability checks).
func (s *Service) ProbePeer(ctx context.Context, u string) bool {
	t, err := s.fetchTip(ctx, u)
	return err == nil && t.Genesis == s.genesisHash().String()
}

// SetSelf changes our advertised direct URL ("" when only reachable via a relay).
func (s *Service) SetSelf(u string) { s.selfDyn.Store(u) }

func (s *Service) self() string {
	if v, ok := s.selfDyn.Load().(string); ok {
		return v
	}
	return s.Self
}

// MiningReady says whether mining now would extend the real chain: the node
// has reached at least one peer on this network (outbound, or a node that
// connects to us) and is not behind it.
func (s *Service) MiningReady() error {
	if s.Halt != nil {
		if why := s.Halt(); why != "" {
			return errors.New(why)
		}
	}
	if s.P.Name == "regtest" {
		return nil
	}
	// A peer saying it is ahead pauses the miner only while that claim is
	// backed by blocks we actually receive. Heights and work in headers and
	// status answers are not proven, so a claim that brings no new block
	// for staleClaim is ignored instead of stopping mining for good.
	stalled := s.tipStalled()
	if s.Syncing() && !stalled {
		tip := s.Chain.Tip()
		return fmt.Errorf("catching up with the network (block %d of %d); mining starts when synced", tip.Height, s.BestPeerHeight())
	}
	inbound := s.InboundPeers()
	h := s.Chain.Height()
	for _, p := range inbound {
		if p.Height > h+2 && !stalled { // a node that connects to us is ahead: it pushes us its blocks
			return fmt.Errorf("receiving newer blocks from the network (block %d of %d); mining starts when caught up", h, p.Height)
		}
	}
	if s.MineOffline || s.IsSeed.Load() || len(inbound) > 0 {
		return nil
	}
	for _, p := range s.PeerTips() {
		if p.network && p.Error == "" && time.Since(p.Seen) < 10*time.Minute {
			return nil
		}
	}
	return errors.New("not connected to the Vyrion network yet; mining starts once a peer answers (check your internet connection, or add a peer with addnode=)")
}

// staleClaim is how long "a peer is ahead" may hold the miner without any
// new block arriving.
var staleClaim = 5 * time.Minute

// tipStalled reports whether our tip has not changed for staleClaim. It is
// only used to stop unproven "ahead" claims from pausing the miner.
func (s *Service) tipStalled() bool {
	tip := s.Chain.Tip()
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if tip.Hash != s.tipSeen || s.tipAt.IsZero() {
		s.tipSeen, s.tipAt, s.staleWarn = tip.Hash, now, false
		return false
	}
	if now.Sub(s.tipAt) < staleClaim {
		return false
	}
	if !s.staleWarn {
		s.staleWarn = true
		if s.Log != nil {
			s.Log.Warn("a peer reports a longer chain but no new block has arrived; mining resumes on our chain", "height", tip.Height)
		}
	}
	return true
}

func (s *Service) setMineWait(msg string) {
	s.mu.Lock()
	changed := s.mineWait != msg
	s.mineWait = msg
	s.mu.Unlock()
	if changed && msg != "" {
		s.Log.Info("CPU miner waiting", "reason", msg)
	}
}

// MineWait is why the CPU miner is paused ("" = mining).
func (s *Service) MineWait() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mineWait
}

// ---- inbound nodes and pushing blocks -------------------------------------------

// InboundPeer is a node that connects to us. Nodes behind NAT can't be
// reached, but they poll us; that still makes us part of the network.
type InboundPeer struct {
	IP       string    `json:"ip"`
	Height   uint64    `json:"height"`
	Version  string    `json:"version,omitempty"`
	First    time.Time `json:"first_seen"`
	Last     time.Time `json:"last_seen"`
	Requests uint64    `json:"requests"`
}

// tagRequest tells the peer which network we are on and how far we are.
func (s *Service) tagRequest(r *http.Request) {
	r.Header.Set("X-Vyrion-Genesis", s.genesisHash().String())
	r.Header.Set("X-Vyrion-Height", strconv.FormatUint(s.Chain.Height(), 10))
	if s.Version != "" {
		r.Header.Set("X-Vyrion-Version", s.Version)
	}
}

// noteInbound records a node on our network contacting us.
func (s *Service) noteInbound(r *http.Request) {
	if r.Header.Get("X-Vyrion-Genesis") != s.genesisHash().String() {
		return // not a (current) Vyrion node on our network
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return
	}
	h, _ := strconv.ParseUint(r.Header.Get("X-Vyrion-Height"), 10, 64)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inbound == nil {
		s.inbound = map[string]*InboundPeer{}
	}
	p := s.inbound[ip]
	if p == nil {
		if len(s.inbound) >= 4096 {
			for k, v := range s.inbound {
				if now.Sub(v.Last) > 30*time.Minute {
					delete(s.inbound, k)
				}
			}
		}
		p = &InboundPeer{IP: ip, First: now}
		s.inbound[ip] = p
	}
	p.Last, p.Requests = now, p.Requests+1
	if h > 0 {
		p.Height = h
	}
	if v := r.Header.Get("X-Vyrion-Version"); v != "" && len(v) < 32 {
		p.Version = v
	}
}

// InboundPeers lists nodes that contacted us in the last 10 minutes.
func (s *Service) InboundPeers() []InboundPeer {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []InboundPeer
	for _, p := range s.inbound {
		if time.Since(p.Last) < 10*time.Minute {
			out = append(out, *p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

// pushTo sends peer u the blocks it is missing (up to one batch per round),
// found from its locator. This is how nodes behind NAT keep a public node
// (such as a seed) up to date when it cannot download from them.
func (s *Service) pushTo(ctx context.Context, u string) {
	req, _ := http.NewRequestWithContext(ctx, "GET", u+"/p2p/chain/locator", nil)
	s.tagRequest(req)
	resp, err := s.Client.Do(req)
	if err != nil {
		return
	}
	var lr struct {
		Locator []string `json:"locator"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&lr)
	resp.Body.Close()
	if err != nil || len(lr.Locator) == 0 || len(lr.Locator) > 200 {
		return
	}
	var loc []blockchain.Hash
	for _, h := range lr.Locator {
		if x, err := blockchain.ParseHash(h); err == nil {
			loc = append(loc, x)
		}
	}
	blocks := s.Chain.BlocksAfter(loc, maxBlocksBatch)
	sent := 0
	for _, raw := range blocks {
		res, err := s.post(ctx, u+"/p2p/chain/block", raw)
		if err != nil {
			break
		}
		if ok, _ := res["accepted"].(bool); !ok {
			if dup, _ := res["duplicate"].(bool); !dup {
				break
			}
		}
		sent++
	}
	if sent > 0 {
		s.Log.Info("sent missing blocks to a peer that was behind", "peer", u, "blocks", sent)
	}
}

// ---- work for other built-in miners (GPU) -------------------------------------------

// MiningJob is a block template ready to hash: an 80-byte header whose last 4
// bytes are the nonce.
type MiningJob struct {
	Header []byte
	Target *big.Int
	Height uint64
	Submit func(nonce uint32) (bool, error)
	Stale  func() bool
}

// MiningWork builds a template paying addr (or the wallet's default address).
// worker and round make each job's coinbase, and so its header, unique.
func (s *Service) MiningWork(addr, tag string, worker, round uint32) (*MiningJob, error) {
	if err := s.MiningReady(); err != nil {
		return nil, err
	}
	if addr == "" && s.Wallet != nil {
		addr = s.Wallet.DefaultAddress()
	}
	payout, err := blockchain.DecodeAddress(addr, s.P.AddrVersion)
	if err != nil {
		return nil, fmt.Errorf("mining address: %w", err)
	}
	tpl := s.Chain.NewTemplate(payout, []byte(tag), s.Mempool)
	ts := uint32(time.Now().Unix())
	if int64(ts) < tpl.MinTime {
		ts = uint32(tpl.MinTime)
	}
	var extra [blockchain.ExtraNonceLen]byte
	binary.BigEndian.PutUint32(extra[:4], 0xD0000000|worker&0x0FFFFFFF)
	binary.BigEndian.PutUint32(extra[4:], round)
	b := tpl.Assemble(extra, ts, 0)
	made, prev := time.Now(), tpl.Prev
	return &MiningJob{
		Header: b.Header.Bytes(),
		Target: blockchain.CompactToBig(tpl.Bits),
		Height: tpl.Height,
		Submit: func(nonce uint32) (bool, error) {
			b.Header.Nonce = nonce
			ok, err := s.Chain.ProcessBlock(b.Bytes())
			if ok && err == nil {
				s.Log.Info("BLOCK FOUND ("+tag+")", "height", tpl.Height, "hash", b.Header.ID().String())
			}
			return ok && err == nil, err
		},
		// Refresh when the tip moves, and every 20 s to pick up new transactions.
		Stale: func() bool { return s.Chain.Tip().Hash != prev || time.Since(made) > 20*time.Second },
	}, nil
}
