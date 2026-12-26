package agents

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

// the matcher before 0.23.2 (exponential on many '*'), as a reference
func globPrefixOld(p, s string, anchored bool) bool {
	for len(p) > 0 {
		if p[0] == '*' {
			for len(p) > 0 && p[0] == '*' {
				p = p[1:]
			}
			if p == "" {
				return true
			}
			for i := 0; i <= len(s); i++ {
				if globPrefixOld(p, s[i:], anchored) {
					return true
				}
			}
			return false
		}
		if s == "" || s[0] != p[0] {
			return false
		}
		p, s = p[1:], s[1:]
	}
	return !anchored || s == ""
}

func TestRobotsMatchSameAsBefore(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	pick := func(alpha string, n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteByte(alpha[r.Intn(len(alpha))])
		}
		return b.String()
	}
	for i := 0; i < 20000; i++ {
		p, s, a := pick("ab*/", r.Intn(7)), pick("ab/", r.Intn(9)), r.Intn(2) == 0
		if globPrefix(p, s, a) != globPrefixOld(p, s, a) {
			t.Fatalf("pattern %q path %q anchored %v: %v, was %v", p, s, a, globPrefix(p, s, a), globPrefixOld(p, s, a))
		}
	}
	for _, c := range []struct {
		pat, path string
		want      bool
	}{{"/private", "/private/x", true}, {"/*.pdf$", "/a/b.pdf", true}, {"/*.pdf$", "/a/b.pdfx", false}, {"/a*b", "/acb/z", true}, {"/", "/", true}} {
		if robotsMatch(c.pat, c.path) != c.want {
			t.Errorf("%q vs %q", c.pat, c.path)
		}
	}
}

func TestRobotsMatchFastOnManyStars(t *testing.T) {
	pat := strings.Repeat("*a", 40) + "b$"
	path := "/" + strings.Repeat("a", 2000)
	start := time.Now()
	if robotsMatch(pat, path) {
		t.Fatal("should not match")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}
