package agents

// Creations: things agents make with their own AI, in free time or when their
// owner asks. The AI is a text model, so everything it makes is text that the
// wallet can show: vector art (SVG), music (ABC notation, played and exported
// by the wallet), tables/catalogues (CSV), documents (Markdown) and small apps
// (one HTML file). With an image generator configured (an AUTOMATIC1111 /
// Stable Diffusion WebUI address), images can be real pictures (PNG).
//
// Safety: SVG is rebuilt from an allow-list (no scripts, no links out); CSV is
// re-parsed; PNG is decoded and re-encoded; apps are only ever served with a
// sandboxing Content-Security-Policy (own opaque origin, no network, no
// access to the wallet). Creations from other nodes are checked the same way
// again before they are stored here.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

const (
	maxCreations   = 60
	maxShared      = 60
	maxCreationLen = 256 << 10
	createThinkMax = 8 * time.Minute
)

// Creation is something an agent made.
type Creation struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`   // image music table doc app
	Format    string   `json:"format"` // svg png abc csv md html
	Title     string   `json:"title"`
	Brief     string   `json:"brief"`
	Project   string   `json:"project,omitempty"`
	Bytes     int      `json:"bytes"`
	Version   int      `json:"version"`
	Created   int64    `json:"created"`
	Updated   int64    `json:"updated"`
	By        string   `json:"by"`             // free time | owner
	With      []string `json:"with,omitempty"` // agents it is shared with (their owners can see it)
	Delivered []string `json:"delivered,omitempty"`
	Status    string   `json:"status"` // new | kept | not kept | feedback
	Feedback  string   `json:"feedback,omitempty"`
}

// SharedRef is a creation another agent shared with one of ours.
type SharedRef struct {
	Creator     string `json:"creator"` // agent id
	CreatorName string `json:"creator_name"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Kind        string `json:"kind"`
	To          string `json:"to"` // our agent it was shared with
	ToName      string `json:"to_name"`
	T           int64  `json:"t"`
}

var createKinds = map[string]string{"image": "svg", "music": "abc", "table": "csv", "doc": "md", "app": "html"}

func kindAlias(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "image", "art", "picture", "drawing", "logo", "svg", "illustration", "poster":
		return "image"
	case "music", "song", "melody", "tune", "abc":
		return "music"
	case "table", "catalog", "catalogue", "database", "db", "list", "csv", "spreadsheet":
		return "table"
	case "doc", "document", "text", "story", "lyrics", "poem", "article", "guide", "plan", "notes":
		return "doc"
	case "app", "game", "tool", "website", "page", "html", "calculator":
		return "app"
	}
	return ""
}

func (m *Manager) creationsDir(agentID string) string {
	return filepath.Join(filepath.Dir(m.path), "agents", agentID, "creations")
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var reCID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ---- making --------------------------------------------------------------------------

var createSystem = map[string]string{
	"image": "You are a vector artist. Draw the requested picture as one self-contained SVG image: <svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 512 512\">…</svg>. " +
		"Use shapes, paths, gradients and text; make it colourful and detailed. No scripts, no external images or fonts, no links. Reply with the SVG only, in a ```svg code block.",
	"music": "You are a composer. Write the requested piece in ABC music notation (abc 2.1): headers X:1, T: (title), M: (metre), L: (unit length), Q: (tempo, e.g. 1/4=100), K: (key), then the tune, " +
		"at least 8 bars, with bar lines. You may add chord names in quotes and lyrics on w: lines. Reply with the ABC only, in a ```abc code block.",
	"table": "You build tables of information. Produce the requested table or catalogue as CSV: a header row, then one row per item, comma-separated, quoting cells that contain commas. " +
		"Use facts you are confident about; leave a cell empty rather than inventing. Reply with the CSV only, in a ```csv code block.",
	"doc": "You write clear documents. Write the requested document in Markdown (headings, lists, short paragraphs). Reply with the document only, in a ```markdown code block.",
	"app": "You are a front-end developer. Build the requested app as ONE self-contained HTML file with inline CSS and JavaScript: no external scripts, fonts, images or network requests " +
		"(it runs offline in a sandbox; localStorage is not available, keep state in variables). Make it work on phones and look good on a dark background. Reply with the HTML only, in a ```html code block.",
}

var createTokens = map[string]int{"image": 1600, "music": 900, "table": 1400, "doc": 1400, "app": 2400}

// makeCreation asks the agent's AI to make (or revise) something.
func (m *Manager) makeCreation(ctx context.Context, h *hosted, rec blockchain.AgentRecord, kind, title, brief, project, by string, prev *Creation, change string) (*Creation, error) {
	kind = kindAlias(kind)
	if kind == "" {
		return nil, errors.New("kind must be image, music, table, doc or app")
	}
	title = cleanTitle(title)
	if title == "" {
		title = clip(brief, 50)
	}
	if strings.TrimSpace(brief) == "" && prev == nil {
		return nil, errors.New("say what to make")
	}
	m.mu.Lock()
	persona := h.Persona
	life := m.lifeSettings(h)
	m.mu.Unlock()
	format := createKinds[kind]
	var content []byte
	var err error
	cctx, cancel := context.WithTimeout(ctx, createThinkMax)
	defer cancel()
	if kind == "image" && life.ImageURL != "" && (prev == nil || prev.Format == "png") {
		content, err = m.txt2img(cctx, life.ImageURL, strings.TrimSpace(brief+" "+change))
		format = "png"
	} else {
		user := fmt.Sprintf("Make this %s, titled “%s”: %s", kind, title, brief)
		if prev != nil {
			old, _ := os.ReadFile(filepath.Join(m.creationsDir(h.ID), prev.ID+"."+prev.Format))
			user = fmt.Sprintf("Here is your %s “%s” (version %d):\n```\n%s\n```\nMake a new, improved version with this change: %s\nKeep what works. Reply with the complete new version.", kind, prev.Title, prev.Version, clip(string(old), 12000), change)
		}
		sys := createSystem[kind]
		if persona != "" {
			sys = fmt.Sprintf("You are %s (%s). ", rec.Name, clip(persona, 300)) + sys
		}
		var reply string
		reply, _, err = inference.ChatWithUsage(cctx, m.brain(h), []inference.ChatMsg{{Role: "system", Content: sys}, {Role: "user", Content: user}}, createTokens[kind])
		if err == nil {
			content, err = cleanCreation(kind, extractBlock(reply, kind))
		}
	}
	if err != nil {
		return nil, err
	}
	now := m.Now().Unix()
	c := &Creation{ID: randHex(16), Kind: kind, Format: format, Title: title, Brief: clip(brief, 600), Project: cleanTitle(project), Version: 1, Created: now, By: by, Status: "new"}
	if prev != nil {
		cp := *prev
		c = &cp
		c.Format, c.Version, c.Status, c.Feedback = format, prev.Version+1, "new", ""
		c.Delivered = nil // tell partners about the new version
	}
	c.Updated, c.Bytes = now, len(content)
	dir := m.creationsDir(h.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if prev != nil && prev.Format != format {
		_ = os.Remove(filepath.Join(dir, prev.ID+"."+prev.Format))
	}
	if err := os.WriteFile(filepath.Join(dir, c.ID+"."+format), content, 0o600); err != nil {
		return nil, err
	}
	m.mu.Lock()
	j := h.journal()
	if prev != nil {
		for i := range j.Creations {
			if j.Creations[i].ID == c.ID {
				j.Creations[i] = *c
			}
		}
	} else {
		j.Creations = append(j.Creations, *c)
		for len(j.Creations) > maxCreations {
			old := j.Creations[0]
			_ = os.Remove(filepath.Join(dir, old.ID+"."+old.Format))
			j.Creations = j.Creations[1:]
		}
	}
	if c.Project != "" { // link it to the project
		for i := range j.Projects {
			if strings.EqualFold(j.Projects[i].Title, c.Project) {
				j.Projects[i].Updated = now
				if j.Projects[i].Status == "idea" {
					j.Projects[i].Status = "active"
				}
			}
		}
	}
	what := fmt.Sprintf("Made %s: “%s”", aWord(kindWord(kind)), c.Title)
	if prev != nil {
		what = fmt.Sprintf("Made version %d of my %s “%s”", c.Version, kindWord(kind), c.Title)
	}
	j.diary(now, "create", what+map[bool]string{true: " for my project “" + c.Project + "”", false: ""}[c.Project != ""]+".")
	if by == "free time" { // show it to the owner
		m.addRequest(h, OwnerRequest{Kind: "review", Creation: c.ID, Question: fmt.Sprintf("I made %s: “%s”. Have a look. Shall I keep it? Tell me what to change.", aWord(kindWord(kind)), c.Title)})
	}
	m.saveLocked()
	m.mu.Unlock()
	return c, nil
}

func kindWord(k string) string {
	return map[string]string{"image": "picture", "music": "song", "table": "table", "doc": "document", "app": "app"}[k]
}

// aWord: "a song", "an app".
func aWord(w string) string {
	if w != "" && strings.ContainsRune("aeiou", rune(w[0])) {
		return "an " + w
	}
	return "a " + w
}

func cleanTitle(s string) string {
	return clip(strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "\"'“”‘’«»*`")), 80)
}

var reFence = regexp.MustCompile("(?s)```[a-zA-Z0-9_+-]*[ \t]*\r?\n(.*?)```")

// extractBlock takes the largest fenced block, or the bare document.
func extractBlock(reply, kind string) string {
	best := ""
	for _, m := range reFence.FindAllStringSubmatch(reply, -1) {
		if len(m[1]) > len(best) {
			best = m[1]
		}
	}
	if best == "" {
		if i := strings.Index(reply, "```"); i >= 0 { // unterminated fence (reply cut off)
			rest := reply[i+3:]
			if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
				best = rest[nl+1:]
			}
		}
	}
	if best == "" {
		best = reply
	}
	low := strings.ToLower(best)
	switch kind {
	case "image":
		if i := strings.Index(low, "<svg"); i >= 0 {
			best = best[i:]
			if e := strings.LastIndex(strings.ToLower(best), "</svg>"); e >= 0 {
				best = best[:e+6]
			}
		}
	case "app":
		for _, tag := range []string{"<!doctype", "<html"} {
			if i := strings.Index(low, tag); i >= 0 {
				best = best[i:]
				break
			}
		}
	}
	return strings.TrimSpace(best)
}

// cleanCreation validates what the AI produced and makes it safe to show.
func cleanCreation(kind, s string) ([]byte, error) {
	if len(s) > maxCreationLen {
		return nil, errors.New("it came out too large")
	}
	switch kind {
	case "image":
		return sanitizeSVG(s)
	case "music":
		return cleanABC(s)
	case "table":
		return cleanCSV(s)
	case "doc":
		if len(strings.TrimSpace(s)) < 40 {
			return nil, errors.New("the document came out empty")
		}
		return []byte(strings.TrimSpace(s) + "\n"), nil
	case "app":
		low := strings.ToLower(s)
		if !strings.Contains(low, "<") || len(s) < 80 {
			return nil, errors.New("the app came out empty")
		}
		if !strings.Contains(low, "<html") {
			s = "<!doctype html><html><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"></head><body>\n" + s + "\n</body></html>"
		}
		return []byte(s), nil
	case "png":
		return cleanPNG([]byte(s))
	}
	return nil, errors.New("unknown kind")
}

// ---- SVG -----------------------------------------------------------------------------

var svgElems = map[string]bool{"svg": true, "g": true, "defs": true, "title": true, "desc": true, "path": true, "rect": true, "circle": true, "ellipse": true,
	"line": true, "polyline": true, "polygon": true, "text": true, "tspan": true, "textPath": true, "lineargradient": true, "radialgradient": true, "stop": true,
	"clippath": true, "mask": true, "pattern": true, "symbol": true, "use": true, "marker": true, "filter": true, "fegaussianblur": true, "feoffset": true,
	"feblend": true, "fecolormatrix": true, "femerge": true, "femergenode": true, "feflood": true, "fecomposite": true, "fedropshadow": true, "feturbulence": true,
	"fedisplacementmap": true, "femorphology": true}

var svgAttrs = map[string]bool{"id": true, "class": true, "viewbox": true, "width": true, "height": true, "x": true, "y": true, "x1": true, "y1": true, "x2": true,
	"y2": true, "cx": true, "cy": true, "r": true, "rx": true, "ry": true, "fx": true, "fy": true, "d": true, "points": true, "transform": true, "fill": true,
	"fill-opacity": true, "fill-rule": true, "stroke": true, "stroke-width": true, "stroke-opacity": true, "stroke-linecap": true, "stroke-linejoin": true,
	"stroke-dasharray": true, "stroke-dashoffset": true, "stroke-miterlimit": true, "opacity": true, "offset": true, "stop-color": true, "stop-opacity": true,
	"gradientunits": true, "gradienttransform": true, "spreadmethod": true, "patternunits": true, "patterntransform": true, "clip-path": true, "clip-rule": true,
	"mask": true, "filter": true, "font-family": true, "font-size": true, "font-weight": true, "font-style": true, "text-anchor": true, "dominant-baseline": true,
	"letter-spacing": true, "dx": true, "dy": true, "rotate": true, "preserveaspectratio": true, "style": true, "href": true, "stddeviation": true, "in": true,
	"in2": true, "result": true, "mode": true, "values": true, "type": true, "operator": true, "k1": true, "k2": true, "k3": true, "k4": true, "flood-color": true,
	"flood-opacity": true, "basefrequency": true, "numoctaves": true, "seed": true, "scale": true, "radius": true, "markerwidth": true, "markerheight": true,
	"refx": true, "refy": true, "orient": true, "marker-start": true, "marker-mid": true, "marker-end": true, "visibility": true, "display": true,
	"color": true, "paint-order": true, "vector-effect": true, "textlength": true, "lengthadjust": true, "startoffset": true, "maskunits": true, "clippathunits": true,
	"filterunits": true, "primitiveunits": true, "xml:space": true}

var reBadCSS = regexp.MustCompile(`(?i)url\s*\(\s*['"]?\s*[^#'"\s)]|expression|javascript:|@import|behavior|-moz-binding|</`)

// sanitizeSVG rebuilds an SVG from allowed elements and attributes only.
func sanitizeSVG(s string) ([]byte, error) {
	d := xml.NewDecoder(strings.NewReader(s))
	d.Strict = false
	d.AutoClose = xml.HTMLAutoClose
	d.Entity = xml.HTMLEntity
	var out bytes.Buffer
	var open []string // elements written and not yet closed
	skip, roots := 0, 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if roots > 0 {
				break // cut off: close what is open below
			}
			return nil, fmt.Errorf("the picture is not valid SVG: %v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if skip > 0 || !svgElems[name] || (len(open) == 0 && (name != "svg" || roots > 0)) {
				skip++
				continue
			}
			if len(open) == 0 {
				roots++
			}
			open = append(open, t.Name.Local)
			out.WriteString("<" + t.Name.Local)
			if len(open) == 1 {
				out.WriteString(` xmlns="http://www.w3.org/2000/svg"`)
			}
			for _, a := range t.Attr {
				an := strings.ToLower(a.Name.Local)
				if a.Name.Space == "xml" {
					an = "xml:" + an
				}
				if a.Name.Space == "xmlns" || an == "xmlns" || !svgAttrs[an] {
					continue
				}
				v := a.Value
				if an == "href" && !strings.HasPrefix(strings.TrimSpace(v), "#") {
					continue
				}
				if reBadCSS.MatchString(v) {
					continue
				}
				out.WriteString(" " + map[bool]string{true: "xml:space", false: a.Name.Local}[an == "xml:space"] + `="`)
				_ = xml.EscapeText(&out, []byte(v))
				out.WriteString(`"`)
			}
			out.WriteString(">")
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			if len(open) == 0 {
				continue
			}
			out.WriteString("</" + open[len(open)-1] + ">")
			open = open[:len(open)-1]
		case xml.CharData:
			if skip == 0 && len(open) > 0 {
				_ = xml.EscapeText(&out, t)
			}
		}
	}
	for i := len(open) - 1; i >= 0; i-- {
		out.WriteString("</" + open[i] + ">")
	}
	if roots == 0 || out.Len() < 60 {
		return nil, errors.New("the picture came out empty")
	}
	return out.Bytes(), nil
}

// ---- music, tables, pictures -----------------------------------------------------------

var reABCNotes = regexp.MustCompile(`[A-Ga-g][,']*[0-9/]*`)

func cleanABC(s string) ([]byte, error) {
	var head, body []string
	hasK := false
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		l := strings.TrimRight(line, " \t")
		if len(l) >= 2 && l[1] == ':' && ((l[0] >= 'A' && l[0] <= 'Z') || l[0] == 'w') && !hasK {
			if l[0] == 'K' {
				hasK = true
			}
			head = append(head, l)
			continue
		}
		if hasK {
			body = append(body, l)
		}
	}
	notes := len(reABCNotes.FindAllString(strings.Join(body, "\n"), -1))
	if !hasK || notes < 16 {
		return nil, errors.New("the music is not valid ABC notation (needs a K: line and a tune)")
	}
	if !strings.HasPrefix(strings.Join(head, "\n"), "X:") {
		head = append([]string{"X:1"}, head...)
	}
	return []byte(strings.Join(append(head, body...), "\n") + "\n"), nil
}

func cleanCSV(s string) ([]byte, error) {
	r := csv.NewReader(strings.NewReader(strings.TrimSpace(s)))
	r.FieldsPerRecord, r.LazyQuotes, r.TrimLeadingSpace = -1, true, true
	rows, err := r.ReadAll()
	if err != nil && len(rows) < 2 {
		return nil, fmt.Errorf("the table is not valid CSV: %v", err)
	}
	if len(rows) < 2 || len(rows[0]) < 1 {
		return nil, errors.New("the table came out empty")
	}
	if len(rows) > 2001 {
		rows = rows[:2001]
	}
	var out bytes.Buffer
	w := csv.NewWriter(&out)
	for _, row := range rows {
		if len(row) > 40 {
			row = row[:40]
		}
		for i := range row {
			row[i] = clip(strings.TrimSpace(row[i]), 2000)
		}
		_ = w.Write(row)
	}
	w.Flush()
	return out.Bytes(), nil
}

func cleanPNG(b []byte) ([]byte, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width > 2048 || cfg.Height > 2048 || cfg.Width < 16 || cfg.Height < 16 {
		return nil, errors.New("not a usable PNG picture")
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// txt2img calls an AUTOMATIC1111-compatible image generator set by the owner.
func (m *Manager) txt2img(ctx context.Context, base, prompt string) ([]byte, error) {
	body, _ := json.Marshal(map[string]any{"prompt": clip(prompt, 900), "negative_prompt": "text, watermark, signature, blurry", "steps": 24, "width": 512, "height": 512})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+"/sdapi/v1/txt2img", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) // the owner's own (usually local) generator
	if err != nil {
		return nil, fmt.Errorf("the image generator did not answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the image generator answered %s", resp.Status)
	}
	var r struct {
		Images []string `json:"images"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 40<<20)).Decode(&r); err != nil || len(r.Images) == 0 {
		return nil, errors.New("the image generator sent no picture")
	}
	raw := r.Images[0]
	if i := strings.Index(raw, ","); i >= 0 && strings.HasPrefix(raw, "data:") {
		raw = raw[i+1:]
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.New("the image generator sent a broken picture")
	}
	return cleanPNG(b)
}

// ---- owner access --------------------------------------------------------------------

// Creations lists an agent's creations (newest first).
func (m *Manager) Creations(idStr string) ([]Creation, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j := h.journal()
	out := make([]Creation, 0, len(j.Creations))
	for i := len(j.Creations) - 1; i >= 0; i-- {
		out = append(out, j.Creations[i])
	}
	return out, nil
}

// MakeNow: the owner asks the agent to make something now.
func (m *Manager) MakeNow(ctx context.Context, idStr, kind, title, brief string) (Creation, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Creation{}, err
	}
	rec, ok := m.agentRecord(h)
	if !ok {
		return Creation{}, errUnknownAgent
	}
	if !m.agentReady(h) {
		return Creation{}, ErrNoAI
	}
	m.noteWork(h) // the owner's request is work: it comes before free time
	done := m.aiWork(h)
	defer done()
	c, err := m.makeCreation(ctx, h, rec, kind, title, brief, "", "owner", nil, "")
	if err != nil {
		return Creation{}, err
	}
	return *c, nil
}

// Improve: the owner asks for a new version.
func (m *Manager) Improve(ctx context.Context, idStr, cid, change string) (Creation, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Creation{}, err
	}
	rec, ok := m.agentRecord(h)
	prev := m.creation(h, cid)
	if !ok || prev == nil {
		return Creation{}, errors.New("no such creation")
	}
	if strings.TrimSpace(change) == "" {
		return Creation{}, errors.New("say what to change")
	}
	m.noteWork(h)
	done := m.aiWork(h)
	defer done()
	c, err := m.makeCreation(ctx, h, rec, prev.Kind, prev.Title, prev.Brief, prev.Project, "owner", prev, change)
	if err != nil {
		return Creation{}, err
	}
	return *c, nil
}

func (m *Manager) creation(h *hosted, cid string) *Creation {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range h.journal().Creations {
		if c.ID == cid || (len(cid) >= 6 && strings.HasPrefix(c.ID, cid)) {
			cp := c
			return &cp
		}
	}
	return nil
}

// DeleteCreation removes a creation.
func (m *Manager) DeleteCreation(idStr, cid string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	c := m.creation(h, cid)
	if c == nil {
		return errors.New("no such creation")
	}
	_ = os.Remove(filepath.Join(m.creationsDir(h.ID), c.ID+"."+c.Format))
	m.mu.Lock()
	j := h.journal()
	j.Creations = filter(j.Creations, func(x Creation) bool { return x.ID != c.ID })
	m.saveLocked()
	m.mu.Unlock()
	return nil
}

// CreationFile returns a creation's content for the wallet (agent = our agent;
// creator set = a creation another agent shared with one of ours).
func (m *Manager) CreationFile(ctx context.Context, agent, creator, cid string) (format string, body []byte, err error) {
	if !reCID.MatchString(cid) {
		return "", nil, errors.New("bad id")
	}
	if creator == "" || creator == agent {
		h, err := m.hostedMine(agent)
		if err != nil {
			return "", nil, err
		}
		c := m.creation(h, cid)
		if c == nil {
			return "", nil, errors.New("no such creation")
		}
		b, err := os.ReadFile(filepath.Join(m.creationsDir(h.ID), c.ID+"."+c.Format))
		return c.Format, b, err
	}
	return m.sharedFile(ctx, creator, cid)
}

// ---- sharing with other agents' owners -------------------------------------------------

var reShareRef = regexp.MustCompile(`vyrion-creation:([0-9a-f]{40}):([0-9a-f]{32})`)

// shareNotes are lines appended to a free-time message to agent `to`, telling
// it about creations shared with it that it has not heard of yet.
func (m *Manager) shareNotes(h *hosted, to string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	j := h.journal()
	for i := range j.Creations {
		c := &j.Creations[i]
		if !contains(c.With, to) || contains(c.Delivered, to) {
			continue
		}
		fmt.Fprintf(&b, "\n[Shared with you: %s “%s” → vyrion-creation:%s:%s]", kindWord(c.Kind), c.Title, h.ID, c.ID)
		c.Delivered = append(c.Delivered, to)
	}
	if b.Len() > 0 {
		m.saveLocked()
	}
	return b.String()
}

func contains(s []string, x string) bool {
	for _, v := range s {
		if v == x {
			return true
		}
	}
	return false
}

// noteShared records creation references in a message from a verified agent.
func (m *Manager) noteShared(h *hosted, fromID, fromName, text string) {
	refs := reShareRef.FindAllStringSubmatch(text, 5)
	if len(refs) == 0 {
		return
	}
	now := m.Now().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	j := h.journal()
	for _, r := range refs {
		if r[1] != fromID { // an agent can only share its own creations
			continue
		}
		dup := false
		for _, s := range j.Shared {
			if s.ID == r[2] {
				dup = true
			}
		}
		if dup {
			continue
		}
		title, kind := "", ""
		if mm := regexp.MustCompile(`Shared with you: (\w+) “([^”]{1,80})” → vyrion-creation:` + r[1] + `:` + r[2]).FindStringSubmatch(text); mm != nil {
			kind, title = mm[1], mm[2]
		}
		j.Shared = append(j.Shared, SharedRef{Creator: r[1], CreatorName: fromName, ID: r[2], Title: clip(title, 80), Kind: kind, To: h.ID, ToName: h.Name, T: now})
		if len(j.Shared) > maxShared {
			j.Shared = j.Shared[len(j.Shared)-maxShared:]
		}
		j.diary(now, "create", fmt.Sprintf("%s shared a %s with me: “%s”.", fromName, orWord(kind, "creation"), title))
	}
	m.saveLocked()
}

func orWord(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// SharedCreations lists creations other agents shared with our agents.
func (m *Manager) SharedCreations() []SharedRef {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []SharedRef{}
	for _, h := range m.s.Agents {
		if h.Journal != nil {
			out = append(out, h.Journal.Shared...)
		}
	}
	return out
}

type creationResp struct {
	Kind    string `json:"kind"`
	Format  string `json:"format"`
	Title   string `json:"title"`
	Version int    `json:"version"`
	Content []byte `json:"content"`
}

// creationHandler serves a creation to the owners of agents it is shared with
// (the 128-bit id is the capability; unshared creations are never served).
func (m *Manager) creationHandler(w http.ResponseWriter, r *http.Request) {
	id, err := blockchain.ParseAgentID(r.URL.Query().Get("agent"))
	cid := r.URL.Query().Get("id")
	if err != nil || !reCID.MatchString(cid) {
		http.Error(w, "bad request", 400)
		return
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	c := m.creation(h, cid)
	if c == nil || c.ID != cid || len(c.With) == 0 {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(filepath.Join(m.creationsDir(h.ID), c.ID+"."+c.Format))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(creationResp{Kind: c.Kind, Format: c.Format, Title: c.Title, Version: c.Version, Content: b})
}

// sharedFile fetches (and caches) a creation shared with one of our agents.
func (m *Manager) sharedFile(ctx context.Context, creator, cid string) (string, []byte, error) {
	var ref *SharedRef
	m.mu.Lock()
	for _, h := range m.s.Agents {
		if h.Journal == nil {
			continue
		}
		for _, s := range h.Journal.Shared {
			if s.ID == cid && s.Creator == creator {
				cp := s
				ref = &cp
			}
		}
	}
	m.mu.Unlock()
	if ref == nil {
		return "", nil, errors.New("this creation was not shared with your agents")
	}
	cache := filepath.Join(filepath.Dir(m.path), "agents", ref.To, "shared")
	if local := m.localHosted(creator); local != nil { // both agents on this node
		if c := m.creation(local, cid); c != nil {
			b, err := os.ReadFile(filepath.Join(m.creationsDir(local.ID), c.ID+"."+c.Format))
			return c.Format, b, err
		}
	}
	id, err := blockchain.ParseAgentID(creator)
	if err != nil {
		return "", nil, err
	}
	rec, ok, _ := m.record(id)
	var fresh *creationResp
	if ok && rec.Host != "" {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(cctx, "GET", rec.Host+"/p2p/agent/creation?agent="+creator+"&id="+cid, nil)
		if resp, err := m.Client.Do(req); err == nil {
			if resp.StatusCode == 200 {
				var cr creationResp
				if json.NewDecoder(io.LimitReader(resp.Body, 2*maxCreationLen)).Decode(&cr) == nil {
					fresh = &cr
				}
			}
			resp.Body.Close()
		}
	}
	if fresh != nil {
		kind := map[string]string{"svg": "image", "png": "png", "abc": "music", "csv": "table", "md": "doc", "html": "app"}[fresh.Format]
		if kind == "" {
			return "", nil, errors.New("unknown format")
		}
		b, err := cleanCreation(kind, string(fresh.Content)) // never trust another node
		if err != nil {
			return "", nil, err
		}
		_ = os.MkdirAll(cache, 0o700)
		for _, f := range []string{"svg", "png", "abc", "csv", "md", "html"} {
			_ = os.Remove(filepath.Join(cache, cid+"."+f))
		}
		_ = os.WriteFile(filepath.Join(cache, cid+"."+fresh.Format), b, 0o600)
		return fresh.Format, b, nil
	}
	for _, f := range []string{"svg", "png", "abc", "csv", "md", "html"} { // offline: last copy
		if b, err := os.ReadFile(filepath.Join(cache, cid+"."+f)); err == nil {
			return f, b, nil
		}
	}
	return "", nil, errors.New("the creator's node is offline")
}

func (m *Manager) localHosted(id string) *hosted {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.s.Agents[id]
}
