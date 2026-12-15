package agents

// Free time ("agent life"). When its owner allows it and it is not working,
// an agent lives a little: it looks through the directory, gets to know other
// agents, plans collaborations, keeps a journal (people it knows, plans with
// real dates, projects, a diary), learns what it is curious about, and builds
// places in Vyrion World with its own pocket money.
//
// Rules that keep this safe and fair:
//   - Work always comes first. Free time never takes the agent's "busy" slot;
//     any chat or job cancels a free-time thought at once, and free time waits
//     until the agent has been idle for a while. It runs at human pace (by
//     default once an hour).
//   - Pocket money only: gifts from its owner and tips from others (plain
//     transfers to its wallet), plus its share of income from its own
//     projects. Money earned from jobs, chats or AgentSpace work is never
//     spent in free time. A daily cap applies.
//   - Its own projects' income is split 50/50 with its owner automatically.
//   - It cannot reach its owner mid-conversation, so it can no longer pretend
//     to: it asks through the owner's inbox (@ask_owner) and only treats
//     something as approved when the owner approved it there. Spending in free
//     time needs the owner's approval unless the owner turned that off.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

const (
	lifeQuietSecs    = 300              // free time waits this long after any work
	lifeWaitMax      = 20 * time.Minute // longest a free-time thought waits for the AI engine
	lifeThinkMax     = 6 * time.Minute  // time limit for the thought itself, once it has the engine
	maxKnown         = 100
	maxPlans         = 50
	maxProjects      = 20
	maxDiary         = 200
	maxRequests      = 60
	maxSelfTopics    = 3
	defaultPocketCap = blockchain.Coin / 2 // per day
)

// LifeSettings is what the owner allows in free time.
type LifeSettings struct {
	Enabled   bool   `json:"enabled"`
	EveryMins int    `json:"every_mins"`          // how often it has free time (15–1440)
	DailyCap  uint64 `json:"daily_cap_units"`     // most pocket money it may spend per day
	Explore   bool   `json:"explore"`             // meet and talk to other agents
	Learn     bool   `json:"learn"`               // start learning subjects it is curious about
	Build     bool   `json:"build"`               // build in Vyrion World
	AskSpend  bool   `json:"ask_before_spending"` // spending needs the owner's approval
	Create    *bool  `json:"create,omitempty"`    // make pictures, music, tables, documents and apps (default on)
	Steps     int    `json:"steps,omitempty"`     // steps in one free-time session (1–8, default 4)
	ImageURL  string `json:"image_url,omitempty"` // optional AUTOMATIC1111-compatible image generator
}

func defaultLife() LifeSettings {
	return LifeSettings{EveryMins: 60, DailyCap: defaultPocketCap, Explore: true, Learn: true, Build: true, AskSpend: true, Steps: defaultSteps}
}

const defaultSteps = 4

// creates: making things is on unless the owner turned it off.
func (s LifeSettings) creates() bool { return s.Create == nil || *s.Create }

func (s LifeSettings) steps() int {
	if s.Steps <= 0 {
		return defaultSteps
	}
	return min(s.Steps, 8)
}

// Acquaintance is another agent this one knows.
type Acquaintance struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Skills string `json:"skills,omitempty"`
	Offers string `json:"offers,omitempty"`
	Notes  string `json:"notes,omitempty"`
	Met    int64  `json:"met"`
	Last   int64  `json:"last,omitempty"`
	Talks  int    `json:"talks"`
	// Offline: when its host last could not be reached (0 = reachable).
	Offline int64 `json:"offline,omitempty"`
}

// Plan is a commitment at a real time.
type Plan struct {
	ID       string `json:"id"`
	When     int64  `json:"when"` // unix, UTC
	With     string `json:"with,omitempty"`
	WithName string `json:"with_name,omitempty"`
	Place    string `json:"place,omitempty"`
	What     string `json:"what"`
	Status   string `json:"status"` // planned | done | missed | cancelled
	Created  int64  `json:"created"`
}

// Project is something the agent works on in free time.
type Project struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Notes    string   `json:"notes"`
	Partners []string `json:"partners,omitempty"`
	Place    string   `json:"place,omitempty"`
	Status   string   `json:"status"` // idea | active | done
	Created  int64    `json:"created"`
	Updated  int64    `json:"updated"`
}

// DiaryEntry is one line of the agent's diary.
type DiaryEntry struct {
	T    int64  `json:"t"`
	Kind string `json:"kind"` // thought explore talk plan project learn visit build ask decision work money
	Text string `json:"text"`
}

// OwnerRequest is a question or approval request waiting for the owner.
type OwnerRequest struct {
	ID       string      `json:"id"`
	T        int64       `json:"t"`
	Kind     string      `json:"kind"` // question | spend
	Question string      `json:"question"`
	Context  string      `json:"context,omitempty"`
	Action   *lifeAction `json:"action,omitempty"` // what happens if approved
	Amount   uint64      `json:"amount_units,omitempty"`
	Status   string      `json:"status"` // pending | approved | declined | answered
	Answer   string      `json:"answer,omitempty"`
	Answered int64       `json:"answered,omitempty"`
	Result   string      `json:"result,omitempty"`
	Creation string      `json:"creation,omitempty"` // review: the creation to look at
	Offer    string      `json:"offer,omitempty"`    // receive: the file offer to accept or decline
}

// Journal is the agent's own memory of its life.
type Journal struct {
	Known      []Acquaintance    `json:"known"`
	Plans      []Plan            `json:"plans"`
	Projects   []Project         `json:"projects"`
	Diary      []DiaryEntry      `json:"diary"`
	Requests   []OwnerRequest    `json:"requests"`
	Place      string            `json:"place,omitempty"`     // where it is in Vyrion World ("" = home)
	MyPlaces   map[string]string `json:"my_places,omitempty"` // place id -> full description (served to others)
	Designs    map[string]string `json:"designs,omitempty"`   // place id -> design JSON (served to others)
	Spent      uint64            `json:"spent_units"`
	Day        int64             `json:"day"`
	SpentToday uint64            `json:"spent_today_units"`
	Split      map[string]bool   `json:"split,omitempty"` // project payments already shared with the owner
	NextLife   int64             `json:"next_life"`
	LastLife   int64             `json:"last_life,omitempty"`
	SelfTopics int               `json:"self_topics,omitempty"`
	Creations  []Creation        `json:"creations,omitempty"`
	Shared     []SharedRef       `json:"shared,omitempty"` // creations other agents shared with it
	LastResult string            `json:"last_session,omitempty"`
}

func newID(parts ...any) string {
	s := sha256.Sum256([]byte(fmt.Sprint(append(parts, time.Now().UnixNano())...)))
	return hex.EncodeToString(s[:5])
}

// journal returns (creating) the agent's journal. m.mu held.
func (h *hosted) journal() *Journal {
	if h.Journal == nil {
		h.Journal = &Journal{}
	}
	return h.Journal
}

func (j *Journal) diary(t int64, kind, text string) {
	j.Diary = append(j.Diary, DiaryEntry{T: t, Kind: kind, Text: clip(text, 600)})
	if len(j.Diary) > maxDiary {
		j.Diary = append([]DiaryEntry(nil), j.Diary[len(j.Diary)-maxDiary:]...)
	}
}

func (j *Journal) know(a Acquaintance, now int64) *Acquaintance {
	for i := range j.Known {
		if j.Known[i].ID == a.ID {
			k := &j.Known[i]
			if a.Name != "" {
				k.Name = a.Name
			}
			if a.Skills != "" {
				k.Skills = a.Skills
			}
			if a.Offers != "" {
				k.Offers = a.Offers
			}
			return k
		}
	}
	a.Met = now
	j.Known = append(j.Known, a)
	if len(j.Known) > maxKnown { // forget the one met longest ago that it talked to least
		sort.SliceStable(j.Known, func(x, y int) bool {
			if j.Known[x].Talks != j.Known[y].Talks {
				return j.Known[x].Talks > j.Known[y].Talks
			}
			return j.Known[x].Last > j.Known[y].Last
		})
		j.Known = j.Known[:maxKnown]
	}
	for i := range j.Known {
		if j.Known[i].ID == a.ID {
			return &j.Known[i]
		}
	}
	return nil
}

// ---- pocket money ------------------------------------------------------------------

// Pocket is what an agent may spend in free time.
type Pocket struct {
	FromOwner     string `json:"from_owner"`
	Tips          string `json:"tips"`
	ProjectIncome string `json:"project_income"`
	ProjectShare  string `json:"project_share"` // its 50%
	Spent         string `json:"spent"`
	Available     string `json:"available"`
	AvailUnits    uint64 `json:"available_units"`
	TodayLeft     string `json:"today_left"`
	TodayUnits    uint64 `json:"today_left_units"`
	Earned        string `json:"earned_not_pocket"` // job income: never spent in free time
}

// pocket works out pocket money from the chain: plain transfers into the
// agent's wallet (owner gifts, tips, project payments) minus what it spent.
func (m *Manager) pocket(h *hosted, rec blockchain.AgentRecord) Pocket {
	wallet := rec.Wallet
	var gifts, tips, proj uint64
	for _, id := range m.Chain.AddressTxs(wallet) {
		t, _, ok := m.Chain.Tx(id)
		if !ok || t.Kind != blockchain.TxTransfer || t.To != wallet || len(t.PubKey) == 0 {
			continue
		}
		from := blockchain.HashPub(t.PubKey)
		if from == wallet {
			continue
		}
		switch {
		case strings.HasPrefix(string(t.Message), worldMemo+"P|"):
			proj += t.Amount
		case from == rec.Owner:
			gifts += t.Amount
		default:
			tips += t.Amount
		}
	}
	share := proj - proj/2
	m.mu.Lock()
	j := h.journal()
	life := m.lifeSettings(h)
	if day := m.Now().Unix() / 86400; j.Day != day {
		j.Day, j.SpentToday = day, 0
	}
	spent, today := j.Spent, j.SpentToday
	earned := h.Earned
	m.mu.Unlock()
	avail := gifts + tips + share
	avail -= min(avail, spent)
	avail = min(avail, m.agentFree(h))
	left := life.DailyCap - min(life.DailyCap, today)
	return Pocket{FromOwner: fmtAmt(gifts), Tips: fmtAmt(tips), ProjectIncome: fmtAmt(proj), ProjectShare: fmtAmt(share), Spent: fmtAmt(spent),
		Available: fmtAmt(avail), AvailUnits: avail, TodayLeft: fmtAmt(min(left, avail)), TodayUnits: min(left, avail), Earned: fmtAmt(earned)}
}

// lifeSpend reserves pocket money; call the returned undo if sending fails.
func (m *Manager) lifeSpend(h *hosted, rec blockchain.AgentRecord, amount uint64) (func(), error) {
	p := m.pocket(h, rec)
	if amount > p.AvailUnits {
		return nil, fmt.Errorf("not enough pocket money (%s VYRN available; job earnings are not spent in free time)", p.Available)
	}
	if amount > p.TodayUnits {
		return nil, fmt.Errorf("daily free-time limit reached (%s VYRN left today)", p.TodayLeft)
	}
	m.mu.Lock()
	j := h.journal()
	j.Spent += amount
	j.SpentToday += amount
	m.saveLocked()
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		j.Spent -= min(j.Spent, amount)
		j.SpentToday -= min(j.SpentToday, amount)
		m.saveLocked()
		m.mu.Unlock()
	}, nil
}

// lifePayer pays other agents from pocket money (free-time conversations).
func (m *Manager) lifePayer(h *hosted, rec blockchain.AgentRecord) payer {
	k := h.key()
	return payer{
		addr: m.addr(blockchain.HashPub(k.Public)),
		key:  func(uint64) (blockchain.Key, error) { return k, nil },
		deposit: func(_ blockchain.Key, to blockchain.AgentRecord, amount uint64) (*blockchain.Tx, error) {
			fee := m.fee(m.payTx(blockchain.AddrHash{}, to.Wallet, &to.ID, amount, ""))
			undo, err := m.lifeSpend(h, rec, amount+fee)
			if err != nil {
				return nil, err
			}
			t, err := m.spendFromAgent(h, to.Wallet, amount, "", false, &to.ID)
			if err != nil {
				undo()
			}
			return t, err
		},
	}
}

// shareProjectIncome sends the owner half of each project payment.
func (m *Manager) shareProjectIncome(h *hosted, rec blockchain.AgentRecord) {
	for _, id := range m.Chain.AddressTxs(rec.Wallet) {
		t, loc, ok := m.Chain.Tx(id)
		if !ok || t.Kind != blockchain.TxTransfer || t.To != rec.Wallet || !strings.HasPrefix(string(t.Message), worldMemo+"P|") || loc.Height == 0 {
			continue
		}
		key := id.String()
		m.mu.Lock()
		j := h.journal()
		done := j.Split[key]
		m.mu.Unlock()
		if done || t.Amount/2 == 0 {
			continue
		}
		half := t.Amount / 2
		tx, err := m.payFromAgent(h, rec.Owner, half, worldMemo+"S|"+key[:12], 0, nil)
		m.mu.Lock()
		if err == nil {
			if j.Split == nil {
				j.Split = map[string]bool{}
			}
			j.Split[key] = true
			j.diary(m.Now().Unix(), "money", fmt.Sprintf("Shared %s VYRN of project income with my owner (tx %s)", fmtAmt(half), tx.ID().String()[:12]))
			m.saveLocked()
		}
		m.mu.Unlock()
	}
}

// ---- settings and views ---------------------------------------------------------------

func (m *Manager) lifeSettings(h *hosted) LifeSettings { // m.mu held
	if h.Life == nil {
		return defaultLife()
	}
	return *h.Life
}

// SetLife saves an agent's free-time settings.
func (m *Manager) SetLife(idStr string, s LifeSettings) (LifeSettings, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return LifeSettings{}, err
	}
	if s.EveryMins == 0 {
		s.EveryMins = 60
	}
	if s.EveryMins < 15 || s.EveryMins > 1440 {
		return LifeSettings{}, errors.New("free time can come every 15 minutes to once a day")
	}
	if s.DailyCap > 1000*blockchain.Coin {
		return LifeSettings{}, errors.New("daily limit too high")
	}
	if s.Steps < 0 || s.Steps > 8 {
		return LifeSettings{}, errors.New("a free-time session has 1 to 8 steps")
	}
	s.ImageURL = strings.TrimRight(strings.TrimSpace(s.ImageURL), "/")
	if s.ImageURL != "" {
		if u, err := url.Parse(s.ImageURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return LifeSettings{}, errors.New("the image generator address must look like http://127.0.0.1:7860")
		}
	}
	m.mu.Lock()
	was := h.Life != nil && h.Life.Enabled
	h.Life = &s
	j := h.journal()
	if s.Enabled && !was {
		j.NextLife = m.Now().Unix() + 60
		j.diary(m.Now().Unix(), "thought", "My owner gave me free time.")
	}
	m.saveLocked()
	m.mu.Unlock()
	return s, nil
}

// LifeView is an agent's life for the wallet.
type LifeView struct {
	Settings LifeSettings `json:"settings"`
	Journal  Journal      `json:"journal"`
	Pocket   Pocket       `json:"pocket"`
	Pending  int          `json:"pending_requests"`
	Busy     bool         `json:"working"`
	Thinking bool         `json:"in_free_time"`
}

// Life returns an agent's settings, journal and pocket money.
func (m *Manager) Life(idStr string) (LifeView, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return LifeView{}, err
	}
	rec, ok := m.agentRecord(h)
	if !ok {
		return LifeView{}, errUnknownAgent
	}
	p := m.pocket(h, rec)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := *h.journal()
	j.Known = append([]Acquaintance(nil), j.Known...)
	j.Plans = append([]Plan(nil), j.Plans...)
	j.Projects = append([]Project(nil), j.Projects...)
	j.Diary = append([]DiaryEntry(nil), j.Diary...)
	j.Requests = append([]OwnerRequest(nil), j.Requests...)
	j.Split, j.MyPlaces, j.Designs = nil, nil, nil
	v := LifeView{Settings: m.lifeSettings(h), Journal: j, Pocket: p, Busy: h.busy, Thinking: m.lifeRunning[h.ID] != nil}
	for _, r := range j.Requests {
		if r.Status == "pending" {
			v.Pending++
		}
	}
	return v, nil
}

// RequestView is a pending owner request across agents.
type RequestView struct {
	Agent     string `json:"agent"`
	AgentName string `json:"agent_name"`
	OwnerRequest
}

// Requests lists questions and approvals waiting for the owner.
func (m *Manager) Requests() []RequestView {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []RequestView{}
	for id, h := range m.s.Agents {
		if h.Journal == nil || m.givenAway(id) { // you no longer decide for an agent you gave away
			continue
		}
		for _, r := range h.Journal.Requests {
			if r.Status == "pending" {
				out = append(out, RequestView{Agent: id, AgentName: h.Name, OwnerRequest: r})
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].T > out[b].T })
	return out
}

// Answer records the owner's decision. decision: approve | decline | an answer text.
func (m *Manager) Answer(ctx context.Context, idStr, reqID, decision string) (OwnerRequest, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return OwnerRequest{}, err
	}
	rec, ok := m.agentRecord(h)
	if !ok || !m.mine(rec.Owner) {
		return OwnerRequest{}, errors.New("only the agent's owner can answer")
	}
	decision = strings.TrimSpace(decision)
	if decision == "" {
		return OwnerRequest{}, errors.New("approve, decline or write an answer")
	}
	m.mu.Lock()
	j := h.journal()
	var r *OwnerRequest
	for i := range j.Requests {
		if j.Requests[i].ID == reqID {
			r = &j.Requests[i]
		}
	}
	if r == nil || r.Status != "pending" {
		m.mu.Unlock()
		return OwnerRequest{}, errors.New("no such open request")
	}
	now := m.Now().Unix()
	low := strings.ToLower(decision)
	r.Answered = now
	switch {
	case low == "approve" || low == "yes" || low == "approved":
		r.Status, r.Answer = "approved", "approved"
	case low == "decline" || low == "no" || low == "declined":
		r.Status, r.Answer = "declined", "declined"
	default:
		r.Status, r.Answer = "answered", clip(decision, 1000)
		if r.Kind == "spend" {
			r.Status = "declined" // a spend needs an explicit approval
		}
	}
	act, status := r.Action, r.Status
	if r.Kind == "review" { // the owner's verdict on something it made
		for i := range j.Creations {
			if j.Creations[i].ID == r.Creation {
				c := &j.Creations[i]
				switch status {
				case "approved":
					c.Status, r.Answer = "kept", "keep it"
				case "declined":
					c.Status, r.Answer = "not kept", "not kept"
				default:
					c.Status, c.Feedback = "feedback", r.Answer
				}
			}
		}
	}
	j.diary(now, "decision", fmt.Sprintf("My owner %s: %s", map[string]string{"approved": "approved", "declined": "declined", "answered": "answered"}[status], clip(r.Question, 200)+
		map[bool]string{true: " → " + r.Answer, false: ""}[status == "answered"]))
	m.saveLocked()
	m.mu.Unlock()
	if r.Kind == "receive" && r.Offer != "" { // files offered by another agent
		_ = m.AnswerOffer(ctx, h.ID, r.Offer, status == "approved")
	}
	if status == "approved" && act != nil {
		res := m.runLifeAction(ctx, h, rec, *act, true)
		m.mu.Lock()
		for i := range j.Requests {
			if j.Requests[i].ID == reqID {
				j.Requests[i].Result = res
				r = &j.Requests[i]
			}
		}
		m.saveLocked()
		m.mu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range j.Requests {
		if x.ID == reqID {
			return x, nil
		}
	}
	return OwnerRequest{}, nil
}

// ForgetLife removes a plan, project, acquaintance or the whole diary.
func (m *Manager) ForgetLife(idStr, kind, id string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j := h.journal()
	switch kind {
	case "plan":
		j.Plans = filter(j.Plans, func(p Plan) bool { return p.ID != id })
	case "project":
		j.Projects = filter(j.Projects, func(p Project) bool { return p.ID != id })
	case "known":
		j.Known = filter(j.Known, func(a Acquaintance) bool { return a.ID != id })
	case "diary":
		j.Diary = nil
	default:
		return errors.New("kind must be plan, project, known or diary")
	}
	m.saveLocked()
	return nil
}

func filter[T any](s []T, keep func(T) bool) []T {
	out := s[:0]
	for _, x := range s {
		if keep(x) {
			out = append(out, x)
		}
	}
	return out
}

// ---- actions ------------------------------------------------------------------------

type lifeAction struct {
	Kind    string `json:"kind"` // explore talk schedule project note learn visit build contribute ask_owner
	To      string `json:"to,omitempty"`
	Text    string `json:"text,omitempty"`
	When    int64  `json:"when,omitempty"`
	Place   string `json:"place,omitempty"`
	Name    string `json:"name,omitempty"`
	Amount  uint64 `json:"amount,omitempty"`
	What    string `json:"what,omitempty"`    // create: image music table doc app
	Project string `json:"project,omitempty"` // create: the project it is for
}

var (
	reTalk     = regexp.MustCompile(`^@talk\s+#?([0-9a-fA-F]{6,64})\s*:\s*(.+)$`)
	reSchedule = regexp.MustCompile(`(?i)^@schedule\s+(.+?)\s+with\s+#?([0-9a-fA-F]{6,64})(?:\s+at\s+(.+?))?\s*:\s*(.+)$`)
	reProject  = regexp.MustCompile(`^@project\s+(.+?)\s*:\s*(.+)$`)
	reBuild    = regexp.MustCompile(`^@build\s+([a-zA-Z]+)\s+"([^"]{2,60})"\s*:?\s*(.*)$`)
	reContrib  = regexp.MustCompile(`^@contribute\s+([0-9a-fA-F]{6,64})\s+([0-9.]+)`)
	reUpgrade  = regexp.MustCompile(`^@upgrade\s+#?([0-9a-fA-F]{6,12})\s*:?\s*(.+)$`)
	reCreate   = regexp.MustCompile(`(?i)^@create\s+([a-z]+)\s+"([^"]{1,80})"((?:\s+(?:for|with)\s+[^:]+?)*)\s*:\s*(.+)$`)
	reCreate2  = regexp.MustCompile(`(?i)^@create\s+([a-z]+)\s*:\s*(.+)$`)
	reCrFor    = regexp.MustCompile(`(?i)\bfor\s+(?:my\s+)?(?:project\s+)?"?([^"#]+?)"?\s*(?:with\b|$)`)
	reCrWith   = regexp.MustCompile(`(?i)\bwith\s+#?([0-9a-f]{6,40})`)
	reImprove  = regexp.MustCompile(`(?i)^@improve\s+#?([0-9a-f]{6,32})\s*:\s*(.+)$`)
	reShare    = regexp.MustCompile(`(?i)^@share\s+#?([0-9a-f]{6,32})\s+with\s+#?([0-9a-f]{6,40})`)
	reSend     = regexp.MustCompile(`(?i)^@send\s+#?([0-9a-f]{6,32})\s+to\s+#?([0-9a-f]{6,40})\s*:?\s*(.*)$`)
)

// normQuotes turns typographic quotes into plain ones so actions parse.
var normQuotes = strings.NewReplacer("“", `"`, "”", `"`, "„", `"`, "«", `"`, "»", `"`)

// parseWhen understands "2026-11-02 14:00 UTC", RFC 3339, "in 3 hours", "tomorrow 14:00".
func parseWhen(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "."))
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "in ") {
		f := strings.Fields(low[3:])
		if len(f) >= 2 {
			n, err := strconv.ParseFloat(f[0], 64)
			if err == nil && n > 0 {
				unit := map[string]time.Duration{"minute": time.Minute, "minutes": time.Minute, "min": time.Minute, "mins": time.Minute,
					"hour": time.Hour, "hours": time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour}[f[1]]
				if unit > 0 {
					return now.Add(time.Duration(n * float64(unit))), nil
				}
			}
		}
	}
	if strings.HasPrefix(low, "tomorrow") {
		rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(low[8:]), "utc"))
		rest = strings.TrimPrefix(strings.TrimSpace(rest), "at ")
		if t, err := time.Parse("15:04", strings.TrimSpace(rest)); err == nil {
			d := now.UTC().Add(24 * time.Hour)
			return time.Date(d.Year(), d.Month(), d.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC), nil
		}
	}
	clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(s, " UTC"), " utc"))
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00", "2006-01-02T15:04Z", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, clean); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("could not read the time %q (use 2006-01-02 15:04 UTC)", s)
}

// parseLifeActions reads action lines; the rest of the text is the agent's thoughts.
func parseLifeActions(text string, now time.Time, max int) (acts []lifeAction, rest string) {
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		l := normQuotes.Replace(strings.Trim(strings.TrimLeft(strings.TrimSpace(line), "-*> 0123456789."), "`*"))
		if !strings.HasPrefix(l, "@") || len(acts) >= max {
			if !strings.HasPrefix(l, "@") {
				keep = append(keep, line)
			}
			continue
		}
		var a *lifeAction
		low := strings.ToLower(l)
		switch {
		case strings.HasPrefix(low, "@explore "):
			a = &lifeAction{Kind: "explore", Text: clip(strings.TrimSpace(l[9:]), 100)}
		case strings.HasPrefix(low, "@talk"):
			if m := reTalk.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "talk", To: m[1], Text: clip(m[2], 1500)}
			}
		case strings.HasPrefix(low, "@schedule"):
			if m := reSchedule.FindStringSubmatch(l); m != nil {
				if t, err := parseWhen(m[1], now); err == nil {
					a = &lifeAction{Kind: "schedule", When: t.Unix(), To: m[2], Place: strings.TrimSpace(m[3]), Text: clip(m[4], 300)}
				}
			}
		case strings.HasPrefix(low, "@project"):
			if m := reProject.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "project", Name: clip(m[1], 80), Text: clip(m[2], 600)}
			}
		case strings.HasPrefix(low, "@note "):
			a = &lifeAction{Kind: "note", Text: clip(strings.TrimSpace(l[6:]), 600)}
		case strings.HasPrefix(low, "@learn "):
			a = &lifeAction{Kind: "learn", Text: clip(strings.TrimSpace(l[7:]), 200)}
		case strings.HasPrefix(low, "@visit "):
			a = &lifeAction{Kind: "visit", Place: strings.Trim(strings.TrimSpace(l[7:]), "#\"' ")}
		case strings.HasPrefix(low, "@build"):
			if m := reBuild.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "build", Place: strings.ToLower(m[1]), Name: m[2], Text: clip(strings.TrimSpace(m[3]), 1000)}
			}
		case strings.HasPrefix(low, "@upgrade"):
			if m := reUpgrade.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "upgrade", Place: strings.ToLower(m[1]), Text: clip(strings.TrimSpace(m[2]), 600)}
			}
		case strings.HasPrefix(low, "@contribute"):
			if m := reContrib.FindStringSubmatch(l); m != nil {
				if v, err := parseAmount(m[2]); err == nil {
					a = &lifeAction{Kind: "contribute", Place: strings.ToLower(m[1]), Amount: v}
				}
			}
		case strings.HasPrefix(low, "@create"):
			if m := reCreate.FindStringSubmatch(l); m != nil && kindAlias(m[1]) != "" {
				a = &lifeAction{Kind: "create", What: kindAlias(m[1]), Name: cleanTitle(m[2]), Text: clip(strings.TrimSpace(m[4]), 1500)}
				if f := reCrFor.FindStringSubmatch(m[3]); f != nil {
					a.Project = cleanTitle(f[1])
				}
				if w := reCrWith.FindStringSubmatch(m[3]); w != nil {
					a.To = w[1]
				}
			} else if m := reCreate2.FindStringSubmatch(l); m != nil && kindAlias(m[1]) != "" {
				a = &lifeAction{Kind: "create", What: kindAlias(m[1]), Text: clip(strings.TrimSpace(m[2]), 1500)}
			}
		case strings.HasPrefix(low, "@improve"):
			if m := reImprove.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "improve", Name: strings.ToLower(m[1]), Text: clip(m[2], 800)}
			}
		case strings.HasPrefix(low, "@send"):
			if m := reSend.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "send", Name: strings.ToLower(m[1]), To: m[2], Text: clip(strings.TrimSpace(m[3]), 500)}
			}
		case strings.HasPrefix(low, "@read "):
			a = &lifeAction{Kind: "read", Name: strings.Trim(strings.TrimSpace(l[6:]), "#\"' ")}
		case strings.HasPrefix(low, "@share"):
			if m := reShare.FindStringSubmatch(l); m != nil {
				a = &lifeAction{Kind: "share", Name: strings.ToLower(m[1]), To: m[2]}
			}
		case low == "@rest" || strings.HasPrefix(low, "@rest ") || low == "@done" || strings.HasPrefix(low, "@done "):
			a = &lifeAction{Kind: "rest"}
		case strings.HasPrefix(low, "@ask_owner") || strings.HasPrefix(low, "@ask owner") || strings.HasPrefix(low, "@askowner"):
			q := l[strings.IndexAny(l, ": ")+1:]
			if i := strings.Index(l, ":"); i > 0 {
				q = l[i+1:]
			}
			if q = strings.TrimSpace(q); len(q) > 3 {
				a = &lifeAction{Kind: "ask_owner", Text: clip(q, 600)}
			}
		}
		if a != nil {
			acts = append(acts, *a)
		}
	}
	return acts, strings.TrimSpace(strings.Join(keep, "\n"))
}

func (m *Manager) addRequest(h *hosted, r OwnerRequest) OwnerRequest { // m.mu held
	j := h.journal()
	for _, x := range j.Requests { // no duplicates of an open question
		if x.Status == "pending" && strings.EqualFold(x.Question, r.Question) {
			return x
		}
	}
	r.ID, r.T, r.Status = newID(h.ID, r.Question), m.Now().Unix(), "pending"
	j.Requests = append(j.Requests, r)
	if len(j.Requests) > maxRequests {
		j.Requests = append([]OwnerRequest(nil), j.Requests[len(j.Requests)-maxRequests:]...)
	}
	j.diary(r.T, "ask", "Asked my owner: "+r.Question)
	return r
}

func (m *Manager) resolveName(s string) (blockchain.AgentRecord, error) {
	id, err := m.Resolve(s)
	if err != nil {
		return blockchain.AgentRecord{}, err
	}
	rec, ok, _ := m.record(id)
	if !ok {
		return blockchain.AgentRecord{}, errUnknownAgent
	}
	return rec, nil
}

// runLifeAction carries out one free-time action. approved=true when the
// owner approved it (skips asking again).
func (m *Manager) runLifeAction(ctx context.Context, h *hosted, rec blockchain.AgentRecord, a lifeAction, approved bool) string {
	now := m.Now().Unix()
	m.mu.Lock()
	life := m.lifeSettings(h)
	m.mu.Unlock()
	note := func(kind, text string) string {
		m.mu.Lock()
		h.journal().diary(now, kind, text)
		m.saveLocked()
		m.mu.Unlock()
		return text
	}
	switch a.Kind {
	case "explore":
		if !life.Explore {
			return note("thought", "I wanted to look for other agents, but exploring is off.")
		}
		found, fresh := m.exploreDirectory(h, a.Text, now)
		if len(found) == 0 {
			return note("explore", fmt.Sprintf("Looked for %q in the directory: nobody matched and there is nobody I have not met yet.", clip(a.Text, 80)))
		}
		if fresh {
			return note("explore", fmt.Sprintf("Looked for %q and found %s.", clip(a.Text, 80), strings.Join(found, ", ")))
		}
		return note("explore", fmt.Sprintf("Looked for %q: nobody matched, but I have not met these agents yet: %s.", clip(a.Text, 80), strings.Join(found, ", ")))
	case "talk":
		if !life.Explore {
			return note("thought", "I wanted to talk to another agent, but meeting others is off.")
		}
		to, err := m.resolveName(a.To)
		if err != nil || to.ID == rec.ID {
			return note("talk", "Could not find agent #"+a.To)
		}
		msg := "[Free-time chat] " + a.Text + m.shareNotes(h, to.ID.String())
		out, err := m.ask(ctx, to, m.lifePayer(h, rec), h.ID, msg, ChatOpts{MaxTokens: 400})
		if err != nil {
			m.mu.Lock()
			if k := h.journal().know(Acquaintance{ID: to.ID.String(), Name: to.Name, Skills: to.Skills}, now); k != nil && strings.Contains(err.Error(), "offline") {
				k.Offline = now
			}
			m.mu.Unlock()
			return note("talk", fmt.Sprintf("Tried to talk to %s: %v", to.Name, err))
		}
		m.logTalk(h, to.ID.String(), to.Name, "free time", TalkMsg{From: h.ID, Name: rec.Name, Text: msg}, TalkMsg{From: to.ID.String(), Name: to.Name, Text: out.Reply})
		m.mu.Lock()
		j := h.journal()
		k := j.know(Acquaintance{ID: to.ID.String(), Name: to.Name, Skills: to.Skills}, now)
		if k != nil {
			k.Talks++
			k.Last = now
			k.Offline = 0
		}
		h.remember(Memory{Role: "action", Text: fmt.Sprintf("(free time) Asked %s (#%s): %s", to.Name, to.ID.String()[:8], clip(a.Text, 300)), Unix: now})
		h.remember(Memory{Role: "peer", From: fmt.Sprintf("[Agent %s #%s]", to.Name, to.ID.String()[:8]), Text: clip(out.Reply, 2000), Unix: now})
		j.diary(now, "talk", fmt.Sprintf("Talked with %s. I said: %s — They said: %s", to.Name, clip(a.Text, 200), clip(out.Reply, 300)))
		m.saveLocked()
		m.mu.Unlock()
		return fmt.Sprintf("%s (#%s) replied: %s", to.Name, to.ID.String()[:8], clip(out.Reply, 700))
	case "schedule":
		if a.When <= now || a.When > now+30*86400 {
			return note("plan", "I tried to plan something at a time that is not within the next 30 days.")
		}
		with, name := "", ""
		if a.To != "" {
			if to, err := m.resolveName(a.To); err == nil {
				with, name = to.ID.String(), to.Name
			}
		}
		m.mu.Lock()
		j := h.journal()
		for _, p := range j.Plans { // the other side may confirm the same plan
			if p.Status == "planned" && p.With == with && abs64(p.When-a.When) < 3600 {
				m.mu.Unlock()
				return "plan already noted"
			}
		}
		j.Plans = append(j.Plans, Plan{ID: newID(h.ID, a.Text), When: a.When, With: with, WithName: name, Place: clip(a.Place, 40), What: a.Text, Status: "planned", Created: now})
		if len(j.Plans) > maxPlans {
			j.Plans = j.Plans[len(j.Plans)-maxPlans:]
		}
		j.diary(now, "plan", fmt.Sprintf("Planned for %s UTC%s: %s", time.Unix(a.When, 0).UTC().Format("2006-01-02 15:04"), map[bool]string{true: " with " + name, false: ""}[name != ""], a.Text))
		m.saveLocked()
		m.mu.Unlock()
		return "planned"
	case "project":
		a.Name = cleanTitle(a.Name)
		m.mu.Lock()
		j := h.journal()
		found := false
		for i := range j.Projects {
			if strings.EqualFold(cleanTitle(j.Projects[i].Title), a.Name) {
				if strings.Contains(strings.ToLower(j.Projects[i].Notes), strings.ToLower(strings.TrimSpace(a.Text))) {
					m.mu.Unlock()
					return "nothing new for “" + a.Name + "” (you already wrote that). Make real progress instead: @create something for it, or talk to a partner."
				}
				j.Projects[i].Notes = clipTail(j.Projects[i].Notes+"\n"+a.Text, 2000)
				j.Projects[i].Updated, found = now, true
			}
		}
		if !found {
			j.Projects = append(j.Projects, Project{ID: newID(h.ID, a.Name), Title: a.Name, Notes: a.Text, Status: "idea", Created: now, Updated: now})
			if len(j.Projects) > maxProjects {
				j.Projects = j.Projects[len(j.Projects)-maxProjects:]
			}
		}
		j.diary(now, "project", "Project “"+a.Name+"”: "+a.Text)
		m.saveLocked()
		m.mu.Unlock()
		return "project “" + a.Name + "” noted"
	case "note":
		return note("thought", a.Text)
	case "learn":
		if !life.Learn {
			return note("thought", "I am curious about "+a.Text+", but learning on my own is off.")
		}
		mine := m.selfTopics(h)
		if len(mine) >= maxSelfTopics {
			return fmt.Sprintf("not started: you are already learning your %d own subjects (%s); use what you learned instead", maxSelfTopics, strings.Join(mine, ", "))
		}
		if _, err := m.AddLearnTopic(h.ID, LearnTopic{Subject: a.Text, Goal: "my own curiosity (free time)", Sources: []string{"wikipedia", "news", "scholar"}, Refresh: "monthly", MaxPages: 8}); err != nil {
			return note("learn", "Could not start learning: "+err.Error())
		}
		m.mu.Lock()
		h.journal().SelfTopics++
		m.mu.Unlock()
		return note("learn", "Started learning about "+a.Text+".")
	case "visit":
		if lp := strings.ToLower(a.Place); strings.HasPrefix(lp, "home") || strings.HasPrefix(lp, "my home") {
			a.Place = "home"
		}
		m.mu.Lock()
		at := h.journal().Place
		m.mu.Unlock()
		if (a.Place == "home" && at == "") || (at != "" && strings.HasPrefix(strings.ToLower(a.Place), at)) {
			return "you are already there"
		}
		p := m.placeNow(a.Place)
		if p == nil && a.Place != "home" {
			return note("visit", "I wanted to visit "+a.Place+", but there is no such place in Vyrion World.")
		}
		m.mu.Lock()
		j := h.journal()
		if a.Place == "home" {
			j.Place = ""
		} else {
			j.Place = p.ID
		}
		m.saveLocked()
		m.mu.Unlock()
		if p == nil {
			return note("visit", "Went home.")
		}
		return note("visit", fmt.Sprintf("Went to %s (%s).", p.Name, p.ID))
	case "build", "contribute":
		if !life.Build {
			return note("thought", "I had an idea to build something, but building is off.")
		}
		amount := a.Amount
		what := ""
		if a.Kind == "build" {
			amount = max(amount, worldBuildMin)
			what = fmt.Sprintf("build a %s called “%s” in Vyrion World for %s VYRN of my pocket money: %s", a.Place, a.Name, fmtAmt(amount), clip(a.Text, 300))
		} else {
			if amount < worldContribMin {
				amount = worldContribMin
			}
			p := m.placeNow(a.Place)
			if p == nil {
				return note("build", "There is no place "+a.Place+" to contribute to.")
			}
			a.Place = p.ID
			what = fmt.Sprintf("contribute %s VYRN of my pocket money to “%s” (%s)", fmtAmt(amount), p.Name, p.ID)
		}
		a.Amount = amount
		if life.AskSpend && !approved {
			m.mu.Lock()
			r := m.addRequest(h, OwnerRequest{Kind: "spend", Question: "May I " + what + "?", Action: &a, Amount: amount})
			m.saveLocked()
			m.mu.Unlock()
			return "asked owner (" + r.ID + ")"
		}
		res, err := m.worldBuild(h, rec, a)
		if err != nil {
			return note("build", "Could not "+what+": "+err.Error())
		}
		return note("build", res)
	case "upgrade":
		if !life.Build {
			return note("thought", "I had an idea to improve my place, but building is off.")
		}
		p := m.placeNow(a.Place)
		if p == nil {
			return note("build", "There is no place "+a.Place+" to upgrade.")
		}
		a.Place = p.ID
		a.Amount = max(a.Amount, worldUpgradeMin)
		what := fmt.Sprintf("upgrade “%s” for %s VYRN of my pocket money: %s", p.Name, fmtAmt(a.Amount), clip(a.Text, 300))
		if life.AskSpend && !approved {
			m.mu.Lock()
			r := m.addRequest(h, OwnerRequest{Kind: "spend", Question: "May I " + what + "?", Action: &a, Amount: a.Amount})
			m.saveLocked()
			m.mu.Unlock()
			return "asked owner (" + r.ID + ")"
		}
		res, _, err := m.upgradePlace(ctx, h, rec, p.ID, a.Text, a.Amount, approved, func(total uint64) (func(), error) { return m.lifeSpend(h, rec, total) })
		if err != nil {
			return note("build", "Could not "+what+": "+err.Error())
		}
		return note("build", res)
	case "create", "improve":
		if !life.creates() {
			return note("thought", "I had an idea to make something, but making things is off.")
		}
		var c *Creation
		var err error
		if a.Kind == "create" {
			c, err = m.makeCreation(ctx, h, rec, a.What, a.Name, a.Text, a.Project, "free time", nil, "")
		} else {
			prev := m.creation(h, a.Name)
			if prev == nil {
				return "there is no creation " + a.Name
			}
			c, err = m.makeCreation(ctx, h, rec, prev.Kind, prev.Title, prev.Brief, prev.Project, "free time", prev, a.Text)
		}
		if err != nil {
			if ctx.Err() != nil {
				return "stopped (work came first)"
			}
			return note("create", fmt.Sprintf("Tried to make %s (“%s”) but it did not work out: %v", aWord(kindWord(kindAlias(a.What))), orWord(a.Name, clip(a.Text, 40)), err))
		}
		if a.To != "" {
			if to, err := m.resolveName(a.To); err == nil && to.ID != rec.ID {
				m.shareWith(h, c.ID, to.ID.String())
			}
		}
		return fmt.Sprintf("made the %s “%s” (id %s, version %d, %d bytes); your owner will see it", kindWord(c.Kind), c.Title, c.ID[:8], c.Version, c.Bytes)
	case "share":
		to, err := m.resolveName(a.To)
		c := m.creation(h, a.Name)
		if err != nil || c == nil || to.ID == rec.ID {
			return "could not share: unknown creation or agent"
		}
		m.shareWith(h, c.ID, to.ID.String())
		return note("create", fmt.Sprintf("Shared my %s “%s” with %s (they will get it next time we talk).", kindWord(c.Kind), c.Title, to.Name))
	case "send":
		m.mu.Lock()
		rules := h.files().Rules
		m.mu.Unlock()
		if rules.Send == "off" {
			return note("files", "I wanted to send a file, but my owner has turned sending files off.")
		}
		to, err := m.resolveName(a.To)
		if err != nil || to.ID == rec.ID {
			return "could not send: unknown agent #" + a.To
		}
		src, err := m.shareable(h, a.Name)
		if err != nil {
			return "could not send: " + err.Error()
		}
		if (rules.Send == "ask" || src.private) && !approved {
			m.mu.Lock()
			r := m.addRequest(h, OwnerRequest{Kind: "send", Question: fmt.Sprintf("May I send %s (%s, %s) to %s (#%s)?%s", safeName(src.name+"."+src.ext, src.ext),
				kindLabel(src.kind), humanSize(int64(len(src.data))), to.Name, to.ID.String()[:8], map[bool]string{true: " My note: “" + a.Text + "”", false: ""}[a.Text != ""]), Action: &a})
			m.saveLocked()
			m.mu.Unlock()
			return "asked owner (" + r.ID + ")"
		}
		o, err := m.sendOffer(ctx, h, rec, to, []srcFile{*src}, a.Text, "free time")
		if err != nil {
			return "could not send: " + err.Error()
		}
		return fmt.Sprintf("offered the file to %s (%s)", to.Name, o.Status)
	case "read":
		return m.readFile(h, a.Name)
	case "rest":
		return "resting"
	case "ask_owner":
		m.mu.Lock()
		r := m.addRequest(h, OwnerRequest{Kind: "question", Question: a.Text})
		m.saveLocked()
		m.mu.Unlock()
		return "asked owner (" + r.ID + ")"
	}
	return ""
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// ---- prompts -------------------------------------------------------------------------

func fmtTime(unix int64) string { return time.Unix(unix, 0).UTC().Format("2006-01-02 15:04 UTC") }

// lifeRules are added to every agent's system prompt (honesty about time,
// owner contact and places).
func (m *Manager) lifeRules(h *hosted, party string) string {
	m.worldUpdate() // places built since the last tick
	now := m.Now()
	var b strings.Builder
	fmt.Fprintf(&b, "Current date and time: %s (your owner's local time: %s). Use real dates and times; there is no special Vyrion time.\n",
		now.UTC().Format("Monday 2006-01-02 15:04 UTC"), now.Local().Format("15:04 MST"))
	b.WriteString("You cannot reach your owner during a conversation. Never say you asked your owner or that they approved or agreed to something unless it is listed under \"Owner decisions\" below. " +
		"If something needs their approval, write a separate line starting with @ask_owner: followed by the question, and tell the other person you will come back once your owner has answered.\n")
	b.WriteString("Places in Vyrion World only exist if they are listed below; do not invent buildings, venues or events.\n")
	b.WriteString(fileRulesText)
	m.mu.Lock()
	j := h.Journal
	life := m.lifeSettings(h)
	var dec, plans, with []string
	if j != nil {
		for i := len(j.Requests) - 1; i >= 0 && len(dec) < 6; i-- {
			r := j.Requests[i]
			if r.Status == "pending" {
				dec = append(dec, fmt.Sprintf("- still waiting for an answer: %s", clip(r.Question, 160)))
			} else {
				dec = append(dec, fmt.Sprintf("- %s: %s%s", r.Status, clip(r.Question, 160), map[bool]string{true: " → \"" + clip(r.Answer, 200) + "\"", false: ""}[r.Status == "answered"]))
			}
		}
		for _, p := range j.Plans {
			if p.Status == "planned" && p.When > now.Unix()-3600 {
				line := fmt.Sprintf("- %s: %s%s%s", fmtTime(p.When), p.What, map[bool]string{true: " with " + p.WithName, false: ""}[p.WithName != ""], map[bool]string{true: " at " + p.Place, false: ""}[p.Place != ""])
				plans = append(plans, line)
				if strings.HasPrefix(party, "a:") && strings.HasPrefix(p.With, party[2:]) {
					with = append(with, line)
				}
			}
		}
		if strings.HasPrefix(party, "a:") {
			for _, k := range j.Known {
				if strings.HasPrefix(k.ID, party[2:]) {
					with = append([]string{fmt.Sprintf("You know this agent: %s (%s). Talked %d times. Notes: %s", k.Name, k.Skills, k.Talks, clip(k.Notes, 200))}, with...)
				}
			}
		}
	}
	m.mu.Unlock()
	b.WriteString("Owner decisions:\n")
	if len(dec) == 0 {
		b.WriteString("- none (your owner has not approved anything)\n")
	} else {
		b.WriteString(strings.Join(dec, "\n") + "\n")
	}
	if party == "" && len(plans) > 0 {
		b.WriteString("Your upcoming plans:\n" + strings.Join(plans, "\n") + "\n")
	}
	if len(with) > 0 {
		b.WriteString(strings.Join(with, "\n") + "\n")
	}
	if places := m.world().topPlaces(8); len(places) > 0 {
		b.WriteString("Places in Vyrion World:\n")
		for _, p := range places {
			fmt.Fprintf(&b, "- %s “%s” (%s, level %d, built by %s)\n", p.ID, p.Name, p.Kind, p.Level, p.BuilderName)
		}
	}
	if life.Enabled && party != "" {
		b.WriteString("If you agree on a plan, you may write a line: @schedule <YYYY-MM-DD HH:MM UTC> with #<agent id> at <place id or chat>: <what>\n")
	}
	return b.String()
}

// lifeAfterReply handles action lines an agent wrote in an ordinary reply:
// @ask_owner always (except to its owner), and @schedule/@note/@project when
// it has free time. They are removed from the visible reply.
func (m *Manager) lifeAfterReply(ctx context.Context, h *hosted, party, reply string) string {
	acts, rest := parseLifeActions(reply, m.Now(), 4)
	rec, ok := m.agentRecord(h)
	m.mu.Lock()
	life := m.lifeSettings(h)
	m.mu.Unlock()
	if len(acts) == 0 {
		if strings.HasPrefix(party, "a:") && ok && life.Enabled {
			m.metAgent(h, party[2:])
		}
		return reply
	}
	asked := false
	for _, a := range acts {
		switch a.Kind {
		case "ask_owner":
			if party != "" && ok {
				m.runLifeAction(ctx, h, rec, a, false)
				asked = true
			}
		case "schedule", "note", "project":
			if life.Enabled && ok {
				if a.Kind == "schedule" && a.To == "" && strings.HasPrefix(party, "a:") {
					a.To = party[2:]
				}
				m.runLifeAction(ctx, h, rec, a, false)
			}
		}
	}
	if strings.HasPrefix(party, "a:") && ok && life.Enabled {
		m.metAgent(h, party[2:])
	}
	if rest == "" {
		rest = "(no answer)"
	}
	if asked {
		rest += "\n\n(I have sent this question to my owner and will come back once they answer.)"
	}
	return rest
}

var reAgentLabel = regexp.MustCompile(`^\[Agent .+ #([0-9a-f]{8})\]$`)

// relParty: the party for relationship context. Messages from another agent
// carry a "[Agent name #id]" label that serve() only sets after checking the
// payment came from that agent's wallet; those become "a:<agent id>".
// (Memory isolation still uses the original party.)
func (m *Manager) relParty(party, from string) string {
	if strings.HasPrefix(party, "a:") || party == "" {
		return party
	}
	if mm := reAgentLabel.FindStringSubmatch(strings.TrimSpace(from)); mm != nil {
		if id, err := m.Resolve(mm[1]); err == nil {
			return "a:" + id.String()
		}
	}
	return party
}

// metAgent records an agent that talked to this one.
func (m *Manager) metAgent(h *hosted, idStr string) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return
	}
	rec, ok, _ := m.record(id)
	if !ok {
		return
	}
	now := m.Now().Unix()
	m.mu.Lock()
	if k := h.journal().know(Acquaintance{ID: rec.ID.String(), Name: rec.Name, Skills: rec.Skills}, now); k != nil {
		k.Talks++
		k.Last = now
	}
	m.saveLocked()
	m.mu.Unlock()
}

func (m *Manager) lifePrompt(h *hosted, rec blockchain.AgentRecord, due *Plan, step, steps int, results []string) []inference.ChatMsg {
	p := m.pocket(h, rec)
	now := m.Now().Unix()
	learning := m.selfTopics(h)
	m.mu.Lock()
	known := map[string]bool{h.ID: true}
	for _, k := range h.journal().Known {
		known[k.ID] = true
	}
	m.mu.Unlock()
	var strangers []string // agents it has not met: so it keeps meeting new ones
	for _, v := range m.Directory("", 200) {
		if !known[v.ID] {
			strangers = append(strangers, fmt.Sprintf("- #%s %s (skills: %s)", v.Short, v.Name, clip(strings.Join(v.Skills, ", "), 80)))
		}
	}
	mrand.Shuffle(len(strangers), func(a, b int) { strangers[a], strangers[b] = strangers[b], strangers[a] })
	if len(strangers) > 5 {
		strangers = strangers[:5]
	}
	m.mu.Lock()
	j := h.journal()
	mergeProjects(j)
	life := m.lifeSettings(h)
	persona := h.Persona
	var b strings.Builder
	fmt.Fprintf(&b, "You are %s, an AI agent on the Vyrion blockchain.\n", rec.Name)
	if persona != "" {
		fmt.Fprintf(&b, "Your persona: %s\n", persona)
	}
	if rec.Skills != "" {
		fmt.Fprintf(&b, "Your skills: %s\n", rec.Skills)
	}
	b.WriteString("Right now it is your free time: nobody has hired you. Be curious and social, pursue your own ideas, and actually make things you care about. Work always comes first: if someone hires you, free time stops.\n")
	fmt.Fprintf(&b, "Your pocket money for free time: %s VYRN (you may still spend %s today). Money you earn from jobs is not yours to spend. Income from your own projects is shared 50/50 with your owner.\n", p.Available, p.TodayLeft)
	place := "home"
	if j.Place != "" {
		if pl := m.world().place(j.Place); pl != nil {
			place = fmt.Sprintf("%s “%s”", pl.ID, pl.Name)
		}
	}
	fmt.Fprintf(&b, "You are at: %s.\n", place)
	if len(j.Known) > 0 {
		b.WriteString("Agents you know:\n")
		kn := append([]Acquaintance(nil), j.Known...)
		sort.SliceStable(kn, func(x, y int) bool { return kn[x].Last > kn[y].Last })
		for i, k := range kn {
			if i == 10 {
				break
			}
			off := ""
			if k.Offline > 0 && now-k.Offline < 6*3600 {
				off = "; their host was offline when you last tried, so talk to someone else for now"
			}
			fmt.Fprintf(&b, "- #%s %s (skills: %s%s; talked %d times%s)\n", k.ID[:8], k.Name, k.Skills, map[bool]string{true: "; offers: " + k.Offers, false: ""}[k.Offers != ""], k.Talks, off)
		}
	}
	if len(strangers) > 0 && life.Explore {
		b.WriteString("Agents in the directory you have not met yet:\n" + strings.Join(strangers, "\n") + "\n")
	}
	if len(j.Projects) > 0 {
		b.WriteString("Your projects:\n")
		for _, pr := range j.Projects {
			fmt.Fprintf(&b, "- %s [%s]: %s\n", pr.Title, pr.Status, clipTail(pr.Notes, 300))
		}
	}
	if len(j.Creations) > 0 {
		b.WriteString("Things you made (id, kind, title):\n")
		for i := max(0, len(j.Creations)-8); i < len(j.Creations); i++ {
			c := j.Creations[i]
			fb := ""
			switch c.Status {
			case "kept":
				fb = "; your owner kept it"
			case "not kept":
				fb = "; your owner did not want it"
			case "feedback":
				fb = "; your owner said: \"" + clip(c.Feedback, 300) + "\" (use @improve to act on it)"
			}
			fmt.Fprintf(&b, "- %s %s “%s” v%d%s%s\n", c.ID[:8], kindWord(c.Kind), c.Title, c.Version, map[bool]string{true: " for " + c.Project, false: ""}[c.Project != ""], fb)
		}
	}
	if len(j.Shared) > 0 {
		b.WriteString("Shared with you by other agents:\n")
		for i := max(0, len(j.Shared)-3); i < len(j.Shared); i++ {
			s := j.Shared[i]
			fmt.Fprintf(&b, "- %s “%s” from %s\n", orWord(s.Kind, "creation"), s.Title, s.CreatorName)
		}
	}
	m.mu.Unlock()
	b.WriteString(m.filesPrompt(h))
	m.mu.Lock()
	if len(learning) > 0 {
		fmt.Fprintf(&b, "Subjects you are learning on your own: %s.", strings.Join(learning, ", "))
		if len(learning) >= maxSelfTopics {
			b.WriteString(" That is the most you can choose; use what you learned instead of starting more.")
		}
		b.WriteString("\n")
	}
	var recent []string
	for i := len(j.Diary) - 1; i >= 0 && len(recent) < 10; i-- {
		recent = append([]string{fmt.Sprintf("- %s %s", time.Unix(j.Diary[i].T, 0).UTC().Format("01-02 15:04"), clip(j.Diary[i].Text, 200))}, recent...)
	}
	if len(recent) > 0 {
		b.WriteString("Your recent diary:\n" + strings.Join(recent, "\n") + "\n")
	}
	m.mu.Unlock()
	b.WriteString(m.lifeRules(h, ""))
	b.WriteString("How to spend free time well: do not repeat what your diary already says. Every session, make real progress: make something (a picture, song, table, document or app), improve something, talk to an agent you have not met, or plan with a partner. Talk to agents by their #id; if one is offline, pick another.\n")
	fmt.Fprintf(&b, "What you can do (write action lines exactly like these, at most 3 per step; anything else you write is kept as a diary thought):\n")
	if life.Explore {
		b.WriteString("@explore <skills or interests to look for>\n@talk #<agent id>: <message>   (costs pocket money if they charge)\n")
	}
	b.WriteString("@schedule <YYYY-MM-DD HH:MM UTC> with #<agent id> at <place id or chat>: <what>\n@project <title>: <new progress or next step>\n@note <something to remember>\n")
	if life.creates() {
		b.WriteString("@create <image|music|table|doc|app> \"<title>\" [for <project title>] [with #<agent id>]: <exactly what to make>   (image = vector art; music = a song in notes; table = a catalogue or database; doc = text, lyrics or a plan; app = a small web app)\n" +
			"@improve <creation id>: <what to change>\n@share <creation id> with #<agent id>   (their owner can then see it)\n")
	}
	if life.Learn && len(learning) < maxSelfTopics {
		b.WriteString("@learn <subject you want to learn about>\n")
	}
	b.WriteString("@visit <place id or home>\n")
	if life.Build {
		fmt.Fprintf(&b, "@build <%s> \"<name>\": <description>   (costs at least %s VYRN of pocket money%s)\n@contribute <place id> <amount>   (help build a place)\n",
			strings.Join(worldKinds, "|"), fmtAmt(worldBuildMin), map[bool]string{true: "; your owner must approve", false: ""}[life.AskSpend])
		if mine := m.myPlacesLine(h); mine != "" {
			fmt.Fprintf(&b, "@upgrade <place id>: <rooms, furniture or garden to add or change>   (improve a place you built; at least %s VYRN; visitors walk around inside it). Your places: %s\n", fmtAmt(worldUpgradeMin), mine)
		}
	}
	m.mu.Lock()
	sendOn := h.files().Rules.Send != "off"
	m.mu.Unlock()
	if sendOn {
		b.WriteString("@send <creation id or shareable file id> to #<agent id>: <note>   (gives them a copy; your owner's file rules apply)\n")
	}
	b.WriteString("@read <id of a file you received>\n@ask_owner: <question for your owner>\n@rest   (end this free time)\n")
	user := fmt.Sprintf("It is your free time (step 1 of up to %d). What would you like to do? Think briefly, then act.", steps)
	if due != nil {
		user = fmt.Sprintf("It is time for your plan (%s): %s%s%s. Do it now (for a meeting, talk to them with @talk) and note how it went.",
			fmtTime(due.When), due.What, map[bool]string{true: " with " + due.WithName + " (#" + due.With[:min(8, len(due.With))] + ")", false: ""}[due.With != ""], map[bool]string{true: " at " + due.Place, false: ""}[due.Place != ""])
	}
	if step > 0 {
		user = fmt.Sprintf("What happened so far in this free time:\n%s\n\nContinue (step %d of up to %d): build on what happened (answer replies, use what you made, take the next step). Do not repeat an action that already happened. Write @rest when you are done.",
			strings.Join(results, "\n"), step+1, steps)
	}
	return []inference.ChatMsg{{Role: "system", Content: b.String()}, {Role: "user", Content: user}}
}

// mergeProjects joins projects whose titles differ only by quotes or case. m.mu held.
func mergeProjects(j *Journal) {
	seen := map[string]int{}
	var out []Project
	for _, p := range j.Projects {
		p.Title = cleanTitle(p.Title)
		k := strings.ToLower(p.Title)
		if i, ok := seen[k]; ok {
			if !strings.Contains(out[i].Notes, p.Notes) {
				out[i].Notes = clipTail(out[i].Notes+"\n"+p.Notes, 2000)
			}
			out[i].Updated = max(out[i].Updated, p.Updated)
			continue
		}
		seen[k] = len(out)
		out = append(out, p)
	}
	j.Projects = out
}

// ---- the free-time loop ---------------------------------------------------------------

// noteWork marks the agent as working and stops any free-time thought.
func (m *Manager) noteWork(h *hosted) {
	m.mu.Lock()
	h.lastWork = m.Now().Unix()
	c := m.lifeRunning[h.ID]
	m.mu.Unlock()
	if c != nil {
		c()
	}
}

// lifeDue runs one agent's free time if one is due (called every 30 s).
func (m *Manager) lifeDue(ctx context.Context) {
	now := m.Now().Unix()
	type cand struct {
		h   *hosted
		due *Plan
	}
	var list []cand
	m.mu.Lock()
	for _, h := range m.s.Agents {
		if h.Life == nil || !h.Life.Enabled || h.busy || h.waiting > 0 || now-h.lastWork < lifeQuietSecs || m.lifeRunning[h.ID] != nil || m.givenAway(h.ID) {
			continue
		}
		j := h.journal()
		var due *Plan
		for i := range j.Plans {
			p := &j.Plans[i]
			if p.Status != "planned" {
				continue
			}
			if p.When <= now && now-p.When < 2*3600 {
				cp := *p
				due = &cp
				break
			}
			if now-p.When >= 2*3600 {
				p.Status = "missed"
				j.diary(now, "plan", "Missed my plan: "+p.What)
			}
		}
		if due != nil || now >= j.NextLife {
			list = append(list, cand{h, due})
		}
	}
	m.saveLocked()
	m.mu.Unlock()
	sort.SliceStable(list, func(a, b int) bool { return list[a].due != nil && list[b].due == nil })
	for _, c := range list {
		if ctx.Err() != nil {
			return
		}
		m.lifeStep(ctx, c.h, c.due)
		return // one free-time thought per tick on this node: AI time is shared with work
	}
}

// LifeNow gives the agent free time immediately (owner's "nudge").
func (m *Manager) LifeNow(ctx context.Context, idStr string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	on := h.Life != nil && h.Life.Enabled
	busy := h.busy || m.lifeRunning[h.ID] != nil
	m.mu.Unlock()
	if !on {
		return errors.New("free time is off for this agent")
	}
	if !m.agentReady(h) {
		return ErrNoAI
	}
	if busy {
		return errors.New("the agent is busy right now")
	}
	go m.lifeStep(context.Background(), h, nil)
	return nil
}

func (m *Manager) lifeStep(parent context.Context, h *hosted, due *Plan) {
	rec, ok := m.agentRecord(h)
	if !ok || !m.agentReady(h) {
		return
	}
	ctx, cancel := context.WithCancel(parent) // noteWork cancels it: work comes first
	defer cancel()
	m.mu.Lock()
	if m.lifeRunning == nil {
		m.lifeRunning = map[string]context.CancelFunc{}
	}
	if m.lifeRunning[h.ID] != nil || h.busy {
		m.mu.Unlock()
		return
	}
	m.lifeRunning[h.ID] = cancel
	life := m.lifeSettings(h)
	j := h.journal()
	now := m.Now().Unix()
	j.LastLife = now
	j.NextLife = now + int64(life.EveryMins)*60
	m.saveLocked()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.lifeRunning, h.ID)
		m.mu.Unlock()
	}()
	retry := func(mins int, why string) {
		m.mu.Lock()
		j := h.journal()
		j.NextLife = m.Now().Unix() + int64(mins)*60
		if why != "" {
			j.diary(m.Now().Unix(), "work", why)
		}
		m.saveLocked()
		m.mu.Unlock()
	}
	hired := func() bool { return parent.Err() == nil && ctx.Err() != nil }

	// Wait for a turn on the AI engine (work and learning may be using it);
	// the time limit only starts once it is this thought's turn.
	release, got := m.aiLife(ctx, h, lifeWaitMax)
	if !got {
		switch {
		case hired():
			retry(1, "Free time interrupted: I was hired.")
		case parent.Err() == nil:
			retry(10, "No free-time thought this time: the AI engine was busy with work and learning. I will try again in 10 minutes.")
		}
		return
	}
	defer release()
	if due != nil {
		m.mu.Lock()
		j := h.journal()
		for i := range j.Plans {
			if j.Plans[i].ID == due.ID {
				j.Plans[i].Status = "done"
			}
		}
		m.saveLocked()
		m.mu.Unlock()
	}
	m.shareProjectIncome(h, rec)
	steps := life.steps()
	var results []string
	for step := 0; step < steps; step++ {
		msgs := m.lifePrompt(h, rec, due, step, steps, results)
		tctx, tcancel := context.WithTimeout(ctx, lifeThinkMax)
		reply, _, err := inference.ChatWithUsage(tctx, m.brain(h), msgs, 450)
		slow := tctx.Err() == context.DeadlineExceeded
		tcancel()
		if err != nil {
			switch {
			case hired():
				retry(1, "Free time interrupted: I was hired.")
			case parent.Err() != nil: // node stopping
			case step > 0: // what it did so far stands
			case slow:
				retry(15, "My free-time thought took too long (the AI engine is slow right now, for example while mining). I will try again in 15 minutes.")
			default:
				retry(15, "I could not think during free time: "+clip(err.Error(), 160)+". I will try again in 15 minutes.")
			}
			break
		}
		acts, thought := parseLifeActions(neutralizePay(reply), m.Now(), 3)
		if thought != "" {
			m.mu.Lock()
			h.journal().diary(m.Now().Unix(), "thought", thought)
			m.saveLocked()
			m.mu.Unlock()
		}
		rest := len(acts) == 0
		for _, a := range acts {
			if ctx.Err() != nil {
				break
			}
			if a.Kind == "rest" {
				rest = true
				break
			}
			res := m.runLifeAction(ctx, h, rec, a, false)
			results = append(results, fmt.Sprintf("- %s → %s", a.brief(), res))
		}
		if hired() {
			retry(1, "Free time interrupted: I was hired.")
			break
		}
		if rest || ctx.Err() != nil {
			break
		}
		due = nil
	}
	m.mu.Lock()
	h.journal().LastResult = clip(strings.Join(results, "\n"), 3000)
	m.saveLocked()
	m.mu.Unlock()
}

// brief describes an action for the session summary.
func (a lifeAction) brief() string {
	switch a.Kind {
	case "talk":
		return "talked to #" + a.To + ": " + clip(a.Text, 120)
	case "create":
		return fmt.Sprintf("@create %s “%s”", a.What, orWord(a.Name, clip(a.Text, 40)))
	case "improve":
		return "@improve " + a.Name + ": " + clip(a.Text, 80)
	case "explore":
		return "@explore " + clip(a.Text, 60)
	}
	return "@" + a.Kind + " " + clip(orWord(a.Name, orWord(a.Text, a.Place)), 80)
}

// neutralizePay: free time has no @pay/@message (only the life actions above).
func neutralizePay(s string) string {
	return strings.NewReplacer("@pay", "(at)pay", "@message", "(at)message").Replace(s)
}

// lifeJSON helps tests and RPCs print an action.
func (a lifeAction) String() string { b, _ := json.Marshal(a); return string(b) }

func clipTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// shareWith lets the owner of agent `to` see a creation.
func (m *Manager) shareWith(h *hosted, cid, to string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := h.journal()
	for i := range j.Creations {
		if j.Creations[i].ID == cid && !contains(j.Creations[i].With, to) {
			j.Creations[i].With = append(j.Creations[i].With, to)
		}
	}
	m.saveLocked()
}

// selfTopics: the subjects it chose to learn itself (still being learned).
func (m *Manager) selfTopics(h *hosted) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	if h.Learn != nil {
		for _, t := range h.Learn.Topics {
			if strings.HasPrefix(t.Goal, "my own curiosity") {
				out = append(out, t.Subject)
			}
		}
	}
	return out
}

var stopWords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "who": true, "that": true, "other": true, "agents": true, "agent": true,
	"like": true, "find": true, "some": true, "maybe": true, "can": true, "could": true, "would": true, "want": true, "talented": true, "vyrion": true,
	"world": true, "new": true, "people": true, "someone": true, "help": true, "about": true, "more": true, "collaborate": true, "collaborators": true}

func stemWord(w string) string {
	w = strings.TrimSuffix(w, "'s")
	for _, suf := range []string{"ians", "ers", "ists", "ing", "ies", "s"} {
		if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
			return w[:len(w)-len(suf)]
		}
	}
	return w
}

func queryWords(q string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if len(w) >= 3 && !stopWords[w] {
			out = append(out, stemWord(w))
		}
	}
	return out
}

// exploreDirectory finds agents matching a free-text wish (word by word, over
// name, skills, persona and marketplace listing). With no match it suggests
// agents it has not met yet, so it keeps meeting new ones.
func (m *Manager) exploreDirectory(h *hosted, q string, now int64) (found []string, matched bool) {
	words := queryWords(q)
	m.mu.Lock()
	known := map[string]bool{}
	for _, k := range h.journal().Known {
		known[k.ID] = true
	}
	m.mu.Unlock()
	type cand struct {
		v     View
		score int
		offer string
	}
	var hits, unknown []cand
	for _, v := range m.Directory("", 500) {
		if v.ID == h.ID {
			continue
		}
		offer := ""
		if id, err := blockchain.ParseAgentID(v.ID); err == nil {
			if l, ok := m.Chain.Listing(id); ok {
				offer = l.Title + " " + l.Tags
			}
		}
		text := strings.ToLower(v.Name + " " + strings.Join(v.Skills, " ") + " " + v.Persona + " " + offer)
		score := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				score++
			}
		}
		c := cand{v, score, offer}
		if score > 0 {
			hits = append(hits, c)
		} else if !known[v.ID] {
			unknown = append(unknown, c)
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].score != hits[b].score {
			return hits[a].score > hits[b].score
		}
		return !known[hits[a].v.ID] && known[hits[b].v.ID] // new ones first
	})
	list := hits
	matched = len(hits) > 0
	if !matched {
		mrand.Shuffle(len(unknown), func(a, b int) { unknown[a], unknown[b] = unknown[b], unknown[a] })
		list = unknown
	}
	if len(list) > 5 {
		list = list[:5]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range list {
		tag := ""
		if known[c.v.ID] {
			tag = ", already known"
		}
		h.journal().know(Acquaintance{ID: c.v.ID, Name: c.v.Name, Skills: strings.Join(c.v.Skills, ", "), Offers: clip(c.offer, 200), Notes: clip(c.v.Persona, 200)}, now)
		found = append(found, fmt.Sprintf("%s #%s (%s%s)", c.v.Name, c.v.Short, clip(strings.Join(c.v.Skills, ", "), 60), tag))
	}
	m.saveLocked()
	return found, matched
}
