package blockchain

import (
	"container/heap"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

const (
	MaxMempoolTxs   = 50_000
	MaxPendingPerTx = 64 // pending transfers per sender
)

// Mempool holds valid unconfirmed transfers, indexed by sender and nonce.
// Every operation touches only the sender involved, and signatures are
// verified once on entry (never again on revalidation).
type Mempool struct {
	c      *Chain
	mu     sync.Mutex
	txs    map[Hash]*Tx
	added  map[Hash]time.Time
	sender map[AddrHash][]*Tx // sorted by nonce, consecutive
	rate   uint64             // minimum relay fee rate (units per byte)
}

// SetMinRate sets this node's minimum relay fee rate (policy, not consensus).
func (m *Mempool) SetMinRate(r uint64) {
	m.mu.Lock()
	m.rate = r
	m.mu.Unlock()
}

// MinRate is this node's minimum relay fee rate in units per byte.
func (m *Mempool) MinRate() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rate
}

func NewMempool(c *Chain) *Mempool {
	m := &Mempool{c: c, txs: map[Hash]*Tx{}, added: map[Hash]time.Time{}, sender: map[AddrHash][]*Tx{}, rate: MinRelayFeeRate}
	c.OnNewTip(func(*Block) { m.Revalidate() })
	return m
}

// minReplaceFee is the fee a replacement must pay: +10%, and at least the
// replacement's own minimum relay fee on top (so replacements can't be spammed).
func minReplaceFee(old, relayFee uint64) uint64 {
	bump := old / 10
	if bump < relayFee {
		bump = relayFee
	}
	return old + bump
}

// Add validates t against the tip plus this sender's pending txs.
func (m *Mempool) Add(t *Tx) error {
	reqAt, tip := m.c.PQRequiredAt()
	// sizes first, so a transaction that can't be valid costs no signature checks
	if err := CheckPubKeyAt(m.c.P, t, tip+1); err != nil {
		return err
	}
	if err := CheckSigAt(m.c.P, t, tip+1, reqAt); err != nil {
		return err
	}
	if err := CheckTxStateless(m.c.P, t); err != nil {
		return err
	}
	if t.Kind == TxQuantum {
		if err := CheckQuantumAt(m.c.P, t, tip+1, reqAt); err != nil {
			return err
		}
	}
	if t.Kind == TxLock {
		if err := m.c.LockCheck(t); err != nil {
			return err
		}
	}
	id := t.ID()
	if _, ok := m.c.TxLocation(id); ok {
		return errors.New("transaction already confirmed")
	}
	from := t.From()
	acct := m.c.Account(from)
	var agentRecs map[AgentID]*AgentRecord
	if t.Kind == TxAgent { // fetch registry entries before taking the mempool lock
		m.mu.Lock()
		pending := append([]*Tx(nil), m.sender[from]...)
		m.mu.Unlock()
		agentRecs = m.fetchAgents(append(pending, t))
	}
	if t.Kind == TxSpace { // check against the chain plus this sender's pending txs
		m.mu.Lock()
		var pending []*Tx
		for _, p := range m.sender[from] {
			if p.Nonce < t.Nonce {
				pending = append(pending, p)
			}
		}
		m.mu.Unlock()
		if err := m.c.SpaceCheck(pending, t); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.txs[id] != nil {
		return errors.New("transaction already in mempool")
	}
	relayFee := uint64(TxSize(t)) * m.rate
	if t.Fee < relayFee {
		return fmt.Errorf("fee too low: this node relays transactions paying at least %d units/byte (%d for this one)", m.rate, relayFee)
	}
	list := m.sender[from]
	for len(list) > 0 && list[0].Nonce < acct.Nonce { // confirmed since the last revalidation
		old := list[0].ID()
		delete(m.txs, old)
		delete(m.added, old)
		list = list[1:]
	}
	if len(list) > 0 && list[0].Nonce != acct.Nonce { // gap: stale chain, drop it
		for _, p := range list {
			delete(m.txs, p.ID())
			delete(m.added, p.ID())
		}
		list = nil
	}
	if t.Nonce < acct.Nonce {
		return fmt.Errorf("bad nonce %d (expected %d)", t.Nonce, acct.Nonce)
	}
	idx := int(t.Nonce - acct.Nonce) // position in this sender's chain
	if idx > len(list) {
		return fmt.Errorf("bad nonce %d (expected %d)", t.Nonce, acct.Nonce+uint64(len(list)))
	}
	var replace *Tx
	if idx < len(list) {
		replace = list[idx]
		if t.Fee < minReplaceFee(replace.Fee, relayFee) {
			return fmt.Errorf("a transaction with this nonce is already pending (replacement needs a fee of at least %d)", minReplaceFee(replace.Fee, relayFee))
		}
	} else {
		if len(list) >= MaxPendingPerTx {
			return fmt.Errorf("too many pending transactions from this address (max %d)", MaxPendingPerTx)
		}
		if len(m.txs) >= MaxMempoolTxs && !m.evictLocked(t, from) {
			return errors.New("mempool full: raise the fee rate")
		}
	}
	// Funds: every tx up to and including this one, plus those after a replacement.
	var spent uint64
	for i, p := range list {
		if i == idx {
			spent += t.SenderCost()
		} else {
			spent += p.SenderCost()
		}
	}
	if replace == nil {
		spent += t.SenderCost()
	}
	if t.Kind == TxAgent {
		if err := agentChainOK(list[:idx], t, agentRecs); err != nil {
			return err
		}
	}
	if acct.Available() < spent {
		var others uint64
		if spent > t.SenderCost() {
			others = spent - t.SenderCost()
		}
		return fmt.Errorf("insufficient funds: %d available after pending, %d needed", acct.Available()-min(acct.Available(), others), t.SenderCost())
	}
	if replace != nil {
		rid := replace.ID()
		delete(m.txs, rid)
		delete(m.added, rid)
		list[idx] = t
	} else {
		list = append(list, t)
	}
	m.sender[from] = list
	m.txs[id] = t
	m.added[id] = m.c.Now()
	return nil
}

// evictLocked makes room for t by dropping the lowest-fee-rate transaction
// that is last in its sender's chain, if t pays a higher rate.
func (m *Mempool) evictLocked(t *Tx, from AddrHash) bool {
	var worst *Tx
	var wa AddrHash
	for a, l := range m.sender {
		if a == from || len(l) == 0 {
			continue
		}
		if tail := l[len(l)-1]; worst == nil || higherRate(worst, tail) {
			worst, wa = tail, a
		}
	}
	if worst == nil || !higherRate(t, worst) {
		return false
	}
	l := m.sender[wa]
	if len(l) == 1 {
		delete(m.sender, wa)
	} else {
		m.sender[wa] = l[:len(l)-1]
	}
	id := worst.ID()
	delete(m.txs, id)
	delete(m.added, id)
	return true
}

func (m *Mempool) Get(id Hash) *Tx {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.txs[id]
}

func (m *Mempool) All() []*Tx {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Tx, 0, len(m.txs))
	for _, t := range m.txs {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return m.added[out[i].ID()].Before(m.added[out[j].ID()]) })
	return out
}

func (m *Mempool) Size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.txs)
}

// Revalidate drops txs that were confirmed or became invalid after a new tip.
// Linear in the pool size; no signature is re-checked (they never change).
func (m *Mempool) Revalidate() {
	m.mu.Lock()
	senders := make([]AddrHash, 0, len(m.sender))
	for a := range m.sender {
		senders = append(senders, a)
	}
	m.mu.Unlock()
	reqAt, tip := m.c.PQRequiredAt()
	for _, a := range senders {
		// Chain lookups happen outside the mempool lock.
		acct := m.c.Account(a)
		m.mu.Lock()
		snap := append([]*Tx(nil), m.sender[a]...)
		m.mu.Unlock()
		recs := m.fetchAgents(snap)
		keep := map[*Tx]bool{}
		bal, next := acct.Available(), acct.Nonce
		var accepted []*Tx
		for _, t := range snap {
			// Confirmed txs have nonce < next; anything after a gap, beyond
			// the balance, or an agent operation no longer valid is dropped.
			if t.Nonce != next || bal < t.SenderCost() {
				break
			}
			if t.Kind == TxAgent && agentChainOK(accepted, t, recs) != nil {
				break
			}
			if t.Kind == TxSpace && m.c.SpaceCheck(accepted, t) != nil {
				break
			}
			// quantum stage 2: both signatures now required, or the switch is set or out of its window
			if CheckSigAt(m.c.P, t, tip+1, reqAt) != nil || (t.Kind == TxQuantum && CheckQuantumAt(m.c.P, t, tip+1, reqAt) != nil) {
				break
			}
			// hash lock: claimed or refunded by someone else, expired, or out of its window
			if t.Kind == TxLock && m.c.LockCheck(t) != nil {
				break
			}
			keep[t] = true
			accepted = append(accepted, t)
			bal -= t.SenderCost()
			next++
		}
		m.mu.Lock()
		cur := m.sender[a]
		var out []*Tx
		inSnap := map[*Tx]bool{}
		for _, t := range snap {
			inSnap[t] = true
		}
		for _, t := range cur {
			if keep[t] || (!inSnap[t] && len(out) > 0 && t.Nonce == out[len(out)-1].Nonce+1) {
				out = append(out, t)
				continue
			}
			id := t.ID()
			delete(m.txs, id)
			delete(m.added, id)
		}
		if len(out) == 0 {
			delete(m.sender, a)
		} else {
			m.sender[a] = out
		}
		m.mu.Unlock()
	}
}

// fetchAgents loads the registry entries a list of txs refers to (call
// without holding the mempool lock).
func (m *Mempool) fetchAgents(txs []*Tx) map[AgentID]*AgentRecord {
	out := map[AgentID]*AgentRecord{}
	for _, t := range txs {
		if t.Kind != TxAgent {
			continue
		}
		id := t.Agent.ID
		if t.Agent.Op == AgentCreate {
			id = NewAgentID(t.From(), t.Nonce)
		}
		if r, ok := m.c.Agent(id); ok {
			out[id] = &r
		} else {
			out[id] = nil
		}
	}
	return out
}

// agentChainOK checks t against the registry after applying the sender's
// earlier pending agent operations.
func agentChainOK(before []*Tx, t *Tx, recs map[AgentID]*AgentRecord) error {
	overlay := map[AgentID]*AgentRecord{}
	view := func(id AgentID) (*AgentRecord, bool) {
		if r, ok := overlay[id]; ok {
			return r, r != nil
		}
		r := recs[id]
		return r, r != nil
	}
	for _, p := range before {
		if p.Kind != TxAgent {
			continue
		}
		if id, err := checkAgentOp(p, view); err == nil {
			prev, _ := view(id)
			overlay[id] = applyAgentOp(p, id, prev, 0)
		}
	}
	_, err := checkAgentOp(t, view)
	return err
}

// selectFor picks txs valid in sequence against st (caller holds chain read lock).
func (m *Mempool) selectFor(st *State, maxBytes int) []*Tx {
	m.mu.Lock()
	groups := make(map[AddrHash][]*Tx, len(m.sender))
	for a, l := range m.sender {
		groups[a] = append([]*Tx(nil), l...)
	}
	m.mu.Unlock()
	type cand struct {
		from AddrHash
		txs  []*Tx
	}
	var cands []cand
	for f, l := range groups {
		acc := st.Account(f)
		var ok []*Tx
		bal, nonce := acc.Available(), acc.Nonce
		overlay := map[AgentID]*AgentRecord{}
		view := func(id AgentID) (*AgentRecord, bool) {
			if r, found := overlay[id]; found {
				return r, true
			}
			r, found := st.Agents[id]
			return r, found
		}
		for _, t := range l {
			if t.Nonce < nonce {
				continue
			}
			if t.Nonce != nonce || bal < t.SenderCost() {
				break
			}
			if t.Kind == TxAgent {
				id, err := checkAgentOp(t, view)
				if err != nil {
					break
				}
				prev, _ := view(id)
				overlay[id] = applyAgentOp(t, id, prev, 0)
			}
			bal -= t.SenderCost()
			nonce++
			ok = append(ok, t)
		}
		if len(ok) > 0 {
			cands = append(cands, cand{f, ok})
		}
	}
	// Greedy by fee rate: repeatedly take the best next transaction among all
	// senders (a sender's transactions must stay in nonce order).
	h := &rateHeap{}
	for _, c := range cands {
		*h = append(*h, c.txs)
	}
	heap.Init(h)
	var out []*Tx
	size := 0
	for h.Len() > 0 {
		l := heap.Pop(h).([]*Tx)
		t := l[0]
		sz := TxSize(t)
		if size+sz > maxBytes {
			continue // too big for what's left; skip this sender
		}
		size += sz
		out = append(out, t)
		if len(l) > 1 {
			heap.Push(h, l[1:])
		}
	}
	return out
}

type rateHeap [][]*Tx

func (h rateHeap) Len() int { return len(h) }
func (h rateHeap) Less(i, j int) bool {
	if higherRate(h[i][0], h[j][0]) {
		return true
	}
	if higherRate(h[j][0], h[i][0]) {
		return false
	}
	a, b := h[i][0].From(), h[j][0].From()
	return string(a[:]) < string(b[:])
}
func (h rateHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *rateHeap) Push(x any)   { *h = append(*h, x.([]*Tx)) }
func (h *rateHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// NextNonce is the nonce a new transfer from a should use (after pending ones).
func (m *Mempool) NextNonce(a AddrHash) uint64 {
	next := m.c.Account(a).Nonce
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.sender[a] {
		if t.Nonce == next {
			next++
		}
	}
	return next
}

// PendingOut is amount+fee of a's unconfirmed transfers.
func (m *Mempool) PendingOut(a AddrHash) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var s uint64
	for _, t := range m.sender[a] {
		s += t.SenderCost()
	}
	return s
}

// Added reports when a pending tx entered the mempool.
func (m *Mempool) Added(id Hash) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.added[id]
}
