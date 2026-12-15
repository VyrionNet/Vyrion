package agents

// Sharing the node's AI engine. The local engine answers one request at a
// time, so requests queue. Work (chats, jobs) always goes straight in; free
// time waits until the engine is idle and only then starts its time limit, so
// it is never "timed out" just for standing in the queue; internet learning
// lets a waiting free-time thought go first. Agents with their own model
// server are not gated.

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

type aiGate struct {
	mu       sync.Mutex
	work     int // the owner's work and paid chats (subset of active)
	active   int // requests running on the node's engine
	lifeWait int // free-time thoughts waiting for it
	lifeOn   bool
	ticking  atomic.Bool // the free-time scheduler is running
}

const gatePoll = 500 * time.Millisecond

// aiWork marks a work request on the node's engine (never waits).
func (m *Manager) aiWork(h *hosted) func() {
	if m.hasOwnModel(h) {
		return func() {}
	}
	g := &m.gate
	g.mu.Lock()
	g.active++
	g.work++
	g.mu.Unlock()
	return func() { g.mu.Lock(); g.active--; g.work--; g.mu.Unlock() }
}

// aiSIA: a job for the SIA pool. It lets this node's own work finish first
// (up to a minute), then runs; free time and learning wait for it.
func (m *Manager) aiSIA(ctx context.Context) func() {
	g := &m.gate
	deadline := time.Now().Add(time.Minute)
	for {
		g.mu.Lock()
		if g.work == 0 || time.Now().After(deadline) || ctx.Err() != nil {
			g.active++
			g.mu.Unlock()
			return func() { g.mu.Lock(); g.active--; g.mu.Unlock() }
		}
		g.mu.Unlock()
		sleepCtx(ctx, gatePoll)
	}
}

// aiLearn waits (up to 3 minutes) while a free-time thought is waiting or
// running, then marks a learning request.
func (m *Manager) aiLearn(ctx context.Context, h *hosted) func() {
	if m.hasOwnModel(h) {
		return func() {}
	}
	g := &m.gate
	deadline := time.Now().Add(3 * time.Minute)
	for {
		g.mu.Lock()
		if (g.lifeWait == 0 && !g.lifeOn) || time.Now().After(deadline) || ctx.Err() != nil {
			g.active++
			g.mu.Unlock()
			return func() { g.mu.Lock(); g.active--; g.mu.Unlock() }
		}
		g.mu.Unlock()
		sleepCtx(ctx, gatePoll)
	}
}

// aiLife waits until the node's engine is idle (one free-time thought at a
// time) and returns a release func, or false when ctx ends or maxWait passes.
func (m *Manager) aiLife(ctx context.Context, h *hosted, maxWait time.Duration) (func(), bool) {
	if m.hasOwnModel(h) {
		return func() {}, true
	}
	g := &m.gate
	g.mu.Lock()
	g.lifeWait++
	g.mu.Unlock()
	deadline := time.Now().Add(maxWait)
	for {
		g.mu.Lock()
		if g.active == 0 && !g.lifeOn {
			g.lifeWait--
			g.lifeOn = true
			g.active++
			g.mu.Unlock()
			return func() { g.mu.Lock(); g.lifeOn = false; g.active--; g.mu.Unlock() }, true
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			g.lifeWait--
			g.mu.Unlock()
			return nil, false
		}
		g.mu.Unlock()
		sleepCtx(ctx, gatePoll)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
