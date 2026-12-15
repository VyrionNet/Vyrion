package shard

// Fused dot products: multiply a quantized row with float vectors without
// expanding the row first. For the common types this avoids most of the
// per-element work (sub-block minimums are applied once using precomputed sums
// of the input).

// xsums holds, per input vector, the sums of each 32-element group.
func xsums(x [][]float32) [][]float32 {
	out := make([][]float32, len(x))
	for t, v := range x {
		s := make([]float32, len(v)/32)
		for g := range s {
			var a float32
			for _, f := range v[g*32 : g*32+32] {
				a += f
			}
			s[g] = a
		}
		out[t] = s
	}
	return out
}

// nib maps a byte to its two 4-bit values as floats.
var nib [256][2]float32

func init() {
	for i := range nib {
		nib[i] = [2]float32{float32(i & 15), float32(i >> 4)}
	}
}

func hasFused(t uint32) bool {
	return t == TypeQ4_K || t == TypeQ8_0 || t == TypeQ6_K || t == TypeQ5_K || t == TypeQ4_0
}

// fusedRow computes acc[t] = row · x[t] for every input t.
func fusedRow(typ uint32, src []byte, x [][]float32, xs [][]float32, acc []float32) {
	for t := range acc {
		acc[t] = 0
	}
	switch typ {
	case TypeQ8_0:
		nb := len(x[0]) / 32
		for b := 0; b < nb; b++ {
			blk := src[b*34 : b*34+34]
			d := h(blk)
			q := blk[2:34]
			for t, v := range x {
				xv := v[b*32 : b*32+32]
				var s0, s1 float32
				for j := 0; j < 32; j += 2 {
					s0 += float32(int8(q[j])) * xv[j]
					s1 += float32(int8(q[j+1])) * xv[j+1]
				}
				acc[t] += d * (s0 + s1)
			}
		}
	case TypeQ4_0:
		nb := len(x[0]) / 32
		for b := 0; b < nb; b++ {
			blk := src[b*18 : b*18+18]
			d := h(blk)
			q := blk[2:18]
			for t, v := range x {
				xv := v[b*32 : b*32+32]
				var s0, s1 float32
				for j := 0; j < 16; j++ {
					n := &nib[q[j]]
					s0 += n[0] * xv[j]
					s1 += n[1] * xv[j+16]
				}
				acc[t] += d * (s0 + s1 - 8*xs[t][b])
			}
		}
	case TypeQ4_K:
		nb := len(x[0]) / 256
		for b := 0; b < nb; b++ {
			blk := src[b*144 : b*144+144]
			d, dmin := h(blk), h(blk[2:])
			sc := blk[4:16]
			for g := 0; g < 4; g++ {
				s1, m1 := scaleMinK4(2*g, sc)
				s2, m2 := scaleMinK4(2*g+1, sc)
				d1, mm1 := d*float32(s1), dmin*float32(m1)
				d2, mm2 := d*float32(s2), dmin*float32(m2)
				q := blk[16+32*g : 16+32*g+32]
				base := b*256 + g*64
				gi := base / 32
				for t, v := range x {
					xa := v[base : base+32]
					xb := v[base+32 : base+64]
					var sa, sb, sa2, sb2 float32
					for l := 0; l < 32; l += 2 {
						n0, n1 := &nib[q[l]], &nib[q[l+1]]
						sa += n0[0] * xa[l]
						sb += n0[1] * xb[l]
						sa2 += n1[0] * xa[l+1]
						sb2 += n1[1] * xb[l+1]
					}
					acc[t] += d1*(sa+sa2) - mm1*xs[t][gi] + d2*(sb+sb2) - mm2*xs[t][gi+1]
				}
			}
		}
	case TypeQ5_K:
		nb := len(x[0]) / 256
		for b := 0; b < nb; b++ {
			blk := src[b*176 : b*176+176]
			d, dmin := h(blk), h(blk[2:])
			sc := blk[4:16]
			qh := blk[16:48]
			u1, u2 := byte(1), byte(2)
			for g := 0; g < 4; g++ {
				s1, m1 := scaleMinK4(2*g, sc)
				s2, m2 := scaleMinK4(2*g+1, sc)
				d1, mm1 := d*float32(s1), dmin*float32(m1)
				d2, mm2 := d*float32(s2), dmin*float32(m2)
				ql := blk[48+32*g : 48+32*g+32]
				base := b*256 + g*64
				gi := base / 32
				for t, v := range x {
					xa := v[base : base+32]
					xb := v[base+32 : base+64]
					var sa, sb float32
					for l := 0; l < 32; l++ {
						a := ql[l] & 0x0f
						if qh[l]&u1 != 0 {
							a += 16
						}
						c := ql[l] >> 4
						if qh[l]&u2 != 0 {
							c += 16
						}
						sa += float32(a) * xa[l]
						sb += float32(c) * xb[l]
					}
					acc[t] += d1*sa - mm1*xs[t][gi] + d2*sb - mm2*xs[t][gi+1]
				}
				u1 <<= 2
				u2 <<= 2
			}
		}
	case TypeQ6_K:
		nb := len(x[0]) / 256
		for b := 0; b < nb; b++ {
			blk := src[b*210 : b*210+210]
			d := h(blk[208:])
			for half := 0; half < 2; half++ {
				l0, h0, s0 := blk[half*64:half*64+64], blk[128+half*32:128+half*32+32], blk[192+half*8:192+half*8+8]
				base := b*256 + half*128
				for t, v := range x {
					xv := v[base : base+128]
					var r [8]float32 // [quarter*2 + is]
					for l := 0; l < 32; l++ {
						is := l >> 4
						hh := h0[l]
						r[is] += float32(int((l0[l]&0x0f)|(hh&3)<<4)-32) * xv[l]
						r[2+is] += float32(int((l0[l+32]&0x0f)|((hh>>2)&3)<<4)-32) * xv[l+32]
						r[4+is] += float32(int((l0[l]>>4)|((hh>>4)&3)<<4)-32) * xv[l+64]
						r[6+is] += float32(int((l0[l+32]>>4)|((hh>>6)&3)<<4)-32) * xv[l+96]
					}
					var s float32
					for k := 0; k < 4; k++ {
						s += float32(int8(s0[2*k]))*r[2*k] + float32(int8(s0[2*k+1]))*r[2*k+1]
					}
					acc[t] += d * s
				}
			}
		}
	}
}
