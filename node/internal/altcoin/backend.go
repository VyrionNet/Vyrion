package altcoin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Backend reads a coin's chain and broadcasts transactions through a
// public data service. It only ever sees addresses and signed transactions;
// keys never leave the wallet.
type Backend interface {
	Name() string
	Height() (int64, error)
	UTXOs(addr string) ([]UTXO, error) // confirmed and unconfirmed (Confirmations 0)
	AddressTxIDs(addr string) ([]string, error)
	RawTx(txid string) (raw []byte, confirmations int, err error)
	Broadcast(raw []byte) (string, error)
}

// ErrRateLimited: the service asked us to slow down; try again later.
var ErrRateLimited = errors.New("the data service is busy (rate limit); retrying later")

var httpClient = &http.Client{Timeout: 25 * time.Second}

func getJSON(u string, out any) error {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", "vyrion-wallet")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == 429 {
		return ErrRateLimited
	}
	if resp.StatusCode == 404 {
		return errNotFound
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("data service: HTTP %d: %s", resp.StatusCode, trimMsg(b))
	}
	return json.Unmarshal(b, out)
}

var errNotFound = errors.New("not found")

// ErrNotFound is what IsNotFound recognizes.
var ErrNotFound = errNotFound

// IsNotFound reports a 404 from the data service.
func IsNotFound(err error) bool { return errors.Is(err, errNotFound) }

func trimMsg(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ---- BlockCypher (default for mainnet) --------------------------------------

type BlockCypher struct {
	Base  string // https://api.blockcypher.com/v1/doge/main
	Token string // optional, raises the rate limit
}

// NewBlockCypher is BlockCypher for Dogecoin mainnet.
func NewBlockCypher(token string) *BlockCypher { return NewBlockCypherFor(DOGE, token) }

// NewBlockCypherFor is BlockCypher for chain c's mainnet.
func NewBlockCypherFor(c *Chain, token string) *BlockCypher {
	return &BlockCypher{Base: "https://api.blockcypher.com/v1/" + c.CypherPath, Token: token}
}

func (b *BlockCypher) Name() string { return "BlockCypher" }

func (b *BlockCypher) url(path string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	if b.Token != "" {
		q.Set("token", b.Token)
	}
	u := b.Base + path
	if e := q.Encode(); e != "" {
		u += "?" + e
	}
	return u
}

func (b *BlockCypher) Height() (int64, error) {
	var r struct {
		Height int64 `json:"height"`
	}
	if err := getJSON(b.url("", nil), &r); err != nil {
		return 0, err
	}
	return r.Height, nil
}

type bcRef struct {
	TxHash        string `json:"tx_hash"`
	TxOutputN     int    `json:"tx_output_n"`
	Value         int64  `json:"value"`
	Confirmations int    `json:"confirmations"`
	Spent         *bool  `json:"spent"`
}

func (b *BlockCypher) UTXOs(addr string) ([]UTXO, error) {
	var r struct {
		TxRefs      []bcRef `json:"txrefs"`
		Unconfirmed []bcRef `json:"unconfirmed_txrefs"`
	}
	q := url.Values{"unspentOnly": {"true"}, "includeScript": {"false"}, "limit": {"200"}}
	if err := getJSON(b.url("/addrs/"+url.PathEscape(addr), q), &r); err != nil {
		return nil, err
	}
	var out []UTXO
	seen := map[string]bool{}
	for _, x := range append(r.TxRefs, r.Unconfirmed...) {
		if x.TxOutputN < 0 || (x.Spent != nil && *x.Spent) {
			continue
		}
		k := x.TxHash + ":" + strconv.Itoa(x.TxOutputN)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, UTXO{TxID: x.TxHash, Vout: uint32(x.TxOutputN), Value: x.Value, Confirmations: x.Confirmations})
	}
	return out, nil
}

func (b *BlockCypher) AddressTxIDs(addr string) ([]string, error) {
	var r struct {
		TxRefs      []bcRef `json:"txrefs"`
		Unconfirmed []bcRef `json:"unconfirmed_txrefs"`
	}
	if err := getJSON(b.url("/addrs/"+url.PathEscape(addr), url.Values{"limit": {"50"}}), &r); err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, x := range append(r.Unconfirmed, r.TxRefs...) {
		if !seen[x.TxHash] {
			seen[x.TxHash] = true
			out = append(out, x.TxHash)
		}
	}
	return out, nil
}

func (b *BlockCypher) RawTx(txid string) ([]byte, int, error) {
	var r struct {
		Hex           string `json:"hex"`
		Confirmations int    `json:"confirmations"`
	}
	if err := getJSON(b.url("/txs/"+url.PathEscape(txid), url.Values{"includeHex": {"true"}, "limit": {"1"}}), &r); err != nil {
		return nil, 0, err
	}
	raw, err := hex.DecodeString(r.Hex)
	return raw, r.Confirmations, err
}

func (b *BlockCypher) Broadcast(raw []byte) (string, error) {
	body, _ := json.Marshal(map[string]string{"tx": hex.EncodeToString(raw)})
	req, _ := http.NewRequest("POST", b.url("/txs/push", nil), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "vyrion-wallet")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == 429 {
		return "", ErrRateLimited
	}
	var r struct {
		Tx struct {
			Hash string `json:"hash"`
		} `json:"tx"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rb, &r)
	if resp.StatusCode >= 300 || r.Error != "" {
		msg := r.Error
		if msg == "" {
			msg = trimMsg(rb)
		}
		return "", fmt.Errorf("the network refused the transaction: %s", msg)
	}
	return r.Tx.Hash, nil
}

// ---- Blockbook (any Blockbook server, e.g. a provider's endpoint for the coin) ----

type Blockbook struct {
	Base string // e.g. https://doge.example.com (without /api)
}

func (b *Blockbook) Name() string { return "Blockbook " + b.Base }

func (b *Blockbook) Height() (int64, error) {
	var r struct {
		Blockbook struct {
			BestHeight int64 `json:"bestHeight"`
		} `json:"blockbook"`
	}
	if err := getJSON(b.Base+"/api", &r); err != nil {
		return 0, err
	}
	return r.Blockbook.BestHeight, nil
}

func (b *Blockbook) UTXOs(addr string) ([]UTXO, error) {
	var r []struct {
		TxID          string `json:"txid"`
		Vout          uint32 `json:"vout"`
		Value         string `json:"value"`
		Confirmations int    `json:"confirmations"`
	}
	if err := getJSON(b.Base+"/api/v2/utxo/"+url.PathEscape(addr), &r); err != nil {
		return nil, err
	}
	out := make([]UTXO, 0, len(r))
	for _, x := range r {
		v, err := strconv.ParseInt(x.Value, 10, 64)
		if err != nil {
			return nil, errors.New("bad value from the data service")
		}
		out = append(out, UTXO{TxID: x.TxID, Vout: x.Vout, Value: v, Confirmations: x.Confirmations})
	}
	return out, nil
}

func (b *Blockbook) AddressTxIDs(addr string) ([]string, error) {
	var r struct {
		TxIDs []string `json:"txids"`
	}
	if err := getJSON(b.Base+"/api/v2/address/"+url.PathEscape(addr)+"?details=txids&pageSize=50", &r); err != nil {
		return nil, err
	}
	return r.TxIDs, nil
}

func (b *Blockbook) RawTx(txid string) ([]byte, int, error) {
	var r struct {
		Hex           string `json:"hex"`
		Confirmations int    `json:"confirmations"`
	}
	if err := getJSON(b.Base+"/api/v2/tx/"+url.PathEscape(txid), &r); err != nil {
		return nil, 0, err
	}
	raw, err := hex.DecodeString(r.Hex)
	return raw, r.Confirmations, err
}

func (b *Blockbook) Broadcast(raw []byte) (string, error) {
	req, _ := http.NewRequest("POST", b.Base+"/api/v2/sendtx/", strings.NewReader(hex.EncodeToString(raw)))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("User-Agent", "vyrion-wallet")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == 429 {
		return "", ErrRateLimited
	}
	var r struct {
		Result string `json:"result"`
		Error  any    `json:"error"`
	}
	_ = json.Unmarshal(rb, &r)
	if resp.StatusCode >= 300 || r.Error != nil || r.Result == "" {
		return "", fmt.Errorf("the network refused the transaction: %s", trimMsg(rb))
	}
	return r.Result, nil
}
