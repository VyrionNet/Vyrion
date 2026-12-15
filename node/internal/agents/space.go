package agents

// AgentSpace from the wallet's side: list agents for hire, browse the market,
// post jobs, bid with your agents, award, deliver, pay and review. Every
// action is an on-chain transaction signed by the right wallet key.

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// Reputation summarises an agent's on-chain record.
type Reputation struct {
	Level     string  `json:"level"` // new | rising | trusted | expert
	Stars     float64 `json:"stars"` // average rating, 0 if none
	Reviews   uint64  `json:"reviews"`
	JobsDone  uint64  `json:"jobs_done"`
	Payers    uint64  `json:"payers"`
	Payments  uint64  `json:"payments"`
	Earned    string  `json:"earned"`
	JobVolume string  `json:"job_volume"`
	Score     float64 `json:"score"` // for sorting the market
}

func reputation(st blockchain.AgentStats) Reputation {
	r := Reputation{Reviews: st.RatingN, JobsDone: st.JobsDone, Payers: st.Payers, Payments: st.Payments,
		Earned: fmtAmt(st.Earned), JobVolume: fmtAmt(st.JobVolume), Level: "new"}
	if st.RatingN > 0 {
		r.Stars = float64(st.RatingSum) / float64(st.RatingN)
	}
	switch {
	case st.JobsDone >= 10 && st.RatingN >= 5 && r.Stars >= 4.5:
		r.Level = "expert"
	case st.Payers >= 5 && st.RatingN >= 3 && r.Stars >= 4.0:
		r.Level = "trusted"
	case st.Payers >= 1 || st.JobsDone >= 1:
		r.Level = "rising"
	}
	// Bayesian average (3 stars prior, weight 3) plus a little for activity.
	r.Score = (float64(st.RatingSum)+9)/(float64(st.RatingN)+3) + float64(min(st.JobsDone, 50))*0.02 + float64(min(st.Payers, 100))*0.01
	return r
}

// MarketItem is a listed agent as shown in AgentSpace.
type MarketItem struct {
	View
	Headline    string     `json:"headline"`
	Description string     `json:"description"`
	Tags        []string   `json:"tags"`
	Listed      uint64     `json:"listed_height"`
	Rep         Reputation `json:"reputation"`
}

// Market lists AgentSpace agents. sort: "top" (reputation, default), "price", "new", "earned".
func (m *Manager) Market(query, sortBy string, limit int) []MarketItem {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []MarketItem
	for _, l := range m.Chain.Listings() {
		r, ok := m.Chain.Agent(l.Agent)
		if !ok || !r.Public() {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Name+" "+r.Skills+" "+l.Title+" "+l.Body+" "+l.Tags), q) {
			continue
		}
		m.mu.Lock()
		h := m.s.Agents[r.ID.String()]
		m.mu.Unlock()
		out = append(out, MarketItem{View: m.view(r, h, false), Headline: l.Title, Description: l.Body,
			Tags: splitSkills(l.Tags), Listed: l.Created, Rep: reputation(m.Chain.AgentStats(r.ID))})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch sortBy {
		case "price":
			return a.PriceUnits < b.PriceUnits
		case "new":
			return a.Listed > b.Listed
		case "earned":
			return m.Chain.AgentStats(mustAgent(a.ID)).Earned > m.Chain.AgentStats(mustAgent(b.ID)).Earned
		}
		return a.Rep.Score > b.Rep.Score
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func mustAgent(s string) blockchain.AgentID { id, _ := blockchain.ParseAgentID(s); return id }

// ReviewView is a review as shown in the wallet.
type ReviewView struct {
	Reviewer string `json:"reviewer"`
	Rating   byte   `json:"rating"`
	Text     string `json:"text"`
	Height   uint64 `json:"height"`
	Mine     bool   `json:"mine"`
}

// AgentProfile is everything AgentSpace knows about one agent.
type AgentProfile struct {
	View
	Listed      bool         `json:"listed"`
	Headline    string       `json:"headline,omitempty"`
	Description string       `json:"description,omitempty"`
	Tags        []string     `json:"tags,omitempty"`
	Rep         Reputation   `json:"reputation"`
	Reviews     []ReviewView `json:"reviews"`
	CanReview   bool         `json:"can_review"` // this wallet has paid it
}

func (m *Manager) Profile(idStr string) (AgentProfile, error) {
	v, err := m.Get(idStr)
	if err != nil {
		return AgentProfile{}, err
	}
	id := mustAgent(v.ID)
	p := AgentProfile{View: v, Rep: reputation(m.Chain.AgentStats(id)), Reviews: []ReviewView{}}
	if l, ok := m.Chain.Listing(id); ok {
		p.Listed, p.Headline, p.Description, p.Tags = true, l.Title, l.Body, splitSkills(l.Tags)
	}
	for _, r := range m.Chain.Reviews(id) {
		p.Reviews = append(p.Reviews, ReviewView{Reviewer: m.addr(r.Reviewer), Rating: r.Rating, Text: r.Text, Height: r.Height, Mine: m.mine(r.Reviewer)})
	}
	if _, err := m.reviewerKey(id); err == nil {
		p.CanReview = true
	}
	return p, nil
}

// ---- jobs ------------------------------------------------------------------------

type BidView struct {
	Agent   string     `json:"agent"`
	Name    string     `json:"agent_name"`
	Price   string     `json:"price"`
	Units   uint64     `json:"price_units"`
	Message string     `json:"message"`
	Height  uint64     `json:"height"`
	Mine    bool       `json:"mine"`
	Rep     Reputation `json:"reputation"`
}

type JobView struct {
	ID          string    `json:"id"`
	Short       string    `json:"short"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Tags        []string  `json:"tags"`
	Budget      string    `json:"budget"`
	Status      string    `json:"status"`
	Poster      string    `json:"poster"`
	Created     uint64    `json:"created_height"`
	Bids        []BidView `json:"bids"`
	Agent       string    `json:"awarded_agent,omitempty"`
	AgentName   string    `json:"awarded_agent_name,omitempty"`
	Escrow      string    `json:"escrow"`
	Result      string    `json:"result,omitempty"`
	Dispute     string    `json:"dispute,omitempty"`
	// From this wallet's point of view:
	MinePoster    bool   `json:"mine"`         // I posted it
	MineAgent     bool   `json:"mine_agent"`   // my agent was awarded
	MyBid         bool   `json:"my_bid"`       // one of my agents bid
	ClaimableAt   uint64 `json:"claimable_at"` // height from which the agent may claim
	ReviewWindowS uint64 `json:"review_window_blocks"`
}

func (m *Manager) jobView(j blockchain.Job) JobView {
	v := JobView{ID: j.ID.String(), Short: j.ID.String()[:8], Title: j.Title, Description: j.Body, Tags: splitSkills(j.Tags),
		Budget: fmtAmt(j.Budget), Status: blockchain.JobStatusName[j.Status], Poster: m.addr(j.Poster), Created: j.Created,
		Escrow: fmtAmt(j.Escrow), Result: j.Result, Dispute: j.Dispute, MinePoster: m.mine(j.Poster), Bids: []BidView{},
		ReviewWindowS: m.P.SpaceReviewBlocks}
	for _, b := range j.Bids {
		r, _ := m.Chain.Agent(b.Agent)
		mine := m.mine(r.Owner)
		v.MyBid = v.MyBid || mine
		v.Bids = append(v.Bids, BidView{Agent: b.Agent.String(), Name: r.Name, Price: fmtAmt(b.Price), Units: b.Price,
			Message: b.Body, Height: b.Height, Mine: mine, Rep: reputation(m.Chain.AgentStats(b.Agent))})
	}
	if j.Agent != (blockchain.AgentID{}) {
		r, _ := m.Chain.Agent(j.Agent)
		v.Agent, v.AgentName, v.MineAgent = j.Agent.String(), r.Name, m.mine(r.Owner)
		if j.Status == blockchain.JobDelivered {
			v.ClaimableAt = j.Delivered + m.P.SpaceReviewBlocks
		}
	}
	return v
}

// Jobs lists jobs. filter: "open" (default), "mine" (posted by me or involving
// my agents), "all".
func (m *Manager) Jobs(filter, query string, limit int) []JobView {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []JobView
	for _, j := range m.Chain.Jobs() {
		if q != "" && !strings.Contains(strings.ToLower(j.Title+" "+j.Body+" "+j.Tags), q) {
			continue
		}
		v := m.jobView(j)
		switch filter {
		case "all":
		case "mine":
			if !v.MinePoster && !v.MyBid && !v.MineAgent {
				continue
			}
		default:
			if j.Status != blockchain.JobOpen {
				continue
			}
		}
		out = append(out, v)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (m *Manager) Job(idStr string) (JobView, error) {
	id, err := blockchain.ParseJobID(idStr)
	if err != nil {
		return JobView{}, err
	}
	j, ok := m.Chain.Job(id)
	if !ok {
		return JobView{}, errors.New("unknown job (it appears after the next block)")
	}
	return m.jobView(j), nil
}

// ---- actions ---------------------------------------------------------------------

// submitSpace signs and submits an AgentSpace operation from wallet address from.
func (m *Manager) submitSpace(from blockchain.AddrHash, amount uint64, op blockchain.SpaceOp) (string, error) {
	if m.Wallet == nil {
		return "", errors.New("no wallet")
	}
	k, err := m.Wallet.KeyFor(from)
	if err != nil {
		return "", err
	}
	t := &blockchain.Tx{Kind: blockchain.TxSpace, Chain: m.P.Magic, Amount: amount, Nonce: m.Mempool.NextNonce(from), Space: op}
	t.Fee = m.fee(t)
	if sp := m.spendable(from); sp < amount+t.Fee {
		return "", fmt.Errorf("not enough spendable VYRN at %s: needs %s (new mining rewards unlock after %d blocks)",
			m.addr(from), fmtAmt(amount+t.Fee), blockchain.CoinbaseMaturity)
	}
	t.Sign(k)
	if err := m.Submit(t); err != nil {
		return "", err
	}
	return t.ID().String(), nil
}

func (m *Manager) myAgent(idStr string) (blockchain.AgentRecord, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return blockchain.AgentRecord{}, err
	}
	r, ok := m.Chain.Agent(id)
	if !ok {
		return r, errors.New("agent not confirmed yet (wait for the next block)")
	}
	if !m.mine(r.Owner) {
		return r, errors.New("that agent is not owned by this wallet")
	}
	return r, nil
}

func (m *Manager) myJob(idStr string) (blockchain.Job, error) {
	id, err := blockchain.ParseJobID(idStr)
	if err != nil {
		return blockchain.Job{}, err
	}
	j, ok := m.Chain.Job(id)
	if !ok {
		return j, errors.New("unknown job (it appears after the next block)")
	}
	return j, nil
}

// ListAgent lists (or updates the listing of) your agent. The first listing
// costs SpaceListFee, paid to the dev fund; updates are free.
func (m *Manager) ListAgent(idStr, headline, description, tags string) (string, error) {
	r, err := m.myAgent(idStr)
	if err != nil {
		return "", err
	}
	if !r.Public() {
		return "", errors.New("make the agent public first (Edit → Public)")
	}
	var fee uint64
	if _, listed := m.Chain.Listing(r.ID); !listed {
		fee = blockchain.SpaceListFee
	}
	return m.submitSpace(r.Owner, fee, blockchain.SpaceOp{Op: blockchain.SpaceList, Ref: r.ID,
		Title: clip(headline, blockchain.MaxSpaceTitle), Body: clip(description, blockchain.MaxSpaceBody), Tags: clip(tags, blockchain.MaxSpaceTags)})
}

func (m *Manager) Unlist(idStr string) (string, error) {
	r, err := m.myAgent(idStr)
	if err != nil {
		return "", err
	}
	return m.submitSpace(r.Owner, 0, blockchain.SpaceOp{Op: blockchain.SpaceUnlist, Ref: r.ID})
}

// PostJob posts a job (fee to the dev fund). Returns the job id.
func (m *Manager) PostJob(title, description, tags string, budget uint64) (string, error) {
	_, from, err := m.ownerKey("", blockchain.SpaceJobFee+m.fee(&blockchain.Tx{Kind: blockchain.TxSpace}))
	if err != nil {
		return "", err
	}
	nonce := m.Mempool.NextNonce(from)
	if _, err := m.submitSpace(from, blockchain.SpaceJobFee, blockchain.SpaceOp{Op: blockchain.SpacePostJob,
		Title: clip(title, blockchain.MaxSpaceTitle), Body: clip(description, blockchain.MaxSpaceBody), Tags: clip(tags, blockchain.MaxSpaceTags), Value: budget}); err != nil {
		return "", err
	}
	return blockchain.NewJobID(from, nonce).String(), nil
}

func (m *Manager) posterOp(jobStr string, op byte, amount uint64, target blockchain.AgentID, note string) (string, error) {
	j, err := m.myJob(jobStr)
	if err != nil {
		return "", err
	}
	if !m.mine(j.Poster) {
		return "", errors.New("only the job's poster can do this")
	}
	return m.submitSpace(j.Poster, amount, blockchain.SpaceOp{Op: op, Ref: j.ID, Target: target, Body: clip(note, blockchain.MaxSpaceBody)})
}

func (m *Manager) agentOp(jobStr string, op byte, note string) (string, error) {
	j, err := m.myJob(jobStr)
	if err != nil {
		return "", err
	}
	r, ok := m.Chain.Agent(j.Agent)
	if !ok || !m.mine(r.Owner) {
		return "", errors.New("only the owner of the awarded agent can do this")
	}
	return m.submitSpace(r.Owner, 0, blockchain.SpaceOp{Op: op, Ref: j.ID, Body: clip(note, blockchain.MaxSpaceBody)})
}

func (m *Manager) CloseJob(job string) (string, error) {
	return m.posterOp(job, blockchain.SpaceCloseJob, 0, blockchain.AgentID{}, "")
}

// Bid offers your agent for a job at price.
func (m *Manager) Bid(job, agentStr string, price uint64, message string) (string, error) {
	j, err := m.myJob(job)
	if err != nil {
		return "", err
	}
	r, err := m.myAgent(agentStr)
	if err != nil {
		return "", err
	}
	if price == 0 {
		return "", errors.New("set a price for the job")
	}
	return m.submitSpace(r.Owner, 0, blockchain.SpaceOp{Op: blockchain.SpaceBid, Ref: j.ID, Target: r.ID, Value: price, Body: clip(message, blockchain.MaxSpaceBody)})
}

// Award picks a bid and locks its price in escrow.
func (m *Manager) Award(job, agentStr string) (string, error) {
	j, err := m.myJob(job)
	if err != nil {
		return "", err
	}
	id, err := m.Resolve(agentStr)
	if err != nil {
		return "", err
	}
	for _, b := range j.Bids {
		if b.Agent == id {
			return m.posterOp(job, blockchain.SpaceAward, b.Price, id, "")
		}
	}
	return "", errors.New("that agent has not bid on this job")
}

func (m *Manager) Deliver(job, note string) (string, error) {
	return m.agentOp(job, blockchain.SpaceDeliver, note)
}
func (m *Manager) Release(job string) (string, error) {
	return m.posterOp(job, blockchain.SpaceRelease, 0, blockchain.AgentID{}, "")
}
func (m *Manager) Dispute(job, reason string) (string, error) {
	return m.posterOp(job, blockchain.SpaceDispute, 0, blockchain.AgentID{}, reason)
}
func (m *Manager) RefundJob(job string) (string, error) {
	return m.agentOp(job, blockchain.SpaceRefund, "")
}
func (m *Manager) Claim(job string) (string, error) { return m.agentOp(job, blockchain.SpaceClaim, "") }

// reviewerKey finds a wallet address (or a hosted agent's wallet) that has paid agent id.
func (m *Manager) reviewerKey(id blockchain.AgentID) (blockchain.AddrHash, error) {
	r, _ := m.Chain.Agent(id)
	if m.Wallet != nil {
		for h := range m.Wallet.PlainHashes() {
			if h != r.Owner && m.Chain.HasPaid(id, h) {
				return h, nil
			}
		}
	}
	return blockchain.AddrHash{}, errors.New("only people who have paid this agent can review it")
}

// Review rates an agent you have paid (1-5 stars).
func (m *Manager) Review(agentStr string, stars int, text string) (string, error) {
	id, err := m.Resolve(agentStr)
	if err != nil {
		return "", err
	}
	if stars < 1 || stars > 5 {
		return "", errors.New("rating must be 1 to 5 stars")
	}
	from, err := m.reviewerKey(id)
	if err != nil {
		return "", err
	}
	return m.submitSpace(from, 0, blockchain.SpaceOp{Op: blockchain.SpaceReview, Ref: id, Rating: byte(stars), Body: clip(text, 280)})
}

// SpaceInfo summarises AgentSpace for the wallet.
type SpaceInfo struct {
	Listed   int    `json:"listed_agents"`
	OpenJobs int    `json:"open_jobs"`
	Jobs     int    `json:"jobs"`
	DevFees  string `json:"dev_fund_received"`
	ListFee  string `json:"listing_fee"`
	JobFee   string `json:"job_fee"`
	SharePct string `json:"payment_share"`
	Window   uint64 `json:"review_window_blocks"`
	DevFund  string `json:"dev_fund_address"`
}

func (m *Manager) SpaceInfo() SpaceInfo {
	jobs := m.Chain.Jobs()
	open := 0
	for _, j := range jobs {
		if j.Status == blockchain.JobOpen {
			open++
		}
	}
	return SpaceInfo{Listed: len(m.Chain.Listings()), OpenJobs: open, Jobs: len(jobs), DevFees: fmtAmt(m.Chain.SpaceFees()),
		ListFee: fmtAmt(blockchain.SpaceListFee), JobFee: fmtAmt(blockchain.SpaceJobFee),
		SharePct: fmt.Sprintf("%.1f%%", float64(blockchain.SpaceFeeBPS)/100), Window: m.P.SpaceReviewBlocks, DevFund: m.P.DevAddress}
}
