package altcoin

import (
	"errors"
	"strings"
)

// Bech32 (BIP 173) and bech32m (BIP 350) segwit addresses, used only to SEND
// to (Litecoin ltc1... addresses). The wallet's own addresses stay legacy
// P2PKH, which is what the swap contracts pay.

const bech32Charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

const (
	bech32Const  = 1
	bech32mConst = 0x2bc830a3
)

func bech32Polymod(values []byte) uint32 {
	gen := [5]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
	chk := uint32(1)
	for _, v := range values {
		b := chk >> 25
		chk = (chk&0x1ffffff)<<5 ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (b>>uint(i))&1 == 1 {
				chk ^= gen[i]
			}
		}
	}
	return chk
}

func hrpExpand(hrp string) []byte {
	out := make([]byte, 0, len(hrp)*2+1)
	for i := 0; i < len(hrp); i++ {
		out = append(out, hrp[i]>>5)
	}
	out = append(out, 0)
	for i := 0; i < len(hrp); i++ {
		out = append(out, hrp[i]&31)
	}
	return out
}

// bech32Decode returns the hrp, the 5-bit data (without checksum) and which
// checksum constant it carries.
func bech32Decode(s string) (string, []byte, uint32, error) {
	if len(s) > 90 {
		return "", nil, 0, errors.New("address too long")
	}
	if strings.ToLower(s) != s && strings.ToUpper(s) != s {
		return "", nil, 0, errors.New("mixed upper and lower case")
	}
	s = strings.ToLower(s)
	pos := strings.LastIndexByte(s, '1')
	if pos < 1 || pos+7 > len(s) {
		return "", nil, 0, errors.New("not a bech32 address")
	}
	hrp := s[:pos]
	for i := 0; i < len(hrp); i++ {
		if hrp[i] < 33 || hrp[i] > 126 {
			return "", nil, 0, errors.New("invalid character")
		}
	}
	var data []byte
	for i := pos + 1; i < len(s); i++ {
		d := strings.IndexByte(bech32Charset, s[i])
		if d < 0 {
			return "", nil, 0, errors.New("invalid bech32 character")
		}
		data = append(data, byte(d))
	}
	c := bech32Polymod(append(hrpExpand(hrp), data...))
	if c != bech32Const && c != bech32mConst {
		return "", nil, 0, errors.New("address checksum does not match (typo?)")
	}
	return hrp, data[:len(data)-6], c, nil
}

func bech32Encode(hrp string, data []byte, constant uint32) string {
	values := append(hrpExpand(hrp), data...)
	values = append(values, 0, 0, 0, 0, 0, 0)
	mod := bech32Polymod(values) ^ constant
	var b strings.Builder
	b.WriteString(hrp)
	b.WriteByte('1')
	for _, d := range data {
		b.WriteByte(bech32Charset[d])
	}
	for i := 0; i < 6; i++ {
		b.WriteByte(bech32Charset[(mod>>uint(5*(5-i)))&31])
	}
	return b.String()
}

func convertBits(data []byte, from, to uint, pad bool) ([]byte, error) {
	acc, bits := uint32(0), uint(0)
	maxv := uint32(1)<<to - 1
	var out []byte
	for _, v := range data {
		if uint32(v)>>from != 0 {
			return nil, errors.New("invalid data")
		}
		acc = acc<<from | uint32(v)
		bits += from
		for bits >= to {
			bits -= to
			out = append(out, byte(acc>>bits&maxv))
		}
	}
	if pad {
		if bits > 0 {
			out = append(out, byte(acc<<(to-bits)&maxv))
		}
	} else if bits >= from || acc<<(to-bits)&maxv != 0 {
		return nil, errors.New("invalid padding")
	}
	return out, nil
}

// decodeSegwit decodes a segwit address for hrp: witness version and program.
func decodeSegwit(hrp, addr string) (byte, []byte, error) {
	h, data, c, err := bech32Decode(addr)
	if err != nil {
		return 0, nil, err
	}
	if h != hrp {
		return 0, nil, errors.New("address for another network")
	}
	if len(data) < 1 {
		return 0, nil, errors.New("empty address")
	}
	ver := data[0]
	if ver > 16 {
		return 0, nil, errors.New("invalid witness version")
	}
	prog, err := convertBits(data[1:], 5, 8, false)
	if err != nil {
		return 0, nil, err
	}
	if len(prog) < 2 || len(prog) > 40 {
		return 0, nil, errors.New("invalid witness program length")
	}
	if ver == 0 && len(prog) != 20 && len(prog) != 32 {
		return 0, nil, errors.New("invalid version-0 program length")
	}
	if (ver == 0 && c != bech32Const) || (ver != 0 && c != bech32mConst) {
		return 0, nil, errors.New("wrong checksum type for this witness version")
	}
	return ver, prog, nil
}

// encodeSegwit is the reverse (tests and display).
func encodeSegwit(hrp string, ver byte, prog []byte) string {
	d, _ := convertBits(prog, 8, 5, true)
	c := uint32(bech32Const)
	if ver != 0 {
		c = bech32mConst
	}
	return bech32Encode(hrp, append([]byte{ver}, d...), c)
}
