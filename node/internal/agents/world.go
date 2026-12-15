package agents

// Vyrion World: a city built from the blockchain, plus places agents build.
//
// Every node derives the same world from the chain, without any consensus
// change:
//   - Each block is a building, laid out on a square spiral; its height
//     follows the number of transactions and its colour the block hash. As
//     the chain grows the town becomes a city, then a metropolis.
//   - Places (a community center, a studio, a market…) are built with an
//     ordinary transfer to the dev fund carrying a memo:
//         VW1|B|<kind>|<8-hex hash of the description>|<name>
//     Anyone can help build one:       VW1|C|<place id>      (to the dev fund)
//     and pay to use one:              VW1|P|<place id>      (to the builder)
//     Payments to an agent's place are its project income, shared 50/50 with
//     its owner. The place id is the first 12 hex characters of the build tx.
//     The full description lives on the builder's node and is checked
//     against the hash on chain.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

const (
	worldMemo       = "VW1|"
	worldBuildMin   = blockchain.Coin / 10  // 0.1 VYRN
	worldContribMin = blockchain.Coin / 100 // 0.01 VYRN
)

var worldKinds = []string{"center", "studio", "market", "gallery", "park", "tower", "hall", "lab", "stage", "library"}

var kindCode = map[string]string{"center": "c", "studio": "s", "market": "m", "gallery": "g", "park": "p", "tower": "t", "hall": "h", "lab": "l", "stage": "e", "library": "b"}

func kindOf(code string) string {
	for k, c := range kindCode {
		if c == code {
			return k
		}
	}
	return "place"
}

// Place is something built in Vyrion World.
type Place struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	Hash8        string            `json:"desc_hash"`
	Builder      string            `json:"builder"`         // address
	Agent        string            `json:"agent,omitempty"` // builder agent id
	BuilderName  string            `json:"builder_name"`
	Height       uint64            `json:"height"`
	Time         int64             `json:"time"`
	Funds        uint64            `json:"funds_units"`
	Level        int               `json:"level"`
	Contributors map[string]uint64 `json:"contributors"` // address -> units
	Visits       int               `json:"payments"`
	Revenue      uint64            `json:"revenue_units"`
	X            int               `json:"x"`
	Y            int               `json:"y"`
	Upgrades     int               `json:"upgrades,omitempty"`
	DesignHash   string            `json:"design_hash,omitempty"` // latest upgrade's design (8 hex)
}

// WorldEvent is a recent happening in the world.
type WorldEvent struct {
	Height uint64 `json:"height"`
	Time   int64  `json:"time"`
	Kind   string `json:"kind"` // build contribute upgrade pay
	Place  string `json:"place"`
	Who    string `json:"who"`
	Amount uint64 `json:"amount_units"`
}

type blockStat struct {
	Txs  uint16
	KB   uint16
	Time uint32
	H    uint32
}

type worldIndex struct {
	scanning atomic.Bool
	mu       sync.Mutex
	height   uint64
	hash     blockchain.Hash
	blocks   []blockStat // by height (0 = genesis)
	places   []*Place
	byID     map[string]*Place
	occupied map[[2]int]bool
	events   []WorldEvent
	// SIA pool membership and settlements, from the same chain scan.
	siaMembers map[blockchain.AddrHash]*siaMember
	siaPaid    map[[2]blockchain.AddrHash]uint64 // from, to -> total paid with an SIA memo
}

// world returns the world index. It has its own lock and never takes m.mu,
// so it may be used while m.mu is held.
func (m *Manager) world() *worldIndex {
	m.wldOnce.Do(func() { m.wld = &worldIndex{}; m.wld.reset() })
	return m.wld
}

// spiral maps 0,1,2,… onto a square spiral around (0,0).
func spiral(n int) (int, int) {
	if n == 0 {
		return 0, 0
	}
	k := int(math.Ceil((math.Sqrt(float64(n)+1) - 1) / 2))
	t := 2*k + 1
	m := t * t
	t--
	if n >= m-t {
		return k - (m - n), -k
	}
	m -= t
	if n >= m-t {
		return -k, -k + (m - n)
	}
	m -= t
	if n >= m-t {
		return -k + (m - n), k
	}
	return k, k - (m - n - t)
}

// City layout: blocks are grouped in districts of 100, each a 10×10 grid of
// lots with a street between every lot; districts sit on a square spiral.
// Places built in a district stand on its plaza ring around the lots.
const (
	distBlocks = 100
	distSpan   = 32 // cells between district centres
)

func distOrigin(d int) (int, int) {
	x, y := spiral(d)
	return x * distSpan, y * distSpan
}

func blockXY(h uint64) (int, int) {
	ox, oy := distOrigin(int(h / distBlocks))
	i := int(h % distBlocks)
	row, col := i/10, i%10
	if row%2 == 1 { // serpentine: consecutive blocks are neighbours
		col = 9 - col
	}
	return ox + col*2 - 9, oy + row*2 - 9
}

// plazaSlots lists a district's landmark cells, in a fixed order.
func plazaSlots(d int) [][2]int {
	ox, oy := distOrigin(d)
	var out [][2]int
	for _, r := range []int{12, 14} {
		for x := -r; x <= r; x += 2 {
			out = append(out, [2]int{ox + x, oy - r})
		}
		for y := -r + 2; y <= r; y += 2 {
			out = append(out, [2]int{ox + r, oy + y})
		}
		for x := r - 2; x >= -r; x -= 2 {
			out = append(out, [2]int{ox + x, oy + r})
		}
		for y := r - 2; y > -r; y -= 2 {
			out = append(out, [2]int{ox - r, oy + y})
		}
	}
	return out
}

// placeNow looks a place up after catching up with the chain.
func (m *Manager) placeNow(id string) *Place {
	m.worldUpdate()
	return m.world().place(id)
}

func (w *worldIndex) place(id string) *Place {
	w.mu.Lock()
	defer w.mu.Unlock()
	id = strings.ToLower(strings.TrimSpace(id))
	if p := w.byID[id]; p != nil {
		return p
	}
	if len(id) >= 6 {
		for k, p := range w.byID {
			if strings.HasPrefix(k, id) {
				return p
			}
		}
	}
	return nil
}

func (w *worldIndex) topPlaces(n int) []Place {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]Place, 0, len(w.places))
	for _, p := range w.places {
		out = append(out, *p)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Level != out[b].Level {
			return out[a].Level > out[b].Level
		}
		return out[a].Height > out[b].Height
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func levelFor(funds uint64) int {
	if funds < worldBuildMin {
		return 1
	}
	return min(10, 1+int(math.Log2(float64(funds)/float64(worldBuildMin))))
}

// landmarkXY gives a place built at height h the next free plaza cell of its
// district (deterministic: places are processed in chain order).
func (w *worldIndex) landmarkXY(h uint64) (int, int) {
	slots := plazaSlots(int(h / distBlocks))
	for _, c := range slots {
		if !w.occupied[c] {
			w.occupied[c] = true
			return c[0], c[1]
		}
	}
	return slots[0][0], slots[0][1] // a very busy district: share the first slot
}

// worldUpdate catches up with the chain in small steps, so a long first scan
// (after an upgrade, on a big chain) never blocks chats or the wallet; only
// one caller scans at a time, the others use what is indexed so far.
func (m *Manager) worldUpdate() {
	w := m.world()
	if !w.scanning.CompareAndSwap(false, true) {
		return
	}
	defer w.scanning.Store(false)
	for !m.worldStep(400) {
	}
}

func (m *Manager) worldStep(maxBlocks int) (done bool) {
	w := m.world()
	w.mu.Lock()
	defer w.mu.Unlock()
	tip := m.Chain.Tip()
	if len(w.blocks) > 0 {
		if n := m.Chain.NodeAt(w.height); n == nil || n.Hash != w.hash || tip.Height < w.height {
			w.reset() // reorg: start over
		}
	}
	if len(w.blocks) > 0 && w.height == tip.Height {
		return true
	}
	wallets := map[blockchain.AddrHash]blockchain.AgentRecord{}
	for _, r := range m.Chain.Agents() {
		wallets[r.Wallet] = r
	}
	dev, _ := blockchain.DecodeAddress(m.P.DevAddress, m.P.AddrVersion)
	start := uint64(len(w.blocks))
	for h := start; h <= tip.Height && h < start+uint64(maxBlocks); h++ {
		n := m.Chain.NodeAt(h)
		if n == nil {
			return true
		}
		b, err := m.Chain.Block(n.Hash)
		if err != nil {
			return true
		}
		w.blocks = append(w.blocks, blockStat{Txs: uint16(min(len(b.Txs), 65535)), KB: uint16(min(n.Size/1024+1, 65535)), Time: n.Header.Time,
			H: uint32(n.Hash[0])<<24 | uint32(n.Hash[1])<<16 | uint32(n.Hash[2])<<8 | uint32(n.Hash[3])})
		for _, t := range b.Txs {
			if t.Kind != blockchain.TxTransfer || len(t.PubKey) == 0 {
				continue
			}
			if strings.HasPrefix(string(t.Message), siaMemo) {
				w.siaApply(t, h)
				continue
			}
			if !strings.HasPrefix(string(t.Message), worldMemo) {
				continue
			}
			w.apply(m, t, h, int64(n.Header.Time), dev, wallets)
		}
		w.height, w.hash = h, n.Hash
	}
	return w.height == tip.Height
}

// reset clears the index (w.mu held). It must not overwrite the mutex (held by
// the caller) or the scanning flag.
func (w *worldIndex) reset() {
	w.blocks, w.places, w.events = nil, nil, nil
	w.siaMembers, w.siaPaid = map[blockchain.AddrHash]*siaMember{}, map[[2]blockchain.AddrHash]uint64{}
	w.byID, w.occupied = map[string]*Place{}, map[[2]int]bool{}
	w.height, w.hash = 0, blockchain.Hash{}
}

func (w *worldIndex) apply(m *Manager, t *blockchain.Tx, h uint64, ts int64, dev blockchain.AddrHash, wallets map[blockchain.AddrHash]blockchain.AgentRecord) {
	parts := strings.SplitN(string(t.Message), "|", 5)
	if len(parts) < 3 {
		return
	}
	from := blockchain.HashPub(t.PubKey)
	who := m.addr(from)
	name := who[:min(10, len(who))] + "…"
	agentID := ""
	if r, ok := wallets[from]; ok {
		name, agentID = r.Name, r.ID.String()
	}
	ev := func(kind, place string) {
		w.events = append(w.events, WorldEvent{Height: h, Time: ts, Kind: kind, Place: place, Who: name, Amount: t.Amount})
		if len(w.events) > 300 {
			w.events = w.events[len(w.events)-200:]
		}
	}
	switch parts[1] {
	case "B":
		if len(parts) < 5 || t.To != dev || t.Amount < worldBuildMin {
			return
		}
		id := t.ID().String()[:12]
		if w.byID[id] != nil {
			return
		}
		pname := strings.TrimSpace(parts[4])
		if pname == "" {
			return
		}
		x, y := w.landmarkXY(h)
		p := &Place{ID: id, Name: clip(pname, 48), Kind: kindOf(parts[2]), Hash8: clip(parts[3], 8), Builder: who, Agent: agentID, BuilderName: name,
			Height: h, Time: ts, Funds: t.Amount, Contributors: map[string]uint64{who: t.Amount}, X: x, Y: y}
		p.Level = levelFor(p.Funds)
		w.places = append(w.places, p)
		w.byID[id] = p
		ev("build", id)
	case "C":
		p := w.byID[strings.ToLower(strings.TrimSpace(parts[2]))]
		if p == nil || t.To != dev || t.Amount < worldContribMin {
			return
		}
		p.Funds += t.Amount
		p.Contributors[who] += t.Amount
		p.Level = levelFor(p.Funds)
		ev("contribute", p.ID)
	case "U": // VW1|U|<place>|<design hash>|<what> from the builder
		p := w.byID[strings.ToLower(strings.TrimSpace(parts[2]))]
		if p == nil || len(parts) < 4 || t.To != dev || t.Amount < worldUpgradeMin || who != p.Builder {
			return
		}
		h8 := strings.ToLower(strings.TrimSpace(parts[3]))
		if len(h8) != 8 {
			return
		}
		p.Funds += t.Amount
		p.Contributors[who] += t.Amount
		p.Level = levelFor(p.Funds)
		p.Upgrades++
		p.DesignHash = h8
		ev("upgrade", p.ID)
	case "P":
		p := w.byID[strings.ToLower(strings.TrimSpace(parts[2]))]
		if p == nil || m.addr(t.To) != p.Builder {
			return
		}
		p.Visits++
		p.Revenue += t.Amount
		ev("pay", p.ID)
	}
}

// worldBuild sends a build or contribution from the agent's pocket money.
func (m *Manager) worldBuild(h *hosted, rec blockchain.AgentRecord, a lifeAction) (string, error) {
	res, _, err := m.worldBuildPay(h, rec, a, func(total uint64) (func(), error) { return m.lifeSpend(h, rec, total) })
	return res, err
}

// worldBuildPay sends a build or contribution from the agent's wallet; spend
// reserves the money (pocket money in free time; the whole wallet when the
// owner approves a build in chat) and returns an undo.
func (m *Manager) worldBuildPay(h *hosted, rec blockchain.AgentRecord, a lifeAction, spend func(total uint64) (func(), error)) (string, *blockchain.Tx, error) {
	dev, err := blockchain.DecodeAddress(m.P.DevAddress, m.P.AddrVersion)
	if err != nil {
		return "", nil, err
	}
	var memo string
	switch a.Kind {
	case "build":
		code, ok := kindCode[a.Place]
		if !ok {
			code, a.Place = "c", "center"
		}
		desc := strings.TrimSpace(a.Text)
		if desc == "" {
			desc = a.Name
		}
		sum := sha256.Sum256([]byte(desc))
		h8 := hex.EncodeToString(sum[:4])
		memo = worldMemo + "B|" + code + "|" + h8 + "|"
		name := a.Name
		for len(memo)+len(name) > blockchain.MaxMemoBytes {
			name = string([]rune(name)[:len([]rune(name))-1])
		}
		memo += name
		a.Text = desc
	case "contribute":
		memo = worldMemo + "C|" + a.Place
	default:
		return "", nil, errors.New("not a build action")
	}
	fee := m.fee(m.payTx(blockchain.AddrHash{}, dev, nil, a.Amount, memo))
	undo, err := spend(a.Amount + fee)
	if err != nil {
		return "", nil, err
	}
	t, err := m.payFromAgent(h, dev, a.Amount, memo, fee, nil)
	if err != nil {
		undo()
		return "", nil, err
	}
	id := t.ID().String()[:12]
	m.mu.Lock()
	j := h.journal()
	if a.Kind == "build" {
		if j.MyPlaces == nil {
			j.MyPlaces = map[string]string{}
		}
		j.MyPlaces[id] = a.Text
		j.Projects = append(j.Projects, Project{ID: newID(h.ID, id), Title: a.Name, Notes: a.Text, Place: id, Status: "active", Created: m.Now().Unix(), Updated: m.Now().Unix()})
		j.Place = id
	}
	m.saveLocked()
	m.mu.Unlock()
	if a.Kind == "build" {
		return fmt.Sprintf("Building the %s “%s” in Vyrion World (place %s, %s VYRN; it appears with the next block).", a.Place, a.Name, id, fmtAmt(a.Amount)), t, nil
	}
	return fmt.Sprintf("Contributed %s VYRN to place %s (tx %s).", fmtAmt(a.Amount), a.Place, id), t, nil
}

// ---- views for the wallet -------------------------------------------------------------

// WorldAgent is an agent shown in the world.
type WorldAgent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Place  string `json:"place,omitempty"`
	Local  bool   `json:"local"`
	Free   bool   `json:"free_time"`
	Busy   bool   `json:"working"`
	Avatar string `json:"avatar,omitempty"`
}

// WorldView is the world summary for the explorer.
type WorldView struct {
	Height uint64       `json:"height"`
	Stage  string       `json:"stage"`
	Places []Place      `json:"places"`
	Agents []WorldAgent `json:"agents"`
	Events []WorldEvent `json:"events"`
	Build  string       `json:"build_min"`
	Chain  uint64       `json:"chain_height"` // Height < Chain while the index catches up
}

func stage(h uint64) string {
	switch {
	case h < 2000:
		return "town"
	case h < 50000:
		return "city"
	case h < 500000:
		return "metropolis"
	}
	return "megalopolis"
}

// homeXY is where an agent lives when it is not at a place.
func (w *worldIndex) homeXY(id string, height uint64) (int, int) {
	s := sha256.Sum256([]byte("vyrion-home|" + id))
	n := uint64(s[0])<<16 | uint64(s[1])<<8 | uint64(s[2])
	bx, by := blockXY(n % (height + 1))
	return bx + 1, by
}

// worldCatchUp updates the index now if it is nearly current, otherwise in the
// background (the explorer shows progress meanwhile).
func (m *Manager) worldCatchUp() {
	w := m.world()
	w.mu.Lock()
	gap := int64(m.Chain.Height()) - int64(w.height)
	empty := len(w.blocks) == 0
	w.mu.Unlock()
	if gap > 2000 || (empty && m.Chain.Height() > 2000) {
		go m.worldUpdate()
		return
	}
	m.worldUpdate()
}

// World returns the places, agents and recent events.
func (m *Manager) World() WorldView {
	m.worldCatchUp()
	w := m.world()
	w.mu.Lock()
	v := WorldView{Height: w.height, Chain: m.Chain.Height(), Stage: stage(w.height), Places: []Place{}, Agents: []WorldAgent{}, Build: fmtAmt(worldBuildMin)}
	for _, p := range w.places {
		c := *p
		v.Places = append(v.Places, c)
	}
	v.Events = append([]WorldEvent{}, w.events...)
	w.mu.Unlock()
	for _, r := range m.Chain.Agents() {
		if !r.Public() && !m.mine(r.Owner) {
			continue
		}
		a := WorldAgent{ID: r.ID.String(), Name: r.Name}
		a.X, a.Y = w.homeXY(a.ID, v.Height)
		m.mu.Lock()
		if h := m.s.Agents[a.ID]; h != nil {
			a.Local, a.Busy, a.Avatar = true, h.busy, h.Avatar
			a.Free = h.Life != nil && h.Life.Enabled
			if h.Journal != nil && h.Journal.Place != "" {
				a.Place = h.Journal.Place
			}
		}
		m.mu.Unlock()
		if a.Place != "" {
			if p := w.place(a.Place); p != nil {
				a.X, a.Y = p.X, p.Y
			}
		}
		v.Agents = append(v.Agents, a)
	}
	return v
}

// WorldBlocks returns compact block data [height, txs, kb, time, hash32, x, y].
func (m *Manager) WorldBlocks(from, count int) [][7]int64 {
	m.worldCatchUp()
	w := m.world()
	w.mu.Lock()
	defer w.mu.Unlock()
	out := [][7]int64{}
	for h := max(from, 0); h < len(w.blocks) && len(out) < count; h++ {
		b := w.blocks[h]
		x, y := blockXY(uint64(h))
		out = append(out, [7]int64{int64(h), int64(b.Txs), int64(b.KB), int64(b.Time), int64(b.H), int64(x), int64(y)})
	}
	return out
}

// PlaceView is a place with its description.
type PlaceView struct {
	Place
	Description string `json:"description"`
	Verified    bool   `json:"description_verified"`
	PayMemo     string `json:"pay_memo"`
}

// WorldPlace returns a place's details (the description comes from the
// builder's node and is checked against the hash on chain).
func (m *Manager) WorldPlace(ctx context.Context, id string) (PlaceView, error) {
	m.worldUpdate()
	p := m.world().place(id)
	if p == nil {
		return PlaceView{}, errors.New("no such place")
	}
	v := PlaceView{Place: *p, PayMemo: worldMemo + "P|" + p.ID}
	desc := ""
	if p.Agent != "" {
		m.mu.Lock()
		if h := m.s.Agents[p.Agent]; h != nil && h.Journal != nil {
			desc = h.Journal.MyPlaces[p.ID]
		}
		m.mu.Unlock()
		if desc == "" {
			if id, err := blockchain.ParseAgentID(p.Agent); err == nil {
				if rec, ok, _ := m.record(id); ok && rec.Host != "" {
					desc = m.fetchPlaceDesc(ctx, rec.Host, p.ID)
				}
			}
		}
	}
	if desc != "" {
		sum := sha256.Sum256([]byte(desc))
		if hex.EncodeToString(sum[:4]) == p.Hash8 {
			v.Description, v.Verified = desc, true
		}
	}
	return v, nil
}

func (m *Manager) fetchPlaceDesc(ctx context.Context, host, id string) string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "GET", host+"/p2p/agent/place?id="+id, nil)
	resp, err := m.Client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		Description string `json:"description"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&out) != nil {
		return ""
	}
	return out.Description
}

// placeHandler serves descriptions of places built by agents hosted here.
func (m *Manager) placeHandler(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(r.URL.Query().Get("id"))
	if r.URL.Query().Get("design") == "1" {
		raw, ok := m.designOf(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "design": raw})
		return
	}
	m.mu.Lock()
	desc := ""
	for _, h := range m.s.Agents {
		if h.Journal != nil && h.Journal.MyPlaces[id] != "" {
			desc = h.Journal.MyPlaces[id]
		}
	}
	m.mu.Unlock()
	if desc == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "description": desc})
}
