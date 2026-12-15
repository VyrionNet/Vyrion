package nat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/safefile"
)

// Options configures how this node makes itself reachable.
type Options struct {
	Port        int    // P2P port
	ExternalURL string // set by the user: use it, skip detection
	UPnP        bool   // try router port mapping
	RelayURL    string // fixed relay ("" = pick one from peers)
	UseRelay    bool   // fall back to a relay when unreachable
	DataDir     string // relay.json lives here
	Peers       func() []string
	Handler     http.Handler // this node's P2P handler (served through a relay)
	OnChange    func(Status) // called when the public URL changes
	Log         *slog.Logger
	Client      *http.Client
}

// Status is shown in the wallet and by getnetworkreach.
type Status struct {
	Mode       string `json:"mode"` // configured | direct | upnp | natpmp | relay | unreachable | checking
	URL        string `json:"public_url,omitempty"`
	ExternalIP string `json:"external_ip,omitempty"`
	Relay      string `json:"relay,omitempty"`
	Mapping    string `json:"port_mapping,omitempty"`
	Detail     string `json:"detail"`
	Checked    int64  `json:"checked_unix,omitempty"`
}

// Manager keeps the node reachable, re-checking periodically.
type Manager struct {
	o Options

	mu       sync.Mutex
	st       Status
	mapping  *Mapping
	tunnel   *Tunnel
	tcancel  context.CancelFunc
	recheck  chan struct{}
	lastURL  string
	relayCfg relayFile

	secMu    sync.Mutex
	secBase  string
	secAt    time.Time
	callTun  *Tunnel
	callStop context.CancelFunc
}

type relayFile struct {
	Relay      string `json:"relay"`
	Secret     string `json:"secret"`
	CallSecret string `json:"call_secret,omitempty"` // tunnel used only for calls (public nodes without https)
	CallRelay  string `json:"call_relay,omitempty"`
}

func NewManager(o Options) *Manager {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	m := &Manager{o: o, recheck: make(chan struct{}, 1), st: Status{Mode: "checking", Detail: "checking whether this node can be reached from the internet"}}
	if b, _, err := safefile.Read(m.relayPath(), func(b []byte) error { var r relayFile; return json.Unmarshal(b, &r) }); err == nil {
		_ = json.Unmarshal(b, &m.relayCfg)
	}
	if len(m.relayCfg.Secret) < 32 {
		m.relayCfg.Secret = NewSecret()
	}
	return m
}

func (m *Manager) relayPath() string { return filepath.Join(m.o.DataDir, "relay.json") }

func (m *Manager) relayInfo(ctx context.Context, relay string) (RelayInfo, error) {
	c, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, "GET", strings.TrimRight(relay, "/")+"/p2p/relay/info", nil)
	resp, err := m.o.Client.Do(req)
	if err != nil {
		return RelayInfo{}, err
	}
	defer resp.Body.Close()
	var ri RelayInfo
	err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&ri)
	return ri, err
}

func validHTTPS(u string) bool {
	p, err := url.Parse(u)
	return err == nil && p.Scheme == "https" && p.Host != "" && (p.Path == "" || p.Path == "/")
}

// SecureBase finds an https address callers can use when this node has no
// certificate of its own: through its relay, if that relay has https; else,
// for nodes reachable directly, through a separate call-only tunnel to a
// peer relay that has https. "" = none available. Checked every 5 minutes.
func (m *Manager) SecureBase(ctx context.Context) string {
	m.secMu.Lock()
	defer m.secMu.Unlock()
	if fresh := time.Since(m.secAt); (m.secBase == "" && fresh < time.Minute) || (m.secBase != "" && fresh < 5*time.Minute && (m.callTun == nil || m.callTun.Healthy())) {
		return m.secBase
	}
	m.secAt = time.Now()
	m.secBase = ""
	m.mu.Lock()
	t := m.tunnel
	m.mu.Unlock()
	if t != nil && t.Healthy() { // behind NAT: our relay
		if ri, err := m.relayInfo(ctx, t.Relay); err == nil && validHTTPS(ri.HTTPS) {
			m.secBase = strings.TrimRight(ri.HTTPS, "/") + "/r/" + TunnelID(t.Secret)
		}
		return m.secBase
	}
	// reachable directly but without a certificate: a call-only tunnel
	if m.callTun != nil && m.callTun.Healthy() {
		if ri, err := m.relayInfo(ctx, m.callTun.Relay); err == nil && validHTTPS(ri.HTTPS) {
			m.secBase = strings.TrimRight(ri.HTTPS, "/") + "/r/" + TunnelID(m.callTun.Secret)
			return m.secBase
		}
	}
	if m.callStop != nil {
		m.callStop()
		m.callTun, m.callStop = nil, nil
	}
	peers := m.o.Peers()
	if m.relayCfg.CallRelay != "" {
		peers = append([]string{m.relayCfg.CallRelay}, peers...)
	}
	for i, p := range peers {
		if i > 12 {
			break
		}
		ri, err := m.relayInfo(ctx, p)
		if err != nil || !ri.Relay || ri.Tunnels >= ri.Max || !validHTTPS(ri.HTTPS) {
			continue
		}
		m.mu.Lock()
		if len(m.relayCfg.CallSecret) < 32 {
			m.relayCfg.CallSecret = NewSecret()
		}
		sec := m.relayCfg.CallSecret
		m.mu.Unlock()
		ct := &Tunnel{Relay: strings.TrimRight(p, "/"), Secret: sec, Handler: m.o.Handler, Log: m.o.Log}
		tctx, cancel := context.WithCancel(context.Background())
		go ct.Run(tctx)
		for j := 0; j < 40 && !ct.Healthy(); j++ {
			time.Sleep(250 * time.Millisecond)
		}
		if !ct.Healthy() {
			cancel()
			continue
		}
		m.callTun, m.callStop = ct, cancel
		m.mu.Lock()
		m.relayCfg.CallRelay = ct.Relay
		b, _ := json.MarshalIndent(m.relayCfg, "", "  ")
		m.mu.Unlock()
		_ = safefile.Write(m.relayPath(), b, 0o600)
		m.secBase = strings.TrimRight(ri.HTTPS, "/") + "/r/" + TunnelID(sec)
		m.o.Log.Info("calls: https through relay", "relay", ct.Relay, "https", ri.HTTPS)
		return m.secBase
	}
	return ""
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}

// Recheck asks for a new check soon (e.g. after a peer was added).
func (m *Manager) Recheck() {
	select {
	case m.recheck <- struct{}{}:
	default:
	}
}

// Run checks at start and then every 15 minutes (every 30 s while nothing
// works), and re-checks at once if the relay tunnel drops, until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	defer m.shutdown()
	next := time.Now().Add(3 * time.Second)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.recheck:
		case <-tick.C:
			m.mu.Lock()
			down := m.tunnel != nil && !m.tunnel.Healthy() && time.Now().Unix()-m.st.Checked > 30
			m.mu.Unlock()
			if time.Now().Before(next) && !down {
				continue
			}
		}
		m.check(ctx)
		st := m.Status()
		if st.Mode == "unreachable" || st.Mode == "checking" {
			next = time.Now().Add(30 * time.Second)
		} else {
			next = time.Now().Add(15 * time.Minute)
		}
	}
}

func (m *Manager) shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tcancel != nil {
		m.tcancel()
	}
	m.mapping.Close()
}

func (m *Manager) set(st Status) {
	st.Checked = time.Now().Unix()
	m.mu.Lock()
	m.st = st
	changed := st.URL != m.lastURL
	m.lastURL = st.URL
	m.mu.Unlock()
	if changed && m.o.OnChange != nil {
		m.o.OnChange(st)
	}
	if changed {
		m.o.Log.Info("public address", "mode", st.Mode, "url", st.URL, "detail", st.Detail)
	}
}

func (m *Manager) check(ctx context.Context) {
	if m.o.ExternalURL != "" {
		m.set(Status{Mode: "configured", URL: m.o.ExternalURL, Detail: "using externalurl from your settings"})
		return
	}
	peers := m.o.Peers()
	if len(peers) == 0 {
		m.set(Status{Mode: "checking", Detail: "waiting for peers (add one with addnode=)"})
		return
	}
	var mapNote string
	if m.o.UPnP {
		m.mu.Lock()
		have := m.mapping != nil
		m.mu.Unlock()
		if !have {
			c, cancel := context.WithTimeout(ctx, 12*time.Second)
			mp, err := MapPort(c, m.o.Port, time.Hour, "Vyrion node")
			cancel()
			if err == nil {
				m.mu.Lock()
				m.mapping = mp
				m.mu.Unlock()
				m.o.Log.Info("router port mapping added", "method", mp.Method, "external_ip", mp.ExternalIP, "port", mp.Port)
			} else {
				mapNote = "router port mapping unavailable (" + err.Error() + ")"
			}
		}
	}
	// Ask peers to dial back.
	var seenIP string
	for i, p := range shuffle(peers) {
		if i >= 3 {
			break
		}
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		r, err := CheckReach(c, m.o.Client, p, m.o.Port)
		cancel()
		if err != nil {
			continue
		}
		seenIP = r.IP
		if r.Reachable {
			mode, detail := "direct", "reachable directly"
			m.mu.Lock()
			if m.mapping != nil {
				mode, detail = m.mapping.Method, "reachable through a port mapping on your router ("+strings.ToUpper(m.mapping.Method)+")"
			}
			m.stopTunnelLocked()
			m.mu.Unlock()
			m.set(Status{Mode: mode, URL: "http://" + net.JoinHostPort(r.IP, strconv.Itoa(m.o.Port)), ExternalIP: r.IP, Detail: detail,
				Mapping: m.mappingName()})
			return
		}
	}
	if !m.o.UseRelay {
		m.set(Status{Mode: "unreachable", ExternalIP: seenIP, Detail: join("not reachable from the internet and relays are off", mapNote)})
		return
	}
	// Behind NAT: use (or keep) a relay.
	m.mu.Lock()
	t := m.tunnel
	m.mu.Unlock()
	if t != nil && t.Healthy() {
		m.set(Status{Mode: "relay", URL: t.URL(), ExternalIP: seenIP, Relay: t.Relay, Detail: "behind NAT: reachable through relay " + t.Relay})
		return
	}
	for _, relay := range m.relayCandidates(ctx, peers) {
		if m.startTunnel(ctx, relay) {
			m.mu.Lock()
			t = m.tunnel
			m.mu.Unlock()
			m.set(Status{Mode: "relay", URL: t.URL(), ExternalIP: seenIP, Relay: relay, Detail: join("behind NAT: reachable through relay "+relay, mapNote)})
			return
		}
	}
	m.set(Status{Mode: "unreachable", ExternalIP: seenIP, Detail: join("not reachable from the internet and no relay available yet; your agents can still be used from this computer", mapNote)})
}

func join(a, b string) string {
	if b == "" {
		return a
	}
	return a + "; " + b
}

func (m *Manager) mappingName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mapping == nil {
		return ""
	}
	return fmt.Sprintf("%s %s:%d", m.mapping.Method, m.mapping.ExternalIP, m.mapping.Port)
}

func shuffle(in []string) []string {
	out := append([]string(nil), in...)
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// relayCandidates: the configured relay, else the relay we used before (keeps
// our agents' address stable), then peers offering relay with free slots,
// least loaded first.
func (m *Manager) relayCandidates(ctx context.Context, peers []string) []string {
	if m.o.RelayURL != "" {
		return []string{strings.TrimRight(m.o.RelayURL, "/")}
	}
	type cand struct {
		url  string
		load float64
	}
	var cs []cand
	for _, p := range peers {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, _ := http.NewRequestWithContext(c, "GET", strings.TrimRight(p, "/")+"/p2p/relay/info", nil)
		resp, err := m.o.Client.Do(req)
		if err == nil {
			var ri RelayInfo
			_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&ri)
			resp.Body.Close()
			if ri.Relay && ri.Max > 0 && ri.Tunnels < ri.Max {
				load := float64(ri.Tunnels) / float64(ri.Max)
				if strings.TrimRight(p, "/") == m.relayCfg.Relay {
					load = -1 // stick with our previous relay
				}
				cs = append(cs, cand{strings.TrimRight(p, "/"), load})
			}
		}
		cancel()
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].load < cs[j].load })
	var out []string
	for _, c := range cs {
		out = append(out, c.url)
	}
	return out
}

func (m *Manager) stopTunnelLocked() {
	if m.tcancel != nil {
		m.tcancel()
		m.tcancel, m.tunnel = nil, nil
	}
}

func (m *Manager) startTunnel(ctx context.Context, relay string) bool {
	t := &Tunnel{Relay: relay, Secret: m.relayCfg.Secret, Handler: m.o.Handler, Log: m.o.Log}
	tctx, cancel := context.WithCancel(ctx)
	go t.Run(tctx)
	for i := 0; i < 40 && !t.Healthy(); i++ { // up to ~10 s
		select {
		case <-ctx.Done():
			cancel()
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
	if !t.Healthy() {
		cancel()
		return false
	}
	m.mu.Lock()
	m.stopTunnelLocked()
	m.tunnel, m.tcancel = t, cancel
	m.relayCfg.Relay = relay
	b, _ := json.MarshalIndent(m.relayCfg, "", "  ")
	m.mu.Unlock()
	_ = safefile.Write(m.relayPath(), b, 0o600)
	return true
}
