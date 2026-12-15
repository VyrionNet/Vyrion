// Package qr is a small QR Code encoder (byte mode, error correction level M,
// versions 1-10: up to 213 bytes), enough for wallet addresses. Output: SVG.
package qr

import (
	"errors"
	"fmt"
	"strings"
)

// Per version (index 1..10), level M: total codewords, EC codewords per block,
// and the data-block layout (group1 count, group1 size, group2 count).
var (
	totalCodewords = [11]int{0, 26, 44, 70, 100, 134, 172, 196, 242, 292, 346}
	ecPerBlock     = [11]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26}
	blocks         = [11][3]int{{}, {1, 16, 0}, {1, 28, 0}, {1, 44, 0}, {2, 32, 0}, {2, 43, 0}, {4, 27, 0}, {4, 31, 0}, {2, 38, 2}, {3, 36, 2}, {4, 43, 1}}
	alignPos       = [11][]int{{}, {}, {6, 18}, {6, 22}, {6, 26}, {6, 30}, {6, 34}, {6, 22, 38}, {6, 24, 42}, {6, 26, 46}, {6, 28, 50}}
)

func dataCapacity(v int) int {
	b := blocks[v]
	return b[0]*b[1] + b[2]*(b[1]+1)
}

// ---- Reed-Solomon over GF(256), polynomial 0x11D ----------------------------

var gfExp [512]byte
var gfLog [256]byte

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

// ECCodewords computes n Reed-Solomon error-correction codewords for data.
func ECCodewords(data []byte, n int) []byte {
	gen := []byte{1}
	for i := 0; i < n; i++ { // gen *= (x - a^i)
		next := make([]byte, len(gen)+1)
		for j, c := range gen {
			next[j] ^= c
			next[j+1] ^= gfMul(c, gfExp[i])
		}
		gen = next
	}
	rem := make([]byte, n)
	for _, d := range data {
		factor := d ^ rem[0]
		copy(rem, rem[1:])
		rem[n-1] = 0
		for j := 0; j < n; j++ {
			rem[j] ^= gfMul(gen[j+1], factor)
		}
	}
	return rem
}

// ---- encoding ------------------------------------------------------------------

type bitBuf struct{ bits []bool }

func (b *bitBuf) put(v, n int) {
	for i := n - 1; i >= 0; i-- {
		b.bits = append(b.bits, (v>>i)&1 == 1)
	}
}

func codewords(text []byte) (int, []byte, error) {
	v := 0
	for ver := 1; ver <= 10; ver++ {
		countBits := 8
		if ver >= 10 {
			countBits = 16
		}
		if 4+countBits+8*len(text) <= dataCapacity(ver)*8 {
			v = ver
			break
		}
	}
	if v == 0 {
		return 0, nil, errors.New("text too long for a QR code (max 213 bytes)")
	}
	countBits := 8
	if v >= 10 {
		countBits = 16
	}
	var b bitBuf
	b.put(0b0100, 4)
	b.put(len(text), countBits)
	for _, c := range text {
		b.put(int(c), 8)
	}
	capBits := dataCapacity(v) * 8
	for i := 0; i < 4 && len(b.bits) < capBits; i++ {
		b.bits = append(b.bits, false)
	}
	for len(b.bits)%8 != 0 {
		b.bits = append(b.bits, false)
	}
	data := make([]byte, 0, dataCapacity(v))
	for i := 0; i < len(b.bits); i += 8 {
		var x byte
		for j := 0; j < 8; j++ {
			if b.bits[i+j] {
				x |= 1 << (7 - j)
			}
		}
		data = append(data, x)
	}
	for pad := byte(0xEC); len(data) < dataCapacity(v); {
		data = append(data, pad)
		if pad == 0xEC {
			pad = 0x11
		} else {
			pad = 0xEC
		}
	}
	// Split into blocks, add EC, interleave.
	bl := blocks[v]
	var dataBlocks, ecBlocks [][]byte
	off := 0
	for g := 0; g < 2; g++ {
		count, size := bl[0], bl[1]
		if g == 1 {
			count, size = bl[2], bl[1]+1
		}
		for i := 0; i < count; i++ {
			blk := data[off : off+size]
			off += size
			dataBlocks = append(dataBlocks, blk)
			ecBlocks = append(ecBlocks, ECCodewords(blk, ecPerBlock[v]))
		}
	}
	out := make([]byte, 0, totalCodewords[v])
	for i := 0; i < bl[1]+1; i++ {
		for _, blk := range dataBlocks {
			if i < len(blk) {
				out = append(out, blk[i])
			}
		}
	}
	for i := 0; i < ecPerBlock[v]; i++ {
		for _, blk := range ecBlocks {
			out = append(out, blk[i])
		}
	}
	return v, out, nil
}

// ---- matrix ----------------------------------------------------------------------

type matrix struct {
	size int
	mod  [][]bool
	fn   [][]bool
}

func newMatrix(v int) *matrix {
	s := 17 + 4*v
	m := &matrix{size: s, mod: make([][]bool, s), fn: make([][]bool, s)}
	for i := range m.mod {
		m.mod[i] = make([]bool, s)
		m.fn[i] = make([]bool, s)
	}
	return m
}

func (m *matrix) setFn(x, y int, dark bool) {
	m.mod[y][x] = dark
	m.fn[y][x] = true
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (m *matrix) finder(cx, cy int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			x, y := cx+dx, cy+dy
			if x >= 0 && x < m.size && y >= 0 && y < m.size {
				d := max(abs(dx), abs(dy))
				m.setFn(x, y, d != 2 && d != 4)
			}
		}
	}
}

func (m *matrix) alignment(cx, cy int) {
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			m.setFn(cx+dx, cy+dy, max(abs(dx), abs(dy)) != 1)
		}
	}
}

func (m *matrix) formatBits(mask int) {
	data := (0 << 3) | mask // level M = 00
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return (bits>>i)&1 == 1 }
	for i := 0; i <= 5; i++ {
		m.setFn(8, i, bit(i))
	}
	m.setFn(8, 7, bit(6))
	m.setFn(8, 8, bit(7))
	m.setFn(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		m.setFn(14-i, 8, bit(i))
	}
	for i := 0; i < 8; i++ {
		m.setFn(m.size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		m.setFn(8, m.size-15+i, bit(i))
	}
	m.setFn(8, m.size-8, true) // dark module
}

func (m *matrix) versionBits(v int) {
	if v < 7 {
		return
	}
	rem := v
	for i := 0; i < 12; i++ {
		rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
	}
	bits := v<<12 | rem
	for i := 0; i < 18; i++ {
		dark := (bits>>i)&1 == 1
		a, b := m.size-11+i%3, i/3
		m.setFn(a, b, dark)
		m.setFn(b, a, dark)
	}
}

func (m *matrix) functionPatterns(v int) {
	for i := 0; i < m.size; i++ {
		m.setFn(6, i, i%2 == 0)
		m.setFn(i, 6, i%2 == 0)
	}
	m.finder(3, 3)
	m.finder(m.size-4, 3)
	m.finder(3, m.size-4)
	pos := alignPos[v]
	for i, a := range pos {
		for j, b := range pos {
			if (i == 0 && j == 0) || (i == 0 && j == len(pos)-1) || (i == len(pos)-1 && j == 0) {
				continue // overlaps a finder
			}
			m.alignment(a, b)
		}
	}
	m.formatBits(0) // reserve; real bits drawn after masking
	m.versionBits(v)
}

func (m *matrix) place(data []byte) {
	i := 0
	for right := m.size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < m.size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := ((right + 1) & 2) == 0
				y := vert
				if upward {
					y = m.size - 1 - vert
				}
				if !m.fn[y][x] && i < len(data)*8 {
					m.mod[y][x] = (data[i>>3]>>(7-(i&7)))&1 == 1
					i++
				}
			}
		}
	}
}

func maskBit(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	default:
		return ((x+y)%2+x*y%3)%2 == 0
	}
}

func (m *matrix) applyMask(mask int) {
	for y := 0; y < m.size; y++ {
		for x := 0; x < m.size; x++ {
			if !m.fn[y][x] && maskBit(mask, x, y) {
				m.mod[y][x] = !m.mod[y][x]
			}
		}
	}
}

// penalty implements rules 1 (runs), 2 (2x2 blocks) and 4 (balance). Any
// mask yields a valid code; the score only picks a more readable one.
func (m *matrix) penalty() int {
	p := 0
	run := func(get func(i, j int) bool) {
		for i := 0; i < m.size; i++ {
			n := 1
			for j := 1; j < m.size; j++ {
				if get(i, j) == get(i, j-1) {
					n++
				} else {
					if n >= 5 {
						p += n - 2
					}
					n = 1
				}
			}
			if n >= 5 {
				p += n - 2
			}
		}
	}
	run(func(i, j int) bool { return m.mod[i][j] })
	run(func(i, j int) bool { return m.mod[j][i] })
	dark := 0
	for y := 0; y < m.size; y++ {
		for x := 0; x < m.size; x++ {
			if m.mod[y][x] {
				dark++
			}
			if x+1 < m.size && y+1 < m.size {
				c := m.mod[y][x]
				if c == m.mod[y][x+1] && c == m.mod[y+1][x] && c == m.mod[y+1][x+1] {
					p += 3
				}
			}
		}
	}
	total := m.size * m.size
	k := abs(dark*20-total*10) / total
	return p + k*10
}

// Encode returns the module grid (true = dark) for text.
func Encode(text string) ([][]bool, error) {
	v, data, err := codewords([]byte(text))
	if err != nil {
		return nil, err
	}
	best, bestScore := -1, 0
	var bestM *matrix
	for mask := 0; mask < 8; mask++ {
		m := newMatrix(v)
		m.functionPatterns(v)
		m.place(data)
		m.applyMask(mask)
		m.formatBits(mask)
		if s := m.penalty(); best < 0 || s < bestScore {
			best, bestScore, bestM = mask, s, m
		}
	}
	return bestM.mod, nil
}

// SVG renders text as a QR code with a 4-module quiet zone.
func SVG(text string, dark, light string) (string, error) {
	g, err := Encode(text)
	if err != nil {
		return "", err
	}
	n := len(g) + 8
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="QR code">`, n, n)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="%s"/><path fill="%s" d="`, n, n, light, dark)
	for y, row := range g {
		for x, on := range row {
			if on {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}
