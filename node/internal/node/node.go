// Package node is the Vyrion daemon core: identity, peers, mining (serving
// inference with signed receipts) and validating (spot-checking miners).
package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/identity"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/reports"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
	"github.com/vyrion-network/vyrion-node/internal/work"
)

// Version is set at build time (-X …/internal/node.Version=…); this is the default.
var Version = "0.23.0"

const (
	ProtocolVersion  = 5
	MaxPromptBytes   = 32 << 10
	MaxTokensPerJob  = 1024
	RetainEpochs     = 48
	peerFailureLimit = 5
)

// Hello is a node's signed self-description, served at /p2p/hello.
type Hello struct {
	Protocol  int    `json:"protocol"`
	Version   string `json:"version"`
	NodeID    string `json:"node_id"`
	Pub       string `json:"pub"`
	Role      string `json:"role"`
	ModelID   string `json:"model_id"`
	Principal string `json:"principal"`
	URL       string `json:"url"`
	Unix      int64  `json:"unix"`
	Sig       string `json:"sig,omitempty"`
}

func (h Hello) signingBytes() []byte {
	h.Sig = ""
	b, _ := json.Marshal(h)
	return b
}

func (h Hello) Verify() bool {
	sig, err := hex.DecodeString(h.Sig)
	if err != nil {
		return false
	}
	return identity.Verify(h.NodeID, h.Pub, h.signingBytes(), sig)
}

// Peer is another node we know about.
type Peer struct {
	URL      string    `json:"url"`
	Hello    *Hello    `json:"hello,omitempty"`
	LastSeen time.Time `json:"last_seen"`
	Failures int       `json:"failures"`
}

// EpochResult is a validator's verdict on one epoch.
type EpochResult struct {
	Epoch     int64          `json:"epoch"`
	Miners    []MinerVerdict `json:"miners"`
	Submitted bool           `json:"submitted"`
	Error     string         `json:"error,omitempty"`
	Unix      int64          `json:"unix"`
}

type MinerVerdict struct {
	NodeID    string `json:"node_id"`
	Principal string `json:"principal"`
	Receipts  int    `json:"receipts"`
	Sampled   int    `json:"sampled"`
	Units     uint64 `json:"units"`
	Failed    bool   `json:"failed"`
	Reason    string `json:"reason,omitempty"`
}

type Node struct {
	Cfg     *config.Config
	ID      *identity.Identity
	Backend inference.Backend
	Store   *work.Store
	Chain   reports.Submitter
	Wallet  *wallet.Wallet
	Log     *slog.Logger
	HTTP    *http.Client
	Now     func() time.Time

	started time.Time

	mu        sync.RWMutex
	peers     map[string]*Peer
	selfURLs  map[string]bool // URLs that turned out to be this node (peers gossip them back)
	validated map[int64]*EpochResult
	jobsDone  uint64
	tokensOut uint64
}

func New(cfg *config.Config, id *identity.Identity, backend inference.Backend, store *work.Store,
	sub reports.Submitter, log *slog.Logger) *Node {
	n := &Node{
		Cfg:       cfg,
		ID:        id,
		Backend:   backend,
		Store:     store,
		Chain:     sub,
		Log:       log,
		HTTP:      &http.Client{Timeout: 2 * time.Minute},
		Now:       time.Now,
		started:   time.Now(),
		peers:     map[string]*Peer{},
		validated: map[int64]*EpochResult{},
	}
	for _, u := range cfg.AddNodes {
		n.peers[u] = &Peer{URL: u}
	}
	return n
}

func (n *Node) CurrentEpoch() int64 { return n.Cfg.Epoch(n.Now().Unix()) }

func (n *Node) Hello() Hello {
	h := Hello{
		Protocol:  ProtocolVersion,
		Version:   Version,
		NodeID:    n.ID.ID,
		Pub:       n.ID.PubHex(),
		Role:      n.Cfg.Role,
		ModelID:   n.Backend.ModelID(),
		Principal: n.Cfg.Principal,
		URL:       n.Cfg.ExternalURL,
		Unix:      n.Now().Unix(),
	}
	h.Sig = hex.EncodeToString(n.ID.Sign(h.signingBytes()))
	return h
}

// ---------------------------------------------------------------------------
// Mining
// ---------------------------------------------------------------------------

type JobResult struct {
	JobID   string            `json:"job_id"`
	Text    string            `json:"text"`
	Tokens  []inference.Token `json:"tokens"`
	Receipt work.Receipt      `json:"receipt"`
}

var ErrNotMiner = errors.New("this node is not a miner (set role=miner)")

// Infer runs a job and records a signed receipt for it.
func (n *Node) Infer(ctx context.Context, prompt string, maxTokens int, requester string) (*JobResult, error) {
	if n.Cfg.Role != "miner" {
		return nil, ErrNotMiner
	}
	if len(prompt) == 0 || len(prompt) > MaxPromptBytes {
		return nil, fmt.Errorf("prompt must be 1..%d bytes", MaxPromptBytes)
	}
	if maxTokens <= 0 || maxTokens > MaxTokensPerJob {
		maxTokens = 256
	}
	tokens, err := n.Backend.Generate(ctx, prompt, maxTokens)
	if err != nil {
		return nil, err
	}
	jid := make([]byte, 16)
	_, _ = rand.Read(jid)
	now := n.Now()
	t := work.Transcript{JobID: hex.EncodeToString(jid), Epoch: n.Cfg.Epoch(now.Unix()), Prompt: prompt, Tokens: tokens}
	r := work.Receipt{
		Version:    work.ReceiptVersion,
		JobID:      t.JobID,
		ModelID:    n.Backend.ModelID(),
		Requester:  requester,
		PromptHash: work.HashPrompt(prompt),
		OutputHash: work.HashTokens(tokens),
		NumTokens:  len(tokens),
		Epoch:      t.Epoch,
		Unix:       now.Unix(),
	}
	r.Sign(n.ID)
	if err := n.Store.Add(r, t); err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.jobsDone++
	n.tokensOut += uint64(len(tokens))
	n.mu.Unlock()
	return &JobResult{JobID: t.JobID, Text: inference.Text(tokens), Tokens: tokens, Receipt: r}, nil
}

// ---------------------------------------------------------------------------
// Peers
// ---------------------------------------------------------------------------

func (n *Node) getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := n.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

// RefreshPeers says hello to every known peer and learns new ones from them.
func (n *Node) RefreshPeers(ctx context.Context) {
	n.mu.RLock()
	urls := make([]string, 0, len(n.peers))
	for u := range n.peers {
		urls = append(urls, u)
	}
	n.mu.RUnlock()

	discovered := map[string]bool{}
	for _, u := range urls {
		var h Hello
		err := n.getJSON(ctx, u+"/p2p/hello", &h)
		n.mu.Lock()
		p := n.peers[u]
		if p == nil {
			n.mu.Unlock()
			continue
		}
		switch {
		case err != nil:
			p.Failures++
		case !h.Verify() || h.Protocol != ProtocolVersion:
			p.Failures = peerFailureLimit // bad signature or incompatible: drop
		case h.NodeID == n.ID.ID:
			delete(n.peers, u) // ourselves
			if n.selfURLs == nil {
				n.selfURLs = map[string]bool{}
			}
			if len(n.selfURLs) < 16 {
				n.selfURLs[u] = true
			}
			n.mu.Unlock()
			continue
		default:
			hh := h
			p.Hello = &hh
			p.LastSeen = n.Now()
			p.Failures = 0
		}
		drop := p.Failures >= peerFailureLimit && !contains(n.Cfg.AddNodes, u)
		if drop {
			delete(n.peers, u)
		}
		n.mu.Unlock()
		if err == nil && !drop {
			var more []string
			if n.getJSON(ctx, u+"/p2p/peers", &more) == nil {
				for _, m := range more {
					discovered[m] = true
				}
			}
		}
	}
	n.mu.Lock()
	for u := range discovered {
		if len(n.peers) >= n.Cfg.MaxPeers {
			break
		}
		if u != "" && u != n.Cfg.ExternalURL && !n.selfURLs[u] && n.peers[u] == nil {
			n.peers[u] = &Peer{URL: u}
		}
	}
	n.mu.Unlock()
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Peers returns a snapshot sorted by URL.
func (n *Node) Peers() []Peer {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]Peer, 0, len(n.peers))
	for _, p := range n.peers {
		out = append(out, *p)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].URL < out[b].URL })
	return out
}

func (n *Node) AddPeer(url string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.peers[url] == nil {
		n.peers[url] = &Peer{URL: url}
	}
}

// LearnPeer adds a peer found by a reachability check (a node that proved it
// can be reached at url). Unlike AddPeer it respects maxpeers and skips us.
// Like any peer it is kept only while it answers with a valid hello.
func (n *Node) LearnPeer(url string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if url == "" || url == n.Cfg.ExternalURL || n.selfURLs[url] || n.peers[url] != nil || len(n.peers) >= n.Cfg.MaxPeers {
		return false
	}
	n.peers[url] = &Peer{URL: url}
	return true
}

// ActivePeerURLs are peers that answered with a valid hello (gossiped to others).
func (n *Node) ActivePeerURLs() []string {
	var out []string
	for _, p := range n.Peers() {
		if p.Hello != nil && p.Failures == 0 {
			out = append(out, p.URL)
		}
	}
	return out
}

// Stats for RPC.
func (n *Node) Stats() (jobs, tokens uint64, uptime time.Duration) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.jobsDone, n.tokensOut, time.Since(n.started)
}

func (n *Node) Validated(epoch int64) (*EpochResult, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	r, ok := n.validated[epoch]
	return r, ok
}

func (n *Node) LastValidated() *EpochResult {
	n.mu.RLock()
	defer n.mu.RUnlock()
	var best *EpochResult
	for _, r := range n.validated {
		if best == nil || r.Epoch > best.Epoch {
			best = r
		}
	}
	return best
}
