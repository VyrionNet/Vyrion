package node

import (
	"context"
	"time"
)

// Run drives background work until ctx is cancelled:
//   - peer discovery every 30s
//   - validators: report each finished epoch once (after a short settle delay)
//   - miners: prune work older than RetainEpochs
func (n *Node) Run(ctx context.Context) {
	n.RefreshPeers(ctx)
	peerTick := time.NewTicker(30 * time.Second)
	defer peerTick.Stop()
	fastPeers := time.NewTicker(5 * time.Second)
	defer fastPeers.Stop()

	every := time.Duration(n.Cfg.EpochSecs) * time.Second / 6
	if every > 30*time.Second {
		every = 30 * time.Second
	}
	if every < time.Second {
		every = time.Second
	}
	workTick := time.NewTicker(every)
	defer workTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-peerTick.C:
			n.RefreshPeers(ctx)
		case <-fastPeers.C:
			// Until we have a peer, retry quickly (seed may have started after us).
			if len(n.ActivePeerURLs()) == 0 {
				n.RefreshPeers(ctx)
			}
		case <-workTick.C:
			n.Tick(ctx)
		}
	}
}

// SettleSecs gives miners' last receipts time to land before validating.
const SettleSecs = 10

// Tick performs one round of periodic work (exposed for tests).
func (n *Node) Tick(ctx context.Context) {
	now := n.Now().Unix()
	cur := n.Cfg.Epoch(now)
	switch n.Cfg.Role {
	case "miner":
		n.Store.Prune(cur)
	case "validator":
		// Validate every finished epoch in the lookback window that has
		// settled and isn't done yet, oldest first.
		settle := int64(SettleSecs)
		if half := n.Cfg.EpochSecs / 2; half < settle {
			settle = half
		}
		refreshed := false
		for target := cur - ValidatorLookback; target < cur; target++ {
			if target < 0 {
				continue
			}
			epochEnd := n.Cfg.GenesisUnix + (target+1)*n.Cfg.EpochSecs
			if now < epochEnd+settle {
				continue
			}
			if _, done := n.Validated(target); done {
				continue
			}
			if !refreshed {
				n.RefreshPeers(ctx) // see miners that joined since the last refresh
				refreshed = true
			}
			n.ValidateAndSubmit(ctx, target)
		}
	}
}

// ValidatorLookback is how many past epochs a validator will still report
// (covers restarts and slow settles; miners retain work for RetainEpochs).
const ValidatorLookback = 3
