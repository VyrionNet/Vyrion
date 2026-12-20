package board

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

func sign(addr, msg string) string {
	h := sha256.Sum256([]byte(addr + "|" + msg))
	return hex.EncodeToString(h[:])
}

func testBoard(t *testing.T, now *time.Time) *Board {
	return &Board{Dir: t.TempDir(), Network: "regtest", Now: func() time.Time { return *now }, HTLC: altcoin.EVMAddress{1},
		VerifyVyrion: func(a, sig, msg string) bool { return sig == sign(a, msg) },
		ValidVyrion:  func(a string) bool { return strings.HasPrefix(a, "vy1") }}
}

func testOffer(now time.Time) Offer {
	return Offer{V: 1, Network: "regtest", Coin: "USDC", Price: "0.5", VyrnMin: "10", VyrnMax: "100", MaxOpen: 1,
		MakerV: "vy1seller", MakerBase: "0x" + strings.Repeat("ab", 20), Expires: now.Unix() + 3600, Nonce: "abcdef0123"}
}

func TestPublishWithdraw(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := testBoard(t, &now)
	o := testOffer(now)
	if _, err := b.Publish(o, sign("vy1other", OfferText(&o))); err == nil {
		t.Fatal("an offer signed by someone else was accepted")
	}
	bad := o
	bad.Price = "abc"
	if _, err := b.Publish(bad, sign(bad.MakerV, OfferText(&bad))); err == nil {
		t.Fatal("a bad price was accepted")
	}
	bad = o
	bad.Expires = now.Unix() + 8*86400
	if _, err := b.Publish(bad, sign(bad.MakerV, OfferText(&bad))); err == nil {
		t.Fatal("an 8-day offer was accepted")
	}
	id, err := b.Publish(o, sign(o.MakerV, OfferText(&o)))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Offers("")) != 1 || len(b.Offers("ETH")) != 0 {
		t.Fatal("offer list")
	}
	// the same offer again: same id, not a second one
	if id2, _ := b.Publish(o, sign(o.MakerV, OfferText(&o))); id2 != id || len(b.Offers("")) != 1 {
		t.Fatal("duplicate offer")
	}
	if err := b.Withdraw(id, sign("vy1other", "Vyrion swap: withdraw offer "+id)); err == nil {
		t.Fatal("someone else withdrew the offer")
	}
	if err := b.Withdraw(id, sign(o.MakerV, "Vyrion swap: withdraw offer "+id)); err != nil {
		t.Fatal(err)
	}
	if len(b.Offers("")) != 0 {
		t.Fatal("withdrawn offer still listed")
	}
	// saved and reloaded
	id, _ = b.Publish(o, sign(o.MakerV, OfferText(&o)))
	b2 := testBoard(t, &now)
	b2.Dir = b.Dir
	if v := b2.Offers(""); len(v) != 1 || v[0].ID != id {
		t.Fatal("offers not kept across restarts")
	}
	// expired offers drop off
	now = now.Add(2 * time.Hour)
	if len(b2.Offers("")) != 0 {
		t.Fatal("expired offer still listed")
	}
}

func TestNotReadyRefuses(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := testBoard(t, &now)
	b.Ready = func() error { return errors.New("code differs") }
	o := testOffer(now)
	if _, err := b.Publish(o, sign(o.MakerV, OfferText(&o))); err == nil || !strings.Contains(err.Error(), "code differs") {
		t.Fatalf("publish on an unverified contract: %v", err)
	}
	if _, err := b.Quote("x", "1", "vy1a", "0x"+strings.Repeat("ab", 20)); err == nil {
		t.Fatal("quote on an unverified contract")
	}
	b.HTLC = altcoin.EVMAddress{}
	b.Ready = nil
	if _, err := b.NewTake(TakeReq{}, "ip"); err == nil {
		t.Fatal("take without a contract")
	}
}

func TestTakeAndUpdates(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := testBoard(t, &now)
	o := testOffer(now)
	id, err := b.Publish(o, sign(o.MakerV, OfferText(&o)))
	if err != nil {
		t.Fatal(err)
	}
	k := altcoin.KeyFromBytes([]byte(strings.Repeat("k", 32)))
	req := func(vyrn, coin string) TakeReq {
		ts := now.Unix()
		msg := TakeText(id, vyrn, coin, "USDC", "vy1buyer", k.EVMAddress().String(), ts)
		return TakeReq{OfferID: id, Vyrn: vyrn, BuyerV: "vy1buyer", BuyerBase: k.EVMAddress().String(), Time: ts, Sig: hex.EncodeToString(k.SignEIP191([]byte(msg)))}
	}
	if _, err := b.NewTake(req("5", "2.5"), "ip"); err == nil {
		t.Fatal("below the minimum accepted")
	}
	if _, err := b.NewTake(req("101", "50.5"), "ip"); err == nil {
		t.Fatal("above what is left accepted")
	}
	r := req("20", "10")
	r.BuyerV = "vy1thief"
	if _, err := b.NewTake(r, "ip"); err == nil {
		t.Fatal("a take whose signature covers another Vyrion address was accepted")
	}
	tk, err := b.NewTake(req("20", "10"), "ip")
	if err != nil {
		t.Fatal(err)
	}
	if tk.CoinAmt != "10" || tk.State != TakeNew {
		t.Fatalf("take %+v", tk)
	}
	up := func(u Update, who string) error {
		u.TakeID, u.Time = tk.ID, now.Unix()
		u.Sig = sign(who, UpdateText(&u))
		return b.Apply(u)
	}
	secret := sha256.Sum256([]byte("s"))
	hash := sha256.Sum256(secret[:])
	locked := Update{State: TakeLocked, VLock: strings.Repeat("1", 64), Hash: hex.EncodeToString(hash[:]), T0: now.Unix(), BaseExpiry: now.Unix() + 7200, LockBy: now.Unix() + 1800}
	if err := up(locked, "vy1buyer"); err == nil {
		t.Fatal("an update not signed by the seller was accepted")
	}
	if err := up(Update{State: TakeDone}, o.MakerV); err == nil {
		t.Fatal("new -> done accepted")
	}
	if err := up(locked, o.MakerV); err != nil {
		t.Fatal(err)
	}
	wrong := sha256.Sum256([]byte("x"))
	if err := up(Update{State: TakeClaimed, Secret: hex.EncodeToString(wrong[:])}, o.MakerV); err == nil {
		t.Fatal("a wrong secret was accepted")
	}
	if err := up(Update{State: TakeClaimed, Secret: hex.EncodeToString(secret[:])}, o.MakerV); err != nil {
		t.Fatal(err)
	}
	if err := up(Update{State: TakeExpired}, o.MakerV); err == nil {
		t.Fatal("claimed -> expired accepted")
	}
	// the pay check: what the buyer's page relies on
	g, _ := b.Get(tk.ID)
	g.State = TakeLocked
	good := LockView{Status: "active", Claim: "vy1buyer", Amount: 20 * 100_000_000, Hash: g.Hash, ExpiryTime: now.Unix() + 6*3600, Confs: 3, Recommend: 3}
	if ok, why := b.payCheck(g, &good, now.Unix()); !ok {
		t.Fatal(why)
	}
	for name, l := range map[string]LockView{
		"other buyer":   {Status: "active", Claim: "vy1thief", Amount: good.Amount, Hash: good.Hash, ExpiryTime: good.ExpiryTime, Confs: 3, Recommend: 3},
		"less VYRN":     {Status: "active", Claim: "vy1buyer", Amount: good.Amount - 1, Hash: good.Hash, ExpiryTime: good.ExpiryTime, Confs: 3, Recommend: 3},
		"other hash":    {Status: "active", Claim: "vy1buyer", Amount: good.Amount, Hash: strings.Repeat("0", 64), ExpiryTime: good.ExpiryTime, Confs: 3, Recommend: 3},
		"unconfirmed":   {Status: "active", Claim: "vy1buyer", Amount: good.Amount, Hash: good.Hash, ExpiryTime: good.ExpiryTime, Confs: 1, Recommend: 3},
		"ends too soon": {Status: "active", Claim: "vy1buyer", Amount: good.Amount, Hash: good.Hash, ExpiryTime: now.Unix() + 7200 + 3600, Confs: 3, Recommend: 3},
		"claimed":       {Status: "claimed", Claim: "vy1buyer", Amount: good.Amount, Hash: good.Hash, ExpiryTime: good.ExpiryTime, Confs: 3, Recommend: 3},
	} {
		if ok, _ := b.payCheck(g, &l, now.Unix()); ok {
			t.Errorf("%s: pay allowed", name)
		}
	}
	if ok, _ := b.payCheck(g, &good, now.Unix()+1800); ok {
		t.Error("pay allowed after the deadline")
	}
}
