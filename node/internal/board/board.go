// Package board is the swap offer board served at vyrionnet.com (setting
// swapboard=1 on a node that runs the explorer). Vyrion wallets publish
// offers to sell VYRN for USDC or ETH on Base; people with a Base wallet
// (Coinbase Wallet / Base app) pick one on vyrionnet.com/swap and take it;
// the seller's wallet then runs a normal atomic swap with them.
//
// The board holds no coins and no keys, and it cannot move anything: every
// lock is on chain and checked there by both sides. What it does is pass
// messages: offers signed by the seller's Vyrion address, takes signed by
// the buyer's Base address (EIP-191), and the seller's progress updates.
// A board that lied could at worst waste people's time; it cannot make
// anyone lose coins. It also checks a buyer's Base balance before passing a
// take on, and limits takes per buyer, per offer and per IP address, so a
// seller's VYRN is not tied up by people who cannot pay.
package board

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// Times for board swaps: shorter than code swaps (26 h / 12 h / 6 h) since
// both sides act within minutes, and a buyer who walks away should tie up
// the seller's VYRN for hours, not a day.
const (
	InitLife = 6 * time.Hour    // the seller's VYRN lock
	RespLife = 2 * time.Hour    // the buyer's Base lock
	LockBy   = 30 * time.Minute // the buyer locks within this of the seller's lock
	// the seller's VYRN lock must outlast the buyer's Base lock by this
	// (buyers claim their VYRN after the seller claims, before the Base lock ends)
	minLockGap = 3 * time.Hour

	confMargin = 10 * time.Minute // on top of the confirmation wait: the lock reaching a block, slow blocks
	payWindow  = 20 * time.Minute // the buyer's time to pay once the seller's lock is confirmed
	claimRoom  = 90 * time.Minute // the seller's time to claim after the last moment the buyer may pay

	maxOffers         = 500
	maxOffersPerMaker = 10
	maxOfferLife      = 7 * 24 * time.Hour
	maxTakes          = 5000
	takeTTL           = 72 * time.Hour // takes are kept this long after their last change
	newTakeTimeout    = 5 * time.Minute
)

// TakeTiming is the schedule for a take of vyrn units, counted from the
// moment the seller starts locking: the buyer may pay until lockBy, the
// buyer's Base lock lasts respLife and the seller's VYRN lock initLife. A
// bigger take waits for more confirmations of the seller's lock, so its
// deadlines move out with it; small takes keep the base schedule.
func TakeTiming(vyrn uint64) (lockBy, respLife, initLife time.Duration) {
	wait := time.Duration(blockchain.RecommendedConfs(vyrn))*time.Minute + confMargin
	lockBy = max(LockBy, wait+payWindow)
	respLife = max(RespLife, lockBy+claimRoom)
	initLife = max(InitLife, respLife+minLockGap+time.Hour)
	return
}

// Offer is a seller's standing offer: up to VyrnMax VYRN (at least VyrnMin
// per take) at Price coin per VYRN, paid to MakerBase on Base.
type Offer struct {
	V         int    `json:"v"`
	Network   string `json:"network"`
	Coin      string `json:"coin"`       // USDC or ETH
	Price     string `json:"price"`      // coin per 1 VYRN, decimal
	VyrnMin   string `json:"vyrn_min"`   // decimal VYRN
	VyrnMax   string `json:"vyrn_max"`   // decimal VYRN (total for the offer)
	MaxOpen   int    `json:"max_open"`   // takes in progress at once
	MakerV    string `json:"maker_v"`    // the seller's Vyrion address (signs)
	MakerBase string `json:"maker_base"` // receives the coin on Base
	Expires   int64  `json:"expires"`
	Nonce     string `json:"nonce"`
}

// canonical is the exact text the seller signs.
func (o *Offer) canonical() string {
	return fmt.Sprintf("Vyrion swap offer v%d\nnetwork %s\nsell VYRN for %s at %s %s per VYRN\nmin %s VYRN, max %s VYRN, %d at once\nseller %s\nreceives at %s\nexpires %d\nnonce %s",
		o.V, o.Network, o.Coin, o.Price, o.Coin, o.VyrnMin, o.VyrnMax, o.MaxOpen, o.MakerV, o.MakerBase, o.Expires, o.Nonce)
}

// OfferText is what a wallet signs to publish o (exported for the wallet).
func OfferText(o *Offer) string { return o.canonical() }

func (o *Offer) id() string {
	h := sha256.Sum256([]byte(o.canonical()))
	return hex.EncodeToString(h[:12])
}

// Take states.
const (
	TakeNew      = "new"      // passed to the seller's wallet
	TakeLocked   = "locked"   // the seller locked VYRN; the buyer locks on Base
	TakeClaimed  = "claimed"  // the seller claimed the coin (secret public); VYRN goes to the buyer
	TakeDone     = "done"     // the buyer's VYRN claim is sent / confirmed
	TakeRejected = "rejected" // the seller's wallet did not start it (reason in Note)
	TakeExpired  = "expired"  // nobody locked in time, or locks refunded
)

// Take is a buyer taking (part of) an offer, and its progress.
type Take struct {
	ID        string `json:"id"`
	OfferID   string `json:"offer_id"`
	Coin      string `json:"coin"`
	Vyrn      string `json:"vyrn"`        // VYRN bought
	CoinAmt   string `json:"coin_amount"` // coin paid (decimal)
	BuyerV    string `json:"buyer_v"`     // receives VYRN
	BuyerBase string `json:"buyer_base"`  // pays on Base
	MakerV    string `json:"maker_v"`
	MakerBase string `json:"maker_base"`
	Created   int64  `json:"created"`
	Updated   int64  `json:"updated"`
	State     string `json:"state"`
	Note      string `json:"note,omitempty"`
	// set by the seller when it locks
	VLock      string `json:"vlock,omitempty"`       // Vyrion lock id
	Hash       string `json:"hash,omitempty"`        // swap hash (hex)
	T0         int64  `json:"t0,omitempty"`          // swap start
	BaseExpiry int64  `json:"base_expiry,omitempty"` // the buyer's lock must use exactly this expiry
	LockBy     int64  `json:"lock_by,omitempty"`     // ... and be made before this
	Secret     string `json:"secret,omitempty"`      // once public
	// the buyer's signed request, so the seller's wallet can check it too
	SignedAt int64  `json:"signed_at,omitempty"`
	BuyerSig string `json:"buyer_sig,omitempty"`
	ip       string
}

// TakeText is what a buyer signs (EIP-191 personal_sign) to take an offer.
func TakeText(offerID, vyrn, coinAmt, coin, buyerV, buyerBase string, ts int64) string {
	return fmt.Sprintf("Vyrion swap: buy %s VYRN for %s %s\noffer %s\nVYRN to %s\npaying from %s\ntime %d", vyrn, coinAmt, coin, offerID, buyerV, buyerBase, ts)
}

// UpdateText is what a seller signs to report progress on a take.
func UpdateText(u *Update) string {
	return fmt.Sprintf("Vyrion swap update\ntake %s\nstate %s\nvlock %s\nhash %s\nt0 %d\nbase_expiry %d\nlock_by %d\nsecret %s\nnote %s\ntime %d",
		u.TakeID, u.State, u.VLock, u.Hash, u.T0, u.BaseExpiry, u.LockBy, u.Secret, u.Note, u.Time)
}

// Update is a seller's signed progress report.
type Update struct {
	TakeID     string `json:"take_id"`
	State      string `json:"state"`
	VLock      string `json:"vlock,omitempty"`
	Hash       string `json:"hash,omitempty"`
	T0         int64  `json:"t0,omitempty"`
	BaseExpiry int64  `json:"base_expiry,omitempty"`
	LockBy     int64  `json:"lock_by,omitempty"`
	Secret     string `json:"secret,omitempty"`
	Note       string `json:"note,omitempty"`
	Time       int64  `json:"time"`
	Sig        string `json:"sig"`
}

// Board is the server side.
type Board struct {
	Dir     string // where board.json is kept
	Network string
	// VerifyVyrion checks a Vyrion signed message (the node's verifymessage).
	VerifyVyrion func(address, sig, message string) bool
	// ValidVyrion checks a Vyrion address of this network.
	ValidVyrion func(address string) bool
	// Base reads buyers' balances (nil: not checked).
	Base *altcoin.BaseRPC
	USDC altcoin.EVMAddress // the token offers in USDC are paid in
	// Lock reads a Vyrion lock: status, claim address, amount (units), hash.
	Lock func(id string) (LockView, bool)
	// ClaimFor sends the claim of a Vyrion lock with its secret (the coins
	// always go to the lock's claim address); nil: the board sends none.
	ClaimFor func(lockID, secretHex string) (string, error)
	// Ready verifies the Base side (chain id, contract code); nil: not checked.
	// Offers and purchases are refused until it passes.
	Ready   func() error
	ChainID uint64             // Base chain id
	HTLC    altcoin.EVMAddress // the Base swap contract
	Now     func() time.Time

	mu     sync.Mutex
	offers map[string]*boardOffer
	takes  map[string]*Take
	loaded bool
	ipTake map[string][]int64 // recent takes per IP
}

// LockView is what the board needs to know about a Vyrion lock.
type LockView struct {
	Status     string `json:"status"` // pending, active, expired, claimed, refunded
	Claim      string `json:"claim_address"`
	Amount     uint64 `json:"amount"` // units
	Hash       string `json:"hash"`
	ExpiryTime int64  `json:"expiry_time"`
	Confs      int    `json:"confirmations"`
	Recommend  int    `json:"recommended_confirmations"`
}

type boardOffer struct {
	Offer Offer  `json:"offer"`
	Sig   string `json:"sig"`
	ID    string `json:"id"`
	Sold  string `json:"sold"` // VYRN in takes that went through or are in progress
}

func (b *Board) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

type saved struct {
	Offers []*boardOffer `json:"offers"`
	Takes  []*Take       `json:"takes"`
}

func (b *Board) loadLocked() {
	if b.loaded {
		return
	}
	b.loaded = true
	b.offers, b.takes, b.ipTake = map[string]*boardOffer{}, map[string]*Take{}, map[string][]int64{}
	data, err := os.ReadFile(filepath.Join(b.Dir, "board.json"))
	if err != nil {
		return
	}
	var s saved
	if json.Unmarshal(data, &s) != nil {
		return
	}
	for _, o := range s.Offers {
		b.offers[o.ID] = o
	}
	for _, t := range s.Takes {
		b.takes[t.ID] = t
	}
}

func (b *Board) saveLocked() {
	s := saved{}
	for _, o := range b.offers {
		s.Offers = append(s.Offers, o)
	}
	for _, t := range b.takes {
		s.Takes = append(s.Takes, t)
	}
	data, _ := json.MarshalIndent(s, "", " ")
	tmp := filepath.Join(b.Dir, "board.json.tmp")
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(b.Dir, "board.json"))
	}
}

// expireLocked drops expired offers and old takes.
func (b *Board) expireLocked() {
	now := b.now().Unix()
	for id, o := range b.offers {
		if o.Offer.Expires < now && b.openTakes(id) == 0 {
			delete(b.offers, id)
		}
	}
	for id, t := range b.takes {
		if t.State == TakeNew && now-t.Created > int64(newTakeTimeout/time.Second) {
			t.State, t.Note, t.Updated = TakeExpired, "the seller's wallet did not answer in time", now
		}
		if (t.State == TakeLocked) && t.LockBy > 0 && now > t.BaseExpiry+3600 {
			t.State, t.Updated = TakeExpired, now
		}
		if now-t.Updated > int64(takeTTL/time.Second) {
			delete(b.takes, id)
		}
	}
}

func (b *Board) openTakes(offerID string) int {
	n := 0
	for _, t := range b.takes {
		if t.OfferID == offerID && (t.State == TakeNew || t.State == TakeLocked) {
			n++
		}
	}
	return n
}

// ---- amounts -----------------------------------------------------------------------------

// ParseAmount reads a positive decimal with at most dec decimals into units
// of 10^-dec.
func ParseAmount(s string, dec int) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if !regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,18})?$`).MatchString(s) {
		return nil, fmt.Errorf("bad amount %q", s)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > dec {
		return nil, fmt.Errorf("%q has more than %d decimals", s, dec)
	}
	frac += strings.Repeat("0", dec-len(frac))
	v, _ := new(big.Int).SetString(whole+frac, 10)
	if v.Sign() <= 0 {
		return nil, fmt.Errorf("amount must be above zero")
	}
	return v, nil
}

// FormatAmount writes v (units of 10^-dec) as a decimal without trailing zeros.
func FormatAmount(v *big.Int, dec int) string {
	s := v.String()
	if len(s) <= dec {
		s = strings.Repeat("0", dec-len(s)+1) + s
	}
	w, f := s[:len(s)-dec], strings.TrimRight(s[len(s)-dec:], "0")
	if f == "" {
		return w
	}
	return w + "." + f
}

// CoinDecimals: what the board counts in (USDC 6, ETH 8: the wallet's units).
func CoinDecimals(coin string) int {
	if coin == "USDC" {
		return 6
	}
	return 8
}

// CoinFor is the coin owed for vyrn at price, rounded up to the coin's
// decimals (the seller never gets less than the price).
func CoinFor(vyrn, price string, coin string) (string, error) {
	v, err := ParseAmount(vyrn, 8)
	if err != nil {
		return "", err
	}
	dec := CoinDecimals(coin)
	p, err := ParseAmount(price, dec)
	if err != nil {
		return "", err
	}
	// v (1e8) * p (1e dec) / 1e8 → 1e dec, rounded up
	n := new(big.Int).Mul(v, p)
	q, r := new(big.Int).QuoRem(n, big.NewInt(100_000_000), new(big.Int))
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return FormatAmount(q, dec), nil
}

func randID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ---- operations (used by the HTTP handlers) -------------------------------------------------

func (b *Board) checkOffer(o *Offer) error {
	if o.V != 1 || o.Network != b.Network {
		return errors.New("offer for another version or network")
	}
	if o.Coin != "USDC" && o.Coin != "ETH" {
		return errors.New("offers are in USDC or ETH on Base")
	}
	if _, err := ParseAmount(o.Price, CoinDecimals(o.Coin)); err != nil {
		return fmt.Errorf("price: %v", err)
	}
	mn, err1 := ParseAmount(o.VyrnMin, 8)
	mx, err2 := ParseAmount(o.VyrnMax, 8)
	if err1 != nil || err2 != nil || mn.Cmp(mx) > 0 {
		return errors.New("bad VYRN amounts (min must not exceed max)")
	}
	if o.MaxOpen < 1 || o.MaxOpen > 20 {
		return errors.New("max_open must be 1 to 20")
	}
	if b.ValidVyrion != nil && !b.ValidVyrion(o.MakerV) {
		return errors.New("bad seller Vyrion address")
	}
	if _, err := altcoin.ParseEVMAddress(o.MakerBase); err != nil {
		return fmt.Errorf("seller Base address: %v", err)
	}
	now := b.now().Unix()
	if o.Expires <= now || o.Expires > now+int64(maxOfferLife/time.Second) {
		return errors.New("an offer expires within 7 days")
	}
	if len(o.Nonce) < 8 || len(o.Nonce) > 64 {
		return errors.New("bad nonce")
	}
	return nil
}

func (b *Board) ready() error {
	if b.HTLC.IsZero() {
		return errors.New("the offer board is not set up (no Base swap contract)")
	}
	if b.Ready != nil {
		if err := b.Ready(); err != nil {
			return fmt.Errorf("the offer board cannot check the Base swap contract right now: %v", err)
		}
	}
	return nil
}

// Publish adds a signed offer; it returns its id.
func (b *Board) Publish(o Offer, sig string) (string, error) {
	if err := b.ready(); err != nil {
		return "", err
	}
	if err := b.checkOffer(&o); err != nil {
		return "", err
	}
	if b.VerifyVyrion == nil || !b.VerifyVyrion(o.MakerV, sig, o.canonical()) {
		return "", errors.New("the offer's signature does not match the seller's address")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	b.expireLocked()
	id := o.id()
	if b.offers[id] != nil {
		return id, nil
	}
	n := 0
	for _, x := range b.offers {
		if x.Offer.MakerV == o.MakerV {
			n++
		}
	}
	if n >= maxOffersPerMaker {
		return "", errors.New("this seller already has 10 offers on the board")
	}
	if len(b.offers) >= maxOffers {
		return "", errors.New("the board is full; try again later")
	}
	b.offers[id] = &boardOffer{Offer: o, Sig: sig, ID: id, Sold: "0"}
	b.saveLocked()
	return id, nil
}

// Withdraw removes an offer (signed "withdraw <id>" by the seller).
func (b *Board) Withdraw(id, sig string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	o := b.offers[id]
	if o == nil {
		return errors.New("no such offer")
	}
	if b.VerifyVyrion == nil || !b.VerifyVyrion(o.Offer.MakerV, sig, "Vyrion swap: withdraw offer "+id) {
		return errors.New("signature does not match the seller")
	}
	delete(b.offers, id)
	b.saveLocked()
	return nil
}

// OfferView is an offer as the board shows it.
type OfferView struct {
	ID        string `json:"id"`
	Coin      string `json:"coin"`
	Price     string `json:"price"`
	VyrnMin   string `json:"vyrn_min"`
	VyrnLeft  string `json:"vyrn_available"`
	MakerV    string `json:"maker_v"`
	MakerBase string `json:"maker_base"`
	Expires   int64  `json:"expires"`
	Busy      bool   `json:"busy"` // all its slots are in use right now
	Completed int    `json:"completed"`
}

// Offers lists open offers, best price first.
func (b *Board) Offers(coin string) []OfferView {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	b.expireLocked()
	var out []OfferView
	for id, o := range b.offers {
		if coin != "" && o.Offer.Coin != coin {
			continue
		}
		left := b.leftLocked(o)
		mn, _ := ParseAmount(o.Offer.VyrnMin, 8)
		if left.Cmp(mn) < 0 {
			continue
		}
		done := 0
		for _, t := range b.takes {
			if t.OfferID == id && (t.State == TakeDone || t.State == TakeClaimed) {
				done++
			}
		}
		out = append(out, OfferView{ID: id, Coin: o.Offer.Coin, Price: o.Offer.Price, VyrnMin: o.Offer.VyrnMin, VyrnLeft: FormatAmount(left, 8),
			MakerV: o.Offer.MakerV, MakerBase: o.Offer.MakerBase, Expires: o.Offer.Expires, Busy: b.openTakes(id) >= o.Offer.MaxOpen, Completed: done})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Coin != out[j].Coin {
			return out[i].Coin > out[j].Coin // USDC first
		}
		pi, _ := ParseAmount(out[i].Price, CoinDecimals(out[i].Coin))
		pj, _ := ParseAmount(out[j].Price, CoinDecimals(out[j].Coin))
		return pi.Cmp(pj) < 0
	})
	return out
}

// leftLocked is the VYRN still available in an offer.
func (b *Board) leftLocked(o *boardOffer) *big.Int {
	mx, _ := ParseAmount(o.Offer.VyrnMax, 8)
	used := new(big.Int)
	for _, t := range b.takes {
		if t.OfferID == o.ID && t.State != TakeRejected && t.State != TakeExpired {
			v, err := ParseAmount(t.Vyrn, 8)
			if err == nil {
				used.Add(used, v)
			}
		}
	}
	return new(big.Int).Sub(mx, used)
}

// TakeReq is a buyer's request.
type TakeReq struct {
	OfferID   string `json:"offer_id"`
	Vyrn      string `json:"vyrn"`
	BuyerV    string `json:"buyer_v"`
	BuyerBase string `json:"buyer_base"`
	Time      int64  `json:"time"`
	Sig       string `json:"sig"` // EIP-191 signature by BuyerBase, hex
}

// NewTake checks and records a buyer's take; it returns the take.
func (b *Board) NewTake(r TakeReq, ip string) (*Take, error) {
	if err := b.ready(); err != nil {
		return nil, err
	}
	now := b.now().Unix()
	if r.Time < now-600 || r.Time > now+120 {
		return nil, errors.New("the request's time is off: check your device's clock")
	}
	if b.ValidVyrion != nil && !b.ValidVyrion(strings.TrimSpace(r.BuyerV)) {
		return nil, errors.New("that is not a valid Vyrion address: copy it from the Vyrion wallet (Receive)")
	}
	buyer, err := altcoin.ParseEVMAddress(r.BuyerBase)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.loadLocked()
	b.expireLocked()
	o := b.offers[r.OfferID]
	if o == nil {
		b.mu.Unlock()
		return nil, errors.New("this offer is no longer on the board")
	}
	off := o.Offer
	coinAmt, err := CoinFor(r.Vyrn, off.Price, off.Coin)
	if err != nil {
		b.mu.Unlock()
		return nil, err
	}
	v, _ := ParseAmount(r.Vyrn, 8)
	mn, _ := ParseAmount(off.VyrnMin, 8)
	if v.Cmp(mn) < 0 {
		b.mu.Unlock()
		return nil, fmt.Errorf("the smallest purchase from this offer is %s VYRN", off.VyrnMin)
	}
	if v.Cmp(b.leftLocked(o)) > 0 {
		b.mu.Unlock()
		return nil, fmt.Errorf("this offer has %s VYRN left", FormatAmount(b.leftLocked(o), 8))
	}
	if b.openTakes(r.OfferID) >= off.MaxOpen {
		b.mu.Unlock()
		return nil, errors.New("this seller is busy with other buyers right now; try again in a few minutes or pick another offer")
	}
	if strings.EqualFold(off.MakerBase, buyer.String()) || off.MakerV == r.BuyerV {
		b.mu.Unlock()
		return nil, errors.New("you cannot take your own offer")
	}
	for _, t := range b.takes {
		if (t.State == TakeNew || t.State == TakeLocked) && (strings.EqualFold(t.BuyerBase, buyer.String()) || t.BuyerV == r.BuyerV) {
			b.mu.Unlock()
			return nil, errors.New("you already have a purchase in progress; finish it first")
		}
	}
	recent := b.ipTake[ip][:0]
	for _, ts := range b.ipTake[ip] {
		if now-ts < 3600 {
			recent = append(recent, ts)
		}
	}
	b.ipTake[ip] = recent
	if len(recent) >= 5 {
		b.mu.Unlock()
		return nil, errors.New("too many purchases from this network in the last hour; try again later")
	}
	if len(b.takes) >= maxTakes {
		b.mu.Unlock()
		return nil, errors.New("the board is busy; try again later")
	}
	b.mu.Unlock()

	// the buyer signed exactly this
	msg := TakeText(r.OfferID, FormatAmount(v, 8), coinAmt, off.Coin, r.BuyerV, buyer.String(), r.Time)
	sig, err := hex.DecodeString(strings.TrimPrefix(r.Sig, "0x"))
	if err != nil {
		return nil, errors.New("bad signature")
	}
	if len(sig) > altcoin.MaxWalletSig {
		return nil, errors.New("bad signature")
	}
	hash := altcoin.EIP191Hash([]byte(msg))
	if !altcoin.IsECDSAFrom(buyer, hash, sig) {
		// a smart wallet (the Base app with a passkey, Safe, ...): checked on Base
		ok := false
		if b.Base != nil {
			var verr error
			if ok, verr = b.Base.VerifyWalletSig(buyer, hash, sig); verr != nil {
				return nil, errors.New("could not check your wallet's signature on Base right now; try again in a minute")
			}
		}
		if !ok {
			return nil, errors.New("the signature does not match your Base address")
		}
	}
	// can they pay? (checked again by the seller's wallet)
	if b.Base != nil {
		if err := b.canPay(buyer, off.Coin, coinAmt); err != nil {
			return nil, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openTakes(r.OfferID) >= off.MaxOpen || v.Cmp(b.leftLocked(o)) > 0 {
		return nil, errors.New("someone else just took this offer; try again")
	}
	t := &Take{ID: randID(), OfferID: r.OfferID, Coin: off.Coin, Vyrn: FormatAmount(v, 8), CoinAmt: coinAmt, BuyerV: r.BuyerV, BuyerBase: buyer.String(),
		MakerV: off.MakerV, MakerBase: off.MakerBase, Created: now, Updated: now, State: TakeNew, ip: ip,
		SignedAt: r.Time, BuyerSig: strings.TrimPrefix(r.Sig, "0x")}
	b.takes[t.ID] = t
	b.ipTake[ip] = append(b.ipTake[ip], now)
	b.saveLocked()
	c := *t // a copy: the board's own record changes under its lock
	return &c, nil
}

func (b *Board) canPay(buyer altcoin.EVMAddress, coin, amount string) error {
	eth, err := b.Base.Balance(buyer)
	if err != nil {
		return fmt.Errorf("could not check your Base balance: %v", err)
	}
	minGas := big.NewInt(30_000_000_000_000) // 0.00003 ETH: approve + lock at normal Base fees, with room
	if coin == "USDC" {
		amt, _ := ParseAmount(amount, 6)
		bal, err := b.Base.TokenBalance(b.USDC, buyer)
		if err != nil {
			return fmt.Errorf("could not check your USDC balance: %v", err)
		}
		if bal.Cmp(amt) < 0 {
			return fmt.Errorf("your Base wallet has %s USDC; this purchase needs %s", FormatAmount(bal, 6), amount)
		}
		if eth.Cmp(minGas) < 0 {
			return errors.New("your Base wallet needs a little ETH (about $0.10 worth) for network fees")
		}
		return nil
	}
	amt, _ := ParseAmount(amount, 8)
	need := new(big.Int).Add(new(big.Int).Mul(amt, big.NewInt(10_000_000_000)), minGas)
	if eth.Cmp(need) < 0 {
		return fmt.Errorf("your Base wallet has %s ETH; this purchase needs %s plus a little for network fees", altcoin.FormatWei(eth), amount)
	}
	return nil
}

// TakesFor lists a seller's takes that still need attention.
func (b *Board) TakesFor(makerV string) []*Take {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	b.expireLocked()
	var out []*Take
	for _, t := range b.takes {
		if t.MakerV == makerV && t.State != TakeDone && t.State != TakeRejected && t.State != TakeExpired {
			c := *t
			out = append(out, &c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created < out[j].Created })
	return out
}

// Get returns a take (a copy).
func (b *Board) Get(id string) (*Take, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	t := b.takes[id]
	if t == nil {
		return nil, false
	}
	c := *t
	return &c, true
}

var nextState = map[string][]string{
	TakeNew:     {TakeLocked, TakeRejected},
	TakeLocked:  {TakeClaimed, TakeDone, TakeExpired},
	TakeClaimed: {TakeDone},
}

// Apply records a seller's signed update.
func (b *Board) Apply(u Update) error {
	now := b.now().Unix()
	if u.Time < now-600 || u.Time > now+120 {
		return errors.New("update time is off")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	t := b.takes[u.TakeID]
	if t == nil {
		return errors.New("no such take")
	}
	if b.VerifyVyrion == nil || !b.VerifyVyrion(t.MakerV, u.Sig, UpdateText(&u)) {
		return errors.New("update signature does not match the seller")
	}
	if u.State == t.State {
		return nil
	}
	ok := false
	for _, s := range nextState[t.State] {
		ok = ok || s == u.State
	}
	if !ok {
		return fmt.Errorf("a take cannot go from %s to %s", t.State, u.State)
	}
	if u.State == TakeLocked {
		if u.VLock == "" || len(u.Hash) != 64 || u.T0 == 0 || u.BaseExpiry <= now || u.LockBy <= now {
			return errors.New("a locked update needs the lock, hash and deadlines")
		}
		if h, err := hex.DecodeString(u.Hash); err != nil || len(h) != 32 || altcoin.WeakSecretHash([32]byte(h)) {
			return errors.New("that swap hash is not usable")
		}
		t.VLock, t.Hash, t.T0, t.BaseExpiry, t.LockBy = u.VLock, strings.ToLower(u.Hash), u.T0, u.BaseExpiry, u.LockBy
	}
	if u.Secret != "" {
		sec, err := hex.DecodeString(u.Secret)
		h := sha256.Sum256(sec)
		if err != nil || len(sec) != 32 || hex.EncodeToString(h[:]) != t.Hash {
			return errors.New("that secret does not match the swap")
		}
		t.Secret = u.Secret
	}
	t.State, t.Note, t.Updated = u.State, clip(u.Note, 300), now
	b.saveLocked()
	return nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
