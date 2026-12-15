package acme

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DuckDNS is a free dynamic-DNS service: a name like NAME.duckdns.org whose
// address and TXT record the owner's token can set. One-time setup: sign in
// at duckdns.org, add a name, copy the token.
type DuckDNS struct {
	Name   string // without .duckdns.org
	Token  string
	Base   string // default https://www.duckdns.org (tests change it)
	Client *http.Client
}

// Domain is the full name.
func (d *DuckDNS) Domain() string { return d.Name + ".duckdns.org" }

func (d *DuckDNS) call(ctx context.Context, q url.Values) error {
	base := d.Base
	if base == "" {
		base = "https://www.duckdns.org"
	}
	q.Set("domains", d.Name)
	q.Set("token", d.Token)
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/update?"+q.Encode(), nil)
	c := d.Client
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if !strings.HasPrefix(strings.TrimSpace(string(b)), "OK") {
		return errors.New("DuckDNS refused the update (check the name and token)")
	}
	return nil
}

// SetTXT publishes the challenge (DuckDNS has one TXT record per name).
func (d *DuckDNS) SetTXT(ctx context.Context, _ string, value string) error {
	return d.call(ctx, url.Values{"txt": {value}})
}

// ClearTXT removes it.
func (d *DuckDNS) ClearTXT(ctx context.Context, _ string) error {
	return d.call(ctx, url.Values{"txt": {""}, "clear": {"true"}})
}

// SetIP points the name at ip ("" = the address the request comes from).
func (d *DuckDNS) SetIP(ctx context.Context, ip string) error {
	return d.call(ctx, url.Values{"ip": {ip}})
}

// Manager keeps a valid certificate for one name: it loads a saved one,
// renews it a month before it expires, and serves it to the TLS listener.
type Manager struct {
	Dir       string // where account.key and the certificate are kept
	Directory string // ACME directory (default Let's Encrypt)
	Domain    string
	DNS       DNS
	UpdateIP  func(ctx context.Context) error // keep the name pointing here (optional)
	HTTP      *http.Client                    // for the ACME server
	Wait      time.Duration
	Log       *slog.Logger

	mu      sync.Mutex
	cert    *tls.Certificate
	leaf    *x509.Certificate
	state   string
	lastErr string
}

// Status is shown in the wallet.
type Status struct {
	Domain  string `json:"domain"`
	State   string `json:"state"` // getting | ready | error
	Expires int64  `json:"expires,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (m *Manager) paths() (string, string) {
	return filepath.Join(m.Dir, m.Domain+".crt"), filepath.Join(m.Dir, m.Domain+".key")
}

// Load reads a saved certificate.
func (m *Manager) Load() error {
	cp, kp := m.paths()
	c, err := tls.LoadX509KeyPair(cp, kp)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return err
	}
	if leaf.VerifyHostname(m.Domain) != nil {
		return errors.New("saved certificate is for another name")
	}
	m.mu.Lock()
	m.cert, m.leaf, m.state = &c, leaf, "ready"
	m.mu.Unlock()
	return nil
}

// GetCertificate is for tls.Config.
func (m *Manager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cert == nil {
		return nil, errors.New("no certificate yet")
	}
	return m.cert, nil
}

// Ready: a valid certificate is loaded.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cert != nil && time.Now().Before(m.leaf.NotAfter)
}

// Status reports progress.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{Domain: m.Domain, State: m.state, Error: m.lastErr}
	if m.leaf != nil {
		s.Expires = m.leaf.NotAfter.Unix()
	}
	if s.State == "" {
		s.State = "getting"
	}
	return s
}

// Renew gets a new certificate now.
func (m *Manager) Renew(ctx context.Context) error {
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	kp := filepath.Join(m.Dir, "account.key")
	var c Client
	if b, err := os.ReadFile(kp); err == nil {
		c.Key, _ = DecodeKey(b)
	}
	if c.Key == nil {
		k, err := NewKey()
		if err != nil {
			return err
		}
		c.Key = k
		if err := os.WriteFile(kp, EncodeKey(k), 0o600); err != nil {
			return err
		}
	}
	c.Directory, c.HTTP, c.Wait = m.Directory, m.HTTP, m.Wait
	if c.Directory == "" {
		c.Directory = LetsEncrypt
	}
	cert, key, err := c.Obtain(ctx, m.Domain, m.DNS)
	if err != nil {
		return err
	}
	cp, kpath := m.paths()
	if err := os.WriteFile(kpath, key, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(cp, cert, 0o644); err != nil {
		return err
	}
	return m.Load()
}

// Run keeps the certificate valid (and the name pointing here) until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	if m.Log == nil {
		m.Log = slog.Default()
	}
	_ = m.Load()
	backoff := time.Minute
	lastIP := time.Time{}
	for {
		if m.UpdateIP != nil && time.Since(lastIP) > 30*time.Minute {
			if err := m.UpdateIP(ctx); err != nil {
				m.Log.Warn("https: updating the name's address", "err", err)
			} else {
				lastIP = time.Now()
			}
		}
		m.mu.Lock()
		need := m.leaf == nil || time.Until(m.leaf.NotAfter) < 30*24*time.Hour
		m.mu.Unlock()
		if need {
			m.mu.Lock()
			if m.cert == nil {
				m.state = "getting"
			}
			m.mu.Unlock()
			cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			err := m.Renew(cctx)
			cancel()
			m.mu.Lock()
			if err != nil {
				m.lastErr = err.Error()
				if m.cert == nil {
					m.state = "error"
				}
			} else {
				m.lastErr = ""
				backoff = time.Minute
			}
			m.mu.Unlock()
			if err != nil {
				m.Log.Warn("https: getting a certificate", "domain", m.Domain, "err", err)
				backoff = min(backoff*2, 6*time.Hour)
			} else {
				m.Log.Info("https: certificate ready", "domain", m.Domain, "expires", m.Status().Expires)
			}
		}
		wait := time.Hour
		if need && m.lastErrSet() {
			wait = backoff
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (m *Manager) lastErrSet() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastErr != ""
}
