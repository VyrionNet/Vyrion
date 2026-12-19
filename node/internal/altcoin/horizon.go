package altcoin

// A client for Stellar Horizon servers (the public REST API in front of
// stellar-core): ledger state, accounts, transactions and submission. Like
// the other data services, a Horizon server is trusted to report the other
// side's escrow truthfully; everything this wallet signs is built and
// checked here.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxXLMFee caps the fee per operation the wallet offers (stroops).
const MaxXLMFee = 10_000 // 0.001 XLM

type Horizon struct {
	Servers []string // base URLs, e.g. https://horizon.stellar.org
	HTTP    *http.Client
	mu      sync.Mutex
	next    int
}

func (h *Horizon) Name() string { return "Stellar Horizon servers" }

// errHTTP carries a status code and body from a server.
type errHTTP struct {
	code int
	body []byte
}

func (e *errHTTP) Error() string { return fmt.Sprintf("HTTP %d: %s", e.code, trimMsg(e.body)) }

// do runs one request against the servers in turn (up to three). A 404 is
// an answer, not a failure: found=false.
func (h *Horizon) do(method, path string, form url.Values, out any) (found bool, err error) {
	if len(h.Servers) == 0 {
		return false, errors.New("no Stellar Horizon servers set")
	}
	hc := h.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 40 * time.Second} // submission waits for a ledger
	}
	var last error
	for try := 0; try < len(h.Servers) && try < 3; try++ {
		h.mu.Lock()
		srv := strings.TrimRight(h.Servers[h.next%len(h.Servers)], "/")
		h.mu.Unlock()
		var req *http.Request
		if method == "POST" {
			req, _ = http.NewRequest("POST", srv+path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req, _ = http.NewRequest("GET", srv+path, nil)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "vyrion-wallet")
		resp, err := hc.Do(req)
		if err != nil {
			last = err
		} else {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			resp.Body.Close()
			switch {
			case resp.StatusCode == 200:
				if out != nil {
					if err := json.Unmarshal(b, out); err != nil {
						return false, fmt.Errorf("bad reply from %s: %v", srv, err)
					}
				}
				return true, nil
			case resp.StatusCode == 404 && method == "GET":
				return false, nil
			case resp.StatusCode == 400 && method == "POST":
				return false, &errHTTP{400, b} // the network's answer: no point asking another server
			case resp.StatusCode == 429 || resp.StatusCode == 503:
				last = ErrRateLimited
			default:
				last = &errHTTP{resp.StatusCode, b}
			}
		}
		h.mu.Lock()
		h.next++
		h.mu.Unlock()
		if method == "POST" {
			if eh, ok := last.(*errHTTP); ok && eh.code == 504 {
				return false, last // timed out waiting for a ledger: may still apply
			}
		}
	}
	return false, last
}

func (h *Horizon) get(path string, out any) (bool, error) { return h.do("GET", path, nil, out) }

// XLMLedger is the latest closed ledger.
type XLMLedger struct {
	Seq         uint32
	CloseTime   int64
	BaseFee     int64 // stroops per operation
	BaseReserve int64 // stroops
}

func (h *Horizon) Ledger() (XLMLedger, error) {
	var r struct {
		Embedded struct {
			Records []struct {
				Sequence    uint32 `json:"sequence"`
				ClosedAt    string `json:"closed_at"`
				BaseFee     int64  `json:"base_fee_in_stroops"`
				BaseReserve int64  `json:"base_reserve_in_stroops"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if _, err := h.get("/ledgers?order=desc&limit=1", &r); err != nil {
		return XLMLedger{}, err
	}
	if len(r.Embedded.Records) == 0 {
		return XLMLedger{}, errors.New("Horizon returned no ledger")
	}
	l := r.Embedded.Records[0]
	t, err := time.Parse(time.RFC3339, l.ClosedAt)
	if err != nil || l.Sequence == 0 || l.BaseReserve <= 0 || l.BaseFee <= 0 {
		return XLMLedger{}, errors.New("Horizon returned a bad ledger")
	}
	return XLMLedger{Seq: l.Sequence, CloseTime: t.Unix(), BaseFee: l.BaseFee, BaseReserve: l.BaseReserve}, nil
}

// FeePerOp is the fee per operation to offer: the network's recent going
// rate (90th percentile of fees charged), never below the base fee or above
// MaxXLMFee. Only what the ledger needs is charged.
func (h *Horizon) FeePerOp(base int64) int64 {
	fee := base
	var r struct {
		Charged struct {
			P90 string `json:"p90"`
		} `json:"fee_charged"`
	}
	if ok, err := h.get("/fee_stats", &r); err == nil && ok {
		if v, err := strconv.ParseInt(r.Charged.P90, 10, 64); err == nil && v > fee {
			fee = v
		}
	}
	return min(max(fee, 100), MaxXLMFee)
}

type XLMSignerInfo struct {
	Key    string `json:"key"`
	Type   string `json:"type"` // ed25519_public_key, sha256_hash, preauth_tx
	Weight uint32 `json:"weight"`
}

// XLMAccount is an account as Horizon shows it.
type XLMAccount struct {
	Exists      bool
	ID          string
	Seq         int64
	Balance     int64 // stroops of XLM
	Selling     int64 // XLM promised to open offers
	Subentries  int64
	Sponsoring  int64
	Sponsored   int64
	Sponsor     string
	Low         uint32
	Med         uint32
	High        uint32
	Signers     []XLMSignerInfo
	PagingToken string
}

type horizonAccount struct {
	ID         string `json:"account_id"`
	Sequence   string `json:"sequence"`
	Subentries int64  `json:"subentry_count"`
	Sponsoring int64  `json:"num_sponsoring"`
	Sponsored  int64  `json:"num_sponsored"`
	Sponsor    string `json:"sponsor"`
	Thresholds struct {
		Low  uint32 `json:"low_threshold"`
		Med  uint32 `json:"med_threshold"`
		High uint32 `json:"high_threshold"`
	} `json:"thresholds"`
	Balances []struct {
		Balance   string `json:"balance"`
		Selling   string `json:"selling_liabilities"`
		AssetType string `json:"asset_type"`
	} `json:"balances"`
	Signers     []XLMSignerInfo `json:"signers"`
	PagingToken string          `json:"paging_token"`
}

func (a *horizonAccount) parse() (XLMAccount, error) {
	seq, err := strconv.ParseInt(a.Sequence, 10, 64)
	if err != nil || a.ID == "" {
		return XLMAccount{}, errors.New("Horizon returned a bad account")
	}
	acc := XLMAccount{Exists: true, ID: a.ID, Seq: seq, Subentries: a.Subentries, Sponsoring: a.Sponsoring, Sponsored: a.Sponsored,
		Sponsor: a.Sponsor, Low: a.Thresholds.Low, Med: a.Thresholds.Med, High: a.Thresholds.High, Signers: a.Signers, PagingToken: a.PagingToken}
	for _, b := range a.Balances {
		if b.AssetType != "native" {
			continue
		}
		if acc.Balance, err = ParseXLMAmount(b.Balance); err != nil {
			return acc, err
		}
		if b.Selling != "" {
			if acc.Selling, err = ParseXLMAmount(b.Selling); err != nil {
				return acc, err
			}
		}
	}
	return acc, nil
}

// MinBalance is the XLM the account must keep: (2 + subentries +
// sponsoring - sponsored) base reserves.
func (a XLMAccount) MinBalance(baseReserve int64) int64 {
	return (2 + a.Subentries + a.Sponsoring - a.Sponsored) * baseReserve
}

// Spendable is the XLM above the minimum balance and open offers.
func (a XLMAccount) Spendable(baseReserve int64) int64 {
	if !a.Exists {
		return 0
	}
	return a.Balance - a.MinBalance(baseReserve) - a.Selling
}

func (h *Horizon) Account(addr string) (XLMAccount, error) {
	if _, err := DecodeXLMAddress(addr); err != nil {
		return XLMAccount{}, err
	}
	var a horizonAccount
	ok, err := h.get("/accounts/"+addr, &a)
	if err != nil || !ok {
		return XLMAccount{}, err
	}
	acc, err := a.parse()
	if err == nil && acc.ID != addr {
		return XLMAccount{}, errors.New("Horizon returned another account")
	}
	return acc, err
}

// AccountsWithSigner lists the accounts that have addr as a signer (where
// a swap escrow to addr is found).
func (h *Horizon) AccountsWithSigner(addr string, maxPages int) ([]XLMAccount, error) {
	var out []XLMAccount
	cursor := ""
	for page := 0; page < maxPages; page++ {
		var r struct {
			Embedded struct {
				Records []horizonAccount `json:"records"`
			} `json:"_embedded"`
		}
		q := "/accounts?signer=" + url.QueryEscape(addr) + "&limit=200&order=asc"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		if _, err := h.get(q, &r); err != nil {
			return nil, err
		}
		for _, a := range r.Embedded.Records {
			acc, err := a.parse()
			if err != nil {
				return nil, err
			}
			out = append(out, acc)
			cursor = a.PagingToken
			if cursor == "" {
				cursor = a.ID
			}
		}
		if len(r.Embedded.Records) < 200 {
			return out, nil
		}
	}
	return out, errors.New("too many Stellar accounts list this address as a signer")
}

// XLMTxInfo is a transaction Horizon has in a ledger.
type XLMTxInfo struct {
	Found       bool
	Successful  bool
	Hash        string
	Ledger      uint32
	Envelope    string
	Signatures  [][]byte // outer and (fee bump) inner signatures
	PagingToken string
}

type horizonTx struct {
	Hash        string   `json:"hash"`
	Successful  bool     `json:"successful"`
	Ledger      uint32   `json:"ledger"`
	Envelope    string   `json:"envelope_xdr"`
	Signatures  []string `json:"signatures"`
	PagingToken string   `json:"paging_token"`
	Inner       *struct {
		Hash       string   `json:"hash"`
		Signatures []string `json:"signatures"`
	} `json:"inner_transaction"`
}

func (t *horizonTx) parse() XLMTxInfo {
	i := XLMTxInfo{Found: true, Successful: t.Successful, Hash: t.Hash, Ledger: t.Ledger, Envelope: t.Envelope, PagingToken: t.PagingToken}
	sigs := t.Signatures
	if t.Inner != nil {
		sigs = append(append([]string(nil), sigs...), t.Inner.Signatures...)
	}
	for _, s := range sigs {
		if b, err := base64.StdEncoding.DecodeString(s); err == nil {
			i.Signatures = append(i.Signatures, b)
		}
	}
	return i
}

func (h *Horizon) Tx(hash string) (XLMTxInfo, error) {
	if len(hash) != 64 {
		return XLMTxInfo{}, nil
	}
	var t horizonTx
	ok, err := h.get("/transactions/"+strings.ToLower(hash), &t)
	if err != nil || !ok {
		return XLMTxInfo{}, err
	}
	if !strings.EqualFold(t.Hash, hash) {
		return XLMTxInfo{}, errors.New("Horizon returned another transaction")
	}
	return t.parse(), nil
}

// AccountTxs pages through an account's successful transactions, oldest
// first, from cursor ("" = the start); next is "" at the end.
func (h *Horizon) AccountTxs(addr, cursor string) (txs []XLMTxInfo, next string, err error) {
	var r struct {
		Embedded struct {
			Records []horizonTx `json:"records"`
		} `json:"_embedded"`
	}
	q := "/accounts/" + addr + "/transactions?order=asc&limit=200&include_failed=false"
	if cursor != "" {
		q += "&cursor=" + url.QueryEscape(cursor)
	}
	ok, err := h.get(q, &r)
	if err != nil || !ok {
		return nil, "", err
	}
	for _, t := range r.Embedded.Records {
		txs = append(txs, t.parse())
	}
	if len(r.Embedded.Records) == 200 {
		next = r.Embedded.Records[199].PagingToken
	}
	return txs, next, nil
}

// Submit sends a signed envelope. The result is "success" (applied),
// "pending" (Horizon timed out waiting for a ledger: it may still apply),
// or the network's result code ("tx_bad_seq", "tx_failed: op_underfunded").
func (h *Horizon) Submit(envB64 string) (string, error) {
	_, err := h.do("POST", "/transactions", url.Values{"tx": {envB64}}, nil)
	if err == nil {
		return "success", nil
	}
	var eh *errHTTP
	if !errors.As(err, &eh) {
		return "", err
	}
	if eh.code == 504 {
		return "pending", nil
	}
	var r struct {
		Extras struct {
			Codes struct {
				Tx  string   `json:"transaction"`
				Ops []string `json:"operations"`
			} `json:"result_codes"`
		} `json:"extras"`
	}
	if json.Unmarshal(eh.body, &r) != nil || r.Extras.Codes.Tx == "" {
		return "", err
	}
	code := r.Extras.Codes.Tx
	for _, o := range r.Extras.Codes.Ops {
		if o != "op_success" {
			code += ": " + o
			break
		}
	}
	return code, nil
}

// Signer finds a signer's weight by key (0 if absent).
func (a XLMAccount) Signer(key string) (uint32, bool) {
	for _, s := range a.Signers {
		if s.Key == key {
			return s.Weight, true
		}
	}
	return 0, false
}
