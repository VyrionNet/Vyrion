package pool

import (
	"sort"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// Public views for the RPC and the website. They never include miners' IP
// addresses.

func units(v uint64) string { return blockchain.FormatUnits(v) }

func (p *Pool) netLocked() (netDiff, netHash float64) {
	netDiff = stratumDiff(p.d.Chain.NextBits())
	return netDiff, netDiff * 65536 / float64(p.d.Chain.P.TargetSpacing)
}

// windowLocked is each miner's work in the current PPLNS window.
func (p *Pool) windowLocked(netDiff float64) (map[blockchain.AddrHash]float64, float64) {
	w := map[blockchain.AddrHash]float64{}
	window := p.cfg.WindowFactor * netDiff
	var total float64
	for i := len(p.shares) - 1; i >= 0 && total < window; i-- {
		d := p.shares[i].D
		if total+d > window {
			d = window - total
		}
		w[p.shares[i].A] += d
		total += d
	}
	return w, total
}

func (p *Pool) roundView(r *Round, tip uint64) map[string]any {
	confs := uint64(0)
	if tip >= r.Height {
		confs = tip - r.Height + 1
	}
	return map[string]any{"height": r.Height, "hash": r.Hash, "reward": units(r.Reward), "fee": units(r.Fee),
		"status": r.Status, "confirmations": confs, "matures_at": r.Height + p.cfg.Maturity, "found": r.Found,
		"finder": r.Finder, "effort": r.Effort, "miners": len(r.Credits)}
}

func (p *Pool) payoutView(x *Payout) map[string]any {
	return map[string]any{"txid": x.TxID, "to": x.To, "amount": units(x.Amount), "tx_fee": units(x.TxFee),
		"status": x.Status, "time": x.Created, "height": x.Height}
}

// Info is the pool overview (getpoolinfo, /api/v1/pool).
func (p *Pool) Info() map[string]any {
	st := p.d.Stats()
	p.mu.Lock()
	defer p.mu.Unlock()
	tip := p.d.Chain.Height()
	netDiff, netHash := p.netLocked()
	miners := map[string]bool{}
	for _, w := range st.Workers {
		miners[w.Address] = true
	}
	share := 0.0
	if netHash > 0 {
		share = st.HashrateEst / netHash
	}
	effort := 0.0
	if netDiff > 0 {
		effort = p.st.RoundWork / netDiff
	}
	blocks := []map[string]any{}
	found, orphaned := 0, 0
	for i := len(p.st.Rounds) - 1; i >= 0; i-- {
		r := p.st.Rounds[i]
		if r.Status == "orphaned" {
			orphaned++
		}
		found++
		if len(blocks) < 50 {
			blocks = append(blocks, p.roundView(r, tip))
		}
	}
	payouts := []map[string]any{}
	for i := len(p.st.Payouts) - 1; i >= 0 && len(payouts) < 50; i-- {
		payouts = append(payouts, p.payoutView(p.st.Payouts[i]))
	}
	var due, immature uint64
	for _, v := range p.st.Balances {
		due += v
	}
	for _, r := range p.st.Rounds {
		if r.Status == "immature" {
			immature += r.Reward
		}
	}
	hist := make([]map[string]any, 0, len(p.history))
	for _, h := range p.history {
		hist = append(hist, map[string]any{"t": h.T, "hashrate": h.Hashrate, "miners": h.Miners, "workers": h.Workers})
	}
	lastFound := int64(0)
	if n := len(p.st.Rounds); n > 0 {
		lastFound = p.st.Rounds[n-1].Found
	}
	out := map[string]any{
		"url": p.cfg.URL, "pool_address": p.addr(p.Addr), "fee_percent": p.cfg.FeePercent, "fee_address": p.addr(p.cfg.FeeAddr),
		"payout_scheme": "PPLNS", "window_factor": p.cfg.WindowFactor, "min_payout": units(p.cfg.MinPayout),
		"payout_every_seconds": int(p.cfg.PayEvery / time.Second), "maturity_blocks": p.cfg.Maturity,
		"hashrate": st.HashrateEst, "miners": len(miners), "workers": len(st.Workers),
		"network_hashrate": netHash, "network_difficulty": netDiff, "network_share": share, "height": tip,
		"expected_blocks_per_day": share * 86400 / float64(p.d.Chain.P.TargetSpacing),
		"round":                   map[string]any{"effort": effort, "since": p.st.RoundFrom, "last_found": lastFound},
		"blocks_found":            found, "blocks_orphaned": orphaned, "blocks": blocks, "payouts": payouts,
		"paid_total": units(p.st.PaidTotal), "fees_total": units(p.st.FeeTotal), "miners_paid": len(p.st.Paid),
		"balances_due": units(due), "immature_rewards": units(immature), "history": hist,
	}
	if p.alert != "" {
		out["alert"] = p.alert
	}
	return out
}

// Miner is one miner's view (getpoolminer, /api/v1/pool/miner/{address}).
func (p *Pool) Miner(a blockchain.AddrHash) map[string]any {
	st := p.d.Stats()
	addr := p.addr(a)
	p.mu.Lock()
	defer p.mu.Unlock()
	tip := p.d.Chain.Height()
	netDiff, _ := p.netLocked()
	var rate float64
	workers := []map[string]any{}
	for _, w := range st.Workers {
		if w.Address != addr {
			continue
		}
		rate += w.Hashrate
		workers = append(workers, map[string]any{"name": w.Name, "hashrate": w.Hashrate, "accepted": w.Accepted,
			"rejected": w.Rejected, "last_share": w.LastShare.Unix(), "difficulty": w.Difficulty, "blocks": w.Blocks})
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i]["name"].(string) < workers[j]["name"].(string) })
	win, total := p.windowLocked(netDiff)
	part := 0.0
	if total > 0 {
		part = win[a] / total
	}
	var immature uint64
	credits := []map[string]any{}
	for i := len(p.st.Rounds) - 1; i >= 0; i-- {
		r := p.st.Rounds[i]
		v, ok := r.Credits[addr]
		if !ok {
			continue
		}
		if r.Status == "immature" {
			immature += v
		}
		if len(credits) < 30 {
			credits = append(credits, map[string]any{"height": r.Height, "hash": r.Hash, "amount": units(v), "status": r.Status,
				"confirmations": tip - r.Height + 1, "found": r.Found})
		}
	}
	payouts := []map[string]any{}
	var pending uint64
	for i := len(p.st.Payouts) - 1; i >= 0; i-- {
		x := p.st.Payouts[i]
		if x.To != addr {
			continue
		}
		if x.Status == "pending" {
			pending += x.Amount
		}
		if len(payouts) < 30 {
			payouts = append(payouts, p.payoutView(x))
		}
	}
	hist := append([]float64{}, p.minerH[a]...)
	return map[string]any{"address": addr, "hashrate": rate, "workers": workers, "window_share": part,
		"estimated_next_block": units(uint64(part * float64(p.lastRewardLocked()) * (1 - p.cfg.FeePercent/100))),
		"immature":             units(immature), "balance": units(p.st.Balances[addr]), "pending_payout": units(pending),
		"paid": units(p.st.Paid[addr]), "min_payout": units(p.cfg.MinPayout), "credits": credits, "payouts": payouts,
		"history": hist, "history_every_seconds": int(historyEvery / time.Second)}
}

func (p *Pool) lastRewardLocked() uint64 {
	if n := len(p.st.Rounds); n > 0 {
		return p.st.Rounds[n-1].Reward
	}
	return 0
}
