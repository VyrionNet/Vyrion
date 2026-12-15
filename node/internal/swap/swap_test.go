package swap

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/doge"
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
func (b *fakeB) UTXOs(a string) ([]doge.UTXO, error) {
	if v := b.bal[a]; v > 0 {
		return []doge.UTXO{{TxID: strings.Repeat("ab", 32), Value: v, Confirmations: 20}}, nil
	}
	return nil, nil
}
func (b *fakeB) AddressTxIDs(string) ([]string, error) { return nil, nil }
func (b *fakeB) RawTx(string) ([]byte, int, error)     { return nil, 0, errors.New("not found") }
func (b *fakeB) Broadcast(raw []byte) (string, error)  { return "", errors.New("not in this test") }

type party struct {
	e    *Engine
	v    *fakeV
	addr string
}

func newParty(t *testing.T, name string, b *fakeB, now *time.Time) party {
	t.Helper()
	k, err := doge.KeyFromSeed([]byte("seed of "+name+" padded to at least 32 bytes"), 0)
	if err != nil {
		t.Fatal(err)
	}
	v := newFakeV(name)
	e, err := Open(t.TempDir(), v, &Dogecoin{Net: doge.Testnet, Backend: b, Key: func() (doge.Key, error) { return k, nil }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.Now = func() time.Time { return *now }
	return party{e, v, doge.Testnet.PKHAddress(k.PKH())}
}

const vy = 100_000_000

func setup(t *testing.T) (a, b party, now *time.Time) {
	n := time.Unix(1_790_000_000, 0)
	now = &n
	be := &fakeB{bal: map[string]int64{}}
	a, b = newParty(t, "alice", be, now), newParty(t, "bob", be, now)
	be.bal[a.addr], be.bal[b.addr] = 500*doge.Coin, 500*doge.Coin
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
		if got := DogeConfirmations(c.doge * doge.Coin); got != c.want {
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
		if _, err := a.e.NewOffer(c.dir, uint64(c.v)*vy, c.d*doge.Coin); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("offer %+v: %v", c, err)
		}
	}
	a.v.unlocked = false
	if _, err := a.e.NewOffer(DirSellVyrn, 10*vy, 50*doge.Coin); err == nil {
		t.Fatal("offer from a locked wallet")
	}
	a.v.unlocked = true

	s, err := a.e.NewOffer(DirSellVyrn, 10*vy, 50*doge.Coin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.e.Preview(s.OfferCode); err == nil || !strings.Contains(err.Error(), "your own offer") {
		t.Fatalf("own offer: %v", err)
	}
	p, err := b.e.Preview(s.OfferCode)
	if err != nil || p.Vyrn != 10*vy || p.Doge != 50*doge.Coin || p.MakerD != a.addr {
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
	re, err := Open(a.e.dir, a.v, a.e.d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := re.Get(st.ID); !ok || g.State != st.State || g.AcceptCode != acc.AcceptCode {
		t.Fatalf("after reopen: %+v", g)
	}
}

func TestDogeSellerNeedsBalance(t *testing.T) {
	a, b, _ := setup(t)
	s, err := a.e.NewOffer(DirSellVyrn, 10*vy, 499*doge.Coin+doge.Coin/2)
	if err != nil {
		t.Fatal(err)
	}
	// bob has 500 DOGE: not enough for 499.5 plus the fee reserve
	if _, err := b.e.Accept(s.OfferCode); err == nil || !strings.Contains(err.Error(), "you need") {
		t.Fatalf("taker without enough DOGE: %v", err)
	}
	s2, err := a.e.NewOffer(DirSellDoge, 10*vy, 50*doge.Coin)
	if err != nil {
		t.Fatal(err)
	}
	b.v.spend = 5 * vy
	if _, err := b.e.Accept(s2.OfferCode); err == nil || !strings.Contains(err.Error(), "you need") {
		t.Fatalf("taker without enough VYRN: %v", err)
	}
}
