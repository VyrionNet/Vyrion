package swap

// The seller's side of the swap offer board (internal/board, served at
// vyrionnet.com): this wallet publishes offers to sell VYRN for USDC or ETH
// on Base, watches the board for buyers who take them, checks each take
// itself (the board is not trusted), runs a normal atomic swap for it
// (locks the VYRN for the buyer, waits for the buyer's Base lock, claims
// it), reports progress to the board, and finally sends the buyer's VYRN
// claim itself (anyone may: the coins can only go to the buyer).

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/board"
)

// BoardLink connects the engine to an offer board.
type BoardLink struct {
	URL  string                                        // e.g. https://vyrionnet.com
	Sign func(address, message string) (string, error) // Vyrion signmessage
	HTTP *http.Client
	Poll time.Duration // how often to look for takes (default 15 s)
}

// Published is an offer this wallet put on the board.
type Published struct {
	ID        string      `json:"id"`
	Offer     board.Offer `json:"offer"`
	Sig       string      `json:"sig"`
	Withdrawn bool        `json:"withdrawn,omitempty"`
	Created   int64       `json:"created"`
}

func (l *BoardLink) client() *http.Client {
	if l.HTTP != nil {
		return l.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (l *BoardLink) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, strings.TrimRight(l.URL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "vyrion-wallet")
	resp, err := l.client().Do(req)
	if err != nil {
		return fmt.Errorf("offer board: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != 200 {
		var e struct{ Error string }
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("offer board: %s", e.Error)
		}
		return fmt.Errorf("offer board: HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func randNonce() string {
	b := make([]byte, 12)
	_, _ = randRead(b)
	return hex.EncodeToString(b)
}

// PublishOffer puts an offer to sell VYRN for coin (USDC or ETH on Base) on
// the board: price is coin per VYRN; each buyer takes between vyrnMin and
// what is left of vyrnMax; at most maxOpen buyers at once.
func (e *Engine) PublishOffer(coin, price, vyrnMin, vyrnMax string, maxOpen, hours int) (*Published, error) {
	if e.Board == nil || e.Board.URL == "" {
		return nil, errors.New("no offer board is set (setting swapboardurl)")
	}
	if !e.v.Unlocked() {
		return nil, errors.New("unlock the wallet first")
	}
	coin = strings.ToUpper(coin)
	a := e.alts[coin]
	if a == nil || !a.Chain.EVM {
		return nil, errors.New("board offers are in USDC or ETH on Base, and Base must be set up in this wallet")
	}
	if maxOpen <= 0 {
		maxOpen = 3
	}
	if hours <= 0 {
		hours = 72
	}
	mn, err := vyrnAmount(vyrnMin)
	if err != nil {
		return nil, fmt.Errorf("minimum: %v", err)
	}
	mx, err := vyrnAmount(vyrnMax)
	if err != nil {
		return nil, fmt.Errorf("maximum: %v", err)
	}
	if mn.Cmp(mx) > 0 {
		return nil, errors.New("the minimum is above the maximum")
	}
	if mn.Cmp(big.NewInt(100_000_000)) < 0 { // 1 VYRN
		return nil, errors.New("the smallest sale is 1 VYRN")
	}
	if ml := e.v.MaxLock(); ml > 0 && mn.Uint64() > ml {
		return nil, fmt.Errorf("the minimum is above this wallet's largest lock (%s VYRN, setting lockmaxamount)", e.v.Format(ml))
	}
	if mx.Uint64() > e.v.Spendable() {
		return nil, fmt.Errorf("you have %s VYRN to spend; the offer's maximum is %s", e.v.Format(e.v.Spendable()), board.FormatAmount(mx, 8))
	}
	coinMin, err := board.CoinFor(board.FormatAmount(mn, 8), price, coin)
	if err != nil {
		return nil, fmt.Errorf("price: %v", err)
	}
	if u := boardUnits(coinMin, coin); u < a.Chain.MinSwap {
		return nil, fmt.Errorf("the smallest sale must be worth at least %s %s", altcoin.Format(a.Chain.MinSwap), coin)
	}
	if err := e.canReceive(a); err != nil {
		return nil, err
	}
	k, err := a.Key()
	if err != nil {
		return nil, err
	}
	makerV, err := e.v.Address()
	if err != nil {
		return nil, err
	}
	o := board.Offer{V: 1, Network: e.v.Network(), Coin: coin, Price: price, VyrnMin: board.FormatAmount(mn, 8), VyrnMax: board.FormatAmount(mx, 8),
		MaxOpen: maxOpen, MakerV: makerV, MakerBase: a.Address(k), Expires: e.Now().Unix() + int64(hours)*3600, Nonce: randNonce()}
	sig, err := e.Board.Sign(makerV, board.OfferText(&o))
	if err != nil {
		return nil, err
	}
	var res struct{ ID string }
	if err := e.Board.do("POST", "/api/v1/board/offer", map[string]any{"offer": o, "sig": sig}, &res); err != nil {
		return nil, err
	}
	p := &Published{ID: res.ID, Offer: o, Sig: sig, Created: e.Now().Unix()}
	e.mu.Lock()
	e.st.Published = append(e.st.Published, p)
	err = e.saveLocked()
	e.mu.Unlock()
	return p, err
}

// WithdrawOffer takes an offer off the board (purchases already started
// carry on).
func (e *Engine) WithdrawOffer(id string) error {
	e.mu.Lock()
	var p *Published
	for _, x := range e.st.Published {
		if x.ID == id {
			p = x
		}
	}
	e.mu.Unlock()
	if p == nil {
		return errors.New("no such offer in this wallet")
	}
	sig, err := e.Board.Sign(p.Offer.MakerV, "Vyrion swap: withdraw offer "+id)
	if err != nil {
		return err
	}
	if err := e.Board.do("POST", "/api/v1/board/withdraw", map[string]string{"id": id, "sig": sig}, nil); err != nil && !strings.Contains(err.Error(), "no such offer") {
		return err
	}
	e.mu.Lock()
	p.Withdrawn = true
	err = e.saveLocked()
	e.mu.Unlock()
	return err
}

// PublishedOffers lists this wallet's board offers.
func (e *Engine) PublishedOffers() []Published {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Published
	for _, p := range e.st.Published {
		out = append(out, *p)
	}
	return out
}

// vyrnAmount parses a VYRN amount from the board, refusing anything above
// the coin supply (so it always fits in a uint64).
func vyrnAmount(s string) (*big.Int, error) {
	v, err := board.ParseAmount(s, 8)
	if err != nil {
		return nil, err
	}
	if !v.IsUint64() || v.Uint64() > blockchain.MaxSupply {
		return nil, fmt.Errorf("%s VYRN is more than will ever exist", s)
	}
	return v, nil
}

// boardUnits converts a board coin amount to swap units (0 if it is not a
// valid amount or too large).
func boardUnits(amount, coin string) int64 {
	v, err := board.ParseAmount(amount, board.CoinDecimals(coin))
	if err != nil || !v.IsInt64() {
		return 0
	}
	if coin == "USDC" {
		if v.Int64() > math.MaxInt64/altcoin.UnitsPerUSDCBase {
			return 0
		}
		return v.Int64() * altcoin.UnitsPerUSDCBase
	}
	return v.Int64()
}

// boardTick runs from Tick (engine locked): looks for new takes now and
// then, and reports progress on board swaps.
func (e *Engine) boardTick() {
	if e.Board == nil || e.Board.URL == "" {
		return
	}
	now := e.Now().Unix()
	poll := e.Board.Poll
	if poll == 0 {
		poll = 15 * time.Second
	}
	if now-e.boardPolled >= int64(poll/time.Second) && e.v.Unlocked() {
		e.boardPolled = now
		makers := map[string]bool{}
		for _, p := range e.st.Published {
			if !p.Withdrawn && p.Offer.Expires > now-86400 {
				makers[p.Offer.MakerV] = true
			}
		}
		for m := range makers {
			var res struct {
				Takes []*board.Take `json:"takes"`
			}
			if err := e.Board.do("GET", "/api/v1/board/takes?maker="+m, nil, &res); err != nil {
				e.log.Warn("swap board: " + err.Error())
				continue
			}
			for _, t := range res.Takes {
				if t.State == board.TakeNew && e.find(t.ID) == nil && !e.boardDone[t.ID] {
					e.boardStart(t)
				}
			}
		}
	}
	for _, s := range e.st.Swaps {
		if s.Board != "" {
			e.boardReport(s)
		}
	}
}

func (e *Engine) publishedFor(offerID string) *Published {
	for _, p := range e.st.Published {
		if p.ID == offerID {
			return p
		}
	}
	return nil
}

// boardStart checks a buyer's take and, if all is well, starts the swap
// (locking our VYRN for the buyer).
func (e *Engine) boardStart(t *board.Take) {
	reject := func(why string) {
		if e.boardDone == nil {
			e.boardDone = map[string]bool{}
		}
		e.boardDone[t.ID] = true
		e.log.Info("swap board: take "+t.ID[:8]+" refused", "reason", why)
		e.boardPost(t.ID, t.MakerV, board.Update{State: board.TakeRejected, Note: why})
	}
	p := e.publishedFor(t.OfferID)
	if p == nil || p.Withdrawn || p.Offer.Expires < e.Now().Unix() {
		reject("the offer is no longer open in the seller's wallet")
		return
	}
	o := p.Offer
	if t.Coin != o.Coin || t.MakerV != o.MakerV || !strings.EqualFold(t.MakerBase, o.MakerBase) {
		reject("the take does not match the offer")
		return
	}
	coinAmt, err := board.CoinFor(t.Vyrn, o.Price, o.Coin)
	if err != nil || coinAmt != t.CoinAmt {
		reject("the price does not match the offer")
		return
	}
	v, err := vyrnAmount(t.Vyrn)
	mn, err2 := vyrnAmount(o.VyrnMin)
	mx, err3 := vyrnAmount(o.VyrnMax)
	if err != nil || err2 != nil || err3 != nil || v.Cmp(mn) < 0 {
		reject("below the offer's minimum")
		return
	}
	// what is left of the offer, counting our own swaps for it
	used, open := uint64(0), 0
	for _, s := range e.st.Swaps {
		if s.BoardOffer == p.ID && s.Outcome != "cancelled" && s.Outcome != "refunded" {
			used += s.Vyrn
			if !s.done() {
				open++
			}
		}
	}
	if v.Uint64()+used > mx.Uint64() {
		reject("the offer has no VYRN left for that amount")
		return
	}
	if open >= o.MaxOpen {
		reject("the seller is busy with other buyers")
		return
	}
	if !e.v.ValidAddress(t.BuyerV) || e.v.IsMine(t.BuyerV) {
		reject("bad Vyrion address")
		return
	}
	buyer, err := altcoin.ParseEVMAddress(t.BuyerBase)
	if err != nil {
		reject("bad Base address")
		return
	}
	// the buyer's own signature, checked here too (the board is not trusted)
	sig, err := hex.DecodeString(t.BuyerSig)
	if err != nil {
		reject("the purchase is not signed by the buyer")
		return
	}
	msgHash := altcoin.EIP191Hash([]byte(board.TakeText(t.OfferID, t.Vyrn, t.CoinAmt, t.Coin, t.BuyerV, buyer.String(), t.SignedAt)))
	if !altcoin.IsECDSAFrom(buyer, msgHash, sig) {
		// a smart wallet: ERC-1271 / ERC-6492, checked on Base
		a := e.alts[t.Coin]
		if a == nil || a.Base == nil {
			reject("the purchase is not signed by the buyer")
			return
		}
		ok, err := a.Base.RPC.VerifyWalletSig(buyer, msgHash, sig)
		if err != nil {
			e.log.Warn("swap board: cannot check a buyer's signature now; will retry", "err", err)
			return // not refused: looked at again next poll
		}
		if !ok {
			reject("the purchase is not signed by the buyer")
			return
		}
	}
	if now := e.Now().Unix(); t.SignedAt < now-3600 || t.SignedAt > now+300 {
		reject("the purchase request is too old")
		return
	}
	a := e.alts[o.Coin]
	if a == nil {
		reject("the seller's wallet has no " + o.Coin)
		return
	}
	if ml := e.v.MaxLock(); ml > 0 && v.Uint64() > ml {
		reject("above the seller's largest lock")
		return
	}
	if v.Uint64() > e.v.Spendable() {
		reject("the seller does not have that much VYRN available right now")
		return
	}
	units := boardUnits(coinAmt, o.Coin)
	if units < a.Chain.MinSwap || units > a.Chain.MaxSwap {
		reject("amount outside the swap limits")
		return
	}
	if err := e.canReceive(a); err != nil {
		reject("the seller cannot claim on Base right now")
		e.log.Warn("swap board: " + err.Error())
		return
	}
	// can the buyer pay? (checked here, not trusted from the board)
	if b := a.Base; b != nil {
		amt := a.Chain.BaseAmount(units)
		if a.Chain.Token(true) {
			bal, err := b.RPC.TokenBalance(b.Token, buyer)
			if err != nil || bal.Cmp(amt) < 0 {
				reject("the buyer's Base wallet does not hold enough " + o.Coin)
				return
			}
		} else if bal, err := b.RPC.Balance(buyer); err != nil || bal.Cmp(amt) < 0 {
			reject("the buyer's Base wallet does not hold enough ETH")
			return
		}
	}
	hash, err := e.v.NewSecret()
	if err != nil {
		reject("the seller's wallet could not make a secret")
		return
	}
	refund, err := e.v.Address()
	if err != nil {
		reject("the seller's wallet has no address")
		return
	}
	now := e.Now().Unix()
	payBy, rLife, iLife := board.TakeTiming(v.Uint64()) // bigger takes wait longer for confirmations
	s := &Swap{ID: t.ID, Role: "maker", Dir: DirSellVyrn, Coin: o.Coin, Vyrn: v.Uint64(), Doge: units, Hash: hex.EncodeToString(hash[:]),
		Created: now, Expires: now, T0: now, ILife: int64(iLife / time.Second), RLife: int64(rLife / time.Second), BoardLockBy: int64(payBy / time.Second),
		MakerV: refund, MakerD: o.MakerBase, TakerV: t.BuyerV, TakerD: buyer.String(), State: "init_lock",
		Board: t.ID, BoardOffer: p.ID, BoardMaker: o.MakerV}
	e.st.Swaps = append(e.st.Swaps, s)
	e.event(s, "A buyer took your board offer: %s VYRN for %s %s. Locking your VYRN for them now.", e.v.Format(s.Vyrn), coinAmt, o.Coin)
	_ = e.saveLocked()
	e.stepLocked(s)
	e.boardReport(s)
}

// boardReport tells the board how a board swap is going, and sends the
// buyer's VYRN claim once our claim of their coin is confirmed.
func (e *Engine) boardReport(s *Swap) {
	u := board.Update{}
	switch {
	case s.Outcome == "completed":
		if !s.BoardDelivered {
			if err := e.boardDeliver(s); err != nil {
				e.fail(s, err)
				if s.BoardSent != board.TakeClaimed {
					sec, _ := e.v.Secret(s.hash())
					e.boardPost(s.Board, s.BoardMaker, board.Update{State: board.TakeClaimed, Secret: hex.EncodeToString(sec[:]), Note: "payment received; VYRN claim pending"})
					s.BoardSent = board.TakeClaimed
				}
				return
			}
		}
		u = board.Update{State: board.TakeDone, Note: "VYRN claim sent to the buyer"}
	case s.State == "claimed":
		sec, err := e.v.Secret(s.hash())
		if err != nil {
			return
		}
		u = board.Update{State: board.TakeClaimed, Secret: hex.EncodeToString(sec[:]), Note: "payment claimed; sending the VYRN"}
	case s.Outcome == "cancelled":
		if s.BoardSent == "" {
			u = board.Update{State: board.TakeRejected, Note: "the seller's wallet could not lock in time"}
		} else {
			u = board.Update{State: board.TakeExpired, Note: "cancelled"}
		}
	case s.Outcome == "refunded" || s.State == "wait_refund":
		if s.BoardSent == board.TakeLocked {
			u = board.Update{State: board.TakeExpired, Note: "no payment arrived in time; the seller's VYRN return to the seller after the deadline"}
		}
	case s.VLockID != "":
		u = board.Update{State: board.TakeLocked, VLock: s.VLockID, Hash: s.Hash, T0: s.T0, BaseExpiry: s.respExpiry(),
			LockBy: s.boardPayBy()}
	}
	if u.State == "" || u.State == s.BoardSent {
		return
	}
	if err := e.boardPost(s.Board, s.BoardMaker, u); err != nil {
		e.log.Warn("swap board: " + err.Error())
		return
	}
	s.BoardSent = u.State
	_ = e.saveLocked()
}

// boardDeliver sends the claim of our VYRN lock to the buyer (the coins go
// to the buyer's address; the fee comes out of the lock).
func (e *Engine) boardDeliver(s *Swap) error {
	l, ok := e.v.Lock(s.VLockID)
	if ok && l.Status == "claimed" {
		s.BoardDelivered = true
		return nil
	}
	if !ok || l.Status != "active" {
		return fmt.Errorf("the VYRN lock for the buyer is %s", map[bool]string{true: l.Status, false: "not found"}[ok])
	}
	sec, err := e.v.Secret(s.hash())
	if err != nil {
		return err
	}
	if _, err := e.v.Claim(s.VLockID, sec); err != nil {
		return err
	}
	s.BoardDelivered = true
	e.event(s, "Sent the buyer's VYRN claim: %s VYRN to %s.", e.v.Format(s.Vyrn), s.TakerV)
	return nil
}

func (e *Engine) boardPost(takeID, maker string, u board.Update) error {
	u.TakeID, u.Time = takeID, e.Now().Unix()
	sig, err := e.Board.Sign(maker, board.UpdateText(&u))
	if err != nil {
		return err
	}
	u.Sig = sig
	return e.Board.do("POST", "/api/v1/board/update", u, nil)
}
