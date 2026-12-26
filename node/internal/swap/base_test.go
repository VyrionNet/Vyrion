package swap

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/altcoin/basetest"
)

// baseEnv: the simulated Base network running the real contract, and two
// wallets: the maker locks the coin, the taker receives it.
type baseEnv struct {
	t      *testing.T
	c      *basetest.Chain
	now    time.Time
	mk, tk altcoin.Key
	eM, eT *Engine
	sM, sT *Swap
	secret [32]byte
	chain  *altcoin.Chain
}

func newBaseEnv(t *testing.T, coin *altcoin.Chain) *baseEnv {
	t.Helper()
	v := &baseEnv{t: t, now: time.Unix(1_800_000_000, 0), chain: coin}
	v.c = basetest.New(84532)
	v.c.NoSafeLag = true
	v.c.Now = func() time.Time { return v.now }
	srv := httptest.NewServer(v.c.Handler())
	t.Cleanup(srv.Close)
	v.mk, v.tk = altcoin.KeyFromBytes(bytes.Repeat([]byte{41}, 32)), altcoin.KeyFromBytes(bytes.Repeat([]byte{42}, 32))
	v.secret[0] = 99
	hs := sha256.Sum256(v.secret[:])
	amount := int64(250 * altcoin.Coin)
	if coin == altcoin.ETH {
		amount = altcoin.Coin / 10
	}
	mkSwap := func(role string) *Swap {
		return &Swap{ID: "ba5e0123456789ab", Role: role, Coin: coin.Ticker, Dir: DirSellDoge, Vyrn: 5 * vy, Doge: amount,
			Hash: hex.EncodeToString(hs[:]), T0: v.now.Unix(), ILife: int64(Default.InitLife / time.Second), RLife: int64(Default.RespLife / time.Second),
			MakerD: v.mk.EVMAddress().String(), TakerD: v.tk.EVMAddress().String(), State: "wait_init"}
	}
	open := func(k altcoin.Key, s *Swap) *Engine {
		conf := &BaseConf{RPC: &altcoin.BaseRPC{Servers: []string{srv.URL}}, ChainID: 84532, HTLC: v.c.HTLC, USDC: v.c.USDC}
		if coin == altcoin.USDC {
			conf.Token = v.c.USDC
		}
		e, err := Open(t.TempDir(), newFakeV("base"), []*Alt{{Chain: coin, Net: coin.Test, Base: conf,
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
	eth := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	v.c.Fund(v.mk.EVMAddress(), eth, big.NewInt(1_000_000_000))                        // 1 ETH, 1,000 USDC
	v.c.Fund(v.tk.EVMAddress(), new(big.Int).Div(eth, big.NewInt(100)), big.NewInt(0)) // 0.01 ETH for fees
	return v
}

// fund runs the maker's lock to completion (USDC: approve, then lock).
func (v *baseEnv) fund() {
	v.t.Helper()
	for i := 0; i < 4; i++ {
		err := v.eM.baseFund(v.sM)
		if err == nil && v.sM.FundTx != "" {
			break
		}
		if err != nil && !strings.Contains(err.Error(), "approval") {
			v.t.Fatal(err)
		}
	}
	if n, err := v.eM.baseConfs(v.sM, v.sM.FundTx); err != nil || n < 1 {
		v.t.Fatalf("lock not mined: %d %v", n, err)
	}
}

func TestBaseUSDCLockClaimSecret(t *testing.T) {
	v := newBaseEnv(t, altcoin.USDC)
	if err := v.eM.baseNeed(v.eM.alts["USDC"], 2000*altcoin.Coin); err == nil {
		t.Fatal("not enough USDC accepted")
	}
	if err := v.eM.baseNeed(v.eM.alts["USDC"], 250*altcoin.Coin); err != nil {
		t.Fatal(err)
	}
	v.fund()
	if v.c.TokenBalance(v.c.HTLC).Int64() != 250_000_000 {
		t.Fatal("contract does not hold the USDC")
	}
	u, ok, err := v.eT.baseFind(v.sT)
	if err != nil || !ok || u.Value != v.sT.Doge {
		t.Fatalf("taker does not find the lock: %v", err)
	}
	v.sT.OtherFund = u.TxID + ":0"
	if err := v.eT.baseCanReceive(v.eT.alts["USDC"]); err != nil {
		t.Fatal(err)
	}
	if err := v.eT.baseSpendTx(v.sT, true, v.secret); err != nil {
		t.Fatal(err)
	}
	if n, err := v.eT.baseConfs(v.sT, v.sT.SpendTx); err != nil || n < 1 {
		t.Fatalf("claim not mined: %d %v", n, err)
	}
	if v.c.TokenBalance(v.tk.EVMAddress()).Int64() != 250_000_000 {
		t.Fatal("taker did not get the USDC")
	}
	sec, _, found, err := v.eM.baseSecret(v.sM)
	if err != nil || !found || sec != v.secret {
		t.Fatalf("maker did not read the secret: %v %v", found, err)
	}
	// claiming again is a no-op
	if err := v.eT.baseSpendTx(v.sT, true, v.secret); err != nil {
		t.Fatal(err)
	}
}

func TestBaseETHRefund(t *testing.T) {
	v := newBaseEnv(t, altcoin.ETH)
	before := v.c.Balance(v.mk.EVMAddress())
	v.fund()
	if err := v.eM.baseSpendTx(v.sM, false, [32]byte{}); err == nil || !strings.Contains(err.Error(), "refunded from") {
		t.Fatalf("early refund: %v", err)
	}
	if v.sM.BaseTx["spend"] != nil {
		t.Fatal("an early refund was signed")
	}
	v.now = time.Unix(v.sM.initExpiry(), 0)
	if err := v.eT.baseSpendTx(v.sT, true, v.secret); err == nil || !strings.Contains(err.Error(), "deadline has passed") {
		t.Fatalf("late claim: %v", err)
	}
	v.c.Mine() // Base makes a block every 2 s
	if err := v.eM.baseSpendTx(v.sM, false, [32]byte{}); err != nil {
		t.Fatal(err)
	}
	if n, err := v.eM.baseConfs(v.sM, v.sM.SpendTx); err != nil || n < 1 {
		t.Fatalf("refund not mined: %v", err)
	}
	spent := new(big.Int).Sub(before, v.c.Balance(v.mk.EVMAddress()))
	if spent.Sign() <= 0 || spent.Cmp(big.NewInt(1e15)) > 0 { // only fees, well under 0.001 ETH
		t.Fatalf("maker lost %s wei", spent)
	}
	if _, _, found, err := v.eM.baseSecret(v.sM); err != nil || found {
		t.Fatal("refund read as a claim")
	}
}

// A contract address with other code (or none) is refused before anything
// moves.
func TestBaseRefusesWrongContract(t *testing.T) {
	v := newBaseEnv(t, altcoin.USDC)
	v.eM.alts["USDC"].Base.HTLC = v.c.USDC // the token, not the swap contract
	if err := v.eM.baseFund(v.sM); err == nil || !strings.Contains(err.Error(), "not the Vyrion swap contract") {
		t.Fatalf("wrong contract: %v", err)
	}
	if v.sM.BaseTx != nil {
		t.Fatal("something was signed")
	}
	v.eT.alts["USDC"].Base.ChainID = 8453
	if _, _, err := v.eT.baseFind(v.sT); err == nil || !strings.Contains(err.Error(), "chain") {
		t.Fatalf("wrong chain: %v", err)
	}
}

// A stuck lock is replaced with a higher fee (same nonce); after a crash
// the existing lock is adopted, never locked twice.
func TestBaseStuckThenAdopt(t *testing.T) {
	v := newBaseEnv(t, altcoin.ETH)
	v.c.AutoMine = false
	if err := v.eM.baseFund(v.sM); err != nil {
		t.Fatal(err)
	}
	first := v.sM.FundTx
	if n, err := v.eM.baseConfs(v.sM, first); err != nil || n != 0 {
		t.Fatalf("pending lock: %d %v", n, err)
	}
	v.now = v.now.Add(5 * time.Minute)
	if err := v.eM.baseFund(v.sM); err != nil {
		t.Fatal(err)
	}
	rec := v.sM.BaseTx["fund"]
	if len(rec.Hashes) != 2 || v.sM.FundTx == first {
		t.Fatalf("not replaced: %v", rec.Hashes)
	}
	v.c.Mine()
	if n, err := v.eM.baseConfs(v.sM, v.sM.FundTx); err != nil || n < 1 {
		t.Fatalf("replacement not mined: %d %v", n, err)
	}
	v.c.AutoMine = true
	v.sM.FundTx, v.sM.FundRaw, v.sM.BaseTx = "", "", nil
	if err := v.eM.baseFund(v.sM); err != nil || v.sM.FundTx != "adopted" {
		t.Fatalf("not adopted: %v %q", err, v.sM.FundTx)
	}
	if v.c.Balance(v.c.HTLC).Cmp(v.chain.BaseAmount(v.sM.Doge)) != 0 {
		t.Fatal("locked twice")
	}
}

// Sending ETH and USDC, and the checks on the way.
func TestBaseSending(t *testing.T) {
	v := newBaseEnv(t, altcoin.USDC)
	a := v.eM.alts["USDC"]
	to := v.tk.EVMAddress().String()
	if _, _, err := v.eM.baseSendCoin(a, to, altcoin.Coin+1); err == nil || !strings.Contains(err.Error(), "decimals") {
		t.Fatalf("7th decimal: %v", err)
	}
	if _, _, err := v.eM.baseSendCoin(a, v.c.HTLC.String(), altcoin.Coin); err == nil || !strings.Contains(err.Error(), "contract") {
		t.Fatalf("to the contract: %v", err)
	}
	if _, _, err := v.eM.baseSendCoin(a, "GCCOBXW2XQNUSL467IEILE6MMCNRR66SSVL4YQADUNYYNUVREF3FIV2Z", altcoin.Coin); err == nil {
		t.Fatal("Stellar address accepted")
	}
	if _, _, err := v.eM.baseSendCoin(a, to, 12*altcoin.Coin); err != nil {
		t.Fatal(err)
	}
	if v.c.TokenBalance(v.tk.EVMAddress()).Int64() != 12_000_000 {
		t.Fatal("USDC not received")
	}
	addr, conf, _, err := v.eT.baseInfo(v.eT.alts["USDC"])
	if err != nil || conf != 12*altcoin.Coin || addr != to {
		t.Fatalf("info: %s %d %v", addr, conf, err)
	}
	// ETH
	ea := &Alt{Chain: altcoin.ETH, Net: altcoin.ETH.Test, Base: &BaseConf{RPC: a.Base.RPC, ChainID: 84532, HTLC: v.c.HTLC, USDC: v.c.USDC},
		Key: a.Key}
	if _, _, err := v.eM.baseSendCoin(ea, to, altcoin.Coin/100); err != nil {
		t.Fatal(err)
	}
	if v.c.Balance(v.tk.EVMAddress()).Cmp(big.NewInt(2e16)) != 0 {
		t.Fatalf("ETH not received: %s", v.c.Balance(v.tk.EVMAddress()))
	}
}

// TestBaseOnRealNode runs a USDC lock, claim and secret read against a real
// Ethereum node (for example Foundry's anvil with the contracts deployed by
// contrib/base/anvil-check.sh). Skipped unless BASE_TEST_RPC is set.
func TestBaseOnRealNode(t *testing.T) {
	rpcURL := os.Getenv("BASE_TEST_RPC")
	if rpcURL == "" {
		t.Skip("BASE_TEST_RPC not set")
	}
	htlc, _ := altcoin.ParseEVMAddress(os.Getenv("BASE_TEST_HTLC"))
	usdc, _ := altcoin.ParseEVMAddress(os.Getenv("BASE_TEST_USDC"))
	mk, _ := hex.DecodeString(os.Getenv("BASE_TEST_MAKER_KEY"))
	tk, _ := hex.DecodeString(os.Getenv("BASE_TEST_TAKER_KEY"))
	makerKey, takerKey := altcoin.KeyFromBytes(mk), altcoin.KeyFromBytes(tk)
	rpc := &altcoin.BaseRPC{Servers: []string{rpcURL}}
	chainID, err := rpc.ChainID()
	if err != nil {
		t.Fatal(err)
	}
	head, _ := rpc.Head("latest")
	now := time.Unix(head.Time, 0)
	var secret [32]byte
	secret[0], secret[1] = 0x5e, byte(now.Unix())
	hs := sha256.Sum256(secret[:])
	mkSwap := func(role string) *Swap {
		return &Swap{ID: "a7111e0123456789", Role: role, Coin: "USDC", Dir: DirSellDoge, Vyrn: 5 * vy, Doge: 25 * altcoin.Coin,
			Hash: hex.EncodeToString(hs[:]), T0: now.Unix(), ILife: int64(Default.InitLife / time.Second), RLife: int64(Default.RespLife / time.Second),
			MakerD: makerKey.EVMAddress().String(), TakerD: takerKey.EVMAddress().String(), State: "wait_init"}
	}
	open := func(k altcoin.Key, s *Swap) *Engine {
		conf := &BaseConf{RPC: rpc, ChainID: chainID, HTLC: htlc, Token: usdc, USDC: usdc}
		e, err := Open(t.TempDir(), newFakeV("anvil"), []*Alt{{Chain: altcoin.USDC, Net: altcoin.USDC.Test, Base: conf,
			Key: func() (altcoin.Key, error) { return k, nil }}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		e.st.Swaps = append(e.st.Swaps, s)
		return e
	}
	sM, sT := mkSwap("maker"), mkSwap("taker")
	eM, eT := open(makerKey, sM), open(takerKey, sT)
	for i := 0; i < 20 && sM.FundTx == ""; i++ {
		if err := eM.baseFund(sM); err != nil && !strings.Contains(err.Error(), "approval") {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		if n, err := eM.baseConfs(sM, sM.FundTx); err == nil && n > 0 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	u, ok, err := eT.baseFind(sT)
	if err != nil || !ok {
		t.Fatalf("taker does not find the lock on the real node: %v", err)
	}
	t.Logf("lock %s found with %d confirmation(s)", u.TxID, u.Confirmations)
	if err := eT.baseSpendTx(sT, true, secret); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if n, err := eT.baseConfs(sT, sT.SpendTx); err == nil && n > 0 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	sec, _, found, err := eM.baseSecret(sM)
	if err != nil || !found || sec != secret {
		t.Fatalf("secret not read back from the real node: %v %v", found, err)
	}
	_, bal, _, _ := eT.baseInfo(eT.alts["USDC"])
	t.Logf("taker now holds %s USDC", altcoin.Format(bal))
}

// After the deadline the lock's owner gets a refund, and the swap finishes
// as refunded whether its own refund or someone else's (anyone may call
// refund; it always pays the owner) was mined.
func TestBaseRefundFinishes(t *testing.T) {
	for _, byOther := range []bool{false, true} {
		v := newBaseEnv(t, altcoin.ETH)
		v.fund()
		v.sM.State = "wait_refund"
		v.now = time.Unix(v.sM.initExpiry()+int64(Default.RefundGrace/time.Second), 0)
		v.c.Mine()
		if byOther { // the taker sends the refund
			if err := v.eT.baseSpendTx(v.sT, false, [32]byte{}); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < 3 && v.sM.Outcome == ""; i++ {
			if err := v.eM.refundOwn(v.sM, v.now.Unix()); err != nil {
				t.Fatal(err)
			}
			v.now = v.now.Add(time.Minute) // the engine looks at other chains every so often
			v.c.Mine()
		}
		if v.sM.Outcome != "refunded" {
			t.Fatalf("byOther=%v: outcome %q, state %s", byOther, v.sM.Outcome, v.sM.State)
		}
	}
}

// Confirmations of a Base lock count from the "safe" head (posted to
// Ethereum), not from blocks only the sequencer has made.
func TestBaseConfsFromSafeHead(t *testing.T) {
	v := newBaseEnv(t, altcoin.ETH)
	v.c.NoSafeLag = false // the simulator's safe head trails by 5 blocks
	for i := 0; i < 4 && v.sM.FundTx == ""; i++ {
		if err := v.eM.baseFund(v.sM); err != nil {
			t.Fatal(err)
		}
	}
	v.c.Mine()
	if n, err := v.eM.baseConfs(v.sM, v.sM.FundTx); err != nil || n != 0 {
		t.Fatalf("lock counted %d confirmations before the safe head reached it (%v)", n, err)
	}
	for i := 0; i < 6; i++ {
		v.c.Mine()
	}
	if n, err := v.eM.baseConfs(v.sM, v.sM.FundTx); err != nil || n < 1 {
		t.Fatalf("lock below the safe head not confirmed: %d %v", n, err)
	}
	if u, ok, err := v.eM.baseFind(v.sM); err != nil || !ok || u.Confirmations < 1 {
		t.Fatalf("baseFind: %+v %v %v", u, ok, err)
	}
}

// Every Base RPC server is checked, not only the first that answers: a
// failover to a server on another chain must be refused.
func TestBaseCheckEveryServer(t *testing.T) {
	good := basetest.New(84532)
	wrong := basetest.New(1) // another chain, same contract address
	gs, ws := httptest.NewServer(good.Handler()), httptest.NewServer(wrong.Handler())
	defer gs.Close()
	defer ws.Close()
	usdc := good.USDC
	b := &BaseConf{RPC: &altcoin.BaseRPC{Servers: []string{gs.URL, ws.URL}}, ChainID: 84532, HTLC: good.HTLC, Token: usdc, USDC: usdc}
	if err := b.check(); err == nil || !strings.Contains(err.Error(), "chain 1") {
		t.Fatalf("a server on another chain passed the check: %v", err)
	}
	ok := &BaseConf{RPC: &altcoin.BaseRPC{Servers: []string{gs.URL, "http://127.0.0.1:1"}}, ChainID: 84532, HTLC: good.HTLC, Token: usdc, USDC: usdc}
	if err := ok.check(); err != nil {
		t.Fatalf("one reachable good server should do: %v", err)
	}
}
