package blockchain

import (
	"errors"
	"fmt"
)

// Account is one address's on-chain record.
type Account struct {
	Balance uint64 // total, including locked coinbase rewards
	Locked  uint64 // coinbase rewards not yet mature
	Nonce   uint64 // next expected transfer nonce
}

func (a Account) Available() uint64 { return a.Balance - a.Locked }

type credit struct {
	Addr   AddrHash
	Amount uint64
}

// undo records what a block changed so it can be reverted on a reorg.
type undo struct {
	accts       map[AddrHash]*Account // previous value; nil = account did not exist
	agents      map[AgentID]*AgentRecord
	height      uint64
	unlocked    []credit // s.unlocks[height] consumed by the block
	unlockAt    uint64
	unlockAdded int
	prev        [7]uint64 // Height, Minted, DevPaid, Liquidity, PoIAllowance, Fees, TxCount
	// AgentSpace: previous entries (nil / false = did not exist). Committed
	// values are never mutated afterwards (overlays copy), so keeping the old
	// pointers is enough.
	listings  map[AgentID]*Listing
	jobs      map[JobID]*Job
	stats     map[AgentID]*AgentStats
	payers    map[payKey]bool
	reviews   map[payKey]*Review
	spaceFees uint64
	pqPrev    uint64             // PQRequiredAt before the block
	locks     map[Hash]*HashLock // hash locks: previous entries (nil = did not exist)
}

// State is the ledger after applying a chain of blocks.
type State struct {
	Accounts     map[AddrHash]*Account
	unlocks      map[uint64][]credit // height at which rewards mature
	Height       uint64
	Minted       uint64 // total coins created
	DevPaid      uint64
	Liquidity    uint64 // launch liquidity share paid
	PoIAllowance uint64 // reserved for verified AI work; minted only when proven
	Fees         uint64 // total fees paid to miners
	TxCount      uint64
	Agents       map[AgentID]*AgentRecord
	Space        SpaceState
	// PQRequiredAt: from this block on, quantum-ready addresses must sign with
	// both keys (set once by the quantum switch, pq.go; 0 = not set).
	PQRequiredAt uint64
	// Locks: hash locks by id, active and resolved (hashlock.go). Committed
	// records are never mutated (overlays copy).
	Locks map[Hash]*HashLock

	rec *undo // set while a block is being committed
}

func NewState() *State {
	return &State{Accounts: map[AddrHash]*Account{}, unlocks: map[uint64][]credit{}, Agents: map[AgentID]*AgentRecord{}, Space: newSpaceState(), Locks: map[Hash]*HashLock{}}
}

func (s *State) Account(a AddrHash) Account {
	if acc := s.Accounts[a]; acc != nil {
		return *acc
	}
	return Account{}
}

func (s *State) acct(a AddrHash) *Account {
	if s.rec != nil {
		if _, seen := s.rec.accts[a]; !seen {
			if old := s.Accounts[a]; old != nil {
				cp := *old
				s.rec.accts[a] = &cp
			} else {
				s.rec.accts[a] = nil
			}
		}
	}
	acc := s.Accounts[a]
	if acc == nil {
		acc = &Account{}
		s.Accounts[a] = acc
	}
	return acc
}

// setAgent stores a registry entry, recording the previous one for undo.
func (s *State) setAgent(id AgentID, r *AgentRecord) {
	if s.rec != nil {
		if _, seen := s.rec.agents[id]; !seen {
			if old := s.Agents[id]; old != nil {
				cp := *old
				s.rec.agents[id] = &cp
			} else {
				s.rec.agents[id] = nil
			}
		}
	}
	s.Agents[id] = r
}

func (s *State) agentView() agentView {
	return func(id AgentID) (*AgentRecord, bool) { r, ok := s.Agents[id]; return r, ok }
}

var ErrInvalidBlock = errors.New("invalid block")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidBlock, fmt.Sprintf(format, a...))
}

// CheckTxStateless validates a transfer without chain context.
func CheckTxStateless(p *Params, t *Tx) error {
	if t.Kind != TxTransfer && t.Kind != TxAgent && t.Kind != TxSpace && t.Kind != TxQuantum && t.Kind != TxLock {
		return errors.New("not a transfer, agent, AgentSpace, quantum switch or hash lock transaction")
	}
	if t.Chain != p.Magic {
		return errors.New("transaction is for a different network")
	}
	if t.Kind == TxLock {
		if err := checkLockStateless(t); err != nil {
			return err
		}
		if !t.VerifySig() {
			return errors.New("bad signature")
		}
		return nil
	}
	if t.Kind == TxQuantum {
		if t.Fee > MaxSupply {
			return errors.New("fee out of range")
		}
		if t.Amount != 0 || t.To != (AddrHash{}) || len(t.Message) != 0 {
			return errors.New("a quantum switch carries no payment")
		}
		if err := checkQuantumStateless(p, t); err != nil {
			return err
		}
		if !t.VerifySig() {
			return errors.New("bad signature")
		}
		return nil
	}
	if t.Kind == TxSpace {
		if t.Fee > MaxSupply {
			return errors.New("fee out of range")
		}
		if err := checkSpaceStateless(t); err != nil {
			return err
		}
		if !t.VerifySig() {
			return errors.New("bad signature")
		}
		return nil
	}
	if t.Kind == TxAgent {
		if t.Fee > MaxSupply {
			return errors.New("fee out of range")
		}
		if err := checkAgentStateless(t); err != nil {
			return err
		}
		if !t.VerifySig() {
			return errors.New("bad signature")
		}
		return nil
	}
	if t.Amount == 0 {
		return errors.New("amount must be positive")
	}
	if t.Amount > MaxSupply || t.Fee > MaxSupply {
		return errors.New("amount out of range")
	}
	if len(t.Message) > MaxMemoBytes {
		return errors.New("memo too long")
	}
	if !t.VerifySig() {
		return errors.New("bad signature")
	}
	return nil
}

// applyBlock validates b against s (whose height is b's parent) and applies
// it, returning undo data. On error s is unchanged.
func (s *State) applyBlock(p *Params, b *Block, height uint64, mtp int64) (*undo, error) {
	u, err := s.apply(p, b, height, mtp)
	s.rec = nil
	return u, err
}

// apply runs block b at height; mtp is its parent's median time past (hash
// lock expiry is measured against it).
func (s *State) apply(p *Params, b *Block, height uint64, mtp int64) (*undo, error) {
	if len(b.Txs) == 0 || b.Txs[0].Kind != TxCoinbase {
		return nil, invalid("first transaction must be the coinbase")
	}
	cb := b.Txs[0]
	if cb.Height != height {
		return nil, invalid("coinbase height %d, expected %d", cb.Height, height)
	}
	sim, _, err := s.simulate(p, b.Txs[1:], height, mtp)
	if err != nil {
		return nil, err
	}
	fees := sim.fees
	minerShare, devShare, poi := p.Split(height)
	if cb.Amount > minerShare+fees {
		return nil, invalid("coinbase claims %d, allowed %d", cb.Amount, minerShare+fees)
	}
	liq := p.LiquidityShare(height)
	newCoins := cb.Amount - min(cb.Amount, fees) + devShare + liq
	if s.Minted+newCoins > MaxSupply {
		return nil, invalid("exceeds max supply")
	}
	// Commit, recording what changes.
	u := &undo{accts: map[AddrHash]*Account{}, agents: map[AgentID]*AgentRecord{}, height: height, unlockAt: height + CoinbaseMaturity,
		prev:     [7]uint64{s.Height, s.Minted, s.DevPaid, s.Liquidity, s.PoIAllowance, s.Fees, s.TxCount},
		listings: map[AgentID]*Listing{}, jobs: map[JobID]*Job{}, stats: map[AgentID]*AgentStats{},
		payers: map[payKey]bool{}, reviews: map[payKey]*Review{}, spaceFees: s.Space.Fees, pqPrev: s.PQRequiredAt,
		locks: map[Hash]*HashLock{}}
	s.rec = u
	s.PQRequiredAt = sim.pqRequiredAt
	for id, l := range sim.locks {
		if _, seen := u.locks[id]; !seen {
			u.locks[id] = s.Locks[id]
		}
		s.Locks[id] = l
	}
	for a, acc := range sim.accts {
		*s.acct(a) = *acc
	}
	for id, r := range sim.agents {
		s.setAgent(id, r)
	}
	s.commitSpace(sim.space)
	unlockAt := height + CoinbaseMaturity
	u.unlockAdded = len(s.unlocks[unlockAt])
	if cb.Amount > 0 {
		m := s.acct(cb.Payout)
		m.Balance += cb.Amount
		m.Locked += cb.Amount
		s.unlocks[unlockAt] = append(s.unlocks[unlockAt], credit{cb.Payout, cb.Amount})
	}
	if devAddr := p.DevAddressAt(height); devShare > 0 && devAddr != "" {
		dev, err := DecodeAddress(devAddr, p.AddrVersion)
		if err == nil {
			d := s.acct(dev)
			d.Balance += devShare
			d.Locked += devShare
			s.unlocks[unlockAt] = append(s.unlocks[unlockAt], credit{dev, devShare})
			s.DevPaid += devShare
		}
	}
	if liqAddr := p.LiquidityAddrAt(height); liq > 0 && liqAddr != "" {
		if la, err := DecodeAddress(liqAddr, p.AddrVersion); err == nil {
			a := s.acct(la)
			a.Balance += liq
			a.Locked += liq
			s.unlocks[unlockAt] = append(s.unlocks[unlockAt], credit{la, liq})
			s.Liquidity += liq
		}
	}
	s.Minted += newCoins
	s.PoIAllowance += poi
	s.Fees += fees
	s.TxCount += uint64(len(b.Txs) - 1)
	s.Height = height
	u.unlockAdded = len(s.unlocks[unlockAt]) - u.unlockAdded
	u.unlocked = s.unlocks[height]
	for _, c := range s.unlocks[height] {
		acc := s.acct(c.Addr)
		acc.Locked -= min(acc.Locked, c.Amount)
	}
	delete(s.unlocks, height)
	return u, nil
}

// simResult is the effect of a block's transactions, not yet committed.
type simResult struct {
	accts        map[AddrHash]*Account
	agents       map[AgentID]*AgentRecord
	space        *spaceOv
	fees         uint64
	pqRequiredAt uint64             // after the block's quantum switch, if any
	locks        map[Hash]*HashLock // hash locks created or resolved by the block
}

// simulate runs txs (the block minus its coinbase) on an overlay without
// changing s. On failure it returns the index of the offending tx.
// mtp is the median time past of the block's parent (hash lock expiry).
func (s *State) simulate(p *Params, txs []*Tx, height uint64, mtp int64) (*simResult, int, error) {
	touched := map[AddrHash]*Account{}
	get := func(a AddrHash) *Account {
		if acc := touched[a]; acc != nil {
			return acc
		}
		cp := s.Account(a)
		touched[a] = &cp
		return &cp
	}
	var fees uint64
	seen := map[Hash]bool{}
	agentsTouched := map[AgentID]*AgentRecord{}
	view := func(id AgentID) (*AgentRecord, bool) {
		if r, ok := agentsTouched[id]; ok {
			return r, true
		}
		r, ok := s.Agents[id]
		return r, ok
	}
	space := newSpaceOv(&s.Space, view)
	pqAt := s.PQRequiredAt
	locks := map[Hash]*HashLock{}
	lockView := func(id Hash) *HashLock {
		if l, ok := locks[id]; ok {
			return l
		}
		return s.Locks[id]
	}
	for i, t := range txs {
		n := i + 1
		if t.Kind != TxTransfer && t.Kind != TxAgent && t.Kind != TxSpace && t.Kind != TxQuantum && t.Kind != TxLock {
			return nil, i, invalid("tx %d: only one coinbase allowed", n)
		}
		if err := CheckPubKeyAt(p, t, height); err != nil { // sizes first: no signature work for a tx that can't be valid here
			return nil, i, invalid("tx %d: %v", n, err)
		}
		if err := CheckSigAt(p, t, height, pqAt); err != nil {
			return nil, i, invalid("tx %d: %v", n, err)
		}
		if err := CheckTxStateless(p, t); err != nil {
			return nil, i, invalid("tx %d: %v", n, err)
		}
		id := t.ID()
		if seen[id] {
			return nil, i, invalid("duplicate transaction")
		}
		seen[id] = true
		from := get(t.From())
		if t.Nonce != from.Nonce {
			return nil, i, invalid("tx %d: nonce %d, expected %d", n, t.Nonce, from.Nonce)
		}
		need := t.SenderCost() // a claim's or refund's fee comes out of the lock
		if from.Available() < need {
			return nil, i, invalid("tx %d: insufficient funds", n)
		}
		from.Balance -= need
		from.Nonce++
		switch t.Kind {
		case TxAgent:
			aid, err := checkAgentOp(t, view)
			if err != nil {
				return nil, i, invalid("tx %d: %v", n, err)
			}
			prev, _ := view(aid)
			agentsTouched[aid] = applyAgentOp(t, aid, prev, height)
		case TxSpace:
			if err := applySpace(p, t, space, get, height); err != nil {
				return nil, i, invalid("tx %d: %v", n, err)
			}
		case TxQuantum:
			if err := CheckQuantumAt(p, t, height, pqAt); err != nil {
				return nil, i, invalid("tx %d: %v", n, err)
			}
			pqAt = t.Quantum.ActivateAt
		case TxLock:
			if err := applyLock(p, t, id, locks, lockView, get, height, mtp); err != nil {
				return nil, i, invalid("tx %d: %v", n, err)
			}
		default:
			get(t.To).Balance += t.Amount
		}
		fees += t.Fee
	}
	return &simResult{accts: touched, agents: agentsTouched, space: space, fees: fees, pqRequiredAt: pqAt, locks: locks}, -1, nil
}

// commitSpace writes an overlay into the state, recording undo data.
func (s *State) commitSpace(o *spaceOv) {
	u := s.rec
	for id, l := range o.listings {
		if _, seen := u.listings[id]; !seen {
			u.listings[id] = s.Space.Listings[id]
		}
		if l == nil {
			delete(s.Space.Listings, id)
		} else {
			s.Space.Listings[id] = l
		}
	}
	for id, j := range o.jobs {
		if _, seen := u.jobs[id]; !seen {
			u.jobs[id] = s.Space.Jobs[id]
		}
		s.Space.Jobs[id] = j
	}
	for id, st := range o.stats {
		if _, seen := u.stats[id]; !seen {
			u.stats[id] = s.Space.Stats[id]
		}
		s.Space.Stats[id] = st
	}
	for k, v := range o.payers {
		if _, seen := u.payers[k]; !seen {
			u.payers[k] = s.Space.Payers[k]
		}
		s.Space.Payers[k] = v
	}
	for k, r := range o.reviews {
		if _, seen := u.reviews[k]; !seen {
			u.reviews[k] = s.Space.Reviews[k]
		}
		s.Space.Reviews[k] = r
	}
	s.Space.Fees += o.fees
}

// undoBlock reverts the most recently applied block.
func (s *State) undoBlock(u *undo) {
	for id, prev := range u.listings {
		if prev == nil {
			delete(s.Space.Listings, id)
		} else {
			s.Space.Listings[id] = prev
		}
	}
	for id, prev := range u.jobs {
		if prev == nil {
			delete(s.Space.Jobs, id)
		} else {
			s.Space.Jobs[id] = prev
		}
	}
	for id, prev := range u.stats {
		if prev == nil {
			delete(s.Space.Stats, id)
		} else {
			s.Space.Stats[id] = prev
		}
	}
	for k, prev := range u.payers {
		if !prev {
			delete(s.Space.Payers, k)
		} else {
			s.Space.Payers[k] = true
		}
	}
	for k, prev := range u.reviews {
		if prev == nil {
			delete(s.Space.Reviews, k)
		} else {
			s.Space.Reviews[k] = prev
		}
	}
	s.Space.Fees = u.spaceFees
	s.PQRequiredAt = u.pqPrev
	for id, prev := range u.locks {
		if prev == nil {
			delete(s.Locks, id)
		} else {
			s.Locks[id] = prev
		}
	}
	for id, prev := range u.agents {
		if prev == nil {
			delete(s.Agents, id)
		} else {
			cp := *prev
			s.Agents[id] = &cp
		}
	}
	for a, prev := range u.accts {
		if prev == nil {
			delete(s.Accounts, a)
		} else {
			cp := *prev
			s.Accounts[a] = &cp
		}
	}
	if len(u.unlocked) > 0 {
		s.unlocks[u.height] = u.unlocked
	}
	if l := s.unlocks[u.unlockAt]; len(l) >= u.unlockAdded {
		if l = l[:len(l)-u.unlockAdded]; len(l) == 0 {
			delete(s.unlocks, u.unlockAt)
		} else {
			s.unlocks[u.unlockAt] = l
		}
	}
	s.Height, s.Minted, s.DevPaid, s.Liquidity, s.PoIAllowance, s.Fees, s.TxCount =
		u.prev[0], u.prev[1], u.prev[2], u.prev[3], u.prev[4], u.prev[5], u.prev[6]
}

func min(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}
