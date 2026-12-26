// Package swap runs atomic swaps of VYRN against Dogecoin, Litecoin and Dash
// from the wallet.
//
// Two people agree a trade with two copy-paste codes: the maker's offer
// code and the taker's accept code. After that the wallets do everything on
// chain by themselves: lock, wait for safe confirmations, claim, and refund
// if the other side disappears. Nobody can end up with both sides.
//
// The maker always makes the secret and locks first, with the longer
// deadline; the taker locks second, with the shorter one, and only once the
// maker's lock is confirmed. Both deadlines are fixed by the time in the
// accept code (T0), so each wallet can work out the other coin's
// contract address without further messages:
//
//	maker's lock expires   T0 + 26 h
//	taker's lock expires   T0 + 12 h
//	maker must lock by     T0 + 1 h   (otherwise the swap is cancelled)
//	taker locks no later   T0 + 6 h   (otherwise it walks away; nothing of its is locked)
//	maker claims no later  1 h before the taker's lock expires
//
// The maker claims the taker's lock (revealing the secret on that chain);
// the taker reads the secret there and claims the maker's lock, with at
// least 14 hours to spare. Every step is idempotent: signed coin
// transactions are stored before they are broadcast and re-broadcast as is;
// Vyrion locks are looked up on chain before one is made.
package swap

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/board"
)

const (
	OfferTTL    = time.Hour
	StartWithin = time.Hour      // maker must lock within this after T0
	InitLife    = 26 * time.Hour // maker's (initiator's) lock
	RespLife    = 12 * time.Hour // taker's (responder's) lock
	TakerLockBy = 6 * time.Hour  // taker locks no later than T0 + this
	ClaimSafety = time.Hour      // maker claims no later than this before the taker's lock expires
	RefundGrace = 10 * time.Minute
	DogeEvery   = 90 * time.Second // between coin data service queries per swap
	DogeBackoff = 5 * time.Minute
	MinDoge     = 10 * altcoin.Coin        // Dogecoin (see altcoin.Chain for each coin)
	MaxDoge     = 1_000_000 * altcoin.Coin // Dogecoin
	MinVyrn     = 100_000_000              // 1 VYRN
	// The direction names date from 0.22.1 (Dogecoin only) and stay as they
	// are in codes and records; "doge" there means the swap's other coin.
	DirSellVyrn   = "vyrn_to_doge" // maker gives VYRN, gets the other coin
	DirSellDoge   = "doge_to_vyrn" // maker gives the other coin, gets VYRN
	codePrefixOff = "VYRNSWAP-OFFER-"
	codePrefixAcc = "VYRNSWAP-ACCEPT-"
	stateFileName = "swaps.json"
	storeVersion  = 1
)

// DogeConfirmations to wait for on a Dogecoin lock of this size.
func DogeConfirmations(koinu int64) int { return altcoin.DOGE.Confirmations(koinu) }

// LockInfo is a Vyrion hash lock as the engine needs it.
type LockInfo struct {
	ID            string
	Status        string // pending | active | expired | claimed | refunded
	Amount        uint64
	Claim         string
	Hash          [32]byte
	ExpiryTime    int64
	Confirmations uint64
	Recommended   uint64
	Secret        [32]byte
	HasSecret     bool
}

// Vyrion is the wallet and chain side of a swap (implemented by the node).
type Vyrion interface {
	Network() string
	Unlocked() bool
	NewSecret() ([32]byte, error)           // a new hash (secret kept in the wallet seed)
	Secret(hash [32]byte) ([32]byte, error) // the wallet's secret for hash
	Address() (string, error)               // this wallet's receive address
	ValidAddress(a string) bool
	IsMine(a string) bool
	Spendable() uint64
	MaxLock() uint64
	CreateLock(claim string, amount uint64, hash [32]byte, secs int64, refund string) (string, error)
	FindLock(claim string, hash [32]byte) (LockInfo, bool) // chain or mempool
	Lock(id string) (LockInfo, bool)
	Claim(id string, secret [32]byte) (string, error)
	Refund(id string) (string, error)
	Format(units uint64) string
}

// Alt is one other coin's side: chain, network, data service and the
// wallet's key for it.
type Alt struct {
	Chain   *altcoin.Chain
	Net     *altcoin.Net
	Backend altcoin.Backend  // UTXO coins
	XRPL    *altcoin.XRPL    // XRP
	Horizon *altcoin.Horizon // Stellar (Chain.Stellar)
	Base    *BaseConf        // Base ETH / USDC (Chain.EVM)
	Key     func() (altcoin.Key, error)
}

// Address is the wallet's address on this coin for key k.
func (a *Alt) Address(k altcoin.Key) string {
	if a.Chain.Stellar {
		return altcoin.XLMAddress(altcoin.XLMPub(k.Ed25519()))
	}
	if a.Chain.EVM {
		return k.EVMAddress().String()
	}
	return a.Net.PKHAddress(k.PKH())
}

// CheckSwapAddress checks an address a swap code carries.
func (a *Alt) CheckSwapAddress(s string) error {
	if a.Chain.Stellar {
		_, err := altcoin.DecodeXLMAddress(s)
		return err
	}
	if a.Chain.EVM {
		_, err := altcoin.ParseEVMAddress(s)
		return err
	}
	_, err := a.Net.DecodePKH(s)
	return err
}

// Service names the data service the coin uses.
func (a *Alt) Service() string {
	if a.XRPL != nil {
		return a.XRPL.Name()
	}
	if a.Horizon != nil {
		return a.Horizon.Name()
	}
	if a.Base != nil && a.Base.RPC != nil {
		return a.Base.RPC.Name()
	}
	if a.Backend != nil {
		return a.Backend.Name()
	}
	return "none"
}

// Dogecoin is the 0.22.1 name of Alt.
type Dogecoin = Alt

type Event struct {
	T   int64  `json:"t"`
	Msg string `json:"msg"`
}

// Swap is one swap from this wallet's point of view.
type Swap struct {
	ID       string `json:"id"`
	Role     string `json:"role"` // maker | taker
	Dir      string `json:"dir"`
	Coin     string `json:"coin,omitempty"` // other coin's ticker; "" = DOGE (0.22.1 records)
	Vyrn     uint64 `json:"vyrn"`           // units
	Doge     int64  `json:"doge"`           // the other coin's amount, base units
	Hash     string `json:"hash"`
	Created  int64  `json:"created"`
	Expires  int64  `json:"offer_expires"`
	T0       int64  `json:"t0,omitempty"`
	ILife    int64  `json:"init_life"` // seconds: maker's lock lifetime from T0
	RLife    int64  `json:"resp_life"` // seconds: taker's lock lifetime from T0
	MakerV   string `json:"maker_vyrn"`
	MakerD   string `json:"maker_doge"` // maker's address on the other coin
	TakerV   string `json:"taker_vyrn,omitempty"`
	TakerD   string `json:"taker_doge,omitempty"`
	State    string `json:"state"`
	Outcome  string `json:"outcome,omitempty"`    // completed | refunded | cancelled
	VLockID  string `json:"vyrn_lock,omitempty"`  // our own Vyrion lock
	VOtherID string `json:"vyrn_other,omitempty"` // the other side's Vyrion lock
	// other coin: our funding of a contract, the other side's, and our spend of one
	FundRaw    string                `json:"fund_raw,omitempty"`
	FundTx     string                `json:"fund_tx,omitempty"`
	OtherFund  string                `json:"other_fund,omitempty"` // txid:vout of the contract we spend (XRP: owner:sequence:ledger:0; XLM: escrow account:0)
	OtherValue int64                 `json:"other_value,omitempty"`
	SpendRaw   string                `json:"spend_raw,omitempty"`
	SpendTx    string                `json:"spend_tx,omitempty"`
	XSpend     *xrpSpend             `json:"xrp_spend,omitempty"`   // XRP: what SpendRaw is, to sign it again if it expires
	XFail      string                `json:"xrp_fail,omitempty"`    // XRP: the last result code that failed (tec...)
	XFailAt    int64                 `json:"xrp_fail_at,omitempty"` // and when: no new attempt for a while
	XLedger    uint32                `json:"xrp_ledger,omitempty"`  // XRP: ledger our escrow was created in
	BaseTx     map[string]*BaseTxRec `json:"base_tx,omitempty"`     // Base: our approve / fund / spend transactions
	Secret     string                `json:"secret,omitempty"`      // learned from the other side's claim (taker)
	LastError  string                `json:"last_error,omitempty"`
	NextDoge   int64                 `json:"-"`
	Events     []Event               `json:"events"`
	OfferCode  string                `json:"offer_code,omitempty"`
	AcceptCode string                `json:"accept_code,omitempty"`
	// offer board purchases (see boardlink.go)
	Board          string `json:"board_take,omitempty"`    // the board's take id
	BoardOffer     string `json:"board_offer,omitempty"`   // our published offer
	BoardMaker     string `json:"board_maker,omitempty"`   // the address that signs our updates
	BoardLockBy    int64  `json:"board_lock_by,omitempty"` // seconds after T0 the buyer may pay (0 = board.LockBy)
	BoardSent      string `json:"board_sent,omitempty"`    // the last state reported
	BoardDelivered bool   `json:"board_delivered,omitempty"`
}

func (s *Swap) hash() [32]byte {
	var h [32]byte
	b, _ := hex.DecodeString(s.Hash)
	copy(h[:], b)
	return h
}
func (s *Swap) initExpiry() int64 { return s.T0 + s.ILife }
func (s *Swap) respExpiry() int64 { return s.T0 + s.RLife }

// boardPayBy is when the buyer of a board swap must have paid.
func (s *Swap) boardPayBy() int64 {
	if s.BoardLockBy > 0 {
		return s.T0 + s.BoardLockBy
	}
	return s.T0 + int64(board.LockBy/time.Second)
}
func (s *Swap) done() bool { return s.State == "done" }

// iLockDoge: the maker's (initiator's) lock is on the other coin.
func (s *Swap) iLockDoge() bool { return s.Dir == DirSellDoge }

// Ticker of the swap's other coin.
func (s *Swap) Ticker() string {
	if s.Coin == "" {
		return "DOGE"
	}
	return s.Coin
}

type store struct {
	Version   int          `json:"version"`
	Swaps     []*Swap      `json:"swaps"`
	Published []*Published `json:"board_offers,omitempty"`
}

// Timing holds the swap deadlines; Default on every real network. Tests on
// regtest may scale them down (setting swaptimescale), both wallets alike:
// the lock lifetimes travel in the accept code and must match.
type Timing struct {
	OfferTTL, StartWithin, InitLife, RespLife, TakerLockBy, ClaimSafety, RefundGrace, DogeEvery, DogeBackoff time.Duration
}

var Default = Timing{OfferTTL, StartWithin, InitLife, RespLife, TakerLockBy, ClaimSafety, RefundGrace, DogeEvery, DogeBackoff}

// Scaled divides every duration by f (regtest tests only).
func (t Timing) Scaled(f float64) Timing {
	d := func(x time.Duration) time.Duration { return time.Duration(float64(x) / f) }
	return Timing{d(t.OfferTTL), d(t.StartWithin), d(t.InitLife), d(t.RespLife), d(t.TakerLockBy), d(t.ClaimSafety), d(t.RefundGrace), d(t.DogeEvery), d(t.DogeBackoff)}
}

type Engine struct {
	T    Timing
	mu   sync.Mutex
	dir  string
	v    Vyrion
	alts map[string]*Alt // by ticker
	log  *slog.Logger
	Now  func() time.Time
	st   store
	quit chan struct{}
	wg   sync.WaitGroup

	Board       *BoardLink // the offer board (nil: none)
	boardPolled int64
	boardDone   map[string]bool // takes this wallet refused (not asked again)
}

// Open loads the swaps saved in dir. alts are the coins this wallet can
// swap against (each with its chain set; a nil Chain means Dogecoin).
func Open(dir string, v Vyrion, alts []*Alt, log *slog.Logger) (*Engine, error) {
	if log == nil {
		log = slog.Default()
	}
	m := map[string]*Alt{}
	for _, a := range alts {
		if a == nil {
			continue
		}
		if a.Chain == nil {
			a.Chain = altcoin.DOGE
		}
		m[a.Chain.Ticker] = a
	}
	e := &Engine{T: Default, dir: dir, v: v, alts: m, log: log, Now: time.Now, st: store{Version: storeVersion}, quit: make(chan struct{})}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err == nil {
		if err := json.Unmarshal(b, &e.st); err != nil {
			return nil, fmt.Errorf("swap records %s are damaged (%v); restore %s.bak", filepath.Join(dir, stateFileName), err, stateFileName)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return e, nil
}

func (e *Engine) saveLocked() error {
	b, err := json.MarshalIndent(e.st, "", " ")
	if err != nil {
		return err
	}
	p := filepath.Join(e.dir, stateFileName)
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); err == nil {
		_ = os.Rename(p, p+".bak")
	}
	return os.Rename(tmp, p)
}

func (e *Engine) event(s *Swap, f string, a ...any) {
	msg := fmt.Sprintf(f, a...)
	s.Events = append(s.Events, Event{T: e.Now().Unix(), Msg: msg})
	if len(s.Events) > 200 {
		s.Events = s.Events[len(s.Events)-200:]
	}
	e.log.Info("swap "+short(s.ID)+": "+msg, "state", s.State)
}

// alt is the swap's other coin. A swap whose coin this wallet does not have
// (it cannot happen: codes for unknown coins are refused) gets an Alt whose
// service always fails, so it waits rather than crashes.
func (e *Engine) alt(s *Swap) *Alt {
	if a := e.alts[s.Ticker()]; a != nil {
		return a
	}
	c := altcoin.ChainByTicker(s.Ticker())
	if c == nil {
		c = altcoin.DOGE
	}
	return &Alt{Chain: c, Net: c.Net(e.v.Network()), Backend: noBackend{c.Name}, Key: func() (altcoin.Key, error) {
		return altcoin.Key{}, fmt.Errorf("%s is not set up in this wallet", c.Name)
	}}
}

// Alt is the coin with this ticker ("" = DOGE), or an error.
func (e *Engine) Alt(ticker string) (*Alt, error) {
	c := altcoin.ChainByTicker(ticker)
	if c == nil {
		return nil, fmt.Errorf("unknown coin %q (this wallet swaps %s)", ticker, altcoin.Tickers())
	}
	a := e.alts[c.Ticker]
	if a == nil {
		return nil, fmt.Errorf("%s swaps are not set up in this wallet", c.Name)
	}
	return a, nil
}

// Alts are the coins this wallet can swap against, in display order.
func (e *Engine) Alts() []*Alt {
	var out []*Alt
	for _, c := range altcoin.Chains {
		if a := e.alts[c.Ticker]; a != nil {
			out = append(out, a)
		}
	}
	return out
}

type noBackend struct{ name string }

func (n noBackend) err() error                            { return fmt.Errorf("%s is not set up in this wallet", n.name) }
func (n noBackend) Name() string                          { return "none" }
func (n noBackend) Height() (int64, error)                { return 0, n.err() }
func (n noBackend) UTXOs(string) ([]altcoin.UTXO, error)  { return nil, n.err() }
func (n noBackend) AddressTxIDs(string) ([]string, error) { return nil, n.err() }
func (n noBackend) RawTx(string) ([]byte, int, error)     { return nil, 0, n.err() }
func (n noBackend) Broadcast([]byte) (string, error)      { return "", n.err() }

func (e *Engine) find(id string) *Swap {
	for _, s := range e.st.Swaps {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// ---- codes --------------------------------------------------------------------

// Codes: version 1 is a Dogecoin swap (as in 0.22.1, which refuses any other
// version); version 2 carries Coin (LTC, DASH), so a 0.22.1 wallet answers
// "made by a newer wallet" instead of mistaking it for Dogecoin.
type offerCode struct {
	V       int    `json:"v"`
	Coin    string `json:"coin,omitempty"`
	Net     string `json:"net"`
	ID      string `json:"id"`
	Dir     string `json:"dir"`
	Vyrn    uint64 `json:"vyrn"`
	Doge    int64  `json:"doge"`
	Hash    string `json:"hash"`
	MakerV  string `json:"mv"`
	MakerD  string `json:"md"`
	Expires int64  `json:"exp"`
}

type acceptCode struct {
	V      int    `json:"v"`
	Coin   string `json:"coin,omitempty"`
	Net    string `json:"net"`
	ID     string `json:"id"`
	Dir    string `json:"dir"`
	Vyrn   uint64 `json:"vyrn"`
	Doge   int64  `json:"doge"`
	Hash   string `json:"hash"`
	TakerV string `json:"tv"`
	TakerD string `json:"td"`
	T0     int64  `json:"t0"`
	IL     int64  `json:"il"`
	RL     int64  `json:"rl"`
}

func encodeCode(prefix string, v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b) + "-" + hex.EncodeToString(sum[:4])
}

func decodeCode(prefix, code string, v any) error {
	code = strings.Join(strings.Fields(code), "") // pasted across lines
	if !strings.HasPrefix(code, prefix) {
		if strings.HasPrefix(code, codePrefixOff) || strings.HasPrefix(code, codePrefixAcc) {
			if prefix == codePrefixOff {
				return errors.New("that is an accept code: paste it on the \"I made an offer\" side")
			}
			return errors.New("that is an offer code: paste it under \"I have a code\"")
		}
		return errors.New("not a Vyrion swap code (it should start with " + prefix + ")")
	}
	body := strings.TrimPrefix(code, prefix)
	i := strings.LastIndex(body, "-")
	if i < 0 {
		return errors.New("the code is incomplete: copy all of it")
	}
	b, err := base64.RawURLEncoding.DecodeString(body[:i])
	if err != nil {
		return errors.New("the code is damaged: copy all of it")
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:4]) != body[i+1:] {
		return errors.New("the code is damaged or incomplete: copy all of it")
	}
	return json.Unmarshal(b, v)
}

// codeVersion and coin field for a swap of this coin.
func codeVersion(ticker string) (int, string) {
	if ticker == "" || ticker == "DOGE" {
		return 1, ""
	}
	return 2, ticker
}

// codeCoin checks a code's version and coin and returns the ticker.
func codeCoin(v int, coin string) (string, error) {
	switch {
	case v == 1 && coin == "":
		return "DOGE", nil
	case v == 2 && coin != "" && coin != "DOGE":
		if c := altcoin.ChainByTicker(coin); c != nil && c.Ticker == coin {
			return coin, nil
		}
		return "", fmt.Errorf("this swap is for %q, which this wallet does not know: update this wallet", coin)
	case v > 2:
		return "", errors.New("this code was made by a newer wallet: update this wallet")
	}
	return "", errors.New("the code is damaged")
}

// ---- user actions -------------------------------------------------------------

func (e *Engine) checkAmounts(c *altcoin.Chain, vyrn uint64, dg int64) error {
	if vyrn < MinVyrn {
		return fmt.Errorf("the smallest swap is %s VYRN", e.v.Format(MinVyrn))
	}
	if mx := e.v.MaxLock(); vyrn > mx {
		return fmt.Errorf("the largest swap is %s VYRN (setting lockmaxamount); split bigger trades", e.v.Format(mx))
	}
	if mx := e.maxConfirmable(); vyrn > mx {
		return fmt.Errorf("the largest code swap is %s VYRN: bigger locks need more confirmations than the swap's deadlines allow; split bigger trades", e.v.Format(mx))
	}
	if err := c.CheckAmount(dg); err != nil {
		return err
	}
	if dg < c.MinSwap {
		return fmt.Errorf("the smallest swap is %s %s (%s network fees)", altcoin.Format(c.MinSwap), c.Ticker, c.Name)
	}
	if dg > c.MaxSwap {
		return fmt.Errorf("the largest swap is %s %s", altcoin.Format(c.MaxSwap), c.Ticker)
	}
	return nil
}

// maxConfirmable is the largest VYRN amount whose recommended confirmations
// (one block a minute, plus a margin) fit in both waits of a code swap: the
// taker's for the maker's lock (from the latest start to TakerLockBy) and
// the maker's for the taker's lock (from TakerLockBy to the last safe
// claim). Only checked with the real schedule (tests shrink time).
func (e *Engine) maxConfirmable() uint64 {
	if e.T != Default {
		return math.MaxUint64
	}
	window := min(e.T.TakerLockBy-e.T.StartWithin, e.T.RespLife-e.T.TakerLockBy-e.T.ClaimSafety) - 30*time.Minute
	var best uint64
	for _, v := range []uint64{100 * blockchain.Coin, 1_000 * blockchain.Coin, 10_000 * blockchain.Coin} {
		if time.Duration(blockchain.RecommendedConfs(v))*time.Minute <= window {
			best = v
		}
	}
	return best
}

// dogeBalance is the wallet's confirmed balance of coin a (base units).
func (e *Engine) dogeBalance(a *Alt) (int64, error) {
	k, err := a.Key()
	if err != nil {
		return 0, err
	}
	us, err := a.Backend.UTXOs(a.Net.PKHAddress(k.PKH()))
	if err != nil {
		return 0, err
	}
	var t int64
	for _, u := range us {
		if u.Confirmations > 0 {
			t += u.Value
		}
	}
	return t, nil
}

func (e *Engine) needDoge(a *Alt, amount int64) error {
	if a.Chain.EVM {
		return e.baseNeed(a, amount)
	}
	if a.Chain.Stellar {
		return e.xlmNeed(a, amount)
	}
	if a.Chain.Ledger {
		return e.xrpNeed(a, amount)
	}
	bal, err := e.dogeBalance(a)
	if err != nil {
		return fmt.Errorf("could not check your %s balance: %v", a.Chain.Name, err)
	}
	c := a.Chain
	if need := amount + c.FeeReserve; bal < need {
		return fmt.Errorf("you need %s %s confirmed in this wallet (the swap plus about %s %s for network fees); you have %s",
			altcoin.Format(need), c.Ticker, altcoin.Format(c.FeeReserve), c.Ticker, altcoin.Format(bal))
	}
	return nil
}

func (e *Engine) needVyrn(amount uint64) error {
	if sp := e.v.Spendable(); sp < amount+1_000_000 {
		return fmt.Errorf("you need %s VYRN spendable in one address (plus a small fee); you have %s", e.v.Format(amount), e.v.Format(sp))
	}
	return nil
}

func (e *Engine) myDoge(a *Alt) (string, error) {
	k, err := a.Key()
	if err != nil {
		return "", err
	}
	return a.Address(k), nil
}

// NewOffer creates a Dogecoin offer: dir is DirSellVyrn or DirSellDoge.
func (e *Engine) NewOffer(dir string, vyrn uint64, dg int64) (*Swap, error) {
	return e.NewOfferCoin("DOGE", dir, vyrn, dg)
}

// NewOfferCoin creates an offer against coin (a ticker): dir is DirSellVyrn
// (give VYRN, get the coin) or DirSellDoge (give the coin, get VYRN).
func (e *Engine) NewOfferCoin(coin, dir string, vyrn uint64, dg int64) (*Swap, error) {
	if dir != DirSellVyrn && dir != DirSellDoge {
		return nil, errors.New("unknown swap direction")
	}
	a, err := e.Alt(coin)
	if err != nil {
		return nil, err
	}
	if !e.v.Unlocked() {
		return nil, errors.New("unlock the wallet first")
	}
	if err := e.checkAmounts(a.Chain, vyrn, dg); err != nil {
		return nil, err
	}
	if dir == DirSellVyrn {
		if err := e.needVyrn(vyrn); err != nil {
			return nil, err
		}
		if a.Chain.Ledger { // the maker receives XRP/XLM: the claim needs an existing account
			if err := e.canReceive(a); err != nil {
				return nil, err
			}
		}
	} else if err := e.needDoge(a, dg); err != nil {
		return nil, err
	}
	mv, err := e.v.Address()
	if err != nil {
		return nil, err
	}
	md, err := e.myDoge(a)
	if err != nil {
		return nil, err
	}
	h, err := e.v.NewSecret()
	if err != nil {
		return nil, err
	}
	var idb [8]byte
	rand.Read(idb[:])
	now := e.Now().Unix()
	ver, cf := codeVersion(a.Chain.Ticker)
	s := &Swap{ID: hex.EncodeToString(idb[:]), Role: "maker", Coin: cf, Dir: dir, Vyrn: vyrn, Doge: dg, Hash: hex.EncodeToString(h[:]),
		Created: now, Expires: now + int64(e.T.OfferTTL/time.Second), MakerV: mv, MakerD: md, State: "offered"}
	s.OfferCode = encodeCode(codePrefixOff, offerCode{V: ver, Coin: cf, Net: e.v.Network(), ID: s.ID, Dir: dir, Vyrn: vyrn, Doge: dg,
		Hash: s.Hash, MakerV: mv, MakerD: md, Expires: s.Expires})
	e.mu.Lock()
	defer e.mu.Unlock()
	e.event(s, "Offer created: send the offer code to the other person. It is valid for %d minutes.", int(e.T.OfferTTL/time.Minute))
	e.st.Swaps = append(e.st.Swaps, s)
	return s, e.saveLocked()
}

// Preview decodes an offer code for the taker to review, without accepting.
func (e *Engine) Preview(code string) (*Swap, error) {
	var o offerCode
	if err := decodeCode(codePrefixOff, code, &o); err != nil {
		return nil, err
	}
	ticker, err := codeCoin(o.V, o.Coin)
	if err != nil {
		return nil, err
	}
	a, err := e.Alt(ticker)
	if err != nil {
		return nil, err
	}
	if o.Net != e.v.Network() {
		return nil, fmt.Errorf("this offer is for %snet, this wallet is on %snet", o.Net, e.v.Network())
	}
	if o.Dir != DirSellVyrn && o.Dir != DirSellDoge {
		return nil, errors.New("unknown swap direction")
	}
	if e.Now().Unix() > o.Expires {
		return nil, errors.New("this offer has expired: ask for a new one")
	}
	if err := e.checkAmounts(a.Chain, o.Vyrn, o.Doge); err != nil {
		return nil, err
	}
	if h, err := hex.DecodeString(o.Hash); err != nil || len(h) != 32 {
		return nil, errors.New("the offer code is damaged")
	} else if altcoin.WeakSecretHash([32]byte(h)) {
		return nil, errors.New("this offer uses an unsafe swap secret: do not take it")
	}
	if !e.v.ValidAddress(o.MakerV) {
		return nil, errors.New("the offer has an invalid Vyrion address")
	}
	if err := a.CheckSwapAddress(o.MakerD); err != nil {
		return nil, fmt.Errorf("the offer has an invalid %s address", a.Chain.Name)
	}
	if e.v.IsMine(o.MakerV) {
		return nil, errors.New("this is your own offer: send it to the other person")
	}
	return &Swap{ID: o.ID, Role: "taker", Coin: o.Coin, Dir: o.Dir, Vyrn: o.Vyrn, Doge: o.Doge, Hash: o.Hash, Expires: o.Expires, MakerV: o.MakerV, MakerD: o.MakerD}, nil
}

// Accept takes an offer and returns the swap with its accept code.
func (e *Engine) Accept(code string) (*Swap, error) {
	if !e.v.Unlocked() {
		return nil, errors.New("unlock the wallet first")
	}
	s, err := e.Preview(code)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if old := e.find(s.ID); old != nil {
		e.mu.Unlock()
		return nil, errors.New("you already accepted this offer (see your swaps)")
	}
	e.mu.Unlock()
	// The taker pays the other coin.
	a := e.alt(s)
	if s.Dir == DirSellVyrn {
		if err := e.needDoge(a, s.Doge); err != nil {
			return nil, err
		}
	} else {
		if err := e.needVyrn(s.Vyrn); err != nil {
			return nil, err
		}
		if a.Chain.Ledger { // the taker receives XRP/XLM: the claim needs an existing account
			if err := e.canReceive(a); err != nil {
				return nil, err
			}
		}
	}
	if s.TakerV, err = e.v.Address(); err != nil {
		return nil, err
	}
	if s.TakerD, err = e.myDoge(a); err != nil {
		return nil, err
	}
	now := e.Now().Unix()
	s.Created, s.T0, s.State = now, now, "wait_init"
	s.ILife, s.RLife = int64(e.T.InitLife/time.Second), int64(e.T.RespLife/time.Second)
	ver, cf := codeVersion(s.Ticker())
	s.AcceptCode = encodeCode(codePrefixAcc, acceptCode{V: ver, Coin: cf, Net: e.v.Network(), ID: s.ID, Dir: s.Dir, Vyrn: s.Vyrn, Doge: s.Doge,
		Hash: s.Hash, TakerV: s.TakerV, TakerD: s.TakerD, T0: now, IL: s.ILife, RL: s.RLife})
	e.mu.Lock()
	defer e.mu.Unlock()
	e.event(s, "Offer accepted: send the accept code back to the other person within %d minutes. Your wallet then waits for their coins to be locked and confirmed before locking yours.", int(e.T.StartWithin/time.Minute))
	e.st.Swaps = append(e.st.Swaps, s)
	return s, e.saveLocked()
}

// Start: the maker pastes the taker's accept code; the swap begins.
func (e *Engine) Start(code string) (*Swap, error) {
	if !e.v.Unlocked() {
		return nil, errors.New("unlock the wallet first")
	}
	var a acceptCode
	if err := decodeCode(codePrefixAcc, code, &a); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.find(a.ID)
	if s == nil || s.Role != "maker" {
		return nil, errors.New("this accept code is not for an offer made in this wallet")
	}
	if s.State != "offered" {
		return nil, errors.New("this swap has already started")
	}
	ticker, err := codeCoin(a.V, a.Coin)
	if err != nil {
		return nil, err
	}
	if ticker != s.Ticker() || a.Net != e.v.Network() || a.Dir != s.Dir || a.Vyrn != s.Vyrn || a.Doge != s.Doge || a.Hash != s.Hash {
		return nil, errors.New("this accept code does not match your offer")
	}
	now := e.Now().Unix()
	if a.T0 > now+300 {
		return nil, errors.New("the accept code's time is in the future: check both computers' clocks")
	}
	sw := int64(e.T.StartWithin / time.Second)
	if now-a.T0 > sw-sw/12 { // leave a few minutes to lock in
		return nil, fmt.Errorf("the accept code is more than %d minutes old: make a new offer", int(e.T.StartWithin/time.Minute)*11/12)
	}
	if a.IL != int64(e.T.InitLife/time.Second) || a.RL != int64(e.T.RespLife/time.Second) {
		return nil, errors.New("the accept code's deadlines differ from this wallet's: both wallets must run the same Vyrion version")
	}
	if a.T0 > s.Expires {
		return nil, errors.New("the offer had expired when it was accepted: make a new offer")
	}
	if !e.v.ValidAddress(a.TakerV) {
		return nil, errors.New("the accept code has an invalid Vyrion address")
	}
	if err := e.alt(s).CheckSwapAddress(a.TakerD); err != nil {
		return nil, fmt.Errorf("the accept code has an invalid %s address", e.alt(s).Chain.Name)
	}
	if a.TakerV == s.MakerV || a.TakerD == s.MakerD {
		return nil, errors.New("the accept code uses your own addresses")
	}
	s.TakerV, s.TakerD, s.T0, s.State, s.AcceptCode = a.TakerV, a.TakerD, a.T0, "init_lock", code
	s.ILife, s.RLife = a.IL, a.RL
	e.event(s, "Accept code received: locking your coins now.")
	if err := e.saveLocked(); err != nil {
		return nil, err
	}
	e.stepLocked(s)
	_ = e.saveLocked()
	return s, nil
}

// Cancel stops a swap before this wallet has locked anything.
func (e *Engine) Cancel(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.find(id)
	if s == nil {
		return errors.New("no such swap")
	}
	switch s.State {
	case "offered", "wait_init":
		e.finish(s, "cancelled", "Cancelled. Nothing was locked by this wallet.")
		return e.saveLocked()
	}
	if s.done() {
		return errors.New("this swap has already finished")
	}
	return errors.New("your coins are already locked: the swap now finishes by itself (completed, or refunded after the deadline)")
}

func (e *Engine) finish(s *Swap, outcome, msg string) {
	s.State, s.Outcome, s.LastError = "done", outcome, ""
	s.OfferCode = ""
	e.event(s, "%s", msg)
}

// ---- the engine ---------------------------------------------------------------

// Run steps all active swaps every interval until Close.
func (e *Engine) Run(interval time.Duration) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			e.Tick()
			select {
			case <-e.quit:
				return
			case <-t.C:
			}
		}
	}()
}

func (e *Engine) Close() {
	select {
	case <-e.quit:
	default:
		close(e.quit)
	}
	e.wg.Wait()
}

// Tick advances every active swap once.
func (e *Engine) Tick() {
	e.mu.Lock()
	defer e.mu.Unlock()
	changed := false
	for _, s := range e.st.Swaps {
		if s.done() {
			continue
		}
		before := s.State + s.LastError + s.FundTx + s.SpendTx + s.VLockID + s.OtherFund + s.Secret
		n := len(s.Events)
		e.stepLocked(s)
		if s.State+s.LastError+s.FundTx+s.SpendTx+s.VLockID+s.OtherFund+s.Secret != before || len(s.Events) != n {
			changed = true
		}
	}
	e.boardTick()
	if changed {
		if err := e.saveLocked(); err != nil {
			e.log.Error("swap: cannot save swap records", "err", err)
		}
	}
}

func randRead(b []byte) (int, error) { return rand.Read(b) }

func (e *Engine) fail(s *Swap, err error) {
	msg := err.Error()
	if s.LastError != msg {
		s.LastError = msg
		e.log.Warn("swap "+s.ID[:8]+": "+msg, "state", s.State)
	}
	if errors.Is(err, altcoin.ErrRateLimited) {
		s.NextDoge = e.Now().Unix() + int64(e.T.DogeBackoff/time.Second)
	}
}

// dogeDue rate-limits coin data service queries per swap.
func (e *Engine) dogeDue(s *Swap) bool {
	now := e.Now().Unix()
	if now < s.NextDoge {
		return false
	}
	s.NextDoge = now + int64(e.T.DogeEvery/time.Second)
	return true
}

// contracts: the other coin's HTLC of this swap (whichever side funds it).
func (e *Engine) contract(s *Swap) (altcoin.HTLC, string, error) {
	var h altcoin.HTLC
	h.Hash = s.hash()
	// The funder's refund time, for every kind of contract (refundOwn waits for it).
	if s.iLockDoge() {
		h.LockTime = uint32(s.initExpiry())
	} else {
		h.LockTime = uint32(s.respExpiry())
	}
	if e.isBase(s) { // a lock in the Base swap contract
		if t, err := e.baseTerms(s); err == nil {
			in := ""
			if a := e.alts[s.Ticker()]; a != nil && a.Base != nil {
				in = " in contract " + a.Base.HTLC.String()
			}
			return h, "Base lock " + idHex(t.id) + in + " (" + t.sender.String() + " → " + t.receiver.String() + ")", nil
		}
	}
	if e.isXLM(s) { // an escrow account from the funder to the receiver
		f, r, _ := e.xlmParties(s)
		return h, "escrow account " + f + " → " + r, nil
	}
	md, err1 := e.alt(s).Net.DecodePKH(s.MakerD)
	td, err2 := e.alt(s).Net.DecodePKH(s.TakerD)
	if err1 != nil || err2 != nil {
		return h, "", fmt.Errorf("bad %s address in the swap", e.alt(s).Chain.Name)
	}
	if s.iLockDoge() { // maker funds, taker claims, long deadline
		h.ClaimPKH, h.RefundPKH, h.LockTime = td.Hash, md.Hash, uint32(s.initExpiry())
	} else { // taker funds, maker claims, short deadline
		h.ClaimPKH, h.RefundPKH, h.LockTime = md.Hash, td.Hash, uint32(s.respExpiry())
	}
	if e.isXRP(s) { // no script address: an escrow from the funder to the receiver
		f, r, _ := e.xrpParties(s)
		return h, "escrow " + f + " → " + r, nil
	}
	return h, e.alt(s).Net.ScriptAddress(h.Script()), nil
}

// fundContract pays the swap's coins into its contract (once: the signed
// transaction is stored first and re-broadcast if needed).
func (e *Engine) fundContract(s *Swap) error {
	if e.isBase(s) {
		return e.baseFund(s)
	}
	if e.isXLM(s) {
		return e.xlmFund(s)
	}
	if e.isXRP(s) {
		return e.xrpFund(s)
	}
	_, addr, err := e.contract(s)
	if err != nil {
		return err
	}
	if s.FundRaw == "" {
		// Already funded (e.g. a crash after broadcasting)? Then adopt it.
		if us, err := e.alt(s).Backend.UTXOs(addr); err == nil {
			for _, u := range us {
				if u.Value >= s.Doge {
					s.FundTx = u.TxID
					e.event(s, "Your %s contract is already funded (%s).", e.alt(s).Chain.Name, short(u.TxID))
					return nil
				}
			}
		} else {
			return err
		}
		k, err := e.alt(s).Key()
		if err != nil {
			return err
		}
		us, err := e.alt(s).Backend.UTXOs(e.alt(s).Net.PKHAddress(k.PKH()))
		if err != nil {
			return err
		}
		to, _ := e.alt(s).Net.Decode(addr)
		tx, fee, err := e.alt(s).Chain.BuildPayment(k, us, to, s.Doge, false)
		if err != nil {
			return err
		}
		s.FundRaw, s.FundTx = hex.EncodeToString(tx.Bytes()), tx.TxID()
		e.event(s, "Locking %s %s in the swap contract %s (network fee %s %s).", altcoin.Format(s.Doge), s.Ticker(), addr, altcoin.Format(fee), s.Ticker())
		if err := e.saveLocked(); err != nil {
			return err
		}
	}
	raw, _ := hex.DecodeString(s.FundRaw)
	if _, err := e.alt(s).Backend.Broadcast(raw); err != nil && !alreadyKnown(err) {
		return err
	}
	return nil
}

// txConfs: confirmations of one of the swap's other-coin transactions.
func (e *Engine) txConfs(s *Swap, id string) (int, error) {
	if e.isBase(s) {
		return e.baseConfs(s, id)
	}
	if e.isXLM(s) {
		return e.xlmConfs(s, id)
	}
	if e.isXRP(s) {
		return e.xrpConfs(s, id)
	}
	_, confs, err := e.alt(s).Backend.RawTx(id)
	return confs, err
}

// resendFund sends our stored funding again (XRP: signed again if it expired).
func (e *Engine) resendFund(s *Swap) {
	if e.isBase(s) {
		_ = e.baseFund(s)
		return
	}
	if e.isXLM(s) {
		_ = e.xlmFund(s)
		return
	}
	if e.isXRP(s) {
		_ = e.xrpFund(s)
		return
	}
	raw, _ := hex.DecodeString(s.FundRaw)
	_, _ = e.alt(s).Backend.Broadcast(raw)
}

// resendSpend sends our stored claim/refund again (XRP: signed again if it expired).
func (e *Engine) resendSpend(s *Swap) error {
	if e.isBase(s) {
		return e.baseRespend(s)
	}
	if e.isXLM(s) {
		return e.xlmRespend(s)
	}
	if e.isXRP(s) {
		return e.xrpRespend(s)
	}
	raw, _ := hex.DecodeString(s.SpendRaw)
	_, err := e.alt(s).Backend.Broadcast(raw)
	return err
}

func alreadyKnown(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "already") || strings.Contains(m, "known")
}

// findContractFunding finds the contract's funding output with enough coins.
func (e *Engine) findContractFunding(s *Swap) (altcoin.UTXO, bool, error) {
	if e.isBase(s) {
		return e.baseFind(s)
	}
	if e.isXLM(s) {
		return e.xlmFind(s)
	}
	if e.isXRP(s) {
		return e.xrpFind(s)
	}
	_, addr, err := e.contract(s)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	us, err := e.alt(s).Backend.UTXOs(addr)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	sort.Slice(us, func(i, j int) bool { return us[i].Confirmations > us[j].Confirmations })
	for _, u := range us {
		if u.Value >= s.Doge {
			return u, true, nil
		}
	}
	return altcoin.UTXO{}, false, nil
}

// spendContract claims (with the secret) or refunds the contract to our key.
func (e *Engine) spendContract(s *Swap, claim bool, secret [32]byte) error {
	if e.isBase(s) {
		return e.baseSpendTx(s, claim, secret)
	}
	if e.isXLM(s) {
		return e.xlmSpendTx(s, claim, secret)
	}
	if e.isXRP(s) {
		return e.xrpSpendTx(s, claim, secret)
	}
	if s.SpendRaw == "" {
		h, _, err := e.contract(s)
		if err != nil {
			return err
		}
		txid, vout, ok := strings.Cut(s.OtherFund, ":")
		if !ok {
			return errors.New("contract output unknown")
		}
		ph, err := altcoin.IDToHash(txid)
		if err != nil {
			return err
		}
		var n uint32
		fmt.Sscanf(vout, "%d", &n)
		k, err := e.alt(s).Key()
		if err != nil {
			return err
		}
		tx, fee, err := e.alt(s).Chain.BuildHTLCSpend(k, h, altcoin.OutPoint{Hash: ph, Index: n}, s.OtherValue, k.PKH(), claim, secret)
		if err != nil {
			return err
		}
		s.SpendRaw, s.SpendTx = hex.EncodeToString(tx.Bytes()), tx.TxID()
		what := "Claiming"
		if !claim {
			what = "Refunding"
		}
		e.event(s, "%s %s %s to your wallet (network fee %s %s).", what, altcoin.Format(s.OtherValue-fee), s.Ticker(), altcoin.Format(fee), s.Ticker())
		if err := e.saveLocked(); err != nil {
			return err
		}
	}
	raw, _ := hex.DecodeString(s.SpendRaw)
	if _, err := e.alt(s).Backend.Broadcast(raw); err != nil && !alreadyKnown(err) {
		return err
	}
	return nil
}

// contractSpendSecret looks for a spend of the contract and the secret in it.
func (e *Engine) contractSpendSecret(s *Swap) (secret [32]byte, spendTx string, found bool, err error) {
	if e.isBase(s) {
		return e.baseSecret(s)
	}
	if e.isXLM(s) {
		return e.xlmSecret(s)
	}
	if e.isXRP(s) {
		return e.xrpSecret(s)
	}
	_, addr, err := e.contract(s)
	if err != nil {
		return secret, "", false, err
	}
	ids, err := e.alt(s).Backend.AddressTxIDs(addr)
	if err != nil {
		return secret, "", false, err
	}
	fundTx := s.FundTx
	if fundTx == "" {
		fundTx, _, _ = strings.Cut(s.OtherFund, ":")
	}
	for _, id := range ids {
		if id == fundTx {
			continue
		}
		raw, _, err := e.alt(s).Backend.RawTx(id)
		if err != nil {
			continue
		}
		tx, err := altcoin.ParseTx(raw)
		if err != nil {
			continue
		}
		for _, in := range tx.In {
			if altcoin.HashToID(in.Prev.Hash) != fundTx {
				continue
			}
			if sec, ok := altcoin.FindSecret(in.Script, s.hash()); ok {
				return sec, id, true, nil
			}
			return secret, id, false, nil // spent without a secret: refunded
		}
	}
	return secret, "", false, nil
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12] + "…"
	}
	return id
}

func (e *Engine) stepLocked(s *Swap) {
	now := e.Now().Unix()
	if !e.v.Unlocked() {
		if s.LastError != "wallet locked" {
			s.LastError = "wallet locked"
		}
		return
	}
	if s.LastError == "wallet locked" {
		s.LastError = ""
	}
	var err error
	if s.Role == "maker" {
		err = e.stepMaker(s, now)
	} else {
		err = e.stepTaker(s, now)
	}
	if err != nil {
		e.fail(s, err)
	} else if s.LastError != "" && !s.done() {
		s.LastError = ""
	}
}

func (e *Engine) stepMaker(s *Swap, now int64) error {
	switch s.State {
	case "offered":
		if now > s.Expires+int64(e.T.StartWithin/time.Second) {
			e.finish(s, "cancelled", "The offer expired without being accepted. Nothing was locked.")
		}
		return nil
	case "init_lock":
		if now-s.T0 > int64(e.T.StartWithin/time.Second) && s.VLockID == "" && s.FundRaw == "" {
			e.finish(s, "cancelled", "Too late to start (more than an hour after the accept code). Nothing was locked: make a new offer.")
			return nil
		}
		if s.iLockDoge() {
			if !e.dogeDue(s) && s.FundRaw == "" {
				return nil
			}
			if err := e.fundContract(s); err != nil {
				return err
			}
		} else {
			if s.VLockID == "" {
				if l, ok := e.v.FindLock(s.TakerV, s.hash()); ok && l.Status != "refunded" {
					s.VLockID = l.ID
				} else {
					secs := s.initExpiry() - now
					id, err := e.v.CreateLock(s.TakerV, s.Vyrn, s.hash(), secs, s.MakerV)
					if err != nil {
						return err
					}
					s.VLockID = id
					e.event(s, "Locked %s VYRN for the other person (lock %s); refundable to you after %s if they do not go through.", e.v.Format(s.Vyrn), short(id), when(s.initExpiry()))
				}
			}
		}
		s.State = "wait_resp"
		e.event(s, "Waiting for the other person to lock their %s.", e.otherCoin(s))
		return nil
	case "wait_resp", "claim":
		if s.iLockDoge() && s.FundRaw != "" && s.State == "wait_resp" {
			// keep our funding broadcast until it is seen
			if e.dogeDue(s) {
				if _, ok, _ := e.ownFundingSeen(s); !ok {
					e.resendFund(s)
				}
				s.NextDoge = 0
			}
		}
		if now >= s.respExpiry()-int64(e.T.ClaimSafety/time.Second) {
			s.State = "wait_refund"
			e.event(s, "The other person's lock was not ready in time. Your coins come back after %s.", when(s.initExpiry()))
			return nil
		}
		if s.State == "wait_resp" {
			ready, err := e.makerRespReady(s)
			if err != nil || !ready {
				return err
			}
			s.State = "claim"
			e.event(s, "Their lock is confirmed. Claiming your %s (this reveals the swap secret to them, so they can claim theirs).", e.otherCoin(s))
		}
		secret, err := e.v.Secret(s.hash())
		if err != nil {
			return err
		}
		if s.iLockDoge() { // their lock is VYRN
			l, ok := e.v.Lock(s.VOtherID)
			if ok && l.Status == "claimed" {
				s.State = "claimed"
				return nil
			}
			if !ok || l.Status != "active" || l.ExpiryTime-now < int64(e.T.ClaimSafety/time.Second) {
				s.State = "wait_refund"
				e.event(s, "Their VYRN lock is too close to its deadline to claim safely. Your coins come back after %s.", when(s.initExpiry()))
				return nil
			}
			if _, err := e.v.Claim(s.VOtherID, secret); err != nil {
				return err
			}
			e.event(s, "Claimed %s VYRN.", e.v.Format(s.Vyrn))
		} else {
			if err := e.spendContract(s, true, secret); err != nil {
				return err
			}
		}
		s.State = "claimed"
		return nil
	case "claimed":
		if s.iLockDoge() {
			if l, ok := e.v.Lock(s.VOtherID); ok && l.Status == "claimed" {
				e.finish(s, "completed", fmt.Sprintf("Swap complete: you received %s VYRN.", e.v.Format(s.Vyrn)))
			}
			return nil
		}
		if !e.dogeDue(s) {
			return nil
		}
		confs, err := e.txConfs(s, s.SpendTx)
		if err != nil {
			if altcoin.IsNotFound(err) {
				if now > s.respExpiry()+int64(e.T.RefundGrace/time.Second) {
					// After their deadline: did their refund win instead of our claim?
					_, spend, _, err2 := e.contractSpendSecret(s)
					if err2 == nil && e.isBase(s) && strings.HasPrefix(spend, "claim of ") { // claims always pay us
						e.finish(s, "completed", fmt.Sprintf("Swap complete: you received %s %s (less the network fee).", altcoin.Format(s.Doge), s.Ticker()))
						return nil
					}
					if err2 == nil && spend != "" && spend != s.SpendTx {
						s.State = "wait_refund"
						e.event(s, "Your %s claim was not confirmed before their deadline and they refunded. Your VYRN come back after %s unless they claim them.", s.Ticker(), when(s.initExpiry()))
						return nil
					}
				}
				err = e.resendSpend(s)
			}
			return err
		}
		if confs > 0 {
			e.finish(s, "completed", fmt.Sprintf("Swap complete: you received %s %s (less the network fee).", altcoin.Format(s.Doge), s.Ticker()))
		}
		return nil
	case "wait_refund":
		return e.refundOwn(s, now)
	}
	return nil
}

func (e *Engine) otherCoin(s *Swap) string {
	maker := s.Role == "maker"
	if (s.Dir == DirSellVyrn) == maker {
		return s.Ticker()
	}
	return "VYRN"
}

func (e *Engine) ownFundingSeen(s *Swap) (int, bool, error) {
	confs, err := e.txConfs(s, s.FundTx)
	if err != nil {
		return 0, false, err
	}
	return confs, true, nil
}

// makerRespReady: is the taker's lock in place and confirmed enough?
func (e *Engine) makerRespReady(s *Swap) (bool, error) {
	if s.iLockDoge() { // taker locked VYRN for us
		l, ok := e.v.FindLock(s.MakerV, s.hash())
		if !ok || l.Status == "pending" {
			return false, nil
		}
		if l.Amount < s.Vyrn {
			return false, fmt.Errorf("their VYRN lock holds %s, less than the agreed %s: not claiming", e.v.Format(l.Amount), e.v.Format(s.Vyrn))
		}
		if l.Status != "active" {
			return false, nil
		}
		if l.ExpiryTime < s.respExpiry()-3600 {
			return false, errors.New("their VYRN lock expires earlier than agreed: not claiming (your coins come back after your deadline)")
		}
		s.VOtherID = l.ID
		if l.Confirmations < l.Recommended {
			if s.LastError == "" {
				e.event(s, "Their VYRN lock is in a block; waiting for %d confirmations.", l.Recommended)
			}
			return false, nil
		}
		return true, nil
	}
	if !e.dogeDue(s) {
		return false, nil
	}
	u, ok, err := e.findContractFunding(s)
	if err != nil || !ok {
		return false, err
	}
	s.OtherFund, s.OtherValue = fmt.Sprintf("%s:%d", u.TxID, u.Vout), u.Value
	if need := e.alt(s).Chain.Confirmations(s.Doge); u.Confirmations < need {
		return false, nil
	}
	return true, nil
}

// refundOwn refunds this wallet's lock once it has expired.
func (e *Engine) refundOwn(s *Swap, now int64) error {
	ownDoge := (s.Role == "maker") == s.iLockDoge()
	if !ownDoge {
		if s.VLockID == "" {
			e.finish(s, "cancelled", "Nothing of yours was locked.")
			return nil
		}
		l, ok := e.v.Lock(s.VLockID)
		if !ok {
			return nil
		}
		switch l.Status {
		case "claimed":
			e.finish(s, "completed", "Your VYRN lock was claimed by the other person: the swap completed.")
		case "refunded":
			e.finish(s, "refunded", fmt.Sprintf("Refunded: your %s VYRN are back.", e.v.Format(s.Vyrn)))
		case "expired":
			if _, err := e.v.Refund(s.VLockID); err != nil {
				return err
			}
			e.event(s, "Your VYRN lock expired: refund sent.")
		}
		return nil
	}
	// our contract on the other coin
	if s.FundTx == "" {
		e.finish(s, "cancelled", "Nothing of yours was locked.")
		return nil
	}
	h, _, _ := e.contract(s)
	if !e.dogeDue(s) {
		return nil
	}
	// Was it claimed by the other side (with the secret) or already refunded?
	// (A Base contract's state is final once read: check it every time.)
	if s.SpendRaw == "" || e.isBase(s) {
		if _, spend, found, err := e.contractSpendSecret(s); err != nil {
			return err
		} else if spend != "" {
			if found {
				e.finish(s, "completed", fmt.Sprintf("Your %s were claimed by the other person: the swap completed.", s.Ticker()))
			} else {
				e.finish(s, "refunded", fmt.Sprintf("Your %s contract was refunded.", s.Ticker()))
			}
			return nil
		}
	}
	if now < int64(h.LockTime)+int64(e.T.RefundGrace/time.Second) {
		return nil
	}
	if s.OtherFund == "" {
		u, ok, err := e.findContractFunding(s)
		if err != nil || !ok {
			return err
		}
		s.OtherFund, s.OtherValue = fmt.Sprintf("%s:%d", u.TxID, u.Vout), u.Value
	}
	if s.SpendRaw != "" {
		confs, err := e.txConfs(s, s.SpendTx)
		if err == nil && confs > 0 {
			e.finish(s, "refunded", fmt.Sprintf("Refunded: your %s %s are back (less network fees).", altcoin.Format(s.Doge), s.Ticker()))
			return nil
		}
	}
	// (Dogecoin, Litecoin and Dash relay a time-locked refund only once the median block
	// time passes the deadline: retried until accepted.)
	return e.spendContract(s, false, [32]byte{})
}

func (e *Engine) stepTaker(s *Swap, now int64) error {
	switch s.State {
	case "wait_init", "resp_lock":
		late := now > s.T0+int64(e.T.TakerLockBy/time.Second)
		if s.State == "wait_init" {
			if late {
				e.finish(s, "cancelled", "The other person did not lock their coins in time. Nothing of yours was locked.")
				return nil
			}
			ready, err := e.takerInitReady(s)
			if err != nil || !ready {
				return err
			}
			s.State = "resp_lock"
			e.event(s, "Their %s lock is confirmed. Locking your %s now.", e.myOtherCoin(s), e.myCoin(s))
		}
		if late && s.VLockID == "" && s.FundRaw == "" {
			e.finish(s, "cancelled", "Too late to lock safely. Nothing of yours was locked.")
			return nil
		}
		if s.iLockDoge() { // we lock VYRN
			if s.VLockID == "" {
				if l, ok := e.v.FindLock(s.MakerV, s.hash()); ok && l.Status != "refunded" {
					s.VLockID = l.ID
				} else {
					id, err := e.v.CreateLock(s.MakerV, s.Vyrn, s.hash(), s.respExpiry()-now, s.TakerV)
					if err != nil {
						return err
					}
					s.VLockID = id
					e.event(s, "Locked %s VYRN for the other person; refundable to you after %s if they do not claim.", e.v.Format(s.Vyrn), when(s.respExpiry()))
				}
			}
		} else {
			if s.FundRaw == "" && s.LastError != "" && !e.dogeDue(s) {
				return nil
			}
			if err := e.fundContract(s); err != nil {
				return err
			}
		}
		s.State = "wait_secret"
		e.event(s, "Waiting for the other person to claim (which lets you claim theirs).")
		return nil
	case "wait_secret", "refunding":
		var secret [32]byte
		got := false
		if s.iLockDoge() { // our VYRN lock: claimed => secret on Vyrion
			l, ok := e.v.Lock(s.VLockID)
			if ok && l.Status == "claimed" && l.HasSecret {
				secret, got = l.Secret, true
			} else if ok && l.Status == "refunded" {
				e.finish(s, "refunded", fmt.Sprintf("Refunded: your %s VYRN are back. The other person did not claim.", e.v.Format(s.Vyrn)))
				return nil
			} else if ok && l.Status == "expired" {
				if s.State != "refunding" {
					s.State = "refunding"
					e.event(s, "The other person did not claim in time: refunding your VYRN.")
				}
				if _, err := e.v.Refund(s.VLockID); err != nil {
					return err
				}
				return nil
			}
		} else { // our contract on the other coin: a claim reveals the secret
			if !e.dogeDue(s) {
				return nil
			}
			sec, spend, found, err := e.contractSpendSecret(s)
			if err != nil {
				return err
			}
			if found {
				secret, got = sec, true
			} else if e.isBase(s) && strings.HasPrefix(spend, "refund of ") {
				// the contract says refunded (by us or anyone; refund always pays the sender)
				e.finish(s, "refunded", fmt.Sprintf("Refunded: your %s %s are back (less the network fee).", altcoin.Format(s.Doge), s.Ticker()))
				return nil
			} else if spend != "" && spend == s.SpendTx {
				confs, err := e.txConfs(s, spend)
				if err == nil && confs > 0 {
					e.finish(s, "refunded", fmt.Sprintf("Refunded: your %s %s are back (less network fees).", altcoin.Format(s.Doge), s.Ticker()))
				}
				return nil
			} else if now >= s.respExpiry()+int64(e.T.RefundGrace/time.Second) {
				if s.State != "refunding" {
					s.State = "refunding"
					e.event(s, "The other person did not claim in time: refunding your %s.", s.Ticker())
				}
				if s.OtherFund == "" {
					u, ok, err := e.findContractFunding(s)
					if err != nil || !ok {
						return err
					}
					s.OtherFund, s.OtherValue = fmt.Sprintf("%s:%d", u.TxID, u.Vout), u.Value
				}
				return e.spendContract(s, false, [32]byte{})
			} else if s.FundRaw != "" {
				if _, ok, _ := e.ownFundingSeen(s); !ok {
					e.resendFund(s)
				}
			}
		}
		if !got {
			return nil
		}
		s.Secret = hex.EncodeToString(secret[:])
		s.State = "claim_init"
		e.event(s, "The other person claimed, so the swap secret is public. Claiming your %s now.", e.myOtherCoin(s))
		fallthrough
	case "claim_init":
		var secret [32]byte
		b, _ := hex.DecodeString(s.Secret)
		copy(secret[:], b)
		if s.iLockDoge() { // their lock is the DOGE contract
			if s.OtherFund == "" {
				u, ok, err := e.findContractFunding(s)
				if err != nil || !ok {
					return err
				}
				s.OtherFund, s.OtherValue = fmt.Sprintf("%s:%d", u.TxID, u.Vout), u.Value
			}
			if err := e.spendContract(s, true, secret); err != nil {
				return err
			}
			s.State = "claimed"
			return nil
		}
		l, ok := e.v.FindLock(s.TakerV, s.hash())
		if !ok {
			return errors.New("their VYRN lock is not found")
		}
		if l.Status == "claimed" {
			e.finish(s, "completed", fmt.Sprintf("Swap complete: you received %s VYRN.", e.v.Format(s.Vyrn)))
			return nil
		}
		s.VOtherID = l.ID
		if _, err := e.v.Claim(l.ID, secret); err != nil {
			return err
		}
		s.State = "claimed"
		e.event(s, "Claimed %s VYRN.", e.v.Format(s.Vyrn))
		return nil
	case "claimed":
		if !s.iLockDoge() {
			if l, ok := e.v.Lock(s.VOtherID); ok && l.Status == "claimed" {
				e.finish(s, "completed", fmt.Sprintf("Swap complete: you received %s VYRN.", e.v.Format(s.Vyrn)))
			}
			return nil
		}
		if !e.dogeDue(s) {
			return nil
		}
		confs, err := e.txConfs(s, s.SpendTx)
		if err != nil {
			if altcoin.IsNotFound(err) {
				err = e.resendSpend(s)
			}
			return err
		}
		if confs > 0 {
			e.finish(s, "completed", fmt.Sprintf("Swap complete: you received %s %s (less the network fee).", altcoin.Format(s.Doge), s.Ticker()))
		}
		return nil
	}
	return nil
}

// takerInitReady: is the maker's lock in place and confirmed enough?
func (e *Engine) takerInitReady(s *Swap) (bool, error) {
	if s.iLockDoge() {
		if !e.dogeDue(s) {
			return false, nil
		}
		u, ok, err := e.findContractFunding(s)
		if err != nil || !ok {
			return false, err
		}
		s.OtherFund, s.OtherValue = fmt.Sprintf("%s:%d", u.TxID, u.Vout), u.Value
		return u.Confirmations >= e.alt(s).Chain.Confirmations(s.Doge), nil
	}
	l, ok := e.v.FindLock(s.TakerV, s.hash())
	if !ok || l.Status == "pending" {
		return false, nil
	}
	if l.Amount < s.Vyrn {
		return false, fmt.Errorf("their VYRN lock holds %s, less than the agreed %s: not locking yours", e.v.Format(l.Amount), e.v.Format(s.Vyrn))
	}
	if l.Status != "active" {
		return false, nil
	}
	if l.ExpiryTime < s.initExpiry()-3600 {
		return false, errors.New("their VYRN lock expires too early: not locking yours")
	}
	s.VOtherID = l.ID
	return l.Confirmations >= l.Recommended, nil
}

func (e *Engine) myCoin(s *Swap) string {
	if (s.Role == "maker") == (s.Dir == DirSellVyrn) {
		return "VYRN"
	}
	return s.Ticker()
}
func (e *Engine) myOtherCoin(s *Swap) string {
	if e.myCoin(s) == "VYRN" {
		return s.Ticker()
	}
	return "VYRN"
}

func when(unix int64) string { return time.Unix(unix, 0).UTC().Format("Jan 2 15:04 UTC") }

// ---- views -------------------------------------------------------------------

// List returns all swaps, newest first.
func (e *Engine) List() []*Swap {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*Swap, len(e.st.Swaps))
	for i, s := range e.st.Swaps {
		c := *s
		c.Events = append([]Event(nil), s.Events...)
		out[len(out)-1-i] = &c
	}
	return out
}

// Get returns one swap.
func (e *Engine) Get(id string) (*Swap, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.find(id)
	if s == nil {
		return nil, false
	}
	c := *s
	c.Events = append([]Event(nil), s.Events...)
	return &c, true
}

// Contract returns the swap's other-coin contract address and script (for display).
func (e *Engine) Contract(s *Swap) (string, string) {
	if s.TakerD == "" {
		return "", ""
	}
	h, a, err := e.contract(s)
	if err != nil {
		return "", ""
	}
	return a, hex.EncodeToString(h.Script())
}

// Deadlines of a started swap.
func (e *Engine) Deadlines(s *Swap) (makerLock, takerLock, takerBy int64) {
	if s.T0 == 0 {
		return 0, 0, 0
	}
	if s.Board != "" {
		return s.initExpiry(), s.respExpiry(), s.boardPayBy()
	}
	return s.initExpiry(), s.respExpiry(), s.T0 + int64(e.T.TakerLockBy/time.Second)
}

// DogeInfo is the wallet's Dogecoin address and balance.
func (e *Engine) DogeInfo() (addr string, confirmed, pending int64, err error) {
	a, err := e.Alt("DOGE")
	if err != nil {
		return "", 0, 0, err
	}
	return e.CoinInfo(a)
}

// CoinInfo is the wallet's address and balance on coin a.
func (e *Engine) CoinInfo(a *Alt) (addr string, confirmed, pending int64, err error) {
	if a.Chain.EVM {
		return e.baseInfo(a)
	}
	if a.Chain.Stellar {
		return e.xlmInfo(a)
	}
	if a.Chain.Ledger {
		return e.xrpInfo(a)
	}
	k, err := a.Key()
	if err != nil {
		return "", 0, 0, err
	}
	addr = a.Net.PKHAddress(k.PKH())
	us, err := a.Backend.UTXOs(addr)
	if err != nil {
		return addr, 0, 0, err
	}
	for _, u := range us {
		if u.Confirmations > 0 {
			confirmed += u.Value
		} else {
			pending += u.Value
		}
	}
	return addr, confirmed, pending, nil
}

// SendDoge pays amount from the wallet's Dogecoin to an address.
func (e *Engine) SendDoge(to string, amount int64) (string, int64, error) {
	a, err := e.Alt("DOGE")
	if err != nil {
		return "", 0, err
	}
	return e.SendCoin(a, to, amount)
}

// SendCoin pays amount of coin a from the wallet to an address.
func (e *Engine) SendCoin(ac *Alt, to string, amount int64) (string, int64, error) {
	return e.SendCoinTag(ac, to, amount, nil)
}

// SendCoinTag is SendCoin with an XRP destination tag or a Stellar memo id.
func (e *Engine) SendCoinTag(ac *Alt, to string, amount int64, tag *uint32) (string, int64, error) {
	if ac.Chain.EVM {
		if tag != nil {
			return "", 0, errors.New("Base payments have no destination tag or memo")
		}
		return e.baseSendCoin(ac, to, amount)
	}
	if ac.Chain.Stellar {
		memo := ""
		if tag != nil {
			memo = strconv.FormatUint(uint64(*tag), 10)
		}
		return e.xlmSend(ac, to, amount, memo)
	}
	if ac.Chain.Ledger {
		return e.xrpSend(ac, to, amount, tag)
	}
	if tag != nil {
		return "", 0, errors.New("destination tags and memos are only for XRP and Stellar")
	}
	c := ac.Chain
	a, err := ac.Net.Decode(to)
	if err != nil {
		return "", 0, err
	}
	k, err := ac.Key()
	if err != nil {
		return "", 0, err
	}
	// never spend coins an active swap still has to lock
	var reserved int64
	e.mu.Lock()
	for _, s := range e.st.Swaps {
		if !s.done() && s.Ticker() == c.Ticker && e.myCoin(s) == c.Ticker && s.FundRaw == "" {
			reserved += s.Doge + c.FeeReserve
		}
	}
	e.mu.Unlock()
	us, err := ac.Backend.UTXOs(ac.Net.PKHAddress(k.PKH()))
	if err != nil {
		return "", 0, err
	}
	var bal int64
	for _, u := range us {
		if u.Confirmations > 0 {
			bal += u.Value
		}
	}
	if reserved > 0 && bal-amount < reserved {
		return "", 0, fmt.Errorf("%s %s is needed for your open swaps; you can send at most %s", altcoin.Format(reserved), c.Ticker, altcoin.Format(max(0, bal-reserved-c.FeeReserve)))
	}
	tx, fee, err := c.BuildPayment(k, us, a, amount, false)
	if err != nil {
		return "", 0, err
	}
	id, err := ac.Backend.Broadcast(tx.Bytes())
	if err != nil {
		return "", 0, err
	}
	if id == "" {
		id = tx.TxID()
	}
	return id, fee, nil
}

// SendCoinMemo pays XLM with a Stellar memo (a number or up to 28 bytes of
// text); for the other coins it is SendCoinTag with a numeric tag.
func (e *Engine) SendCoinMemo(ac *Alt, to string, amount int64, memo string) (string, int64, error) {
	if ac.Chain.Stellar {
		return e.xlmSend(ac, to, amount, memo)
	}
	if memo = strings.TrimSpace(memo); memo == "" {
		return e.SendCoinTag(ac, to, amount, nil)
	}
	v, err := strconv.ParseUint(memo, 10, 32)
	if err != nil {
		return "", 0, errors.New("destination tag: a whole number")
	}
	t := uint32(v)
	return e.SendCoinTag(ac, to, amount, &t)
}

// canReceive: can this wallet receive coin a in a swap (XRP/XLM accounts)?
func (e *Engine) canReceive(a *Alt) error {
	if a.Chain.EVM {
		return e.baseCanReceive(a)
	}
	if a.Chain.Stellar {
		return e.xlmCanReceive(a)
	}
	return e.xrpCanReceive(a)
}
