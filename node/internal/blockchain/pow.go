package blockchain

import "math/big"

// CompactToBig decodes Bitcoin's compact "bits" target encoding.
func CompactToBig(c uint32) *big.Int {
	mant := int64(c & 0x007fffff)
	exp := uint(c >> 24)
	n := big.NewInt(mant)
	if exp <= 3 {
		n.Rsh(n, 8*(3-exp))
	} else {
		n.Lsh(n, 8*(exp-3))
	}
	if c&0x00800000 != 0 {
		n.Neg(n)
	}
	return n
}

// BigToCompact encodes a target in compact form.
func BigToCompact(n *big.Int) uint32 {
	if n.Sign() == 0 {
		return 0
	}
	b := n.Bytes()
	exp := uint32(len(b))
	var mant uint32
	if exp <= 3 {
		mant = uint32(new(big.Int).Lsh(n, 8*uint(3-exp)).Uint64())
	} else {
		mant = uint32(new(big.Int).Rsh(n, 8*uint(exp-3)).Uint64())
	}
	if mant&0x00800000 != 0 {
		mant >>= 8
		exp++
	}
	return exp<<24 | mant
}

// HashToBig reads a hash as a little-endian 256-bit number (Bitcoin rule).
func HashToBig(h Hash) *big.Int {
	r := make([]byte, 32)
	for i := 0; i < 32; i++ {
		r[i] = h[31-i]
	}
	return new(big.Int).SetBytes(r)
}

// Work is the expected number of hashes for a target: 2^256 / (target+1).
func Work(bits uint32) *big.Int {
	t := CompactToBig(bits)
	if t.Sign() <= 0 {
		return big.NewInt(0)
	}
	num := new(big.Int).Lsh(big.NewInt(1), 256)
	return num.Div(num, t.Add(t, big.NewInt(1)))
}

// diff1 = 0x00000000FFFF << 208 (Bitcoin difficulty 1).
var diff1 = new(big.Int).Lsh(big.NewInt(0xFFFF), 208)

// Difficulty in Bitcoin units (diff1 / target).
func Difficulty(bits uint32) float64 {
	t := CompactToBig(bits)
	if t.Sign() <= 0 {
		return 0
	}
	f, _ := new(big.Rat).SetFrac(diff1, t).Float64()
	return f
}

// NextBits is Zawy's LWMA-1 difficulty algorithm (per-block adjustment,
// resistant to hashrate swings that hurt small coins). times/targets are the
// timestamps and bits of the last N+1 blocks, oldest first. Each solve time
// is limited to 6 target spacings (the launch rule; see NextBitsAt).
func NextBits(p *Params, times []int64, bits []uint32) uint32 {
	return lwma(p, times, bits, true)
}

// NextBitsAt is the difficulty for a block at height: from
// p.LWMANoCapHeight on, solve times are not limited.
func NextBitsAt(p *Params, height uint64, times []int64, bits []uint32) uint32 {
	return lwma(p, times, bits, p.LWMANoCapHeight == 0 || height < p.LWMANoCapHeight)
}

func lwma(p *Params, times []int64, bits []uint32, capSolve bool) uint32 {
	n := p.LWMAWindow
	if len(times) < n+1 {
		return p.PowLimitBits
	}
	times = times[len(times)-(n+1):]
	bits = bits[len(bits)-(n+1):]
	t := p.TargetSpacing
	k := int64(n) * int64(n+1) * t / 2
	var weighted int64
	sumTarget := new(big.Int)
	prev := times[0]
	for i := 1; i <= n; i++ {
		ts := times[i]
		if ts <= prev {
			ts = prev + 1 // monotonic timestamps defeat time-warp tricks
		}
		solve := ts - prev
		if capSolve && solve > 6*t {
			solve = 6 * t
		}
		prev = ts
		weighted += solve * int64(i)
		sumTarget.Add(sumTarget, CompactToBig(bits[i]))
	}
	if weighted < k/10 {
		weighted = k / 10
	}
	next := new(big.Int).Div(sumTarget, big.NewInt(int64(n)))
	next.Mul(next, big.NewInt(weighted))
	next.Div(next, big.NewInt(k))
	if limit := p.PowLimit(); next.Cmp(limit) > 0 {
		next = limit
	}
	return BigToCompact(next)
}
