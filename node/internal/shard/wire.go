package shard

// Wire formats for pooled inference: hidden-state encodings, framing, and the
// encrypted session between a coordinator and a worker.
//
// A session starts with a signed handshake: the coordinator sends a Hello
// signed with its SIA key and a fresh X25519 key; the worker answers with a
// Welcome signed with its registered SIA key and its own fresh X25519 key.
// Both derive two AES-256-GCM keys (one per direction) with HKDF over the
// shared secret and the whole handshake. After that, every request and reply
// is encrypted and authenticated, numbered (replays and reordering are
// refused), and bound to the session. Relays in between see only ciphertext.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
)

// ---- hidden-state encodings ----

// Encodings of hidden vectors on the wire.
const (
	EncF16 = "f16" // 2 bytes per value
	EncQ8  = "q8"  // 34 bytes per 32 values (for slow links such as relays)
)

// EncodeHidden packs vectors.
func EncodeHidden(x [][]float32, enc string) []byte {
	if len(x) == 0 {
		return nil
	}
	e := len(x[0])
	switch enc {
	case EncQ8:
		// Per vector: the few very large values ("outlier channels") are sent
		// exactly (index + half float), the rest in blocks of 32 int8 values
		// with a half-float scale.
		out := make([]byte, 0, len(x)*(e/32*34+8))
		for _, v := range x {
			var ss float64
			for _, f := range v {
				ss += float64(f) * float64(f)
			}
			lim := float32(6 * math.Sqrt(ss/float64(e)))
			var idx []int
			for i, f := range v {
				if (f > lim || f < -lim) && len(idx) < 64 {
					idx = append(idx, i)
				}
			}
			out = binary.LittleEndian.AppendUint16(out, uint16(len(idx)))
			w := append([]float32(nil), v...)
			for _, i := range idx {
				out = binary.LittleEndian.AppendUint16(out, uint16(i))
				out = binary.LittleEndian.AppendUint16(out, toF16(v[i]))
				w[i] = 0
			}
			for b := 0; b < e/32; b++ {
				blk := w[b*32 : b*32+32]
				var amax float32
				for _, f := range blk {
					amax = max(amax, float32(math.Abs(float64(f))))
				}
				hd := toF16(amax / 127)
				out = binary.LittleEndian.AppendUint16(out, hd)
				dd := f16tab[hd]
				for _, f := range blk {
					q := 0
					if dd > 0 {
						q = int(math.Round(float64(f / dd)))
					}
					out = append(out, byte(int8(max(-127, min(127, q)))))
				}
			}
		}
		return out
	default:
		out := make([]byte, 0, len(x)*e*2)
		for _, v := range x {
			for _, f := range v {
				out = binary.LittleEndian.AppendUint16(out, toF16(f))
			}
		}
		return out
	}
}

// DecodeHidden unpacks n vectors of size e, rejecting bad sizes and values.
func DecodeHidden(b []byte, enc string, n, e int) ([][]float32, error) {
	if n <= 0 || e <= 0 || e%32 != 0 {
		return nil, errors.New("bad hidden shape")
	}
	out := make([][]float32, n)
	switch enc {
	case EncQ8:
		p := 0
		for i := range out {
			if p+2 > len(b) {
				return nil, errors.New("bad hidden size")
			}
			no := int(binary.LittleEndian.Uint16(b[p:]))
			p += 2
			if no > 64 || p+4*no+e/32*34 > len(b) {
				return nil, errors.New("bad hidden size")
			}
			type ov struct {
				i int
				v float32
			}
			outl := make([]ov, no)
			for k := range outl {
				outl[k] = ov{int(binary.LittleEndian.Uint16(b[p:])), f16tab[binary.LittleEndian.Uint16(b[p+2:])]}
				p += 4
				if outl[k].i >= e {
					return nil, errors.New("bad outlier index")
				}
			}
			v := make([]float32, e)
			for blk := 0; blk < e/32; blk++ {
				q := b[p:]
				d := f16tab[binary.LittleEndian.Uint16(q)]
				for j := 0; j < 32; j++ {
					v[blk*32+j] = d * float32(int8(q[2+j]))
				}
				p += 34
			}
			for _, o := range outl {
				v[o.i] = o.v
			}
			out[i] = v
		}
		if p != len(b) {
			return nil, errors.New("bad hidden size")
		}
	case EncF16:
		if len(b) != n*e*2 {
			return nil, errors.New("bad hidden size")
		}
		for i := range out {
			v := make([]float32, e)
			for j := range v {
				v[j] = f16tab[binary.LittleEndian.Uint16(b[2*(i*e+j):])]
			}
			out[i] = v
		}
	default:
		return nil, errors.New("unknown encoding")
	}
	for _, v := range out {
		for _, f := range v {
			if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
				return nil, errors.New("bad hidden values")
			}
		}
	}
	return out, nil
}

// HiddenBytes is the (largest) encoded size of n vectors of size e.
func HiddenBytes(enc string, n, e int) int {
	if enc == EncQ8 {
		return n * (e/32*34 + 2 + 4*64)
	}
	return n * e * 2
}

// EncodeTokens packs token ids.
func EncodeTokens(t []int32) []byte {
	out := make([]byte, 0, 4*len(t))
	for _, x := range t {
		out = binary.LittleEndian.AppendUint32(out, uint32(x))
	}
	return out
}

// DecodeTokens unpacks n token ids below vocab.
func DecodeTokens(b []byte, n, vocab int) ([]int32, error) {
	if n <= 0 || len(b) != 4*n {
		return nil, errors.New("bad token list")
	}
	out := make([]int32, n)
	for i := range out {
		v := int32(binary.LittleEndian.Uint32(b[4*i:]))
		if v < 0 || int(v) >= vocab {
			return nil, errors.New("token out of range")
		}
		out[i] = v
	}
	return out, nil
}

// Cand is one candidate next token.
type Cand struct {
	ID    int32
	Logit float32
}

// TopK returns the k highest-scoring tokens.
func TopK(logits []float32, k int) []Cand {
	k = min(k, len(logits))
	c := make([]Cand, 0, k+1)
	for i, l := range logits {
		if len(c) == k && l <= c[k-1].Logit {
			continue
		}
		j := sort.Search(len(c), func(j int) bool { return c[j].Logit < l })
		c = append(c, Cand{})
		copy(c[j+1:], c[j:])
		c[j] = Cand{int32(i), l}
		if len(c) > k {
			c = c[:k]
		}
	}
	return c
}

// EncodeTop packs candidate lists (k per position).
func EncodeTop(c [][]Cand) []byte {
	var out []byte
	for _, row := range c {
		for _, x := range row {
			out = binary.LittleEndian.AppendUint32(out, uint32(x.ID))
			out = binary.LittleEndian.AppendUint32(out, math.Float32bits(x.Logit))
		}
	}
	return out
}

// DecodeTop unpacks n positions of k candidates.
func DecodeTop(b []byte, n, k, vocab int) ([][]Cand, error) {
	if n <= 0 || k <= 0 || len(b) != n*k*8 {
		return nil, errors.New("bad candidate list")
	}
	out := make([][]Cand, n)
	for i := range out {
		row := make([]Cand, k)
		for j := range row {
			p := b[8*(i*k+j):]
			row[j] = Cand{int32(binary.LittleEndian.Uint32(p)), math.Float32frombits(binary.LittleEndian.Uint32(p[4:]))}
			if row[j].ID < 0 || int(row[j].ID) >= vocab || math.IsNaN(float64(row[j].Logit)) || math.IsInf(float64(row[j].Logit), 0) {
				return nil, errors.New("bad candidate")
			}
		}
		out[i] = row
	}
	return out, nil
}

// ---- framing ----

// Frame joins a JSON header and a binary body.
func Frame(head any, body []byte) []byte {
	h, _ := json.Marshal(head)
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(h)))
	out = append(out, h...)
	return append(out, body...)
}

// Unframe splits a frame, decoding the header into head.
func Unframe(b []byte, head any) ([]byte, error) {
	if len(b) < 4 {
		return nil, errors.New("short frame")
	}
	n := binary.LittleEndian.Uint32(b)
	if n > 1<<16 || int(n) > len(b)-4 {
		return nil, errors.New("bad frame")
	}
	if err := json.Unmarshal(b[4:4+n], head); err != nil {
		return nil, err
	}
	return b[4+n:], nil
}

// ---- handshake ----

// Hello opens a session (coordinator to worker).
type Hello struct {
	From     string `json:"from"`   // coordinator's SIA address
	PubKey   string `json:"pubkey"` // its ed25519 key (hex)
	Eph      string `json:"eph"`    // fresh X25519 public key (hex)
	Unix     int64  `json:"unix"`
	Nonce    string `json:"nonce"`
	Model    string `json:"model"` // model fingerprint
	A        int    `json:"a"`     // layers [A, B)
	B        int    `json:"b"`
	Embed    bool   `json:"embed"` // takes token ids
	Head     bool   `json:"head"`  // returns candidates
	MaxCtx   int    `json:"max_ctx"`
	Priority bool   `json:"priority"`
	Sig      string `json:"sig"`
}

func (h *Hello) Digest() []byte {
	d := sha256.Sum256([]byte(fmt.Sprintf("vyrion-shard-hello-v1|%s|%s|%s|%d|%s|%s|%d|%d|%t|%t|%d|%t", h.From, h.PubKey, h.Eph, h.Unix, h.Nonce, h.Model, h.A, h.B, h.Embed, h.Head, h.MaxCtx, h.Priority)))
	return d[:]
}

// Welcome accepts a session (worker to coordinator).
type Welcome struct {
	Session string `json:"session"`
	Eph     string `json:"eph"`
	Unix    int64  `json:"unix"`
	Price   uint64 `json:"price_per_1k"` // per 1,000 tokens through the whole model
	Free    bool   `json:"free"`
	Error   string `json:"error,omitempty"`
	Sig     string `json:"sig"`
}

func (w *Welcome) Digest(hello []byte) []byte {
	d := sha256.Sum256([]byte(fmt.Sprintf("vyrion-shard-welcome-v1|%x|%s|%s|%d|%d|%t", hello, w.Session, w.Eph, w.Unix, w.Price, w.Free)))
	return d[:]
}

// NewEphemeral makes a fresh X25519 key.
func NewEphemeral() (*ecdh.PrivateKey, string) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return k, hex.EncodeToString(k.PublicKey().Bytes())
}

// SignHello fills in and signs a hello.
func SignHello(h *Hello, key ed25519.PrivateKey) {
	h.PubKey = hex.EncodeToString(key.Public().(ed25519.PublicKey))
	if h.Nonce == "" {
		var n [16]byte
		rand.Read(n[:])
		h.Nonce = hex.EncodeToString(n[:])
	}
	h.Sig = hex.EncodeToString(ed25519.Sign(key, h.Digest()))
}

// VerifyHello checks a hello's signature and returns the coordinator's key.
func VerifyHello(h *Hello) (ed25519.PublicKey, error) {
	pub, err1 := hex.DecodeString(h.PubKey)
	sig, err2 := hex.DecodeString(h.Sig)
	if err1 != nil || err2 != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, h.Digest(), sig) {
		return nil, errors.New("bad signature")
	}
	return pub, nil
}

// Channel is one direction-aware encrypted session.
type Channel struct {
	ID       string
	send     cipher.AEAD
	recv     cipher.AEAD
	sendDir  byte
	lastRecv uint64
	seq      uint64
}

func deriveKeys(priv *ecdh.PrivateKey, peerEph string, transcript []byte) (c2w, w2c []byte, err error) {
	pb, err := hex.DecodeString(peerEph)
	if err != nil {
		return nil, nil, err
	}
	pub, err := ecdh.X25519().NewPublicKey(pb)
	if err != nil {
		return nil, nil, err
	}
	shared, err := priv.ECDH(pub)
	if err != nil {
		return nil, nil, err
	}
	salt := sha256.Sum256(transcript)
	km := hkdfSHA256(shared, salt[:], []byte("vyrion-shard-v1"), 64)
	return km[:32], km[32:], nil
}

// hkdfSHA256 is HKDF (RFC 5869) with SHA-256.
func hkdfSHA256(secret, salt, info []byte, n int) []byte {
	ex := hmac.New(sha256.New, salt)
	ex.Write(secret)
	prk := ex.Sum(nil)
	var out, t []byte
	for i := byte(1); len(out) < n; i++ {
		m := hmac.New(sha256.New, prk)
		m.Write(t)
		m.Write(info)
		m.Write([]byte{i})
		t = m.Sum(nil)
		out = append(out, t...)
	}
	return out[:n]
}

func gcm(k []byte) cipher.AEAD {
	b, _ := aes.NewCipher(k)
	a, _ := cipher.NewGCM(b)
	return a
}

// WorkerChannel builds the worker's side after it signed its welcome.
func WorkerChannel(priv *ecdh.PrivateKey, h *Hello, w *Welcome) (*Channel, error) {
	hd := h.Digest()
	c2w, w2c, err := deriveKeys(priv, h.Eph, append(hd, w.Digest(hd)...))
	if err != nil {
		return nil, err
	}
	return &Channel{ID: w.Session, send: gcm(w2c), recv: gcm(c2w), sendDir: 'w'}, nil
}

// CoordChannel checks a welcome (signed by the worker's registered key) and
// builds the coordinator's side.
func CoordChannel(priv *ecdh.PrivateKey, h *Hello, w *Welcome, workerKey ed25519.PublicKey) (*Channel, error) {
	hd := h.Digest()
	sig, err := hex.DecodeString(w.Sig)
	if err != nil || len(workerKey) != ed25519.PublicKeySize || !ed25519.Verify(workerKey, w.Digest(hd), sig) {
		return nil, errors.New("the worker's answer is not signed by its registered key")
	}
	c2w, w2c, err := deriveKeys(priv, w.Eph, append(hd, w.Digest(hd)...))
	if err != nil {
		return nil, err
	}
	return &Channel{ID: w.Session, send: gcm(c2w), recv: gcm(w2c), sendDir: 'c'}, nil
}

func nonce(seq uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], seq)
	return n
}

func (c *Channel) aad(dir byte) []byte { return append([]byte(c.ID), dir) }

// Seal encrypts a message with the next sequence number (coordinator) or with
// the given one (worker replies reuse the request's number).
func (c *Channel) Seal(msg []byte, seq uint64) []byte {
	if seq == 0 {
		c.seq++
		seq = c.seq
	}
	out := binary.BigEndian.AppendUint64(nil, seq)
	return c.send.Seal(out, nonce(seq), msg, c.aad(c.sendDir))
}

// Open decrypts a message. Requests must carry increasing numbers; a reply
// must carry want (the number of the request it answers).
func (c *Channel) Open(b []byte, want uint64) ([]byte, uint64, error) {
	if len(b) < 8+16 {
		return nil, 0, errors.New("short message")
	}
	seq := binary.BigEndian.Uint64(b)
	dir := byte('c')
	if c.sendDir == 'c' {
		dir = 'w'
	}
	if want != 0 && seq != want {
		return nil, 0, errors.New("reply out of order")
	}
	if want == 0 && seq <= c.lastRecv {
		return nil, 0, errors.New("replayed message")
	}
	msg, err := c.recv.Open(nil, nonce(seq), b[8:], c.aad(dir))
	if err != nil {
		return nil, 0, errors.New("message failed authentication")
	}
	if want == 0 {
		c.lastRecv = seq
	}
	return msg, seq, nil
}

// Seq is the last sequence number sent.
func (c *Channel) Seq() uint64 { return c.seq }
