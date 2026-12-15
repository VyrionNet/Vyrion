package agents

import (
	"context"
	"errors"
	"sync"
	"time"
)

// SIAProgress lets the wallet show what an SIA question is doing while it
// runs (and the words of the answer as the pooled model writes them).
type SIAProgress struct {
	mu      sync.Mutex
	stage   string
	partial string
	done    bool
	ans     *SIAAnswer
	err     string
	t0      time.Time
	cancel  context.CancelFunc
	ended   time.Time
}

func (p *SIAProgress) Stage(s string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.stage = s
	p.mu.Unlock()
}

func (p *SIAProgress) Partial(s string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.partial = s
	p.mu.Unlock()
}

// SIAProgressView is what siaaskstatus returns.
type SIAProgressView struct {
	ID      string     `json:"id"`
	Stage   string     `json:"stage"`
	Partial string     `json:"partial,omitempty"`
	Secs    float64    `json:"secs"`
	Done    bool       `json:"done"`
	Answer  *SIAAnswer `json:"answer,omitempty"`
	Error   string     `json:"error,omitempty"`
}

var siaAsks = struct {
	mu sync.Mutex
	m  map[string]*SIAProgress
}{m: map[string]*SIAProgress{}}

// SIAAskStart runs a question in the background; poll SIAAskStatus.
func (m *Manager) SIAAskStart(a SIAAskArgs) string {
	id := randHex(12)
	ctx, cancel := context.WithTimeout(context.Background(), siaAskBudget)
	p := &SIAProgress{stage: "starting…", t0: time.Now(), cancel: cancel}
	siaAsks.mu.Lock()
	for k, x := range siaAsks.m { // forget old questions
		x.mu.Lock()
		old := x.done && time.Since(x.ended) > 10*time.Minute
		x.mu.Unlock()
		if old {
			delete(siaAsks.m, k)
		}
	}
	siaAsks.m[id] = p
	siaAsks.mu.Unlock()
	a.Progress = p
	go func() {
		defer cancel()
		ans, err := m.SIAAsk(ctx, a)
		p.mu.Lock()
		if p.done { // stopped already
			p.mu.Unlock()
			return
		}
		p.done, p.ended = true, time.Now()
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				p.err = "stopped"
			} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				p.err = "SIA took too long this time (the pool is slow or busy right now); please try again"
			} else {
				p.err = err.Error()
			}
		} else {
			p.ans = &ans
		}
		p.mu.Unlock()
	}()
	return id
}

// SIAAskStatus reports a background question.
func (m *Manager) SIAAskStatus(id string) (SIAProgressView, error) {
	siaAsks.mu.Lock()
	p := siaAsks.m[id]
	siaAsks.mu.Unlock()
	if p == nil {
		return SIAProgressView{}, errors.New("no such question (the node may have restarted)")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	v := SIAProgressView{ID: id, Stage: p.stage, Partial: p.partial, Secs: time.Since(p.t0).Seconds(), Done: p.done, Answer: p.ans, Error: p.err}
	if p.done {
		v.Secs = p.ended.Sub(p.t0).Seconds()
	}
	return v, nil
}

// SIAAskCancel stops a background question. The wallet hears "stopped" at
// once, even if some part of the pool is slow to notice.
func (m *Manager) SIAAskCancel(id string) bool {
	siaAsks.mu.Lock()
	p := siaAsks.m[id]
	siaAsks.mu.Unlock()
	if p == nil {
		return false
	}
	p.cancel()
	p.mu.Lock()
	if !p.done {
		p.done, p.ended, p.err = true, time.Now(), "stopped"
	}
	p.mu.Unlock()
	return true
}

var siaLastStatus = struct {
	sync.Mutex
	m map[*Manager]SIAStatusView
}{m: map[*Manager]SIAStatusView{}}

// SIAStatusQuick is SIAStatus that always answers within d: if the pool or
// this node's worker is busy, the last known status is returned (marked
// stale) so the SIA page and the mining card still load.
func (m *Manager) SIAStatusQuick(d time.Duration) SIAStatusView {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	done := make(chan SIAStatusView, 1)
	go func() {
		defer cancel()
		v := m.SIAStatus(ctx)
		siaLastStatus.Lock()
		siaLastStatus.m[m] = v
		siaLastStatus.Unlock()
		done <- v
	}()
	select {
	case v := <-done:
		return v
	case <-time.After(d + 2*time.Second):
		siaLastStatus.Lock()
		v := siaLastStatus.m[m]
		siaLastStatus.Unlock()
		v.Stale = true
		if v.You.Addr == "" { // nothing known yet: at least this node's own settings
			me := m.siaAddr()
			m.mu.Lock()
			st := m.sia()
			v.You = SIAYou{Addr: m.addr(me), Settings: st.Settings, Price: fmtAmt(st.Settings.PricePer1k), BizMin: fmtAmt(st.Settings.BusinessMin), Served: st.Served, Failed: st.Failed, Billed: fmtAmt(st.Billed)}
			m.mu.Unlock()
			v.MinNodes = siaMinNodes
		}
		m.Log.Warn("SIA: status is taking too long; showing the last known one")
		return v
	}
}
