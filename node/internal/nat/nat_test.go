package nat

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestIsPublic(t *testing.T) {
	for ip, want := range map[string]bool{"8.8.8.8": true, "203.0.113.5": true, "192.168.1.10": false, "10.0.0.1": false,
		"100.72.1.1": false, "100.128.0.1": true, "127.0.0.1": false, "169.254.1.1": false, "2001:4860::8888": true, "fd00::1": false} {
		if IsPublic(net.ParseIP(ip)) != want {
			t.Errorf("%s: want %v", ip, want)
		}
	}
}

// A fake UPnP router: device description + SOAP control endpoint.
func TestUPnPMapping(t *testing.T) {
	var mu sync.Mutex
	var actions []string
	mux := http.NewServeMux()
	mux.HandleFunc("/desc.xml", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<?xml version="1.0"?><root><device><deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>
<deviceList><device><deviceList><device><serviceList><service>
<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>/ctl/IPConn</controlURL>
</service></serviceList></device></deviceList></device></deviceList></device></root>`)
	})
	mux.HandleFunc("/ctl/IPConn", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		act := strings.Trim(strings.Split(r.Header.Get("SOAPAction"), "#")[1], `"`)
		mu.Lock()
		actions = append(actions, act)
		mu.Unlock()
		switch act {
		case "AddPortMapping":
			if !strings.Contains(string(b), "<NewExternalPort>9737</NewExternalPort>") || !strings.Contains(string(b), "<NewInternalClient>192.168.1.20<") {
				w.WriteHeader(500)
				return
			}
		case "GetExternalIPAddress":
			io.WriteString(w, `<s:Envelope><s:Body><u:GetExternalIPAddressResponse><NewExternalIPAddress>203.0.113.7</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	m, err := mapAt(context.Background(), srv.URL+"/desc.xml", net.ParseIP("192.168.1.20"), 9737, time.Hour, "Vyrion node")
	if err != nil {
		t.Fatal(err)
	}
	if m.Method != "upnp" || !m.ExternalIP.Equal(net.ParseIP("203.0.113.7")) {
		t.Fatalf("%+v", m)
	}
	m.Close()
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(actions, ",") != "AddPortMapping,GetExternalIPAddress,DeletePortMapping" {
		t.Fatalf("actions %v", actions)
	}
}

// A fake NAT-PMP gateway on localhost.
func TestNATPMPMapping(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	var lifetimes []uint32
	var mu sync.Mutex
	go func() {
		buf := make([]byte, 64)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			switch {
			case n == 2 && buf[1] == 0:
				pc.WriteTo([]byte{0, 128, 0, 0, 0, 0, 0, 1, 198, 51, 100, 9}, addr)
			case n == 12 && buf[1] == 2:
				mu.Lock()
				lifetimes = append(lifetimes, binary.BigEndian.Uint32(buf[8:12]))
				mu.Unlock()
				resp := make([]byte, 16)
				resp[1] = 130
				copy(resp[8:12], buf[4:8]) // internal + external port
				copy(resp[12:16], buf[8:12])
				pc.WriteTo(resp, addr)
			}
		}
	}()
	m, err := mapNATPMPAt(context.Background(), pc.LocalAddr().String(), 9737, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !m.ExternalIP.Equal(net.ParseIP("198.51.100.9")) || m.Method != "natpmp" {
		t.Fatalf("%+v", m)
	}
	m.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(lifetimes) != 2 || lifetimes[0] != 3600 || lifetimes[1] != 0 {
		t.Fatalf("lifetimes %v (want map then delete)", lifetimes)
	}
}

// node is a fake P2P handler behind NAT.
func natNode(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p2p/agent/status", func(w http.ResponseWriter, r *http.Request) {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		io.WriteString(w, `{"online":true,"id":"`+r.URL.Query().Get("id")+`","caller":"`+ip+`"}`)
	})
	mux.HandleFunc("POST /p2p/agent/chat", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"reply":"got `+string(b)+`"}`)
	})
	mux.HandleFunc("/p2p/secret", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "private") })
	return mux
}

func relayServer(t *testing.T, probe bool) (*httptest.Server, *Relay) {
	rl := &Relay{Max: 4, Log: quiet()}
	s := &Server{Relay: rl, Log: quiet(), Probe: func(context.Context, string) bool { return probe }}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, rl
}

func get(t *testing.T, u string) (int, string) {
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRelayForwardsAgentRequests(t *testing.T) {
	srv, _ := relayServer(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tn := &Tunnel{Relay: srv.URL, Secret: NewSecret(), Handler: natNode(t), Log: quiet()}
	go tn.Run(ctx)
	for i := 0; i < 100 && !tn.Healthy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !tn.Healthy() {
		t.Fatal("tunnel did not connect")
	}
	code, body := get(t, tn.URL()+"/p2p/agent/status?id=abc")
	if code != 200 || !strings.Contains(body, `"id":"abc"`) || !strings.Contains(body, `"caller":"127.0.0.1"`) {
		t.Fatalf("status through relay: %d %s", code, body)
	}
	resp, err := http.Post(tn.URL()+"/p2p/agent/chat", "application/json", strings.NewReader(`hello`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "got hello") || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("chat through relay: %d %s", resp.StatusCode, b)
	}
	// Only agent paths (and tx relay) are forwarded.
	if code, _ := get(t, tn.URL()+"/p2p/secret"); code != 404 {
		t.Fatalf("non-agent path forwarded: %d", code)
	}
	if code, _ := get(t, srv.URL+"/r/000000000000000000000000/p2p/agent/status"); code != 502 {
		t.Fatalf("unknown tunnel: %d", code)
	}
	// Same secret → same public URL (stable across restarts).
	if (&Tunnel{Relay: srv.URL, Secret: tn.Secret}).URL() != tn.URL() {
		t.Fatal("tunnel URL not stable")
	}
}

func TestRelayFull(t *testing.T) {
	srv, rl := relayServer(t, false)
	rl.Max = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &Tunnel{Relay: srv.URL, Secret: NewSecret(), Handler: natNode(t)}
	go a.Run(ctx)
	for i := 0; i < 100 && !a.Healthy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	b := &Tunnel{Relay: srv.URL, Secret: NewSecret(), Handler: natNode(t)}
	if _, err := b.pollOnce(ctx, http.DefaultClient); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("second tunnel on a full relay: %v", err)
	}
}

func TestManagerFallsBackToRelay(t *testing.T) {
	srv, _ := relayServer(t, false) // the peer can't dial us back
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var changed []Status
	var mu sync.Mutex
	m := NewManager(Options{Port: 9737, UseRelay: true, DataDir: t.TempDir(), Peers: func() []string { return []string{srv.URL} },
		Handler: natNode(t), Log: quiet(), OnChange: func(s Status) { mu.Lock(); changed = append(changed, s); mu.Unlock() }})
	m.check(ctx)
	st := m.Status()
	if st.Mode != "relay" || !strings.HasPrefix(st.URL, srv.URL+"/r/") || st.ExternalIP != "127.0.0.1" {
		t.Fatalf("status %+v", st)
	}
	if code, body := get(t, st.URL+"/p2p/agent/status?id=x"); code != 200 || !strings.Contains(body, "online") {
		t.Fatalf("agent unreachable through relay: %d %s", code, body)
	}
	mu.Lock()
	if len(changed) != 1 || changed[0].URL != st.URL {
		t.Fatalf("OnChange %+v", changed)
	}
	mu.Unlock()
	// A restarted node reuses its relay and secret: same address for its agents.
	m.shutdown()
	m2 := NewManager(Options{Port: 9737, UseRelay: true, DataDir: m.o.DataDir, Peers: m.o.Peers, Handler: natNode(t), Log: quiet()})
	m2.check(ctx)
	defer m2.shutdown()
	if m2.Status().URL != st.URL {
		t.Fatalf("address changed after restart: %s vs %s", m2.Status().URL, st.URL)
	}
}

func TestManagerDirect(t *testing.T) {
	srv, _ := relayServer(t, true) // the peer reaches us
	m := NewManager(Options{Port: 9737, UseRelay: true, DataDir: t.TempDir(), Peers: func() []string { return []string{srv.URL} }, Log: quiet()})
	m.check(context.Background())
	if st := m.Status(); st.Mode != "direct" || st.URL != "http://127.0.0.1:9737" {
		t.Fatalf("%+v", st)
	}
	m2 := NewManager(Options{Port: 9737, ExternalURL: "http://198.51.100.4:9737", DataDir: t.TempDir(), Peers: func() []string { return nil }, Log: quiet()})
	m2.check(context.Background())
	if st := m2.Status(); st.Mode != "configured" || st.URL != "http://198.51.100.4:9737" {
		t.Fatalf("%+v", st)
	}
}

func TestReachRateLimitAndPort(t *testing.T) {
	srv, _ := relayServer(t, true)
	if code, _ := get(t, srv.URL+"/p2p/net/reach?port=80"); code != 400 {
		t.Fatalf("privileged port probe allowed: %d", code)
	}
	if code, _ := get(t, srv.URL+"/p2p/net/reach?port=9737"); code != 200 {
		t.Fatal(code)
	}
	if code, _ := get(t, srv.URL+"/p2p/net/reach?port=9737"); code != 429 {
		t.Fatalf("dial-back not rate limited: %d", code)
	}
}
