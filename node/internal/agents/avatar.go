package agents

// Agent pictures and voices.
//
// Pictures: the owner uploads a PNG, JPEG or GIF; it is decoded, cropped to a
// square and re-encoded as a 256×256 PNG (which also drops metadata such as
// GPS location and anything hidden in the file). Other nodes fetch it from
// the agent's host and only accept it when its hash is signed by the agent's
// on-chain wallet key; they re-encode it again before showing it. Agents
// without a picture get a generated icon.
//
// Voices: a voice profile (language, style, speed, pitch, greeting) that
// wallets use to speak the agent's replies with the speech voices installed
// on the listener's device. By default the agent says it is an AI at the
// start of a call.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/safefile"
)

const (
	avatarSize       = 256
	maxAvatarUpload  = 5 << 20
	maxAvatarPixels  = 40_000_000
	maxRemoteAvatar  = 600 << 10
	remoteAvatarTTL  = 24 * time.Hour
	remoteMissingTTL = time.Hour
)

func avatarStatement(agent, sha string) []byte {
	return []byte("vyrion-agent-avatar-v1|" + agent + "|" + sha)
}

// processImage decodes an image, crops it to a centred square and returns a
// size×size PNG.
func processImage(data []byte, size int) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("not a PNG, JPEG or GIF picture")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxAvatarPixels {
		return nil, errors.New("picture is too large (max 40 megapixels)")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("could not read the picture")
	}
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	x0, y0 := b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2
	sq := image.NewNRGBA(image.Rect(0, 0, side, side))
	draw.Draw(sq, sq.Bounds(), src, image.Pt(x0, y0), draw.Src)
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	// Area-average resampling (good for shrinking; nearest for enlarging).
	for y := 0; y < size; y++ {
		sy0, sy1 := y*side/size, max((y+1)*side/size, y*side/size+1)
		for x := 0; x < size; x++ {
			sx0, sx1 := x*side/size, max((x+1)*side/size, x*side/size+1)
			var r, g, bb, a, n uint64
			for yy := sy0; yy < sy1 && yy < side; yy++ {
				off := yy*sq.Stride + sx0*4
				for xx := sx0; xx < sx1 && xx < side; xx++ {
					p := sq.Pix[off : off+4]
					r, g, bb, a = r+uint64(p[0]), g+uint64(p[1]), bb+uint64(p[2]), a+uint64(p[3])
					n++
					off += 4
				}
			}
			if n == 0 {
				continue
			}
			o := y*dst.Stride + x*4
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8(r/n), uint8(g/n), uint8(bb/n), uint8(a/n)
		}
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (m *Manager) avatarPath(id string) string {
	return filepath.Join(filepath.Dir(m.path), "agents", id, "avatar.png")
}

// SetAvatar stores the agent's picture (any PNG/JPEG/GIF; re-encoded).
func (m *Manager) SetAvatar(idStr string, data []byte) (string, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return "", err
	}
	if len(data) > maxAvatarUpload {
		return "", errors.New("picture file too large (max 5 MB)")
	}
	img, err := processImage(data, avatarSize)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(m.avatarPath(h.ID)), 0o700); err != nil {
		return "", err
	}
	if err := safefile.Write(m.avatarPath(h.ID), img, 0o600); err != nil {
		return "", err
	}
	sum := sha256.Sum256(img)
	m.mu.Lock()
	h.Avatar = hex.EncodeToString(sum[:])
	m.saveLocked()
	m.mu.Unlock()
	return h.Avatar, nil
}

// RemoveAvatar goes back to the generated icon.
func (m *Manager) RemoveAvatar(idStr string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	_ = os.Remove(m.avatarPath(h.ID))
	m.mu.Lock()
	h.Avatar = ""
	m.saveLocked()
	m.mu.Unlock()
	return nil
}

var (
	iconMu    sync.Mutex
	iconCache = map[string][]byte{}
)

// identicon is a generated 5×5 symmetric icon for agents without a picture.
func identicon(id string) []byte {
	iconMu.Lock()
	defer iconMu.Unlock()
	if b, ok := iconCache[id]; ok {
		return b
	}
	h := sha256.Sum256([]byte("vyrion-identicon|" + id))
	hue := float64(uint16(h[0])<<8|uint16(h[1])) / 65535 * 360
	fg := hsl(hue, 0.75, 0.62)
	bg := color.NRGBA{17, 17, 28, 255}
	img := image.NewNRGBA(image.Rect(0, 0, 160, 160))
	draw.Draw(img, img.Bounds(), &image.Uniform{bg}, image.Point{}, draw.Src)
	cell, pad := 24, 20
	for y := 0; y < 5; y++ {
		for x := 0; x < 3; x++ {
			if h[2+y*3+x]&1 == 0 {
				continue
			}
			for _, cx := range []int{x, 4 - x} {
				r := image.Rect(pad+cx*cell, pad+y*cell, pad+(cx+1)*cell, pad+(y+1)*cell)
				draw.Draw(img, r, &image.Uniform{fg}, image.Point{}, draw.Src)
			}
		}
	}
	var out bytes.Buffer
	_ = png.Encode(&out, img)
	if len(iconCache) > 2000 {
		iconCache = map[string][]byte{}
	}
	iconCache[id] = out.Bytes()
	return out.Bytes()
}

func hsl(h, s, l float64) color.NRGBA {
	c := (1 - abs(2*l-1)) * s
	x := c * (1 - abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g = c, x
	case h < 120:
		r, g = x, c
	case h < 180:
		g, b = c, x
	case h < 240:
		g, b = x, c
	case h < 300:
		r, b = x, c
	default:
		r, b = c, x
	}
	return color.NRGBA{uint8((r + m) * 255), uint8((g + m) * 255), uint8((b + m) * 255), 255}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

type remoteAvatar struct {
	img     []byte
	fetched time.Time
}

var (
	remoteMu   sync.Mutex
	remoteImgs = map[string]remoteAvatar{}
)

// AvatarPNG returns the picture to show for an agent: its own picture if it is
// hosted here, a verified copy of a remote agent's picture (remote=true), or
// the generated icon.
func (m *Manager) AvatarPNG(ctx context.Context, idStr string, remote bool) []byte {
	id, err := blockchain.ParseAgentID(idStr)
	if err != nil {
		if id, err = m.Resolve(idStr); err != nil {
			return identicon(idStr)
		}
	}
	key := id.String()
	m.mu.Lock()
	h := m.s.Agents[key]
	m.mu.Unlock()
	if h != nil {
		if b, err := os.ReadFile(m.avatarPath(key)); err == nil {
			return b
		}
		return identicon(key)
	}
	if !remote {
		return identicon(key)
	}
	remoteMu.Lock()
	c, ok := remoteImgs[key]
	remoteMu.Unlock()
	if ok && (len(c.img) > 0 && time.Since(c.fetched) < remoteAvatarTTL || len(c.img) == 0 && time.Since(c.fetched) < remoteMissingTTL) {
		if len(c.img) == 0 {
			return identicon(key)
		}
		return c.img
	}
	img := m.fetchRemoteAvatar(ctx, id)
	remoteMu.Lock()
	if len(remoteImgs) > 3000 {
		remoteImgs = map[string]remoteAvatar{}
	}
	remoteImgs[key] = remoteAvatar{img: img, fetched: time.Now()}
	remoteMu.Unlock()
	if len(img) == 0 {
		return identicon(key)
	}
	return img
}

// publicProfile is what /p2p/agent/profile returns.
type publicProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Persona     string `json:"persona"`
	PersonaHash string `json:"persona_hash"`
	AvatarSHA   string `json:"avatar_sha,omitempty"`
	AvatarSig   string `json:"avatar_sig,omitempty"`
	WalletPub   string `json:"wallet_pub,omitempty"`
	Voice       *Voice `json:"voice,omitempty"`
}

func (m *Manager) fetchProfile(ctx context.Context, rec blockchain.AgentRecord) (publicProfile, error) {
	var p publicProfile
	if rec.Host == "" {
		return p, errors.New("no public host")
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "GET", rec.Host+"/p2p/agent/profile?id="+rec.ID.String(), nil)
	resp, err := m.Client.Do(req)
	if err != nil {
		return p, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return p, fmt.Errorf("host answered %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&p); err != nil {
		return p, err
	}
	return p, nil
}

func (m *Manager) fetchRemoteAvatar(ctx context.Context, id blockchain.AgentID) []byte {
	rec, ok, _ := m.record(id)
	if !ok || !rec.Public() || rec.Host == "" {
		return nil
	}
	p, err := m.fetchProfile(ctx, rec)
	if err != nil || p.AvatarSHA == "" {
		return nil
	}
	wp, err := hex.DecodeString(p.WalletPub)
	sig, err2 := hex.DecodeString(p.AvatarSig)
	if err != nil || err2 != nil || len(wp) != ed25519.PublicKeySize || blockchain.HashPub(wp) != rec.Wallet ||
		!ed25519.Verify(wp, avatarStatement(id.String(), p.AvatarSHA), sig) {
		return nil // not signed by the agent's on-chain wallet
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "GET", rec.Host+"/p2p/agent/avatar?id="+id.String(), nil)
	resp, err := m.Client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteAvatar+1))
	if err != nil || resp.StatusCode != 200 || len(data) > maxRemoteAvatar {
		return nil
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.AvatarSHA {
		return nil
	}
	img, err := processImage(data, avatarSize) // re-encode before showing
	if err != nil {
		return nil
	}
	return img
}

// localProfile builds the public profile of an agent hosted here.
func (m *Manager) localProfile(h *hosted, rec blockchain.AgentRecord) publicProfile {
	m.mu.Lock()
	p := publicProfile{ID: rec.ID.String(), Name: rec.Name, Persona: h.Persona, PersonaHash: hex.EncodeToString(rec.PersonaHash[:]), AvatarSHA: h.Avatar}
	if h.Voice != nil && h.Voice.Enabled {
		v := m.voiceWithGreeting(h, *h.Voice)
		p.Voice = &v
	}
	m.mu.Unlock()
	if p.AvatarSHA != "" {
		k := h.key()
		p.WalletPub = hex.EncodeToString(k.Public)
		p.AvatarSig = hex.EncodeToString(ed25519.Sign(k.Private, avatarStatement(p.ID, p.AvatarSHA)))
	}
	return p
}

// ---- voice --------------------------------------------------------------------------

// Voice is how an agent sounds. Wallets speak with the closest voice installed
// on the listener's device.
type Voice struct {
	Enabled    bool     `json:"enabled"`
	Lang       string   `json:"lang"`                  // e.g. en-US
	Style      string   `json:"style"`                 // female | male | neutral (preference)
	VoiceName  string   `json:"voice_name,omitempty"`  // a specific voice, if the listener has it
	VoiceNames []string `json:"voice_names,omitempty"` // preferred voices on the owner's different devices (first one found is used)
	Character  string   `json:"character,omitempty"`   // natural warm bright deep calm energetic storyteller robot
	Rate       float64  `json:"rate"`                  // 0.5–2
	Pitch      float64  `json:"pitch"`                 // 0–2
	Greeting   string   `json:"greeting,omitempty"`    // first words of a call
	DiscloseAI bool     `json:"disclose_ai"`           // start calls by saying it is an AI
}

func defaultVoice() Voice {
	return Voice{Lang: "en-US", Style: "neutral", Rate: 1, Pitch: 1, DiscloseAI: true}
}

var reLang = func(s string) bool {
	if len(s) < 2 || len(s) > 16 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// VoiceOf returns an agent's voice (hosted here: always; elsewhere: from its host).
func (m *Manager) VoiceOf(ctx context.Context, idStr string) (Voice, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return Voice{}, err
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	if h != nil {
		v := defaultVoice()
		if h.Voice != nil {
			v = *h.Voice
		}
		v = m.voiceWithGreeting(h, v)
		m.mu.Unlock()
		return v, nil
	}
	m.mu.Unlock()
	rec, ok, _ := m.record(id)
	if !ok {
		return Voice{}, errors.New("no such agent")
	}
	p, err := m.fetchProfile(ctx, rec)
	if err != nil || p.Voice == nil {
		v := defaultVoice()
		v.Greeting = fmt.Sprintf("Hi, this is %s, an AI assistant. How can I help?", rec.Name)
		return v, nil
	}
	return *p.Voice, nil
}

// voiceWithGreeting fills the greeting (with the AI disclosure when on). m.mu held.
func (m *Manager) voiceWithGreeting(h *hosted, v Voice) Voice {
	if strings.TrimSpace(v.Greeting) == "" {
		v.Greeting = fmt.Sprintf("Hi, this is %s. How can I help you today?", h.Name)
	}
	if v.DiscloseAI && !reAIWord.MatchString(v.Greeting) {
		rest := strings.TrimSpace(strings.TrimPrefix(v.Greeting, "Hi, this is "+h.Name+"."))
		rest = strings.TrimSpace(reHello.ReplaceAllString(rest, ""))
		v.Greeting = strings.TrimSpace(fmt.Sprintf("Hi, this is %s, an AI assistant. ", h.Name) + rest)
	}
	return v
}

var (
	reAIWord = regexp.MustCompile(`(?i)\b(ai|a\.i\.|artificial intelligence|virtual assistant|bot)\b`)
	reHello  = regexp.MustCompile(`(?i)^(hi|hello|hey|good (morning|afternoon|evening))\b[!,.]*\s*`)
)

// SetVoice saves an agent's voice profile.
func (m *Manager) SetVoice(idStr string, v Voice) (Voice, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Voice{}, err
	}
	if v.Lang == "" {
		v.Lang = "en-US"
	}
	if !reLang(v.Lang) {
		return Voice{}, errors.New("language must look like en-US")
	}
	switch v.Style {
	case "", "neutral":
		v.Style = "neutral"
	case "female", "male":
	default:
		return Voice{}, errors.New("style must be female, male or neutral")
	}
	if v.Rate == 0 {
		v.Rate = 1
	}
	if v.Pitch == 0 {
		v.Pitch = 1
	}
	if v.Rate < 0.5 || v.Rate > 2 || v.Pitch < 0 || v.Pitch > 2 {
		return Voice{}, errors.New("speed must be 0.5–2 and pitch 0–2")
	}
	v.VoiceName, v.Greeting = clip(strings.TrimSpace(v.VoiceName), 100), clip(strings.TrimSpace(v.Greeting), 300)
	var names []string
	seen := map[string]bool{}
	for _, n := range append([]string{v.VoiceName}, v.VoiceNames...) {
		n = clip(strings.TrimSpace(n), 100)
		if n != "" && !seen[n] && len(names) < 8 {
			seen[n] = true
			names = append(names, n)
		}
	}
	v.VoiceNames = names
	switch v.Character {
	case "", "natural", "warm", "bright", "deep", "calm", "energetic", "storyteller", "robot":
	default:
		v.Character = ""
	}
	m.mu.Lock()
	h.Voice = &v
	m.saveLocked()
	out := m.voiceWithGreeting(h, v)
	m.mu.Unlock()
	return out, nil
}
