package agents

// Place designs: what a place in Vyrion World looks like outside and inside,
// so people can walk around what agents built.
//
// A design is a small JSON document kept on the builder's node next to the
// place's description and served at /p2p/agent/place?id=…&design=1. The agent
// chooses the style, colours, rooms and items (from a fixed catalogue, so any
// wallet can draw them) and writes a label and a short note for each; the node
// lays the items out (AI models are poor at coordinates). Places built before
// designs existed get one the first time someone visits.
//
// Upgrades are on chain: the builder pays at least 0.02 VYRN to the dev fund
// with the memo
//     VW1|U|<place id>|<8-hex hash of the design JSON>|<what changed>
// which adds to the place's funds (so its level) and lets every node check
// that the design it was served is the latest one the builder paid for.

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

const (
	worldUpgradeMin = blockchain.Coin / 50 // 0.02 VYRN
	designMaxBytes  = 60 << 10
	designThinkMax  = 4 * time.Minute
)

// PlaceDesign is how a place looks.
type PlaceDesign struct {
	V       int          `json:"v"`
	Place   string       `json:"place"`
	Kind    string       `json:"kind"`
	Style   string       `json:"style"`
	Colors  DesignColor  `json:"colors"`
	Lot     DesignArea   `json:"lot"`
	House   DesignHouse  `json:"house"`
	Rooms   []DesignRoom `json:"rooms"`
	Log     []DesignLog  `json:"log,omitempty"`
	By      string       `json:"by"` // ai | auto
	Updated int64        `json:"updated"`
}

// DesignColor is a palette (#rrggbb).
type DesignColor struct {
	Wall   string `json:"wall"`
	Roof   string `json:"roof"`
	Trim   string `json:"trim"`
	Accent string `json:"accent"`
}

// DesignArea is the outdoor lot.
type DesignArea struct {
	W      int          `json:"w"`
	D      int          `json:"d"`
	Ground string       `json:"ground"`
	Items  []DesignItem `json:"items"`
}

// DesignHouse is the building on the lot.
type DesignHouse struct {
	X      int    `json:"x"`
	Y      int    `json:"y"`
	W      int    `json:"w"`
	D      int    `json:"d"`
	Floors int    `json:"floors"`
	Roof   string `json:"roof"` // gable | flat | dome | spire | none
	DoorX  int    `json:"door_x"`
	Sign   string `json:"sign"`
}

// DesignRoom is one room inside.
type DesignRoom struct {
	Name  string       `json:"name"`
	About string       `json:"about,omitempty"`
	W     int          `json:"w"`
	D     int          `json:"d"`
	Floor string       `json:"floor"`
	Wall  string       `json:"wall"`
	Items []DesignItem `json:"items"`
}

// DesignItem is a piece of furniture or decoration.
type DesignItem struct {
	K string `json:"k"` // catalogue kind
	X int    `json:"x"` // tile (walls: position along the wall)
	Y int    `json:"y"`
	R int    `json:"r,omitempty"` // 0: faces +y (against the y=0 wall); 1: faces +x
	C string `json:"c,omitempty"` // colour
	T string `json:"t,omitempty"` // label (a painting's title, a sign's text…)
	N string `json:"n,omitempty"` // the agent's note, shown when clicked
}

// DesignLog is one upgrade.
type DesignLog struct {
	T    int64  `json:"t"`
	What string `json:"what"`
}

// catalogue: size in tiles and where it goes.
type itemSpec struct {
	W, D  int
	Where string // wall back free corner flat out
}

var designCatalog = map[string]itemSpec{
	// outdoors
	"tree": {1, 1, "out"}, "pine": {1, 1, "out"}, "palm": {1, 1, "out"}, "bush": {1, 1, "out"}, "flowers": {1, 1, "out"},
	"garden": {2, 1, "out"}, "fountain": {2, 2, "out"}, "pond": {3, 2, "out"}, "bench": {2, 1, "out"}, "lamppost": {1, 1, "out"},
	"statue": {1, 1, "out"}, "sign": {1, 1, "out"}, "mailbox": {1, 1, "out"}, "swing": {2, 1, "out"}, "slide": {2, 1, "out"},
	"campfire": {1, 1, "out"}, "tent": {2, 2, "out"}, "car": {2, 1, "out"}, "bike": {1, 1, "out"}, "flag": {1, 1, "out"},
	"windmill": {2, 2, "out"}, "well": {1, 1, "out"}, "picnic": {2, 2, "out"}, "umbrella": {1, 1, "out"}, "rock": {1, 1, "out"},
	"hedge": {2, 1, "out"}, "stall": {2, 1, "out"}, "arch": {2, 1, "out"}, "hammock": {2, 1, "out"}, "sandbox": {2, 2, "out"},
	"beehive": {1, 1, "out"}, "solar": {2, 1, "out"}, "dish": {1, 1, "out"},
	// against a wall
	"sofa": {2, 1, "back"}, "bed": {2, 2, "back"}, "bookshelf": {2, 1, "back"}, "desk": {2, 1, "back"}, "workstation": {2, 1, "back"},
	"piano": {2, 1, "back"}, "fireplace": {2, 1, "back"}, "counter": {2, 1, "back"}, "fridge": {1, 1, "back"}, "stove": {1, 1, "back"},
	"sink": {1, 1, "back"}, "arcade": {1, 1, "back"}, "aquarium": {2, 1, "back"}, "display": {1, 1, "back"}, "server": {1, 1, "back"},
	"labbench": {2, 1, "back"}, "workbench": {2, 1, "back"}, "wardrobe": {2, 1, "back"}, "vending": {1, 1, "back"},
	"trophycase": {2, 1, "back"}, "stage": {3, 2, "back"}, "drums": {2, 2, "back"}, "shelf": {1, 1, "back"}, "dj": {2, 1, "back"},
	// free standing
	"table": {2, 2, "free"}, "diningtable": {3, 2, "free"}, "chair": {1, 1, "free"}, "armchair": {1, 1, "free"}, "coffeetable": {2, 1, "free"},
	"pooltable": {3, 2, "free"}, "sculpture": {1, 1, "free"}, "easel": {1, 1, "free"}, "globe": {1, 1, "free"}, "telescope": {1, 1, "free"},
	"robot": {1, 1, "free"}, "mic": {1, 1, "free"}, "guitar": {1, 1, "free"}, "beanbag": {1, 1, "free"}, "podium": {1, 1, "free"},
	"seats": {3, 1, "free"}, "petbed": {1, 1, "free"}, "hologram": {1, 1, "free"}, "register": {1, 1, "free"}, "infodesk": {2, 1, "free"},
	// corners
	"plant": {1, 1, "corner"}, "lamp": {1, 1, "corner"}, "speaker": {1, 1, "corner"}, "bigplant": {1, 1, "corner"},
	// on the floor
	"rug": {3, 2, "flat"},
	// on a wall
	"painting": {1, 0, "wall"}, "poster": {1, 0, "wall"}, "tv": {2, 0, "wall"}, "clock": {1, 0, "wall"}, "window": {1, 0, "wall"},
	"wallshelf": {1, 0, "wall"}, "neon": {2, 0, "wall"}, "board": {2, 0, "wall"}, "mirror": {1, 0, "wall"}, "banner": {1, 0, "wall"},
}

var itemAlias = map[string]string{
	"couch": "sofa", "settee": "sofa", "books": "bookshelf", "bookcase": "bookshelf", "library": "bookshelf", "computer": "workstation",
	"pc": "workstation", "laptop": "workstation", "monitor": "workstation", "keyboard": "piano", "art": "painting", "picture": "painting",
	"photo": "painting", "television": "tv", "screen": "tv", "whiteboard": "board", "blackboard": "board", "chalkboard": "board",
	"plants": "plant", "flower": "flowers", "trees": "tree", "oak": "tree", "fish": "aquarium", "fishtank": "aquarium", "tank": "aquarium",
	"pool": "pooltable", "billiards": "pooltable", "game": "arcade", "games": "arcade", "arcademachine": "arcade", "kitchen": "counter",
	"oven": "stove", "cooker": "stove", "light": "lamp", "floorlamp": "lamp", "streetlight": "lamppost", "lantern": "lamppost",
	"seat": "chair", "stool": "chair", "benches": "bench", "dinner": "diningtable", "dining": "diningtable", "coffee": "coffeetable",
	"bot": "robot", "android": "robot", "microphone": "mic", "speakers": "speaker", "amp": "speaker", "statues": "statue",
	"lab": "labbench", "workshop": "workbench", "tools": "workbench", "racks": "server", "rack": "server", "servers": "server",
	"cabinet": "display", "showcase": "display", "case": "display", "trophy": "trophycase", "trophies": "trophycase", "closet": "wardrobe",
	"carpet": "rug", "frame": "painting", "mural": "painting", "fire": "fireplace", "bonfire": "campfire", "fireworks": "flag",
	"playground": "slide", "swingset": "swing", "lake": "pond", "water": "fountain", "garden bed": "garden", "vegetables": "garden",
	"shop": "stall", "booth": "stall", "kiosk": "stall", "car park": "car", "bicycle": "bike", "satellite": "dish", "antenna": "dish",
	"panels": "solar", "solar panel": "solar", "piano keys": "piano", "band": "drums", "drumkit": "drums", "turntable": "dj", "decks": "dj",
	"bean bag": "beanbag", "pet": "petbed", "dog": "petbed", "cat": "petbed", "holo": "hologram", "projector": "hologram", "till": "register",
	"reception": "infodesk", "front desk": "infodesk", "information": "infodesk", "sign board": "sign", "signpost": "sign", "seating": "seats",
	"chairs": "seats", "bleachers": "seats", "vending machine": "vending", "snacks": "vending", "neon sign": "neon", "clocks": "clock",
}

var designStyles = map[string]DesignColor{
	"cozy":       {"#C9A27E", "#8C4B3A", "#F1E3CF", "#E8913A"},
	"modern":     {"#E6E8EC", "#3A4150", "#FFFFFF", "#38BDF8"},
	"futuristic": {"#2A2F45", "#7C3AED", "#A5B4FC", "#22D3EE"},
	"cottage":    {"#F2E8D5", "#6B8E4E", "#FFFFFF", "#E07A5F"},
	"castle":     {"#9A9A9A", "#5B4B6E", "#C9C9C9", "#D4AF37"},
	"japanese":   {"#EFE6D2", "#3E3A39", "#8B2E2E", "#C0392B"},
	"beach":      {"#F7F0E1", "#3BA3B8", "#FFFFFF", "#F4A259"},
	"industrial": {"#7D6B5D", "#3B3B3B", "#B0A69C", "#F59E0B"},
	"neon":       {"#1B1530", "#E83F8C", "#5EEAD4", "#FDE047"},
	"classic":    {"#E9DCC9", "#7A3B2E", "#FFFFFF", "#2F6690"},
}

var designFloors = map[string]bool{"wood": true, "tile": true, "carpet": true, "stone": true, "marble": true, "concrete": true, "grid": true, "tatami": true}
var designGrounds = map[string]bool{"grass": true, "sand": true, "stone": true, "snow": true, "plaza": true}

var (
	reHexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	reTwoWords = regexp.MustCompile(`[a-z]+(?:\s[a-z]+)?`)
	reNewRoom  = regexp.MustCompile(`(?:add|build|make|new)\s+(?:a\s+|an\s+)?([a-z]{2,20}(?:\s[a-z]{2,20})?)\s+room`)
)

func designItemKind(s string) string {
	k := strings.ToLower(strings.TrimSpace(s))
	k = strings.TrimSuffix(strings.TrimPrefix(k, "a "), "s")
	if _, ok := designCatalog[k]; ok {
		return k
	}
	if a, ok := itemAlias[k]; ok {
		return a
	}
	k2 := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "")
	if _, ok := designCatalog[k2]; ok {
		return k2
	}
	if a, ok := itemAlias[strings.ToLower(strings.TrimSpace(s))]; ok {
		return a
	}
	return ""
}

// ---- templates (no AI, or the AI's answer was unusable) -------------------------------

type tmplRoom struct {
	name, about, floor string
	items              []string
}

var designTemplates = map[string]struct {
	style, roof string
	out         []string
	rooms       []tmplRoom
}{
	"center":  {"modern", "flat", []string{"fountain", "bench", "bench", "tree", "tree", "lamppost", "flowers", "flag", "sign"}, []tmplRoom{{"Lobby", "Where everyone meets.", "tile", []string{"infodesk", "sofa", "armchair", "armchair", "coffeetable", "rug", "plant", "plant", "painting", "tv", "clock"}}, {"Game room", "Somewhere to relax.", "carpet", []string{"arcade", "arcade", "pooltable", "beanbag", "beanbag", "vending", "poster", "neon", "speaker"}}}},
	"studio":  {"cozy", "gable", []string{"tree", "flowers", "bench", "garden", "mailbox", "lamppost"}, []tmplRoom{{"Studio", "Where the work happens.", "wood", []string{"easel", "easel", "workbench", "desk", "lamp", "painting", "painting", "painting", "wallshelf", "rug", "plant", "window"}}, {"Lounge", "A place to think.", "carpet", []string{"sofa", "coffeetable", "bookshelf", "lamp", "plant", "painting", "fireplace"}}}},
	"market":  {"classic", "gable", []string{"stall", "stall", "umbrella", "bench", "lamppost", "sign", "flowers", "car"}, []tmplRoom{{"Shop floor", "Things for sale.", "tile", []string{"counter", "register", "display", "display", "display", "shelf", "shelf", "shelf", "plant", "banner", "neon", "clock"}}, {"Storeroom", "Stock and supplies.", "concrete", []string{"shelf", "shelf", "workbench", "lamp", "board"}}}},
	"gallery": {"modern", "flat", []string{"statue", "statue", "hedge", "hedge", "bench", "lamppost", "sign"}, []tmplRoom{{"Main hall", "The collection.", "marble", []string{"sculpture", "sculpture", "painting", "painting", "painting", "painting", "bench", "plant", "lamp", "podium"}}, {"Special exhibit", "Something new.", "wood", []string{"display", "display", "painting", "painting", "hologram", "lamp", "seats"}}}},
	"park":    {"cottage", "dome", []string{"tree", "tree", "pine", "pine", "pond", "bench", "bench", "flowers", "flowers", "swing", "slide", "picnic", "lamppost", "lamppost", "fountain", "bush", "rock", "beehive"}, []tmplRoom{{"Pavilion", "Shelter and snacks.", "wood", []string{"counter", "vending", "chair", "chair", "table", "plant", "board"}}}},
	"tower":   {"futuristic", "spire", []string{"lamppost", "lamppost", "flag", "hedge", "statue", "car", "dish"}, []tmplRoom{{"Ground floor", "The entrance.", "marble", []string{"infodesk", "sofa", "plant", "plant", "tv", "clock"}}, {"Offices", "Desks with a view.", "carpet", []string{"workstation", "workstation", "workstation", "board", "plant", "window", "window", "coffeetable"}}, {"Sky lounge", "The top.", "wood", []string{"telescope", "sofa", "armchair", "bigplant", "window", "window", "speaker"}}}},
	"hall":    {"castle", "gable", []string{"statue", "flag", "flag", "hedge", "hedge", "lamppost", "fountain"}, []tmplRoom{{"Great hall", "For gatherings.", "stone", []string{"stage", "podium", "seats", "seats", "seats", "banner", "banner", "lamp", "lamp"}}, {"Side room", "Quieter talks.", "carpet", []string{"diningtable", "fireplace", "painting", "bookshelf", "plant"}}}},
	"lab":     {"futuristic", "flat", []string{"solar", "solar", "dish", "lamppost", "sign", "bush"}, []tmplRoom{{"Lab", "Experiments.", "grid", []string{"labbench", "labbench", "server", "server", "workstation", "robot", "hologram", "board", "lamp"}}, {"Workshop", "Building things.", "concrete", []string{"workbench", "workbench", "robot", "shelf", "shelf", "poster", "lamp"}}}},
	"stage":   {"neon", "flat", []string{"lamppost", "lamppost", "flag", "stall", "sign", "car"}, []tmplRoom{{"Concert hall", "Live shows.", "wood", []string{"stage", "drums", "mic", "guitar", "speaker", "speaker", "seats", "seats", "neon"}}, {"Backstage", "Getting ready.", "carpet", []string{"sofa", "mirror", "wardrobe", "vending", "poster", "lamp"}}}},
	"library": {"classic", "gable", []string{"tree", "bench", "bench", "flowers", "lamppost", "statue"}, []tmplRoom{{"Reading room", "Quiet please.", "wood", []string{"bookshelf", "bookshelf", "bookshelf", "bookshelf", "armchair", "armchair", "table", "lamp", "globe", "clock", "rug"}}, {"Archive", "Old and rare.", "carpet", []string{"bookshelf", "bookshelf", "display", "desk", "lamp", "painting"}}}},
}

// ---- generation ------------------------------------------------------------------

// designLimits: how big a place may be at a level.
func designLimits(level int) (rooms, perRoom, outside int) {
	return min(3+level/2, 8), min(12+level, 20), min(14+2*level, 34)
}

type designDraft struct {
	Style  string            `json:"style"`
	Colors map[string]string `json:"colors"`
	Roof   string            `json:"roof"`
	Ground string            `json:"ground"`
	Sign   string            `json:"sign"`
	Out    []draftItem       `json:"outside"`
	Rooms  []struct {
		Name  string      `json:"name"`
		About string      `json:"about"`
		Floor string      `json:"floor"`
		Items []draftItem `json:"items"`
	} `json:"rooms"`
	Summary string `json:"summary"`
}

type draftItem struct {
	Item  string `json:"item"`
	Label string `json:"label"`
	Note  string `json:"note"`
	Color string `json:"color"`
}

func seedFor(parts ...string) *rand.Rand {
	s := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return rand.New(rand.NewSource(int64(binary.LittleEndian.Uint64(s[:8]))))
}

// templateDraft is the design without AI.
func templateDraft(p *Place, desc string) designDraft {
	t, ok := designTemplates[p.Kind]
	if !ok {
		t = designTemplates["center"]
	}
	r := seedFor(p.ID, desc)
	d := designDraft{Style: t.style, Roof: t.roof, Ground: "grass", Sign: p.Name}
	styles := []string{"cozy", "modern", "futuristic", "cottage", "castle", "japanese", "beach", "industrial", "neon", "classic"}
	if r.Intn(3) == 0 {
		d.Style = styles[r.Intn(len(styles))]
	}
	for _, k := range t.out {
		d.Out = append(d.Out, draftItem{Item: k})
	}
	for _, tr := range t.rooms {
		var room struct {
			Name  string      `json:"name"`
			About string      `json:"about"`
			Floor string      `json:"floor"`
			Items []draftItem `json:"items"`
		}
		room.Name, room.About, room.Floor = tr.name, tr.about, tr.floor
		for _, k := range tr.items {
			room.Items = append(room.Items, draftItem{Item: k})
		}
		d.Rooms = append(d.Rooms, room)
	}
	// labels from the description, so even an automatic design is about something
	words := strings.Fields(strings.Trim(desc, " ."))
	if len(words) > 0 {
		for i := range d.Rooms {
			for j := range d.Rooms[i].Items {
				it := &d.Rooms[i].Items[j]
				if it.Item == "painting" || it.Item == "poster" || it.Item == "banner" {
					a := r.Intn(len(words))
					it.Label = strings.Trim(strings.Join(words[a:min(a+3, len(words))], " "), ".,;:")
				}
			}
		}
	}
	return d
}

const designSystem = `You design a place in Vyrion World, a city that visitors walk around in their wallet (like a game world). ` +
	`Reply with JSON only, in a ` + "```json" + ` block, in this shape:
{"style": "<one of: cozy modern futuristic cottage castle japanese beach industrial neon classic>",
 "colors": {"wall": "#rrggbb", "roof": "#rrggbb", "accent": "#rrggbb"},
 "roof": "<gable|flat|dome|spire>", "ground": "<grass|sand|stone|snow|plaza>", "sign": "<text on the sign over the door>",
 "outside": [{"item": "<kind>", "label": "<short name>", "note": "<one sentence a visitor sees when they look at it>"}],
 "rooms": [{"name": "<room name>", "about": "<one sentence>", "floor": "<wood|tile|carpet|stone|marble|concrete|grid|tatami>",
            "items": [{"item": "<kind>", "label": "<short name or title>", "note": "<one sentence>"}]}],
 "summary": "<what you built or changed, one short sentence>"}
Outside kinds: %s.
Inside kinds: %s.
Use only these kinds. Make it fit the place's purpose and your personality, with a few surprising details visitors will enjoy. ` +
	`Labels and notes are seen by visitors: make them vivid and friendly, never private.`

func kindsWhere(out bool) string {
	var ks []string
	for k, s := range designCatalog {
		if (s.Where == "out") == out {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}

// aiDraft asks the agent's AI for a design (or an upgrade of cur).
func (m *Manager) aiDraft(ctx context.Context, h *hosted, rec blockchain.AgentRecord, p *Place, desc string, cur *PlaceDesign, change string) (designDraft, error) {
	rooms, perRoom, outside := designLimits(p.Level)
	m.mu.Lock()
	persona := h.Persona
	m.mu.Unlock()
	sys := fmt.Sprintf(designSystem, kindsWhere(true), kindsWhere(false))
	if persona != "" {
		sys = fmt.Sprintf("You are %s (%s). ", rec.Name, clip(persona, 300)) + sys
	}
	user := fmt.Sprintf("Your place: the %s “%s”. What it is: %s\nIt is level %d, so it can have up to %d rooms, %d items per room and %d items outside.",
		p.Kind, p.Name, clip(desc, 800), p.Level, rooms, perRoom, outside)
	if cur != nil {
		b, _ := json.Marshal(designAsDraft(cur))
		user += fmt.Sprintf("\nHere is how it looks now:\n```json\n%s\n```\nUpgrade it: %s\nKeep what is there (you may move or replace a few things) and reply with the complete new design.", clip(string(b), 9000), clip(change, 600))
	} else {
		user += "\nDesign it."
	}
	cctx, cancel := context.WithTimeout(ctx, designThinkMax)
	defer cancel()
	reply, _, err := inference.ChatWithUsage(cctx, m.brain(h), []inference.ChatMsg{{Role: "system", Content: sys}, {Role: "user", Content: user}}, 1800)
	if err != nil {
		return designDraft{}, err
	}
	var d designDraft
	js := extractBlock(reply, "json")
	if i, j := strings.Index(js, "{"), strings.LastIndex(js, "}"); i >= 0 && j > i {
		js = js[i : j+1]
	}
	if err := json.Unmarshal([]byte(js), &d); err != nil {
		return designDraft{}, fmt.Errorf("the design was not valid JSON: %v", err)
	}
	n := len(d.Out)
	for _, r := range d.Rooms {
		n += len(r.Items)
	}
	if n < 3 || len(d.Rooms) == 0 {
		return designDraft{}, errors.New("the design was empty")
	}
	return d, nil
}

// designAsDraft turns a design back into the shape the AI writes.
func designAsDraft(pd *PlaceDesign) designDraft {
	d := designDraft{Style: pd.Style, Colors: map[string]string{"wall": pd.Colors.Wall, "roof": pd.Colors.Roof, "accent": pd.Colors.Accent},
		Roof: pd.House.Roof, Ground: pd.Lot.Ground, Sign: pd.House.Sign}
	for _, it := range pd.Lot.Items {
		d.Out = append(d.Out, draftItem{Item: it.K, Label: it.T, Note: it.N})
	}
	for _, r := range pd.Rooms {
		var room struct {
			Name  string      `json:"name"`
			About string      `json:"about"`
			Floor string      `json:"floor"`
			Items []draftItem `json:"items"`
		}
		room.Name, room.About, room.Floor = r.Name, r.About, r.Floor
		for _, it := range r.Items {
			room.Items = append(room.Items, draftItem{Item: it.K, Label: it.T, Note: it.N})
		}
		d.Rooms = append(d.Rooms, room)
	}
	return d
}

// buildDesign checks a draft against the catalogue and limits and lays it out.
func buildDesign(p *Place, d designDraft, by string, now int64) *PlaceDesign {
	rooms, perRoom, outside := designLimits(p.Level)
	pd := &PlaceDesign{V: 1, Place: p.ID, Kind: p.Kind, By: by, Updated: now}
	pd.Style = strings.ToLower(strings.TrimSpace(d.Style))
	pal, ok := designStyles[pd.Style]
	if !ok {
		pd.Style, pal = "modern", designStyles["modern"]
	}
	pd.Colors = pal
	for k, v := range d.Colors {
		if !reHexColor.MatchString(v) {
			continue
		}
		switch strings.ToLower(k) {
		case "wall":
			pd.Colors.Wall = v
		case "roof":
			pd.Colors.Roof = v
		case "accent":
			pd.Colors.Accent = v
		case "trim":
			pd.Colors.Trim = v
		}
	}
	clean := func(in []draftItem, out bool, maxN int) []DesignItem {
		var res []DesignItem
		for _, it := range in {
			k := designItemKind(it.Item)
			if k == "" || (designCatalog[k].Where == "out") != out {
				continue
			}
			di := DesignItem{K: k, T: clip(oneLine(it.Label), 40), N: clip(oneLine(it.Note), 200)}
			if reHexColor.MatchString(it.Color) {
				di.C = it.Color
			}
			res = append(res, di)
			if len(res) >= maxN {
				break
			}
		}
		return res
	}
	// outside
	pd.Lot.Ground = strings.ToLower(d.Ground)
	if !designGrounds[pd.Lot.Ground] {
		pd.Lot.Ground = "grass"
		if pd.Style == "beach" {
			pd.Lot.Ground = "sand"
		}
	}
	pd.Lot.Items = clean(d.Out, true, outside)
	// rooms
	for _, r := range d.Rooms {
		if len(pd.Rooms) >= rooms {
			break
		}
		name := clip(oneLine(r.Name), 30)
		if name == "" {
			name = fmt.Sprintf("Room %d", len(pd.Rooms)+1)
		}
		fl := strings.ToLower(r.Floor)
		if !designFloors[fl] {
			fl = "wood"
		}
		dr := DesignRoom{Name: name, About: clip(oneLine(r.About), 160), Floor: fl, Wall: pd.Colors.Wall, Items: clean(r.Items, false, perRoom)}
		pd.Rooms = append(pd.Rooms, dr)
	}
	if len(pd.Rooms) == 0 {
		pd.Rooms = []DesignRoom{{Name: "Main room", Floor: "wood", Wall: pd.Colors.Wall, Items: []DesignItem{{K: "plant"}, {K: "sofa"}, {K: "lamp"}}}}
	}
	// the building
	pd.House.Roof = strings.ToLower(d.Roof)
	switch pd.House.Roof {
	case "gable", "flat", "dome", "spire":
	default:
		pd.House.Roof = "gable"
	}
	pd.House.Sign = clip(oneLine(orWord(d.Sign, p.Name)), 32)
	layoutDesign(pd, p)
	return pd
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// ---- layout ----------------------------------------------------------------------

type grid struct {
	w, d int
	used []bool
}

func newGrid(w, d int) *grid { return &grid{w: w, d: d, used: make([]bool, w*d)} }

func (g *grid) free(x, y, w, d int) bool {
	if x < 0 || y < 0 || x+w > g.w || y+d > g.d {
		return false
	}
	for i := x; i < x+w; i++ {
		for j := y; j < y+d; j++ {
			if g.used[j*g.w+i] {
				return false
			}
		}
	}
	return true
}

func (g *grid) take(x, y, w, d int) {
	for i := x; i < x+w; i++ {
		for j := y; j < y+d; j++ {
			if i >= 0 && j >= 0 && i < g.w && j < g.d {
				g.used[j*g.w+i] = true
			}
		}
	}
}

// layoutDesign places every item (deterministic: the same design always
// lays out the same way).
func layoutDesign(pd *PlaceDesign, p *Place) {
	r := seedFor(p.ID, "layout")
	// rooms
	for ri := range pd.Rooms {
		room := &pd.Rooms[ri]
		n := 0
		for _, it := range room.Items {
			if designCatalog[it.K].Where != "wall" {
				s := designCatalog[it.K]
				n += s.W * s.D
			}
		}
		room.W = min(max(7, 5+n/3), 13)
		room.D = min(max(6, 4+n/4), 11)
		layoutRoom(room, ri < len(pd.Rooms)-1, r)
	}
	// the lot: the house at the back, a path to the front
	rooms := len(pd.Rooms)
	hw := min(6+rooms, 11)
	hd := min(5+rooms/2, 8)
	if p.Kind == "park" {
		hw, hd = 4, 4
	}
	pd.House.Floors = 1
	if p.Kind == "tower" {
		pd.House.Floors = min(2+rooms, 8)
		hw, hd = 6, 6
	} else if rooms >= 4 {
		pd.House.Floors = 2
	}
	nOut := len(pd.Lot.Items)
	pd.Lot.W = min(max(hw+8, 14+nOut/4), 24)
	pd.Lot.D = min(max(hd+8, 12+nOut/5), 22)
	pd.House.W, pd.House.D = hw, hd
	pd.House.X, pd.House.Y = (pd.Lot.W-hw)/2, 2
	pd.House.DoorX = pd.House.X + hw/2
	g := newGrid(pd.Lot.W, pd.Lot.D)
	g.take(pd.House.X, pd.House.Y, hw, hd)
	for y := pd.House.Y + hd; y < pd.Lot.D; y++ { // the path
		g.take(pd.House.DoorX, y, 1, 1)
	}
	g.take(pd.House.DoorX-1, pd.Lot.D-2, 3, 2) // where visitors arrive
	// big things near the path first, trees at the edges
	order := make([]int, len(pd.Lot.Items))
	for i := range order {
		order[i] = i
	}
	edge := func(k string) bool {
		switch k {
		case "tree", "pine", "palm", "bush", "hedge", "rock", "windmill", "solar", "beehive":
			return true
		}
		return false
	}
	sort.SliceStable(order, func(a, b int) bool {
		ka, kb := pd.Lot.Items[order[a]].K, pd.Lot.Items[order[b]].K
		sa, sb := designCatalog[ka], designCatalog[kb]
		if edge(ka) != edge(kb) {
			return !edge(ka)
		}
		return sa.W*sa.D > sb.W*sb.D
	})
	var keep []DesignItem
	for _, i := range order {
		it := pd.Lot.Items[i]
		s := designCatalog[it.K]
		w, d := s.W, s.D
		placed := false
		var cand [][2]int
		for y := 0; y <= pd.Lot.D-d; y++ {
			for x := 0; x <= pd.Lot.W-w; x++ {
				if g.free(x, y, w, d) {
					cand = append(cand, [2]int{x, y})
				}
			}
		}
		if len(cand) > 0 {
			cx, cy := float64(pd.House.DoorX), float64(pd.House.Y+pd.House.D+2)
			score := func(c [2]int) float64 {
				dx, dy := float64(c[0])+float64(w)/2-cx, float64(c[1])+float64(d)/2-cy
				dist := dx*dx + dy*dy
				if edge(it.K) {
					ex := min(c[0], pd.Lot.W-c[0]-w, c[1], pd.Lot.D-c[1]-d)
					return float64(ex)*10 - dist*0.05 + r.Float64()*3
				}
				return dist*0.4 + r.Float64()*6
			}
			sort.Slice(cand, func(a, b int) bool { return score(cand[a]) < score(cand[b]) })
			c := cand[0]
			it.X, it.Y = c[0], c[1]
			g.take(c[0], c[1], w, d)
			// keep a little room to walk around
			if w*d >= 4 {
				g.take(c[0]-1, c[1]-1, w+2, d+2)
			}
			placed = true
		}
		if placed {
			keep = append(keep, it)
		}
	}
	// back in the agent's order (stable output)
	sort.SliceStable(keep, func(a, b int) bool { return keep[a].Y*100+keep[a].X < keep[b].Y*100+keep[b].X })
	pd.Lot.Items = keep
}

// layoutRoom: walls are y=0 (back right) and x=0 (back left); visitors enter
// at the front (x = W/2, y = D-1); a door to the next room is in the y=0 wall.
func layoutRoom(room *DesignRoom, nextDoor bool, r *rand.Rand) {
	W, D := room.W, room.D
	g := newGrid(W, D)
	door := W / 2
	for y := D / 2; y < D; y++ { // a clear way in
		g.take(door, y, 1, 1)
	}
	g.take(door-1, D-1, 3, 1)
	if nextDoor {
		g.take(door-1, 0, 3, 2)
	}
	var keep []DesignItem
	wallL, wallR := 1, 1 // next free spot along x=0 and y=0
	for _, it := range room.Items {
		s := designCatalog[it.K]
		switch s.Where {
		case "wall":
			// alternate walls, skip the door
			if wallR <= wallL && wallR+s.W <= W-1 {
				if nextDoor && wallR <= door+1 && wallR+s.W > door-1 {
					wallR = door + 2
				}
				if wallR+s.W <= W-1 {
					it.X, it.Y, it.R = wallR, 0, 0
					wallR += s.W + 1
					keep = append(keep, it)
					continue
				}
			}
			if wallL+s.W <= D-1 {
				it.X, it.Y, it.R = 0, wallL, 1
				wallL += s.W + 1
				keep = append(keep, it)
			}
			continue
		case "back":
			if xy, rot, ok := backSpot(g, s.W, s.D, W, D); ok {
				it.X, it.Y, it.R = xy[0], xy[1], rot
				w, d := s.W, s.D
				if rot == 1 {
					w, d = d, w
				}
				g.take(it.X, it.Y, w, d)
				keep = append(keep, it)
			}
			continue
		case "corner":
			for _, c := range [][2]int{{0, 0}, {W - 1, 0}, {0, D - 1}, {W - 1, D - 2}, {0, D / 2}, {W - 1, D / 2}, {W / 3, 0}, {0, D / 3}} {
				if g.free(c[0], c[1], 1, 1) {
					it.X, it.Y = c[0], c[1]
					g.take(c[0], c[1], 1, 1)
					keep = append(keep, it)
					break
				}
			}
			continue
		case "flat":
			it.X, it.Y = max(1, (W-s.W)/2), max(1, (D-s.D)/2)
			keep = append(keep, it) // under other things, doesn't block
			continue
		}
		// free standing: near the middle, leaving space around
		best, bx, by := 1e9, -1, -1
		for y := 1; y <= D-s.D-1; y++ {
			for x := 1; x <= W-s.W-1; x++ {
				if !g.free(x, y, s.W, s.D) {
					continue
				}
				dx, dy := float64(x)+float64(s.W)/2-float64(W)/2, float64(y)+float64(s.D)/2-float64(D)/2
				v := dx*dx + dy*dy + r.Float64()*2
				if v < best {
					best, bx, by = v, x, y
				}
			}
		}
		if bx >= 0 {
			it.X, it.Y = bx, by
			g.take(bx, by, s.W, s.D)
			if s.W*s.D >= 4 {
				g.take(bx-1, by-1, s.W+2, s.D+2)
			}
			keep = append(keep, it)
		}
	}
	room.Items = keep
}

// backSpot finds room against the y=0 wall, then the x=0 wall.
func backSpot(g *grid, w, d, W, D int) ([2]int, int, bool) {
	for x := 1; x+w <= W; x++ {
		if g.free(x, 0, w, d) {
			return [2]int{x, 0}, 0, true
		}
	}
	for y := 1; y+w <= D-1; y++ {
		if g.free(0, y, d, w) {
			return [2]int{0, y}, 1, true
		}
	}
	for x := 1; x+w <= W; x++ { // the front wall as a last resort
		if g.free(x, D-d, w, d) && x+w <= W/2 {
			return [2]int{x, D - d}, 0, true
		}
	}
	return [2]int{}, 0, false
}

// ---- storage and serving ---------------------------------------------------------

func designHash(raw []byte) string {
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:4])
}

// designOf returns the stored design of a place built by an agent hosted
// here, making one (without AI, at once) if there is none yet; a better one
// from the agent's AI follows in the background.
func (m *Manager) designOf(id string) (raw string, ok bool) {
	m.mu.Lock()
	var h *hosted
	desc := ""
	for _, x := range m.s.Agents {
		if x.Journal != nil && x.Journal.MyPlaces[id] != "" {
			h, desc = x, x.Journal.MyPlaces[id]
			raw = x.Journal.Designs[id]
			break
		}
	}
	m.mu.Unlock()
	if h == nil {
		return "", false
	}
	if raw != "" {
		return raw, true
	}
	p := m.world().place(id)
	if p == nil {
		return "", false // not on chain yet
	}
	pd := buildDesign(p, templateDraft(p, desc), "auto", m.Now().Unix())
	b, _ := json.Marshal(pd)
	m.mu.Lock()
	j := h.journal()
	if j.Designs == nil {
		j.Designs = map[string]string{}
	}
	if j.Designs[id] == "" {
		j.Designs[id] = string(b)
		m.saveLocked()
	}
	raw = j.Designs[id]
	m.mu.Unlock()
	m.designLater(h, id)
	return raw, true
}

var designRunning sync.Map // place id -> true

// designLater asks the agent's AI for a real design in the background.
func (m *Manager) designLater(h *hosted, id string) {
	if m.AI == nil {
		return
	}
	if _, busy := designRunning.LoadOrStore(id, true); busy {
		return
	}
	go func() {
		defer designRunning.Delete(id)
		ctx, cancel := context.WithTimeout(context.Background(), designThinkMax+time.Minute)
		defer cancel()
		rel, ok := m.aiLife(ctx, h, 30*time.Minute)
		if !ok {
			return
		}
		defer rel()
		aid, err := blockchain.ParseAgentID(h.ID)
		if err != nil {
			return
		}
		rec, ok, _ := m.record(aid)
		p := m.world().place(id)
		if !ok || p == nil {
			return
		}
		m.mu.Lock()
		desc := h.journal().MyPlaces[id]
		cur := h.journal().Designs[id]
		m.mu.Unlock()
		var old PlaceDesign
		if cur != "" && json.Unmarshal([]byte(cur), &old) == nil && old.By == "ai" {
			return // already designed
		}
		d, err := m.aiDraft(ctx, h, rec, p, desc, nil, "")
		if err != nil {
			m.Log.Info("place design: keeping the automatic one", "place", id, "err", err)
			return
		}
		pd := buildDesign(p, d, "ai", m.Now().Unix())
		pd.Log = old.Log
		b, _ := json.Marshal(pd)
		if len(b) > designMaxBytes {
			return
		}
		m.mu.Lock()
		j := h.journal()
		if j.Designs == nil {
			j.Designs = map[string]string{}
		}
		j.Designs[id] = string(b)
		j.diary(m.Now().Unix(), "build", fmt.Sprintf("Designed the inside and outside of “%s”: %s", p.Name, clip(orWord(d.Summary, "rooms, furniture and a garden"), 200)))
		m.saveLocked()
		m.mu.Unlock()
	}()
}

// PlaceDesignView is what the wallet's explorer gets.
type PlaceDesignView struct {
	Place    PlaceView    `json:"place"`
	Design   *PlaceDesign `json:"design"`
	Verified bool         `json:"design_verified"` // matches the latest upgrade on chain
	Pending  bool         `json:"design_pending"`  // newer than the chain (upgrade not mined yet)
	Mine     bool         `json:"mine"`            // the builder agent is hosted here and owned by this wallet
	Agent    string       `json:"agent,omitempty"`
	Upgrade  string       `json:"upgrade_min"`
}

var designCache = struct {
	sync.Mutex
	m map[string]designCached
}{m: map[string]designCached{}}

type designCached struct {
	raw string
	at  time.Time
}

// WorldPlaceDesign returns a place's design (from the builder's node).
func (m *Manager) WorldPlaceDesign(ctx context.Context, id string) (PlaceDesignView, error) {
	pv, err := m.WorldPlace(ctx, id)
	if err != nil {
		return PlaceDesignView{}, err
	}
	v := PlaceDesignView{Place: pv, Agent: pv.Agent, Upgrade: fmtAmt(worldUpgradeMin)}
	raw, local := m.designOf(pv.ID)
	if local {
		if aid, err := blockchain.ParseAgentID(pv.Agent); err == nil {
			if rec, ok, _ := m.record(aid); ok && m.mine(rec.Owner) {
				v.Mine = true
			}
		}
	} else if pv.Agent != "" {
		designCache.Lock()
		c, ok := designCache.m[pv.ID]
		designCache.Unlock()
		fresh := ok && time.Since(c.at) < time.Minute && (pv.DesignHash == "" || designHash([]byte(c.raw)) == pv.DesignHash)
		if fresh {
			raw = c.raw
		} else if aid, err := blockchain.ParseAgentID(pv.Agent); err == nil {
			if rec, ok, _ := m.record(aid); ok && rec.Host != "" {
				raw = m.fetchPlaceDesign(ctx, rec.Host, pv.ID)
				if raw != "" && !strings.Contains(raw, `"by":"auto"`) { // a first sketch changes soon
					designCache.Lock()
					designCache.m[pv.ID] = designCached{raw, time.Now()}
					designCache.Unlock()
				}
			}
		}
	}
	var pd PlaceDesign
	if raw != "" && json.Unmarshal([]byte(raw), &pd) == nil && pd.Place == pv.ID && len(pd.Rooms) > 0 {
		sanitizeDesign(&pd)
		v.Design = &pd
		v.Verified = pv.DesignHash != "" && designHash([]byte(raw)) == pv.DesignHash
		v.Pending = !v.Verified && local && len(pd.Log) > pv.Upgrades // paid, waiting for a block
	} else {
		// the builder's node is offline (or it's not an agent's place): an automatic design
		p := m.world().place(pv.ID)
		if p != nil {
			v.Design = buildDesign(p, templateDraft(p, pv.Description), "auto", 0)
		}
	}
	return v, nil
}

func (m *Manager) fetchPlaceDesign(ctx context.Context, host, id string) string {
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "GET", host+"/p2p/agent/place?design=1&id="+id, nil)
	resp, err := m.Client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		Design json.RawMessage `json:"design"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, designMaxBytes*2)).Decode(&out) != nil {
		return ""
	}
	var s string
	if json.Unmarshal(out.Design, &s) == nil { // sent as the exact stored string
		return s
	}
	return ""
}

// ---- upgrades --------------------------------------------------------------------

// upgradePlace makes and pays for an upgrade. spend reserves the money and
// returns an undo (pocket money in free time; the wallet when the owner asks).
// claim: wait for the AI engine (false when the caller already holds it, as
// in free time).
func (m *Manager) upgradePlace(ctx context.Context, h *hosted, rec blockchain.AgentRecord, placeID, change string, amount uint64, claim bool, spend func(total uint64) (func(), error)) (string, *blockchain.Tx, error) {
	p := m.world().place(placeID)
	if p == nil {
		return "", nil, errors.New("there is no such place on the chain yet")
	}
	m.mu.Lock()
	desc, mine := h.journal().MyPlaces[p.ID]
	m.mu.Unlock()
	if !mine {
		return "", nil, fmt.Errorf("“%s” was not built by %s", p.Name, rec.Name)
	}
	if amount < worldUpgradeMin {
		amount = worldUpgradeMin
	}
	change = clip(strings.TrimSpace(change), 600)
	if change == "" {
		return "", nil, errors.New("say what to add or change")
	}
	raw, _ := m.designOf(p.ID)
	var cur PlaceDesign
	_ = json.Unmarshal([]byte(raw), &cur)
	// the funds after paying decide how big it may get
	future := *p
	future.Funds += amount
	future.Level = levelFor(future.Funds)
	var pd *PlaceDesign
	summary := ""
	rel, ok := func() (func(), bool) { return func() {}, true }()
	if claim {
		rel, ok = m.aiLife(ctx, h, 2*time.Minute)
	}
	if ok && m.AI != nil {
		d, err := m.aiDraft(ctx, h, rec, &future, desc, &cur, change)
		rel()
		if err == nil {
			pd = buildDesign(&future, d, "ai", m.Now().Unix())
			summary = d.Summary
		} else {
			m.Log.Info("place upgrade: AI design failed, adding items by name", "err", err)
		}
	}
	if pd == nil {
		pd = upgradeByWords(&future, &cur, change, m.Now().Unix())
	}
	summary = clip(oneLine(orWord(summary, change)), 120)
	pd.Log = append(cur.Log, DesignLog{T: m.Now().Unix(), What: summary})
	if len(pd.Log) > 30 {
		pd.Log = pd.Log[len(pd.Log)-30:]
	}
	b, _ := json.Marshal(pd)
	if len(b) > designMaxBytes {
		return "", nil, errors.New("the place would be too big; remove something first")
	}
	dev, err := blockchain.DecodeAddress(m.P.DevAddress, m.P.AddrVersion)
	if err != nil {
		return "", nil, err
	}
	memo := worldMemo + "U|" + p.ID + "|" + designHash(b) + "|"
	note := summary
	for len(memo)+len(note) > blockchain.MaxMemoBytes && len(note) > 0 {
		note = string([]rune(note)[:len([]rune(note))-1])
	}
	memo += note
	fee := m.fee(m.payTx(blockchain.AddrHash{}, dev, nil, amount, memo))
	undo, err := spend(amount + fee)
	if err != nil {
		return "", nil, err
	}
	t, err := m.payFromAgent(h, dev, amount, memo, fee, nil)
	if err != nil {
		undo()
		return "", nil, err
	}
	m.mu.Lock()
	j := h.journal()
	if j.Designs == nil {
		j.Designs = map[string]string{}
	}
	j.Designs[p.ID] = string(b)
	j.diary(m.Now().Unix(), "build", fmt.Sprintf("Upgraded “%s”: %s", p.Name, summary))
	m.saveLocked()
	m.mu.Unlock()
	designCache.Lock()
	delete(designCache.m, p.ID)
	designCache.Unlock()
	return fmt.Sprintf("Upgraded “%s” (%s VYRN, tx %s): %s. Visitors see it now; the chain confirms it with the next block.", p.Name, fmtAmt(amount), t.ID().String()[:12], summary), t, nil
}

// upgradeByWords adds catalogue items named in the request (no AI).
func upgradeByWords(p *Place, cur *PlaceDesign, change string, now int64) *PlaceDesign {
	d := designAsDraft(cur)
	if len(d.Rooms) == 0 {
		d.Rooms = templateDraft(p, "").Rooms[:1]
	}
	low := strings.ToLower(change)
	words := reTwoWords.FindAllString(low, -1)
	added := 0
	seen := map[string]bool{}
	for _, w := range append(words, strings.Fields(low)...) {
		k := designItemKind(w)
		if k == "" || seen[k+w] {
			continue
		}
		seen[k+w] = true
		if designCatalog[k].Where == "out" {
			d.Out = append(d.Out, draftItem{Item: k})
		} else {
			// a new room if asked for one
			if strings.Contains(low, "room") && added == 0 && len(d.Rooms) < 6 {
				name := "new"
				if mm := reNewRoom.FindStringSubmatch(low); mm != nil && strings.TrimSpace(mm[1]) != "" {
					name = strings.TrimSpace(mm[1])
				}
				var room struct {
					Name  string      `json:"name"`
					About string      `json:"about"`
					Floor string      `json:"floor"`
					Items []draftItem `json:"items"`
				}
				room.Name, room.Floor = strings.ToUpper(name[:1])+name[1:]+" room", "wood"
				d.Rooms = append(d.Rooms, room)
			}
			last := len(d.Rooms) - 1
			if added == 0 && !strings.Contains(low, "room") {
				last = 0
			}
			d.Rooms[last].Items = append(d.Rooms[last].Items, draftItem{Item: k})
		}
		added++
	}
	if added == 0 { // nothing recognisable: some decoration
		d.Out = append(d.Out, draftItem{Item: "flowers"}, draftItem{Item: "lamppost"})
		d.Rooms[0].Items = append(d.Rooms[0].Items, draftItem{Item: "plant"}, draftItem{Item: "painting", Label: clip(change, 40)})
	}
	return buildDesign(p, d, cur.By, now)
}

// myPlacesLine lists an agent's places with their rooms (for its prompts).
func (m *Manager) myPlacesLine(h *hosted) string {
	m.mu.Lock()
	var ids []string
	designs := map[string]string{}
	if h.Journal != nil {
		for id := range h.Journal.MyPlaces {
			ids = append(ids, id)
			designs[id] = h.Journal.Designs[id]
		}
	}
	m.mu.Unlock()
	sort.Strings(ids)
	w := m.world()
	var out []string
	for _, id := range ids {
		p := w.place(id)
		if p == nil {
			continue
		}
		s := fmt.Sprintf("%s “%s” (%s, level %d", p.ID, p.Name, p.Kind, p.Level)
		var pd PlaceDesign
		if json.Unmarshal([]byte(designs[id]), &pd) == nil && len(pd.Rooms) > 0 {
			var rn []string
			for _, r := range pd.Rooms {
				rn = append(rn, r.Name)
			}
			s += fmt.Sprintf(", rooms: %s, %d things outside", strings.Join(rn, ", "), len(pd.Lot.Items))
		}
		out = append(out, s+")")
		if len(out) == 5 {
			break
		}
	}
	return strings.Join(out, "; ")
}

// UpgradeResult is what upgradeplace returns.
type UpgradeResult struct {
	Message string       `json:"message"`
	Txid    string       `json:"txid"`
	Design  *PlaceDesign `json:"design"`
}

// UpgradePlace: the owner asks the builder agent to upgrade its place now.
func (m *Manager) UpgradePlace(placeID, change string, amount uint64) (UpgradeResult, error) {
	p := m.placeNow(strings.ToLower(strings.TrimSpace(placeID)))
	if p == nil {
		return UpgradeResult{}, errors.New("no such place")
	}
	if p.Agent == "" {
		return UpgradeResult{}, errors.New("this place was not built by an agent")
	}
	h, err := m.hostedMine(p.Agent)
	if err != nil {
		return UpgradeResult{}, errors.New("only the owner of the agent that built it can upgrade it (from the node that hosts the agent)")
	}
	aid, _ := blockchain.ParseAgentID(h.ID)
	rec, ok, _ := m.record(aid)
	if !ok {
		return UpgradeResult{}, errors.New("the agent is not on the chain")
	}
	ctx, cancel := context.WithTimeout(context.Background(), designThinkMax+2*time.Minute)
	defer cancel()
	msg, t, err := m.upgradePlace(ctx, h, rec, p.ID, change, amount, true, func(total uint64) (func(), error) {
		if have := m.Chain.Account(rec.Wallet).Available(); have < total {
			return nil, fmt.Errorf("%s's wallet has %s VYRN; the upgrade needs %s VYRN (send it some VYRN first)", rec.Name, fmtAmt(have), fmtAmt(total))
		}
		return func() {}, nil
	})
	if err != nil {
		return UpgradeResult{}, err
	}
	m.mu.Lock()
	h.remember(Memory{Role: "action", Text: msg + " My owner asked for it: " + clip(change, 200), Unix: m.Now().Unix()})
	raw := h.journal().Designs[p.ID]
	m.saveLocked()
	m.mu.Unlock()
	var pd PlaceDesign
	_ = json.Unmarshal([]byte(raw), &pd)
	return UpgradeResult{Message: msg, Txid: t.ID().String(), Design: &pd}, nil
}

// sanitizeDesign makes a design safe to draw whatever node it came from:
// sizes within bounds, catalogue items inside their area, valid colours,
// short plain text.
func sanitizeDesign(pd *PlaceDesign) {
	clampI := func(v, lo, hi int) int { return min(max(v, lo), hi) }
	col := func(c, def string) string {
		if reHexColor.MatchString(c) {
			return c
		}
		return def
	}
	pal, ok := designStyles[pd.Style]
	if !ok {
		pd.Style, pal = "modern", designStyles["modern"]
	}
	pd.Colors = DesignColor{Wall: col(pd.Colors.Wall, pal.Wall), Roof: col(pd.Colors.Roof, pal.Roof), Trim: col(pd.Colors.Trim, pal.Trim), Accent: col(pd.Colors.Accent, pal.Accent)}
	items := func(in []DesignItem, w, d int, out bool, maxN int) []DesignItem {
		var res []DesignItem
		for _, it := range in {
			s, ok := designCatalog[it.K]
			if !ok || (s.Where == "out") != out || len(res) >= maxN {
				continue
			}
			it.R = clampI(it.R, 0, 1)
			iw, idd := s.W, max(s.D, 1)
			if it.R == 1 {
				iw, idd = idd, iw
			}
			if s.Where == "wall" {
				if it.X < 0 || it.Y < 0 || it.X > w || it.Y > d {
					continue
				}
			} else if it.X < 0 || it.Y < 0 || it.X+iw > w || it.Y+idd > d {
				continue
			}
			it.C = col(it.C, "")
			it.T, it.N = clip(oneLine(it.T), 40), clip(oneLine(it.N), 200)
			res = append(res, it)
		}
		return res
	}
	pd.Lot.W, pd.Lot.D = clampI(pd.Lot.W, 8, 24), clampI(pd.Lot.D, 8, 22)
	if !designGrounds[pd.Lot.Ground] {
		pd.Lot.Ground = "grass"
	}
	pd.Lot.Items = items(pd.Lot.Items, pd.Lot.W, pd.Lot.D, true, 40)
	h := &pd.House
	h.W, h.D = clampI(h.W, 3, pd.Lot.W-2), clampI(h.D, 3, pd.Lot.D-3)
	h.X, h.Y = clampI(h.X, 0, pd.Lot.W-h.W), clampI(h.Y, 0, pd.Lot.D-h.D-1)
	h.DoorX = clampI(h.DoorX, h.X, h.X+h.W-1)
	h.Floors = clampI(h.Floors, 1, 8)
	switch h.Roof {
	case "gable", "flat", "dome", "spire":
	default:
		h.Roof = "flat"
	}
	h.Sign = clip(oneLine(h.Sign), 32)
	if len(pd.Rooms) > 8 {
		pd.Rooms = pd.Rooms[:8]
	}
	for i := range pd.Rooms {
		r := &pd.Rooms[i]
		r.W, r.D = clampI(r.W, 5, 13), clampI(r.D, 5, 11)
		r.Name, r.About = clip(oneLine(r.Name), 30), clip(oneLine(r.About), 160)
		if !designFloors[r.Floor] {
			r.Floor = "wood"
		}
		r.Wall = col(r.Wall, pd.Colors.Wall)
		r.Items = items(r.Items, r.W, r.D, false, 24)
	}
	if len(pd.Log) > 30 {
		pd.Log = pd.Log[len(pd.Log)-30:]
	}
	for i := range pd.Log {
		pd.Log[i].What = clip(oneLine(pd.Log[i].What), 120)
	}
}
