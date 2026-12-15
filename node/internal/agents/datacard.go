package agents

// Data cards: what an agent is trained on and how it treats your data,
// published by its host and signed with the agent's wallet key (whose address
// is on-chain), so callers know who stands behind the statement. The card is
// the owner's declaration: documents are listed by title, size, licence and a
// SHA-256 fingerprint; private documents (never used to answer others) are
// only counted.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

type CardDoc struct {
	Title    string   `json:"title"`
	Bytes    int      `json:"bytes"`
	SHA256   string   `json:"sha256"`
	License  string   `json:"license,omitempty"`
	Source   string   `json:"source"`
	Redacted bool     `json:"personal_data_redacted,omitempty"`
	PII      []string `json:"personal_data_found,omitempty"`
	Added    int64    `json:"added"`
}

// WebCard describes what an agent learns from the internet. It is signed
// separately (web_sig) so wallets from before 0.10 can still verify the card.
type WebCard struct {
	Topics  []CardTopic     `json:"topics"`
	Sources []CardWebSource `json:"sources"` // learned web sources it may use for you
}

// CardWebSource links a customer document (by hash) to where it came from.
type CardWebSource struct {
	SHA256  string `json:"sha256"`
	URL     string `json:"url"`
	Fetched int64  `json:"fetched"`
}

// CardTopic is a subject the agent learns from the internet.
type CardTopic struct {
	Subject string   `json:"subject"`
	Sources []string `json:"sources"`
	Refresh string   `json:"refresh"`
	LastRun int64    `json:"last_run,omitempty"`
}

type DataCard struct {
	Version   int    `json:"version"`
	Agent     string `json:"agent"`
	Name      string `json:"name"`
	Generated int64  `json:"generated"`
	// Training
	CustomerDocs   []CardDoc `json:"customer_documents"`      // used to answer you
	PrivateDocs    int       `json:"private_documents"`       // owner-only, never used for you
	LearnsFromChat bool      `json:"learns_from_owner_chats"` // only the owner's chats, never yours
	Model          string    `json:"model"`                   // what it thinks with
	OwnModel       bool      `json:"own_model"`
	// Your data
	Encrypted     bool `json:"end_to_end_encrypted"`
	KeepsChats    bool `json:"keeps_your_chats"`
	RetentionDays int  `json:"retention_days"`
	RedactsPII    bool `json:"redacts_personal_data"`
	Isolated      bool `json:"conversations_isolated"` // you never see others' chats, they never see yours
	ForgetMe      bool `json:"forget_me_supported"`
	// Signature by the agent's wallet key over the card without these fields.
	WalletPub string `json:"wallet_pub,omitempty"`
	Sig       string `json:"sig,omitempty"`
	// Internet learning (0.10+), signed on its own.
	Web    *WebCard `json:"web,omitempty"`
	WebSig string   `json:"web_sig,omitempty"`
}

func (c DataCard) webDigest() []byte {
	b, _ := json.Marshal(c.Web)
	h := sha256.Sum256(append([]byte("vyrion-agent-datacard-web-v1|"+c.Agent+"|"), b...))
	return h[:]
}

func (c DataCard) digest() []byte {
	c.WalletPub, c.Sig, c.Web, c.WebSig = "", "", nil, ""
	b, _ := json.Marshal(c)
	h := sha256.Sum256(append([]byte("vyrion-agent-datacard-v1|"), b...))
	return h[:]
}

// dataCard builds and signs the card for a hosted agent.
func (m *Manager) dataCard(h *hosted) DataCard {
	p := m.privacy(h)
	m.mu.Lock()
	c := DataCard{Version: 1, Agent: h.ID, Name: h.Name, Generated: m.Now().Unix(), CustomerDocs: []CardDoc{},
		Encrypted: true, KeepsChats: p.KeepVisitorChats, RetentionDays: p.VisitorDays, RedactsPII: p.RedactReplies,
		Isolated: true, ForgetMe: true}
	if !p.KeepVisitorChats {
		c.RetentionDays = 0
	}
	for _, d := range h.Docs {
		if d.Customers && d.ID != learnedDoc {
			c.CustomerDocs = append(c.CustomerDocs, CardDoc{Title: d.Title, Bytes: d.Bytes, SHA256: d.SHA256, License: d.License,
				Source: d.Source, Redacted: d.Redacted, PII: d.PII, Added: d.Added})
			if d.Source == "web" && d.URL != "" {
				if c.Web == nil {
					c.Web = &WebCard{Topics: []CardTopic{}}
				}
				c.Web.Sources = append(c.Web.Sources, CardWebSource{SHA256: d.SHA256, URL: d.URL, Fetched: d.Fetched})
			}
		} else {
			c.PrivateDocs++
		}
	}
	if h.Learn != nil && len(h.Learn.Topics) > 0 {
		if c.Web == nil {
			c.Web = &WebCard{Topics: []CardTopic{}}
		}
		for _, t := range h.Learn.Topics {
			c.Web.Topics = append(c.Web.Topics, CardTopic{Subject: t.Subject, Sources: append(t.Sources, hostsOf(t.URLs)...), Refresh: t.Refresh, LastRun: t.LastRun})
		}
	}
	if t := h.Training; t != nil {
		c.LearnsFromChat = t.LearnFromChats
		if t.ModelURL != "" {
			c.OwnModel, c.Model = true, t.ModelName
			if c.Model == "" {
				c.Model = "owner's own model"
			}
		}
	}
	m.mu.Unlock()
	if !c.OwnModel {
		c.Model = "node AI engine"
		if m.ModelName != nil {
			if n := m.ModelName(); n != "" {
				c.Model = n
			}
		}
	}
	k := h.key()
	c.WalletPub = hex.EncodeToString(k.Public)
	c.Sig = hex.EncodeToString(ed25519.Sign(k.Private, c.digest()))
	if c.Web != nil {
		if c.Web.Sources == nil {
			c.Web.Sources = []CardWebSource{}
		}
		c.WebSig = hex.EncodeToString(ed25519.Sign(k.Private, c.webDigest()))
	}
	return c
}

// VerifiedCard is a data card with the result of checking its signature.
type VerifiedCard struct {
	DataCard
	Verified bool   `json:"verified"` // signed by the agent's on-chain wallet key
	Problem  string `json:"problem,omitempty"`
}

func verifyCard(rec blockchain.AgentRecord, c DataCard) VerifiedCard {
	v := VerifiedCard{DataCard: c}
	wp, err := hex.DecodeString(c.WalletPub)
	sig, err2 := hex.DecodeString(c.Sig)
	switch {
	case err != nil || err2 != nil || len(wp) != ed25519.PublicKeySize:
		v.Problem = "card is not signed"
	case blockchain.HashPub(wp) != rec.Wallet:
		v.Problem = "card is not signed by this agent's on-chain wallet"
	case c.Agent != rec.ID.String():
		v.Problem = "card is for a different agent"
	case !ed25519.Verify(wp, c.digest(), sig):
		v.Problem = "signature does not match the card"
	case c.Web != nil && !verifyHex(wp, c.webDigest(), c.WebSig):
		v.Problem = "the internet-learning section is not signed by the agent"
	default:
		v.Verified = true
	}
	return v
}

// DataCard fetches (or builds, for agents hosted here) an agent's data card
// and checks its signature.
func (m *Manager) DataCard(ctx context.Context, idStr string) (VerifiedCard, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return VerifiedCard{}, err
	}
	rec, ok, _ := m.record(id)
	if !ok {
		return VerifiedCard{}, errUnknownAgent
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	if h != nil {
		return verifyCard(rec, m.dataCard(h)), nil
	}
	if rec.Host == "" {
		return VerifiedCard{}, errors.New("this agent has no public host")
	}
	ctx2, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx2, "GET", rec.Host+"/p2p/agent/datacard?id="+url.QueryEscape(id.String()), nil)
	resp, err := m.Client.Do(req)
	if err != nil {
		return VerifiedCard{}, fmt.Errorf("%s's host is offline", rec.Name)
	}
	defer resp.Body.Close()
	var c DataCard
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&c) != nil {
		return VerifiedCard{}, errors.New("the agent's host did not provide a data card (older version?)")
	}
	return verifyCard(rec, c), nil
}

func hostsOf(urls []string) []string {
	var out []string
	for _, u := range urls {
		out = append(out, hostOf(u))
	}
	return out
}

func verifyHex(pub, msg []byte, sigHex string) bool {
	sig, err := hex.DecodeString(sigHex)
	return err == nil && ed25519.Verify(pub, msg, sig)
}
