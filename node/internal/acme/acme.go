// Package acme gets free TLS certificates from Let's Encrypt (RFC 8555) using
// the DNS-01 challenge, so a node can serve https without opening port 80 or
// 443: it proves it controls a DNS name (for example a free DuckDNS name) by
// publishing a TXT record. Only what a node needs is implemented: one ES256
// account key, one name per certificate, DNS-01.
package acme

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"
)

// LetsEncrypt is the production directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// DNS publishes the TXT record for a challenge.
type DNS interface {
	SetTXT(ctx context.Context, domain, value string) error
	ClearTXT(ctx context.Context, domain string) error
}

// Client talks to one ACME server with one account key.
type Client struct {
	Directory string
	Key       *ecdsa.PrivateKey
	HTTP      *http.Client
	Wait      time.Duration // time for the TXT record to spread (default 30 s)

	dir   struct{ NewNonce, NewAccount, NewOrder string }
	kid   string
	nonce string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// NewKey makes an account (or certificate) key.
func NewKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

func (c *Client) jwk() map[string]string {
	pub := c.Key.PublicKey
	pad := func(n *big.Int) string { b := make([]byte, 32); n.FillBytes(b); return b64(b) }
	return map[string]string{"crv": "P-256", "kty": "EC", "x": pad(pub.X), "y": pad(pub.Y)}
}

// Thumbprint is the account key's RFC 7638 thumbprint.
func (c *Client) Thumbprint() string {
	j := c.jwk()
	s := fmt.Sprintf(`{"crv":"%s","kty":"%s","x":"%s","y":"%s"}`, j["crv"], j["kty"], j["x"], j["y"])
	h := sha256.Sum256([]byte(s))
	return b64(h[:])
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) discover(ctx context.Context) error {
	if c.dir.NewOrder != "" {
		return nil
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", c.Directory, nil)
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var d struct {
		NewNonce   string `json:"newNonce"`
		NewAccount string `json:"newAccount"`
		NewOrder   string `json:"newOrder"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&d); err != nil || d.NewOrder == "" {
		return fmt.Errorf("acme directory: %v", err)
	}
	c.dir.NewNonce, c.dir.NewAccount, c.dir.NewOrder = d.NewNonce, d.NewAccount, d.NewOrder
	return nil
}

func (c *Client) getNonce(ctx context.Context) (string, error) {
	if c.nonce != "" {
		n := c.nonce
		c.nonce = ""
		return n, nil
	}
	req, _ := http.NewRequestWithContext(ctx, "HEAD", c.dir.NewNonce, nil)
	resp, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	n := resp.Header.Get("Replay-Nonce")
	if n == "" {
		return "", errors.New("acme: no nonce")
	}
	return n, nil
}

// post sends a JWS-signed request (payload nil = POST-as-GET).
func (c *Client) post(ctx context.Context, url string, payload any) (*http.Response, []byte, error) {
	for attempt := 0; attempt < 3; attempt++ {
		nonce, err := c.getNonce(ctx)
		if err != nil {
			return nil, nil, err
		}
		prot := map[string]any{"alg": "ES256", "nonce": nonce, "url": url}
		if c.kid != "" {
			prot["kid"] = c.kid
		} else {
			prot["jwk"] = c.jwk()
		}
		pb, _ := json.Marshal(prot)
		var body string
		if payload != nil {
			bb, _ := json.Marshal(payload)
			body = b64(bb)
		}
		signing := b64(pb) + "." + body
		h := sha256.Sum256([]byte(signing))
		r, s, err := ecdsa.Sign(rand.Reader, c.Key, h[:])
		if err != nil {
			return nil, nil, err
		}
		sig := make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
		msg, _ := json.Marshal(map[string]string{"protected": b64(pb), "payload": body, "signature": b64(sig)})
		req, _ := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(msg))
		req.Header.Set("Content-Type", "application/jose+json")
		resp, err := c.client().Do(req)
		if err != nil {
			return nil, nil, err
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		c.nonce = resp.Header.Get("Replay-Nonce")
		if resp.StatusCode >= 400 {
			var prob struct {
				Type   string `json:"type"`
				Detail string `json:"detail"`
			}
			_ = json.Unmarshal(data, &prob)
			if strings.HasSuffix(prob.Type, ":badNonce") {
				continue
			}
			return resp, data, fmt.Errorf("acme: %s %s", prob.Type, prob.Detail)
		}
		return resp, data, nil
	}
	return nil, nil, errors.New("acme: too many bad nonces")
}

// Register creates (or finds) the account for the key.
func (c *Client) Register(ctx context.Context) error {
	if err := c.discover(ctx); err != nil {
		return err
	}
	if c.kid != "" {
		return nil
	}
	resp, _, err := c.post(ctx, c.dir.NewAccount, map[string]any{"termsOfServiceAgreed": true})
	if err != nil {
		return err
	}
	c.kid = resp.Header.Get("Location")
	if c.kid == "" {
		return errors.New("acme: no account id")
	}
	return nil
}

type order struct {
	Status         string   `json:"status"`
	Authorizations []string `json:"authorizations"`
	Finalize       string   `json:"finalize"`
	Certificate    string   `json:"certificate"`
}

type authz struct {
	Status     string `json:"status"`
	Identifier struct {
		Value string `json:"value"`
	} `json:"identifier"`
	Challenges []struct {
		Type  string `json:"type"`
		URL   string `json:"url"`
		Token string `json:"token"`
	} `json:"challenges"`
}

// Obtain gets a certificate for domain, publishing the challenge with dns.
// It returns the PEM certificate chain and the PEM private key.
func (c *Client) Obtain(ctx context.Context, domain string, dns DNS) (certPEM, keyPEM []byte, err error) {
	if err := c.Register(ctx); err != nil {
		return nil, nil, err
	}
	resp, data, err := c.post(ctx, c.dir.NewOrder, map[string]any{"identifiers": []map[string]string{{"type": "dns", "value": domain}}})
	if err != nil {
		return nil, nil, err
	}
	orderURL := resp.Header.Get("Location")
	var o order
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, nil, err
	}
	defer dns.ClearTXT(context.Background(), domain)
	for _, au := range o.Authorizations {
		_, data, err := c.post(ctx, au, nil)
		if err != nil {
			return nil, nil, err
		}
		var a authz
		if err := json.Unmarshal(data, &a); err != nil {
			return nil, nil, err
		}
		if a.Status == "valid" {
			continue
		}
		var chURL, token string
		for _, ch := range a.Challenges {
			if ch.Type == "dns-01" {
				chURL, token = ch.URL, ch.Token
			}
		}
		if chURL == "" {
			return nil, nil, errors.New("acme: the server offered no dns-01 challenge")
		}
		ka := sha256.Sum256([]byte(token + "." + c.Thumbprint()))
		if err := dns.SetTXT(ctx, domain, b64(ka[:])); err != nil {
			return nil, nil, fmt.Errorf("publishing the DNS record: %w", err)
		}
		wait := c.Wait
		if wait == 0 {
			wait = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(wait):
		}
		if _, _, err := c.post(ctx, chURL, map[string]any{}); err != nil {
			return nil, nil, err
		}
		if err := c.poll(ctx, au, func(b []byte) (bool, error) {
			var a authz
			_ = json.Unmarshal(b, &a)
			switch a.Status {
			case "valid":
				return true, nil
			case "invalid":
				return false, fmt.Errorf("acme: the DNS check failed for %s (is the token right and the name yours?)", domain)
			}
			return false, nil
		}); err != nil {
			return nil, nil, err
		}
	}
	// finalize with a new key
	key, err := NewKey()
	if err != nil {
		return nil, nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: domain}, DNSNames: []string{domain}}, key)
	if err != nil {
		return nil, nil, err
	}
	if _, _, err := c.post(ctx, o.Finalize, map[string]string{"csr": b64(csr)}); err != nil {
		return nil, nil, err
	}
	var certURL string
	if err := c.poll(ctx, orderURL, func(b []byte) (bool, error) {
		var o order
		_ = json.Unmarshal(b, &o)
		switch o.Status {
		case "valid":
			certURL = o.Certificate
			return true, nil
		case "invalid":
			return false, errors.New("acme: order failed")
		}
		return false, nil
	}); err != nil {
		return nil, nil, err
	}
	_, cert, err := c.post(ctx, certURL, nil)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return cert, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), nil
}

func (c *Client) poll(ctx context.Context, url string, done func([]byte) (bool, error)) error {
	for i := 0; i < 60; i++ {
		_, data, err := c.post(ctx, url, nil)
		if err != nil {
			return err
		}
		ok, err := done(data)
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return errors.New("acme: timed out")
}

// EncodeKey / DecodeKey store an account key.
func EncodeKey(k *ecdsa.PrivateKey) []byte {
	b, _ := x509.MarshalECPrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})
}

func DecodeKey(b []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("bad key file")
	}
	return x509.ParseECPrivateKey(blk.Bytes)
}

var _ crypto.Signer = (*ecdsa.PrivateKey)(nil)
