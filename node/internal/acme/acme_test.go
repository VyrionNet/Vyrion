package acme

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// challtest publishes TXT records in Pebble's test DNS server.
type challtest struct{ base string }

func (c challtest) SetTXT(ctx context.Context, domain, value string) error {
	b, _ := json.Marshal(map[string]string{"host": "_acme-challenge." + domain + ".", "value": value})
	_, err := http.Post(c.base+"/set-txt", "application/json", bytes.NewReader(b))
	return err
}
func (c challtest) ClearTXT(ctx context.Context, domain string) error {
	b, _ := json.Marshal(map[string]string{"host": "_acme-challenge." + domain + "."})
	_, err := http.Post(c.base+"/clear-txt", "application/json", bytes.NewReader(b))
	return err
}

// TestPebble gets a real certificate from Pebble (Let's Encrypt's test CA)
// through the DNS-01 challenge. PEBBLE_DIR = a pebble source checkout with
// built pebble and pebble-challtestsrv in PEBBLE_DIR/../bin.
func TestPebble(t *testing.T) {
	dir := os.Getenv("PEBBLE_DIR")
	if dir == "" {
		t.Skip("PEBBLE_DIR not set")
	}
	bin := filepath.Join(dir, "..", "bin")
	cts := exec.Command(filepath.Join(bin, "pebble-challtestsrv"), "-dnsserver", ":18053", "-management", ":18055", "-http01", "", "-https01", "", "-tlsalpn01", "", "-doh", "")
	if err := cts.Start(); err != nil {
		t.Fatal(err)
	}
	defer cts.Process.Kill()
	pb := exec.Command(filepath.Join(bin, "pebble"), "-config", "test/config/pebble-config.json", "-dnsserver", "127.0.0.1:18053")
	pb.Dir = dir
	pb.Env = append(os.Environ(), "PEBBLE_VA_NOSLEEP=1", "PEBBLE_WFE_NONCEREJECT=0")
	if err := pb.Start(); err != nil {
		t.Fatal(err)
	}
	defer pb.Process.Kill()
	time.Sleep(time.Second)
	ca, _ := os.ReadFile(filepath.Join(dir, "test/certs/pebble.minica.pem"))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	hc := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	for i := 0; i < 50; i++ {
		if _, err := hc.Get("https://127.0.0.1:14000/dir"); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	m := &Manager{Dir: t.TempDir(), Directory: "https://127.0.0.1:14000/dir", Domain: "mynode.duckdns.org", DNS: challtest{"http://127.0.0.1:18055"},
		HTTP: hc, Wait: 100 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	if !m.Ready() {
		t.Fatal("not ready")
	}
	c, _ := m.GetCertificate(nil)
	leaf, _ := x509.ParseCertificate(c.Certificate[0])
	if leaf.VerifyHostname("mynode.duckdns.org") != nil {
		t.Fatal("wrong name")
	}
	// a second manager loads it from disk; the account key is reused
	m2 := &Manager{Dir: m.Dir, Domain: m.Domain}
	if err := m2.Load(); err != nil || !m2.Ready() {
		t.Fatal(err)
	}
	t.Logf("certificate for %v until %v", leaf.DNSNames, leaf.NotAfter)
	// a name we don't control fails cleanly
	bad := &Manager{Dir: t.TempDir(), Directory: "https://127.0.0.1:14000/dir", Domain: "other.duckdns.org", DNS: nopDNS{}, HTTP: hc, Wait: 10 * time.Millisecond}
	if err := bad.Renew(ctx); err == nil {
		t.Fatal("certificate without the DNS record")
	}
}

type nopDNS struct{}

func (nopDNS) SetTXT(context.Context, string, string) error { return nil }
func (nopDNS) ClearTXT(context.Context, string) error       { return nil }

// DuckDNS's update API as documented (www.duckdns.org/spec.jsp).
func TestDuckDNSCalls(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Query().Get("token") != "tok" {
			w.Write([]byte("KO"))
			return
		}
		w.Write([]byte("OK"))
	}))
	defer srv.Close()
	d := &DuckDNS{Name: "mynode", Token: "tok", Base: srv.URL}
	ctx := context.Background()
	if err := d.SetTXT(ctx, d.Domain(), "abc"); err != nil {
		t.Fatal(err)
	}
	if err := d.ClearTXT(ctx, d.Domain()); err != nil {
		t.Fatal(err)
	}
	if err := d.SetIP(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := (&DuckDNS{Name: "mynode", Token: "bad", Base: srv.URL}).SetIP(ctx, ""); err == nil {
		t.Fatal("KO accepted")
	}
	j := strings.Join(got, "\n")
	for _, want := range []string{"domains=mynode", "txt=abc", "clear=true"} {
		if !strings.Contains(j, want) {
			t.Fatalf("missing %s in %s", want, j)
		}
	}
	_ = pem.Decode
}
