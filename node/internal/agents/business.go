package agents

// SIA business mode (node side). Companies listed in a public announcement
// signed by two of three business keys (internal/bizterms) rent SIA's pooled
// model with capacity kept free for them. Only nodes whose owners opted in
// ("serve business customers", with their own minimum price) serve them;
// the customer pays each serving node, and a fee set in the announcement
// goes to the treasury. Nothing changes for anyone else.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/bizterms"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// BizURL is where the newest announcement is published (nodes also pass it
// on to each other). VYRION_BUSINESS_URL overrides it.
var BizURL = "https://github.com/VyrionNet/Vyrion/releases/download/business-terms/vyrion-business.json"

func bizURL() string {
	if u := os.Getenv("VYRION_BUSINESS_URL"); u != "" {
		return u
	}
	return BizURL
}

// bizTerms is the current valid announcement (nil = none, or expired).
func (m *Manager) bizTerms() *bizterms.Terms {
	m.mu.Lock()
	t := m.sia().Biz
	m.mu.Unlock()
	if t == nil || (t.Expires != 0 && m.Now().Unix() > t.Expires) {
		return nil
	}
	return t
}

// bizOn: business mode is on.
func (m *Manager) bizOn() *bizterms.Terms {
	if t := m.bizTerms(); t != nil && t.Enabled {
		return t
	}
	return nil
}

// SetBizTerms adopts an announcement if it is valid and newer than ours.
func (m *Manager) SetBizTerms(raw []byte) (bool, error) {
	t, err := bizterms.Parse(raw)
	if err != nil {
		return false, err
	}
	if err := t.Verify(bizterms.TrustedKeys, m.Now().Unix()); err != nil {
		return false, err
	}
	if t.Network != m.P.Name {
		return false, fmt.Errorf("these terms are for the %s network", t.Network)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.sia()
	if st.Biz != nil && t.Seq <= st.Biz.Seq {
		return false, nil // not newer
	}
	st.Biz = t
	m.saveLocked()
	m.Log.Info("SIA business terms adopted", "seq", t.Seq, "enabled", t.Enabled, "fee_bps", t.FeeBps, "customers", len(t.Customers))
	return true, nil
}

// bizSync fetches the published announcement and asks a few pool members
// for theirs, keeping the newest valid one.
func (m *Manager) bizSync(ctx context.Context) {
	get := func(u string) {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(cctx, "GET", u, nil)
		resp, err := m.Client.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		if err == nil {
			_, _ = m.SetBizTerms(b)
		}
	}
	get(bizURL())
	mbs := m.siaMembersNow()
	shuffle(mbs)
	for i, mb := range mbs {
		if i >= 4 {
			break
		}
		if mb.Addr != m.siaAddr() {
			get(mb.Host + "/p2p/agent/business/terms")
		}
	}
}

// bizOffer is a node's signed statement that it serves business customers.
type bizOffer struct {
	Addr     string `json:"addr"`
	PubKey   string `json:"pubkey"`
	MinPrice uint64 `json:"min_price_per_1k"`
	Unix     int64  `json:"unix"`
	Sig      string `json:"sig"`
}

func (o *bizOffer) digest() []byte {
	h := sha256.Sum256([]byte(fmt.Sprintf("vyrion-biz-offer-v1|%s|%d|%d", o.Addr, o.MinPrice, o.Unix)))
	return h[:]
}

// bizServing: this node's owner opted in and business mode is on.
func (m *Manager) bizServing() (SIASettings, *bizterms.Terms, bool) {
	m.mu.Lock()
	set := m.sia().Settings
	m.mu.Unlock()
	t := m.bizOn()
	return set, t, t != nil && set.Enabled && set.Business
}

// bizPrice: what a serving node charges business customers per 1,000 tokens.
func bizPrice(set SIASettings, t *bizterms.Terms) uint64 {
	p := max(set.BusinessMin, set.PricePer1k)
	if mp, err := parseAmount(t.MinPrice); err == nil {
		p = max(p, mp)
	}
	return p
}

var bizOffers = struct {
	mu sync.Mutex
	m  map[*Manager]map[blockchain.AddrHash]bizOfferCache
}{m: map[*Manager]map[blockchain.AddrHash]bizOfferCache{}}

type bizOfferCache struct {
	ok bool
	at time.Time
}

// bizOfferOf: does this member serve business customers? (cached 2 minutes)
func (m *Manager) bizOfferOf(ctx context.Context, mb siaMember) bool {
	if mb.Addr == m.siaAddr() {
		_, _, ok := m.bizServing()
		return ok
	}
	bizOffers.mu.Lock()
	if bizOffers.m[m] == nil {
		bizOffers.m[m] = map[blockchain.AddrHash]bizOfferCache{}
	}
	c, hit := bizOffers.m[m][mb.Addr]
	bizOffers.mu.Unlock()
	if hit && time.Since(c.at) < 2*time.Minute {
		return c.ok
	}
	ok := false
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	req, _ := http.NewRequestWithContext(cctx, "GET", mb.Host+"/p2p/agent/business/offer", nil)
	if resp, err := m.Client.Do(req); err == nil {
		var o bizOffer
		if resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&o) == nil {
			pub, _ := hex.DecodeString(o.PubKey)
			sig, _ := hex.DecodeString(o.Sig)
			ok = len(pub) == ed25519.PublicKeySize && string(pub) == string(mb.PubKey) && ed25519.Verify(pub, o.digest(), sig) &&
				absI64(m.Now().Unix()-o.Unix) < 900
		}
		resp.Body.Close()
	}
	cancel()
	bizOffers.mu.Lock()
	bizOffers.m[m][mb.Addr] = bizOfferCache{ok, time.Now()}
	bizOffers.mu.Unlock()
	return ok
}

func (m *Manager) bizHandlers(mux *http.ServeMux) {
	mux.HandleFunc("GET /p2p/agent/business/terms", func(w http.ResponseWriter, r *http.Request) {
		t := m.bizTerms()
		if t == nil {
			http.Error(w, "no business terms", 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(t)
	})
	mux.HandleFunc("GET /p2p/agent/business/offer", func(w http.ResponseWriter, r *http.Request) {
		set, t, ok := m.bizServing()
		if !ok {
			http.Error(w, "this node does not serve business customers", 404)
			return
		}
		k := m.siaKey()
		o := bizOffer{Addr: m.addr(blockchain.HashPub(k.Public)), PubKey: hex.EncodeToString(k.Public), MinPrice: bizPrice(set, t), Unix: m.Now().Unix()}
		o.Sig = hex.EncodeToString(ed25519.Sign(k.Private, o.digest()))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(o)
	})
}

// BizView is business mode as the wallet shows it.
type BizView struct {
	Enabled   bool                `json:"enabled"`
	Known     bool                `json:"known"` // a valid announcement is held
	Seq       uint64              `json:"seq,omitempty"`
	FeeBps    int                 `json:"fee_bps"`
	Fee       string              `json:"fee"` // "5%"
	Treasury  string              `json:"treasury,omitempty"`
	MinPrice  string              `json:"min_price_per_1k,omitempty"`
	Customers []bizterms.Customer `json:"customers,omitempty"`
	Issued    int64               `json:"issued,omitempty"`
	Signers   int                 `json:"signers,omitempty"`
	Serving   bool                `json:"serving"`            // this node serves business customers
	Customer  *bizterms.Customer  `json:"customer,omitempty"` // this node IS a business customer
	Reserved  int                 `json:"reserved,omitempty"` // sessions this node keeps for customers
	Terms     *bizterms.Terms     `json:"terms,omitempty"`    // the full signed announcement
	Source    string              `json:"source"`             // where announcements come from
}

func (m *Manager) bizView() BizView {
	v := BizView{Source: bizURL()}
	t := m.bizTerms()
	_, _, v.Serving = m.bizServing()
	if t == nil {
		return v
	}
	v.Known, v.Enabled, v.Seq, v.FeeBps, v.Treasury, v.MinPrice, v.Issued, v.Signers, v.Terms = true, t.Enabled, t.Seq, t.FeeBps, bizTreasury(m, t), t.MinPrice, t.Issued, len(t.Sigs), t
	v.Fee = fmt.Sprintf("%g%%", float64(t.FeeBps)/100)
	v.Customers = t.Customers
	v.Customer = t.Customer(m.addr(m.siaAddr()))
	if v.Serving {
		v.Reserved = t.Reserved()
	}
	return v
}

func bizTreasury(m *Manager, t *bizterms.Terms) string {
	if t.Treasury != "" {
		if _, err := blockchain.DecodeAddress(t.Treasury, m.P.AddrVersion); err == nil {
			return t.Treasury
		}
	}
	return m.P.DevAddress
}

// bizSplit divides a business charge: the serving node's share and the treasury fee.
func bizSplit(gross uint64, feeBps int) (node, fee uint64) {
	fee = gross * uint64(feeBps) / 10000
	return gross - fee, fee
}

var errNotCustomer = errors.New("this node is not a business customer")
