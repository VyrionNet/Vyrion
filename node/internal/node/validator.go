package node

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"net/url"

	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/reports"
	"github.com/vyrion-network/vyrion-node/internal/work"
)

// ProbTolerance allows small floating-point differences between GPUs.
const ProbTolerance = 0.02

// draw returns a deterministic pseudo-random value in [0,1) from parts.
// Seeded with the validator's own identity, so miners can't predict which of
// their jobs a given validator will check.
func draw(parts ...string) float64 {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	return float64(binary.BigEndian.Uint64(sum[:8])>>11) / float64(1<<53)
}

// SpotCheck re-runs `checks` random positions of a transcript on our own
// model. The miner decoded greedily, so at every position its token must be
// our top candidate with (nearly) the same probability.
func SpotCheck(ctx context.Context, b inference.Backend, t work.Transcript, checks int, seed string) error {
	if len(t.Tokens) == 0 {
		return nil
	}
	promptIDs, err := b.Tokenize(ctx, t.Prompt)
	if err != nil {
		return fmt.Errorf("tokenize: %w", err)
	}
	if checks > len(t.Tokens) {
		checks = len(t.Tokens)
	}
	seen := map[int]bool{}
	for i := 0; len(seen) < checks && i < checks*8; i++ {
		pos := int(draw(seed, t.JobID, fmt.Sprint(i)) * float64(len(t.Tokens)))
		if seen[pos] {
			continue
		}
		seen[pos] = true
		ids := make([]int, 0, len(promptIDs)+pos)
		ids = append(ids, promptIDs...)
		for _, tk := range t.Tokens[:pos] {
			ids = append(ids, tk.ID)
		}
		top, err := b.Next(ctx, ids)
		if err != nil {
			return fmt.Errorf("model: %w", err) // our problem, not proof of fraud
		}
		if len(top) == 0 {
			return fmt.Errorf("model returned no candidates")
		}
		got := t.Tokens[pos]
		if top[0].ID != got.ID {
			return &FraudError{Pos: pos, Reason: fmt.Sprintf("token %d, expected %d", got.ID, top[0].ID)}
		}
		if math.Abs(top[0].P-got.P) > ProbTolerance {
			return &FraudError{Pos: pos, Reason: fmt.Sprintf("probability %.4f, expected %.4f", got.P, top[0].P)}
		}
	}
	return nil
}

// FraudError means the miner's output provably doesn't come from the model.
type FraudError struct {
	Pos    int
	Reason string
}

func (e *FraudError) Error() string { return fmt.Sprintf("position %d: %s", e.Pos, e.Reason) }

// EvaluateEpoch checks every known miner's work for a finished epoch.
func (n *Node) EvaluateEpoch(ctx context.Context, epoch int64) *EpochResult {
	res := &EpochResult{Epoch: epoch, Unix: n.Now().Unix()}
	for _, p := range n.Peers() {
		if p.Hello == nil || p.Hello.Role != "miner" {
			continue
		}
		v := n.evaluateMiner(ctx, p, epoch)
		if v.Receipts > 0 || v.Failed {
			res.Miners = append(res.Miners, v)
		}
	}
	return res
}

func (n *Node) evaluateMiner(ctx context.Context, p Peer, epoch int64) MinerVerdict {
	v := MinerVerdict{NodeID: p.Hello.NodeID, Principal: p.Hello.Principal}
	var receipts []work.Receipt
	if err := n.getJSON(ctx, fmt.Sprintf("%s/p2p/receipts?epoch=%d", p.URL, epoch), &receipts); err != nil {
		v.Reason = "unreachable: " + err.Error()
		return v
	}
	seen := map[string]bool{}
	var valid []work.Receipt
	for _, r := range receipts {
		if seen[r.JobID] || r.MinerID != p.Hello.NodeID || r.Epoch != epoch ||
			r.ModelID != n.Backend.ModelID() || !r.Verify() {
			continue
		}
		seen[r.JobID] = true
		valid = append(valid, r)
	}
	v.Receipts = len(valid)
	if len(valid) == 0 {
		return v
	}

	// Sample receipts; always at least one per miner per epoch.
	var sample []work.Receipt
	best, bestDraw := 0, 2.0
	for i, r := range valid {
		d := draw(n.ID.ID, r.JobID)
		if d < n.Cfg.SampleRate {
			sample = append(sample, r)
		}
		if d < bestDraw {
			best, bestDraw = i, d
		}
	}
	if len(sample) == 0 {
		sample = append(sample, valid[best])
	}
	v.Sampled = len(sample)

	for _, r := range sample {
		var t work.Transcript
		if err := n.getJSON(ctx, fmt.Sprintf("%s/p2p/transcript?job=%s", p.URL, url.QueryEscape(r.JobID)), &t); err != nil {
			v.Failed, v.Reason = true, "withheld transcript for job "+r.JobID
			return v
		}
		if err := r.Matches(t); err != nil {
			v.Failed, v.Reason = true, "transcript does not match receipt: "+err.Error()
			return v
		}
		if err := SpotCheck(ctx, n.Backend, t, n.Cfg.SpotChecks, n.ID.ID); err != nil {
			if _, fraud := err.(*FraudError); fraud {
				v.Failed, v.Reason = true, "spot-check failed: "+err.Error()
				return v
			}
			// Our own model failed: abstain on this miner rather than accuse it.
			v.Reason = "abstained: " + err.Error()
			v.Units = 0
			return v
		}
	}
	for _, r := range valid {
		v.Units += uint64(r.NumTokens)
	}
	return v
}

// ValidateAndSubmit evaluates an epoch and sends the report to the chain.
func (n *Node) ValidateAndSubmit(ctx context.Context, epoch int64) *EpochResult {
	res := n.EvaluateEpoch(ctx, epoch)
	rep := reports.Report{Epoch: epoch, Unix: res.Unix}
	for _, m := range res.Miners {
		if m.Principal == "" {
			continue // miner hasn't registered a principal; can't be paid
		}
		if m.Failed {
			rep.Failed = append(rep.Failed, m.Principal)
		} else if m.Units > 0 {
			rep.Units = append(rep.Units, reports.Units{Principal: m.Principal, NodeID: m.NodeID, Units: m.Units})
		}
	}
	if err := n.Chain.Submit(ctx, rep); err != nil {
		res.Error = err.Error()
		n.Log.Error("report submission failed", "epoch", epoch, "err", err)
	} else {
		res.Submitted = true
		n.Log.Info("epoch report submitted", "epoch", epoch, "miners", len(res.Miners), "chain", n.Chain.Name())
	}
	n.mu.Lock()
	n.validated[epoch] = res
	n.mu.Unlock()
	return res
}
