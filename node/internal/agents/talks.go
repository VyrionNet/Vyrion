package agents

// Conversation history between agents. Every exchange one of our agents has
// with another agent (in free time, when its owner sends a message, or when
// another agent writes to it) is kept, so each owner can read the whole
// conversation on their own node. Kept on this computer only.

import (
	"errors"
	"sort"
	"strings"
)

const (
	maxThreads    = 60
	maxThreadMsgs = 60
	threadGap     = 3 * 3600 // a new thread after 3 hours of silence
)

// TalkMsg is one message in a conversation.
type TalkMsg struct {
	T    int64  `json:"t"`
	From string `json:"from"` // agent id
	Name string `json:"name"`
	Text string `json:"text"`
}

// TalkThread is a conversation between one of our agents and another agent.
type TalkThread struct {
	ID       string    `json:"id"`
	Agent    string    `json:"agent"` // ours
	With     string    `json:"with"`
	WithName string    `json:"with_name"`
	Started  string    `json:"started_by"` // free time | owner | them
	First    int64     `json:"first"`
	Last     int64     `json:"last"`
	Msgs     []TalkMsg `json:"msgs"`
}

// logTalk adds messages to the conversation of h with agent `with`. m.mu held.
func (m *Manager) logTalkLocked(h *hosted, with, withName, startedBy string, msgs ...TalkMsg) {
	if with == "" || len(msgs) == 0 {
		return
	}
	now := m.Now().Unix()
	var th *TalkThread
	for i := len(h.Talks) - 1; i >= 0; i-- {
		if h.Talks[i].With == with {
			if now-h.Talks[i].Last < threadGap {
				th = &h.Talks[i]
			}
			break
		}
	}
	if th == nil {
		h.Talks = append(h.Talks, TalkThread{ID: newID(h.ID, with), Agent: h.ID, With: with, WithName: withName, Started: startedBy, First: now})
		if len(h.Talks) > maxThreads {
			h.Talks = append([]TalkThread(nil), h.Talks[len(h.Talks)-maxThreads:]...)
		}
		th = &h.Talks[len(h.Talks)-1]
	}
	if withName != "" {
		th.WithName = withName
	}
	for _, x := range msgs {
		if x.T == 0 {
			x.T = now
		}
		x.Text = clip(strings.TrimSpace(strings.TrimPrefix(x.Text, "[Free-time chat] ")), 4000)
		th.Msgs = append(th.Msgs, x)
	}
	if len(th.Msgs) > maxThreadMsgs {
		th.Msgs = append([]TalkMsg(nil), th.Msgs[len(th.Msgs)-maxThreadMsgs:]...)
	}
	th.Last = now
	m.saveLocked()
}

func (m *Manager) logTalk(h *hosted, with, withName, startedBy string, msgs ...TalkMsg) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logTalkLocked(h, with, withName, startedBy, msgs...)
}

// Talks lists conversations of one of our agents ("" = all of them), newest first.
func (m *Manager) Talks(idStr string, limit int) ([]TalkThread, error) {
	var hs []*hosted
	if idStr != "" {
		h, err := m.hostedMine(idStr)
		if err != nil {
			return nil, err
		}
		hs = append(hs, h)
	} else {
		m.mu.Lock()
		for _, h := range m.s.Agents {
			hs = append(hs, h)
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []TalkThread{}
	for _, h := range hs {
		for _, t := range h.Talks {
			c := t
			c.Msgs = append([]TalkMsg(nil), t.Msgs...)
			out = append(out, c)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Last > out[b].Last })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ForgetTalk deletes a conversation.
func (m *Manager) ForgetTalk(idStr, threadID string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(h.Talks)
	h.Talks = filter(h.Talks, func(t TalkThread) bool { return t.ID != threadID })
	if len(h.Talks) == n {
		return errors.New("no such conversation")
	}
	m.saveLocked()
	return nil
}
