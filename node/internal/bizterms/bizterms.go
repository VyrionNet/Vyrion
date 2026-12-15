// Package bizterms is SIA business mode's public, signed announcement.
//
// Business mode lets companies rent SIA's pooled computing power with
// reserved capacity. It is switched on, priced and given its customer list by
// a public announcement that at least two of three business keys sign (keys
// separate from the release-signing key). Anyone can read it; nodes pass it
// on to each other and keep the newest valid one; node owners decide for
// themselves whether to serve business customers (and at what minimum price).
package bizterms

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// TrustedKeys are the business-mode public keys (hex ed25519). Any
// MinSignatures of them must sign an announcement.
var TrustedKeys = []string{
	"24c01b70d7a406a0555a3f77d55b822bd3b2bfb6622790f9be238f9b1197c92a",
	"8005e9aba99e1eae760e464ce5dc7b696ce22be58ce96742c7f1c9ccd302518e",
	"fb4624bfca8cf4c72829009b0e1d26106c5737974fa86714fa0e571e62500a4d",
}

// MinSignatures is how many different trusted keys must sign.
const MinSignatures = 2

// MaxFeeBps caps the treasury fee (10%).
const MaxFeeBps = 1000

// Customer is a business allowed to rent SIA capacity.
type Customer struct {
	ID       string `json:"id"`       // short name, e.g. "acme"
	Name     string `json:"name"`     // shown in wallets
	Addr     string `json:"addr"`     // the customer's SIA wallet address (its node pays from it)
	Reserved int    `json:"reserved"` // sessions each serving node keeps free for it (0-4)
}

// Terms is the announcement.
type Terms struct {
	Network   string     `json:"network"` // main | test | regtest
	Seq       uint64     `json:"seq"`     // increases with every new announcement
	Enabled   bool       `json:"enabled"`
	FeeBps    int        `json:"fee_bps"`  // treasury fee in basis points (100 = 1%)
	Treasury  string     `json:"treasury"` // address the fee goes to
	MinPrice  string     `json:"min_price_per_1k"`
	Customers []Customer `json:"customers"`
	Note      string     `json:"note,omitempty"`
	Issued    int64      `json:"issued"`
	Expires   int64      `json:"expires,omitempty"` // 0 = until replaced
	Sigs      []Sig      `json:"sigs"`
}

// Sig is one key's signature.
type Sig struct {
	Key string `json:"key"`
	Sig string `json:"sig"`
}

var reID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Digest is what the keys sign: the announcement without signatures.
func (t *Terms) Digest() []byte {
	c := *t
	c.Sigs = nil
	c.Customers = append([]Customer(nil), t.Customers...)
	sort.Slice(c.Customers, func(a, b int) bool { return c.Customers[a].ID < c.Customers[b].ID })
	b, _ := json.Marshal(c)
	h := sha256.Sum256(append([]byte("vyrion-business-terms-v1|"), b...))
	return h[:]
}

// Check validates the contents (not the signatures).
func (t *Terms) Check() error {
	if t.Seq == 0 || t.Issued <= 0 {
		return errors.New("missing sequence number or issue time")
	}
	if t.FeeBps < 0 || t.FeeBps > MaxFeeBps {
		return fmt.Errorf("fee must be 0-%d basis points", MaxFeeBps)
	}
	if len(t.Customers) > 500 || len(t.Note) > 500 {
		return errors.New("announcement too large")
	}
	seen := map[string]bool{}
	for _, c := range t.Customers {
		if !reID.MatchString(c.ID) || seen[c.ID] || c.Addr == "" || len(c.Name) > 80 || c.Reserved < 0 || c.Reserved > 4 {
			return fmt.Errorf("bad customer %q", c.ID)
		}
		seen[c.ID] = true
	}
	return nil
}

// Sign adds one key's signature.
func (t *Terms) Sign(priv ed25519.PrivateKey) {
	pub := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	var keep []Sig
	for _, s := range t.Sigs {
		if s.Key != pub {
			keep = append(keep, s)
		}
	}
	t.Sigs = append(keep, Sig{Key: pub, Sig: hex.EncodeToString(ed25519.Sign(priv, t.Digest()))})
}

// Verify checks contents, signatures (MinSignatures distinct trusted keys)
// and expiry at time now (unix seconds).
func (t *Terms) Verify(trusted []string, now int64) error {
	if err := t.Check(); err != nil {
		return err
	}
	if t.Expires != 0 && now > t.Expires {
		return errors.New("announcement expired")
	}
	if t.Issued > now+3600 {
		return errors.New("announcement issued in the future")
	}
	ok := map[string]bool{}
	d := t.Digest()
	for _, s := range t.Sigs {
		k := strings.ToLower(s.Key)
		trustedKey := false
		for _, x := range trusted {
			trustedKey = trustedKey || strings.EqualFold(x, k)
		}
		pub, e1 := hex.DecodeString(k)
		sig, e2 := hex.DecodeString(s.Sig)
		if !trustedKey || e1 != nil || e2 != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, d, sig) {
			continue
		}
		ok[k] = true
	}
	if len(ok) < MinSignatures {
		return fmt.Errorf("signed by %d business key(s); %d needed", len(ok), MinSignatures)
	}
	return nil
}

// Customer finds a customer by SIA address.
func (t *Terms) Customer(addr string) *Customer {
	if t == nil || !t.Enabled {
		return nil
	}
	for i := range t.Customers {
		if t.Customers[i].Addr == addr {
			return &t.Customers[i]
		}
	}
	return nil
}

// Reserved is the total sessions serving nodes keep for customers.
func (t *Terms) Reserved() int {
	if t == nil || !t.Enabled {
		return 0
	}
	n := 0
	for _, c := range t.Customers {
		n += c.Reserved
	}
	return min(n, 8)
}

// Parse reads an announcement.
func Parse(b []byte) (*Terms, error) {
	var t Terms
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	return &t, nil
}
