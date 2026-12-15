package blockchain

import (
	"math/big"
	"strings"
	"testing"
	"time"
)

// The window LWMA uses for the next block (oldest first).
func lwmaWindow(c *Chain) ([]int64, []uint32) {
	n := c.P.LWMAWindow + 1
	var times []int64
	var bits []uint32
	for x := c.best; x != nil && len(times) < n; x = x.Parent {
		times = append([]int64{int64(x.Header.Time)}, times...)
		bits = append([]uint32{x.Header.Bits}, bits...)
	}
	return times, bits
}

// Consensus 4: blocks below LWMANoCapHeight keep the 6-minute limit, blocks
// from it on don't, and a block using the wrong rule is rejected either way.
func TestLWMANoCapActivation(t *testing.T) {
	ensureRegtestGenesis()
	p := *Regtest
	p.NoRetarget = false
	p.LWMANoCapHeight = 80
	c, err := Open(&p, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(p.GenesisTime, 0)
	c.Now = func() time.Time { return now }
	mine := func(gap time.Duration) *Block {
		t.Helper()
		now = now.Add(gap)
		b := c.MineBlock(aliceA, nil, 1<<24)
		if b == nil {
			t.Fatal("mining failed")
		}
		if ok, err := c.ProcessBlock(b.Bytes()); !ok || err != nil {
			t.Fatalf("block %d rejected: %v", c.Height()+1, err)
		}
		return b
	}
	// Fast blocks raise the difficulty above the minimum, so the rules differ.
	for c.Height() < 77 {
		mine(2 * time.Second)
	}
	mine(45 * time.Minute) // block 78: a long gap, like hashrate leaving

	// A block with the given bits at the next height: accepted or not.
	try := func(bits uint32) error {
		now = now.Add(2 * time.Second)
		b := c.MineBlock(aliceA, nil, 1<<24)
		b.Header.Bits = bits
		mineHeader(b)
		_, err := c.ProcessBlock(b.Bytes())
		return err
	}
	for _, h := range []uint64{79, 80, 81} {
		times, bits := lwmaWindow(c)
		capped, open := NextBits(&p, times, bits), lwma(&p, times, bits, false)
		if capped == open {
			t.Fatalf("height %d: test window does not separate the rules", h)
		}
		want, wrong := capped, open
		if h >= p.LWMANoCapHeight {
			want, wrong = open, capped
			// without the limit the long gap lowers the difficulty more
			if CompactToBig(open).Cmp(CompactToBig(capped)) <= 0 {
				t.Fatalf("height %d: no-limit target %08x not easier than %08x", h, open, capped)
			}
		}
		if c.NextBits() != want {
			t.Fatalf("height %d: template bits %08x, want %08x", h, c.NextBits(), want)
		}
		if err := try(wrong); err == nil || !strings.Contains(err.Error(), "difficulty bits") {
			t.Fatalf("height %d: block with the other rule's bits: %v", h, err)
		}
		if err := try(want); err != nil {
			t.Fatalf("height %d: correct block rejected: %v", h, err)
		}
		if c.Height() != h {
			t.Fatalf("height %d, chain at %d", h, c.Height())
		}
	}
}

// Mainnet: the limit stays for every block before 20,000 (all blocks mined so
// far validate exactly as before) and is gone from 20,000 on.
func TestMainnetNoCapHeight(t *testing.T) {
	if Mainnet.LWMANoCapHeight != 20_000 || Testnet.LWMANoCapHeight != 0 || ConsensusVersion < 4 {
		t.Fatalf("mainnet %d testnet %d consensus %d", Mainnet.LWMANoCapHeight, Testnet.LWMANoCapHeight, ConsensusVersion)
	}
	times, bits := []int64{}, []uint32{}
	ts := int64(0)
	for i := 0; i <= Mainnet.LWMAWindow; i++ {
		if i == 40 {
			ts += 4 * 3600 // one very slow block
		} else {
			ts += 60
		}
		times, bits = append(times, ts), append(bits, 0x1d0fffff)
	}
	old := NextBits(Mainnet, times, bits)
	for _, h := range []uint64{1, 6_700, 19_999} {
		if NextBitsAt(Mainnet, h, times, bits) != old {
			t.Fatalf("height %d changed", h)
		}
	}
	nw := NextBitsAt(Mainnet, 20_000, times, bits)
	if nw == old || new(big.Int).Set(CompactToBig(nw)).Cmp(CompactToBig(old)) <= 0 {
		t.Fatalf("from 20,000: %08x vs old %08x", nw, old)
	}
}
