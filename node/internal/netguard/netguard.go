// Package netguard builds HTTP clients for URLs that come from other people
// (agent hosts, model sources, gossiped peers): they connect only to public
// internet addresses, so a URL cannot make this node reach its own machine,
// its LAN or a cloud metadata service. The check runs when each connection
// is made, on the address actually dialed, so DNS tricks and redirects to a
// private address are refused too.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

var blocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
		"::/128", "::1/128", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// BadIP reports whether ip is not a public unicast internet address.
func BadIP(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return BadAddr(a)
}

// BadAddr is BadIP for netip.Addr.
func BadAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() {
		return true
	}
	for _, p := range blocked {
		if p.Contains(a) {
			return true
		}
	}
	// NAT64 well-known prefix: judge the embedded IPv4 address.
	if a.Is6() {
		b := a.As16()
		if b[0] == 0 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && [8]byte(b[4:12]) == [8]byte{} {
			return BadAddr(netip.AddrFrom4([4]byte(b[12:16])))
		}
	}
	return false
}

// CheckURL refuses anything but an http(s) URL whose host is a name or a
// public address. Names are judged again when dialed.
func CheckURL(u *url.URL) error {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("only http and https addresses are allowed")
	}
	if u.User != nil {
		return errors.New("addresses with a user name are not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("the address has no host")
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return fmt.Errorf("refusing the local address %s", host)
	}
	if a, err := netip.ParseAddr(host); err == nil && BadAddr(a) {
		return fmt.Errorf("refusing the local or private address %s", host)
	}
	return nil
}

// Check parses and checks a URL string.
func Check(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("not a valid address")
	}
	return CheckURL(u)
}

// Client returns an HTTP client that only reaches public addresses, follows
// at most 3 redirects (each checked) and ignores proxy settings from the
// environment. allow, when it returns true, lifts the address checks (tests
// and regtest, or an operator who set an explicit option).
func Client(timeout time.Duration, allow func() bool) *http.Client {
	allowed := func() bool { return allow != nil && allow() }
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			if allowed() {
				return nil
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			a, err := netip.ParseAddr(host)
			if err != nil || BadAddr(a) {
				return fmt.Errorf("refusing to connect to %s (local or private address)", host)
			}
			return nil
		}}
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         d.DialContext,
		TLSHandshakeTimeout: 15 * time.Second,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("too many redirects")
		}
		if allowed() {
			return nil
		}
		return CheckURL(r.URL)
	}}
}

// DialContext is the guarded dialer on its own, for code that builds its
// own transport.
func DialContext(allow func() bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return Client(0, allow).Transport.(*http.Transport).DialContext
}
