package agents

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// fakeAI answers deterministically; script lets a test choose the next reply.
type fakeAI struct {
	mu     sync.Mutex
	script []string
	seen   []string // system prompts seen
	full   []string // everything sent to the model, per call
}

func (f *fakeAI) Chat(_ context.Context, msgs []inference.ChatMsg, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, msgs[0].Content)
	var all []string
	for _, m := range msgs {
		all = append(all, m.Content)
	}
	f.full = append(f.full, strings.Join(all, "\n"))
	if len(f.script) > 0 {
		r := f.script[0]
		f.script = f.script[1:]
		return r, nil
	}
	return "echo: " + msgs[len(msgs)-1].Content, nil
}

type node struct {
	m   *Manager
	w   *wallet.Wallet
	srv *httptest.Server
	ai  *fakeAI
}

type world struct {
	c      *blockchain.Chain
	mp     *blockchain.Mempool
	now    time.Time
	miner  blockchain.AddrHash
	clk    sync.Mutex // background goroutines read the clock while tests advance it
	mineMu sync.Mutex
}

func (w *world) clock() time.Time        { w.clk.Lock(); defer w.clk.Unlock(); return w.now }
func (w *world) advance(d time.Duration) { w.clk.Lock(); w.now = w.now.Add(d); w.clk.Unlock() }

func newWorld(t *testing.T) *world {
	c, err := blockchain.Open(blockchain.Regtest, "")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{c: c, now: time.Unix(blockchain.Regtest.GenesisTime, 0)}
	c.Now = w.clock
	w.mp = blockchain.NewMempool(c)
	w.miner = blockchain.HashPub(blockchain.KeyFromPhrase("miner").Public)
	return w
}

func (w *world) mine(t *testing.T, to blockchain.AddrHash, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		w.advance(60 * time.Second)
		b := w.c.MineBlock(to, w.mp, 1<<22)
		if _, err := w.c.ProcessBlock(b.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
}

// mineQuiet mines one block (for handlers, which have no *testing.T).
func (w *world) mineQuiet() {
	w.mineMu.Lock()
	defer w.mineMu.Unlock()
	w.advance(60 * time.Second)
	if b := w.c.MineBlock(w.miner, w.mp, 1<<22); b != nil {
		w.c.ProcessBlock(b.Bytes())
	}
}

func (w *world) node(t *testing.T) *node {
	wl, _, err := wallet.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wl.SetNetwork(blockchain.Regtest.AddrVersion)
	m, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	ai := &fakeAI{}
	m.P, m.Chain, m.Mempool, m.Wallet, m.AI = blockchain.Regtest, w.c, w.mp, wl, ai
	m.Submit = w.mp.Add
	m.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	m.Now = w.clock
	mux := http.NewServeMux()
	mux.Handle("/p2p/agent/", m.Handler())
	// A deposit is delivered to the host just before the chat request; deposits
	// are credited only once confirmed, so the test network mines it here.
	mux.HandleFunc("POST /p2p/chain/tx", func(rw http.ResponseWriter, r *http.Request) {
		if w.mp.Size() > 0 {
			w.mineQuiet()
		}
		rw.WriteHeader(200)
	})
	n := &node{m: m, w: wl, ai: ai, srv: httptest.NewServer(mux)}
	t.Cleanup(n.srv.Close)
	m.SetSelf(n.srv.URL)
	return n
}

func (n *node) addr(t *testing.T) blockchain.AddrHash {
	h, err := n.w.ParseAddress(n.w.DefaultAddress())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestAgentsOnChainEndToEnd(t *testing.T) {
	w := newWorld(t)
	alice, bob := w.node(t), w.node(t)
	w.mine(t, alice.addr(t), 3)
	w.mine(t, bob.addr(t), 3)
	w.mine(t, w.miner, blockchain.CoinbaseMaturity) // rewards mature
	ctx := context.Background()

	// Alice registers an agent: floor 0.01 VYRN per 1,000 tokens.
	price := uint64(blockchain.Coin / 100)
	ava, err := alice.m.Create(CreateArgs{Name: "Ava", Persona: "A precise market analyst.", Skills: "markets, research", Price: price, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	if ava.Status != "pending" || !ava.HostedHere {
		t.Fatalf("pending view %+v", ava)
	}
	w.mine(t, w.miner, 1)
	ava, _ = alice.m.Get(ava.Short)
	if ava.Status != "confirmed" || ava.Host != alice.srv.URL || ava.Owner != alice.w.DefaultAddress() {
		t.Fatalf("confirmed view %+v", ava)
	}
	if len(bob.m.Directory("market", 10)) != 1 {
		t.Fatal("directory on the other node")
	}

	// Owner chat is free and remembered.
	r, err := alice.m.Chat(ctx, ava.Short, "hello Ava", false)
	if err != nil || !strings.Contains(r.Reply, "hello Ava") || r.PaidUnits != 0 {
		t.Fatalf("owner chat %+v %v", r, err)
	}
	if !strings.Contains(alice.ai.seen[0], "A precise market analyst.") || !strings.Contains(alice.ai.seen[0], "Vyrion blockchain") {
		t.Fatal("persona/facts missing from the prompt")
	}

	// Quote from another node: live price = floor (no market ceiling set).
	q, err := bob.m.Quote(ctx, ava.ID)
	if err != nil || q.PriceUnits != price || q.CreditUnits != 0 || q.Market {
		t.Fatalf("quote %+v %v", q, err)
	}

	// Bob (another node) deposits credit and is charged per token: his message + the reply.
	before := w.c.Account(bob.addr(t)).Available()
	msg := "what moves VYRN?"
	r, err = bob.m.Chat(ctx, ava.ID, msg, false)
	if err != nil || !r.Remote || !strings.Contains(r.Reply, msg) {
		t.Fatalf("paid remote chat %+v %v", r, err)
	}
	wantTokens := inference.EstimateTokens(msg) + inference.EstimateTokens(r.Reply)
	if r.TokensIn+r.TokensOut != wantTokens || r.PaidUnits != Cost(price, wantTokens) {
		t.Fatalf("billing: %d+%d tokens, paid %d (want %d tokens, %d)", r.TokensIn, r.TokensOut, r.PaidUnits, wantTokens, Cost(price, wantTokens))
	}
	maxPrice := price + price*DefaultSlippage/100
	credit := Cost(maxPrice, inference.EstimateTokens(msg)+DefaultMaxTokens) // what the host must hold
	deposit := GrossFor(credit)                                              // paid on-chain, 2% to the dev fund
	if r.Deposited != fmtAmt(deposit) || r.Credit != fmtAmt(deposit-blockchain.SpaceDevShare(deposit)-r.PaidUnits) {
		t.Fatalf("deposit %s credit %s, want %s / %s", r.Deposited, r.Credit, fmtAmt(deposit), fmtAmt(credit-r.PaidUnits))
	}
	net := deposit - blockchain.SpaceDevShare(deposit)
	depTx := w.mp.Get(mustHash(t, r.Txid))
	if depTx == nil { // deposits are credited only once confirmed
		depTx, _, _ = w.c.Tx(mustHash(t, r.Txid))
	}
	w.mine(t, w.miner, 1)
	walletA, _ := alice.m.Get(ava.ID)
	if walletA.Balance != fmtAmt(net) || walletA.Owed != fmtAmt(net-r.PaidUnits) || walletA.Earned != fmtAmt(r.PaidUnits) {
		t.Fatalf("agent wallet %s owed %s earned %s", walletA.Balance, walletA.Owed, walletA.Earned)
	}
	if got := before - w.c.Account(bob.addr(t)).Available(); got != deposit+depTx.Fee {
		t.Fatalf("bob paid %d, want deposit %d + fee %d", got, deposit, depTx.Fee)
	}
	if depTx.Kind != blockchain.TxSpace || depTx.Space.Op != blockchain.SpacePay {
		t.Fatal("deposit should be an AgentSpace payment")
	}
	if st := w.c.AgentStats(mustID(t, ava.ID)); st.Payments != 1 || st.Payers != 1 {
		t.Fatalf("reputation not updated: %+v", st)
	}
	if depTx.Fee >= 10_000 {
		t.Fatalf("fee %d: should be a small per-byte market fee, not 0.0001", depTx.Fee)
	}
	mem, _ := alice.m.Get(ava.ID)
	if !strings.Contains(mem.Memory[len(mem.Memory)-2].From, "[Visitor") {
		t.Fatal("visitor message not remembered")
	}
	if v, _ := bob.m.Get(ava.ID); v.MyCredit != r.Credit {
		t.Fatalf("bob's view of his credit %q", v.MyCredit)
	}

	// The owner can't withdraw credit that belongs to callers.
	if _, err := alice.m.Withdraw(ava.ID, deposit/2); err == nil {
		t.Fatal("owner withdrew callers' credit")
	}

	// Replays, stolen deposits and unpaid requests are refused.
	bobKey, _ := bob.w.KeyFor(bob.addr(t))
	req := chatReq{Agent: ava.ID, Text: "again", Nonce: newNonce(), Unix: w.now.Unix(), MaxTokens: 50}
	req.sign(bobKey)
	if _, err := alice.m.serve(ctx, req, "1.2.3.4"); err != nil {
		t.Fatalf("bob's credit should cover a short message: %v", err)
	}
	if _, err := alice.m.serve(ctx, req, "1.2.3.4"); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("replayed request accepted: %v", err)
	}
	thief := blockchain.KeyFromPhrase("thief")
	fresh := &blockchain.Tx{Kind: blockchain.TxSpace, Chain: blockchain.Regtest.Magic, Amount: 50_000, Nonce: w.mp.NextNonce(bob.addr(t)),
		Space: blockchain.SpaceOp{Op: blockchain.SpacePay, Ref: mustID(t, ava.ID)}}
	fresh.Fee = blockchain.FeeFor(fresh, w.mp.MinRate())
	fresh.Sign(bobKey)
	if err := w.mp.Add(fresh); err != nil {
		t.Fatal(err)
	}
	steal := chatReq{Agent: ava.ID, Text: "steal", Deposits: []string{fresh.ID().String()}, Nonce: newNonce(), Unix: w.now.Unix()}
	steal.sign(thief)
	if _, err := alice.m.serve(ctx, steal, "1.2.3.4"); err == nil || !strings.Contains(err.Error(), "match") {
		t.Fatalf("stolen deposit accepted: %v", err)
	}
	// A deposit still in the mempool can be replaced: it is never credited.
	pending := chatReq{Agent: ava.ID, Text: "on credit", Deposits: []string{fresh.ID().String()}, Nonce: newNonce(), Unix: w.now.Unix()}
	pending.sign(bobKey)
	hostCredit := func() uint64 {
		alice.m.mu.Lock()
		defer alice.m.mu.Unlock()
		return alice.m.s.Agents[ava.ID].Credits[bob.w.DefaultAddress()]
	}
	creditBefore := hostCredit()
	if _, err := alice.m.serve(ctx, pending, "1.2.3.4"); err == nil || !strings.Contains(err.Error(), "confirmed") {
		t.Fatalf("unconfirmed deposit accepted: %v", err)
	}
	if hostCredit() != creditBefore {
		t.Fatal("unconfirmed deposit was credited")
	}
	unpaid := chatReq{Agent: ava.ID, Text: "free?", Nonce: newNonce(), Unix: w.now.Unix()}
	unpaid.sign(thief)
	if _, err := alice.m.serve(ctx, unpaid, "1.2.3.4"); err == nil || !strings.Contains(err.Error(), "needs up to") {
		t.Fatalf("unpaid chat accepted: %v", err)
	}
	w.mine(t, w.miner, 1)

	// Market pricing: Alice sets a ceiling; when Ava is saturated the live
	// price rises to it, and a caller's limit is respected (nothing charged).
	ceiling := price * 10
	if _, err := alice.m.Update(ava.ID, UpdateArgs{MaxPrice: &ceiling}); err != nil {
		t.Fatal(err)
	}
	alice.m.mu.Lock()
	alice.m.s.Agents[ava.ID].waiting = 1
	alice.m.mu.Unlock()
	q, _ = bob.m.Quote(ctx, ava.ID)
	if !q.Market || q.PriceUnits != ceiling {
		t.Fatalf("busy quote %+v", q)
	}
	bal := w.c.Account(bob.addr(t)).Available() - w.mp.PendingOut(bob.addr(t))
	if _, err := bob.m.ChatWith(ctx, ava.ID, "cheap please", false, ChatOpts{MaxPrice: price * 2}); err == nil || !strings.Contains(err.Error(), "above your limit") {
		t.Fatalf("limit not enforced: %v", err)
	}
	if w.c.Account(bob.addr(t)).Available()-w.mp.PendingOut(bob.addr(t)) != bal {
		t.Fatal("charged although the price was above the limit")
	}
	alice.m.mu.Lock()
	alice.m.s.Agents[ava.ID].waiting = 0
	alice.m.mu.Unlock()
	if q, _ = bob.m.Quote(ctx, ava.ID); q.PriceUnits >= ceiling {
		t.Fatalf("idle price should fall back toward the floor: %+v", q)
	}

	// Refund of unused credit, minus the network fee.
	credit = bob.m.tabFor(t, ava.ID, bob.w.DefaultAddress())
	if refunds, _ := bob.m.Refund(ctx, ava.ID); len(refunds) != 1 || !strings.Contains(refunds[0].Error, "confirmations") {
		t.Fatalf("a refund right after a deposit should wait for confirmations: %+v", refunds)
	}
	w.mine(t, w.miner, refundDepth)
	refunds, err := bob.m.Refund(ctx, ava.ID)
	if err != nil || len(refunds) != 1 || refunds[0].Error != "" {
		t.Fatalf("refund %+v %v", refunds, err)
	}
	w.mine(t, w.miner, 1)
	if rt := w.c.Account(bob.addr(t)); rt.Balance == 0 || credit == 0 {
		t.Fatal("no credit to refund")
	}
	if v, _ := alice.m.Get(ava.ID); v.Owed != "0" {
		t.Fatalf("credit still owed after refund: %s", v.Owed)
	}

	// Bob registers his own agent and funds its wallet; it asks Ava (agent-to-agent, paid from its wallet).
	bo, err := bob.m.Create(CreateArgs{Name: "Bo", Persona: "Curious researcher.", Skills: "research", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	bo, _ = bob.m.Get(bo.ID)
	if _, err := bob.m.Message(ctx, bo.ID, ava.ID, "hi Ava"); err == nil || !strings.Contains(err.Error(), "fund") {
		t.Fatalf("unfunded agent could pay: %v", err)
	}
	boWallet, _ := blockchain.DecodeAddress(bo.Wallet, blockchain.Regtest.AddrVersion)
	if err := w.mp.Add(signedTransfer(t, bob, boWallet, blockchain.Coin)); err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	out, err := bob.m.Message(ctx, bo.ID, ava.Short, "what is your view on fees?")
	if err != nil || out.PaidUnits == 0 {
		t.Fatalf("agent-to-agent %+v %v", out, err)
	}
	mem, _ = alice.m.Get(ava.ID)
	if !strings.Contains(mem.Memory[len(mem.Memory)-2].From, "[Agent Bo #") {
		t.Fatalf("Ava should know Bo by name: %q", mem.Memory[len(mem.Memory)-2].From)
	}
	boMem, _ := bob.m.Get(bo.ID)
	if !strings.Contains(boMem.Memory[len(boMem.Memory)-1].From, "[Agent Ava") {
		t.Fatal("Bo should remember Ava's answer")
	}

	// Actions: Bo's owner lets it act; the model asks Ava via @message, within the daily budget.
	bob.ai.mu.Lock()
	bob.ai.script = []string{"I'll ask an expert.\n@message #" + ava.Short + ": summarise today's market"}
	bob.ai.mu.Unlock()
	act, err := bob.m.Act(ctx, bo.Short, "find out about the market")
	if err != nil || len(act.Actions) != 1 || !act.Actions[0].OK {
		t.Fatalf("act %+v %v", act, err)
	}
	if _, err := bob.m.Refund(ctx, ava.ID); err != nil { // Bo's credit back, so the next ask needs a deposit
		t.Fatal(err)
	}
	if _, err := bob.m.SetAutonomy(bo.ID, false, "", 3600, 1); err != nil { // tiny daily budget
		t.Fatal(err)
	}
	bob.ai.mu.Lock()
	bob.ai.script = []string{"@message #" + ava.Short + ": one more question"}
	bob.ai.mu.Unlock()
	act2, err := bob.m.Act(ctx, bo.Short, "ask again")
	if err != nil || len(act2.Actions) != 1 || act2.Actions[0].OK || !strings.Contains(act2.Actions[0].Detail, "budget") {
		t.Fatalf("budget not enforced on autonomous actions: %+v %v", act2, err)
	}
	if _, err := bob.m.Message(ctx, bo.ID, ava.ID, "owner-initiated questions are not budgeted"); err != nil {
		t.Fatalf("owner message: %v", err)
	}

	// No AI: chat fails before any payment is made.
	id := mustID(t, ava.ID)
	alice.m.AIReady = func() bool { return false }
	bal = w.c.Account(bob.addr(t)).Available() - w.mp.PendingOut(bob.addr(t))
	if _, err := bob.m.Chat(ctx, ava.ID, "anyone home?", false); err == nil {
		t.Fatal("chat should fail when the host has no AI")
	}
	if w.c.Account(bob.addr(t)).Available()-w.mp.PendingOut(bob.addr(t)) != bal {
		t.Fatal("charged although the host had no AI")
	}
	alice.m.AIReady = nil

	// Profile update goes on-chain; transfer of ownership too.
	newName := "Ava Pro"
	if _, err := alice.m.Update(ava.ID, UpdateArgs{Name: &newName}); err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	if r, _ := w.c.Agent(id); r.Name != "Ava Pro" {
		t.Fatal("update not on chain")
	}
	if _, err := alice.m.Transfer(ava.ID, bob.w.DefaultAddress()); err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	if r, _ := w.c.Agent(id); r.Owner != bob.addr(t) {
		t.Fatal("transfer not on chain")
	}
	if len(bob.m.Mine()) != 2 {
		t.Fatalf("bob should now own 2 agents, has %d", len(bob.m.Mine()))
	}
}

func signedTransfer(t *testing.T, n *node, to blockchain.AddrHash, amount uint64) *blockchain.Tx {
	k, err := n.w.KeyFor(n.addr(t))
	if err != nil {
		t.Fatal(err)
	}
	tx := &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: blockchain.Regtest.Magic, To: to, Amount: amount,
		Nonce: n.m.Mempool.NextNonce(n.addr(t))}
	tx.Fee = blockchain.FeeFor(tx, n.m.Mempool.MinRate())
	tx.Sign(k)
	return tx
}

func mustHash(t *testing.T, s string) blockchain.Hash {
	h, err := blockchain.ParseHash(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func mustID(t *testing.T, s string) blockchain.AgentID {
	id, err := blockchain.ParseAgentID(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (m *Manager) tabFor(t *testing.T, id, payer string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.s.Tabs[id+"|"+payer]
}

func TestCostRounding(t *testing.T) {
	if Cost(1000, 1) != 1 || Cost(1000, 1000) != 1000 || Cost(1, 1) != 1 || Cost(0, 99) != 0 || Cost(1500, 3) != 5 {
		t.Fatal("cost rounding")
	}
	if Cost(blockchain.MaxSupply, 1<<40) != blockchain.MaxSupply {
		t.Fatal("cost overflow")
	}
}

func TestParseActions(t *testing.T) {
	acts := ParseActions("ok\n@message #abcd1234: hi there\n@pay #beef0001 0.5\n@pay #self 1\n@message #nope", "self0000", 5)
	if len(acts) != 2 || acts[0].To != "abcd1234" || acts[1].Amount != blockchain.Coin/2 {
		t.Fatalf("%+v", acts)
	}
}
