package tlsmux

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSamePortHTTPAndHTTPS(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS() // just to get a certificate
	cert := ts.TLS.Certificates[0]
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	ts.Close()

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	var have *tls.Config
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello "+r.URL.Path) })}
	go srv.Serve(Listener(ln, func() *tls.Config { return have }))
	defer srv.Close()
	addr := ln.Addr().String()
	get := func(c *http.Client, u string) (string, error) {
		resp, err := c.Get(u)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b), nil
	}
	tc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com"}}}
	if s, err := get(http.DefaultClient, "http://"+addr+"/a"); err != nil || s != "hello /a" {
		t.Fatal(s, err)
	}
	if _, err := get(tc, "https://"+addr+"/b"); err == nil {
		t.Fatal("https without a certificate")
	}
	have = &tls.Config{Certificates: []tls.Certificate{cert}}
	if s, err := get(tc, "https://"+addr+"/b"); err != nil || s != "hello /b" {
		t.Fatal(s, err)
	}
	if s, err := get(http.DefaultClient, "http://"+addr+"/c"); err != nil || s != "hello /c" {
		t.Fatal(s, err)
	}
}
