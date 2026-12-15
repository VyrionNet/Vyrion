package agents

import (
	"context"
	"testing"
	"time"
)

// Free time waits for the engine instead of timing out in its queue, and
// learning lets a waiting free-time thought go first.
func TestAIGateOrder(t *testing.T) {
	m := &Manager{}
	h := &hosted{}
	ctx := context.Background()
	learnDone := m.aiLearn(ctx, h) // learning is using the engine
	got := make(chan time.Time, 1)
	go func() {
		rel, ok := m.aiLife(ctx, h, time.Minute)
		if !ok {
			t.Error("free time gave up")
			return
		}
		got <- time.Now()
		time.Sleep(300 * time.Millisecond)
		rel()
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-got:
		t.Fatal("free time ran while learning held the engine")
	default:
	}
	learnStart := make(chan time.Time, 1)
	go func() { // a new learning request must wait for the free-time thought
		time.Sleep(50 * time.Millisecond)
		defer m.aiLearn(ctx, h)()
		learnStart <- time.Now()
	}()
	time.Sleep(100 * time.Millisecond)
	learnDone()
	lifeAt := <-got
	if l := <-learnStart; l.Before(lifeAt) {
		t.Fatal("learning jumped ahead of the waiting free-time thought")
	}
	// work never waits; a free-time wait can be cancelled (hired)
	done := m.aiWork(h)
	cctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if _, ok := m.aiLife(cctx, h, time.Minute); ok {
		t.Fatal("free time ran during work")
	}
	done()
	if m.gate.active != 0 || m.gate.lifeWait != 0 || m.gate.lifeOn {
		t.Fatalf("gate not released: %+v", m.gate.active)
	}
}

// A reorg resets the world index while its lock is held; the reset must keep
// the (held) mutex and the scanning flag intact.
func TestWorldResetKeepsLock(t *testing.T) {
	w := &worldIndex{}
	w.reset()
	w.scanning.Store(true)
	w.height = 9
	w.mu.Lock()
	w.reset()
	w.mu.Unlock() // the old reset replaced the mutex: "unlock of unlocked mutex"
	if !w.scanning.Load() || w.height != 0 || w.byID == nil {
		t.Fatal("bad reset")
	}
}
