package explorer

import (
	"embed"
	"math/rand/v2"
	"sync"
	"time"
)

//go:embed site
var site embed.FS

// ---- per-IP token buckets

type bucket struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	mu    sync.Mutex
	rate  float64 // tokens per second
	burst float64
	m     map[string]*bucket
	sweep time.Time
}

func newLimiter(rate, burst float64) *limiter {
	return &limiter{rate: rate, burst: burst, m: map[string]*bucket{}}
}

func (l *limiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.sweep) > time.Minute || len(l.m) > 100_000 { // forget idle clients
		for k, b := range l.m {
			if now.Sub(b.last) > 5*time.Minute {
				delete(l.m, k)
			}
		}
		l.sweep = now
	}
	b := l.m[ip]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.m[ip] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// ---- small response cache

type entry struct {
	b   []byte
	exp time.Time
}

type cache struct {
	mu  sync.Mutex
	max int
	m   map[string]entry
}

func newCache(max int) *cache { return &cache{max: max, m: map[string]entry{}} }

func (c *cache) get(k string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || time.Now().After(e.exp) {
		return nil, false
	}
	return e.b, true
}

func (c *cache) put(k string, b []byte, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= c.max {
		now := time.Now()
		for key, e := range c.m {
			if now.After(e.exp) {
				delete(c.m, key)
			}
		}
		for key := range c.m { // still full: drop a few at random
			if len(c.m) < c.max*9/10 {
				break
			}
			if rand.IntN(2) == 0 {
				delete(c.m, key)
			}
		}
	}
	c.m[k] = entry{b: b, exp: time.Now().Add(ttl)}
}
