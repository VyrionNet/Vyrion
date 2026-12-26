package chainnode

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// Notify hooks (as in Bitcoin Core): blocknotify runs a command whenever the
// best block changes, walletnotify when a wallet transaction is first seen
// (pending) and again when it is first confirmed. "%s" in the command is
// replaced by the block hash or transaction id. The commands come from the
// node's own config file; they run through the system shell, at most four at
// a time, each for at most two minutes.

const notifyMaxSeen = 200_000

func (s *Service) notifyLoop(ctx context.Context) {
	if s.WalletNotify == "" && s.BlockNotify == "" {
		return
	}
	kick := make(chan struct{}, 1)
	s.Chain.OnNewTip(func(*blockchain.Block) {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	sem := make(chan struct{}, 4)
	run := func(cmd, arg string) {
		line := strings.ReplaceAll(cmd, "%s", arg) // arg is hex: safe in a shell
		go func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			c, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			var x *exec.Cmd
			if runtime.GOOS == "windows" {
				x = exec.CommandContext(c, "cmd", "/C", line)
			} else {
				x = exec.CommandContext(c, "sh", "-c", line)
			}
			if out, err := x.CombinedOutput(); err != nil && s.Log != nil {
				s.Log.Warn("notify command failed", "cmd", line, "err", err, "output", strings.TrimSpace(string(out)))
			}
		}()
	}
	seen := map[blockchain.Hash]uint8{} // 1 = notified pending, 2 = notified confirmed
	tip := s.Chain.Tip()
	last := tip // blocks up to here are done
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-t.C:
		}
		if len(seen) > notifyMaxSeen {
			clear(seen)
		}
		now := s.Chain.Tip()
		var mine map[blockchain.AddrHash]uint32
		if s.WalletNotify != "" && s.Wallet != nil {
			mine = s.Wallet.Hashes()
		}
		if now.Hash != tip.Hash {
			tip = now
			if s.BlockNotify != "" {
				run(s.BlockNotify, now.Hash.String())
			}
			// back to the best chain if our last block was reorganized away
			for last != nil && !s.Chain.IsMain(last.Hash) {
				last = last.Parent
			}
			from := uint64(0)
			if last != nil {
				from = last.Height + 1
			}
			if now.Height >= from && now.Height-from > 1000 { // catching up after a long sync: notify only the newest
				from = now.Height - 1000
			}
			for h := from; mine != nil && h <= now.Height; h++ {
				n := s.Chain.NodeAt(h)
				if n == nil {
					break
				}
				b, err := s.Chain.Block(n.Hash)
				if err != nil {
					continue
				}
				for _, tx := range b.Txs {
					if id := tx.ID(); seen[id] < 2 && s.touchesWallet(tx, mine) {
						seen[id] = 2
						run(s.WalletNotify, id.String())
					}
				}
			}
			last = now
		}
		for _, tx := range s.Mempool.All() {
			if mine == nil {
				break
			}
			if id := tx.ID(); seen[id] == 0 && s.touchesWallet(tx, mine) {
				seen[id] = 1
				run(s.WalletNotify, id.String())
			}
		}
	}
}
