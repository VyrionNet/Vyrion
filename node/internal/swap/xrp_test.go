package swap

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/altcoin/xrpltest"
)

// xrpEnv: a simulated XRP Ledger, an engine with XRP set up for the
// receiver's wallet, and the funder's key to make escrows by hand.
type xrpEnv struct {
	t        *testing.T
	l        *xrpltest.Ledger
	e        *Engine
	x        *altcoin.XRPL
	funder   altcoin.Key
	recv     altcoin.Key
	fAddr    string
	rAddr    string
	now      time.Time
	s        *Swap
	secret   [32]byte
	funderSq uint32
}

func newXRPEnv(t *testing.T) *xrpEnv {
	t.Helper()
	l := xrpltest.New()
	srv := httptest.NewServer(l.Handler())
	t.Cleanup(srv.Close)
	env := &xrpEnv{t: t, l: l, x: &altcoin.XRPL{Servers: []string{srv.URL + "/"}},
		funder: altcoin.KeyFromBytes(bytes.Repeat([]byte{21}, 32)), recv: altcoin.KeyFromBytes(bytes.Repeat([]byte{22}, 32)),
		now: time.Unix(1_800_000_000, 0)}
	l.Now = func() time.Time { return env.now }
	env.fAddr, env.rAddr = altcoin.XRP.Test.PKHAddress(env.funder.PKH()), altcoin.XRP.Test.PKHAddress(env.recv.PKH())
	rk := env.recv
	e, err := Open(t.TempDir(), newFakeV("xrp"), []*Alt{{Chain: altcoin.XRP, Net: altcoin.XRP.Test, XRPL: env.x,
		Key: func() (altcoin.Key, error) { return rk, nil }}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.Now = func() time.Time { return env.now }
	env.e = e
	env.secret[0] = 42
	h := sha256.Sum256(env.secret[:])
	// the maker funds XRP (DirSellDoge); our engine is the taker, the receiver
	env.s = &Swap{ID: "0123456789abcdef", Role: "taker", Coin: "XRP", Dir: DirSellDoge, Vyrn: 5 * vy, Doge: 20 * altcoin.Coin,
		Hash: hex.EncodeToString(h[:]), T0: env.now.Unix(), ILife: int64(Default.InitLife / time.Second), RLife: int64(Default.RespLife / time.Second),
		MakerD: env.fAddr, TakerD: env.rAddr, State: "wait_init"}
	e.st.Swaps = append(e.st.Swaps, env.s)
	l.Fund(env.fAddr, 1000_000_000)
	env.funderSq = 1
	l.Close()
	return env
}

// submit signs tx with k (filling sequence and fee) and closes a ledger.
func (v *xrpEnv) submit(k altcoin.Key, tx *altcoin.XRPTx, seq *uint32) string {
	v.t.Helper()
	tx.Sequence, tx.Fee = *seq, 12
	if tx.Type == altcoin.XRPEscrowFinish {
		tx.Fee = altcoin.EscrowFinishFee(10)
	}
	tx.Sign(k)
	if res, _ := v.l.Submit(hex.EncodeToString(tx.Blob())); res != "tesSUCCESS" {
		v.t.Fatalf("submit: %s", res)
	}
	*seq++
	v.now = v.now.Add(4 * time.Second)
	v.l.Close()
	return tx.ID()
}

func (v *xrpEnv) escrow(dst altcoin.Key, drops int64, cond []byte, cancelAfter, finishAfter uint32, tag *uint32) string {
	d := dst.PKH()
	return v.submit(v.funder, &altcoin.XRPTx{Type: altcoin.XRPEscrowCreate, Amount: drops, Condition: cond, CancelAfter: cancelAfter,
		FinishAfter: finishAfter, Destination: &d, DestTag: tag}, &v.funderSq)
}

func TestXRPFindChecksTheEscrow(t *testing.T) {
	v := newXRPEnv(t)
	v.l.Fund(v.rAddr, 5_000_000)
	v.l.Close()
	good := altcoin.PreimageCondition(v.s.hash())
	cancel := rippleTime(v.s.initExpiry())
	other := altcoin.KeyFromBytes(bytes.Repeat([]byte{23}, 32))
	v.l.Fund(altcoin.XRP.Test.PKHAddress(other.PKH()), 5_000_000)
	v.l.Close()
	tag := uint32(7)
	// none of these is the swap's escrow
	v.escrow(other, 20_000_000, good, cancel, 0, nil)                       // wrong receiver
	v.escrow(v.recv, 19_999_999, good, cancel, 0, nil)                      // too little
	v.escrow(v.recv, 20_000_000, PreimageConditionOf(t, 1), cancel, 0, nil) // other hash
	v.escrow(v.recv, 20_000_000, good, cancel-1, 0, nil)                    // ends too early
	v.escrow(v.recv, 20_000_000, good, cancel, cancel-100, nil)             // cannot be finished at once
	v.escrow(v.recv, 20_000_000, good, cancel, 0, &tag)                     // needs a destination tag
	if _, ok, err := v.e.xrpFind(v.s); err != nil || ok {
		t.Fatalf("a wrong escrow was accepted (%v)", err)
	}
	id := v.escrow(v.recv, 20_000_000, good, cancel, 0, nil)
	u, ok, err := v.e.xrpFind(v.s)
	if err != nil || !ok || u.Value != 20*altcoin.Coin {
		t.Fatalf("the swap's escrow was not found: %v", err)
	}
	owner, seq, lg, err := xrpEscrowRefLedger(u.TxID + ":0")
	if err != nil || owner != v.fAddr || seq != v.funderSq-1 || lg == 0 {
		t.Fatalf("escrow ref %q: %v", u.TxID, err)
	}
	if v.l.Result(id) != "tesSUCCESS" {
		t.Fatal("escrow not applied")
	}
}

func PreimageConditionOf(t *testing.T, b byte) []byte {
	var s [32]byte
	s[0] = b
	return altcoin.PreimageCondition(sha256.Sum256(s[:]))
}

// The claim that reveals the secret is found however many transactions the
// escrow's owner makes afterwards (the old code read only the latest 200).
func TestXRPSecretFoundOnBusyAccount(t *testing.T) {
	v := newXRPEnv(t)
	v.l.Fund(v.rAddr, 5_000_000)
	v.l.Close()
	v.escrow(v.recv, 20_000_000, altcoin.PreimageCondition(v.s.hash()), rippleTime(v.s.initExpiry()), 0, nil)
	u, ok, _ := v.e.xrpFind(v.s)
	if !ok {
		t.Fatal("no escrow")
	}
	v.s.OtherFund = u.TxID + ":0"
	_, seq, _, _ := xrpEscrowRefLedger(v.s.OtherFund)
	// someone (here a third account) finishes it with the secret: anyone may
	third := altcoin.KeyFromBytes(bytes.Repeat([]byte{24}, 32))
	v.l.Fund(altcoin.XRP.Test.PKHAddress(third.PKH()), 5_000_000)
	v.l.Close()
	ow := v.funder.PKH()
	tseq := uint32(1)
	fin := v.submit(third, &altcoin.XRPTx{Type: altcoin.XRPEscrowFinish, Owner: &ow, OfferSequence: &seq,
		Condition: altcoin.PreimageCondition(v.s.hash()), Fulfillment: altcoin.PreimageFulfillment(v.secret)}, &tseq)
	if v.l.Result(fin) != "tesSUCCESS" {
		t.Fatalf("finish: %s", v.l.Result(fin))
	}
	// then the owner makes 450 more transactions
	d := third.PKH()
	for i := 0; i < 450; i++ {
		v.submit(v.funder, &altcoin.XRPTx{Type: altcoin.XRPPayment, Amount: 1, Destination: &d}, &v.funderSq)
	}
	sec, id, found, err := v.e.xrpSecret(v.s)
	if err != nil || !found || sec != v.secret || id != fin {
		t.Fatalf("secret not found after 450 later transactions: %v %v", found, err)
	}
}

// A receiver with exactly the account reserve cannot pay the claim fee:
// the wallet says so at offer/accept time and before claiming.
func TestXRPReceiverNeedsTheClaimFee(t *testing.T) {
	v := newXRPEnv(t)
	a := v.e.alts["XRP"]
	if err := v.e.xrpCanReceive(a); err == nil || !strings.Contains(err.Error(), "activated") {
		t.Fatalf("unfunded receiver: %v", err)
	}
	v.l.Fund(v.rAddr, 1_000_000) // exactly the reserve
	v.l.Close()
	if err := v.e.xrpCanReceive(a); err == nil || !strings.Contains(err.Error(), "fee for claiming") {
		t.Fatalf("receiver at the bare reserve: %v", err)
	}
	// the claim itself refuses too, instead of sending a transaction that fails
	v.escrow(v.recv, 20_000_000, altcoin.PreimageCondition(v.s.hash()), rippleTime(v.s.initExpiry()), 0, nil)
	u, _, _ := v.e.xrpFind(v.s)
	v.s.OtherFund, v.s.OtherValue = u.TxID+":0", u.Value
	if err := v.e.xrpSpendTx(v.s, true, v.secret); err == nil || !strings.Contains(err.Error(), "network fee") {
		t.Fatalf("claim without fee money: %v", err)
	}
	v.l.Fund(v.rAddr, 20_000)
	v.l.Close()
	if err := v.e.xrpCanReceive(a); err != nil {
		t.Fatalf("receiver with room for the fee: %v", err)
	}
	if err := v.e.xrpSpendTx(v.s, true, v.secret); err != nil {
		t.Fatal(err)
	}
	v.now = v.now.Add(4 * time.Second)
	v.l.Close()
	if n, err := v.e.xrpConfs(v.s, v.s.SpendTx); err != nil || n != 1 {
		t.Fatalf("claim not applied: %d %v", n, err)
	}
	if v.l.Balance(v.rAddr) < 21_000_000 {
		t.Fatal("receiver did not get the XRP")
	}
}

// Claims only before the escrow's deadline, refunds only after it.
func TestXRPDeadlines(t *testing.T) {
	v := newXRPEnv(t)
	v.l.Fund(v.rAddr, 5_000_000)
	v.l.Close()
	v.escrow(v.recv, 20_000_000, altcoin.PreimageCondition(v.s.hash()), rippleTime(v.s.initExpiry()), 0, nil)
	u, _, _ := v.e.xrpFind(v.s)
	v.s.OtherFund, v.s.OtherValue = u.TxID+":0", u.Value
	if err := v.e.xrpSpendTx(v.s, false, [32]byte{}); err == nil || !strings.Contains(err.Error(), "refunded after") {
		t.Fatalf("early refund: %v", err)
	}
	v.now = time.Unix(v.s.initExpiry()+60, 0)
	v.l.Close()
	if err := v.e.xrpSpendTx(v.s, true, v.secret); err == nil || !strings.Contains(err.Error(), "deadline has passed") {
		t.Fatalf("late claim: %v", err)
	}
}

// A transaction the ledger records as failed (tec) is not counted as done,
// and the wallet waits before signing again instead of paying fees in a loop.
func TestXRPFailedResultBacksOff(t *testing.T) {
	v := newXRPEnv(t)
	v.l.Fund(v.rAddr, 5_000_000)
	v.l.Close()
	v.escrow(v.recv, 20_000_000, altcoin.PreimageCondition(v.s.hash()), rippleTime(v.s.initExpiry()), 0, nil)
	u, _, _ := v.e.xrpFind(v.s)
	v.s.OtherFund, v.s.OtherValue = u.TxID+":0", u.Value
	_, seq, _, _ := xrpEscrowRefLedger(v.s.OtherFund)
	// our claim goes in, but someone else's finish lands first in the same ledger
	third := altcoin.KeyFromBytes(bytes.Repeat([]byte{25}, 32))
	v.l.Fund(altcoin.XRP.Test.PKHAddress(third.PKH()), 5_000_000)
	v.l.Close()
	ow := v.funder.PKH()
	tx := &altcoin.XRPTx{Type: altcoin.XRPEscrowFinish, Sequence: 1, Fee: altcoin.EscrowFinishFee(10), Owner: &ow, OfferSequence: &seq,
		Condition: altcoin.PreimageCondition(v.s.hash()), Fulfillment: altcoin.PreimageFulfillment(v.secret)}
	tx.Sign(third)
	v.l.Submit(hex.EncodeToString(tx.Blob()))
	if err := v.e.xrpSpendTx(v.s, true, v.secret); err != nil {
		t.Fatal(err)
	}
	v.now = v.now.Add(4 * time.Second)
	v.l.Close()
	if r := v.l.Result(v.s.SpendTx); r != "tecNO_TARGET" {
		t.Fatalf("expected our claim to fail, got %q", r)
	}
	if _, err := v.e.xrpConfs(v.s, v.s.SpendTx); !altcoin.IsNotFound(err) {
		t.Fatalf("a failed claim counted: %v", err)
	}
	first := v.s.SpendTx
	if err := v.e.xrpRespend(v.s); err == nil || !strings.Contains(err.Error(), "tecNO_TARGET") {
		t.Fatalf("expected a wait after the failure: %v", err)
	}
	if v.s.SpendTx != first {
		t.Fatal("signed again at once")
	}
	if v.s.XFail != "tecNO_TARGET" {
		t.Fatalf("failure not recorded: %q", v.s.XFail)
	}
}

func TestXRPFeeCaps(t *testing.T) {
	if f := altcoin.EscrowFinishFee(10); f != 360 {
		t.Fatalf("normal finish fee %d", f)
	}
	if f := altcoin.EscrowFinishFee(altcoin.MaxXRPFee); f != altcoin.MaxXRPFinishFee || f > 1_000_000 {
		t.Fatalf("finish fee at the highest base fee: %d", f)
	}
}
