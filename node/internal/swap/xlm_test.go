package swap

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/altcoin/xlmtest"
)

const xlm = 10_000_000 // stroops

// xlmEnv: a simulated Stellar network and two wallets (maker funds XLM,
// taker receives it), each with its own engine and copy of the swap.
type xlmEnv struct {
	t            *testing.T
	l            *xlmtest.Ledger
	h            *altcoin.Horizon
	now          time.Time
	mk, tk       altcoin.Key
	mAddr, tAddr string
	eM, eT       *Engine
	sM, sT       *Swap
	secret       [32]byte
}

func newXLMEnv(t *testing.T) *xlmEnv {
	t.Helper()
	v := &xlmEnv{t: t, now: time.Unix(1_800_000_000, 0)}
	v.l = xlmtest.New()
	v.l.Now = func() time.Time { return v.now }
	v.l.Close()
	srv := httptest.NewServer(v.l.Handler())
	t.Cleanup(srv.Close)
	v.h = &altcoin.Horizon{Servers: []string{srv.URL}}
	v.mk, v.tk = altcoin.KeyFromBytes(bytes.Repeat([]byte{31}, 32)), altcoin.KeyFromBytes(bytes.Repeat([]byte{32}, 32))
	v.mAddr, v.tAddr = altcoin.XLMAddress(altcoin.XLMPub(v.mk.Ed25519())), altcoin.XLMAddress(altcoin.XLMPub(v.tk.Ed25519()))
	v.secret[0] = 77
	hs := sha256.Sum256(v.secret[:])
	mkSwap := func(role string) *Swap {
		return &Swap{ID: "abcdef0123456789", Role: role, Coin: "XLM", Dir: DirSellDoge, Vyrn: 5 * vy, Doge: 20 * altcoin.Coin,
			Hash: hex.EncodeToString(hs[:]), T0: v.now.Unix(), ILife: int64(Default.InitLife / time.Second), RLife: int64(Default.RespLife / time.Second),
			MakerD: v.mAddr, TakerD: v.tAddr, State: "wait_init"}
	}
	open := func(k altcoin.Key, s *Swap) *Engine {
		e, err := Open(t.TempDir(), newFakeV("xlm"), []*Alt{{Chain: altcoin.XLM, Net: altcoin.XLM.Test, Horizon: v.h,
			Key: func() (altcoin.Key, error) { return k, nil }}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		e.Now = func() time.Time { return v.now }
		e.st.Swaps = append(e.st.Swaps, s)
		return e
	}
	v.sM, v.sT = mkSwap("maker"), mkSwap("taker")
	v.eM, v.eT = open(v.mk, v.sM), open(v.tk, v.sT)
	v.l.Fund(v.mAddr, 1000*xlm)
	v.l.Fund(v.tAddr, 5*xlm)
	v.close(1)
	return v
}

func (v *xlmEnv) close(n int) {
	for i := 0; i < n; i++ {
		v.now = v.now.Add(5 * time.Second)
		v.l.Close()
	}
}

func (v *xlmEnv) fund() string {
	v.t.Helper()
	if err := v.eM.xlmFund(v.sM); err != nil {
		v.t.Fatal(err)
	}
	if n, err := v.eM.xlmConfs(v.sM, v.sM.FundTx); err != nil || n != 1 {
		v.t.Fatalf("funding not applied: %d %v", n, err)
	}
	u, ok, err := v.eT.xlmFind(v.sT)
	if err != nil || !ok {
		v.t.Fatalf("the taker does not find the escrow: %v", err)
	}
	v.sT.OtherFund, v.sT.OtherValue = u.TxID+":0", u.Value
	return u.TxID
}

// Lock, claim with the secret, read the secret back: the amount reaches the
// taker and the escrow's reserve goes back to the maker.
func TestXLMLockClaimSecret(t *testing.T) {
	v := newXLMEnv(t)
	esc := v.fund()
	if b := v.l.Balance(esc); b != 20*xlm+altcoin.XLMEscrowReserve(v.l.BaseReserve) {
		t.Fatalf("escrow holds %d", b)
	}
	if err := v.eT.xlmSpendTx(v.sT, true, v.secret); err == nil || !strings.Contains(err.Error(), "few minutes old") {
		t.Fatalf("claim of a brand-new escrow: %v", err)
	}
	v.sT.SpendRaw, v.sT.XSpend = "", nil
	v.close(xlmSeqMargin + 2)
	if err := v.eT.xlmSpendTx(v.sT, true, v.secret); err != nil {
		t.Fatal(err)
	}
	if n, err := v.eT.xlmConfs(v.sT, v.sT.SpendTx); err != nil || n != 1 {
		t.Fatalf("claim not applied: %d %v (%s)", n, err, v.l.Result(v.sT.SpendTx))
	}
	if v.l.Exists(esc) {
		t.Fatal("escrow account still there")
	}
	if b := v.l.Balance(v.tAddr); b != 25*xlm-200 {
		t.Fatalf("taker has %d", b)
	}
	if b := v.l.Balance(v.mAddr); b != 1000*xlm-20*xlm-500 {
		t.Fatalf("maker has %d (the reserve should be back)", b)
	}
	sec, id, found, err := v.eM.xlmSecret(v.sM)
	if err != nil || !found || sec != v.secret || id != v.sT.SpendTx {
		t.Fatalf("maker did not read the secret: %v %v", found, err)
	}
}

// After the deadline the funder gets everything back with the
// pre-authorized refund; before it, the refund is not sent.
func TestXLMRefund(t *testing.T) {
	v := newXLMEnv(t)
	esc := v.fund()
	u, ok, err := v.eM.xlmFind(v.sM)
	if err != nil || !ok || u.TxID != esc {
		t.Fatalf("the funder does not find its escrow: %v", err)
	}
	v.sM.OtherFund = u.TxID + ":0"
	if err := v.eM.xlmSpendTx(v.sM, false, [32]byte{}); err == nil || !strings.Contains(err.Error(), "refunded from") {
		t.Fatalf("early refund: %v", err)
	}
	// time has passed but (only possible in tests) few ledgers: a refund
	// that would fail must not be sent, since it would use up the escrow's
	// one pre-authorized transaction
	v.now = time.Unix(v.sM.initExpiry()+10, 0)
	v.l.Close()
	if err := v.eM.xlmSpendTx(v.sM, false, [32]byte{}); err == nil || !strings.Contains(err.Error(), "ledgers") {
		t.Fatalf("refund that cannot apply: %v", err)
	}
	if v.sM.SpendRaw != "" {
		t.Fatal("a refund was signed")
	}
	v.close(xlmSeqMargin + 2)
	if err := v.eM.xlmSpendTx(v.sM, false, [32]byte{}); err != nil {
		t.Fatal(err)
	}
	if n, err := v.eM.xlmConfs(v.sM, v.sM.SpendTx); err != nil || n != 1 {
		t.Fatalf("refund not applied: %v (%s)", err, v.l.Result(v.sM.SpendTx))
	}
	if v.l.Exists(esc) || v.l.Balance(v.mAddr) != 1000*xlm-500-100 {
		t.Fatalf("maker has %d after the refund", v.l.Balance(v.mAddr))
	}
	if _, id, found, err := v.eM.xlmSecret(v.sM); err != nil || found || id != v.sM.SpendTx {
		t.Fatalf("refund not recognised: %v %v", found, err)
	}
	// and the taker can no longer claim
	if err := v.eT.xlmSpendTx(v.sT, true, v.secret); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("claim after the refund: %v", err)
	}
}

// The escrow's design: the secret alone (public once the other side is
// claimed) moves nothing; neither does the receiver's key alone or the
// escrow account's own key.
func TestXLMEscrowNeedsSecretAndReceiver(t *testing.T) {
	v := newXLMEnv(t)
	escAddr := v.fund()
	v.close(xlmSeqMargin + 2)
	esc, _ := altcoin.DecodeXLMAddress(escAddr)
	thief := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	v.l.Fund(altcoin.XLMAddress(altcoin.XLMPub(thief)), 10*xlm)
	v.close(1)
	ek, _ := v.eM.xlmMyEscrowKey(v.sM)
	tk := v.tk.Ed25519()
	try := func(src ed25519.PrivateKey, signers []ed25519.PrivateKey, secret bool) string {
		acc, _ := v.h.Account(altcoin.XLMAddress(altcoin.XLMPub(src)))
		tx := &altcoin.XLMTx{Source: altcoin.XLMPub(src), Fee: 100, Seq: acc.Seq + 1, Ops: []altcoin.XLMOp{
			{Type: altcoin.XLMAccountMerge, Source: &esc, Dest: altcoin.XLMPub(src)}}}
		for _, k := range signers {
			tx.Sign(altcoin.XLMTestPassphrase, k)
		}
		if secret {
			tx.SignHashX(v.secret[:])
		}
		_, code := v.l.Submit(tx.EnvelopeB64())
		return code
	}
	for name, code := range map[string]string{
		"thief with the secret":       try(thief, []ed25519.PrivateKey{thief}, true),
		"receiver without the secret": try(tk, []ed25519.PrivateKey{tk}, false),
		"escrow's own key":            try(thief, []ed25519.PrivateKey{thief, ek}, true),
	} {
		if code == "" {
			t.Fatalf("%s moved the escrow", name)
		}
	}
	if !v.l.Exists(escAddr) {
		t.Fatal("escrow gone")
	}
}

// The receiver accepts only an escrow built exactly for the swap.
func TestXLMFindChecksTheEscrow(t *testing.T) {
	v := newXLMEnv(t)
	fk := v.mk.Ed25519()
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{5}, 32))
	v.l.Fund(altcoin.XLMAddress(altcoin.XLMPub(other)), 10*xlm)
	v.close(1)
	n := byte(40)
	lock := func(mod func(e *altcoin.XLMEscrow), amount int64, extra func(tx *altcoin.XLMTx)) {
		t.Helper()
		n++
		ek := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, 32))
		es, _ := v.eM.xlmEscrow(v.sM, altcoin.XLMPub(ek), int64(v.l.Seq+xlmSeqMargin)<<32)
		if mod != nil {
			mod(es)
		}
		acc, _ := v.h.Account(v.mAddr)
		tx := es.FundTx(altcoin.XLMTestPassphrase, acc.Seq+1, 100, amount, altcoin.XLMEscrowReserve(v.l.BaseReserve), 0)
		tx.Source = altcoin.XLMPub(fk) // the maker pays, whatever the escrow says
		if extra != nil {
			extra(tx)
		}
		tx.Sign(altcoin.XLMTestPassphrase, fk)
		tx.Sign(altcoin.XLMTestPassphrase, ek)
		if _, code := v.l.Submit(tx.EnvelopeB64()); code != "" {
			t.Fatalf("lock %d: %s", n, code)
		}
		v.close(1)
		if u, ok, _ := v.eT.xlmFind(v.sT); ok && n < 47 {
			t.Fatalf("wrong escrow %d accepted: %s", n, u.TxID)
		}
	}
	good := int64(20 * xlm)
	lock(func(e *altcoin.XLMEscrow) { e.Deadline-- }, good, nil)                     // refund too early
	lock(func(e *altcoin.XLMEscrow) { e.Funder = altcoin.XLMPub(other) }, good, nil) // refund to someone else
	lock(nil, good-altcoin.XLMRefundFee-1, nil)                                      // too little: the claim payment would fail
	lock(func(e *altcoin.XLMEscrow) { e.Hash[0] ^= 1 }, good, nil)                   // other hash
	lock(nil, good, func(tx *altcoin.XLMTx) {                                        // a fourth signer
		esc := *tx.Ops[1].Source
		tx.Ops = append(tx.Ops, altcoin.XLMOp{Type: altcoin.XLMSetOptions, Source: &esc,
			Signer: &altcoin.XLMSigner{Type: altcoin.XLMSignerEd25519, Key: altcoin.XLMPub(other), Weight: 1}})
		tx.Fee += 100
	})
	lock(nil, good, func(tx *altcoin.XLMTx) { // thresholds 1
		w := uint32(1)
		tx.Ops[4].Low, tx.Ops[4].Med, tx.Ops[4].High = &w, &w, &w
	})
	if _, ok, err := v.eT.xlmFind(v.sT); err != nil || ok {
		t.Fatalf("a wrong escrow was accepted (%v)", err)
	}
	lock(nil, good, nil)
	if _, ok, err := v.eT.xlmFind(v.sT); err != nil || !ok {
		t.Fatalf("the right escrow was not found: %v", err)
	}
}

// A lock that could not get in before its time ran out is signed again
// (once it is certain the old one can never apply); a crash after locking
// adopts the existing escrow instead of locking twice.
func TestXLMExpiredLockSignedAgain(t *testing.T) {
	v := newXLMEnv(t)
	v.now = v.now.Add(2 * xlmWindow * time.Second) // the network moved on; Horizon still shows the old ledger
	if err := v.eM.xlmFund(v.sM); err == nil || !strings.Contains(err.Error(), "tx_too_late") {
		t.Fatalf("expected the lock to be refused as too late: %v", err)
	}
	first := v.sM.FundTx
	v.l.Close()
	if n, err := v.eM.xlmConfs(v.sM, first); !altcoin.IsNotFound(err) || n != 0 {
		t.Fatalf("an expired lock was not seen as stale: %d %v", n, err)
	}
	if err := v.eM.xlmFund(v.sM); err != nil {
		t.Fatal(err)
	}
	if v.sM.FundTx == first {
		t.Fatal("not signed again")
	}
	v.close(1)
	if n, _ := v.eM.xlmConfs(v.sM, v.sM.FundTx); n != 1 {
		t.Fatal("second lock not applied")
	}
	// crash before the lock was saved: adopt it
	v.sM.FundRaw, v.sM.FundTx = "", ""
	if err := v.eM.xlmFund(v.sM); err != nil || v.sM.FundTx != "adopted" {
		t.Fatalf("existing escrow not adopted: %v %q", err, v.sM.FundTx)
	}
	if b := v.l.Balance(v.mAddr); b != 1000*xlm-20*xlm-altcoin.XLMEscrowReserve(v.l.BaseReserve)-500 {
		t.Fatalf("locked more than once: maker has %d", b)
	}
}

// A claim that the ledger records as failed is not counted, and the wallet
// waits before signing again.
func TestXLMFailedClaimBacksOff(t *testing.T) {
	v := newXLMEnv(t)
	v.fund()
	v.close(xlmSeqMargin + 2)
	v.sT.Doge = 30 * altcoin.Coin // claim more than the escrow holds: the payment fails
	if err := v.eT.xlmSpendTx(v.sT, true, v.secret); err == nil || !strings.Contains(err.Error(), "op_underfunded") {
		t.Fatalf("expected the claim to fail: %v", err)
	}
	if r := v.l.Result(v.sT.SpendTx); r != "failed" {
		t.Fatalf("claim result %q", r)
	}
	if _, err := v.eT.xlmConfs(v.sT, v.sT.SpendTx); !altcoin.IsNotFound(err) {
		t.Fatalf("a failed claim counted: %v", err)
	}
	first := v.sT.SpendTx
	if err := v.eT.xlmRespend(v.sT); err == nil || !strings.Contains(err.Error(), "trying again in") {
		t.Fatalf("expected a wait: %v", err)
	}
	if v.sT.SpendTx != first || v.sT.XFail == "" {
		t.Fatal("signed again at once")
	}
}

func TestXLMReceiverAndSending(t *testing.T) {
	v := newXLMEnv(t)
	a := v.eT.alts["XLM"]
	if err := v.eT.xlmCanReceive(a); err != nil {
		t.Fatal(err)
	}
	newbie := altcoin.KeyFromBytes(bytes.Repeat([]byte{33}, 32))
	na := &Alt{Chain: altcoin.XLM, Net: altcoin.XLM.Test, Horizon: v.h, Key: func() (altcoin.Key, error) { return newbie, nil }}
	if err := v.eT.xlmCanReceive(na); err == nil || !strings.Contains(err.Error(), "activated") {
		t.Fatalf("unactivated receiver: %v", err)
	}
	if _, _, _, err := v.eT.xlmInfo(na); err == nil || !strings.Contains(err.Error(), "not activated") {
		t.Fatalf("info: %v", err)
	}
	ma := v.eM.alts["XLM"]
	to := na.Address(newbie)
	if _, _, err := v.eM.xlmSend(ma, to, altcoin.Coin/2, ""); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("too small a first payment: %v", err)
	}
	if _, _, err := v.eM.xlmSend(ma, to, altcoin.Coin+1, ""); err == nil || !strings.Contains(err.Error(), "decimals") {
		t.Fatalf("8th decimal: %v", err)
	}
	if _, _, err := v.eM.xlmSend(ma, to, 3*altcoin.Coin, "42"); err != nil {
		t.Fatal(err)
	}
	if v.l.Balance(to) != 3*xlm {
		t.Fatal("account not created")
	}
	if _, _, err := v.eM.xlmSend(ma, to, 2*altcoin.Coin, "invoice 7"); err != nil {
		t.Fatal(err)
	}
	_, conf, _, err := v.eT.xlmInfo(na)
	if err != nil || conf != 4*altcoin.Coin { // 5 XLM less the 1 XLM minimum balance
		t.Fatalf("info: %d %v", conf, err)
	}
	if err := v.eM.xlmNeed(ma, 2000*altcoin.Coin); err == nil {
		t.Fatal("not enough XLM accepted")
	}
	if err := v.eM.xlmNeed(ma, 100*altcoin.Coin); err != nil {
		t.Fatal(err)
	}
}
