package agents

// Online status for the directory, and removing agents from this node.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/aiengine"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// givenAway: the agent is hosted here but now belongs to another wallet.
// (Does not take m.mu.)
func (m *Manager) givenAway(id string) bool {
	aid, err := blockchain.ParseAgentID(id)
	if err != nil || m.Wallet == nil {
		return false
	}
	r, ok := m.Chain.Agent(aid)
	return ok && !m.mine(r.Owner)
}

// Presence is whether an agent can answer right now.
type Presence struct {
	State   string `json:"state"` // online | no_ai | offline | local_only
	Checked int64  `json:"checked"`
	Model   string `json:"model,omitempty"`  // the model it thinks with (as its host says)
	Family  string `json:"family,omitempty"` // that model's family
}

var presenceMu sync.Mutex
var presenceCache = map[string]Presence{}

const maxPresence = 10_000

// AgentsOnline checks agents' hosts (cached for a minute, at most 8 at a time).
func (m *Manager) AgentsOnline(ctx context.Context, ids []string) map[string]Presence {
	if len(ids) > 200 {
		ids = ids[:200]
	}
	out := map[string]Presence{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	now := m.Now().Unix()
	for _, s := range ids {
		id, err := blockchain.ParseAgentID(s)
		if err != nil {
			continue
		}
		key := id.String()
		presenceMu.Lock()
		c, ok := presenceCache[key]
		presenceMu.Unlock()
		if ok && now-c.Checked < 60 {
			out[key] = c
			continue
		}
		wg.Add(1)
		go func(id blockchain.AgentID) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			p := Presence{State: "offline", Checked: now}
			if local := m.localHosted(id.String()); local != nil {
				p.Model = m.agentModel(local)
				if m.agentReady(local) {
					p.State = "online"
				} else {
					p.State = "no_ai"
				}
			} else if rec, ok, _ := m.record(id); ok {
				if rec.Host == "" {
					p.State = "local_only"
				} else {
					cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
					st, err := m.remoteStatus(cctx, rec, "")
					cancel()
					p.Model = clip(st.Model, 120)
					switch {
					case err == nil:
						p.State = "online"
					case st.Online:
						p.State = "no_ai"
					}
				}
			}
			p.Family = aiengine.Family(p.Model)
			presenceMu.Lock()
			if len(presenceCache) >= maxPresence { // bounded: drop entries older than the cache time, else all
				for k, c := range presenceCache {
					if now-c.Checked >= 60 {
						delete(presenceCache, k)
					}
				}
				if len(presenceCache) >= maxPresence {
					clear(presenceCache)
				}
			}
			presenceCache[id.String()] = p
			presenceMu.Unlock()
			mu.Lock()
			out[id.String()] = p
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

// RemoveAgent stops hosting an agent on this node. Nothing is destroyed: its
// files and keys are moved to agents/_removed/ so they can be restored.
func (m *Manager) RemoveAgent(idStr string, stillMine bool) (string, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return "", err
	}
	away := m.givenAway(h.ID)
	if !away && !stillMine {
		return "", errors.New("this agent is still yours: removing it stops it being hosted here (it stays registered on the chain). Confirm to remove it anyway")
	}
	m.mu.Lock()
	if cancel := m.lifeRunning[h.ID]; cancel != nil {
		cancel()
	}
	if h.busy {
		m.mu.Unlock()
		return "", errors.New("the agent is answering someone right now; try again in a moment")
	}
	snapshot, _ := json.MarshalIndent(h, "", "  ")
	delete(m.s.Agents, h.ID)
	delete(m.kb, h.ID)
	m.saveSyncLocked()
	m.mu.Unlock()
	base := filepath.Join(filepath.Dir(m.path), "agents")
	dst := filepath.Join(base, "_removed", fmt.Sprintf("%s-%d", h.ID, m.Now().Unix()))
	_ = os.MkdirAll(dst, 0o700)
	if _, err := os.Stat(filepath.Join(base, h.ID)); err == nil {
		_ = os.Rename(filepath.Join(base, h.ID), filepath.Join(dst, "data"))
	}
	_ = os.WriteFile(filepath.Join(dst, "agent.json"), snapshot, 0o600) // includes its wallet key
	return dst, nil
}
