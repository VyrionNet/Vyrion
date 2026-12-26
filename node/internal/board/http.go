package board

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// TakeView is a take with everything the buyer's page needs.
type TakeView struct {
	*Take
	// what the buyer must lock on Base (once the seller has locked)
	ChainID    uint64 `json:"chain_id"`
	Contract   string `json:"contract"`
	Token      string `json:"token"`             // zero address for ETH
	BaseAmount string `json:"base_amount"`       // in base units (USDC 6 decimals, ETH wei)
	LockID     string `json:"lock_id,omitempty"` // the buyer's Base lock id once known
	// what is on chain now
	VLockInfo *LockView `json:"vyrion_lock,omitempty"`
	BaseState string    `json:"base_lock_state,omitempty"` // none, locked, claimed, refunded
	// PayOK: the seller's VYRN lock is on chain, confirmed, for this buyer,
	// amount and hash, and lasts well past the buyer's lock (checked here and
	// again by the buyer's page); PayWait says what is missing.
	PayOK   bool   `json:"pay_ok"`
	PayWait string `json:"pay_wait,omitempty"`
	Now     int64  `json:"now"`
}

// payCheck says whether the buyer can safely lock their payment now.
func (b *Board) payCheck(t *Take, l *LockView, now int64) (bool, string) {
	if t.State != TakeLocked {
		return false, "the seller's wallet has not locked the VYRN yet"
	}
	if l == nil {
		return false, "the seller's VYRN lock is not visible yet"
	}
	units, err := ParseAmount(t.Vyrn, 8)
	switch {
	case err != nil || l.Amount != units.Uint64() || l.Claim != t.BuyerV || !strings.EqualFold(l.Hash, t.Hash):
		return false, "the seller's VYRN lock does not match this purchase: do not pay"
	case l.Status == "pending" || (l.Status == "active" && l.Confs < max(l.Recommend, 1)):
		return false, fmt.Sprintf("waiting for the seller's VYRN lock to confirm (%d of %d)", l.Confs, max(l.Recommend, 1))
	case l.Status != "active":
		return false, "the seller's VYRN lock is " + l.Status
	case l.ExpiryTime < t.BaseExpiry+int64(minLockGap/time.Second):
		return false, "the seller's VYRN lock ends too soon after yours would: do not pay"
	case now >= t.LockBy:
		return false, "the time to pay has passed"
	}
	return true, ""
}

var reTakeID = regexp.MustCompile(`^[0-9a-f]{24}$`)

func (b *Board) view(t *Take) TakeView {
	v := TakeView{Take: t, ChainID: b.ChainID, Contract: b.HTLC.String(), Now: b.now().Unix()}
	if t.Coin == "USDC" {
		v.Token = b.USDC.String()
		a, _ := ParseAmount(t.CoinAmt, 6)
		v.BaseAmount = a.String()
	} else {
		v.Token = altcoin.EVMAddress{}.String()
		a, _ := ParseAmount(t.CoinAmt, 8)
		v.BaseAmount = a.Mul(a, altcoin.WeiPerUnit).String()
	}
	if t.VLock != "" && b.Lock != nil {
		if l, ok := b.Lock(t.VLock); ok {
			v.VLockInfo = &l
		}
	}
	v.PayOK, v.PayWait = b.payCheck(t, v.VLockInfo, v.Now)
	if t.Hash != "" && t.BaseExpiry > 0 && b.Base != nil && !b.HTLC.IsZero() {
		buyer, err1 := altcoin.ParseEVMAddress(t.BuyerBase)
		seller, err2 := altcoin.ParseEVMAddress(t.MakerBase)
		h, err3 := hex.DecodeString(t.Hash)
		amt, ok := new(big.Int).SetString(v.BaseAmount, 10)
		if err1 == nil && err2 == nil && err3 == nil && ok && len(h) == 32 {
			var tok altcoin.EVMAddress
			if t.Coin == "USDC" {
				tok = b.USDC
			}
			id := altcoin.BaseLockID(buyer, seller, tok, amt, [32]byte(h), uint64(t.BaseExpiry))
			v.LockID = "0x" + hex.EncodeToString(id[:])
			if l, err := b.Base.Lock(b.HTLC, id); err == nil {
				v.BaseState = []string{"none", "locked", "claimed", "refunded"}[min(l.State, 3)]
				if l.State == altcoin.HTLCClaimed && t.Secret == "" {
					if sec, err := b.Base.Secret(b.HTLC, id); err == nil && altcoin.SecretMatches(sec, [32]byte(h)) {
						b.mu.Lock()
						if tt := b.takes[t.ID]; tt != nil && tt.Secret == "" {
							tt.Secret = hex.EncodeToString(sec[:])
							t.Secret = tt.Secret
							b.saveLocked()
						}
						b.mu.Unlock()
					}
				}
			}
		}
	}
	return v
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

func readJSON(r *http.Request, v any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		return errors.New("could not read the request")
	}
	if err := json.Unmarshal(data, v); err != nil {
		return errors.New("bad request")
	}
	return nil
}

// Routes registers the board's API on mux under /api/v1/board/. allow is
// the per-IP limit for writes; ip gives a request's client address.
func (b *Board) Routes(mux *http.ServeMux, allow func(ip string) bool, ip func(*http.Request) string) {
	write := func(fn func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !allow(ip(r)) {
				w.Header().Set("Retry-After", "5")
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests; try again in a few seconds"})
				return
			}
			fn(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/board/info", func(w http.ResponseWriter, r *http.Request) {
		smallPay, smallResp, smallInit := TakeTiming(100 * blockchain.Coin)
		writeJSON(w, 200, map[string]any{"network": b.Network, "chain_id": b.ChainID, "contract": b.HTLC.String(), "usdc": b.USDC.String(),
			"enabled": b.ready() == nil, "vyrn_lock_hours": smallInit.Hours(), "base_lock_hours": smallResp.Hours(), "lock_within_minutes": smallPay.Minutes(),
			"timing_note": "for purchases up to 100 VYRN; bigger ones get longer deadlines for their confirmations"})
	})
	mux.HandleFunc("GET /api/v1/board/offers", func(w http.ResponseWriter, r *http.Request) {
		coin := strings.ToUpper(r.URL.Query().Get("coin"))
		offers := b.Offers(coin)
		if offers == nil {
			offers = []OfferView{}
		}
		writeJSON(w, 200, map[string]any{"offers": offers})
	})
	mux.HandleFunc("POST /api/v1/board/offer", write(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Offer Offer  `json:"offer"`
			Sig   string `json:"sig"`
		}
		if err := readJSON(r, &req); err != nil {
			fail(w, err)
			return
		}
		id, err := b.Publish(req.Offer, req.Sig)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"id": id})
	}))
	mux.HandleFunc("POST /api/v1/board/withdraw", write(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID, Sig string }
		if err := readJSON(r, &req); err != nil {
			fail(w, err)
			return
		}
		if err := b.Withdraw(req.ID, req.Sig); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	// the exact text a buyer signs for a purchase (so the page need not
	// rebuild amounts or address checksums itself)
	mux.HandleFunc("POST /api/v1/board/quote", func(w http.ResponseWriter, r *http.Request) {
		var req TakeReq
		if err := readJSON(r, &req); err != nil {
			fail(w, err)
			return
		}
		q, err := b.Quote(req.OfferID, req.Vyrn, req.BuyerV, req.BuyerBase)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, q)
	})
	mux.HandleFunc("POST /api/v1/board/take", write(func(w http.ResponseWriter, r *http.Request) {
		var req TakeReq
		if err := readJSON(r, &req); err != nil {
			fail(w, err)
			return
		}
		t, err := b.NewTake(req, ip(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, b.view(t))
	}))
	mux.HandleFunc("GET /api/v1/board/take/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !reTakeID.MatchString(id) {
			fail(w, errors.New("bad take id"))
			return
		}
		t, ok := b.Get(id)
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no such purchase (they are kept for a day)"})
			return
		}
		writeJSON(w, 200, b.view(t))
	})
	mux.HandleFunc("GET /api/v1/board/takes", func(w http.ResponseWriter, r *http.Request) {
		maker := r.URL.Query().Get("maker")
		if maker == "" {
			fail(w, errors.New("maker= is required"))
			return
		}
		takes := b.TakesFor(maker)
		if takes == nil {
			takes = []*Take{}
		}
		writeJSON(w, 200, map[string]any{"takes": takes, "now": b.now().Unix()})
	})
	mux.HandleFunc("POST /api/v1/board/update", write(func(w http.ResponseWriter, r *http.Request) {
		var u Update
		if err := readJSON(r, &u); err != nil {
			fail(w, err)
			return
		}
		if err := b.Apply(u); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	// the buyer's page asks the board to send the VYRN claim (anyone may:
	// the coins can only go to the buyer's address)
	mux.HandleFunc("POST /api/v1/board/take/{id}/claim", write(func(w http.ResponseWriter, r *http.Request) {
		t, ok := b.Get(r.PathValue("id"))
		if !ok {
			fail(w, errors.New("no such purchase"))
			return
		}
		v := b.view(t)
		if v.Secret == "" {
			fail(w, errors.New("the secret is not public yet: the seller has not claimed your payment"))
			return
		}
		if b.ClaimFor == nil {
			fail(w, errors.New("this board does not send claims; use your Vyrion wallet: claimlock "+t.VLock+" "+v.Secret))
			return
		}
		txid, err := b.ClaimFor(t.VLock, v.Secret)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"txid": txid})
	}))
}

// Watch claims buyers' VYRN once their payment's secret is public, in case
// the seller's wallet does not (run in the background on the board's node).
func (b *Board) Watch(stop <-chan struct{}) {
	if b.ClaimFor == nil {
		return
	}
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		b.mu.Lock()
		b.loadLocked()
		var todo []*Take
		for _, x := range b.takes {
			if x.State == TakeLocked || x.State == TakeClaimed {
				c := *x
				todo = append(todo, &c)
			}
		}
		b.mu.Unlock()
		for _, x := range todo {
			v := b.view(x)
			if v.Secret == "" || v.VLockInfo == nil || v.VLockInfo.Status != "active" {
				continue
			}
			if _, err := b.ClaimFor(x.VLock, v.Secret); err == nil {
				b.mu.Lock()
				if tt := b.takes[x.ID]; tt != nil && tt.State != TakeDone {
					tt.State, tt.Note, tt.Updated = TakeDone, "VYRN claim sent by the board", b.now().Unix()
					b.saveLocked()
				}
				b.mu.Unlock()
			}
		}
	}
}

// QuoteView is a purchase's terms and the text the buyer signs.
type QuoteView struct {
	OfferID   string `json:"offer_id"`
	Vyrn      string `json:"vyrn"`
	CoinAmt   string `json:"coin_amount"`
	Coin      string `json:"coin"`
	BuyerV    string `json:"buyer_v"`
	BuyerBase string `json:"buyer_base"`
	Time      int64  `json:"time"`
	Text      string `json:"text"`
}

// Quote checks a purchase before it is signed and returns its text.
func (b *Board) Quote(offerID, vyrn, buyerV, buyerBase string) (*QuoteView, error) {
	if err := b.ready(); err != nil {
		return nil, err
	}
	buyerV = strings.TrimSpace(buyerV)
	if b.ValidVyrion != nil && !b.ValidVyrion(buyerV) {
		return nil, errors.New("that is not a valid Vyrion address: copy it from the Vyrion wallet (Receive)")
	}
	buyer, err := altcoin.ParseEVMAddress(buyerBase)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.loadLocked()
	b.expireLocked()
	o := b.offers[offerID]
	var off Offer
	var left *big.Int
	if o != nil {
		off, left = o.Offer, b.leftLocked(o)
	}
	b.mu.Unlock()
	if o == nil {
		return nil, errors.New("this offer is no longer on the board")
	}
	v, err := ParseAmount(vyrn, 8)
	if err != nil {
		return nil, err
	}
	mn, _ := ParseAmount(off.VyrnMin, 8)
	if v.Cmp(mn) < 0 {
		return nil, fmt.Errorf("the smallest purchase from this offer is %s VYRN", off.VyrnMin)
	}
	if v.Cmp(left) > 0 {
		return nil, fmt.Errorf("this offer has %s VYRN left", FormatAmount(left, 8))
	}
	coinAmt, err := CoinFor(vyrn, off.Price, off.Coin)
	if err != nil {
		return nil, err
	}
	q := &QuoteView{OfferID: offerID, Vyrn: FormatAmount(v, 8), CoinAmt: coinAmt, Coin: off.Coin, BuyerV: buyerV, BuyerBase: buyer.String(), Time: b.now().Unix()}
	q.Text = TakeText(q.OfferID, q.Vyrn, q.CoinAmt, q.Coin, q.BuyerV, q.BuyerBase, q.Time)
	return q, nil
}
