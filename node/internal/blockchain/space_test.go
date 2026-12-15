package blockchain

import (
	"reflect"
	"strings"
	"testing"
)

func spaceTx(k Key, nonce uint64, amount uint64, op SpaceOp) *Tx {
	t := &Tx{Kind: TxSpace, Chain: Regtest.Magic, Amount: amount, Fee: testFee, Nonce: nonce, Space: op}
	t.Sign(k)
	return t
}

func devHash(t *testing.T) AddrHash {
	h, err := DecodeAddress(Regtest.DevAddress, Regtest.AddrVersion)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// nonces tracks each key's next nonce for the test.
type nonces map[AddrHash]uint64

func (n nonces) next(k Key) uint64 { a := HashPub(k.Public); v := n[a]; n[a]++; return v }

func TestAgentSpaceMarketplace(t *testing.T) {
	f := newFixture(t, "")
	carol := KeyFromPhrase("carol")
	carolA := HashPub(carol.Public)
	f.mine(t, aliceA, 3)
	f.mine(t, bobA, 3)
	f.mine(t, carolA, 3)
	f.mine(t, HashPub(KeyFromPhrase("miner").Public), CoinbaseMaturity+1)
	n := nonces{}
	add := func(tx *Tx) {
		t.Helper()
		if err := f.mp.Add(tx); err != nil {
			t.Fatalf("tx refused: %v", err)
		}
	}
	refuse := func(tx *Tx, want string) {
		t.Helper()
		err := f.mp.Add(tx)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want error containing %q, got %v", want, err)
		}
		n[tx.From()]-- // nonce not used
	}
	mine := func() { t.Helper(); f.mine(t, HashPub(KeyFromPhrase("miner").Public), 1) }
	dev := devHash(t)

	// Alice registers an agent.
	wallet := HashPub(KeyFromPhrase("ava wallet").Public)
	add(agentTx(alice, n.next(alice), createOp("Ava", wallet), AgentCreateFee))
	mine()
	ava := NewAgentID(aliceA, 0)

	// Listing costs exactly the listing fee, paid to the dev fund; updates are free.
	refuse(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceList, Ref: ava, Title: "Market analyst"}), "costs")
	refuse(spaceTx(bob, n.next(bob), SpaceListFee, SpaceOp{Op: SpaceList, Ref: ava, Title: "stolen"}), "owner")
	devBefore := f.c.Account(dev).Balance
	add(spaceTx(alice, n.next(alice), SpaceListFee, SpaceOp{Op: SpaceList, Ref: ava, Title: "Market analyst", Body: "Daily crypto market briefs.", Tags: "markets,research"}))
	mine()
	if l, ok := f.c.Listing(ava); !ok || l.Title != "Market analyst" {
		t.Fatalf("listing %+v", l)
	}
	if got := f.c.Account(dev).Balance - devBefore; got < SpaceListFee {
		t.Fatalf("dev fund got %d from the listing", got)
	}
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceList, Ref: ava, Title: "Market analyst v2", Tags: "markets"}))
	mine()
	if l, _ := f.c.Listing(ava); l.Title != "Market analyst v2" {
		t.Fatal("free listing update failed")
	}

	// Bob posts two jobs (fee to the dev fund each).
	refuse(spaceTx(bob, n.next(bob), 0, SpaceOp{Op: SpacePostJob, Title: "free job?"}), "costs")
	job1N := n.next(bob)
	add(spaceTx(bob, job1N, SpaceJobFee, SpaceOp{Op: SpacePostJob, Title: "Weekly DeFi report", Body: "Summarise the week.", Tags: "research", Value: 3 * Coin}))
	job2N := n.next(bob)
	add(spaceTx(bob, job2N, SpaceJobFee, SpaceOp{Op: SpacePostJob, Title: "Translate a paper", Value: Coin}))
	mine()
	job1, job2 := NewJobID(bobA, job1N), NewJobID(bobA, job2N)
	if j, ok := f.c.Job(job1); !ok || j.Status != JobOpen || j.Budget != 3*Coin {
		t.Fatalf("job %+v", j)
	}

	// Alice bids with Ava; Bob can't bid on his own job; Carol can't bid with Ava.
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceBid, Ref: job1, Target: ava, Value: 2 * Coin, Body: "Done in a day."}))
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceBid, Ref: job2, Target: ava, Value: Coin}))
	refuse(spaceTx(carol, n.next(carol), 0, SpaceOp{Op: SpaceBid, Ref: job1, Target: ava, Value: Coin}), "agent you own")
	mine()
	if j, _ := f.c.Job(job1); len(j.Bids) != 1 || j.Bids[0].Price != 2*Coin {
		t.Fatalf("bids %+v", j.Bids)
	}

	// Award locks exactly the bid price in escrow.
	refuse(spaceTx(bob, n.next(bob), Coin, SpaceOp{Op: SpaceAward, Ref: job1, Target: ava}), "escrow must equal")
	bobBefore := f.c.Account(bobA).Available()
	add(spaceTx(bob, n.next(bob), 2*Coin, SpaceOp{Op: SpaceAward, Ref: job1, Target: ava}))
	add(spaceTx(bob, n.next(bob), Coin, SpaceOp{Op: SpaceAward, Ref: job2, Target: ava}))
	mine()
	if got := bobBefore - f.c.Account(bobA).Available(); got != 3*Coin+2*testFee {
		t.Fatalf("bob paid %d into escrow", got)
	}
	if j, _ := f.c.Job(job1); j.Status != JobAwarded || j.Escrow != 2*Coin || j.PayTo != wallet {
		t.Fatalf("awarded %+v", j)
	}

	// Job 1: delivered; the agent can't claim before the review window ends, then can.
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceDeliver, Ref: job1}))
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceDeliver, Ref: job2}))
	mine()
	refuse(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceClaim, Ref: job1}), "blocks after delivery")
	// Job 2: Bob disputes; then the agent can't claim even later; Bob finally releases.
	add(spaceTx(bob, n.next(bob), 0, SpaceOp{Op: SpaceDispute, Ref: job2}))
	for i := 0; i < int(Regtest.SpaceReviewBlocks); i++ {
		mine()
	}
	walletBefore, devBefore := f.c.Account(wallet).Balance, f.c.Account(dev).Balance
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceClaim, Ref: job1}))
	refuse(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceClaim, Ref: job2}), "blocks after delivery")
	add(spaceTx(bob, n.next(bob), 0, SpaceOp{Op: SpaceRelease, Ref: job2}))
	mine()
	paid := uint64(3 * Coin)
	if got := f.c.Account(wallet).Balance - walletBefore; got != paid-SpaceDevShare(2*Coin)-SpaceDevShare(Coin) {
		t.Fatalf("agent wallet got %d", got)
	}
	if got := f.c.Account(dev).Balance - devBefore; got < SpaceDevShare(2*Coin)+SpaceDevShare(Coin) {
		t.Fatalf("dev fund got %d from job payouts", got)
	}
	st := f.c.AgentStats(ava)
	if st.JobsDone != 2 || st.Earned != paid-SpaceDevShare(2*Coin)-SpaceDevShare(Coin) {
		t.Fatalf("stats %+v", st)
	}

	// Reviews: only payers, not the owner; a new review replaces the old one.
	refuse(spaceTx(carol, n.next(carol), 0, SpaceOp{Op: SpaceReview, Ref: ava, Rating: 5}), "only people who have paid")
	refuse(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceReview, Ref: ava, Rating: 5}), "own agent")
	add(spaceTx(bob, n.next(bob), 0, SpaceOp{Op: SpaceReview, Ref: ava, Rating: 3, Body: "OK"}))
	mine()
	add(spaceTx(bob, n.next(bob), 0, SpaceOp{Op: SpaceReview, Ref: ava, Rating: 5, Body: "Great on second look"}))
	// Carol pays Ava for chat credit: 2% to the dev fund; then she may review.
	walletBefore, devBefore = f.c.Account(wallet).Balance, f.c.Account(dev).Balance
	add(spaceTx(carol, n.next(carol), Coin, SpaceOp{Op: SpacePay, Ref: ava}))
	mine()
	if got := f.c.Account(wallet).Balance - walletBefore; got != Coin-SpaceDevShare(Coin) {
		t.Fatalf("pay: agent got %d", got)
	}
	if SpaceDevShare(Coin) != Coin/50 {
		t.Fatalf("dev share of 1 VYRN = %d, want 2%%", SpaceDevShare(Coin))
	}
	add(spaceTx(carol, n.next(carol), 0, SpaceOp{Op: SpaceReview, Ref: ava, Rating: 4}))
	mine()
	st = f.c.AgentStats(ava)
	if st.RatingN != 2 || st.RatingSum != 9 || st.Payers != 2 || st.Payments != 1 {
		t.Fatalf("reputation %+v", st)
	}
	if len(f.c.Reviews(ava)) != 2 {
		t.Fatal("reviews")
	}
	// Refund path and close: a third job is refunded by the agent; a fourth closed.
	j3N := n.next(bob)
	add(spaceTx(bob, j3N, SpaceJobFee, SpaceOp{Op: SpacePostJob, Title: "Third"}))
	j4N := n.next(bob)
	add(spaceTx(bob, j4N, SpaceJobFee, SpaceOp{Op: SpacePostJob, Title: "Fourth"}))
	mine()
	j3, j4 := NewJobID(bobA, j3N), NewJobID(bobA, j4N)
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceBid, Ref: j3, Target: ava, Value: Coin}))
	add(spaceTx(bob, n.next(bob), 0, SpaceOp{Op: SpaceCloseJob, Ref: j4}))
	mine()
	add(spaceTx(bob, n.next(bob), Coin, SpaceOp{Op: SpaceAward, Ref: j3, Target: ava}))
	mine()
	bobBefore = f.c.Account(bobA).Available()
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceRefund, Ref: j3}))
	mine()
	if got := f.c.Account(bobA).Available() - bobBefore; got != Coin {
		t.Fatalf("refund returned %d", got)
	}
	if j, _ := f.c.Job(j4); j.Status != JobClosed {
		t.Fatal("close")
	}
	// Unlist.
	add(spaceTx(alice, n.next(alice), 0, SpaceOp{Op: SpaceUnlist, Ref: ava}))
	mine()
	if _, ok := f.c.Listing(ava); ok {
		t.Fatal("still listed")
	}
	// Supply is conserved: escrow and fees only move coins.
	info := f.c.Info()
	var sum uint64
	f.c.mu.RLock()
	for _, a := range f.c.state.Accounts {
		sum += a.Balance
	}
	for _, j := range f.c.state.Space.Jobs {
		sum += j.Escrow
	}
	f.c.mu.RUnlock()
	if sum != info.Minted {
		t.Fatalf("accounts+escrow %d != minted %d", sum, info.Minted)
	}
}

// Two parties acting on the same job in one block: the template keeps one.
func TestAgentSpaceTemplateDropsConflicts(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, 3)
	f.mine(t, bobA, CoinbaseMaturity+2)
	wallet := HashPub(KeyFromPhrase("w2").Public)
	f.mp.Add(agentTx(alice, 0, createOp("Ava", wallet), AgentCreateFee))
	f.mp.Add(spaceTx(bob, 0, SpaceJobFee, SpaceOp{Op: SpacePostJob, Title: "Job"}))
	f.mine(t, bobA, 1)
	ava, job := NewAgentID(aliceA, 0), NewJobID(bobA, 0)
	f.mp.Add(spaceTx(alice, 1, 0, SpaceOp{Op: SpaceBid, Ref: job, Target: ava, Value: Coin}))
	f.mine(t, bobA, 1)
	f.mp.Add(spaceTx(bob, 1, Coin, SpaceOp{Op: SpaceAward, Ref: job, Target: ava}))
	f.mine(t, bobA, 1)
	// Both are valid against the tip, but not together.
	if err := f.mp.Add(spaceTx(bob, 2, 0, SpaceOp{Op: SpaceRelease, Ref: job})); err != nil {
		t.Fatal(err)
	}
	if err := f.mp.Add(spaceTx(alice, 2, 0, SpaceOp{Op: SpaceRefund, Ref: job})); err != nil {
		t.Fatal(err)
	}
	blk := f.mine(t, bobA, 1)[0]
	if len(blk.Txs) != 2 {
		t.Fatalf("block should carry one of the two, has %d txs", len(blk.Txs)-1)
	}
}

func TestAgentSpaceReorgUndoMatchesRebuild(t *testing.T) {
	a := newFixture(t, "")
	b := newFixture(t, "")
	shared := a.mine(t, aliceA, 3)
	shared = append(shared, a.mine(t, bobA, CoinbaseMaturity+2)...)
	wallet := HashPub(KeyFromPhrase("w3").Public)
	a.mp.Add(agentTx(alice, 0, createOp("Ava", wallet), AgentCreateFee))
	a.mp.Add(spaceTx(bob, 0, SpaceJobFee, SpaceOp{Op: SpacePostJob, Title: "Job"}))
	shared = append(shared, a.mine(t, bobA, 1)...)
	ava, job := NewAgentID(aliceA, 0), NewJobID(bobA, 0)
	a.mp.Add(spaceTx(alice, 1, SpaceListFee, SpaceOp{Op: SpaceList, Ref: ava, Title: "Ava"}))
	a.mp.Add(spaceTx(alice, 2, 0, SpaceOp{Op: SpaceBid, Ref: job, Target: ava, Value: Coin}))
	shared = append(shared, a.mine(t, bobA, 1)...)
	b.now = a.now
	for _, blk := range shared {
		if _, err := b.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	// Fork A: award, pay, review. Fork B (longer): different activity.
	a.mp.Add(spaceTx(bob, 1, Coin, SpaceOp{Op: SpaceAward, Ref: job, Target: ava}))
	a.mp.Add(spaceTx(bob, 2, Coin, SpaceOp{Op: SpacePay, Ref: ava}))
	a.mine(t, aliceA, 1)
	a.mp.Add(spaceTx(bob, 3, 0, SpaceOp{Op: SpaceReview, Ref: ava, Rating: 5}))
	a.mp.Add(spaceTx(alice, 3, 0, SpaceOp{Op: SpaceUnlist, Ref: ava}))
	a.mine(t, aliceA, 1)
	b.mp.Add(spaceTx(bob, 1, 0, SpaceOp{Op: SpaceCloseJob, Ref: job}))
	for _, blk := range b.mine(t, bobA, 4) {
		if _, err := a.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if a.c.Tip().Hash != b.c.Tip().Hash {
		t.Fatal("no reorg")
	}
	a.c.mu.RLock()
	got := a.c.state.Space
	gotAccts := stateAccts(a.c.state)
	a.c.mu.RUnlock()
	a.c.mu.Lock()
	if _, err := a.c.rebuild(a.c.best); err != nil {
		t.Fatal(err)
	}
	want := a.c.state.Space
	wantAccts := stateAccts(a.c.state)
	a.c.mu.Unlock()
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotAccts, wantAccts) {
		t.Fatalf("AgentSpace state after undo differs from a rebuild\n%+v\nvs\n%+v", got, want)
	}
	if j, _ := a.c.Job(job); j.Status != JobClosed {
		t.Fatalf("job should follow fork B: %+v", j)
	}
	if _, ok := a.c.Listing(ava); !ok {
		t.Fatal("listing unlisted on the orphaned fork must be back")
	}
}

func stateAccts(s *State) map[AddrHash]Account {
	out := map[AddrHash]Account{}
	for k, v := range s.Accounts {
		out[k] = *v
	}
	return out
}

func TestSpaceTxEncodingRoundTrip(t *testing.T) {
	tx := spaceTx(alice, 7, 123, SpaceOp{Op: SpaceBid, Ref: [20]byte{1}, Target: AgentID{2}, Value: 99, Body: "multi\nline", Title: "", Tags: ""})
	got, err := DecodeTx(tx.Bytes())
	if err != nil || !reflect.DeepEqual(got.Space, tx.Space) || got.ID() != tx.ID() || !got.VerifySig() {
		t.Fatalf("round trip %+v %v", got, err)
	}
	if TxSize(&Tx{Kind: TxSpace, Space: tx.Space}) != len(tx.Bytes()) {
		t.Fatal("TxSize")
	}
	bad := spaceTx(alice, 1, 0, SpaceOp{Op: SpaceList, Ref: [20]byte{1}, Title: "line\nbreak"})
	if CheckTxStateless(Regtest, bad) == nil {
		t.Fatal("newline in title accepted")
	}
}
