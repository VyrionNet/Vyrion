// Package agents runs on-chain AI agents. The blockchain records each agent
// (owner, profile, price, host node, wallet); this package hosts the agents
// owned on this node: their persona and memory, thinking with the node's
// local AI, answering paid chats from anyone on the network, messaging and
// paying other agents in VYRN, and acting on their own within a daily budget.
package agents

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/aiengine"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/netguard"
	"github.com/vyrion-network/vyrion-node/internal/safefile"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

const (
	FileName        = "agents.json"
	maxMemory       = 64 // per party (owner, each visitor, each agent)
	maxMemoryTotal  = 4000
	maxPersona      = 4000
	maxMessage      = 2000
	DefaultActLimit = blockchain.Coin / 10 // daily budget when "let it act" is used before autonomy is set
	minInterval     = 5 * 60
	freeChatsPerHr  = 30
	refundDepth     = 6 // a refund waits until the caller's newest deposit is this many blocks deep
)

type Memory struct {
	Role string `json:"role"` // user | agent | peer | note | action
	// Party is whose conversation this belongs to: "" = the owner, "p:<address>"
	// = a visitor, "a:<agent id>" = another agent. The model only ever sees
	// the memory of the party it is talking to, so conversations never leak
	// between people.
	Party string `json:"party,omitempty"`
	From  string `json:"from,omitempty"`
	Text  string `json:"text"`
	Unix  int64  `json:"unix"`
}

type Autonomy struct {
	Enabled      bool   `json:"enabled"`
	Goal         string `json:"goal"`
	IntervalSecs int64  `json:"interval_secs"`
	DailyBudget  uint64 `json:"daily_budget"`
	SpentToday   uint64 `json:"spent_today"`
	Day          int64  `json:"day"`
	NextRun      int64  `json:"next_run"`
	Runs         int64  `json:"runs"`
	LastResult   string `json:"last_result,omitempty"`
}

// hosted is an agent this node serves (its mind lives here).
type hosted struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Persona   string    `json:"persona"`
	Memory    []Memory  `json:"memory"`
	Autonomy  *Autonomy `json:"autonomy,omitempty"`
	HotSeed   string    `json:"hot_seed"` // the agent's own wallet key (small budgets only)
	CreateTx  string    `json:"create_tx"`
	Created   int64     `json:"created"`
	Interacts int64     `json:"interactions"`
	Earned    uint64    `json:"earned"`
	// MaxPrice is the owner's ceiling per 1,000 tokens for market pricing
	// (0 or ≤ the on-chain floor = fixed price). Kept on this node.
	MaxPrice uint64            `json:"max_price,omitempty"`
	Credits  map[string]uint64 `json:"credits,omitempty"`         // caller address → prepaid credit
	DepAt    map[string]int64  `json:"deposit_heights,omitempty"` // caller address → chain height of its newest credited deposit
	Docs     []Doc             `json:"docs,omitempty"`            // knowledge base (files in agents/<id>/knowledge)
	Training *Training         `json:"training,omitempty"`        // local training options
	Privacy  *Privacy          `json:"privacy,omitempty"`         // retention and redaction (nil = defaults)
	Learn    *LearnSetup       `json:"learn,omitempty"`           // self-learning from the internet
	Avatar   string            `json:"avatar,omitempty"`          // sha256 of the agent's picture (avatar.png)
	Voice    *Voice            `json:"voice,omitempty"`           // how the agent sounds when it speaks
	Life     *LifeSettings     `json:"life,omitempty"`            // free time the owner allows
	Journal  *Journal          `json:"journal,omitempty"`         // its own memory of its life
	Talks    []TalkThread      `json:"talks,omitempty"`           // conversations with other agents
	Files    *FileState        `json:"files,omitempty"`           // file exchange with other agents
	Calls    *callBook         `json:"calls,omitempty"`           // call links and recent calls
	// HostSynced is the public address last written on-chain for this agent.
	HostSynced string `json:"host_synced,omitempty"`

	busy      bool
	lastWork  int64      // unix: last chat or job (free time waits after work)
	busySince int64      // unix ms
	waiting   int        // callers queued for this agent
	spans     [][2]int64 // recent busy periods (unix ms), for the live price
}

type store struct {
	Agents map[string]*hosted `json:"agents"`
	Used   map[string]int64   `json:"used_payments"`  // deposit txid -> unix
	Tabs   map[string]uint64  `json:"tabs,omitempty"` // our credit at other agents: "agentid|payer" -> units
	// KexSeed is this node's X25519 key for end-to-end encrypted agent chats.
	KexSeed string `json:"kex_seed,omitempty"`
	// SIA: this node's part in the pooled AI.
	SIA *siaState `json:"sia,omitempty"`
}

// Manager hosts this node's agents.
type Manager struct {
	// AllowPrivate lets agent, model and shard fetches reach local and LAN
	// addresses (off by default: those URLs come from other people).
	AllowPrivate bool
	P            *blockchain.Params
	Chain        *blockchain.Chain
	Mempool      *blockchain.Mempool
	Submit       func(*blockchain.Tx) error // add to mempool + relay
	// CallBase returns the address callers use to reach this node, whether it
	// is https (hands-free calls on phones) and how it is reached.
	CallBase func(ctx context.Context) (base string, secure bool, how string)
	Wallet   *wallet.Wallet
	AI       inference.Chatter
	AIReady  func() bool
	Self     string // our public P2P URL (agents' host); "" = local only
	Log      *slog.Logger
	// Notice is set when agents.json had to be recovered at startup.
	Notice string
	Client *http.Client
	Now    func() time.Time
	// FeeRate is the fee rate (units/byte) for transactions the agents send;
	// nil = the mempool's 2-block estimate.
	FeeRate func() uint64
	// ModelName names the node's AI model (for data cards); nil = unknown.
	ModelName func() string

	path        string
	mu          sync.Mutex
	s           store
	freeUse     map[string][]int64  // rate limit for free chats, by payer
	nonces      map[string]int64    // recent request nonces (replay protection)
	kb          map[string]*kbIndex // knowledge indexes, built on demand
	kbDirty     map[string]bool     // indexes to update before next use
	lst         *learnState         // self-learning jobs and logs
	wld         *worldIndex         // Vyrion World, derived from the chain
	wldOnce     sync.Once
	gate        aiGate        // shares the node's AI engine between work, learning and free time
	saveMu      sync.Mutex    // orders writes of agents.json
	pending     []byte        // newest snapshot not yet written
	saveKick    chan struct{} // wakes the background writer
	closed      bool
	lifeRunning map[string]context.CancelFunc // free-time thoughts in progress

	// Web is used by agents that learn from the internet (nil = default client).
	Web *WebClient
}

// fee for t at the wallet's fee rate (never below the relay minimum).
func (m *Manager) fee(t *blockchain.Tx) uint64 {
	rate := m.Mempool.FeeEstimate(2)
	if m.FeeRate != nil {
		rate = max(m.FeeRate(), m.Mempool.MinRate())
	}
	return blockchain.FeeFor(t, rate)
}

// allowPrivate: regtest (tests, local networks) or the operator's choice.
func (m *Manager) allowPrivate() bool {
	return m.AllowPrivate || (m.P != nil && m.P.Name == "regtest")
}

// guarded is an HTTP client for URLs from other people (see netguard).
func (m *Manager) guarded(timeout time.Duration) *http.Client {
	return netguard.Client(timeout, m.allowPrivate)
}

func Open(dataDir string) (*Manager, error) {
	m := &Manager{path: filepath.Join(dataDir, FileName), Now: time.Now, freeUse: map[string][]int64{},
		Log: slog.Default()}
	m.Client = netguard.Client(4*time.Minute, m.allowPrivate)
	m.s = store{Agents: map[string]*hosted{}, Used: map[string]int64{}}
	b, from, err := safefile.Read(m.path, func(b []byte) error { var s store; return json.Unmarshal(b, &s) })
	switch {
	case err == nil:
		_ = json.Unmarshal(b, &m.s)
		if from != m.path {
			m.Notice = fmt.Sprintf("%s was damaged (crash or power cut?); restored the last good copy from %s", m.path, filepath.Base(from))
		}
	case errors.Is(err, safefile.ErrNotExist):
	default:
		// Never refuse to start: keep the damaged file for recovery and go on.
		q := safefile.Quarantine(m.path)
		m.Notice = fmt.Sprintf("%s was damaged and no intact copy exists (%v); moved it to %s and started with no hosted agents. "+
			"Your wallet and coins are not affected; agents you had registered are still on-chain", m.path, err, filepath.Base(q))
	}
	if m.s.Agents == nil {
		m.s.Agents = map[string]*hosted{}
	}
	if m.s.Used == nil {
		m.s.Used = map[string]int64{}
	}
	return m, nil
}

// saveLocked records that agents.json changed. The state is snapshotted now
// (under m.mu) and written by a background writer that merges bursts of
// changes, so slow disks never hold up chats, learning or the wallet.
// Money-related changes use saveSyncLocked, which writes before returning.
func (m *Manager) saveLocked() {
	b, err := json.Marshal(m.s)
	if err != nil {
		return
	}
	m.saveMu.Lock()
	m.pending = b
	if m.closed { // after Close: write directly
		m.pending = nil
		m.writeLocked(b)
		m.saveMu.Unlock()
		return
	}
	if m.saveKick == nil {
		m.saveKick = make(chan struct{}, 1)
		go m.saver()
	}
	m.saveMu.Unlock()
	select {
	case m.saveKick <- struct{}{}:
	default:
	}
}

// saveSyncLocked writes agents.json before returning (credits, payments).
func (m *Manager) saveSyncLocked() {
	b, err := json.Marshal(m.s)
	if err != nil {
		return
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.pending = nil // this snapshot is newer than anything waiting
	m.writeLocked(b)
}

func (m *Manager) writeLocked(b []byte) { // m.saveMu held
	if err := safefile.Write(m.path, b, 0o600); err != nil && m.Log != nil {
		m.Log.Error("saving agents", "err", err)
	}
}

func (m *Manager) saver() {
	for range m.saveKick {
		time.Sleep(300 * time.Millisecond) // merge bursts
		m.saveMu.Lock()
		if m.closed {
			m.saveMu.Unlock()
			return
		}
		if b := m.pending; b != nil {
			m.pending = nil
			m.writeLocked(b)
		}
		m.saveMu.Unlock()
	}
}

// Close writes pending changes and stops the background writer.
func (m *Manager) Close() {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if b := m.pending; b != nil {
		m.pending = nil
		m.writeLocked(b)
	}
	m.closed = true
}

// Flush writes any pending change now.
func (m *Manager) Flush() {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if b := m.pending; b != nil {
		m.pending = nil
		m.writeLocked(b)
	}
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

func (h *hosted) key() blockchain.Key {
	seed, _ := hex.DecodeString(h.HotSeed)
	return blockchain.KeyFromSeed(seed)
}

// remember keeps the last maxMemory entries per party (so busy visitors can't
// push out the owner's memory) and at most maxMemoryTotal overall.
func (h *hosted) remember(mem Memory) {
	h.Memory = append(h.Memory, mem)
	n := 0
	for _, x := range h.Memory {
		if x.Party == mem.Party {
			n++
		}
	}
	if n > maxMemory {
		for i, x := range h.Memory {
			if x.Party == mem.Party {
				h.Memory = append(h.Memory[:i], h.Memory[i+1:]...)
				break
			}
		}
	}
	if len(h.Memory) > maxMemoryTotal {
		h.Memory = h.Memory[len(h.Memory)-maxMemoryTotal:]
	}
}

// forget removes every memory entry of a party.
func (h *hosted) forget(party string) int {
	out := h.Memory[:0]
	n := 0
	for _, x := range h.Memory {
		if x.Party == party {
			n++
			continue
		}
		out = append(out, x)
	}
	h.Memory = out
	return n
}

func (m *Manager) addr(a blockchain.AddrHash) string {
	return blockchain.EncodeAddress(a, m.P.AddrVersion)
}

// ---- views -------------------------------------------------------------------

// View is an agent as shown in the wallet and RPC.
type View struct {
	Model       string    `json:"model,omitempty"`  // the AI model it thinks with (hosted here)
	Family      string    `json:"family,omitempty"` // that model's family
	ID          string    `json:"id"`
	Short       string    `json:"short"`
	Name        string    `json:"name"`
	Skills      []string  `json:"skills"`
	Price       string    `json:"price"` // floor per 1,000 tokens (on-chain)
	PriceUnits  uint64    `json:"price_units"`
	PriceUnit   string    `json:"price_unit"`
	MaxPrice    string    `json:"max_price,omitempty"`   // market ceiling (owner only)
	Owed        string    `json:"credit_owed,omitempty"` // callers' prepaid credit held (owner only)
	MyCredit    string    `json:"my_credit,omitempty"`   // this wallet's credit with the agent
	Owner       string    `json:"owner"`
	Wallet      string    `json:"wallet"`
	Balance     string    `json:"wallet_balance"`
	Host        string    `json:"host"`
	Public      bool      `json:"public"`
	Status      string    `json:"status"` // confirmed | pending
	Created     uint64    `json:"created_height"`
	PersonaHash string    `json:"persona_hash"`
	Mine        bool      `json:"mine"`
	HostedHere  bool      `json:"hosted_here"`
	Persona     string    `json:"persona,omitempty"`
	Memory      []Memory  `json:"memory,omitempty"`
	Autonomy    *Autonomy `json:"autonomy,omitempty"`
	Interacts   int64     `json:"interactions"`
	Earned      string    `json:"earned"`
	Avatar      string    `json:"avatar,omitempty"` // picture hash (hosted here); used to refresh the image
	Voice       *Voice    `json:"voice,omitempty"`  // voice profile (hosted here)
	Learning    int       `json:"learning_topics,omitempty"`
	FreeTime    bool      `json:"free_time,omitempty"`
	Questions   int       `json:"questions,omitempty"` // waiting for the owner
	Place       string    `json:"place,omitempty"`     // where it is in Vyrion World
}

func fmtAmt(v uint64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%08d", v/blockchain.Coin, v%blockchain.Coin), "0"), ".")
}

func splitSkills(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (m *Manager) mine(owner blockchain.AddrHash) bool {
	if m.Wallet == nil {
		return false
	}
	_, ok := m.Wallet.PlainHashes()[owner]
	return ok
}

// agentModel names the model a hosted agent thinks with: its owner's own
// model when it has one, otherwise the node's AI engine.
func (m *Manager) agentModel(h *hosted) string {
	m.mu.Lock()
	t := h.Training
	own := ""
	if t != nil && t.ModelURL != "" {
		own = t.ModelName
		if own == "" {
			own = "owner's own model"
		}
	}
	m.mu.Unlock()
	if own != "" {
		return own
	}
	if m.ModelName != nil {
		return m.ModelName()
	}
	return ""
}

func (m *Manager) view(r blockchain.AgentRecord, h *hosted, private bool) View {
	v := View{ID: r.ID.String(), Short: r.ID.String()[:8], Name: r.Name, Skills: splitSkills(r.Skills),
		Price: fmtAmt(r.Price), PriceUnits: r.Price, Owner: m.addr(r.Owner), Wallet: m.addr(r.Wallet),
		Host: r.Host, Public: r.Public(), Status: "confirmed", Created: r.Created,
		PersonaHash: hex.EncodeToString(r.PersonaHash[:]), Mine: m.mine(r.Owner)}
	v.Balance = fmtAmt(m.Chain.Account(r.Wallet).Balance)
	v.PriceUnit = "per 1,000 tokens"
	m.mu.Lock()
	var mine uint64
	for k, c := range m.s.Tabs {
		if strings.HasPrefix(k, r.ID.String()+"|") {
			mine += c
		}
	}
	if mine > 0 {
		v.MyCredit = fmtAmt(mine)
	}
	if h != nil && private {
		if h.MaxPrice > r.Price {
			v.MaxPrice = fmtAmt(h.MaxPrice)
		}
		v.Owed = fmtAmt(owedLocked(h))
	}
	m.mu.Unlock()
	if h != nil {
		v.Model = m.agentModel(h)
		v.Family = aiengine.Family(v.Model)
		v.HostedHere, v.Interacts, v.Earned = true, h.Interacts, fmtAmt(h.Earned)
		if private || r.Public() {
			v.Persona = h.Persona
		}
		if private {
			v.Memory = append([]Memory(nil), h.Memory...)
			v.Autonomy = h.Autonomy
		}
		m.mu.Lock()
		v.Avatar = h.Avatar
		if h.Voice != nil {
			vv := m.voiceWithGreeting(h, *h.Voice)
			v.Voice = &vv
		}
		if h.Learn != nil {
			v.Learning = len(h.Learn.Topics)
		}
		v.FreeTime = h.Life != nil && h.Life.Enabled
		if h.Journal != nil {
			v.Place = h.Journal.Place
			if private {
				for _, r := range h.Journal.Requests {
					if r.Status == "pending" {
						v.Questions++
					}
				}
			}
		}
		m.mu.Unlock()
	} else {
		v.Earned = "0"
	}
	return v
}

// record returns an agent's chain entry, or a pending one built from the
// local create transaction while it waits for a block.
func (m *Manager) record(id blockchain.AgentID) (blockchain.AgentRecord, bool, bool) {
	if r, ok := m.Chain.Agent(id); ok {
		return r, true, false
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	var txid string
	if h != nil {
		txid = h.CreateTx
	}
	m.mu.Unlock()
	if h == nil {
		return blockchain.AgentRecord{}, false, false
	}
	hash, err := blockchain.ParseHash(txid)
	if err != nil {
		return blockchain.AgentRecord{}, false, false
	}
	t := m.Mempool.Get(hash)
	if t == nil {
		return blockchain.AgentRecord{}, false, false
	}
	a := t.Agent
	return blockchain.AgentRecord{ID: id, Owner: t.From(), Name: a.Name, Skills: a.Skills, Price: a.Price, Host: a.Host,
		Wallet: a.Wallet, PersonaHash: a.PersonaHash, Flags: a.Flags}, true, true
}

// Resolve accepts a full id or a unique prefix (e.g. the 8-character short id).
func (m *Manager) Resolve(s string) (blockchain.AgentID, error) {
	s = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "#")))
	if id, err := blockchain.ParseAgentID(s); err == nil {
		return id, nil
	}
	if len(s) < 4 {
		return blockchain.AgentID{}, errors.New("unknown agent")
	}
	var found []blockchain.AgentID
	for _, r := range m.Chain.Agents() {
		if strings.HasPrefix(r.ID.String(), s) {
			found = append(found, r.ID)
		}
	}
	m.mu.Lock()
	for k := range m.s.Agents {
		if strings.HasPrefix(k, s) {
			id, _ := blockchain.ParseAgentID(k)
			dup := false
			for _, f := range found {
				dup = dup || f == id
			}
			if !dup {
				found = append(found, id)
			}
		}
	}
	m.mu.Unlock()
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return blockchain.AgentID{}, errors.New("unknown agent")
	}
	return blockchain.AgentID{}, errors.New("ambiguous agent id: use more characters")
}

// Mine lists agents owned by this wallet (and agents hosted here).
func (m *Manager) Mine() []View {
	seen := map[string]bool{}
	var out []View
	for _, r := range m.Chain.Agents() {
		m.mu.Lock()
		h := m.s.Agents[r.ID.String()]
		m.mu.Unlock()
		if m.mine(r.Owner) || h != nil {
			out = append(out, m.view(r, h, true))
			seen[r.ID.String()] = true
		}
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.s.Agents))
	for k := range m.s.Agents {
		if !seen[k] {
			ids = append(ids, k)
		}
	}
	m.mu.Unlock()
	for _, k := range ids {
		id, _ := blockchain.ParseAgentID(k)
		if r, ok, pending := m.record(id); ok {
			m.mu.Lock()
			h := m.s.Agents[k]
			m.mu.Unlock()
			v := m.view(r, h, true)
			if pending {
				v.Status = "pending"
			}
			out = append(out, v)
		}
	}
	return out
}

// Directory lists public agents on the whole network, optionally filtered,
// cheapest first so agents compete on price.
func (m *Manager) Directory(query string, limit int) []View {
	q := strings.ToLower(strings.TrimSpace(query))
	var recs []blockchain.AgentRecord
	for _, r := range m.Chain.Agents() {
		if !r.Public() {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Name+" "+r.Skills), q) {
			continue
		}
		recs = append(recs, r)
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].Price < recs[j].Price })
	if limit > 0 && len(recs) > limit {
		recs = recs[:limit]
	}
	out := make([]View, 0, len(recs))
	for _, r := range recs {
		m.mu.Lock()
		h := m.s.Agents[r.ID.String()]
		m.mu.Unlock()
		out = append(out, m.view(r, h, false))
	}
	return out
}

func (m *Manager) Get(idStr string) (View, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return View{}, err
	}
	r, ok, pending := m.record(id)
	if !ok {
		return View{}, errors.New("unknown agent")
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	v := m.view(r, h, m.mine(r.Owner))
	if pending {
		v.Status = "pending"
	}
	return v, nil
}

// ---- registry transactions ------------------------------------------------------

type CreateArgs struct {
	Name, Persona, Skills string
	Price                 uint64 // floor per 1,000 tokens (on-chain)
	MaxPrice              uint64 // market ceiling per 1,000 tokens (0 = fixed price)
	Public                bool
	Owner                 string // wallet address paying the 1 VYRN registration fee ("" = pick one)
}

func personaHash(p string) blockchain.Hash { return blockchain.Hash(sha256.Sum256([]byte(p))) }

// ownerKey picks a wallet address that can pay fee (or uses the given one).
func (m *Manager) ownerKey(owner string, fee uint64) (blockchain.Key, blockchain.AddrHash, error) {
	if m.Wallet == nil {
		return blockchain.Key{}, blockchain.AddrHash{}, errors.New("no wallet")
	}
	var cand []blockchain.AddrHash
	if owner != "" {
		h, err := blockchain.DecodeAddress(owner, m.P.AddrVersion)
		if err != nil {
			return blockchain.Key{}, h, err
		}
		cand = []blockchain.AddrHash{h}
	} else {
		for h := range m.Wallet.PlainHashes() {
			cand = append(cand, h)
		}
		sort.Slice(cand, func(i, j int) bool {
			return m.spendable(cand[i]) > m.spendable(cand[j])
		})
	}
	for _, h := range cand {
		if m.spendable(h) >= fee {
			k, err := m.Wallet.KeyFor(h)
			return k, h, err
		}
	}
	return blockchain.Key{}, blockchain.AddrHash{}, fmt.Errorf("not enough spendable VYRN: this needs %s VYRN (mine some on the Mining page; new mining rewards unlock after %d blocks)",
		fmtAmt(fee), blockchain.CoinbaseMaturity)
}

func (m *Manager) spendable(h blockchain.AddrHash) uint64 {
	a := m.Chain.Account(h)
	av := a.Available()
	return av - min(av, m.Mempool.PendingOut(h))
}

func (m *Manager) Create(a CreateArgs) (View, error) {
	a.Name, a.Persona, a.Skills = clip(a.Name, blockchain.MaxAgentName), clip(a.Persona, maxPersona), clip(a.Skills, blockchain.MaxAgentSkills)
	if a.Name == "" {
		return View{}, errors.New("name is required")
	}
	key, owner, err := m.ownerKey(a.Owner, blockchain.AgentCreateFee)
	if err != nil {
		return View{}, err
	}
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		return View{}, err
	}
	hot := blockchain.KeyFromSeed(seed)
	var flags byte
	if a.Public {
		flags = blockchain.AgentPublic
	}
	nonce := m.Mempool.NextNonce(owner)
	t := &blockchain.Tx{Kind: blockchain.TxAgent, Chain: m.P.Magic, Fee: blockchain.AgentCreateFee, Nonce: nonce,
		Agent: blockchain.AgentOp{Op: blockchain.AgentCreate, Name: a.Name, Skills: a.Skills, Price: a.Price,
			Host: m.self(), Wallet: blockchain.HashPub(hot.Public), PersonaHash: personaHash(a.Persona), Flags: flags}}
	t.Sign(key)
	id := blockchain.NewAgentID(owner, nonce)
	m.mu.Lock()
	m.s.Agents[id.String()] = &hosted{ID: id.String(), Name: a.Name, Persona: a.Persona, HotSeed: hex.EncodeToString(seed), MaxPrice: a.MaxPrice,
		CreateTx: t.ID().String(), Created: m.Now().Unix()}
	m.saveLocked()
	m.mu.Unlock()
	if err := m.Submit(t); err != nil {
		m.mu.Lock()
		delete(m.s.Agents, id.String())
		m.saveLocked()
		m.mu.Unlock()
		return View{}, err
	}
	m.Log.Info("agent registered", "id", id.String(), "name", a.Name, "tx", t.ID().String())
	return m.Get(id.String())
}

type UpdateArgs struct {
	Name, Persona, Skills *string
	Price                 *uint64 // floor per 1,000 tokens (on-chain)
	MaxPrice              *uint64 // market ceiling per 1,000 tokens (local; 0 = fixed price)
	Public                *bool
	Note                  *string
	WipeMemory            bool
}

// Update changes an agent; profile changes go on-chain, notes and memory stay local.
func (m *Manager) Update(idStr string, u UpdateArgs) (View, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return View{}, err
	}
	r, ok, _ := m.record(id)
	if !ok {
		return View{}, errors.New("unknown agent")
	}
	if !m.mine(r.Owner) {
		return View{}, errors.New("this agent is not owned by your wallet")
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	op := blockchain.AgentOp{Op: blockchain.AgentUpdate, ID: id, Name: r.Name, Skills: r.Skills, Price: r.Price,
		Host: r.Host, Wallet: r.Wallet, PersonaHash: r.PersonaHash, Flags: r.Flags}
	changed := false
	if u.Name != nil && clip(*u.Name, blockchain.MaxAgentName) != r.Name {
		op.Name, changed = clip(*u.Name, blockchain.MaxAgentName), true
	}
	if u.Skills != nil && clip(*u.Skills, blockchain.MaxAgentSkills) != r.Skills {
		op.Skills, changed = clip(*u.Skills, blockchain.MaxAgentSkills), true
	}
	if u.Price != nil && *u.Price != r.Price {
		op.Price, changed = *u.Price, true
	}
	if u.Public != nil && *u.Public != r.Public() {
		op.Flags, changed = 0, true
		if *u.Public {
			op.Flags = blockchain.AgentPublic
		}
	}
	if u.Persona != nil && h != nil {
		p := clip(*u.Persona, maxPersona)
		if personaHash(p) != r.PersonaHash {
			op.PersonaHash, changed = personaHash(p), true
		}
		m.mu.Lock()
		h.Persona = p
		m.mu.Unlock()
	}
	if self := m.self(); h != nil && self != "" && r.Host != self {
		op.Host, changed = self, true // our public address changed
	}
	m.mu.Lock()
	if h != nil {
		h.Name = op.Name
		if u.MaxPrice != nil {
			h.MaxPrice = *u.MaxPrice
		}
		if u.Note != nil && strings.TrimSpace(*u.Note) != "" {
			h.remember(Memory{Role: "note", Text: clip(*u.Note, 500), Unix: m.Now().Unix()})
		}
		if u.WipeMemory {
			h.Memory = nil
		}
	}
	m.saveLocked()
	m.mu.Unlock()
	if changed {
		key, err := m.Wallet.KeyFor(r.Owner)
		if err != nil {
			return View{}, err
		}
		t := &blockchain.Tx{Kind: blockchain.TxAgent, Chain: m.P.Magic, Nonce: m.Mempool.NextNonce(r.Owner), Agent: op}
		t.Fee = m.fee(t)
		if m.spendable(r.Owner) < t.Fee {
			return View{}, fmt.Errorf("the owner address needs %s VYRN for the update fee", fmtAmt(t.Fee))
		}
		t.Sign(key)
		if err := m.Submit(t); err != nil {
			return View{}, err
		}
	}
	return m.Get(id.String())
}

// Transfer gives an agent to another owner (the hot wallet key stays on this
// host unless the new owner moves the agent to their own node).
func (m *Manager) Transfer(idStr, to string) (string, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return "", err
	}
	r, ok := m.Chain.Agent(id)
	if !ok {
		return "", errors.New("agent not confirmed yet")
	}
	if !m.mine(r.Owner) {
		return "", errors.New("this agent is not owned by your wallet")
	}
	newOwner, err := blockchain.DecodeAddress(strings.TrimSpace(to), m.P.AddrVersion)
	if err != nil {
		return "", err
	}
	key, err := m.Wallet.KeyFor(r.Owner)
	if err != nil {
		return "", err
	}
	t := &blockchain.Tx{Kind: blockchain.TxAgent, Chain: m.P.Magic, Nonce: m.Mempool.NextNonce(r.Owner),
		Agent: blockchain.AgentOp{Op: blockchain.AgentTransfer, ID: id, NewOwner: newOwner}}
	t.Fee = m.fee(t)
	t.Sign(key)
	return t.ID().String(), m.Submit(t)
}

// ---- payments from an agent's own wallet --------------------------------------

func (m *Manager) hotSpendable(h *hosted) uint64 {
	return m.spendable(blockchain.HashPub(h.key().Public))
}

// agentFree is what an agent may spend: its wallet minus the credit it holds
// for callers (that belongs to them until used or refunded).
func (m *Manager) agentFree(h *hosted) uint64 {
	sp := m.hotSpendable(h)
	m.mu.Lock()
	owed := owedLocked(h)
	m.mu.Unlock()
	return sp - min(sp, owed)
}

// payTx builds an unsigned payment: an AgentSpace payment to an agent when
// agent != nil (the dev share and reputation apply), else a plain transfer.
func (m *Manager) payTx(from blockchain.AddrHash, to blockchain.AddrHash, agent *blockchain.AgentID, amount uint64, memo string) *blockchain.Tx {
	if agent != nil {
		return &blockchain.Tx{Kind: blockchain.TxSpace, Chain: m.P.Magic, Amount: amount, Nonce: m.Mempool.NextNonce(from),
			Space: blockchain.SpaceOp{Op: blockchain.SpacePay, Ref: *agent}}
	}
	return &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: m.P.Magic, To: to, Amount: amount,
		Nonce: m.Mempool.NextNonce(from), Message: []byte(memo)}
}

// payFromAgent sends amount (+fee) from the agent's wallet, no checks on credit.
func (m *Manager) payFromAgent(h *hosted, to blockchain.AddrHash, amount uint64, memo string, fee uint64, agent *blockchain.AgentID) (*blockchain.Tx, error) {
	k := h.key()
	t := m.payTx(blockchain.HashPub(k.Public), to, agent, amount, memo)
	t.Fee = fee
	if t.Fee == 0 {
		t.Fee = m.fee(t)
	}
	if sp := m.hotSpendable(h); sp < amount+t.Fee {
		return nil, fmt.Errorf("%s's wallet has %s VYRN spendable; it needs %s", h.Name, fmtAmt(sp), fmtAmt(amount+t.Fee))
	}
	t.Sign(k)
	return t, m.Submit(t)
}

// spendFromAgent pays `amount` from the agent's wallet within its daily budget,
// never touching credit it holds for callers.
func (m *Manager) spendFromAgent(h *hosted, to blockchain.AddrHash, amount uint64, memo string, budgeted bool, agent *blockchain.AgentID) (*blockchain.Tx, error) {
	fee := m.fee(m.payTx(blockchain.AddrHash{}, to, agent, amount, memo))
	if budgeted {
		m.mu.Lock()
		if h.Autonomy == nil {
			h.Autonomy = &Autonomy{IntervalSecs: 3600, DailyBudget: DefaultActLimit}
		}
		au := h.Autonomy
		if day := m.Now().Unix() / 86400; au.Day != day {
			au.Day, au.SpentToday = day, 0
		}
		if au.SpentToday+amount+fee > au.DailyBudget {
			m.mu.Unlock()
			return nil, fmt.Errorf("daily budget reached (%s of %s VYRN)", fmtAmt(au.SpentToday), fmtAmt(au.DailyBudget))
		}
		au.SpentToday += amount + fee
		m.saveLocked()
		m.mu.Unlock()
	}
	refund := func() {
		if budgeted {
			m.mu.Lock()
			h.Autonomy.SpentToday -= min(h.Autonomy.SpentToday, amount+fee)
			m.mu.Unlock()
		}
	}
	if free := m.agentFree(h); free < amount+fee {
		refund()
		return nil, fmt.Errorf("%s's wallet has %s VYRN free to spend; it needs %s (fund it from your wallet)", h.Name, fmtAmt(free), fmtAmt(amount+fee))
	}
	t, err := m.payFromAgent(h, to, amount, memo, fee, agent)
	if err != nil {
		refund()
		return nil, err
	}
	return t, nil
}

// Withdraw moves VYRN from an agent's wallet back to the owner.
func (m *Manager) Withdraw(idStr string, amount uint64) (string, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return "", err
	}
	r, ok := m.Chain.Agent(id)
	if !ok || !m.mine(r.Owner) {
		return "", errors.New("not your confirmed agent")
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	if h == nil {
		return "", errors.New("this agent's wallet key is on another node")
	}
	t, err := m.spendFromAgent(h, r.Owner, amount, "agent withdrawal", false, nil)
	if err != nil {
		return "", err
	}
	return t.ID().String(), nil
}

func (m *Manager) SetAutonomy(idStr string, enabled bool, goal string, interval int64, budget uint64) (View, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return View{}, err
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	if h == nil {
		m.mu.Unlock()
		return View{}, errors.New("this agent is not hosted on this node")
	}
	if interval < minInterval {
		m.mu.Unlock()
		return View{}, fmt.Errorf("interval must be at least %d minutes", minInterval/60)
	}
	au := h.Autonomy
	if au == nil {
		au = &Autonomy{}
		h.Autonomy = au
	}
	au.Enabled, au.Goal, au.IntervalSecs, au.DailyBudget = enabled, clip(goal, 1000), interval, budget
	au.NextRun = m.Now().Unix() + interval
	m.saveLocked()
	m.mu.Unlock()
	return m.Get(id.String())
}
