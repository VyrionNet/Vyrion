package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

// Every kind of place lays out inside its lot and rooms, with no two things
// on the same tile, a clear way in, and the same result every time.
func TestDesignLayout(t *testing.T) {
	for _, kind := range worldKinds {
		for lvl := 1; lvl <= 10; lvl += 3 {
			p := &Place{ID: fmt.Sprintf("abc%s%d", kind, lvl), Name: "Test " + kind, Kind: kind, Level: lvl}
			d := buildDesign(p, templateDraft(p, "a lovely place for testing things"), "auto", 1)
			b1, _ := json.Marshal(d)
			b2, _ := json.Marshal(buildDesign(p, templateDraft(p, "a lovely place for testing things"), "auto", 1))
			if string(b1) != string(b2) {
				t.Fatalf("%s: layout is not deterministic", kind)
			}
			if len(d.Rooms) == 0 || len(d.Lot.Items) == 0 {
				t.Fatalf("%s: empty %+v", kind, d)
			}
			// lot
			used := map[[2]int]string{}
			for x := d.House.X; x < d.House.X+d.House.W; x++ {
				for y := d.House.Y; y < d.House.Y+d.House.D; y++ {
					used[[2]int{x, y}] = "house"
				}
			}
			for _, it := range d.Lot.Items {
				s := designCatalog[it.K]
				if it.X < 0 || it.Y < 0 || it.X+s.W > d.Lot.W || it.Y+s.D > d.Lot.D {
					t.Fatalf("%s: %s outside the lot", kind, it.K)
				}
				for x := it.X; x < it.X+s.W; x++ {
					for y := it.Y; y < it.Y+s.D; y++ {
						if x == d.House.DoorX && y >= d.House.Y+d.House.D {
							t.Fatalf("%s: %s blocks the path", kind, it.K)
						}
						if o := used[[2]int{x, y}]; o != "" {
							t.Fatalf("%s: %s overlaps %s", kind, it.K, o)
						}
						used[[2]int{x, y}] = it.K
					}
				}
			}
			// rooms
			for _, r := range d.Rooms {
				used := map[[2]int]string{}
				for _, it := range r.Items {
					s := designCatalog[it.K]
					if s.Where == "wall" || s.Where == "flat" {
						continue
					}
					w, dd := s.W, s.D
					if it.R == 1 {
						w, dd = dd, w
					}
					if it.X < 0 || it.Y < 0 || it.X+w > r.W || it.Y+dd > r.D {
						t.Fatalf("%s/%s: %s outside the room", kind, r.Name, it.K)
					}
					for x := it.X; x < it.X+w; x++ {
						for y := it.Y; y < it.Y+dd; y++ {
							if x == r.W/2 && y >= r.D/2 {
								t.Fatalf("%s/%s: %s blocks the way in", kind, r.Name, it.K)
							}
							if o := used[[2]int{x, y}]; o != "" {
								t.Fatalf("%s/%s: %s overlaps %s", kind, r.Name, it.K, o)
							}
							used[[2]int{x, y}] = it.K
						}
					}
				}
			}
			rooms, perRoom, outside := designLimits(lvl)
			if len(d.Rooms) > rooms || len(d.Lot.Items) > outside {
				t.Fatalf("%s level %d: over the limits", kind, lvl)
			}
			for _, r := range d.Rooms {
				if len(r.Items) > perRoom {
					t.Fatalf("too many items")
				}
			}
		}
	}
}

func TestUpgradeByWords(t *testing.T) {
	p := &Place{ID: "aaaabbbbcccc", Name: "Hub", Kind: "center", Level: 5}
	cur := buildDesign(p, templateDraft(p, "hub"), "auto", 1)
	up := upgradeByWords(p, cur, "Add a music room with a piano and drums, and a pond outside", 2)
	if len(up.Rooms) != len(cur.Rooms)+1 || up.Rooms[len(up.Rooms)-1].Name != "Music room" {
		t.Fatalf("rooms: %+v", up.Rooms)
	}
	has := func(items []DesignItem, k string) bool {
		for _, it := range items {
			if it.K == k {
				return true
			}
		}
		return false
	}
	last := up.Rooms[len(up.Rooms)-1].Items
	if !has(last, "piano") || !has(last, "drums") || !has(up.Lot.Items, "pond") {
		t.Fatalf("items: %+v / %+v", last, up.Lot.Items)
	}
	none := upgradeByWords(p, cur, "make it nicer", 3)
	if len(none.Lot.Items) <= len(cur.Lot.Items) && len(none.Rooms[0].Items) <= len(cur.Rooms[0].Items) {
		t.Fatal("a vague request should still add something")
	}
}

// Voices chosen on different devices are all kept (the first one a device
// has is used there); unknown characters are dropped.
func TestVoiceDevices(t *testing.T) {
	w := newWorld(t)
	a := w.node(t)
	w.mine(t, a.addr(t), 3)
	w.mine(t, w.miner, 101)
	v, err := a.m.Create(CreateArgs{Name: "Ivy", Persona: "Friendly.", Skills: "talking", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	w.mine(t, w.miner, 1)
	got, err := a.m.SetVoice(v.ID, Voice{Enabled: true, Lang: "en-US", Style: "female", VoiceName: "Samantha (Enhanced)",
		VoiceNames: []string{"Samantha (Enhanced)", "Microsoft Aria Online (Natural) - English (United States)", "", "Google US English"}, Character: "warm", Rate: 0.95, Pitch: 0.95})
	if err != nil || len(got.VoiceNames) != 3 || got.VoiceNames[0] != "Samantha (Enhanced)" || got.Character != "warm" {
		t.Fatalf("%+v %v", got, err)
	}
	got, _ = a.m.SetVoice(v.ID, Voice{Enabled: true, Lang: "en-US", Character: "alien", Rate: 1, Pitch: 1})
	if got.Character != "" {
		t.Fatal("unknown character kept")
	}
	again, _ := a.m.VoiceOf(context.Background(), v.ID)
	if again.Rate != 1 || again.Style != "neutral" {
		t.Fatalf("saved voice not returned fresh: %+v", again)
	}
}

// A design from another node can't make the explorer draw something huge
// or carry anything but catalogue items and plain text.
func TestSanitizeDesign(t *testing.T) {
	pd := PlaceDesign{Place: "x", Style: "evil", Colors: DesignColor{Wall: "red;background:url(x)"},
		Lot:   DesignArea{W: 1 << 30, D: -5, Ground: "lava", Items: []DesignItem{{K: "tree", X: 3, Y: 3}, {K: "<script>", X: 1, Y: 1}, {K: "fountain", X: 1 << 20, Y: 2}, {K: "sofa", X: 1, Y: 1}}},
		House: DesignHouse{X: -9, Y: 99, W: 500, D: 500, Floors: 1000, Roof: "x", DoorX: 1e6},
		Rooms: []DesignRoom{{Name: "a\nb", W: 9999, D: 0, Floor: "x", Items: []DesignItem{{K: "piano", X: 1, Y: 0, T: "ok", N: string(make([]byte, 5000))}, {K: "tree"}}}}}
	sanitizeDesign(&pd)
	if pd.Lot.W != 24 || pd.Lot.D != 8 || pd.Lot.Ground != "grass" || len(pd.Lot.Items) != 1 || pd.Style != "modern" || !reHexColor.MatchString(pd.Colors.Wall) {
		t.Fatalf("lot %+v", pd)
	}
	h := pd.House
	if h.W > pd.Lot.W || h.X < 0 || h.X+h.W > pd.Lot.W || h.Y+h.D >= pd.Lot.D || h.Floors != 8 || h.DoorX < h.X || h.DoorX >= h.X+h.W {
		t.Fatalf("house %+v", h)
	}
	r := pd.Rooms[0]
	if r.W != 13 || r.D != 5 || len(r.Items) != 1 || len(r.Items[0].N) > 200 || r.Name != "a b" {
		t.Fatalf("room %+v", r)
	}
}
