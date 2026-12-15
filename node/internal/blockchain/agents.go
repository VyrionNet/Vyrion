package blockchain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

// On-chain AI agents. The chain records who owns each agent, its public
// profile, its price, the node that hosts it and its own wallet. The agent's
// mind (persona text, memory) lives on the hosting node; the persona is
// committed on-chain by its hash.

const (
	AgentCreate   = 1
	AgentUpdate   = 2
	AgentTransfer = 3

	AgentPublic = 1 // listed in the network directory

	MaxAgentName   = 32
	MaxAgentSkills = 96
	MaxAgentHost   = 96

	// AgentCreateFee: registering an agent costs at least 1 VYRN in fees
	// (paid to the miner), which keeps the registry free of spam.
	AgentCreateFee = 1 * Coin
)

type AgentID [20]byte

func (id AgentID) String() string { return hex.EncodeToString(id[:]) }

func ParseAgentID(s string) (AgentID, error) {
	var id AgentID
	b, err := hex.DecodeString(strings.TrimSpace(strings.TrimPrefix(s, "#")))
	if err != nil || len(b) != 20 {
		return id, errors.New("agent id must be 40 hex characters")
	}
	copy(id[:], b)
	return id, nil
}

// NewAgentID is the id a create operation from owner with nonce produces.
func NewAgentID(owner AddrHash, nonce uint64) AgentID {
	h := sha256.New()
	h.Write([]byte("vyrion-agent"))
	h.Write(owner[:])
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], nonce)
	h.Write(n[:])
	var id AgentID
	copy(id[:], h.Sum(nil))
	return id
}

// AgentRecord is an agent's on-chain entry.
type AgentRecord struct {
	ID          AgentID
	Owner       AddrHash
	Name        string
	Skills      string
	Price       uint64
	Host        string
	Wallet      AddrHash
	PersonaHash Hash
	Flags       byte
	Created     uint64 // block height
	Updated     uint64
}

func (r AgentRecord) Public() bool { return r.Flags&AgentPublic != 0 }

func checkAgentStateless(t *Tx) error {
	a := &t.Agent
	if t.Amount != 0 || len(t.Message) != 0 || t.To != (AddrHash{}) {
		return errors.New("agent transactions carry no amount, memo or recipient")
	}
	switch a.Op {
	case AgentCreate:
		if a.ID != (AgentID{}) {
			return errors.New("create must not set an agent id")
		}
		if t.Fee < AgentCreateFee {
			return fmt.Errorf("registering an agent needs a fee of at least %d", AgentCreateFee)
		}
	case AgentUpdate, AgentTransfer:
		if a.ID == (AgentID{}) {
			return errors.New("agent id required")
		}
	default:
		return errors.New("unknown agent operation")
	}
	if a.Op == AgentTransfer {
		if a.NewOwner == (AddrHash{}) {
			return errors.New("new owner required")
		}
		return nil
	}
	if a.NewOwner != (AddrHash{}) {
		return errors.New("new owner only allowed on transfer")
	}
	if strings.TrimSpace(a.Name) == "" || len(a.Name) > MaxAgentName || !utf8.ValidString(a.Name) {
		return errors.New("agent name must be 1-32 bytes of text")
	}
	if len(a.Skills) > MaxAgentSkills || !utf8.ValidString(a.Skills) {
		return errors.New("skills too long")
	}
	if strings.ContainsAny(a.Name+a.Skills, "\x00\r\n") {
		return errors.New("no control characters in name or skills")
	}
	if a.Price > MaxSupply {
		return errors.New("price out of range")
	}
	if a.Host != "" {
		u, err := url.Parse(a.Host)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(a.Host) > MaxAgentHost {
			return errors.New("host must be an http(s) URL")
		}
	}
	if a.Wallet == (AddrHash{}) {
		return errors.New("agent wallet required")
	}
	if a.Flags&^AgentPublic != 0 {
		return errors.New("unknown agent flags")
	}
	return nil
}

// agentView looks up registry entries (with a pending overlay during validation).
type agentView func(AgentID) (*AgentRecord, bool)

// checkAgentOp validates an agent operation against the registry.
func checkAgentOp(t *Tx, view agentView) (AgentID, error) {
	a := &t.Agent
	from := t.From()
	if a.Op == AgentCreate {
		id := NewAgentID(from, t.Nonce)
		if r, ok := view(id); ok && r != nil {
			return id, errors.New("agent already exists")
		}
		return id, nil
	}
	r, ok := view(a.ID)
	if !ok || r == nil {
		return a.ID, errors.New("unknown agent")
	}
	if r.Owner != from {
		return a.ID, errors.New("only the agent's owner can change it")
	}
	return a.ID, nil
}

// applyAgentOp returns the new record for a validated operation.
func applyAgentOp(t *Tx, id AgentID, prev *AgentRecord, height uint64) *AgentRecord {
	a := &t.Agent
	switch a.Op {
	case AgentCreate:
		return &AgentRecord{ID: id, Owner: t.From(), Name: a.Name, Skills: a.Skills, Price: a.Price, Host: a.Host,
			Wallet: a.Wallet, PersonaHash: a.PersonaHash, Flags: a.Flags, Created: height, Updated: height}
	case AgentUpdate:
		r := *prev
		r.Name, r.Skills, r.Price, r.Host, r.Wallet, r.PersonaHash, r.Flags, r.Updated =
			a.Name, a.Skills, a.Price, a.Host, a.Wallet, a.PersonaHash, a.Flags, height
		return &r
	default: // transfer
		r := *prev
		r.Owner, r.Updated = a.NewOwner, height
		return &r
	}
}
