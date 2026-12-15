// Package poolminer connects Vyrion's GPU miner to a Stratum v1 server (any
// Vyrion node's built-in Stratum, or a pool), so mining rigs such as HiveOS
// can mine without running a full node on every rig.
//
// One Stratum connection serves all GPUs of a rig: each GPU gets its own
// extranonce2 range, so no two GPUs (or rounds) ever search the same work.
package poolminer

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/gpuminer"
)

// Job is one mining.notify.
type Job struct {
	ID      string
	Prev    blockchain.Hash // in header byte order
	Coinb1  []byte
	Coinb2  []byte
	Branch  []blockchain.Hash
	Version uint32
	Bits    uint32
	NTime   uint32
	Diff    float64
	seq     uint64
}

// Client is a Stratum v1 client with failover between pool URLs.
type Client struct {
	URLs  []string // stratum+tcp://host:port, tried in order
	User  string   // <Vyrion address>[.worker]
	Pass  string
	Agent string
	Log   *slog.Logger

	mu        sync.Mutex
	conn      net.Conn
	w         *bufio.Writer
	wmu       sync.Mutex
	job       *Job
	en1       []byte
	en2Size   int
	diff      float64
	nextID    int
	pending   map[int]chan reply
	connected bool
	pool      string
	lastErr   string
	since     time.Time

	jobSeq   atomic.Uint64
	Accepted atomic.Uint64
	Rejected atomic.Uint64
	Stale    atomic.Uint64
	Blocks   atomic.Uint64 // shares that also met the block target
}

type reply struct {
	ok  bool
	err string
}

type msg struct {
	ID     *int              `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
	Result json.RawMessage   `json:"result"`
	Error  json.RawMessage   `json:"error"`
}

func (c *Client) logger() *slog.Logger {
	if c.Log == nil {
		return slog.Default()
	}
	return c.Log
}

// Run keeps a connection to one of the pools until ctx ends.
func (c *Client) Run(ctx context.Context) {
	if len(c.URLs) == 0 {
		c.setErr("no pool URL given")
		return
	}
	i, fails := 0, 0
	for ctx.Err() == nil {
		url := c.URLs[i%len(c.URLs)]
		start := time.Now()
		err := c.session(ctx, url)
		if ctx.Err() != nil {
			return
		}
		c.setErr(err.Error())
		c.logger().Warn("pool connection ended", "pool", url, "err", err)
		if time.Since(start) > 2*time.Minute {
			fails = 0 // it worked for a while: try the same pool again first
		} else {
			fails++
		}
		var oe *net.OpError
		unreachable := errors.As(err, &oe) && oe.Op == "dial" // the pool is down or the address is wrong
		if (fails >= 3 || (unreachable && fails >= 2)) && len(c.URLs) > 1 {
			i, fails = i+1, 0
			c.logger().Info("switching to the next pool", "pool", c.URLs[i%len(c.URLs)])
		}
		wait := time.Duration(min(fails, 5)+1) * 2 * time.Second
		if unreachable {
			wait = 2 * time.Second
		}
		if strings.Contains(err.Error(), "authorize") {
			wait = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func hostPort(url string) string {
	for _, p := range []string{"stratum+tcp://", "stratum+tls://", "stratum://", "tcp://"} {
		url = strings.TrimPrefix(url, p)
	}
	return strings.TrimRight(url, "/")
}

func (c *Client) session(ctx context.Context, url string) error {
	d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", hostPort(url))
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	c.mu.Lock()
	c.conn, c.w, c.pending, c.nextID = conn, bufio.NewWriter(conn), map[int]chan reply{}, 10
	c.job, c.en1, c.en2Size, c.connected, c.pool = nil, nil, 0, false, url
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.connected, c.job = false, nil
		for _, ch := range c.pending {
			ch <- reply{false, "disconnected"}
		}
		c.pending = map[int]chan reply{}
		c.mu.Unlock()
		c.jobSeq.Add(1) // GPUs drop the old work
	}()
	agent := c.Agent
	if agent == "" {
		agent = "vyrion-gpuminer"
	}
	if err := c.send(map[string]any{"id": 1, "method": "mining.subscribe", "params": []any{agent}}); err != nil {
		return err
	}
	if err := c.send(map[string]any{"id": 2, "method": "mining.authorize", "params": []any{c.User, c.Pass}}); err != nil {
		return err
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Minute)) // the server sends work at least every 30 s
		if !sc.Scan() {
			if err := sc.Err(); err != nil {
				return err
			}
			return errors.New("the pool closed the connection")
		}
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Method != "" {
			c.notification(m)
			continue
		}
		if m.ID == nil {
			continue
		}
		switch *m.ID {
		case 1:
			if err := c.subscribed(m); err != nil {
				return err
			}
		case 2:
			var ok bool
			if json.Unmarshal(m.Result, &ok) != nil || !ok {
				return fmt.Errorf("the pool refused to authorize %q: %s (the worker name must start with your Vyrion address)", c.User, errText(m.Error))
			}
			c.mu.Lock()
			c.connected, c.lastErr, c.since = true, "", time.Now()
			c.mu.Unlock()
			c.logger().Info("connected to the pool", "pool", url, "worker", c.User)
		default:
			c.mu.Lock()
			ch := c.pending[*m.ID]
			delete(c.pending, *m.ID)
			c.mu.Unlock()
			if ch != nil {
				var ok bool
				_ = json.Unmarshal(m.Result, &ok)
				ch <- reply{ok, errText(m.Error)}
			}
		}
	}
}

func errText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var arr []any
	if json.Unmarshal(raw, &arr) == nil && len(arr) >= 2 {
		return fmt.Sprint(arr[1])
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func (c *Client) subscribed(m msg) error {
	var res []json.RawMessage
	if json.Unmarshal(m.Result, &res) != nil || len(res) < 3 {
		return fmt.Errorf("unexpected subscribe reply: %s %s", m.Result, errText(m.Error))
	}
	var en1Hex string
	var en2Size int
	if json.Unmarshal(res[1], &en1Hex) != nil || json.Unmarshal(res[2], &en2Size) != nil {
		return errors.New("unexpected subscribe reply")
	}
	en1, err := hex.DecodeString(en1Hex)
	if err != nil || en2Size < 1 || en2Size > 16 {
		return errors.New("bad extranonce from the pool")
	}
	c.mu.Lock()
	c.en1, c.en2Size = en1, en2Size
	c.mu.Unlock()
	return nil
}

func pstr(p []json.RawMessage, i int) string {
	if i >= len(p) {
		return ""
	}
	var s string
	_ = json.Unmarshal(p[i], &s)
	return s
}

func hexU32(s string) (uint32, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return 0, errors.New("bad 4-byte hex")
	}
	return binary.BigEndian.Uint32(b), nil
}

// swapWords reverses the bytes in each 4-byte word (Stratum's prevhash form).
func swapWords(b []byte) blockchain.Hash {
	var h blockchain.Hash
	for i := 0; i < 8 && i*4+4 <= len(b); i++ {
		for j := 0; j < 4; j++ {
			h[i*4+j] = b[i*4+3-j]
		}
	}
	return h
}

func (c *Client) notification(m msg) {
	switch m.Method {
	case "mining.set_difficulty":
		var d float64
		if len(m.Params) > 0 && json.Unmarshal(m.Params[0], &d) == nil && d > 0 {
			c.mu.Lock()
			c.diff = d
			c.mu.Unlock()
		}
	case "mining.set_extranonce":
		en1, err := hex.DecodeString(pstr(m.Params, 0))
		var n int
		if err == nil && len(m.Params) > 1 && json.Unmarshal(m.Params[1], &n) == nil && n > 0 {
			c.mu.Lock()
			c.en1, c.en2Size = en1, n
			c.mu.Unlock()
		}
	case "mining.notify":
		p := m.Params
		if len(p) < 8 {
			return
		}
		prev, e1 := hex.DecodeString(pstr(p, 1))
		cb1, e2 := hex.DecodeString(pstr(p, 2))
		cb2, e3 := hex.DecodeString(pstr(p, 3))
		var br []string
		e4 := json.Unmarshal(p[4], &br)
		ver, e5 := hexU32(pstr(p, 5))
		bits, e6 := hexU32(pstr(p, 6))
		nt, e7 := hexU32(pstr(p, 7))
		if errors.Join(e1, e2, e3, e4, e5, e6, e7) != nil || len(prev) != 32 {
			c.logger().Warn("ignoring a malformed job from the pool")
			return
		}
		j := &Job{ID: pstr(p, 0), Prev: swapWords(prev), Coinb1: cb1, Coinb2: cb2, Version: ver, Bits: bits, NTime: nt}
		for _, s := range br {
			b, err := hex.DecodeString(s)
			if err != nil || len(b) != 32 {
				return
			}
			var h blockchain.Hash
			copy(h[:], b)
			j.Branch = append(j.Branch, h)
		}
		c.mu.Lock()
		j.Diff = c.diff
		if j.Diff <= 0 {
			j.Diff = 1
		}
		j.seq = c.jobSeq.Add(1)
		c.job = j
		c.mu.Unlock()
	}
}

func (c *Client) send(v any) error {
	b, _ := json.Marshal(v)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.mu.Lock()
	conn, w := c.conn, c.w
	c.mu.Unlock()
	if conn == nil {
		return errors.New("not connected")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := w.Write(append(b, '\n')); err != nil {
		return err
	}
	return w.Flush()
}

// ShareTarget is the hash target for a Scrypt Stratum share difficulty
// (difficulty 1 = 0x0000ffff… / 65536, as Litecoin pools use).
func ShareTarget(d float64) *big.Int {
	diff1 := new(big.Int).Lsh(big.NewInt(0xFFFF), 208)
	r := new(big.Rat).SetFrac(new(big.Int).Mul(diff1, big.NewInt(65536)), big.NewInt(1))
	r.Quo(r, new(big.Rat).SetFloat64(d))
	t := new(big.Int).Quo(r.Num(), r.Denom())
	max := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	if t.Cmp(max) > 0 {
		return max
	}
	return t
}

// Header builds the 80-byte header for a job and extranonce2 (nonce 0).
func Header(j *Job, en1, en2 []byte) []byte {
	cb := make([]byte, 0, len(j.Coinb1)+len(en1)+len(en2)+len(j.Coinb2))
	cb = append(append(append(append(cb, j.Coinb1...), en1...), en2...), j.Coinb2...)
	root := blockchain.DoubleSHA(cb)
	for _, b := range j.Branch {
		root = blockchain.DoubleSHA(append(root[:], b[:]...))
	}
	h := make([]byte, 80)
	binary.LittleEndian.PutUint32(h[0:], j.Version)
	copy(h[4:36], j.Prev[:])
	copy(h[36:68], root[:])
	binary.LittleEndian.PutUint32(h[68:], j.NTime)
	binary.LittleEndian.PutUint32(h[72:], j.Bits)
	return h
}

// Work is the gpuminer.Source: fresh work for a GPU from the current job.
func (c *Client) Work(dev int, round uint32) (*gpuminer.Work, error) {
	c.mu.Lock()
	j, en1, n, ok := c.job, append([]byte(nil), c.en1...), c.en2Size, c.connected
	c.mu.Unlock()
	if !ok || j == nil || n == 0 {
		return nil, errors.New("waiting for the pool")
	}
	// extranonce2: device in the top byte, round below, so every GPU and
	// every round searches different work.
	en2 := make([]byte, n)
	v := uint64(dev&0xff)<<24 | uint64(round&0xffffff)
	for i := 0; i < n && i < 8; i++ {
		en2[n-1-i] = byte(v >> (8 * i))
	}
	hdr := Header(j, en1, en2)
	seq := j.seq
	return &gpuminer.Work{
		Header: hdr,
		Target: ShareTarget(j.Diff),
		Height: 0,
		Submit: func(nonce uint32) (bool, error) {
			isBlock := false
			h := append([]byte(nil), hdr...)
			binary.LittleEndian.PutUint32(h[76:], nonce)
			if blockchain.HashToBig(blockchain.Hash(blockchain.PoWHash(h))).Cmp(blockchain.CompactToBig(j.Bits)) <= 0 {
				isBlock = true
			}
			ok, err := c.submit(j, en2, nonce)
			if ok && isBlock {
				c.Blocks.Add(1)
				c.logger().Info("this share is a BLOCK", "job", j.ID)
			}
			return ok, err
		},
		Stale: func() bool { return c.jobSeq.Load() != seq },
	}, nil
}

func be32(v uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return hex.EncodeToString(b[:])
}

func (c *Client) submit(j *Job, en2 []byte, nonce uint32) (bool, error) {
	c.mu.Lock()
	if !c.connected {
		c.mu.Unlock()
		c.Stale.Add(1)
		return false, errors.New("not connected to the pool")
	}
	id := c.nextID
	c.nextID++
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	err := c.send(map[string]any{"id": id, "method": "mining.submit",
		"params": []any{c.User, j.ID, hex.EncodeToString(en2), be32(j.NTime), be32(nonce)}})
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return false, err
	}
	select {
	case r := <-ch:
		if r.ok {
			c.Accepted.Add(1)
			return true, nil
		}
		if strings.Contains(r.err, "stale") || strings.Contains(r.err, "not synced") {
			c.Stale.Add(1)
		} else {
			c.Rejected.Add(1)
		}
		return false, fmt.Errorf("share rejected: %s", r.err)
	case <-time.After(20 * time.Second):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		c.Rejected.Add(1)
		return false, errors.New("the pool did not answer the share")
	}
}

func (c *Client) setErr(s string) {
	c.mu.Lock()
	c.lastErr = s
	c.mu.Unlock()
}

// State reports the connection.
type State struct {
	Pool       string  `json:"pool"`
	Connected  bool    `json:"connected"`
	Difficulty float64 `json:"difficulty"`
	Since      int64   `json:"connected_since,omitempty"`
	Error      string  `json:"error,omitempty"`
	Accepted   uint64  `json:"accepted"`
	Rejected   uint64  `json:"rejected"`
	Stale      uint64  `json:"stale"`
	Blocks     uint64  `json:"blocks"`
}

func (c *Client) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := State{Pool: c.pool, Connected: c.connected, Difficulty: c.diff, Error: c.lastErr,
		Accepted: c.Accepted.Load(), Rejected: c.Rejected.Load(), Stale: c.Stale.Load(), Blocks: c.Blocks.Load()}
	if c.connected {
		s.Since = c.since.Unix()
	}
	return s
}
