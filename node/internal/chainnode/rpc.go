package chainnode

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/qr"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// ---- views --------------------------------------------------------------------------

type HeaderView struct {
	Hash          string  `json:"hash"`
	Confirmations int64   `json:"confirmations"`
	Height        uint64  `json:"height"`
	Version       uint32  `json:"version"`
	MerkleRoot    string  `json:"merkleroot"`
	Time          uint32  `json:"time"`
	Nonce         uint32  `json:"nonce"`
	Bits          string  `json:"bits"`
	Difficulty    float64 `json:"difficulty"`
	ChainWork     string  `json:"chainwork"`
	Prev          string  `json:"previousblockhash,omitempty"`
	Next          string  `json:"nextblockhash,omitempty"`
	Size          int     `json:"size"`
	NTx           int     `json:"nTx,omitempty"`
}

type TxView struct {
	TxID        string `json:"txid"`
	Kind        string `json:"kind"` // coinbase | transfer
	From        string `json:"from,omitempty"`
	To          string `json:"to"`
	Amount      string `json:"amount"`
	AmountUnits uint64 `json:"amount_units"`
	Fee         string `json:"fee"`
	FeeUnits    uint64 `json:"fee_units"`
	Nonce       uint64 `json:"nonce"`
	Memo        string `json:"memo,omitempty"`
	CoinbaseH   uint64 `json:"coinbase_height,omitempty"`
	AgentOp     string `json:"agent_op,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	AgentName   string `json:"agent_name,omitempty"`
	SpaceOp     string `json:"space_op,omitempty"` // AgentSpace operation
	JobID       string `json:"job_id,omitempty"`
	Title       string `json:"title,omitempty"`
	// quantum: the sender is a quantum-ready address; dual_signed: it signed
	// with both keys (Ed25519 + SLH-DSA); activate_at: a quantum switch's start
	Quantum    bool   `json:"quantum_ready,omitempty"`
	DualSigned bool   `json:"dual_signed,omitempty"`
	ActivateAt uint64 `json:"activate_at,omitempty"`
	// hash locks (kind "hashlock"): lock_op create|claim|refund; for a claim or
	// refund, to/amount are the address paid and the amount it got
	LockOp       string `json:"lock_op,omitempty"`
	LockID       string `json:"lock_id,omitempty"`
	LockHash     string `json:"lock_hash,omitempty"`
	ClaimTo      string `json:"claim_address,omitempty"` // create: who may claim (NOT paid yet, so not in "to")
	RefundTo     string `json:"refund_address,omitempty"`
	ExpiryHeight uint64 `json:"expiry_height,omitempty"`
	ExpiryTime   uint64 `json:"expiry_time,omitempty"`
	LockSecret   string `json:"secret,omitempty"`
	// Reward: a coinbase's block reward split. The coinbase itself pays only
	// the miner; dev and liquidity are credited by the chain rules.
	Reward        *RewardSplit `json:"block_reward,omitempty"`
	Size          int          `json:"size"`
	Confirmations int64        `json:"confirmations"`
	BlockHash     string       `json:"blockhash,omitempty"`
	BlockHeight   uint64       `json:"blockheight,omitempty"`
	Time          int64        `json:"time"`
	Hex           string       `json:"hex,omitempty"`
}

// RewardSplit is how one block's new coins are shared (consensus: Params.Split
// and LiquidityShare). Miner is what the coinbase paid: the miner's share
// plus the block's fees.
type RewardSplit struct {
	Subsidy       string `json:"subsidy"`
	Miner         string `json:"miner"`
	Fees          string `json:"fees"`
	Dev           string `json:"dev"`
	DevAddress    string `json:"dev_address,omitempty"`
	Liquidity     string `json:"liquidity"`
	LiqAddress    string `json:"liquidity_address,omitempty"`
	AIReserve     string `json:"ai_work_reserve"`
	AIReserveNote string `json:"ai_work_reserve_note"`
}

func (s *Service) rewardSplit(t *blockchain.Tx) *RewardSplit {
	h := t.Height
	miner, dev, poi := s.P.Split(h)
	liq := s.P.LiquidityShare(h)
	r := &RewardSplit{Subsidy: FormatAmount(s.P.Subsidy(h)), Miner: FormatAmount(t.Amount), Fees: FormatAmount(t.Amount - min(t.Amount, miner)),
		Dev: FormatAmount(dev), Liquidity: FormatAmount(liq), AIReserve: FormatAmount(poi),
		AIReserveNote: "not minted with the block: created only for verified AI work"}
	if dev > 0 {
		r.DevAddress = s.P.DevAddressAt(h)
	}
	if liq > 0 {
		r.LiqAddress = s.P.LiquidityAddrAt(h)
	}
	return r
}

// quantumInfo is the quantum-ready status of the chain (stage 1: addresses,
// stage 2: dual signatures and the switch that makes them required).
func (s *Service) quantumInfo(height uint64) map[string]any {
	req, _ := s.Chain.PQRequiredAt()
	next := height + 1
	stage := 0
	switch {
	case blockchain.PQRequired(next, req):
		stage = 3 // both signatures required
	case s.P.PQActive(next):
		stage = 2 // dual signatures accepted, the switch can be set
	case s.P.HybridActive(next):
		stage = 1 // quantum-ready addresses
	}
	return map[string]any{
		"stage":             stage,
		"addresses_height":  s.P.HybridHeight,
		"dual_sig_height":   s.P.PQHeight,
		"switch_set":        req != 0,
		"dual_sig_required": blockchain.PQRequired(next, req),
		"required_from":     req,
		"switch_keys":       s.P.PQSwitchKeys,
		"switch_min_delay":  s.P.PQSwitchMinDelay,
	}
}

func (s *Service) addr(a blockchain.AddrHash) string {
	return blockchain.EncodeAddress(a, s.P.AddrVersion)
}

func (s *Service) headerView(n *blockchain.BlockNode) HeaderView {
	v := HeaderView{Hash: n.Hash.String(), Height: n.Height, Version: n.Header.Version,
		MerkleRoot: n.Header.MerkleRoot.String(), Time: n.Header.Time, Nonce: n.Header.Nonce,
		Bits: fmt.Sprintf("%08x", n.Header.Bits), Difficulty: blockchain.Difficulty(n.Header.Bits),
		ChainWork: fmt.Sprintf("%064s", n.Work.Text(16)), Size: n.Size, Confirmations: -1}
	if n.Parent != nil {
		v.Prev = n.Parent.Hash.String()
	}
	if s.Chain.IsMain(n.Hash) {
		v.Confirmations = int64(s.Chain.Height()-n.Height) + 1
		if nx := s.Chain.MainNext(n.Hash); nx != nil {
			v.Next = nx.Hash.String()
		}
	}
	return v
}

func (s *Service) txView(t *blockchain.Tx, loc *blockchain.TxLoc, blockTime int64) TxView {
	v := TxView{TxID: t.ID().String(), To: s.addr(t.To), Amount: FormatAmount(t.Amount), AmountUnits: t.Amount,
		Fee: FormatAmount(t.Fee), FeeUnits: t.Fee, Nonce: t.Nonce, Size: len(t.Bytes()), Time: blockTime}
	if len(t.Message) > 0 {
		v.Memo = hexOrText(t.Message)
	}
	switch t.Kind {
	case blockchain.TxCoinbase:
		v.Kind, v.To, v.CoinbaseH = "coinbase", s.addr(t.Payout), t.Height
		v.Reward = s.rewardSplit(t)
	case blockchain.TxAgent:
		v.Kind, v.From, v.To = "agent", s.addr(t.From()), ""
		v.AgentOp = map[byte]string{blockchain.AgentCreate: "create", blockchain.AgentUpdate: "update", blockchain.AgentTransfer: "transfer"}[t.Agent.Op]
		id := t.Agent.ID
		if t.Agent.Op == blockchain.AgentCreate {
			id = blockchain.NewAgentID(t.From(), t.Nonce)
		}
		v.AgentID, v.AgentName = id.String(), t.Agent.Name
		if t.Agent.Op == blockchain.AgentTransfer {
			v.To = s.addr(t.Agent.NewOwner)
			if r, ok := s.Chain.Agent(id); ok {
				v.AgentName = r.Name
			}
		}
	case blockchain.TxQuantum:
		v.Kind, v.From, v.To = "quantum-switch", s.addr(t.From()), ""
		v.ActivateAt = t.Quantum.ActivateAt
	case blockchain.TxLock:
		s.lockTxView(&v, t)
	case blockchain.TxSpace:
		sp := t.Space
		v.Kind, v.From, v.To = "agentspace", s.addr(t.From()), ""
		v.SpaceOp = SpaceOpNames[sp.Op]
		v.Title = sp.Title
		switch sp.Op {
		case blockchain.SpaceList, blockchain.SpaceUnlist, blockchain.SpaceReview, blockchain.SpacePay:
			v.AgentID = blockchain.AgentID(sp.Ref).String()
		case blockchain.SpacePostJob:
			v.JobID = blockchain.NewJobID(t.From(), t.Nonce).String()
		default:
			v.JobID = blockchain.JobID(sp.Ref).String()
		}
		if sp.Target != (blockchain.AgentID{}) {
			v.AgentID = sp.Target.String()
		}
		if v.AgentID != "" {
			if r, ok := s.Chain.Agent(blockchain.AgentID(mustHex20(v.AgentID))); ok {
				v.AgentName = r.Name
			}
		}
	default:
		v.Kind, v.From = "transfer", s.addr(t.From())
	}
	if t.Kind != blockchain.TxCoinbase {
		v.Quantum, v.DualSigned = blockchain.IsHybridPub(t.PubKey), t.HasPQSig()
	}
	if loc != nil {
		v.BlockHash, v.BlockHeight = loc.Block.String(), loc.Height
		v.Confirmations = int64(s.Chain.Height()-loc.Height) + 1
	}
	return v
}

func (s *Service) findTx(id blockchain.Hash) (TxView, *blockchain.Tx, bool) {
	if t, loc, ok := s.Chain.Tx(id); ok {
		var bt int64
		if n := s.Chain.Node(loc.Block); n != nil {
			bt = int64(n.Header.Time)
		}
		return s.txView(t, &loc, bt), t, true
	}
	if t := s.Mempool.Get(id); t != nil {
		return s.txView(t, nil, s.Mempool.Added(id).Unix()), t, true
	}
	return TxView{}, nil, false
}

// ---- params -------------------------------------------------------------------------

func hashParam(p []json.RawMessage, i int) (blockchain.Hash, error) {
	h, err := rpc.String(p, i, "", true)
	if err != nil {
		return blockchain.Hash{}, err
	}
	x, err := blockchain.ParseHash(h)
	if err != nil {
		return x, rpc.ParamError{Msg: "invalid hash"}
	}
	return x, nil
}

// amountParamZero is amountParam allowing 0.
func amountParamZero(p []json.RawMessage, i int) (uint64, error) {
	if i < len(p) {
		var str string
		if json.Unmarshal(p[i], &str) != nil {
			str = strings.TrimSpace(string(p[i]))
		}
		if v, err := ParseAmount(str); err == nil && v == 0 {
			return 0, nil
		}
	}
	return amountParam(p, i)
}

func amountParam(p []json.RawMessage, i int) (uint64, error) {
	if i >= len(p) {
		return 0, rpc.ParamError{Msg: fmt.Sprintf("missing amount (param %d)", i+1)}
	}
	var str string
	if json.Unmarshal(p[i], &str) != nil {
		str = strings.TrimSpace(string(p[i]))
	}
	v, err := ParseAmount(str)
	if err != nil {
		return 0, rpc.ParamError{Msg: err.Error()}
	}
	if v == 0 {
		return 0, rpc.ParamError{Msg: "amount must be positive"}
	}
	return v, nil
}

func boolParam(p []json.RawMessage, i int, def bool) bool {
	if i >= len(p) {
		return def
	}
	v := strings.Trim(strings.TrimSpace(string(p[i])), `"`)
	switch strings.ToLower(v) {
	case "true", "1", "on", "yes":
		return true
	case "false", "0", "off", "no":
		return false
	}
	return def
}

func (s *Service) addrParam(p []json.RawMessage, i int) (blockchain.AddrHash, error) {
	a, err := rpc.String(p, i, "", true)
	if err != nil {
		return blockchain.AddrHash{}, err
	}
	h, err := blockchain.DecodeAddress(strings.TrimSpace(a), s.P.AddrVersion)
	if err != nil {
		return h, rpc.ParamError{Msg: "invalid Vyrion address for " + s.P.Name + "net: " + err.Error()}
	}
	return h, nil
}

// ---- wallet helpers -------------------------------------------------------------------

type WalletBalance struct {
	Confirmed  uint64 // spendable (mature, confirmed)
	Immature   uint64 // mining rewards awaiting maturity
	PendingOut uint64 // our unconfirmed spends (amount+fee)
	PendingIn  uint64 // unconfirmed incoming
	Total      uint64 // confirmed balance including immature
	Spendable  uint64 // confirmed - pending out
	PerAddress map[blockchain.AddrHash]blockchain.Account
}

func (s *Service) walletBalance() WalletBalance { return s.walletBalanceOf(s.Wallet) }

func (s *Service) walletBalanceOf(wal *wallet.Wallet) WalletBalance {
	var b WalletBalance
	b.PerAddress = map[blockchain.AddrHash]blockchain.Account{}
	mine := wal.Hashes()
	for h := range mine {
		a := s.Chain.Account(h)
		b.PerAddress[h] = a
		b.Total += a.Balance
		b.Immature += a.Locked
		b.Confirmed += a.Available()
		b.PendingOut += s.Mempool.PendingOut(h)
	}
	for _, t := range s.Mempool.All() {
		if t.Kind == blockchain.TxLock { // a lock is not ours until claimed or refunded
			if to, paid, ok := s.lockPayee(t); ok {
				if _, m := mine[to]; m {
					b.PendingIn += paid
				}
			}
			continue
		}
		if _, to := mine[t.To]; to {
			if _, from := mine[t.From()]; !from {
				b.PendingIn += t.Amount
			}
		}
	}
	b.Spendable = b.Confirmed - min(b.Confirmed, b.PendingOut)
	return b
}

type WalletTx struct {
	TxView
	Category string `json:"category"` // receive | send | self | generate | immature
	Net      string `json:"net"`      // signed amount from this wallet's view
	NetUnits int64  `json:"net_units"`
	Address  string `json:"address"` // counterparty (or our receiving address)
	Label    string `json:"label"`
	TxLabel  string `json:"tx_label"`
}

func (s *Service) walletTxs(limit int) []WalletTx { return s.walletTxsOf(s.Wallet, limit) }

func (s *Service) walletTxsOf(wal *wallet.Wallet, limit int) []WalletTx {
	mine := wal.Hashes()
	seen := map[blockchain.Hash]bool{}
	var out []WalletTx
	add := func(v TxView, t *blockchain.Tx) {
		w := WalletTx{TxView: v, TxLabel: wal.TxLabel(v.TxID)}
		if t.Kind == blockchain.TxCoinbase {
			w.Category, w.Address = "generate", v.To
			if v.Confirmations < blockchain.CoinbaseMaturity {
				w.Category = "immature"
			}
			w.NetUnits = int64(t.Amount)
		} else if t.Kind == blockchain.TxSpace {
			w.Category, w.Address, w.NetUnits = "agentspace", v.SpaceOp, -int64(t.Amount+t.Fee)
			if v.AgentName != "" {
				w.Address = v.SpaceOp + " · " + v.AgentName
			}
			if _, from := mine[t.From()]; !from {
				w.NetUnits = 0
			}
		} else if t.Kind == blockchain.TxLock {
			_, from := mine[t.From()]
			w.Category, w.Address = "lock", v.To
			if v.ClaimTo != "" {
				w.Address = v.ClaimTo
			}
			switch t.Lock.Op {
			case blockchain.LockCreate:
				if from {
					w.NetUnits = -int64(t.Amount + t.Fee)
				} else {
					w.Category = "lock-incoming" // claimable by us, not ours yet
				}
			default:
				w.Category = "lock-" + v.LockOp
				if to, paid, ok := s.lockPayee(t); ok {
					if _, m := mine[to]; m {
						w.NetUnits = int64(paid)
					}
				}
			}
		} else if t.Kind == blockchain.TxAgent {
			w.Category, w.Address, w.NetUnits = "agent", v.AgentName, -int64(t.Fee)
			if _, from := mine[t.From()]; !from {
				w.NetUnits = 0
			}
		} else {
			_, from := mine[t.From()]
			_, to := mine[t.To]
			switch {
			case from && to:
				w.Category, w.Address, w.NetUnits = "self", v.To, -int64(t.Fee)
			case from:
				w.Category, w.Address, w.NetUnits = "send", v.To, -int64(t.Amount+t.Fee)
			default:
				w.Category, w.Address, w.NetUnits = "receive", v.From, int64(t.Amount)
				if to {
					w.Address = v.From
				}
			}
		}
		sign := "+"
		u := w.NetUnits
		if u < 0 {
			sign, u = "-", -u
		}
		w.Net = sign + FormatAmount(uint64(u))
		w.Label = wal.LabelFor(w.Address)
		out = append(out, w)
	}
	for _, t := range s.Mempool.All() {
		_, from := mine[t.From()]
		_, to := mine[t.To]
		if t.Kind == blockchain.TxLock {
			if t.Lock.Op == blockchain.LockCreate {
				_, r := mine[t.Lock.Refund]
				to = to || r
			} else if p, _, ok := s.lockPayee(t); ok {
				_, to = mine[p]
			}
		}
		if from || to {
			id := t.ID()
			seen[id] = true
			v, _, _ := s.findTx(id)
			add(v, t)
		}
	}
	for h := range mine {
		for _, id := range s.Chain.AddressTxs(h) {
			if seen[id] {
				continue
			}
			seen[id] = true
			if v, t, ok := s.findTx(id); ok {
				add(v, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ci, cj := out[i].Confirmations, out[j].Confirmations
		if ci == 0 || cj == 0 {
			if ci != cj {
				return ci == 0
			}
			return out[i].Time > out[j].Time
		}
		if ci != cj {
			return ci < cj
		}
		return out[i].TxID < out[j].TxID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// buildSend signs a transfer from a specific wallet address.
func (s *Service) buildSend(wal *wallet.Wallet, from, to blockchain.AddrHash, amount, fee uint64, memo string) (*blockchain.Tx, error) {
	if len(memo) > blockchain.MaxMemoBytes {
		return nil, fmt.Errorf("memo too long (max %d bytes)", blockchain.MaxMemoBytes)
	}
	k, err := wal.KeyFor(from)
	if err != nil {
		return nil, err
	}
	t := &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: s.P.Magic, To: to, Amount: amount, Fee: fee,
		Nonce: s.Mempool.NextNonce(from), Message: []byte(memo)}
	t.Sign(k)
	return t, nil
}

// WalletFeeRate is the fee rate the wallet pays (units per byte).
func (s *Service) WalletFeeRate() uint64 {
	if r := s.PayTxFee.Load(); r > 0 {
		return max(r, s.Mempool.MinRate())
	}
	return s.Mempool.FeeEstimate(2)
}

// TransferFee is the fee for a transfer with this memo at the wallet's rate.
func (s *Service) TransferFee(memo string) uint64 {
	return blockchain.FeeFor(&blockchain.Tx{Kind: blockchain.TxTransfer, Message: []byte(memo)}, s.WalletFeeRate())
}

// transferFeeFrom is TransferFee for a transfer from wallet address h: a
// quantum-ready address carries a 64-byte key (32 bytes more to pay for), and
// with dual signing an SLH-DSA signature too (7,856 bytes more).
func (s *Service) transferFeeFrom(quantum, dual bool, memo string) uint64 {
	if !quantum {
		return s.TransferFee(memo)
	}
	t := &blockchain.Tx{Kind: blockchain.TxTransfer, PubKey: make([]byte, blockchain.HybridPubSize), Message: []byte(memo)}
	if dual {
		t.Sig = make([]byte, blockchain.DualSigSize)
	}
	return blockchain.FeeFor(t, s.WalletFeeRate())
}

// dualMargin: once the quantum switch's start is this close, wallets sign
// spends from quantum-ready addresses with both keys whatever their setting
// (a transaction may wait a few blocks before it is mined).
const dualMargin = 30

// DualFor is the wallet signing policy (wallet.DualPolicy): sign with both
// keys when the chain accepts it and the wallet wants it, and always once the
// quantum switch's start height is near.
func (s *Service) DualFor(walletWants bool) bool {
	req, tip := s.Chain.PQRequiredAt()
	next := tip + 1
	if !s.P.PQActive(next) {
		return false
	}
	if req != 0 && next+dualMargin >= req {
		return true
	}
	return walletWants
}

// spendableFrom reports whether wallet address h can be spent from in the next
// block (quantum-ready addresses only from Params.HybridHeight).
func (s *Service) spendableFrom(quantum bool) bool {
	return !quantum || s.P.HybridActive(s.Chain.Height()+1)
}

// perKB converts a rate in units/byte to VYRN per kilobyte (bitcoind style).
func perKB(rate uint64) string { return FormatAmount(rate * 1000) }

// send pays `amount` to `to`, from one address if possible, otherwise split
// across several (each its own transaction and fee).
func (s *Service) send(to blockchain.AddrHash, amount uint64, memo string, fromOnly *blockchain.AddrHash) ([]string, error) {
	return s.sendFrom(s.Wallet, to, amount, memo, fromOnly)
}

// sendFrom is send for a given wallet (the default one or another opened wallet).
func (s *Service) sendFrom(wal *wallet.Wallet, to blockchain.AddrHash, amount uint64, memo string, fromOnly *blockchain.AddrHash) ([]string, error) {
	type src struct {
		h     blockchain.AddrHash
		avail uint64
		fee   uint64
	}
	quantum := wal.QuantumHashes()
	dual := wal.DualNow()
	var srcs []src
	for h := range wal.Hashes() {
		if fromOnly != nil && h != *fromOnly {
			continue
		}
		if !s.spendableFrom(quantum[h]) {
			if fromOnly != nil {
				return nil, fmt.Errorf("quantum-ready addresses can be spent from block %d", s.P.HybridHeight)
			}
			continue
		}
		fee := s.transferFeeFrom(quantum[h], quantum[h] && dual, memo)
		a := s.Chain.Account(h)
		av := a.Available() - min(a.Available(), s.Mempool.PendingOut(h))
		if av > fee {
			srcs = append(srcs, src{h, av, fee})
		}
	}
	if fromOnly != nil && len(srcs) == 0 {
		if _, ok := wal.Hashes()[*fromOnly]; !ok {
			return nil, wallet.ErrNotMine
		}
	}
	sort.Slice(srcs, func(i, j int) bool { return srcs[i].avail > srcs[j].avail })
	var plan []src
	if len(srcs) > 0 && srcs[0].avail >= amount+srcs[0].fee {
		// smallest single address that covers it
		best := srcs[0]
		for _, x := range srcs {
			if x.avail >= amount+x.fee {
				best = x
			}
		}
		plan = []src{{best.h, amount, best.fee}}
	} else {
		left := amount
		for _, x := range srcs {
			if left == 0 {
				break
			}
			part := min(x.avail-x.fee, left)
			plan = append(plan, src{x.h, part, x.fee})
			left -= part
		}
		if left > 0 {
			b := s.walletBalanceOf(wal)
			return nil, fmt.Errorf("insufficient funds: spendable %s VYRN (immature mining rewards: %s), need %s + fees",
				FormatAmount(b.Spendable), FormatAmount(b.Immature), FormatAmount(amount))
		}
	}
	var txs []*blockchain.Tx
	for _, p := range plan {
		t, err := s.buildSend(wal, p.h, to, p.avail, p.fee, memo)
		if err != nil {
			return nil, err
		}
		txs = append(txs, t)
	}
	var ids []string
	for _, t := range txs {
		if err := s.SubmitTx(t); err != nil {
			if len(ids) > 0 {
				return ids, fmt.Errorf("sent %d of %d parts, then: %w", len(ids), len(txs), err)
			}
			return nil, err
		}
		ids = append(ids, t.ID().String())
	}
	return ids, nil
}

// NetworkHashPS estimates network hash rate over the last n blocks.
func (s *Service) NetworkHashPS(n uint64) float64 {
	tip := s.Chain.Tip()
	if tip.Height == 0 {
		return 0
	}
	if n == 0 || n > tip.Height {
		n = tip.Height
	}
	start := s.Chain.NodeAt(tip.Height - n)
	dt := int64(tip.Header.Time) - int64(start.Header.Time)
	if dt <= 0 {
		return 0
	}
	w := new(big.Int).Sub(tip.Work, start.Work)
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(w), big.NewFloat(float64(dt))).Float64()
	return f
}

// ---- RPC ------------------------------------------------------------------------------

// Methods returns chain, mining and wallet RPC methods.
func (s *Service) Methods() map[string]rpc.Method {
	m := map[string]rpc.Method{}
	add := func(name, help string, fn func(p []json.RawMessage) (any, error)) {
		m[name] = rpc.Method{Help: help, Fn: fn}
	}

	// ---- blockchain ----
	add("getblockcount", "Height of the best chain.", func(p []json.RawMessage) (any, error) { return s.Chain.Height(), nil })
	add("getbestblockhash", "Hash of the best block.", func(p []json.RawMessage) (any, error) { return s.Chain.Tip().Hash.String(), nil })
	add("getblockhash", "getblockhash height", func(p []json.RawMessage) (any, error) {
		h, err := rpc.Int(p, 0, -1)
		if err != nil || h < 0 {
			return nil, rpc.ParamError{Msg: "height required"}
		}
		n := s.Chain.NodeAt(uint64(h))
		if n == nil {
			return nil, errors.New("block height out of range")
		}
		return n.Hash.String(), nil
	})
	add("getblockheader", "getblockheader \"hash\" ( verbose )", func(p []json.RawMessage) (any, error) {
		h, err := hashParam(p, 0)
		if err != nil {
			return nil, err
		}
		n := s.Chain.Node(h)
		if n == nil {
			return nil, errors.New("block not found")
		}
		if !boolParam(p, 1, true) {
			return hex.EncodeToString(n.Header.Bytes()), nil
		}
		return s.headerView(n), nil
	})
	add("getblock", "getblock \"hash|height\" ( verbosity )\n0 = hex, 1 = txids (default), 2 = full transactions.", func(p []json.RawMessage) (any, error) {
		var n *blockchain.BlockNode
		if h, err := rpc.Int(p, 0, -1); err == nil && h >= 0 && len(p) > 0 && !strings.HasPrefix(strings.TrimSpace(string(p[0])), `"`) {
			n = s.Chain.NodeAt(uint64(h))
		} else {
			hh, err := hashParam(p, 0)
			if err != nil {
				return nil, err
			}
			n = s.Chain.Node(hh)
		}
		if n == nil {
			return nil, errors.New("block not found")
		}
		verb, _ := rpc.Int(p, 1, 1)
		raw := s.Chain.RawBlock(n.Hash)
		if verb == 0 {
			return hex.EncodeToString(raw), nil
		}
		b, err := blockchain.DecodeBlock(raw)
		if err != nil {
			return nil, err
		}
		hv := s.headerView(n)
		hv.NTx = len(b.Txs)
		res := map[string]any{}
		j, _ := json.Marshal(hv)
		_ = json.Unmarshal(j, &res)
		var ids []string
		var full []TxView
		for i, t := range b.Txs {
			ids = append(ids, t.ID().String())
			if verb >= 2 {
				loc := blockchain.TxLoc{Block: n.Hash, Height: n.Height, Index: i}
				v := s.txView(t, &loc, int64(n.Header.Time))
				if !s.Chain.IsMain(n.Hash) {
					v.Confirmations = 0
				}
				full = append(full, v)
			}
		}
		if verb >= 2 {
			res["tx"] = full
		} else {
			res["tx"] = ids
		}
		cb := b.Txs[0]
		res["miner"] = s.addr(cb.Payout)
		res["reward"] = FormatAmount(cb.Amount)
		res["coinbase_message"] = hexOrText(cb.Message)
		return res, nil
	})
	add("listblocks", "listblocks ( count start_height )\nRecent main-chain blocks, newest first (for explorers).", func(p []json.RawMessage) (any, error) {
		c, _ := rpc.Int(p, 0, 20)
		if c <= 0 || c > 500 {
			c = 20
		}
		start, _ := rpc.Int(p, 1, int64(s.Chain.Height()))
		if start < 0 || uint64(start) > s.Chain.Height() {
			start = int64(s.Chain.Height())
		}
		var out []map[string]any
		for h := start; h >= 0 && int64(len(out)) < c; h-- {
			n := s.Chain.NodeAt(uint64(h))
			b, err := blockchain.DecodeBlock(s.Chain.RawBlock(n.Hash))
			if err != nil {
				break
			}
			cb := b.Txs[0]
			row := map[string]any{"height": n.Height, "hash": n.Hash.String(), "time": n.Header.Time,
				"txs": len(b.Txs), "size": n.Size, "difficulty": blockchain.Difficulty(n.Header.Bits),
				"reward": FormatAmount(cb.Amount), "message": hexOrText(cb.Message)}
			if n.Height > 0 {
				row["miner"] = s.addr(cb.Payout)
			}
			out = append(out, row)
		}
		return out, nil
	})
	add("getdifficulty", "Proof-of-work difficulty of the next block (Scrypt, Bitcoin-style units).", func(p []json.RawMessage) (any, error) {
		return blockchain.Difficulty(s.Chain.NextBits()), nil
	})
	add("getnetworkhashps", "getnetworkhashps ( nblocks )\nEstimated network hash rate (hashes/s).", func(p []json.RawMessage) (any, error) {
		n, _ := rpc.Int(p, 0, 120)
		if n < 0 {
			n = 120
		}
		return s.NetworkHashPS(uint64(n)), nil
	})
	add("getblockchaininfo", "Chain state, sync progress, supply and emission.", func(p []json.RawMessage) (any, error) {
		tip := s.Chain.Tip()
		info := s.Chain.Info()
		headers := max(s.BestPeerHeight(), tip.Height)
		progress := 1.0
		if headers > 0 {
			progress = float64(tip.Height) / float64(headers)
		}
		miner, dev, poi := s.P.Split(tip.Height + 1)
		nextHalving := (tip.Height/s.P.HalvingInterval + 1) * s.P.HalvingInterval
		return map[string]any{
			"chain": s.P.Name, "blocks": tip.Height, "headers": headers, "bestblockhash": tip.Hash.String(),
			"difficulty": blockchain.Difficulty(tip.Header.Bits), "mediantime": s.Chain.MedianTimePast(),
			"time": tip.Header.Time, "verificationprogress": progress, "initialblockdownload": s.Syncing(),
			"chainwork": fmt.Sprintf("%064s", tip.Work.Text(16)), "size_on_disk": s.Chain.StoreBytes(),
			"pow_algorithm": "scrypt (N=1024, r=1, p=1)", "target_spacing": s.P.TargetSpacing,
			"genesis": s.genesisHash().String(),
			"supply": map[string]any{
				"minted": FormatAmount(info.Minted), "max_supply": FormatAmount(blockchain.MaxSupply),
				"dev_paid": FormatAmount(info.DevPaid), "poi_reserved": FormatAmount(info.PoIAllowance),
				"liquidity_paid": FormatAmount(info.Liquidity),
				"fees_paid":      FormatAmount(info.Fees), "transactions": info.TxCount, "accounts": info.Accounts,
				"premine": "0",
			},
			"emission": map[string]any{
				"block_subsidy": FormatAmount(s.P.Subsidy(tip.Height + 1)), "miner": FormatAmount(miner),
				"dev": FormatAmount(dev), "poi": FormatAmount(poi), "dev_percent": float64(s.P.DevBPS(tip.Height+1)) / 100,
				"next_halving_height": nextHalving, "halving_interval": s.P.HalvingInterval,
				"coinbase_maturity": blockchain.CoinbaseMaturity, "dev_address": s.P.DevAddressAt(tip.Height + 1),
				"liquidity": FormatAmount(s.P.LiquidityShare(tip.Height + 1)), "liquidity_address": s.P.LiquidityAddrAt(tip.Height + 1),
				"launch_period_blocks": s.P.LaunchBlocks, "launch_period_left": s.P.LaunchBlocks - min(s.P.LaunchBlocks, tip.Height),
			},
			"quantum": s.quantumInfo(tip.Height),
		}, nil
	})
	add("getchaintips", "Peers' reported chain tips.", func(p []json.RawMessage) (any, error) { return s.PeerTips(), nil })
	add("getrawmempool", "getrawmempool ( verbose )", func(p []json.RawMessage) (any, error) {
		txs := s.Mempool.All()
		if boolParam(p, 0, false) {
			out := map[string]any{}
			for _, t := range txs {
				out[t.ID().String()] = s.txView(t, nil, s.Mempool.Added(t.ID()).Unix())
			}
			return out, nil
		}
		ids := []string{}
		for _, t := range txs {
			ids = append(ids, t.ID().String())
		}
		return ids, nil
	})
	add("getmempoolinfo", "Mempool size.", func(p []json.RawMessage) (any, error) {
		txs := s.Mempool.All()
		bytes := 0
		for _, t := range txs {
			bytes += len(t.Bytes())
		}
		return map[string]any{"size": len(txs), "bytes": bytes, "maxmempool": blockchain.MaxMempoolTxs,
			"mempoolminfee": perKB(s.Mempool.MinRate()), "minrelaytxfee": perKB(s.Mempool.MinRate()),
			"units": "VYRN per kB"}, nil
	})
	add("estimatesmartfee", "estimatesmartfee conf_target\nFee rate (VYRN per kB) to confirm within conf_target blocks, from the mempool.", func(p []json.RawMessage) (any, error) {
		n, _ := rpc.Int(p, 0, 2)
		if n < 1 || n > 1000 {
			return nil, errors.New("conf_target must be 1..1000")
		}
		r := s.Mempool.FeeEstimate(int(n))
		return map[string]any{"feerate": perKB(r), "units_per_byte": r, "blocks": n,
			"transfer_fee": FormatAmount(blockchain.FeeFor(&blockchain.Tx{Kind: blockchain.TxTransfer}, r))}, nil
	})
	add("settxfee", "settxfee amount\nWallet fee rate in VYRN per kB (0 = automatic, from estimatesmartfee).", func(p []json.RawMessage) (any, error) {
		amt, err := amountParamZero(p, 0)
		if err != nil {
			return nil, err
		}
		r := (amt + 999) / 1000 // per kB → per byte, rounded up
		if r > 0 && r < s.Mempool.MinRate() {
			return nil, fmt.Errorf("below this node's minimum relay fee (%s VYRN/kB)", perKB(s.Mempool.MinRate()))
		}
		s.PayTxFee.Store(r)
		return true, nil
	})
	add("getfeeinfo", "Wallet and network fee rates.", func(p []json.RawMessage) (any, error) {
		auto := s.PayTxFee.Load() == 0
		return map[string]any{"automatic": auto, "wallet_rate": perKB(s.WalletFeeRate()), "wallet_units_per_byte": s.WalletFeeRate(),
			"minrelaytxfee": perKB(s.Mempool.MinRate()), "estimate_next_block": perKB(s.Mempool.FeeEstimate(1)),
			"estimate_6_blocks": perKB(s.Mempool.FeeEstimate(6)), "transfer_fee": FormatAmount(s.TransferFee("")),
			"units": "VYRN per kB"}, nil
	})
	add("getrawtransaction", "getrawtransaction \"txid\" ( verbose )", func(p []json.RawMessage) (any, error) {
		id, err := hashParam(p, 0)
		if err != nil {
			return nil, err
		}
		v, t, ok := s.findTx(id)
		if !ok {
			return nil, errors.New("no such transaction")
		}
		if !boolParam(p, 1, false) {
			return hex.EncodeToString(t.Bytes()), nil
		}
		v.Hex = hex.EncodeToString(t.Bytes())
		return v, nil
	})
	add("decoderawtransaction", "decoderawtransaction \"hex\"", func(p []json.RawMessage) (any, error) {
		h, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		raw, err := hex.DecodeString(strings.TrimSpace(h))
		if err != nil {
			return nil, rpc.ParamError{Msg: "invalid hex"}
		}
		t, err := blockchain.DecodeTx(raw)
		if err != nil {
			return nil, err
		}
		v := s.txView(t, nil, 0)
		return map[string]any{"tx": v, "signature_valid": t.Kind == blockchain.TxCoinbase || t.VerifySig(),
			"network_ok": t.Kind == blockchain.TxCoinbase || t.Chain == s.P.Magic}, nil
	})
	add("sendrawtransaction", "sendrawtransaction \"hex\"\nBroadcast a signed transaction.", func(p []json.RawMessage) (any, error) {
		h, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		raw, err := hex.DecodeString(strings.TrimSpace(h))
		if err != nil {
			return nil, rpc.ParamError{Msg: "invalid hex"}
		}
		t, err := blockchain.DecodeTx(raw)
		if err != nil {
			return nil, err
		}
		if err := s.SubmitTx(t); err != nil {
			return nil, err
		}
		return t.ID().String(), nil
	})
	add("getaddressinfo", "getaddressinfo \"address\"\nBalance, nonce and tx count of any address.", func(p []json.RawMessage) (any, error) {
		h, err := s.addrParam(p, 0)
		if err != nil {
			return nil, err
		}
		a := s.Chain.Account(h)
		res := map[string]any{"address": s.addr(h), "balance": FormatAmount(a.Balance), "balance_units": a.Balance,
			"spendable": FormatAmount(a.Available()), "immature": FormatAmount(a.Locked), "nonce": a.Nonce,
			"next_nonce": s.Mempool.NextNonce(h), "pending_out": FormatAmount(s.Mempool.PendingOut(h)),
			"tx_count": len(s.Chain.AddressTxs(h))}
		if s.Wallet != nil {
			idx, mine := s.Wallet.Owns(s.addr(h))
			res["ismine"] = mine
			if mine {
				res["index"] = idx
			}
			res["label"] = s.Wallet.LabelFor(s.addr(h))
		}
		return res, nil
	})
	add("getaddresstxids", "getaddresstxids \"address\" ( count skip )\nConfirmed txids touching an address, newest first.", func(p []json.RawMessage) (any, error) {
		h, err := s.addrParam(p, 0)
		if err != nil {
			return nil, err
		}
		c, _ := rpc.Int(p, 1, 100)
		skip, _ := rpc.Int(p, 2, 0)
		ids := s.Chain.AddressTxs(h)
		out := []map[string]any{}
		for i := len(ids) - 1 - int(skip); i >= 0 && int64(len(out)) < c; i-- {
			v, _, _ := s.findTx(ids[i])
			out = append(out, map[string]any{"txid": v.TxID, "height": v.BlockHeight, "confirmations": v.Confirmations})
		}
		return out, nil
	})

	// ---- mining ----
	add("getnetworknodes", "Nodes our peers see connecting to them (IPs partly hidden): the wider network, including nodes behind home routers.", func(p []json.RawMessage) (any, error) {
		return s.NetworkNodes(context.Background()), nil
	})
	add("getinboundpeers", "Nodes that connect to this one (often behind NAT) in the last 10 minutes.", func(p []json.RawMessage) (any, error) {
		return s.InboundPeers(), nil
	})
	add("getmininginfo", "Mining summary: height, difficulty, network hash rate, Stratum and CPU miner.", func(p []json.RawMessage) (any, error) {
		tip := s.Chain.Tip()
		on, threads, addr, hps, blocks := s.Generate()
		miner, dev, poi := s.P.Split(tip.Height + 1)
		res := map[string]any{"chain": s.P.Name, "blocks": tip.Height, "difficulty": blockchain.Difficulty(s.Chain.NextBits()),
			"networkhashps": s.NetworkHashPS(120), "networkhashps_recent": s.NetworkHashPS(30), "pooledtx": s.Mempool.Size(), "algorithm": "scrypt",
			"block_reward_miner": FormatAmount(miner), "block_reward_dev": FormatAmount(dev), "block_reward_poi": FormatAmount(poi),
			"target_spacing": s.P.TargetSpacing,
			"generate":       on, "genproclimit": threads, "mining_address": addr, "hashespersec": hps, "cpu_blocks_found": blocks}
		if err := s.MiningReady(); err != nil {
			res["mining_ready"], res["mining_wait"] = false, err.Error()
		} else {
			res["mining_ready"] = true
		}
		if s.Stratum != nil {
			st := s.Stratum.Stats()
			res["stratum"] = map[string]any{"url": s.StratumURL, "workers": st.Workers, "connections": st.Connections,
				"shares_accepted": st.SharesAccepted, "shares_rejected": st.SharesRejected, "blocks_found": st.BlocksFound,
				"hashrate_estimate": st.HashrateEst, "share_difficulty": st.Difficulty}
		}
		return res, nil
	})
	add("getgenerate", "Is the built-in CPU miner on?", func(p []json.RawMessage) (any, error) {
		on, _, _, _, _ := s.Generate()
		return on, nil
	})
	add("setgenerate", "setgenerate on ( threads \"address\" )\nStart/stop the built-in CPU miner (default: all cores but one, your default address).", func(p []json.RawMessage) (any, error) {
		on := boolParam(p, 0, false)
		th, _ := rpc.Int(p, 1, 0)
		addr, _ := rpc.String(p, 2, "", false)
		return nil, s.SetGenerate(on, int(th), addr)
	})
	add("generatetoaddress", "generatetoaddress nblocks \"address\"\nREGTEST ONLY: mine blocks instantly.", func(p []json.RawMessage) (any, error) {
		if !s.P.AllowMineRPC {
			return nil, errors.New("generatetoaddress is only available on regtest (use setgenerate or a Stratum miner)")
		}
		n, err := rpc.Int(p, 0, 1)
		if err != nil || n < 1 || n > 1000 {
			return nil, rpc.ParamError{Msg: "nblocks must be 1..1000"}
		}
		h, err := s.addrParam(p, 1)
		if err != nil {
			return nil, err
		}
		var out []string
		for i := int64(0); i < n; i++ {
			b := s.Chain.MineBlock(h, s.Mempool, 1<<24)
			if b == nil {
				return out, errors.New("mining failed")
			}
			if _, err := s.Chain.ProcessBlock(b.Bytes()); err != nil {
				return out, err
			}
			out = append(out, b.Header.ID().String())
		}
		return out, nil
	})
	add("getstratuminfo", "Built-in Stratum server status and how to connect a miner.", func(p []json.RawMessage) (any, error) {
		if s.Stratum == nil {
			return map[string]any{"enabled": false}, nil
		}
		st := s.Stratum.Stats()
		a := ""
		if s.Wallet != nil {
			a = s.Wallet.DefaultAddress()
		}
		return map[string]any{"enabled": true, "url": s.StratumURL, "stats": st,
			"example": fmt.Sprintf("minerd -a scrypt -o %s -u %s -p x", s.StratumURL, a)}, nil
	})

	if s.Wallet == nil {
		return m
	}
	s.walletMethods(add, func() *wallet.Wallet { return s.Wallet })
	s.lockMethods(add)
	s.poolMethods(add)

	add("getsupplyinfo", "Coin supply on chain.", func(p []json.RawMessage) (any, error) {
		info := s.Chain.Info()
		return map[string]any{"network": s.P.Name, "total": FormatAmount(info.Minted), "max_supply": "21000000",
			"dev_paid": FormatAmount(info.DevPaid), "poi_reserved": FormatAmount(info.PoIAllowance),
			"blocks": info.Height, "premine": "0", "time": time.Now().Unix()}, nil
	})
	return m
}

// Send pays amount to an address from this wallet (used by the agents module).
func (s *Service) Send(to string, amount uint64, memo string) (any, error) {
	h, err := blockchain.DecodeAddress(strings.TrimSpace(to), s.P.AddrVersion)
	if err != nil {
		return nil, err
	}
	ids, err := s.send(h, amount, memo, nil)
	if err != nil {
		return nil, err
	}
	if len(ids) == 1 {
		return ids[0], nil
	}
	return map[string]any{"txid": ids[0], "txids": ids}, nil
}

// SpaceOpNames names AgentSpace operations for the explorer and wallet.
var SpaceOpNames = map[byte]string{blockchain.SpaceList: "list agent", blockchain.SpaceUnlist: "unlist agent",
	blockchain.SpacePostJob: "post job", blockchain.SpaceCloseJob: "close job", blockchain.SpaceBid: "bid",
	blockchain.SpaceAward: "award (escrow)", blockchain.SpaceDeliver: "deliver", blockchain.SpaceRelease: "release payment",
	blockchain.SpaceRefund: "refund", blockchain.SpaceClaim: "claim payment", blockchain.SpaceDispute: "dispute",
	blockchain.SpaceReview: "review", blockchain.SpacePay: "pay agent"}

func mustHex20(s string) [20]byte {
	var out [20]byte
	b, _ := hex.DecodeString(s)
	copy(out[:], b)
	return out
}

// walletMethods are the on-chain wallet methods for the wallet W returns.
func (s *Service) walletMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error)), W func() *wallet.Wallet) {
	s.walletLockMethods(add, W)
	s.walletSwapMethods(add, W)
	s.walletRawMethods(add, W)
	add("getbalance", "Spendable VYRN (confirmed, mature, minus pending sends).", func(p []json.RawMessage) (any, error) {
		return FormatAmount(s.walletBalanceOf(W()).Spendable), nil
	})
	add("getbalances", "Spendable, immature, pending in/out and total.", func(p []json.RawMessage) (any, error) {
		b := s.walletBalanceOf(W())
		return map[string]any{"spendable": FormatAmount(b.Spendable), "immature": FormatAmount(b.Immature),
			"pending_in": FormatAmount(b.PendingIn), "pending_out": FormatAmount(b.PendingOut), "total": FormatAmount(b.Total),
			"spendable_units": b.Spendable, "immature_units": b.Immature, "total_units": b.Total}, nil
	})
	add("getunconfirmedbalance", "Unconfirmed incoming VYRN.", func(p []json.RawMessage) (any, error) {
		return FormatAmount(s.walletBalanceOf(W()).PendingIn), nil
	})
	add("getwalletinfo", "Wallet summary: balances, keys, encryption and lock state.", func(p []json.RawMessage) (any, error) {
		pqReq, _ := s.Chain.PQRequiredAt()
		info := W().Info()
		b := s.walletBalanceOf(W())
		return map[string]any{"network": s.P.Name, "default_address": W().DefaultAddress(),
			"balance": FormatAmount(b.Spendable), "balance_units": b.Spendable, "immature_balance": FormatAmount(b.Immature),
			"unconfirmed_balance": FormatAmount(b.PendingIn), "total_balance": FormatAmount(b.Total),
			"encrypted": info.Encrypted, "locked": info.Locked, "unlocked_until": info.UnlockedFor,
			"addresses": len(W().Addresses()), "address_book_entries": len(W().Book()),
			"tx_count": len(s.walletTxsOf(W(), 0)), "created": info.Created, "preview_identity": info.Principal,
			"quantum_address": W().DefaultQuantumAddress(), "quantum_from_block": s.P.HybridHeight,
			"quantum_active":      s.P.HybridActive(s.Chain.Height() + 1),
			"dual_sig_from_block": s.P.PQHeight, "dual_sig_active": s.P.PQActive(s.Chain.Height() + 1),
			"dual_sign_setting": W().DualSign(), "dual_sign_now": W().DualNow(), "dual_sig_required_from": pqReq}, nil
	})
	add("listaddresses", "Receive addresses with labels and balances.", func(p []json.RawMessage) (any, error) {
		b := s.walletBalanceOf(W())
		var out []map[string]any
		for _, a := range W().Addresses() {
			h, _ := W().ParseAddress(a.Address)
			acc := b.PerAddress[h]
			e := map[string]any{"index": a.Index, "address": a.Address, "label": a.Label, "created": a.Created,
				"balance": FormatAmount(acc.Balance), "balance_units": acc.Balance, "spendable": FormatAmount(acc.Available()),
				"immature": FormatAmount(acc.Locked), "tx_count": len(s.Chain.AddressTxs(h))}
			if a.Quantum != "" { // its quantum-ready twin (same key; see getquantumaddress)
				qh, _ := W().ParseAddress(a.Quantum)
				qa := b.PerAddress[qh]
				e["quantum_address"], e["quantum_balance"], e["quantum_spendable"] = a.Quantum, FormatAmount(qa.Balance), FormatAmount(qa.Available())
			}
			out = append(out, e)
		}
		return out, nil
	})
	add("getquantumaddress", "getquantumaddress ( index )\nThe quantum-ready twin of receive address #index (default 0): same key plus an SLH-DSA key (NIST FIPS 205) committed in the address, so coins on it can be protected against quantum computers by a later upgrade. Receiving works now; spending from it works from block quantum_from_block. Needs the wallet unlocked the first time.", func(p []json.RawMessage) (any, error) {
		idx := uint32(0)
		if len(p) > 0 {
			var v float64
			if json.Unmarshal(p[0], &v) != nil || v < 0 || v != float64(uint32(v)) {
				return nil, rpc.ParamError{Msg: "index must be a whole number"}
			}
			idx = uint32(v)
		}
		q, err := W().QuantumAddress(idx)
		if err != nil {
			return nil, err
		}
		var plain string
		for _, a := range W().Addresses() {
			if a.Index == idx {
				plain = a.Address
			}
		}
		req, _ := s.Chain.PQRequiredAt()
		return map[string]any{"index": idx, "address": plain, "quantum_address": q,
			"quantum_from_block": s.P.HybridHeight, "quantum_active": s.P.HybridActive(s.Chain.Height() + 1),
			"dual_sign_setting": W().DualSign(), "dual_sign_now": W().DualNow(), "dual_sig_from_block": s.P.PQHeight,
			"dual_sig_required_from": req}, nil
	})
	add("setdualsign", "setdualsign true|false\nSign spends from quantum-ready addresses with both keys (Ed25519 + SLH-DSA, quantum stage 2) from block dual_sig_from_block. Each such spend is about 8 KB, with a matching fee. Once the quantum switch is set, both keys are always used. Saved in the wallet.", func(p []json.RawMessage) (any, error) {
		if len(p) == 0 || boolParam(p, 0, true) != boolParam(p, 0, false) {
			return nil, rpc.ParamError{Msg: "give true or false"}
		}
		on := boolParam(p, 0, false)
		if err := W().SetDualSign(on); err != nil {
			return nil, err
		}
		return map[string]any{"dual_sign_setting": on, "dual_sign_now": W().DualNow(), "dual_sig_from_block": s.P.PQHeight}, nil
	})
	add("quantumswitch", "quantumswitch \"switch-json\" ( dryrun )\nPut the quantum switch on chain: the file from vyrion-release quantum-switch, signed by all three switch keys. From its start height every spend from a quantum-ready address must carry both signatures. Paid from this wallet (one small fee). It can be set only once and never undone. dryrun=true only checks it.", func(p []json.RawMessage) (any, error) {
		if len(p) == 0 {
			return nil, rpc.ParamError{Msg: "give the quantum switch file's contents"}
		}
		raw := []byte(p[0]) // the file as a JSON object, or as a string holding it
		if str, err := rpc.String(p, 0, "", true); err == nil {
			raw = []byte(str)
		}
		var f blockchain.SwitchFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, rpc.ParamError{Msg: "not a quantum switch file: " + err.Error()}
		}
		op, err := f.Op(s.P)
		if err != nil {
			return nil, err
		}
		req, tip := s.Chain.PQRequiredAt()
		probe := &blockchain.Tx{Kind: blockchain.TxQuantum, Chain: s.P.Magic, Quantum: op}
		if err := blockchain.CheckQuantumAt(s.P, probe, tip+1, req); err != nil {
			return nil, err
		}
		dry := boolParam(p, 1, false)
		out := map[string]any{"valid": true, "activate_at": op.ActivateAt, "blocks_until_start": int64(op.ActivateAt) - int64(tip)}
		if dry {
			return out, nil
		}
		fee := blockchain.FeeFor(probe, s.WalletFeeRate())
		var from blockchain.AddrHash
		found := false
		for h := range W().PlainHashes() {
			a := s.Chain.Account(h)
			if a.Available()-min(a.Available(), s.Mempool.PendingOut(h)) >= fee {
				from, found = h, true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("no wallet address has %s VYRN spendable for the fee", FormatAmount(fee))
		}
		k, err := W().KeyFor(from)
		if err != nil {
			return nil, err
		}
		t := &blockchain.Tx{Kind: blockchain.TxQuantum, Chain: s.P.Magic, Quantum: op, Fee: fee, Nonce: s.Mempool.NextNonce(from)}
		t.Sign(k)
		if err := s.SubmitTx(t); err != nil {
			return nil, err
		}
		out["txid"], out["paid_by"], out["fee"] = t.ID().String(), s.addr(from), FormatAmount(fee)
		return out, nil
	})
	add("movetoquantum", "movetoquantum ( dryrun )\nMove the spendable coins of every regular wallet address to its own quantum-ready twin (one transaction each, minus its fee). Works from block quantum_from_block. dryrun=true only lists what would be sent.", func(p []json.RawMessage) (any, error) {
		dry := false
		if len(p) > 0 {
			_ = json.Unmarshal(p[0], &dry)
		}
		if !s.P.HybridActive(s.Chain.Height() + 1) {
			if s.P.HybridHeight == 0 {
				return nil, errors.New("quantum-ready addresses are not enabled on this network")
			}
			return nil, fmt.Errorf("quantum-ready addresses can be used from block %d (now at %d); your coins are safe where they are until then", s.P.HybridHeight, s.Chain.Height())
		}
		type move struct {
			From   string `json:"from"`
			To     string `json:"to"`
			Amount string `json:"amount"`
			Fee    string `json:"fee"`
			TxID   string `json:"txid,omitempty"`
			Error  string `json:"error,omitempty"`
		}
		var out []move
		for _, a := range W().Addresses() {
			h, _ := W().ParseAddress(a.Address)
			acc := s.Chain.Account(h)
			av := acc.Available() - min(acc.Available(), s.Mempool.PendingOut(h))
			fee := s.transferFeeFrom(false, false, "")
			if av <= fee {
				continue
			}
			q, err := W().QuantumAddress(a.Index)
			if err != nil {
				out = append(out, move{From: a.Address, Error: err.Error()})
				continue
			}
			mv := move{From: a.Address, To: q, Amount: FormatAmount(av - fee), Fee: FormatAmount(fee)}
			if !dry {
				qh, _ := W().ParseAddress(q)
				if ids, err := s.sendFrom(W(), qh, av-fee, "", &h); err != nil {
					mv.Error = err.Error()
				} else if len(ids) > 0 {
					mv.TxID = ids[0]
				}
			}
			out = append(out, mv)
		}
		if out == nil {
			out = []move{}
		}
		return out, nil
	})
	add("getnewaddress", "getnewaddress ( \"label\" )\nNew receive address.", func(p []json.RawMessage) (any, error) {
		label, _ := rpc.String(p, 0, "", false)
		a, err := W().NewAddress(label)
		if err != nil {
			return nil, err
		}
		return a.Address, nil
	})
	add("validateaddress", "validateaddress \"address\"\nCheck an address and whether it's yours.", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		h, perr := blockchain.DecodeAddress(strings.TrimSpace(a), s.P.AddrVersion)
		if perr != nil {
			return map[string]any{"isvalid": false, "error": perr.Error()}, nil
		}
		canon := s.addr(h)
		idx, mine := W().Owns(canon)
		res := map[string]any{"isvalid": true, "address": canon, "ismine": mine, "label": W().LabelFor(canon), "network": s.P.Name}
		if mine {
			res["index"] = idx
		}
		return res, nil
	})
	add("sendtoaddress", "sendtoaddress \"address\" amount ( \"memo\" )\nSend VYRN (wallet must be unlocked). Fee: 0.0001 VYRN per transaction.", func(p []json.RawMessage) (any, error) {
		to, err := s.addrParam(p, 0)
		if err != nil {
			return nil, err
		}
		amt, err := amountParam(p, 1)
		if err != nil {
			return nil, err
		}
		memo, _ := rpc.String(p, 2, "", false)
		ids, err := s.sendFrom(W(), to, amt, memo, nil)
		if err != nil {
			return nil, err
		}
		if len(ids) == 1 {
			return ids[0], nil
		}
		return map[string]any{"txid": ids[0], "txids": ids, "note": "paid from several addresses (one transaction each)"}, nil
	})
	add("sendfrom", "sendfrom \"fromaddress\" \"toaddress\" amount ( \"memo\" )\nSend from one specific wallet address (exchanges).", func(p []json.RawMessage) (any, error) {
		from, err := s.addrParam(p, 0)
		if err != nil {
			return nil, err
		}
		to, err := s.addrParam(p, 1)
		if err != nil {
			return nil, err
		}
		amt, err := amountParam(p, 2)
		if err != nil {
			return nil, err
		}
		memo, _ := rpc.String(p, 3, "", false)
		a := s.Chain.Account(from)
		if a.Available()-min(a.Available(), s.Mempool.PendingOut(from)) < amt+s.transferFeeFrom(W().IsQuantum(from), W().IsQuantum(from) && W().DualNow(), memo) {
			return nil, fmt.Errorf("insufficient spendable funds at %s", s.addr(from))
		}
		ids, err := s.sendFrom(W(), to, amt, memo, &from)
		if err != nil {
			return nil, err
		}
		return ids[0], nil
	})
	add("listtransactions", "listtransactions ( count )\nWallet transactions, newest first.", func(p []json.RawMessage) (any, error) {
		c, _ := rpc.Int(p, 0, 100)
		return s.walletTxsOf(W(), int(c)), nil
	})
	add("gettxrelay", "gettxrelay \"txid\"\nHow far a transaction got: confirmed, waiting in the mempool, and what peers said when it was relayed.", func(p []json.RawMessage) (any, error) {
		id, err := hashParam(p, 0)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"txid": id.String(), "confirmed": false, "in_mempool": false}
		if loc, ok := s.Chain.TxLocation(id); ok {
			out["confirmed"], out["height"] = true, loc.Height
		} else if s.Mempool.Get(id) != nil {
			out["in_mempool"] = true
		}
		if st, ok := s.TxRelayStatus(id); ok {
			out["peers_accepted"], out["peers_rejected"], out["last_error"] = st.Accepted, st.Rejected, st.LastError
		} else {
			out["peers_accepted"], out["peers_rejected"] = 0, 0
		}
		out["peers"] = len(s.chainPeers())
		return out, nil
	})
	add("gettransaction", "gettransaction \"txid\"\nAny transaction (confirmed or pending) with confirmations.", func(p []json.RawMessage) (any, error) {
		id, err := hashParam(p, 0)
		if err != nil {
			return nil, err
		}
		v, t, ok := s.findTx(id)
		if !ok {
			return nil, errors.New("no such transaction")
		}
		v.Hex = hex.EncodeToString(t.Bytes())
		res := map[string]any{}
		j, _ := json.Marshal(v)
		_ = json.Unmarshal(j, &res)
		for _, w := range s.walletTxsOf(W(), 0) {
			if w.TxID == v.TxID {
				res["category"], res["net"], res["tx_label"] = w.Category, w.Net, w.TxLabel
			}
		}
		return res, nil
	})
	add("signmessage", "signmessage \"address\" \"message\"\nProve you control an address.", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		msg, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		return W().SignMessage(a, msg)
	})
	add("verifymessage", "verifymessage \"address\" \"signature\" \"message\"", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		sig, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		msg, err := rpc.String(p, 2, "", true)
		if err != nil {
			return nil, err
		}
		return W().VerifyMessage(a, sig, msg)
	})
	add("getaddressqr", "getaddressqr \"address\" ( \"amount\" )\nQR code (SVG) for an address or payment request.", func(p []json.RawMessage) (any, error) {
		h, err := s.addrParam(p, 0)
		if err != nil {
			return nil, err
		}
		text := s.addr(h)
		if amt, _ := rpc.String(p, 1, "", false); amt != "" {
			if _, err := ParseAmount(amt); err != nil {
				return nil, rpc.ParamError{Msg: "amount: " + err.Error()}
			}
			text = "vyrion:" + text + "?amount=" + amt
		}
		svg, err := qr.SVG(text, "#08080F", "#FFFFFF")
		if err != nil {
			return nil, err
		}
		return map[string]string{"svg": svg, "text": text}, nil
	})
}

// WalletMethodsFor are the on-chain wallet methods acting on w (another
// wallet the user opened next to the default one).
func (s *Service) WalletMethodsFor(w *wallet.Wallet) map[string]rpc.Method {
	m := map[string]rpc.Method{}
	s.walletMethods(func(name, help string, fn func(p []json.RawMessage) (any, error)) {
		m[name] = rpc.Method{Help: help, Fn: fn}
	}, func() *wallet.Wallet { return w })
	return m
}
