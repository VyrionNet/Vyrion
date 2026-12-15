package shard

import (
	"math"
	"math/rand"
)

// Draft guesses the next tokens by "prompt lookup": if the last few tokens
// appeared earlier in the conversation, the tokens that followed them then
// are a good guess now (answers often repeat names, code and phrases from the
// question). The pipeline checks all guesses in one pass, so every correct
// guess saves a full trip through all the nodes.
func Draft(hist []int32, maxDraft int) []int32 {
	n := len(hist)
	for g := 3; g >= 2; g-- {
		if n <= g {
			continue
		}
		tail := hist[n-g:]
		for i := n - g - 1; i >= 0 && i >= n-4096; i-- {
			match := true
			for j := 0; j < g; j++ {
				if hist[i+j] != tail[j] {
					match = false
					break
				}
			}
			if match {
				end := min(i+g+maxDraft, n)
				if end > i+g {
					return append([]int32(nil), hist[i+g:end]...)
				}
			}
		}
	}
	return nil
}

// Sampler picks tokens from candidate lists.
type Sampler struct {
	Temp    float64 // 0 = always the most likely token
	TopP    float64
	Penalty float64 // repetition penalty for recent tokens (1 = none)
	rng     *rand.Rand
}

// NewSampler makes a sampler with a seed (the same seed gives the same answer).
func NewSampler(temp, topP float64, seed int64) *Sampler {
	return &Sampler{Temp: temp, TopP: topP, Penalty: 1.1, rng: rand.New(rand.NewSource(seed))}
}

// Pick chooses one token; recent are tokens to discourage repeating.
func (s *Sampler) Pick(c []Cand, recent map[int32]bool) int32 {
	if len(c) == 0 {
		return -1
	}
	l := make([]float64, len(c))
	for i, x := range c {
		l[i] = float64(x.Logit)
		if recent[x.ID] && s.Penalty > 1 {
			if l[i] > 0 {
				l[i] /= s.Penalty
			} else {
				l[i] *= s.Penalty
			}
		}
	}
	best := 0
	for i := range l {
		if l[i] > l[best] {
			best = i
		}
	}
	if s.Temp <= 0 {
		return c[best].ID
	}
	p := make([]float64, len(l))
	var z float64
	for i := range l {
		p[i] = math.Exp((l[i] - l[best]) / s.Temp)
		z += p[i]
	}
	idx := make([]int, len(p))
	for i := range idx {
		idx[i] = i
	}
	// sort by probability (lists are short)
	for i := 1; i < len(idx); i++ {
		for j := i; j > 0 && p[idx[j]] > p[idx[j-1]]; j-- {
			idx[j], idx[j-1] = idx[j-1], idx[j]
		}
	}
	keep, cum := 0, 0.0
	for _, i := range idx {
		cum += p[i] / z
		keep++
		if s.TopP > 0 && cum >= s.TopP {
			break
		}
	}
	idx = idx[:keep]
	var t float64
	for _, i := range idx {
		t += p[i]
	}
	r := s.rng.Float64() * t
	for _, i := range idx {
		r -= p[i]
		if r <= 0 {
			return c[i].ID
		}
	}
	return c[idx[0]].ID
}
