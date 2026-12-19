package altcoin

import (
	"bufio"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Electrum is a Backend that talks to public Electrum servers (the protocol
// Electron Cash and Fulcrum use) over TLS. Certificates must be valid, so
// nobody on the network path can pose as a server. A server that fails is
// skipped for a while and the next one is tried.
type Electrum struct {
	Servers []string    // "host:port" (TLS)
	Net     *Net        // to turn addresses into scripts
	TLS     *tls.Config // nil: system roots (tests set their own)
	Timeout time.Duration

	mu   sync.Mutex
	next int
	bad  map[string]time.Time
}

func (e *Electrum) Name() string { return "Electrum servers" }

type rpcConn struct {
	c  net.Conn
	r  *bufio.Reader
	id int
}

func (e *Electrum) dial(server string) (*rpcConn, error) {
	host, _, err := net.SplitHostPort(server)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if e.TLS != nil {
		cfg = e.TLS.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName = host
		}
	}
	to := e.Timeout
	if to == 0 {
		to = 20 * time.Second
	}
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: to}, "tcp", server, cfg)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(to))
	rc := &rpcConn{c: c, r: bufio.NewReaderSize(c, 1<<16)}
	if _, err := rc.call("server.version", "vyrion", "1.4"); err != nil {
		c.Close()
		return nil, err
	}
	return rc, nil
}

func (rc *rpcConn) call(method string, params ...any) (json.RawMessage, error) {
	rc.id++
	if params == nil {
		params = []any{}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rc.id, "method": method, "params": params})
	if _, err := rc.c.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	for {
		line, err := rc.r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var resp struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, fmt.Errorf("bad reply from the server: %v", err)
		}
		if resp.ID == nil || *resp.ID != rc.id { // a notification or a stale reply
			continue
		}
		if resp.Error != nil {
			return nil, &electrumError{resp.Error.Code, resp.Error.Message}
		}
		return resp.Result, nil
	}
}

type electrumError struct {
	code int
	msg  string
}

func (e *electrumError) Error() string { return "server: " + e.msg }

// with runs f on a connection to a working server, trying the next one when
// a server cannot be reached or misbehaves. Errors the server reports about
// the request itself (like "transaction not found") are returned as they are.
func (e *Electrum) with(f func(*rpcConn) error) error {
	if len(e.Servers) == 0 {
		return errors.New("no Electrum servers set")
	}
	var last error
	for try := 0; try < len(e.Servers) && try < 4; try++ {
		e.mu.Lock()
		if e.bad == nil {
			e.bad = map[string]time.Time{}
		}
		var s string
		for k := 0; k < len(e.Servers); k++ {
			c := e.Servers[(e.next+k)%len(e.Servers)]
			if time.Since(e.bad[c]) > 10*time.Minute {
				s = c
				e.next = (e.next + k) % len(e.Servers)
				break
			}
		}
		if s == "" { // all were bad recently: try them again
			s = e.Servers[e.next%len(e.Servers)]
		}
		e.mu.Unlock()
		rc, err := e.dial(s)
		if err == nil {
			err = f(rc)
			rc.c.Close()
			var ee *electrumError
			if err == nil || errors.As(err, &ee) {
				return err
			}
		}
		last = fmt.Errorf("%s: %v", s, err)
		e.mu.Lock()
		e.bad[s] = time.Now()
		e.next = (e.next + 1) % len(e.Servers)
		e.mu.Unlock()
	}
	return last
}

// scriptHash is the Electrum id of an output script: sha256, byte-reversed.
func scriptHash(script []byte) string {
	h := sha256.Sum256(script)
	for i, j := 0, len(h)-1; i < j; i, j = i+1, j-1 {
		h[i], h[j] = h[j], h[i]
	}
	return hex.EncodeToString(h[:])
}

func (e *Electrum) addrHash(addr string) (string, error) {
	a, err := e.Net.Decode(addr)
	if err != nil {
		return "", err
	}
	return scriptHash(AddressScript(a)), nil
}

func tip(rc *rpcConn) (int64, error) {
	r, err := rc.call("blockchain.headers.subscribe")
	if err != nil {
		return 0, err
	}
	var h struct {
		Height int64 `json:"height"`
	}
	if err := json.Unmarshal(r, &h); err != nil || h.Height <= 0 {
		return 0, errors.New("bad chain tip from the server")
	}
	return h.Height, nil
}

func (e *Electrum) Height() (int64, error) {
	var h int64
	err := e.with(func(rc *rpcConn) (err error) { h, err = tip(rc); return })
	return h, err
}

func confs(tipH, h int64) int {
	if h <= 0 || h > tipH {
		return 0
	}
	return int(tipH - h + 1)
}

func (e *Electrum) UTXOs(addr string) ([]UTXO, error) {
	sh, err := e.addrHash(addr)
	if err != nil {
		return nil, err
	}
	var out []UTXO
	err = e.with(func(rc *rpcConn) error {
		t, err := tip(rc)
		if err != nil {
			return err
		}
		r, err := rc.call("blockchain.scripthash.listunspent", sh)
		if err != nil {
			return err
		}
		var us []struct {
			TxHash string `json:"tx_hash"`
			TxPos  uint32 `json:"tx_pos"`
			Height int64  `json:"height"`
			Value  int64  `json:"value"`
		}
		if err := json.Unmarshal(r, &us); err != nil {
			return errors.New("bad UTXO list from the server")
		}
		out = out[:0]
		for _, u := range us {
			if len(u.TxHash) != 64 || u.Value <= 0 {
				return errors.New("bad UTXO from the server")
			}
			out = append(out, UTXO{TxID: u.TxHash, Vout: u.TxPos, Value: u.Value, Confirmations: confs(t, u.Height)})
		}
		return nil
	})
	return out, err
}

func (e *Electrum) history(rc *rpcConn, sh string) ([]struct {
	TxHash string `json:"tx_hash"`
	Height int64  `json:"height"`
}, error) {
	r, err := rc.call("blockchain.scripthash.get_history", sh)
	if err != nil {
		return nil, err
	}
	var hs []struct {
		TxHash string `json:"tx_hash"`
		Height int64  `json:"height"`
	}
	if err := json.Unmarshal(r, &hs); err != nil {
		return nil, errors.New("bad history from the server")
	}
	return hs, nil
}

func (e *Electrum) AddressTxIDs(addr string) ([]string, error) {
	sh, err := e.addrHash(addr)
	if err != nil {
		return nil, err
	}
	var out []string
	err = e.with(func(rc *rpcConn) error {
		hs, err := e.history(rc, sh)
		if err != nil {
			return err
		}
		out = out[:0]
		for _, h := range hs {
			out = append(out, h.TxHash)
		}
		return nil
	})
	return out, err
}

// RawTx returns the transaction and its confirmations. Electrum has no
// "confirmations of a txid" call, so they come from the history of the
// transaction's first output script, which always lists it.
func (e *Electrum) RawTx(txid string) ([]byte, int, error) {
	var raw []byte
	var n int
	err := e.with(func(rc *rpcConn) error {
		r, err := rc.call("blockchain.transaction.get", txid)
		if err != nil {
			return err
		}
		var hx string
		if err := json.Unmarshal(r, &hx); err != nil {
			return errors.New("bad transaction from the server")
		}
		if raw, err = hex.DecodeString(hx); err != nil {
			return errors.New("bad transaction from the server")
		}
		tx, err := ParseTx(raw)
		if err != nil {
			return err
		}
		if tx.TxID() != strings.ToLower(txid) {
			return errors.New("the server sent another transaction")
		}
		t, err := tip(rc)
		if err != nil {
			return err
		}
		if len(tx.Out) == 0 { // ParseTx refuses these; never index blindly on server data
			return errors.New("bad transaction from the server")
		}
		hs, err := e.history(rc, scriptHash(tx.Out[0].Script))
		if err != nil {
			return err
		}
		n = 0
		for _, h := range hs {
			if h.TxHash == tx.TxID() {
				n = confs(t, h.Height)
			}
		}
		return nil
	})
	if err != nil {
		var ee *electrumError
		if errors.As(err, &ee) && (strings.Contains(strings.ToLower(ee.msg), "not found") || strings.Contains(strings.ToLower(ee.msg), "no such")) {
			return nil, 0, errNotFound
		}
	}
	return raw, n, err
}

func (e *Electrum) Broadcast(raw []byte) (string, error) {
	var id string
	err := e.with(func(rc *rpcConn) error {
		r, err := rc.call("blockchain.transaction.broadcast", hex.EncodeToString(raw))
		if err != nil {
			return err
		}
		return json.Unmarshal(r, &id)
	})
	if err != nil {
		var ee *electrumError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("the network refused the transaction: %s", trimMsg([]byte(ee.msg)))
		}
		return "", err
	}
	return id, nil
}
