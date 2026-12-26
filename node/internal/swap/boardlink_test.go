package swap

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/altcoin/basetest"
	"github.com/vyrion-network/vyrion-node/internal/board"
)

// vchain is a tiny shared Vyrion hash-lock chain for the board test.
type vchain struct {
	now   *time.Time
	locks map[string]*LockInfo
	n     int
}

// vwallet is one wallet on it (implements Vyrion).
type vwallet struct {
	*fakeV
	c *vchain
}

func (w *vwallet) CreateLock(claim string, amount uint64, hash [32]byte, secs int64, refund string) (string, error) {
	w.c.n++
	id := fmt.Sprintf("%064x", w.c.n)
	w.c.locks[id] = &LockInfo{ID: id, Status: "active", Claim: claim, Amount: amount, Hash: hash, ExpiryTime: w.c.now.Unix() + secs, Confirmations: 6, Recommended: 3}
	w.spend -= amount
	return id, nil
}
func (w *vwallet) FindLock(claim string, hash [32]byte) (LockInfo, bool) {
	for _, l := range w.c.locks {
		if l.Claim == claim && l.Hash == hash {
			return *l, true
		}
	}
	return LockInfo{}, false
}
func (w *vwallet) Lock(id string) (LockInfo, bool) {
	l := w.c.locks[id]
	if l == nil {
		return LockInfo{}, false
	}
	return *l, true
}
func (w *vwallet) Claim(id string, secret [32]byte) (string, error) {
	l := w.c.locks[id]
	h := sha256.Sum256(secret[:])
	if l == nil || l.Status != "active" || h != l.Hash {
		return "", errors.New("cannot claim")
	}
	l.Status = "claimed"
	l.Secret, l.HasSecret = secret, true
	return "claimtx" + id[:8], nil
}

func fakeSign(addr, msg string) (string, error) {
	h := sha256.Sum256([]byte(addr + "|" + msg))
	return hex.EncodeToString(h[:]), nil
}

func fakeVerify(addr, sig, msg string) bool {
	s, _ := fakeSign(addr, msg)
	return s == sig
}

func TestBoardPurchaseEndToEnd(t *testing.T) { runBoardPurchase(t, false) }

// The same with a smart-wallet buyer (like the Base app with a passkey):
// it signs with ERC-6492 before it exists and pays through execute().
func TestBoardPurchaseSmartWallet(t *testing.T) { runBoardPurchase(t, true) }

func runBoardPurchase(t *testing.T, smart bool) {
	now := time.Unix(1_800_000_000, 0)
	chain := basetest.New(84532)
	chain.NoSafeLag = true
	chain.Now = func() time.Time { return now }
	rpcSrv := httptest.NewServer(chain.Handler())
	defer rpcSrv.Close()
	rpc := &altcoin.BaseRPC{Servers: []string{rpcSrv.URL}}
	vc := &vchain{now: &now, locks: map[string]*LockInfo{}}

	// the board
	b := &board.Board{Dir: t.TempDir(), Network: "regtest", VerifyVyrion: fakeVerify, ValidVyrion: func(a string) bool { return strings.HasPrefix(a, "vy1") },
		Base: rpc, USDC: chain.USDC, HTLC: chain.HTLC, ChainID: 84532, Now: func() time.Time { return now },
		Lock: func(id string) (board.LockView, bool) {
			l := vc.locks[id]
			if l == nil {
				return board.LockView{}, false
			}
			return board.LockView{Status: l.Status, Claim: l.Claim, Amount: l.Amount, Hash: hex.EncodeToString(l.Hash[:]), ExpiryTime: l.ExpiryTime, Confs: int(l.Confirmations), Recommend: int(l.Recommended)}, true
		}}
	mux := http.NewServeMux()
	b.Routes(mux, func(string) bool { return true }, func(*http.Request) string { return "1.2.3.4" })
	bsrv := httptest.NewServer(mux)
	defer bsrv.Close()

	// the seller's wallet
	mk := altcoin.KeyFromBytes(bytes.Repeat([]byte{61}, 32))
	mv := &vwallet{fakeV: newFakeV("seller"), c: vc}
	conf := &BaseConf{RPC: rpc, ChainID: 84532, HTLC: chain.HTLC, Token: chain.USDC, USDC: chain.USDC}
	e, err := Open(t.TempDir(), mv, []*Alt{{Chain: altcoin.USDC, Net: altcoin.USDC.Test, Base: conf, Key: func() (altcoin.Key, error) { return mk, nil }}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.Now = func() time.Time { return now }
	e.Board = &BoardLink{URL: bsrv.URL, Sign: fakeSign, Poll: time.Second}
	eth := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	chain.Fund(mk.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), nil) // gas for the seller's claim

	p, err := e.PublishOffer("USDC", "0.5", "10", "100", 2, 24)
	if err != nil {
		t.Fatal(err)
	}
	var offers struct{ Offers []board.OfferView }
	getJSON(t, bsrv.URL+"/api/v1/board/offers", &offers)
	if len(offers.Offers) != 1 || offers.Offers[0].ID != p.ID || offers.Offers[0].VyrnLeft != "100" {
		t.Fatalf("offers: %+v", offers)
	}

	// a buyer with a Base wallet and a Vyrion address
	bk := altcoin.KeyFromBytes(bytes.Repeat([]byte{62}, 32))
	buyerAddr := bk.EVMAddress()
	if smart {
		buyerAddr = chain.SmartWalletAddr(bk.EVMAddress())
	}
	buyerV := "vy1buyer"
	take := func(k altcoin.Key, vyrn, coinAmt string) (board.TakeView, error) {
		ts := now.Unix()
		msg := board.TakeText(p.ID, vyrn, coinAmt, "USDC", buyerV, buyerAddr.String(), ts)
		sig := k.SignEIP191([]byte(msg))
		if smart {
			sig = chain.SmartWalletSign(k, altcoin.EIP191Hash([]byte(msg)))
		}
		req := board.TakeReq{OfferID: p.ID, Vyrn: vyrn, BuyerV: buyerV, BuyerBase: buyerAddr.String(), Time: ts, Sig: hex.EncodeToString(sig)}
		var v board.TakeView
		err := postJSON(bsrv.URL+"/api/v1/board/take", req, &v)
		return v, err
	}
	if _, err := take(bk, "40", "20"); err == nil || !strings.Contains(err.Error(), "USDC") {
		t.Fatalf("a buyer without USDC: %v", err)
	}
	chain.Fund(buyerAddr, new(big.Int).Div(eth, big.NewInt(100)), big.NewInt(50_000_000)) // 0.01 ETH, 50 USDC
	chain.Fund(bk.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), nil)              // gas for the key
	if _, err := take(bk, "40", "21"); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("a take signed for another amount: %v", err)
	}
	tv, err := take(bk, "40", "20")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := take(bk, "20", "10"); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("a second take at once: %v", err)
	}

	// the seller's wallet picks it up, checks it and locks VYRN for the buyer
	e.Tick()
	got := func() board.TakeView {
		var v board.TakeView
		getJSON(t, bsrv.URL+"/api/v1/board/take/"+tv.ID, &v)
		return v
	}
	v := got()
	if v.State != board.TakeLocked || v.VLockInfo == nil || v.VLockInfo.Claim != buyerV || v.VLockInfo.Amount != 40*vy || v.BaseExpiry == 0 {
		t.Fatalf("after the seller's lock: %+v (%s)", v.Take, v.Note)
	}
	if !v.PayOK {
		t.Fatalf("not safe to pay: %s", v.PayWait)
	}
	// the buyer's page: approve and lock exactly what the take says
	amt, _ := new(big.Int).SetString(v.BaseAmount, 10)
	h, _ := hex.DecodeString(v.Hash)
	seller, _ := altcoin.ParseEVMAddress(v.MakerBase)
	sendRaw := func(to altcoin.EVMAddress, data []byte) {
		n, _ := rpc.Nonce(bk.EVMAddress(), "pending")
		tx := &altcoin.EVMTx{ChainID: 84532, Nonce: n, TipCap: big.NewInt(1e6), FeeCap: big.NewInt(1e9), Gas: 900_000, To: to, Value: new(big.Int), Data: data}
		tx.Sign(bk)
		h, err := chain.Submit(tx.Raw())
		if err != nil {
			t.Fatal(err)
		}
		if r := chain.Receipt(h); r == nil || !r.Success {
			t.Fatalf("buyer's transaction failed: %+v", r)
		}
	}
	send := func(to altcoin.EVMAddress, data []byte) {
		if !smart {
			sendRaw(to, data)
			return
		}
		if !chain.SmartWalletDeployed(buyerAddr) { // the first transaction deploys the wallet
			sendRaw(chain.SmartWallets(), altcoin.ABICall("createAccount(address)", bk.EVMAddress()))
		}
		exec := altcoin.Selector("execute(address,uint256,bytes)")
		call := append(exec[:], altcoin.ABIEncode(to, big.NewInt(0), big.NewInt(96), big.NewInt(int64(len(data))))...)
		call = append(call, data...)
		call = append(call, make([]byte, (32-len(data)%32)%32)...)
		sendRaw(buyerAddr, call)
	}
	send(chain.USDC, altcoin.ERC20ApproveData(chain.HTLC, amt))
	send(chain.HTLC, altcoin.HTLCLockData(seller, chain.USDC, amt, [32]byte(h), uint64(v.BaseExpiry)))
	if v = got(); v.BaseState != "locked" || v.LockID == "" {
		t.Fatalf("buyer's lock not seen: %q", v.BaseState)
	}
	for i := 0; i < 12; i++ { // confirmations
		chain.Mine()
	}
	for i := 0; i < 6; i++ {
		now = now.Add(30 * time.Second)
		chain.Mine()
		e.Tick()
	}
	v = got()
	if v.State != board.TakeDone || v.Secret == "" {
		t.Fatalf("after the seller's claim: state %s, note %q", v.State, v.Note)
	}
	if vc.locks[v.VLock].Status != "claimed" {
		t.Fatal("the buyer's VYRN were not claimed")
	}
	if chain.TokenBalance(mk.EVMAddress()).Int64() != 20_000_000 {
		t.Fatalf("seller got %s USDC base units", chain.TokenBalance(mk.EVMAddress()))
	}
	var offers2 struct{ Offers []board.OfferView }
	getJSON(t, bsrv.URL+"/api/v1/board/offers", &offers2)
	if len(offers2.Offers) != 1 || offers2.Offers[0].VyrnLeft != "60" || offers2.Offers[0].Completed != 1 {
		t.Fatalf("offer after the sale: %+v", offers2.Offers)
	}
}

// The seller's wallet refuses a take whose buyer can no longer pay, and the
// board marks it rejected.
func TestBoardSellerChecksBuyer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	chain := basetest.New(84532)
	chain.NoSafeLag = true
	chain.Now = func() time.Time { return now }
	rpcSrv := httptest.NewServer(chain.Handler())
	defer rpcSrv.Close()
	rpc := &altcoin.BaseRPC{Servers: []string{rpcSrv.URL}}
	vc := &vchain{now: &now, locks: map[string]*LockInfo{}}
	b := &board.Board{Dir: t.TempDir(), Network: "regtest", VerifyVyrion: fakeVerify, ValidVyrion: func(a string) bool { return strings.HasPrefix(a, "vy1") },
		Base: rpc, USDC: chain.USDC, HTLC: chain.HTLC, ChainID: 84532, Now: func() time.Time { return now }}
	mux := http.NewServeMux()
	b.Routes(mux, func(string) bool { return true }, func(*http.Request) string { return "1.2.3.4" })
	bsrv := httptest.NewServer(mux)
	defer bsrv.Close()
	mk := altcoin.KeyFromBytes(bytes.Repeat([]byte{71}, 32))
	mv := &vwallet{fakeV: newFakeV("seller"), c: vc}
	conf := &BaseConf{RPC: rpc, ChainID: 84532, HTLC: chain.HTLC, Token: chain.USDC, USDC: chain.USDC}
	e, _ := Open(t.TempDir(), mv, []*Alt{{Chain: altcoin.USDC, Net: altcoin.USDC.Test, Base: conf, Key: func() (altcoin.Key, error) { return mk, nil }}}, nil)
	e.Now = func() time.Time { return now }
	e.Board = &BoardLink{URL: bsrv.URL, Sign: fakeSign, Poll: time.Second}
	eth := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	chain.Fund(mk.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), nil)
	p, err := e.PublishOffer("USDC", "1", "10", "50", 1, 24)
	if err != nil {
		t.Fatal(err)
	}
	bk := altcoin.KeyFromBytes(bytes.Repeat([]byte{72}, 32))
	chain.Fund(bk.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), big.NewInt(30_000_000))
	ts := now.Unix()
	msg := board.TakeText(p.ID, "25", "25", "USDC", "vy1buyer", bk.EVMAddress().String(), ts)
	var tv board.TakeView
	if err := postJSON(bsrv.URL+"/api/v1/board/take", board.TakeReq{OfferID: p.ID, Vyrn: "25", BuyerV: "vy1buyer", BuyerBase: bk.EVMAddress().String(), Time: ts,
		Sig: hex.EncodeToString(bk.SignEIP191([]byte(msg)))}, &tv); err != nil {
		t.Fatal(err)
	}
	// the buyer moves the USDC away before the seller's wallet looks
	n, _ := rpc.Nonce(bk.EVMAddress(), "pending")
	tx := &altcoin.EVMTx{ChainID: 84532, Nonce: n, TipCap: big.NewInt(1e6), FeeCap: big.NewInt(1e9), Gas: 100_000, To: chain.USDC, Value: new(big.Int),
		Data: altcoin.ERC20TransferData(chain.Deployer, big.NewInt(30_000_000))}
	tx.Sign(bk)
	chain.Submit(tx.Raw())
	e.Tick()
	var v board.TakeView
	getJSON(t, bsrv.URL+"/api/v1/board/take/"+tv.ID, &v)
	if v.State != board.TakeRejected || !strings.Contains(v.Note, "enough") {
		t.Fatalf("take: %s %q", v.State, v.Note)
	}
	if len(vc.locks) != 0 {
		t.Fatal("VYRN were locked for a buyer who cannot pay")
	}
}

func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

func postJSON(url string, in, out any) error {
	b, _ := json.Marshal(in)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		var e struct{ Error string }
		json.NewDecoder(resp.Body).Decode(&e)
		return errors.New(e.Error)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// A board that invents a purchase (not signed by the buyer's Base key) gets
// nothing locked: the seller's wallet checks the buyer's signature itself.
func TestBoardForgedTakeRefused(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	chain := basetest.New(84532)
	chain.NoSafeLag = true
	chain.Now = func() time.Time { return now }
	rpcSrv := httptest.NewServer(chain.Handler())
	defer rpcSrv.Close()
	rpc := &altcoin.BaseRPC{Servers: []string{rpcSrv.URL}}
	vc := &vchain{now: &now, locks: map[string]*LockInfo{}}
	mk := altcoin.KeyFromBytes(bytes.Repeat([]byte{81}, 32))
	mv := &vwallet{fakeV: newFakeV("seller"), c: vc}
	conf := &BaseConf{RPC: rpc, ChainID: 84532, HTLC: chain.HTLC, Token: chain.USDC, USDC: chain.USDC}
	var take *board.Take
	var updates []board.Update
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/board/offer", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"id":"0123456789ab"}`)) })
	mux.HandleFunc("GET /api/v1/board/takes", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"takes": []*board.Take{take}})
	})
	mux.HandleFunc("POST /api/v1/board/update", func(w http.ResponseWriter, r *http.Request) {
		var u board.Update
		json.NewDecoder(r.Body).Decode(&u)
		updates = append(updates, u)
		w.Write([]byte(`{"ok":true}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e, _ := Open(t.TempDir(), mv, []*Alt{{Chain: altcoin.USDC, Net: altcoin.USDC.Test, Base: conf, Key: func() (altcoin.Key, error) { return mk, nil }}}, nil)
	e.Now = func() time.Time { return now }
	e.Board = &BoardLink{URL: srv.URL, Sign: fakeSign, Poll: time.Second}
	eth := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	chain.Fund(mk.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), nil)
	p, err := e.PublishOffer("USDC", "0.5", "10", "100", 2, 24)
	if err != nil {
		t.Fatal(err)
	}
	victim := altcoin.KeyFromBytes(bytes.Repeat([]byte{82}, 32)) // holds USDC, never signed anything
	chain.Fund(victim.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), big.NewInt(50_000_000))
	other := altcoin.KeyFromBytes(bytes.Repeat([]byte{83}, 32))
	msg := board.TakeText(p.ID, "20", "10", "USDC", "vy1attacker", victim.EVMAddress().String(), now.Unix())
	take = &board.Take{ID: strings.Repeat("ab", 12), OfferID: p.ID, Coin: "USDC", Vyrn: "20", CoinAmt: "10", BuyerV: "vy1attacker",
		BuyerBase: victim.EVMAddress().String(), MakerV: p.Offer.MakerV, MakerBase: p.Offer.MakerBase, State: board.TakeNew,
		SignedAt: now.Unix(), BuyerSig: hex.EncodeToString(other.SignEIP191([]byte(msg)))}
	e.Tick()
	if len(vc.locks) != 0 {
		t.Fatal("VYRN were locked for a forged purchase")
	}
	if len(updates) != 1 || updates[0].State != board.TakeRejected || !strings.Contains(updates[0].Note, "not signed") {
		t.Fatalf("updates: %+v", updates)
	}
}
