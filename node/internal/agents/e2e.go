package agents

// End-to-end encryption of agent chats between nodes.
//
// Messages to an agent on another node travel over the internet and possibly
// through a relay. They are encrypted so only the agent's host can read them:
//
//   - Each hosting node has an X25519 key. For every agent it hosts it signs
//     that key with the agent's own wallet key, whose address is on-chain, so a
//     caller can check the key really belongs to the agent (a relay or anyone
//     in between cannot substitute its own).
//   - The caller makes a fresh X25519 key per message, derives an AES-256-GCM
//     key with HKDF-SHA256, and sends only ciphertext; the reply comes back
//     encrypted with the same key. The request signature covers the ciphertext.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

const kexInfo = "vyrion-agent-chat-e2e-v1"

func kexStatement(agent, kexPub string) []byte {
	return []byte("vyrion-agent-kex-v1|" + agent + "|" + kexPub)
}

// kexKey is this node's X25519 key (created once, kept in agents.json).
func (m *Manager) kexKey() (*ecdh.PrivateKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.s.KexSeed == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		m.s.KexSeed = hex.EncodeToString(b)
		m.saveLocked()
	}
	b, err := hex.DecodeString(m.s.KexSeed)
	if err != nil {
		return nil, err
	}
	return ecdh.X25519().NewPrivateKey(b)
}

// kexOffer is what the host publishes for an agent: its X25519 key, signed by
// the agent's wallet key.
func (m *Manager) kexOffer(h *hosted) (pub, sig, walletPub string) {
	k, err := m.kexKey()
	if err != nil {
		return "", "", ""
	}
	pub = hex.EncodeToString(k.PublicKey().Bytes())
	wk := h.key()
	return pub, hex.EncodeToString(ed25519.Sign(wk.Private, kexStatement(h.ID, pub))), hex.EncodeToString(wk.Public)
}

// verifyKex checks a host's key offer against the agent's on-chain wallet.
func verifyKex(rec blockchain.AgentRecord, st statusResp) (*ecdh.PublicKey, error) {
	wp, err := hex.DecodeString(st.WalletPub)
	if err != nil || len(wp) != ed25519.PublicKeySize || blockchain.HashPub(wp) != rec.Wallet {
		return nil, errors.New("host's key is not signed by the agent's on-chain wallet")
	}
	sig, err := hex.DecodeString(st.KexSig)
	if err != nil || !ed25519.Verify(wp, kexStatement(rec.ID.String(), st.KexPub), sig) {
		return nil, errors.New("bad signature on the host's encryption key")
	}
	pb, err := hex.DecodeString(st.KexPub)
	if err != nil {
		return nil, err
	}
	return ecdh.X25519().NewPublicKey(pb)
}

func sessionKey(shared []byte, agent, eph string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, shared, []byte(eph), kexInfo+"|"+agent, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func seal(aead cipher.AEAD, plain, ad []byte) []byte {
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	return aead.Seal(nonce, nonce, plain, ad)
}

func open(aead cipher.AEAD, ct, ad []byte) ([]byte, error) {
	if len(ct) < aead.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	return aead.Open(nil, ct[:aead.NonceSize()], ct[aead.NonceSize():], ad)
}

// encryptRequest replaces req.Text with ciphertext for the host's key.
// Returns the session key, to decrypt the reply.
func encryptRequest(req *chatReq, hostKey *ecdh.PublicKey) (cipher.AEAD, error) {
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(hostKey)
	if err != nil {
		return nil, err
	}
	req.EncKey = hex.EncodeToString(eph.PublicKey().Bytes())
	aead, err := sessionKey(shared, req.Agent, req.EncKey)
	if err != nil {
		return nil, err
	}
	req.EncText = seal(aead, []byte(req.Text), []byte("request|"+req.Agent))
	req.Text = ""
	return aead, nil
}

// decryptRequest (host side) restores req.Text; returns the session key.
func (m *Manager) decryptRequest(req *chatReq) (cipher.AEAD, error) {
	if req.EncKey == "" {
		return nil, nil // plaintext request (older caller)
	}
	k, err := m.kexKey()
	if err != nil {
		return nil, err
	}
	pb, err := hex.DecodeString(req.EncKey)
	if err != nil {
		return nil, errors.New("bad encryption key")
	}
	pub, err := ecdh.X25519().NewPublicKey(pb)
	if err != nil {
		return nil, errors.New("bad encryption key")
	}
	shared, err := k.ECDH(pub)
	if err != nil {
		return nil, err
	}
	aead, err := sessionKey(shared, req.Agent, req.EncKey)
	if err != nil {
		return nil, err
	}
	plain, err := open(aead, req.EncText, []byte("request|"+req.Agent))
	if err != nil {
		return nil, fmt.Errorf("could not decrypt the message: %w", err)
	}
	req.Text = string(plain)
	return aead, nil
}
