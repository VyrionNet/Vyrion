package acme

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Service is a node's own https address, set up once with a DuckDNS name and
// token (kept in DIR/config.json, readable only by the node's user).
type Service struct {
	Dir       string
	Log       *slog.Logger
	Directory string       // ACME directory (default Let's Encrypt)
	DuckBase  string       // DuckDNS API (tests)
	HTTP      *http.Client // for the ACME server (tests)
	Wait      int          // seconds to let the TXT record spread (0 = 30)

	mu     sync.Mutex
	cfg    Config
	mgr    *Manager
	cancel context.CancelFunc
	ctx    context.Context
}

// Config is what the owner entered.
type Config struct {
	Name  string `json:"name"` // DuckDNS name without .duckdns.org
	Token string `json:"token"`
}

var (
	reDuckName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	reDuckToken = regexp.MustCompile(`^[0-9a-fA-F-]{20,64}$`)
)

func (s *Service) path() string { return filepath.Join(s.Dir, "config.json") }

// Start loads the saved settings and keeps the certificate fresh until ctx ends.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	if b, err := os.ReadFile(s.path()); err == nil {
		_ = json.Unmarshal(b, &s.cfg)
	}
	s.mu.Unlock()
	s.restart()
}

func (s *Service) restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.cancel, s.mgr = nil, nil
	}
	if s.cfg.Name == "" || s.ctx == nil {
		return
	}
	d := &DuckDNS{Name: s.cfg.Name, Token: s.cfg.Token, Base: s.DuckBase}
	m := &Manager{Dir: s.Dir, Directory: s.Directory, Domain: d.Domain(), DNS: d, HTTP: s.HTTP, Log: s.Log,
		UpdateIP: func(ctx context.Context) error { return d.SetIP(ctx, "") }}
	if s.Wait > 0 {
		m.Wait = secs(s.Wait)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.mgr, s.cancel = m, cancel
	go m.Run(ctx)
}

// Set saves a DuckDNS name and token ("" name = turn https off).
func (s *Service) Set(name, token string) error {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), ".duckdns.org"))
	token = strings.TrimSpace(token)
	if name != "" {
		if !reDuckName.MatchString(name) {
			return errors.New("the DuckDNS name is the part before .duckdns.org (letters, digits and dashes)")
		}
		if token == "" {
			s.mu.Lock()
			if s.cfg.Name == name {
				token = s.cfg.Token // keep the saved token
			}
			s.mu.Unlock()
		}
		if !reDuckToken.MatchString(token) {
			return errors.New("paste the token shown at the top of duckdns.org after you sign in")
		}
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	cfg := Config{Name: name, Token: token}
	if name == "" {
		cfg.Token = ""
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(s.path(), b, 0o600); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	s.restart()
	return nil
}

// TLSConfig is for the listener (nil until a certificate is ready).
func (s *Service) TLSConfig() *tls.Config {
	s.mu.Lock()
	m := s.mgr
	s.mu.Unlock()
	if m == nil || !m.Ready() {
		return nil
	}
	return &tls.Config{GetCertificate: m.GetCertificate, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
}

// Domain is the configured name ("" = none) and whether its certificate is ready.
func (s *Service) Domain() (string, bool) {
	s.mu.Lock()
	m := s.mgr
	s.mu.Unlock()
	if m == nil {
		return "", false
	}
	return m.Domain, m.Ready()
}

// View is shown in the wallet (never the token).
type View struct {
	Name     string `json:"name"`
	Domain   string `json:"domain,omitempty"`
	HasToken bool   `json:"has_token"`
	Status
}

// View reports the settings and certificate progress.
func (s *Service) View() View {
	s.mu.Lock()
	v := View{Name: s.cfg.Name, HasToken: s.cfg.Token != ""}
	m := s.mgr
	s.mu.Unlock()
	if m != nil {
		v.Status = m.Status()
		v.Domain = m.Domain
	} else {
		v.State = "off"
	}
	return v
}

func secs(n int) time.Duration { return time.Duration(n) * time.Second }
