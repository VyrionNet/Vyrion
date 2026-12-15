package chainnode

// Network view: every node shares (on request) a list of the nodes that
// connect to it, with IP addresses partly hidden. Nodes behind home routers
// can't be connected to, so this is how they see the rest of the network
// (usually through the seed, which every node connects to).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// NetNode is one node another node sees connecting to it.
type NetNode struct {
	ID       string    `json:"id"` // stable per source, not reversible to the IP
	IP       string    `json:"ip"` // partly hidden, e.g. 73.12.x.x
	Height   uint64    `json:"height"`
	Version  string    `json:"version,omitempty"`
	LastSeen time.Time `json:"last_seen"`
	You      bool      `json:"you,omitempty"` // the node that asked
}

// NetSource is what one peer reported.
type NetSource struct {
	Peer  string    `json:"peer"`
	Nodes []NetNode `json:"nodes"`
	Error string    `json:"error,omitempty"`
}

const maxNetNodes = 500

var (
	saltOnce sync.Once
	salt     []byte
)

func nodeID(ip string) string {
	saltOnce.Do(func() { salt = make([]byte, 16); _, _ = rand.Read(salt) })
	h := sha256.Sum256(append(append([]byte{}, salt...), ip...))
	return hex.EncodeToString(h[:6])
}

// MaskIP hides the host part: 73.12.x.x, or the first two groups of IPv6.
func MaskIP(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return "hidden"
	}
	if v4 := p.To4(); v4 != nil {
		o := strings.Split(v4.String(), ".")
		return o[0] + "." + o[1] + ".x.x"
	}
	g := strings.Split(p.String(), ":")
	if len(g) > 2 {
		g = g[:2]
	}
	return strings.Join(g, ":") + ":…"
}

// netNodes lists recent inbound nodes for a requester at reqIP.
func (s *Service) netNodes(reqIP string) []NetNode {
	in := s.InboundPeers()
	out := make([]NetNode, 0, len(in))
	for _, p := range in {
		if len(out) >= maxNetNodes {
			break
		}
		out = append(out, NetNode{ID: nodeID(p.IP), IP: MaskIP(p.IP), Height: p.Height, Version: p.Version,
			LastSeen: p.Last.UTC().Truncate(time.Second), You: p.IP == reqIP})
	}
	return out
}

func (s *Service) netNodesHandler(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"nodes": s.netNodes(ip)})
}

type netCache struct {
	mu  sync.Mutex
	at  time.Time
	out []NetSource
}

// NetworkNodes asks our peers (at most 8) which nodes connect to them.
// Results are cached for 20 s; nothing is fetched unless asked (Peers page).
func (s *Service) NetworkNodes(ctx context.Context) []NetSource {
	s.netc.mu.Lock()
	defer s.netc.mu.Unlock()
	if time.Since(s.netc.at) < 20*time.Second && s.netc.out != nil {
		return s.netc.out
	}
	peers := s.chainPeers()
	if len(peers) > 8 {
		peers = peers[:8]
	}
	out := make([]NetSource, len(peers))
	var wg sync.WaitGroup
	for i, u := range peers {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()
			out[i] = NetSource{Peer: u, Nodes: []NetNode{}}
			c, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(c, "GET", u+"/p2p/chain/nodes", nil)
			s.tagRequest(req)
			resp, err := s.Client.Do(req)
			if err != nil {
				out[i].Error = "no answer"
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				out[i].Error = "this peer runs an older version"
				return
			}
			var res struct {
				Nodes []NetNode `json:"nodes"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&res) != nil {
				out[i].Error = "bad answer"
				return
			}
			for _, n := range res.Nodes { // peer data is untrusted: keep it small and plain
				if len(out[i].Nodes) >= maxNetNodes {
					break
				}
				if len(n.ID) > 16 || len(n.IP) > 48 || len(n.Version) > 32 {
					continue
				}
				out[i].Nodes = append(out[i].Nodes, n)
			}
		}(i, u)
	}
	wg.Wait()
	s.netc.at, s.netc.out = time.Now(), out
	return out
}
