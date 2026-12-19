package altcoin

import (
	"errors"
	"strings"
)

// CashAddr (Bitcoin Cash addresses, "bitcoincash:q..."), as in Bitcoin Cash
// Node src/cashaddr.cpp and src/cashaddrenc.cpp. Types: 0 key (q), 1 script
// (p), 2 token-aware key (z), 3 token-aware script (r); the wallet makes
// type 0 and can pay all four.

func cashPolymod(v []byte) uint64 {
	c := uint64(1)
	for _, d := range v {
		c0 := byte(c >> 35)
		c = ((c & 0x07ffffffff) << 5) ^ uint64(d)
		if c0&0x01 != 0 {
			c ^= 0x98f2bc8e61
		}
		if c0&0x02 != 0 {
			c ^= 0x79b76d99e2
		}
		if c0&0x04 != 0 {
			c ^= 0xf33e5fb3c4
		}
		if c0&0x08 != 0 {
			c ^= 0xae2eabe2a8
		}
		if c0&0x10 != 0 {
			c ^= 0x1e4f43e470
		}
	}
	return c ^ 1
}

func cashExpandPrefix(p string) []byte {
	out := make([]byte, 0, len(p)+1)
	for i := 0; i < len(p); i++ {
		out = append(out, p[i]&0x1f)
	}
	return append(out, 0)
}

// cashEncode makes "prefix:..." for a type and 20-byte hash.
func cashEncode(prefix string, typ byte, hash []byte) string {
	payload, _ := convertBits(append([]byte{typ << 3}, hash...), 8, 5, true) // size code 0 = 160 bits
	v := append(cashExpandPrefix(prefix), payload...)
	v = append(v, 0, 0, 0, 0, 0, 0, 0, 0)
	mod := cashPolymod(v)
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte(':')
	for _, d := range payload {
		b.WriteByte(bech32Charset[d])
	}
	for i := 0; i < 8; i++ {
		b.WriteByte(bech32Charset[(mod>>uint(5*(7-i)))&31])
	}
	return b.String()
}

// cashDecode parses a CashAddr with or without its prefix (the network's
// prefix is assumed when missing). It returns the type and 20-byte hash.
func cashDecode(prefix, s string) (byte, []byte, error) {
	if strings.ToLower(s) != s && strings.ToUpper(s) != s {
		return 0, nil, errors.New("mixed upper and lower case")
	}
	s = strings.ToLower(s)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		if s[:i] != prefix {
			return 0, nil, errors.New("address for another network")
		}
		s = s[i+1:]
	}
	if len(s) < 9 {
		return 0, nil, errors.New("address too short")
	}
	var data []byte
	for i := 0; i < len(s); i++ {
		d := strings.IndexByte(bech32Charset, s[i])
		if d < 0 {
			return 0, nil, errors.New("invalid character")
		}
		data = append(data, byte(d))
	}
	if cashPolymod(append(cashExpandPrefix(prefix), data...)) != 0 {
		return 0, nil, errors.New("address checksum does not match (typo?)")
	}
	raw, err := convertBits(data[:len(data)-8], 5, 8, false)
	if err != nil {
		return 0, nil, err
	}
	if len(raw) != 21 || raw[0]&0x07 != 0 { // only 160-bit hashes
		return 0, nil, errors.New("unsupported address size")
	}
	typ := raw[0] >> 3
	if typ > 3 {
		return 0, nil, errors.New("unknown address type")
	}
	return typ, raw[1:], nil
}
