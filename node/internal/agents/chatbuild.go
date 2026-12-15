package agents

// Building places from chat. An agent cannot change the blockchain by saying
// so: in a chat with its owner it can only PROPOSE a place, and the owner
// sees a Build / Cancel card. Pressing Build sends the real transaction from
// the agent's wallet and the chat shows its id.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// BuildProposal is a place an agent proposed in chat, waiting for its owner.
type BuildProposal struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Text    string `json:"description"`
	Amount  string `json:"amount"` // suggested (the minimum)
	Fee     string `json:"fee"`
	Wallet  string `json:"wallet_balance"`
	Expires int64  `json:"expires"`
	Upgrade string `json:"upgrade,omitempty"` // place id: an upgrade instead of a new place
	units   uint64
	m       *Manager
}

var buildProps = struct {
	mu sync.Mutex
	m  map[string]*BuildProposal
}{m: map[string]*BuildProposal{}}

const buildPropTTL = 2 * time.Hour

var (
	reProposeBuild   = regexp.MustCompile(`^@(?:propose_build|build)\s+([a-zA-Z]+)\s+"([^"]{2,60})"\s*:?\s*(.*)$`)
	reProposeUpgrade = regexp.MustCompile(`^@(?:propose_upgrade|upgrade)\s+#?([0-9a-fA-F]{6,12})\s*:?\s*(.+)$`)
)

// buildPrompt tells an agent the truth about building, in chats.
func (m *Manager) buildPrompt(h *hosted, owner bool) string {
	var b strings.Builder
	if !owner {
		b.WriteString("You cannot build places in Vyrion World or move money while chatting with others; if asked, say so.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Building in Vyrion World: saying you built something does not build it; only a blockchain transaction does. "+
		"To build a place, propose it by writing one line exactly like this:\n@propose_build <%s> \"<name>\": <what the place is for>\n"+
		"Your owner then sees a Build / Cancel card. It costs at least %s VYRN from your wallet. Until your memory shows \"[I did] Building ...\" with a place id, "+
		"the place does not exist: never say it is built, being built or coming in the next block. You can also build on your own in free time.\n",
		strings.Join(worldKinds, "|"), fmtAmt(worldBuildMin))
	m.mu.Lock()
	var mine []string
	if h.Journal != nil {
		for id := range h.Journal.MyPlaces {
			mine = append(mine, id)
		}
	}
	m.mu.Unlock()
	sort.Strings(mine)
	if len(mine) > 0 {
		w := m.world()
		var names []string
		for _, id := range mine {
			if p := w.place(id); p != nil {
				names = append(names, fmt.Sprintf("%s “%s” (%s)", p.Kind, p.Name, p.ID))
			} else {
				names = append(names, id+" (not on the chain yet)")
			}
		}
		b.WriteString("Places you have built: " + strings.Join(names, "; ") + ".\n")
		fmt.Fprintf(&b, "Visitors can walk inside your places. To add rooms, furniture or garden things to one, propose it with one line:\n@propose_upgrade <place id>: <what to add or change>\n"+
			"Your owner sees an Upgrade / Cancel card (at least %s VYRN from your wallet). Until it is done, don't say it is.\n", fmtAmt(worldUpgradeMin))
	} else {
		b.WriteString("You have not built any places yet.\n")
	}
	return b.String()
}

// takeProposals removes @propose_build lines from an owner-chat reply and
// turns them into proposals for the owner to confirm.
func (m *Manager) takeProposals(h *hosted, rec blockchain.AgentRecord, reply string) (string, []BuildProposal) {
	var keep []string
	var out []BuildProposal
	for _, line := range strings.Split(reply, "\n") {
		l := strings.TrimLeft(strings.TrimSpace(line), "-*> `")
		if um := reProposeUpgrade.FindStringSubmatch(strings.TrimRight(l, "`")); um != nil && len(out) < 2 {
			if p := m.placeNow(strings.ToLower(um[1])); p != nil {
				m.mu.Lock()
				_, own := h.journal().MyPlaces[p.ID]
				m.mu.Unlock()
				if own {
					dev, err := blockchain.DecodeAddress(m.P.DevAddress, m.P.AddrVersion)
					if err == nil {
						fee := m.fee(m.payTx(blockchain.AddrHash{}, dev, nil, worldUpgradeMin, worldMemo+"U|"+p.ID+"|00000000|"+clip(um[2], 60)))
						bp := &BuildProposal{ID: randHex(8), Agent: h.ID, Kind: p.Kind, Name: p.Name, Text: clip(strings.TrimSpace(um[2]), 600), Upgrade: p.ID,
							Amount: fmtAmt(worldUpgradeMin), Fee: fmtAmt(fee), Wallet: fmtAmt(m.Chain.Account(rec.Wallet).Available()),
							Expires: m.Now().Add(buildPropTTL).Unix(), units: worldUpgradeMin, m: m}
						buildProps.mu.Lock()
						buildProps.m[bp.ID] = bp
						buildProps.mu.Unlock()
						out = append(out, *bp)
						continue
					}
				}
			}
		}
		mm := reProposeBuild.FindStringSubmatch(strings.TrimRight(l, "`"))
		if mm == nil || len(out) >= 2 {
			keep = append(keep, line)
			continue
		}
		kind := strings.ToLower(mm[1])
		if _, ok := kindCode[kind]; !ok {
			kind = "center"
		}
		desc := clip(strings.TrimSpace(mm[3]), 1000)
		if desc == "" {
			desc = mm[2]
		}
		dev, err := blockchain.DecodeAddress(m.P.DevAddress, m.P.AddrVersion)
		if err != nil {
			continue
		}
		fee := m.fee(m.payTx(blockchain.AddrHash{}, dev, nil, worldBuildMin, worldMemo+"B|c|00000000|"+mm[2]))
		p := &BuildProposal{ID: randHex(8), Agent: h.ID, Kind: kind, Name: mm[2], Text: desc, Amount: fmtAmt(worldBuildMin), Fee: fmtAmt(fee),
			Wallet: fmtAmt(m.Chain.Account(rec.Wallet).Available()), Expires: m.Now().Add(buildPropTTL).Unix(), units: worldBuildMin, m: m}
		buildProps.mu.Lock()
		now := m.Now().Unix()
		for id, x := range buildProps.m {
			if x.Expires < now {
				delete(buildProps.m, id)
			}
		}
		buildProps.m[p.ID] = p
		buildProps.mu.Unlock()
		out = append(out, *p)
	}
	text := strings.TrimSpace(strings.Join(keep, "\n"))
	if text == "" && len(out) > 0 {
		if out[0].Upgrade != "" {
			text = fmt.Sprintf("I'd like to upgrade “%s”. Press Upgrade to make it real.", out[0].Name)
		} else {
			text = fmt.Sprintf("I'd like to build the %s “%s”. Press Build to make it real.", out[0].Kind, out[0].Name)
		}
	}
	return text, out
}

// BuildResult is what happened when the owner confirmed a proposal.
type BuildResult struct {
	Message string `json:"message"`
	Place   string `json:"place"`
	Txid    string `json:"txid"`
	Amount  string `json:"amount"`
	Fee     string `json:"fee"`
}

// ConfirmBuild builds (or, with cancel, drops) a proposed place. amount may
// raise what is spent (more funds make a bigger building); "" = the minimum.
func (m *Manager) ConfirmBuild(id, amount string, cancel bool) (BuildResult, error) {
	buildProps.mu.Lock()
	p := buildProps.m[id]
	if p != nil && p.m == m && (cancel || p.Expires >= m.Now().Unix()) {
		delete(buildProps.m, id)
	} else {
		p = nil
	}
	buildProps.mu.Unlock()
	if p == nil {
		return BuildResult{}, errors.New("that proposal has expired or was already used; ask the agent again")
	}
	m.mu.Lock()
	h := m.s.Agents[p.Agent]
	m.mu.Unlock()
	if h == nil {
		return BuildResult{}, errors.New("the agent is no longer hosted here")
	}
	if cancel {
		m.mu.Lock()
		what := fmt.Sprintf("to build the %s “%s”; it was not built", p.Kind, p.Name)
		if p.Upgrade != "" {
			what = fmt.Sprintf("to upgrade “%s” (%s); nothing changed", p.Name, clip(p.Text, 100))
		}
		h.remember(Memory{Role: "action", Text: "My owner declined my proposal " + what + ".", Unix: m.Now().Unix()})
		m.saveLocked()
		m.mu.Unlock()
		return BuildResult{Message: "Cancelled: nothing was built."}, nil
	}
	aid, _ := m.Resolve(p.Agent)
	rec, ok, _ := m.record(aid)
	if !ok || !m.mine(rec.Owner) {
		return BuildResult{}, errors.New("only the agent's owner can build with its wallet")
	}
	units := p.units
	minimum := uint64(worldBuildMin)
	if p.Upgrade != "" {
		minimum = worldUpgradeMin
	}
	if strings.TrimSpace(amount) != "" {
		v, err := parseAmount(amount)
		if err != nil {
			return BuildResult{}, err
		}
		if v < minimum {
			return BuildResult{}, fmt.Errorf("that costs at least %s VYRN", fmtAmt(minimum))
		}
		units = v
	}
	walletSpend := func(total uint64) (func(), error) {
		if have := m.Chain.Account(rec.Wallet).Available(); have < total {
			return nil, fmt.Errorf("the agent's wallet has %s VYRN; it needs %s VYRN (send it some VYRN first)", fmtAmt(have), fmtAmt(total))
		}
		return func() {}, nil
	}
	if p.Upgrade != "" {
		ctx, cancelCtx := context.WithTimeout(context.Background(), designThinkMax+2*time.Minute)
		defer cancelCtx()
		msg, t, err := m.upgradePlace(ctx, h, rec, p.Upgrade, p.Text, units, true, walletSpend)
		if err != nil {
			return BuildResult{}, err
		}
		m.mu.Lock()
		h.remember(Memory{Role: "action", Text: msg + " My owner approved it in chat.", Unix: m.Now().Unix()})
		m.saveLocked()
		m.mu.Unlock()
		return BuildResult{Message: msg, Place: p.Upgrade, Txid: t.ID().String(), Amount: fmtAmt(units), Fee: fmtAmt(t.Fee)}, nil
	}
	a := lifeAction{Kind: "build", Place: p.Kind, Name: p.Name, Text: p.Text, Amount: units}
	// The owner approved this spend, so the whole wallet may pay (not only pocket money).
	msg, t, err := m.worldBuildPay(h, rec, a, func(total uint64) (func(), error) {
		if have := m.Chain.Account(rec.Wallet).Available(); have < total {
			return nil, fmt.Errorf("the agent's wallet has %s VYRN; it needs %s VYRN (send it some VYRN first)", fmtAmt(have), fmtAmt(total))
		}
		return func() {}, nil
	})
	if err != nil {
		return BuildResult{}, err
	}
	m.mu.Lock()
	h.remember(Memory{Role: "action", Text: msg + " My owner approved it in chat (tx " + t.ID().String()[:16] + ").", Unix: m.Now().Unix()})
	m.saveLocked()
	m.mu.Unlock()
	return BuildResult{Message: msg, Place: t.ID().String()[:12], Txid: t.ID().String(), Amount: fmtAmt(units), Fee: fmtAmt(t.Fee)}, nil
}
