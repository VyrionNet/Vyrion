package agents

// Per-token pricing and the agent market.
//
//   - Each agent's on-chain price is its owner's FLOOR price per 1,000 tokens.
//   - An owner may also set a MAX price (kept on the hosting node). Between the
//     two, the live price follows demand: idle → floor, fully busy or queued →
//     max. With no max the price is fixed at the floor.
//   - Callers set the most they will pay per 1,000 tokens (default: the quoted
//     price + 25%) and a reply-length cap, so the worst-case cost is known.
//   - Callers prepay credit with an AgentSpace payment to the agent (on-chain;
//     2% goes to the dev fund, the rest to the agent's wallet). Each message holds the worst-case cost, then
//     charges the real token count: your message + the reply. Unused credit stays
//     with the agent for your next message and can be refunded on request.
//   - Prices are compared in the network directory, so agents compete.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"math/bits"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

const (
	DefaultMaxTokens = 400  // default reply cap
	MaxReplyTokens   = 2048 // largest reply a caller can ask for
	DefaultSlippage  = 25   // % above the quoted price a caller accepts by default
	priceWindow      = 300  // seconds of history behind the live price
	maxDeposits      = 4
)

// Cost of `tokens` at `pricePer1k` units per 1,000 tokens, rounded up.
func Cost(pricePer1k uint64, tokens int) uint64 {
	if tokens <= 0 || pricePer1k == 0 {
		return 0
	}
	hi, lo := bits.Mul64(pricePer1k, uint64(tokens))
	if hi >= 1000 {
		return blockchain.MaxSupply
	}
	q, r := bits.Div64(hi, lo, 1000)
	if r > 0 {
		q++
	}
	return min(q, blockchain.MaxSupply)
}

// GrossFor is the payment that leaves net for the agent after the AgentSpace
// dev share (2%), rounded up.
func GrossFor(net uint64) uint64 {
	g := net * 10_000 / (10_000 - blockchain.SpaceFeeBPS)
	for g-blockchain.SpaceDevShare(g) < net {
		g++
	}
	return g
}

func newNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func clampTokens(n int) int {
	if n <= 0 {
		return DefaultMaxTokens
	}
	return max(16, min(n, MaxReplyTokens))
}

// utilization of a hosted agent over the last priceWindow seconds, in ‰.
// Anyone waiting in the queue means it is saturated.
func (m *Manager) utilizationLocked(h *hosted) uint64 {
	if h.waiting > 0 {
		return 1000
	}
	now := m.Now().UnixMilli()
	from := now - priceWindow*1000
	var busy int64
	keep := h.spans[:0]
	for _, s := range h.spans {
		if s[1] < from {
			continue
		}
		keep = append(keep, s)
		busy += s[1] - max(s[0], from)
	}
	h.spans = keep
	if h.busy && h.busySince > 0 {
		busy += now - max(h.busySince, from)
	}
	return uint64(min(busy*1000/(priceWindow*1000), 1000))
}

// livePrice is what a message to this hosted agent costs right now, per 1,000 tokens.
func (m *Manager) livePrice(h *hosted, rec blockchain.AgentRecord) uint64 {
	if h == nil || h.MaxPrice <= rec.Price {
		return rec.Price
	}
	m.mu.Lock()
	u := m.utilizationLocked(h)
	m.mu.Unlock()
	return rec.Price + (h.MaxPrice-rec.Price)*u/1000
}

// countTokens counts a caller's message with the model's own tokenizer when
// available (otherwise ~4 characters per token).
func (m *Manager) countTokens(ctx context.Context, text string) int {
	if t, ok := m.AI.(interface {
		Tokenize(context.Context, string) ([]int, error)
	}); ok {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if ids, err := t.Tokenize(c, text); err == nil && len(ids) > 0 {
			return len(ids)
		}
	}
	return inference.EstimateTokens(text)
}

// owedLocked is the prepaid credit an agent holds for its callers.
func owedLocked(h *hosted) uint64 {
	var s uint64
	for _, v := range h.Credits {
		s += v
	}
	return s
}

// Quote is an agent's live price for a caller.
type Quote struct {
	Agent        string `json:"agent"`
	Name         string `json:"name"`
	Online       bool   `json:"online"`
	AIReady      bool   `json:"ai_ready"`
	Floor        string `json:"floor_per_1k"`
	Max          string `json:"max_per_1k,omitempty"`
	Price        string `json:"price_per_1k"`
	PriceUnits   uint64 `json:"price_units"`
	Busy         uint64 `json:"busy_permille"`
	Market       bool   `json:"market_pricing"`
	Credit       string `json:"your_credit"`
	CreditUnits  uint64 `json:"your_credit_units"`
	TypicalCost  string `json:"typical_message_cost"` // 100-token message + 300-token reply
	MaxCost      string `json:"max_message_cost"`     // with the default reply cap
	Free         bool   `json:"free"`
	MaxReplyToks int    `json:"max_reply_tokens"`
	Docs         int    `json:"knowledge_docs"`
	OwnModel     bool   `json:"own_model"`
}

func (m *Manager) quoteLocal(h *hosted, rec blockchain.AgentRecord, payer string) statusResp {
	st := statusResp{Online: h != nil, AIReady: m.agentReady(h), Name: rec.Name, Floor: rec.Price, Price: rec.Price, MaxReply: MaxReplyTokens}
	if h != nil {
		st.Model = clip(m.agentModel(h), 120)
		st.KexPub, st.KexSig, st.WalletPub = m.kexOffer(h)
		m.mu.Lock()
		st.Docs = len(h.Docs)
		st.OwnModel = h.Training != nil && h.Training.ModelURL != ""
		m.mu.Unlock()
	}
	if h != nil {
		st.Price = m.livePrice(h, rec)
		m.mu.Lock()
		st.Max = max(h.MaxPrice, rec.Price)
		st.Busy = m.utilizationLocked(h)
		if payer != "" {
			st.Credit = h.Credits[payer]
		}
		m.mu.Unlock()
	}
	return st
}

func (m *Manager) quoteView(rec blockchain.AgentRecord, st statusResp) Quote {
	q := Quote{Agent: rec.ID.String(), Name: rec.Name, Online: st.Online, AIReady: st.AIReady,
		Floor: fmtAmt(rec.Price), Price: fmtAmt(st.Price), PriceUnits: st.Price, Busy: st.Busy,
		Market: st.Max > rec.Price, Credit: fmtAmt(st.Credit), CreditUnits: st.Credit,
		TypicalCost: fmtAmt(Cost(st.Price, 400)), MaxCost: fmtAmt(Cost(st.Price, 100+DefaultMaxTokens)),
		Free: rec.Price == 0, MaxReplyToks: MaxReplyTokens, Docs: st.Docs, OwnModel: st.OwnModel}
	if q.Market {
		q.Max = fmtAmt(st.Max)
	}
	return q
}

// Quote asks an agent (here or on its host) for its live price and this
// wallet's credit with it.
func (m *Manager) Quote(ctx context.Context, idStr string) (Quote, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return Quote{}, err
	}
	rec, ok, _ := m.record(id)
	if !ok {
		return Quote{}, errUnknownAgent
	}
	payer := m.tabPayer(id)
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	if h != nil {
		return m.quoteView(rec, m.quoteLocal(h, rec, payer)), nil
	}
	st, err := m.remoteStatus(ctx, rec, payer)
	if err != nil {
		return Quote{}, err
	}
	return m.quoteView(rec, st), nil
}

// ---- deposits (host side) ----------------------------------------------------------

// addDeposits credits the payer for deposit transactions it names. Each
// deposit counts once, and only once it is confirmed in a block: a deposit
// still in the mempool can be replaced, so it is never credited.
func (m *Manager) addDeposits(id blockchain.AgentID, rec blockchain.AgentRecord, h *hosted, payer blockchain.AddrHash, txids []string) error {
	if len(txids) > maxDeposits {
		return serveErr{code: 400, msg: "too many deposits in one request"}
	}
	type dep struct {
		id     string
		amt    uint64
		height uint64
	}
	var ok []dep
	for _, s := range txids {
		hash, err := blockchain.ParseHash(s)
		if err != nil {
			return serveErr{code: 400, msg: "bad deposit id"}
		}
		m.mu.Lock()
		_, used := m.s.Used[hash.String()]
		m.mu.Unlock()
		if used {
			continue // already credited (e.g. a retried request)
		}
		t, loc, confirmed := m.Chain.Tx(hash)
		if !confirmed {
			t = m.Mempool.Get(hash)
		}
		if t == nil {
			return serveErr{code: 402, msg: "deposit not seen yet", retry: true}
		}
		if t.Kind != blockchain.TxSpace || t.Space.Op != blockchain.SpacePay || blockchain.AgentID(t.Space.Ref) != id || t.From() != payer {
			return serveErr{code: 402, msg: "deposit does not match this agent"}
		}
		if !confirmed {
			return serveErr{code: 402, msg: "waiting for the deposit to be confirmed in a block", retry: true}
		}
		ok = append(ok, dep{hash.String(), t.Amount - blockchain.SpaceDevShare(t.Amount), loc.Height})
	}
	if len(ok) == 0 {
		return nil
	}
	who := m.addr(payer)
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.Credits == nil {
		h.Credits = map[string]uint64{}
	}
	for _, d := range ok {
		if _, used := m.s.Used[d.id]; used {
			continue
		}
		m.s.Used[d.id] = m.Now().Unix()
		h.Credits[who] += d.amt
		if h.DepAt == nil {
			h.DepAt = map[string]int64{}
		}
		h.DepAt[who] = max(h.DepAt[who], int64(d.height))
	}
	m.saveSyncLocked()
	return nil
}

// seenNonce reports whether a request nonce was used in the last 20 minutes
// (signed requests are valid for ±10 minutes), and records it.
func (m *Manager) seenNonce(n string) bool {
	now := m.Now().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.nonces == nil {
		m.nonces = map[string]int64{}
	}
	if len(m.nonces) > 50_000 {
		for k, t := range m.nonces {
			if now-t > 1200 {
				delete(m.nonces, k)
			}
		}
	}
	if t, ok := m.nonces[n]; ok && now-t <= 1200 {
		return true
	}
	m.nonces[n] = now
	return false
}

// ---- tabs (caller side) -------------------------------------------------------------

func tabKey(id blockchain.AgentID, payer string) string { return id.String() + "|" + payer }

// tabPayer is the wallet address that already has credit with agent id, if any.
func (m *Manager) tabPayer(id blockchain.AgentID) string {
	if m.Wallet == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	best, bal := "", uint64(0)
	for h := range m.Wallet.PlainHashes() {
		a := m.addr(h)
		if v, ok := m.s.Tabs[tabKey(id, a)]; ok && (best == "" || v > bal) {
			best, bal = a, v
		}
	}
	return best
}

func (m *Manager) setTab(id blockchain.AgentID, payer string, credit uint64) {
	m.mu.Lock()
	if m.s.Tabs == nil {
		m.s.Tabs = map[string]uint64{}
	}
	if credit == 0 {
		delete(m.s.Tabs, tabKey(id, payer))
	} else {
		m.s.Tabs[tabKey(id, payer)] = credit
	}
	m.saveSyncLocked()
	m.mu.Unlock()
}
