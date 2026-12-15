package blockchain

import (
	"encoding/hex"
	"testing"
)

// RFC 7914 section 12 test vectors.
func TestScryptRFC7914(t *testing.T) {
	cases := []struct {
		pass, salt string
		n, r, p    int
		want       string
	}{
		{"", "", 16, 1, 1, "77d6576238657b203b19ca42c18a0497f16b4844e3074ae8dfdffa3fede21442fcd0069ded0948f8326a753a0fc81f17e8d3e0fb2e0d3628cf35e20c38d18906"},
		{"password", "NaCl", 1024, 8, 16, "fdbabe1c9d3472007856e7190d01e9fe7c6ad7cbc8237830e77376634b3731622eaf30d92e22a3886ff109279d9830dac727afb94a83ee6d8360cbdfa2cc0640"},
	}
	for _, c := range cases {
		got := hex.EncodeToString(Scrypt([]byte(c.pass), []byte(c.salt), c.n, c.r, c.p, 64))
		if got != c.want {
			t.Fatalf("scrypt(%q,%q,%d,%d,%d)\n got %s\nwant %s", c.pass, c.salt, c.n, c.r, c.p, got, c.want)
		}
	}
}

func BenchmarkPoWHash(b *testing.B) {
	h := make([]byte, 80)
	for i := 0; i < b.N; i++ {
		h[76] = byte(i)
		PoWHash(h)
	}
}
