package chainnode

import (
	"net"
	"net/http"
	"runtime"
	"sync"
	"time"
)

// intake limits how much block and transaction checking one sender can make
// this node do: a token bucket per IP address, and a cap on how many
// candidates are checked at once (proof-of-work and signature checks cost
// CPU even when the candidate turns out invalid). The limits are far above
// what an honest peer sends, even one pushing a long run of blocks.
type intake struct {
	rate, burst float64
	sem         chan struct{}

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newIntake(rate, burst float64, parallel int) *intake {
	return &intake{rate: rate, burst: burst, sem: make(chan struct{}, max(parallel, 1)), buckets: map[string]*bucket{}}
}

func remoteIP(r *http.Request) string {
	if ip, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return ip
	}
	return r.RemoteAddr
}

// allow takes one token for ip.
func (l *intake) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > time.Minute || len(l.buckets) > 50_000 {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 5*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[ip]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[ip] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// enter waits (up to 5 s) for a checking slot. done must be called after.
func (l *intake) enter(r *http.Request) (done func(), ok bool) {
	t := time.NewTimer(5 * time.Second)
	defer t.Stop()
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem }, true
	case <-r.Context().Done():
		return nil, false
	case <-t.C:
		return nil, false
	}
}

// guard wraps h with the limits.
func (l *intake) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !l.allow(remoteIP(r), time.Now()) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests, slow down"})
			return
		}
		done, ok := l.enter(r)
		if !ok {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "busy, retry"})
			return
		}
		defer done()
		h(w, r)
	}
}

func defaultBlockIntake() *intake { return newIntake(50, 500, runtime.NumCPU()) }
func defaultTxIntake() *intake    { return newIntake(100, 1000, 2*runtime.NumCPU()) }
