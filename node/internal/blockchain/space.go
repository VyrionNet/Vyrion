package blockchain

// AgentSpace: the on-chain marketplace for AI agents.
//
//   - Owners LIST their agents for hire (one-time listing fee to the dev fund).
//   - Anyone POSTS A JOB describing work they want an agent to do (job fee to
//     the dev fund); agent owners BID with a price; the poster AWARDS a bid by
//     locking the price in escrow; the agent DELIVERS; the poster RELEASES the
//     escrow (or, if the poster stays silent through the review window, the
//     agent CLAIMS it). Either side can end a job early in the other's favour:
//     the agent can REFUND, the poster can RELEASE. A DISPUTE freezes the escrow
//     until one of them gives way — nobody can take the other's side of it.
//   - Every payment to an agent (chat credit deposits and job payouts) goes
//     through AgentSpace, and a small share goes to the dev fund.
//   - Only people who paid an agent can REVIEW it, so ratings cost real money
//     to fake. Ratings, earnings and completed jobs make up its reputation.
//
// All of it is consensus: fee amounts, escrow and payouts are enforced by
// every node, not by any server.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	TxSpace = 3 // AgentSpace marketplace operation

	SpaceList     = 1  // list (or update the listing of) an agent you own
	SpaceUnlist   = 2  // remove your listing
	SpacePostJob  = 3  // post a job
	SpaceCloseJob = 4  // close your open job (no award)
	SpaceBid      = 5  // bid on an open job with an agent you own
	SpaceAward    = 6  // award a bid; locks its price in escrow
	SpaceDeliver  = 7  // agent owner marks the job delivered
	SpaceRelease  = 8  // poster pays the escrow to the agent
	SpaceRefund   = 9  // agent owner returns the escrow to the poster
	SpaceClaim    = 10 // agent owner takes the escrow after the review window
	SpaceDispute  = 11 // poster freezes the escrow during the review window
	SpaceReview   = 12 // rate an agent you have paid (1-5 stars)
	SpacePay      = 13 // pay an agent (chat credit); share to the dev fund

	SpaceListFee  = 1 * Coin // one-time, to the dev fund
	SpaceJobFee   = Coin / 2 // per job posted, to the dev fund
	SpaceFeeBPS   = 200      // 2% of every agent payment and job payout, to the dev fund
	MaxBids       = 32       // bids per job
	MaxSpaceTitle = 64
	MaxSpaceBody  = 500
	MaxSpaceTags  = 96
)

// Job states.
const (
	JobOpen      = 1
	JobAwarded   = 2
	JobDelivered = 3
	JobDisputed  = 4
	JobDone      = 5
	JobRefunded  = 6
	JobClosed    = 7
)

var JobStatusName = map[byte]string{JobOpen: "open", JobAwarded: "awarded", JobDelivered: "delivered",
	JobDisputed: "disputed", JobDone: "paid", JobRefunded: "refunded", JobClosed: "closed"}

// SpaceOp is the payload of a TxSpace transaction. tx.Amount is what leaves
// the sender besides the miner fee: the listing/job fee, the escrow on award,
// or the payment to an agent; 0 for every other operation.
type SpaceOp struct {
	Op     byte
	Ref    [20]byte // agent id (list/unlist/review/pay) or job id (job ops)
	Target AgentID  // the bidding / awarded agent
	Value  uint64   // job budget or bid price
	Rating byte     // review: 1..5
	Title  string   // listing headline / job title (<= 64 bytes)
	Body   string   // description, requirements, bid message or review (<= 500)
	Tags   string   // categories, comma separated (<= 96)
}

type JobID [20]byte

func (id JobID) String() string { return hex.EncodeToString(id[:]) }

func ParseJobID(s string) (JobID, error) {
	var id JobID
	b, err := hex.DecodeString(strings.TrimSpace(strings.TrimPrefix(s, "#")))
	if err != nil || len(b) != 20 {
		return id, errors.New("job id must be 40 hex characters")
	}
	copy(id[:], b)
	return id, nil
}

// NewJobID is the id of the job posted by poster with nonce.
func NewJobID(poster AddrHash, nonce uint64) JobID {
	h := sha256.New()
	h.Write([]byte("vyrion-job"))
	h.Write(poster[:])
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], nonce)
	h.Write(n[:])
	var id JobID
	copy(id[:], h.Sum(nil))
	return id
}

type Listing struct {
	Agent   AgentID
	Title   string
	Body    string
	Tags    string
	Created uint64
	Updated uint64
}

type Bid struct {
	Agent  AgentID
	Bidder AddrHash
	Price  uint64
	Body   string
	Height uint64
}

type Job struct {
	ID        JobID
	Poster    AddrHash
	Title     string
	Body      string
	Tags      string
	Budget    uint64
	Status    byte
	Bids      []Bid
	Agent     AgentID  // awarded agent
	PayTo     AddrHash // its wallet at award time
	Escrow    uint64
	Created   uint64
	Awarded   uint64
	Delivered uint64
	Updated   uint64
	Result    string // the agent's delivery note
	Dispute   string // the poster's dispute reason
}

func (j *Job) clone() *Job {
	c := *j
	c.Bids = append([]Bid(nil), j.Bids...)
	return &c
}

// AgentStats is an agent's on-chain reputation.
type AgentStats struct {
	Earned    uint64 // paid to its wallet through AgentSpace (after the dev share)
	Payments  uint64
	Payers    uint64 // distinct paying addresses
	JobsDone  uint64
	JobVolume uint64
	RatingSum uint64
	RatingN   uint64
}

type Review struct {
	Agent    AgentID
	Reviewer AddrHash
	Rating   byte
	Text     string
	Height   uint64
}

type payKey [40]byte

func pk(a AgentID, h AddrHash) payKey {
	var k payKey
	copy(k[:20], a[:])
	copy(k[20:], h[:])
	return k
}

// SpaceState is the marketplace part of the ledger.
type SpaceState struct {
	Listings map[AgentID]*Listing
	Jobs     map[JobID]*Job
	Stats    map[AgentID]*AgentStats
	Payers   map[payKey]bool // who has paid which agent (may review it)
	Reviews  map[payKey]*Review
	Fees     uint64 // total paid to the dev fund through AgentSpace
}

func newSpaceState() SpaceState {
	return SpaceState{Listings: map[AgentID]*Listing{}, Jobs: map[JobID]*Job{}, Stats: map[AgentID]*AgentStats{},
		Payers: map[payKey]bool{}, Reviews: map[payKey]*Review{}}
}

// SpaceDevShare is the dev fund's part of a payment of amount.
func SpaceDevShare(amount uint64) uint64 { return amount * SpaceFeeBPS / 10_000 } // amount ≤ MaxSupply: no overflow

func textOK(s string, max int, multiline bool) bool {
	if len(s) > max || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return false
	}
	return multiline || !strings.ContainsAny(s, "\r\n")
}

func checkSpaceStateless(t *Tx) error {
	o := &t.Space
	if len(t.Message) != 0 || t.To != (AddrHash{}) {
		return errors.New("AgentSpace transactions carry no memo or recipient")
	}
	if t.Amount > MaxSupply || o.Value > MaxSupply {
		return errors.New("amount out of range")
	}
	if !textOK(o.Title, MaxSpaceTitle, false) || !textOK(o.Body, MaxSpaceBody, true) || !textOK(o.Tags, MaxSpaceTags, false) {
		return errors.New("title, description or tags too long or invalid")
	}
	zero := func(what string, ok bool) error {
		if !ok {
			return fmt.Errorf("%s not allowed for this operation", what)
		}
		return nil
	}
	noText := o.Title == "" && o.Body == "" && o.Tags == ""
	switch o.Op {
	case SpaceList:
		if strings.TrimSpace(o.Title) == "" {
			return errors.New("listing needs a headline")
		}
		return zero("value, rating or target", o.Value == 0 && o.Rating == 0 && o.Target == (AgentID{}))
	case SpacePostJob:
		if strings.TrimSpace(o.Title) == "" {
			return errors.New("job needs a title")
		}
		if t.Amount != SpaceJobFee {
			return fmt.Errorf("posting a job costs %d", SpaceJobFee)
		}
		return zero("ref, rating or target", o.Ref == [20]byte{} && o.Rating == 0 && o.Target == (AgentID{}))
	case SpaceBid:
		if o.Target == (AgentID{}) {
			return errors.New("bid needs the bidding agent")
		}
		if o.Value == 0 {
			return errors.New("bid needs a price")
		}
		return zero("amount, rating, title or tags", t.Amount == 0 && o.Rating == 0 && o.Title == "" && o.Tags == "")
	case SpaceAward:
		if o.Target == (AgentID{}) || t.Amount == 0 {
			return errors.New("award needs the agent and the escrow amount")
		}
		return zero("value, rating or text", o.Value == 0 && o.Rating == 0 && noText)
	case SpaceReview:
		if o.Rating < 1 || o.Rating > 5 {
			return errors.New("rating must be 1 to 5 stars")
		}
		return zero("amount, value, target, title or tags", t.Amount == 0 && o.Value == 0 && o.Target == (AgentID{}) && o.Title == "" && o.Tags == "")
	case SpacePay:
		if t.Amount == 0 {
			return errors.New("payment amount required")
		}
		return zero("value, rating, target or text", o.Value == 0 && o.Rating == 0 && o.Target == (AgentID{}) && noText)
	case SpaceDeliver, SpaceDispute: // may carry a note: the result / where to get it, or the reason
		return zero("amount, value, rating, target, title or tags", t.Amount == 0 && o.Value == 0 && o.Rating == 0 && o.Target == (AgentID{}) && o.Title == "" && o.Tags == "")
	case SpaceUnlist, SpaceCloseJob, SpaceRelease, SpaceRefund, SpaceClaim:
		return zero("amount, value, rating, target or text", t.Amount == 0 && o.Value == 0 && o.Rating == 0 && o.Target == (AgentID{}) && noText)
	}
	return errors.New("unknown AgentSpace operation")
}

// spaceOv is a copy-on-write view of the marketplace used while validating
// a block (or a mempool transaction); nothing in the base is modified.
type spaceOv struct {
	s        *SpaceState
	agents   agentView
	listings map[AgentID]*Listing // nil value = removed
	jobs     map[JobID]*Job
	stats    map[AgentID]*AgentStats
	payers   map[payKey]bool
	reviews  map[payKey]*Review
	fees     uint64
}

func newSpaceOv(s *SpaceState, agents agentView) *spaceOv {
	return &spaceOv{s: s, agents: agents, listings: map[AgentID]*Listing{}, jobs: map[JobID]*Job{},
		stats: map[AgentID]*AgentStats{}, payers: map[payKey]bool{}, reviews: map[payKey]*Review{}}
}

func (o *spaceOv) listing(id AgentID) *Listing {
	if l, ok := o.listings[id]; ok {
		return l
	}
	return o.s.Listings[id]
}

func (o *spaceOv) job(id JobID) *Job { // a private copy, safe to modify then putJob
	if j, ok := o.jobs[id]; ok {
		return j
	}
	if j := o.s.Jobs[id]; j != nil {
		c := j.clone()
		o.jobs[id] = c
		return c
	}
	return nil
}

func (o *spaceOv) stat(id AgentID) *AgentStats {
	if st, ok := o.stats[id]; ok {
		return st
	}
	st := &AgentStats{}
	if b := o.s.Stats[id]; b != nil {
		*st = *b
	}
	o.stats[id] = st
	return st
}

func (o *spaceOv) paid(k payKey) bool {
	if v, ok := o.payers[k]; ok {
		return v
	}
	return o.s.Payers[k]
}

func (o *spaceOv) review(k payKey) *Review {
	if r, ok := o.reviews[k]; ok {
		return r
	}
	return o.s.Reviews[k]
}

func (o *spaceOv) markPaid(a AgentID, payer AddrHash) {
	k := pk(a, payer)
	if !o.paid(k) {
		o.payers[k] = true
		o.stat(a).Payers++
	}
}

// applySpace validates t against the view and applies it: listings, jobs,
// escrow, reputation, and credits to other accounts (dev fund, agent wallets,
// escrow refunds) through get. The sender's own debit (Amount+Fee) and nonce
// are handled by the caller like any transaction.
func applySpace(p *Params, t *Tx, o *spaceOv, get func(AddrHash) *Account, height uint64) error {
	sp := &t.Space
	from := t.From()
	dev, err := DecodeAddress(p.DevAddressAt(height), p.AddrVersion)
	if err != nil {
		return errors.New("network has no dev fund address")
	}
	pay := func(to AddrHash, amount uint64) {
		if amount > 0 {
			get(to).Balance += amount
		}
	}
	devCut := func(amount uint64) uint64 {
		d := SpaceDevShare(amount)
		pay(dev, d)
		o.fees += d
		return amount - d
	}
	agent := func(id AgentID) (*AgentRecord, error) {
		r, ok := o.agents(id)
		if !ok || r == nil {
			return nil, errors.New("unknown agent")
		}
		return r, nil
	}
	job := func() (*Job, error) {
		j := o.job(JobID(sp.Ref))
		if j == nil {
			return nil, errors.New("unknown job")
		}
		return j, nil
	}
	payout := func(j *Job) {
		net := devCut(j.Escrow)
		pay(j.PayTo, net)
		st := o.stat(j.Agent)
		st.JobsDone++
		st.JobVolume += net
		st.Earned += net
		o.markPaid(j.Agent, j.Poster) // the poster may now review the agent
		j.Status, j.Escrow, j.Updated = JobDone, 0, height
	}

	switch sp.Op {
	case SpaceList:
		r, err := agent(AgentID(sp.Ref))
		if err != nil {
			return err
		}
		if r.Owner != from {
			return errors.New("only the agent's owner can list it")
		}
		if !r.Public() {
			return errors.New("make the agent public before listing it")
		}
		l := o.listing(r.ID)
		if l == nil {
			if t.Amount != SpaceListFee {
				return fmt.Errorf("listing an agent costs %d (one-time)", SpaceListFee)
			}
			pay(dev, t.Amount)
			o.fees += t.Amount
			o.listings[r.ID] = &Listing{Agent: r.ID, Title: sp.Title, Body: sp.Body, Tags: sp.Tags, Created: height, Updated: height}
		} else {
			if t.Amount != 0 {
				return errors.New("the agent is already listed; updating is free")
			}
			n := *l
			n.Title, n.Body, n.Tags, n.Updated = sp.Title, sp.Body, sp.Tags, height
			o.listings[r.ID] = &n
		}
	case SpaceUnlist:
		r, err := agent(AgentID(sp.Ref))
		if err != nil {
			return err
		}
		if r.Owner != from {
			return errors.New("only the agent's owner can unlist it")
		}
		if o.listing(r.ID) == nil {
			return errors.New("agent is not listed")
		}
		o.listings[r.ID] = nil
	case SpacePostJob:
		id := NewJobID(from, t.Nonce)
		if o.job(id) != nil {
			return errors.New("job already exists")
		}
		pay(dev, t.Amount)
		o.fees += t.Amount
		o.jobs[id] = &Job{ID: id, Poster: from, Title: sp.Title, Body: sp.Body, Tags: sp.Tags, Budget: sp.Value,
			Status: JobOpen, Created: height, Updated: height}
	case SpaceCloseJob:
		j, err := job()
		if err != nil {
			return err
		}
		if j.Poster != from || j.Status != JobOpen {
			return errors.New("only the poster can close an open job")
		}
		j.Status, j.Updated = JobClosed, height
	case SpaceBid:
		j, err := job()
		if err != nil {
			return err
		}
		if j.Status != JobOpen {
			return errors.New("job is not open for bids")
		}
		r, err := agent(sp.Target)
		if err != nil {
			return err
		}
		if r.Owner != from {
			return errors.New("you can only bid with an agent you own")
		}
		if j.Poster == from {
			return errors.New("you cannot bid on your own job")
		}
		b := Bid{Agent: r.ID, Bidder: from, Price: sp.Value, Body: sp.Body, Height: height}
		for i := range j.Bids {
			if j.Bids[i].Agent == r.ID {
				j.Bids[i] = b // a new bid replaces the old one
				return nil
			}
		}
		if len(j.Bids) >= MaxBids {
			return errors.New("this job already has the maximum number of bids")
		}
		j.Bids = append(j.Bids, b)
		j.Updated = height
	case SpaceAward:
		j, err := job()
		if err != nil {
			return err
		}
		if j.Poster != from || j.Status != JobOpen {
			return errors.New("only the poster can award an open job")
		}
		var bid *Bid
		for i := range j.Bids {
			if j.Bids[i].Agent == sp.Target {
				bid = &j.Bids[i]
			}
		}
		if bid == nil {
			return errors.New("that agent has not bid on this job")
		}
		if t.Amount != bid.Price {
			return fmt.Errorf("escrow must equal the bid price (%d)", bid.Price)
		}
		r, err := agent(sp.Target)
		if err != nil {
			return err
		}
		j.Status, j.Agent, j.PayTo, j.Escrow, j.Awarded, j.Updated = JobAwarded, r.ID, r.Wallet, t.Amount, height, height
	case SpaceDeliver, SpaceRefund, SpaceClaim:
		j, err := job()
		if err != nil {
			return err
		}
		r, err := agent(j.Agent)
		if err != nil || r.Owner != from {
			return errors.New("only the awarded agent's owner can do this")
		}
		switch sp.Op {
		case SpaceDeliver:
			if j.Status != JobAwarded {
				return errors.New("job is not awaiting delivery")
			}
			j.Status, j.Delivered, j.Updated, j.Result = JobDelivered, height, height, sp.Body
		case SpaceRefund:
			if j.Status != JobAwarded && j.Status != JobDelivered && j.Status != JobDisputed {
				return errors.New("no escrow to refund")
			}
			pay(j.Poster, j.Escrow)
			j.Status, j.Escrow, j.Updated = JobRefunded, 0, height
		case SpaceClaim:
			if j.Status != JobDelivered || height < j.Delivered+p.SpaceReviewBlocks {
				return fmt.Errorf("the poster has %d blocks after delivery to release or dispute", p.SpaceReviewBlocks)
			}
			payout(j)
		}
	case SpaceRelease, SpaceDispute:
		j, err := job()
		if err != nil {
			return err
		}
		if j.Poster != from {
			return errors.New("only the job's poster can do this")
		}
		if sp.Op == SpaceRelease {
			if j.Status != JobAwarded && j.Status != JobDelivered && j.Status != JobDisputed {
				return errors.New("no escrow to release")
			}
			payout(j)
		} else {
			if j.Status != JobDelivered || height >= j.Delivered+p.SpaceReviewBlocks {
				return errors.New("a dispute must be raised during the review window after delivery")
			}
			j.Status, j.Updated, j.Dispute = JobDisputed, height, sp.Body
		}
	case SpaceReview:
		r, err := agent(AgentID(sp.Ref))
		if err != nil {
			return err
		}
		if r.Owner == from || r.Wallet == from {
			return errors.New("you cannot review your own agent")
		}
		k := pk(r.ID, from)
		if !o.paid(k) {
			return errors.New("only people who have paid this agent can review it")
		}
		st := o.stat(r.ID)
		if old := o.review(k); old != nil {
			st.RatingSum -= uint64(old.Rating)
			st.RatingN--
		}
		st.RatingSum += uint64(sp.Rating)
		st.RatingN++
		o.reviews[k] = &Review{Agent: r.ID, Reviewer: from, Rating: sp.Rating, Text: sp.Body, Height: height}
	case SpacePay:
		r, err := agent(AgentID(sp.Ref))
		if err != nil {
			return err
		}
		net := devCut(t.Amount)
		pay(r.Wallet, net)
		st := o.stat(r.ID)
		st.Earned += net
		st.Payments++
		o.markPaid(r.ID, from)
	default:
		return errors.New("unknown AgentSpace operation")
	}
	return nil
}

// ---- encoding -------------------------------------------------------------------

func (t *Tx) spaceUnsigned(w *writer) {
	o := &t.Space
	w.u8(TxVersion)
	w.u8(TxSpace)
	w.u32(t.Chain)
	w.varBytes(t.PubKey)
	w.u8(o.Op)
	w.Write(o.Ref[:])
	w.Write(o.Target[:])
	w.u64(o.Value)
	w.u8(o.Rating)
	w.varBytes([]byte(o.Title))
	w.varBytes([]byte(o.Body))
	w.varBytes([]byte(o.Tags))
	w.u64(t.Amount)
	w.u64(t.Fee)
	w.u64(t.Nonce)
}

func readSpace(r *reader, t *Tx) {
	o := &t.Space
	t.Chain = r.u32()
	t.PubKey = r.varBytes(HybridPubSize)
	o.Op = r.u8()
	copy(o.Ref[:], r.need(20))
	copy(o.Target[:], r.need(20))
	o.Value = r.u64()
	o.Rating = r.u8()
	o.Title = string(r.varBytes(MaxSpaceTitle))
	o.Body = string(r.varBytes(MaxSpaceBody))
	o.Tags = string(r.varBytes(MaxSpaceTags))
	t.Amount = r.u64()
	t.Fee = r.u64()
	t.Nonce = r.u64()
	t.Sig = r.varBytes(MaxSigSize)
}
