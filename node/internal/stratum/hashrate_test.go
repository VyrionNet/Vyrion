package stratum

import (
	"math"
	"testing"
	"time"
)

// Every accepted share counts, however many arrive (the old list kept only
// the last 1,000), and a new miner isn't shown at a fraction of its speed.
func TestHashrateCountsAllShares(t *testing.T) {
	c := &conn{}
	now := time.Now()
	start := now.Add(-10 * time.Minute)
	// 6,000 shares of difficulty 1 over 10 minutes = 6000*65536/600 H/s
	for i := 0; i < 6000; i++ {
		c.addWork(start.Add(time.Duration(i)*100*time.Millisecond+time.Second), 1)
	}
	want := 6000.0 * 65536 / 600
	if got := c.hashrate(); math.Abs(got-want)/want > 0.03 {
		t.Fatalf("hashrate %.0f, want ~%.0f", got, want)
	}
	// a miner connected 2 minutes ago, 120 shares: rate over 2 minutes
	c2 := &conn{}
	for i := 0; i < 120; i++ {
		c2.addWork(now.Add(-2*time.Minute+time.Duration(i)*time.Second), 1)
	}
	want = 120.0 * 65536 / 120
	if got := c2.hashrate(); math.Abs(got-want)/want > 0.05 {
		t.Fatalf("new miner %.0f, want ~%.0f", got, want)
	}
	if (&conn{}).hashrate() != 0 {
		t.Fatal("no shares should be 0")
	}
}
