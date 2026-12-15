package agents

import (
	"testing"
	"time"
)

// A forward holds its session's lock for the whole computation and takes the
// worker lock inside it. The janitor (closing idle sessions) must not wait
// for a session lock while holding the worker lock, or both stop forever:
// SIA questions hang and the SIA page and mining card never load.
func TestShardJanitorNoDeadlock(t *testing.T) {
	w := newWorld(t)
	a := w.node(t)
	r := a.m.shardrt()
	s := &shardSess{id: "busy"}
	s.lastNs.Store(time.Now().UnixNano())
	old := &shardSess{id: "idle"}
	old.lastNs.Store(time.Now().Add(-2 * shardIdle).UnixNano())
	r.mu.Lock()
	r.sessions = map[string]*shardSess{s.id: s, old.id: old}
	r.mu.Unlock()

	s.mu.Lock() // a forward is computing
	done := make(chan struct{})
	go func() { a.m.shardJanitor(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the janitor waited for a busy session")
	}
	got := make(chan struct{})
	go func() { // the forward takes the worker lock (to count tokens, or to close)
		r.mu.Lock()
		r.tokens++
		r.mu.Unlock()
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock: the forward could not take the worker lock")
	}
	s.mu.Unlock()
	r.mu.Lock()
	_, busy := r.sessions["busy"]
	_, idle := r.sessions["idle"]
	r.mu.Unlock()
	if !busy || idle {
		t.Fatalf("janitor kept/closed the wrong sessions: busy=%v idle=%v", busy, idle)
	}
	// the status always answers quickly, even while the worker lock is held
	r.mu.Lock()
	t0 := time.Now()
	v := a.m.SIAStatusQuick(500 * time.Millisecond)
	r.mu.Unlock()
	if time.Since(t0) > 5*time.Second || !v.Stale || v.MinNodes == 0 {
		t.Fatalf("status while busy: %+v after %v", v.Stale, time.Since(t0))
	}
	// and Stop answers at once
	id := a.m.SIAAskStart(SIAAskArgs{Prompt: "hello"})
	a.m.SIAAskCancel(id)
	if st, _ := a.m.SIAAskStatus(id); !st.Done || st.Error != "stopped" {
		t.Fatalf("stop: %+v", st)
	}
}
