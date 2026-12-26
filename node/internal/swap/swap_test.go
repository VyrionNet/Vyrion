package swap

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// ---- fakes ----------------------------------------------------------------------

type fakeV struct {
	name     string
	unlocked bool
	spend    uint64
	secrets  map[[32]byte][32]byte
	locks    []LockInfo
	n        int
}

func newFakeV(name string) *fakeV {
	return &fakeV{name: name, unlocked: true, spend: 5000 * 100_000_000, secrets: map[[32]byte][32]byte{}}
}
func (f *fakeV) Network() string { return "regtest" }
func (f *fakeV) Unlocked() bool  { return f.unlocked }
func (f *fakeV) NewSecret() ([32]byte, error) {
	f.n++
	sec := sha256.Sum256([]byte(fmt.Sprintf("%s secret %d", f.name, f.n)))
	h := sha256.Sum256(sec[:])
	f.secrets[h] = sec
	return h, nil
}
func (f *fakeV) Secret(h [32]byte) ([32]byte, error) {
	s, ok := f.secrets[h]
	if !ok {
		return s, errors.New("unknown")
	}
	return s, nil
}
func (f *fakeV) Address() (string, error)   { return "vy1" + f.name, nil }
func (f *fakeV) ValidAddress(a string) bool { return strings.HasPrefix(a, "vy1") }
func (f *fakeV) IsMine(a string) bool       { return a == "vy1"+f.name }
func (f *fakeV) Spendable() uint64          { return f.spend }
func (f *fakeV) MaxLock() uint64            { return 1000 * 100_000_000 }
func (f *fakeV) CreateLock(claim string, amount uint64, hash [32]byte, secs int64, refund string) (string, error) {
	id := fmt.Sprintf("lock%d", len(f.locks))
	f.locks = append(f.locks, LockInfo{})
	return id, nil
}
func (f *fakeV) FindLock(string, [32]byte) (LockInfo, bool) { return LockInfo{}, false }
func (f *fakeV) Lock(string) (LockInfo, bool)               { return LockInfo{}, false }
func (f *fakeV) Claim(string, [32]byte) (string, error)     { return "", errors.New("not in this test") }
func (f *fakeV) Refund(string) (string, error)              { return "", errors.New("not in this test") }
func (f *fakeV) Format(u uint64) string                     { return fmt.Sprintf("%d", u/100_000_000) }

type fakeB struct{ bal map[string]int64 }

func (b *fakeB) Name() string           { return "fake" }
func (b *fakeB) Height() (int64, error) { return 100, nil }
func (b *fakeB) UTXOs(a string) ([]altcoin.UTXO, error) {
	if v := b.bal[a]; v > 0 {
		return []altcoin.UTXO{{TxID: strings.Repeat("ab", 32), Value: v, Confirmations: 20}}, nil
	}
	return nil, nil
}
func (b *fakeB) AddressTxIDs(string) ([]string, error) { return nil, nil }
func (b *fakeB) RawTx(string) ([]byte, int, error)     { return nil, 0, errors.New("not found") }
func (b *fakeB) Broadcast(raw []byte) (string, error)  { return "", errors.New("not in this test") }

type party struct {
	e    *Engine
	v    *fakeV
	addr string            // Dogecoin
	ad   map[string]string // by ticker
}

func newParty(t *testing.T, name string, b *fakeB, now *time.Time) party {
	t.Helper()
	k, err := altcoin.KeyFromSeed([]byte("seed of "+name+" padded to at least 32 bytes"), 0)
	if err != nil {
		t.Fatal(err)
	}
	v := newFakeV(name)
	var alts []*Alt
	ad := map[string]string{}
	for _, c := range altcoin.Chains {
		kc, err := altcoin.KeyFromSeedTag([]byte("seed of "+name+" padded to at least 32 bytes"), c.KeyTag, 0)
		if err != nil {
			t.Fatal(err)
		}
		alts = append(alts, &Alt{Chain: c, Net: c.Test, Backend: b, Key: func() (altcoin.Key, error) { return kc, nil }})
		ad[c.Ticker] = c.Test.PKHAddress(kc.PKH())
	}
	e, err := Open(t.TempDir(), v, alts, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.Now = func() time.Time { return *now }
	if ad["DOGE"] != altcoin.Testnet.PKHAddress(k.PKH()) {
		t.Fatal("Dogecoin key differs from 0.22.1")
	}
	return party{e, v, ad["DOGE"], ad}
}

const vy = 100_000_000

func setup(t *testing.T) (a, b party, now *time.Time) {
	n := time.Unix(1_790_000_000, 0)
	now = &n
	be := &fakeB{bal: map[string]int64{}}
	a, b = newParty(t, "alice", be, now), newParty(t, "bob", be, now)
	for _, p := range []party{a, b} {
		for _, ad := range p.ad {
			be.bal[ad] = 500 * altcoin.Coin
		}
	}
	return
}

// ---- tests ----------------------------------------------------------------------

func TestCodes(t *testing.T) {
	c := encodeCode(codePrefixOff, offerCode{V: 1, Net: "main", ID: "x", Vyrn: 5})
	var o offerCode
	if err := decodeCode(codePrefixOff, c, &o); err != nil || o.Vyrn != 5 || o.ID != "x" {
		t.Fatalf("round trip: %v %+v", err, o)
	}
	// pasted with line breaks and spaces
	wrapped := c[:20] + "\n  " + c[20:40] + " \r\n" + c[40:]
	if err := decodeCode(codePrefixOff, wrapped, &o); err != nil {
		t.Fatalf("wrapped code: %v", err)
	}
	// one changed character anywhere in the body is caught
	body := []byte(c)
	for i := len(codePrefixOff); i < len(c)-9; i += 7 {
		m := append([]byte(nil), body...)
		if m[i] == 'A' {
			m[i] = 'B'
		} else {
			m[i] = 'A'
		}
		if err := decodeCode(codePrefixOff, string(m), &o); err == nil {
			t.Fatalf("changed character %d not caught", i)
		}
	}
	for _, bad := range []string{c[:len(c)-5], c[:len(c)/2], "hello", ""} {
		if err := decodeCode(codePrefixOff, bad, &o); err == nil {
			t.Fatalf("bad code %q accepted", bad)
		}
	}
	acc := encodeCode(codePrefixAcc, acceptCode{V: 1})
	if err := decodeCode(codePrefixOff, acc, &o); err == nil || !strings.Contains(err.Error(), "accept code") {
		t.Fatalf("accept code pasted as offer: %v", err)
	}
	if err := decodeCode(codePrefixAcc, c, &acceptCode{}); err == nil || !strings.Contains(err.Error(), "offer code") {
		t.Fatalf("offer code pasted as accept: %v", err)
	}
}

// The deadlines must nest so that the party holding the secret can never
// claim after the other side's refund window opens, at any time scale.
func TestTimingOrder(t *testing.T) {
	for _, f := range []float64{1, 150, 300} {
		T := Default
		if f > 1 {
			T = Default.Scaled(f)
		}
		// latest taker lock happens at T0+TakerLockBy; it must still leave the
		// maker time to claim before ClaimSafety, and the taker must have the
		// whole gap between its expiry and the maker's expiry to claim.
		if T.TakerLockBy+T.ClaimSafety >= T.RespLife {
			t.Fatalf("scale %v: taker lock too late for the maker to claim", f)
		}
		if T.RespLife+T.RefundGrace+2*time.Duration(float64(time.Hour)/f) > T.InitLife {
			t.Fatalf("scale %v: too little gap between the two expiries", f)
		}
		if T.StartWithin >= T.TakerLockBy || T.OfferTTL > T.TakerLockBy {
			t.Fatalf("scale %v: start windows out of order", f)
		}
	}
}

func TestDogeConfirmations(t *testing.T) {
	for _, c := range []struct {
		doge int64
		want int
	}{{10, 10}, {10_000, 10}, {10_001, 30}, {100_000, 30}, {100_001, 60}} {
		if got := DogeConfirmations(c.doge * altcoin.Coin); got != c.want {
			t.Errorf("%d DOGE: %d confirmations, want %d", c.doge, got, c.want)
		}
	}
}

func TestAgreement(t *testing.T) {
	a, b, now := setup(t)

	// amount limits and balances
	for _, c := range []struct {
		dir  string
		v, d int64
		msg  string
	}{
		{DirSellVyrn, 0, 50, "smallest swap"},
		{DirSellVyrn, 2000, 50, "largest swap"},
		{DirSellVyrn, 10, 5, "smallest swap"},
		{DirSellDoge, 10, 600, "you need"},
		{"x", 10, 50, "direction"},
	} {
		if _, err := a.e.NewOffer(c.dir, uint64(c.v)*vy, c.d*altcoin.Coin); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("offer %+v: %v", c, err)
		}
	}
	a.v.unlocked = false
	if _, err := a.e.NewOffer(DirSellVyrn, 10*vy, 50*altcoin.Coin); err == nil {
		t.Fatal("offer from a locked wallet")
	}
	a.v.unlocked = true

	s, err := a.e.NewOffer(DirSellVyrn, 10*vy, 50*altcoin.Coin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.e.Preview(s.OfferCode); err == nil || !strings.Contains(err.Error(), "your own offer") {
		t.Fatalf("own offer: %v", err)
	}
	p, err := b.e.Preview(s.OfferCode)
	if err != nil || p.Vyrn != 10*vy || p.Doge != 50*altcoin.Coin || p.MakerD != a.addr {
		t.Fatalf("preview: %v %+v", err, p)
	}
	if len(b.e.List()) != 0 {
		t.Fatal("preview must not create a swap")
	}

	// an offer expires
	*now = now.Add(Default.OfferTTL + time.Second)
	if _, err := b.e.Accept(s.OfferCode); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired offer: %v", err)
	}
	*now = now.Add(-Default.OfferTTL)

	acc, err := b.e.Accept(s.OfferCode)
	if err != nil {
		t.Fatal(err)
	}
	if acc.State != "wait_init" || acc.AcceptCode == "" {
		t.Fatalf("accepted: %+v", acc)
	}
	if _, err := b.e.Accept(s.OfferCode); err == nil {
		t.Fatal("accepted twice")
	}
	if err := b.e.Cancel(acc.ID); err != nil {
		t.Fatalf("taker cancels before anything is locked: %v", err)
	}

	// a different accept code cannot start the swap
	if _, err := a.e.Start(s.OfferCode); err == nil {
		t.Fatal("offer code used as accept code")
	}
	var ac acceptCode
	if err := decodeCode(codePrefixAcc, acc.AcceptCode, &ac); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*acceptCode){
		"amount":    func(c *acceptCode) { c.Doge-- },
		"hash":      func(c *acceptCode) { c.Hash = strings.Repeat("00", 32) },
		"lifetimes": func(c *acceptCode) { c.RL += 3600 },
		"network":   func(c *acceptCode) { c.Net = "main" },
		"own addr":  func(c *acceptCode) { c.TakerD = a.addr },
		"bad doge":  func(c *acceptCode) { c.TakerD = "nothing" },
		"future":    func(c *acceptCode) { c.T0 = now.Unix() + 3600 },
		"too old":   func(c *acceptCode) { c.T0 = now.Unix() - int64(Default.StartWithin/time.Second) },
		"other id":  func(c *acceptCode) { c.ID = "ffffffffffffffff" },
	} {
		c := ac
		mod(&c)
		if _, err := a.e.Start(encodeCode(codePrefixAcc, c)); err == nil {
			t.Errorf("accept code with changed %s was used", name)
		}
	}
	if st, _ := a.e.Get(s.ID); st.State != "offered" || len(a.v.locks) != 0 {
		t.Fatalf("a rejected accept code changed the swap: %s, %d locks", st.State, len(a.v.locks))
	}

	// the real one starts it: the maker locks its VYRN at once
	st, err := a.e.Start(acc.AcceptCode)
	if err != nil {
		t.Fatal(err)
	}
	if st.T0 != ac.T0 || st.TakerD != b.addr || len(a.v.locks) != 1 {
		t.Fatalf("started: %+v, %d locks", st, len(a.v.locks))
	}
	if _, err := a.e.Start(acc.AcceptCode); err == nil {
		t.Fatal("started twice")
	}
	if err := a.e.Cancel(st.ID); err == nil {
		t.Fatal("cancelled after locking")
	}

	// swaps survive a restart
	re, err := Open(a.e.dir, a.v, a.e.Alts(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := re.Get(st.ID); !ok || g.State != st.State || g.AcceptCode != acc.AcceptCode {
		t.Fatalf("after reopen: %+v", g)
	}
}

func TestDogeSellerNeedsBalance(t *testing.T) {
	a, b, _ := setup(t)
	s, err := a.e.NewOffer(DirSellVyrn, 10*vy, 499*altcoin.Coin+altcoin.Coin/2)
	if err != nil {
		t.Fatal(err)
	}
	// bob has 500 DOGE: not enough for 499.5 plus the fee reserve
	if _, err := b.e.Accept(s.OfferCode); err == nil || !strings.Contains(err.Error(), "you need") {
		t.Fatalf("taker without enough DOGE: %v", err)
	}
	s2, err := a.e.NewOffer(DirSellDoge, 10*vy, 50*altcoin.Coin)
	if err != nil {
		t.Fatal(err)
	}
	b.v.spend = 5 * vy
	if _, err := b.e.Accept(s2.OfferCode); err == nil || !strings.Contains(err.Error(), "you need") {
		t.Fatalf("taker without enough VYRN: %v", err)
	}
}

// Litecoin and Dash: version-2 codes carrying the coin, each coin's own
// limits and addresses, and no mixing of coins between offer and accept.
func TestOtherCoins(t *testing.T) {
	a, b, _ := setup(t)
	for _, c := range []*altcoin.Chain{altcoin.LTC, altcoin.DASH} {
		if _, err := a.e.NewOfferCoin(c.Ticker, DirSellVyrn, 10*vy, c.MinSwap-1); err == nil || !strings.Contains(err.Error(), c.Ticker) {
			t.Fatalf("%s below minimum: %v", c.Ticker, err)
		}
		s, err := a.e.NewOfferCoin(strings.ToLower(c.Ticker), DirSellVyrn, 10*vy, c.MinSwap*3)
		if err != nil {
			t.Fatal(err)
		}
		if s.Coin != c.Ticker || s.MakerD != a.ad[c.Ticker] {
			t.Fatalf("%s offer: %+v", c.Ticker, s)
		}
		var o offerCode
		if err := decodeCode(codePrefixOff, s.OfferCode, &o); err != nil || o.V != 2 || o.Coin != c.Ticker {
			t.Fatalf("%s code: v%d %q %v", c.Ticker, o.V, o.Coin, err)
		}
		// what a 0.22.1 wallet does with it: it only takes version 1
		if o.V == 1 {
			t.Fatal("a 0.22.1 wallet would read this as a Dogecoin offer")
		}
		p, err := b.e.Preview(s.OfferCode)
		if err != nil || p.Ticker() != c.Ticker {
			t.Fatalf("%s preview: %v", c.Ticker, err)
		}
		acc, err := b.e.Accept(s.OfferCode)
		if err != nil {
			t.Fatal(err)
		}
		if acc.TakerD != b.ad[c.Ticker] {
			t.Fatalf("%s taker address %s", c.Ticker, acc.TakerD)
		}
		var ac acceptCode
		if err := decodeCode(codePrefixAcc, acc.AcceptCode, &ac); err != nil || ac.V != 2 || ac.Coin != c.Ticker {
			t.Fatalf("%s accept code: %v", c.Ticker, err)
		}
		// the same accept code relabelled as another coin, or as a v1 (Dogecoin) code, is refused
		for _, m := range []func(*acceptCode){
			func(x *acceptCode) { x.Coin = "DOGE" },
			func(x *acceptCode) { x.V, x.Coin = 1, "" },
			func(x *acceptCode) { x.Coin = "BTC" },
			func(x *acceptCode) { x.V = 3 },
		} {
			x := ac
			m(&x)
			if _, err := a.e.Start(encodeCode(codePrefixAcc, x)); err == nil {
				t.Fatalf("%s: changed accept code %+v used", c.Ticker, x)
			}
		}
		// a Dogecoin address in a Litecoin/Dash accept code is refused
		x := ac
		x.TakerD = b.ad["DOGE"]
		if _, err := a.e.Start(encodeCode(codePrefixAcc, x)); err == nil {
			t.Fatalf("%s accepted a Dogecoin address", c.Ticker)
		}
		st, err := a.e.Start(acc.AcceptCode)
		if err != nil {
			t.Fatalf("%s start: %v", c.Ticker, err)
		}
		if addr, _ := a.e.Contract(st); addr == "" {
			t.Fatalf("%s: no contract address", c.Ticker)
		} else if _, err := c.Test.Decode(addr); err != nil {
			t.Fatalf("%s contract address %s: %v", c.Ticker, addr, err)
		}
	}
	// an offer for a coin the wallet is not set up for
	solo, err := Open(t.TempDir(), newFakeV("carol"), []*Alt{a.e.alts["DOGE"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := a.e.NewOfferCoin("DASH", DirSellVyrn, 10*vy, altcoin.DASH.MinSwap*2)
	if _, err := solo.Preview(s.OfferCode); err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("unset coin: %v", err)
	}
	if _, err := a.e.NewOfferCoin("BTC", DirSellVyrn, 10*vy, altcoin.Coin); err == nil {
		t.Fatal("unknown coin")
	}
	// version-1 offer codes stay Dogecoin and carry no coin field (0.22.1 reads them)
	d, _ := a.e.NewOffer(DirSellVyrn, 10*vy, 50*altcoin.Coin)
	var o offerCode
	_ = decodeCode(codePrefixOff, d.OfferCode, &o)
	raw, _ := json.Marshal(o)
	if o.V != 1 || strings.Contains(string(raw), `"coin"`) || d.Coin != "" || d.Ticker() != "DOGE" {
		t.Fatalf("Dogecoin offer is not 0.22.1-compatible: %s", raw)
	}
}

// Code swaps refuse sizes whose recommended VYRN confirmations cannot
// finish inside the swap's deadlines.
func TestMaxConfirmable(t *testing.T) {
	e := &Engine{T: Default}
	if got := e.maxConfirmable(); got != 1_000*blockchain.Coin {
		t.Fatalf("largest confirmable code swap %d, want 1,000 VYRN", got)
	}
	e.T = Default.Scaled(300)
	if e.maxConfirmable() < 1_000_000*blockchain.Coin {
		t.Fatal("scaled test schedules should not be capped")
	}
}

func TestBoardAmountBounds(t *testing.T) {
	if _, err := vyrnAmount("999999999999.99999999"); err == nil {
		t.Fatal("an amount above the supply was accepted")
	}
	if v, err := vyrnAmount("1000.5"); err != nil || v.Uint64() != 100_050_000_000 {
		t.Fatalf("1000.5 VYRN: %v %v", v, err)
	}
	if boardUnits("999999999999.999999", "USDC") != 0 {
		t.Fatal("oversized USDC amount wrapped instead of being refused")
	}
	if boardUnits("10", "USDC") != 10*altcoin.Coin {
		t.Fatal("10 USDC")
	}
}
