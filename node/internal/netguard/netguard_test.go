package netguard

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestBadAddr(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1",
		"0.0.0.0", "198.18.0.1", "240.0.0.1", "255.255.255.255", "224.0.0.1", "::1", "fe80::1", "fd00::1", "::ffff:127.0.0.1",
		"64:ff9b::7f00:1", "::"} {
		if !BadAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be refused", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "77.216.203.102", "2606:4700:4700::1111", "64:ff9b::101:101"} {
		if BadAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for _, s := range []string{"file:///etc/passwd", "http://localhost:8080", "http://127.0.0.1/", "http://[::1]:9737",
		"http://169.254.169.254/latest/meta-data/", "http://user:pw@example.com", "gopher://x", "http://metadata.google.internal/"} {
		if Check(s) == nil {
			t.Errorf("%s should be refused", s)
		}
	}
	for _, s := range []string{"https://vyrionnet.com:9737", "http://24.115.249.51:9737", "https://example.com/r/abc"} {
		if err := Check(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

func TestClientRefusesLocal(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()
	_, err := Client(5*time.Second, nil).Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "refusing") || hit {
		t.Fatalf("a loopback server was reached: %v", err)
	}
	// A redirect to a local address is refused too (the allowed first hop
	// stands in for a public server).
	allowFirst := true
	red := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer red.Close()
	c := Client(5*time.Second, func() bool { return allowFirst })
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error { allowFirst = false; return CheckURL(r.URL) }
	if _, err := c.Get(red.URL); err == nil {
		t.Fatal("redirect to the metadata address was followed")
	}
	if resp, err := Client(5*time.Second, func() bool { return true }).Get(srv.URL); err != nil || !hit {
		t.Fatalf("allow() should lift the check: %v", err)
	} else {
		resp.Body.Close()
	}
}
