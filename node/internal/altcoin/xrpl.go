package altcoin

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// XRP Ledger support for atomic swaps: accounts (r... addresses), the
// canonical binary format, secp256k1 signing, and PREIMAGE-SHA-256 escrows
// (EscrowCreate / EscrowFinish / EscrowCancel). Field and type codes are
// from ripple-binary-codec's definitions.json; the tests check the encoder
// against its escrow fixtures and a real signed EscrowFinish.
//
// Amounts: the swap code keeps every coin in 8-decimal units, so 1 XRP is
// 100,000,000 units here and 1,000,000 drops on the ledger: drops = units/100.

const rippleAlphabet = "rpshnaf39wBUDNEGHJKLM4PQRST7VWXYZ2bcdeCg65jkm8oFqi1tuvAxyz"

// UnitsPerDrop converts between the swap units and XRP drops.
const UnitsPerDrop = 100

// RippleEpoch is 2000-01-01T00:00:00Z; ledger times count seconds from it.
const RippleEpoch = 946684800

// Transaction types and results used here.
const (
	XRPPayment      = 0
	XRPEscrowCreate = 1
	XRPEscrowFinish = 2
	XRPEscrowCancel = 4
)

// XRPTx is an XRP Ledger transaction of the kinds the wallet makes.
type XRPTx struct {
	Type          uint16
	Flags         uint32
	Sequence      uint32
	DestTag       *uint32
	OfferSequence *uint32
	LastLedger    uint32
	CancelAfter   uint32 // ripple time, 0 = none
	FinishAfter   uint32 // ripple time, 0 = none
	Amount        int64  // drops, 0 = none (Payment and EscrowCreate need it)
	Fee           int64  // drops
	SigningPubKey []byte
	TxnSignature  []byte
	Fulfillment   []byte
	Condition     []byte
	Account       [20]byte
	Owner         *[20]byte
	Destination   *[20]byte
}

func fieldID(w *bytes.Buffer, typ, nth int) {
	switch {
	case typ < 16 && nth < 16:
		w.WriteByte(byte(typ<<4 | nth))
	case typ < 16:
		w.WriteByte(byte(typ << 4))
		w.WriteByte(byte(nth))
	case nth < 16:
		w.WriteByte(byte(nth))
		w.WriteByte(byte(typ))
	default:
		w.WriteByte(0)
		w.WriteByte(byte(typ))
		w.WriteByte(byte(nth))
	}
}

func vl(w *bytes.Buffer, b []byte) {
	n := len(b)
	switch {
	case n <= 192:
		w.WriteByte(byte(n))
	case n <= 12480:
		n -= 193
		w.WriteByte(byte(193 + n>>8))
		w.WriteByte(byte(n))
	default:
		n -= 12481
		w.WriteByte(byte(241 + n>>16))
		w.WriteByte(byte(n >> 8))
		w.WriteByte(byte(n))
	}
	w.Write(b)
}

func xrpAmount(drops int64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], 0x4000000000000000|uint64(drops))
	return b[:]
}

// Serialize is the canonical binary form; signing leaves out TxnSignature.
// Fields are written in canonical order (type code, then field code).
func (t *XRPTx) Serialize(signing bool) []byte {
	var w bytes.Buffer
	u32 := func(nth int, v uint32) {
		fieldID(&w, 2, nth)
		binary.Write(&w, binary.BigEndian, v)
	}
	fieldID(&w, 1, 2) // TransactionType
	binary.Write(&w, binary.BigEndian, t.Type)
	if t.Flags != 0 {
		u32(2, t.Flags)
	}
	if t.Sequence != 0 { // always set on real transactions
		u32(4, t.Sequence)
	}
	if t.DestTag != nil {
		u32(14, *t.DestTag)
	}
	if t.OfferSequence != nil {
		u32(25, *t.OfferSequence)
	}
	if t.LastLedger != 0 {
		u32(27, t.LastLedger)
	}
	if t.CancelAfter != 0 {
		u32(36, t.CancelAfter)
	}
	if t.FinishAfter != 0 {
		u32(37, t.FinishAfter)
	}
	if t.Amount != 0 {
		fieldID(&w, 6, 1)
		w.Write(xrpAmount(t.Amount))
	}
	if t.Fee != 0 {
		fieldID(&w, 6, 8)
		w.Write(xrpAmount(t.Fee))
	}
	if len(t.SigningPubKey) > 0 {
		fieldID(&w, 7, 3)
		vl(&w, t.SigningPubKey)
	}
	if !signing && len(t.TxnSignature) > 0 {
		fieldID(&w, 7, 4)
		vl(&w, t.TxnSignature)
	}
	if len(t.Fulfillment) > 0 {
		fieldID(&w, 7, 16)
		vl(&w, t.Fulfillment)
	}
	if len(t.Condition) > 0 {
		fieldID(&w, 7, 17)
		vl(&w, t.Condition)
	}
	fieldID(&w, 8, 1)
	vl(&w, t.Account[:])
	if t.Owner != nil {
		fieldID(&w, 8, 2)
		vl(&w, t.Owner[:])
	}
	if t.Destination != nil {
		fieldID(&w, 8, 3)
		vl(&w, t.Destination[:])
	}
	return w.Bytes()
}

func sha512Half(prefix uint32, b []byte) [32]byte {
	h := sha512.New()
	binary.Write(h, binary.BigEndian, prefix)
	h.Write(b)
	var out [32]byte
	copy(out[:], h.Sum(nil)[:32])
	return out
}

// SigningHash is what the account's key signs ("STX\0" prefix).
func (t *XRPTx) SigningHash() [32]byte { return sha512Half(0x53545800, t.Serialize(true)) }

// Sign fills SigningPubKey and TxnSignature (DER, low S, as the ledger requires).
func (t *XRPTx) Sign(k Key) {
	t.SigningPubKey = k.PubKey()
	t.Account = k.PKH() // the account ID is HASH160 of the public key
	d := t.SigningHash()
	t.TxnSignature = k.Sign(d)
}

// Blob is the signed transaction to submit.
func (t *XRPTx) Blob() []byte { return t.Serialize(false) }

// ID is the transaction hash ("TXN\0" prefix), upper-case hex as the ledger shows it.
func (t *XRPTx) ID() string {
	h := sha512Half(0x54584E00, t.Blob())
	return strings.ToUpper(hex.EncodeToString(h[:]))
}

// VerifySignature checks TxnSignature against SigningPubKey and that the key
// belongs to Account.
func (t *XRPTx) VerifySignature() error {
	if len(t.SigningPubKey) != 33 {
		return errors.New("bad signing key")
	}
	if Hash160(t.SigningPubKey) != t.Account {
		return errors.New("the signing key is not the account's")
	}
	if !lowS(t.TxnSignature) || !verifySig(t.SigningPubKey, t.TxnSignature, t.SigningHash()) {
		return errors.New("bad signature")
	}
	return nil
}

// ParseXRPTx decodes the transactions Serialize makes (the fake ledger in
// the tests uses it). Unknown fields are refused.
func ParseXRPTx(b []byte) (*XRPTx, error) {
	t := &XRPTx{}
	r := bytes.NewReader(b)
	readVL := func() ([]byte, error) {
		c, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		n := int(c)
		if n > 192 {
			return nil, errors.New("long fields are not used here")
		}
		out := make([]byte, n)
		_, err = io.ReadFull(r, out)
		return out, err
	}
	last := -1
	for r.Len() > 0 {
		h, _ := r.ReadByte()
		typ, nth := int(h>>4), int(h&15)
		if typ == 0 {
			x, _ := r.ReadByte()
			typ = int(x)
		}
		if nth == 0 {
			x, _ := r.ReadByte()
			nth = int(x)
		}
		if k := typ<<8 | nth; k <= last {
			return nil, errors.New("fields out of canonical order")
		} else {
			last = k
		}
		switch typ {
		case 1:
			if nth != 2 {
				return nil, fmt.Errorf("unknown field %d/%d", typ, nth)
			}
			binary.Read(r, binary.BigEndian, &t.Type)
		case 2:
			var v uint32
			if err := binary.Read(r, binary.BigEndian, &v); err != nil {
				return nil, err
			}
			switch nth {
			case 2:
				t.Flags = v
			case 4:
				t.Sequence = v
			case 14:
				t.DestTag = &v
			case 25:
				t.OfferSequence = &v
			case 27:
				t.LastLedger = v
			case 36:
				t.CancelAfter = v
			case 37:
				t.FinishAfter = v
			default:
				return nil, fmt.Errorf("unknown field %d/%d", typ, nth)
			}
		case 6:
			var v uint64
			if err := binary.Read(r, binary.BigEndian, &v); err != nil {
				return nil, err
			}
			if v&0xC000000000000000 != 0x4000000000000000 {
				return nil, errors.New("only positive XRP amounts are used here")
			}
			d := int64(v &^ 0x4000000000000000)
			switch nth {
			case 1:
				t.Amount = d
			case 8:
				t.Fee = d
			default:
				return nil, fmt.Errorf("unknown field %d/%d", typ, nth)
			}
		case 7, 8:
			v, err := readVL()
			if err != nil {
				return nil, err
			}
			if typ == 7 {
				switch nth {
				case 3:
					t.SigningPubKey = v
				case 4:
					t.TxnSignature = v
				case 16:
					t.Fulfillment = v
				case 17:
					t.Condition = v
				default:
					return nil, fmt.Errorf("unknown field %d/%d", typ, nth)
				}
			} else {
				if len(v) != 20 {
					return nil, errors.New("bad account field")
				}
				var a [20]byte
				copy(a[:], v)
				switch nth {
				case 1:
					t.Account = a
				case 2:
					t.Owner = &a
				case 3:
					t.Destination = &a
				default:
					return nil, fmt.Errorf("unknown field %d/%d", typ, nth)
				}
			}
		default:
			return nil, fmt.Errorf("unknown field type %d", typ)
		}
	}
	return t, nil
}

// PreimageCondition is the PREIMAGE-SHA-256 condition for a 32-byte secret
// with this SHA-256 hash (the same hash the VYRN hash lock uses).
func PreimageCondition(hash [32]byte) []byte {
	return append(append([]byte{0xA0, 0x25, 0x80, 0x20}, hash[:]...), 0x81, 0x01, 0x20)
}

// PreimageFulfillment is the fulfillment that reveals the secret.
func PreimageFulfillment(secret [32]byte) []byte {
	return append([]byte{0xA0, 0x22, 0x80, 0x20}, secret[:]...)
}

// SecretFromFulfillment reads the secret from a fulfillment and checks it
// against hash.
func SecretFromFulfillment(f []byte, hash [32]byte) ([32]byte, bool) {
	var s [32]byte
	if len(f) != 36 || !bytes.Equal(f[:4], []byte{0xA0, 0x22, 0x80, 0x20}) {
		return s, false
	}
	copy(s[:], f[4:])
	return s, sha256.Sum256(s[:]) == hash
}

// Fee ceilings (drops). The network fee rises with load; these keep a claim
// from ever costing more than a small, known amount. A transaction priced
// below the current open-ledger fee waits in the queue or is retried, and
// the swap deadlines leave hours for that.
const (
	MaxXRPFee       = 50_000    // 0.05 XRP for an ordinary transaction
	MaxXRPFinishFee = 1_000_000 // 1 XRP for an EscrowFinish
)

// EscrowFinishFee is the cost of an EscrowFinish with a 36-byte
// fulfillment: base × (33 + ceil(36/16)) (xrpl.org, EscrowFinish cost),
// at most MaxXRPFinishFee.
func EscrowFinishFee(base int64) int64 {
	f := base * (33 + (36+15)/16)
	if f > MaxXRPFinishFee {
		f = MaxXRPFinishFee
	}
	return f
}

// ---- client for public XRP Ledger servers (JSON-RPC) ------------------------

// XRPL talks to public XRP Ledger servers over HTTPS JSON-RPC, trying the
// next server when one fails.
type XRPL struct {
	Servers []string
	HTTP    *http.Client
	mu      sync.Mutex
	next    int
}

// XRPLError is an error the server reports for a request (e.g. actNotFound).
type XRPLError struct{ Code, Msg string }

func (e *XRPLError) Error() string {
	if e.Msg != "" {
		return "XRP Ledger: " + e.Msg + " (" + e.Code + ")"
	}
	return "XRP Ledger: " + e.Code
}

func (x *XRPL) Name() string { return "XRP Ledger servers" }

func (x *XRPL) call(method string, params map[string]any, out any) error {
	if len(x.Servers) == 0 {
		return errors.New("no XRP Ledger servers set")
	}
	hc := x.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	body, _ := json.Marshal(map[string]any{"method": method, "params": []any{params}})
	var last error
	for try := 0; try < len(x.Servers) && try < 3; try++ {
		x.mu.Lock()
		srv := x.Servers[x.next%len(x.Servers)]
		x.mu.Unlock()
		err := func() error {
			req, _ := http.NewRequest("POST", srv, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "vyrion-wallet")
			resp, err := hc.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode == 429 || resp.StatusCode == 503 {
				return ErrRateLimited
			}
			if resp.StatusCode != 200 {
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, trimMsg(b))
			}
			var env struct {
				Result json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(b, &env); err != nil {
				return fmt.Errorf("bad reply: %v", err)
			}
			var st struct {
				Status string `json:"status"`
				Error  string `json:"error"`
				Msg    string `json:"error_message"`
			}
			_ = json.Unmarshal(env.Result, &st)
			if st.Status == "error" || st.Error != "" {
				return &XRPLError{st.Error, st.Msg}
			}
			return json.Unmarshal(env.Result, out)
		}()
		var xe *XRPLError
		if err == nil || errors.As(err, &xe) {
			return err
		}
		last = fmt.Errorf("%s: %v", srv, err)
		x.mu.Lock()
		x.next++
		x.mu.Unlock()
	}
	return last
}

// IsXRPLCode reports an XRPLError with this code.
func IsXRPLCode(err error, code string) bool {
	var xe *XRPLError
	return errors.As(err, &xe) && xe.Code == code
}

func dropsOf(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }

// XRPAccount is an account's validated state.
type XRPAccount struct {
	Exists     bool
	Balance    int64 // drops
	Sequence   uint32
	OwnerCount int64
}

func (x *XRPL) Account(addr string) (XRPAccount, error) {
	var r struct {
		AccountData struct {
			Balance    string `json:"Balance"`
			Sequence   uint32 `json:"Sequence"`
			OwnerCount int64  `json:"OwnerCount"`
		} `json:"account_data"`
	}
	err := x.call("account_info", map[string]any{"account": addr, "ledger_index": "validated"}, &r)
	if IsXRPLCode(err, "actNotFound") {
		return XRPAccount{}, nil
	}
	if err != nil {
		return XRPAccount{}, err
	}
	b, err := dropsOf(r.AccountData.Balance)
	if err != nil {
		return XRPAccount{}, errors.New("bad balance from the server")
	}
	return XRPAccount{true, b, r.AccountData.Sequence, r.AccountData.OwnerCount}, nil
}

// XRPLedgerState is the latest validated ledger: its index and close time,
// the reserves and the current fee (drops).
type XRPLedgerState struct {
	Index       uint32
	CloseTime   int64 // unix
	ReserveBase int64
	ReserveInc  int64
	Fee         int64 // what a normal transaction should pay now
}

func (x *XRPL) State() (XRPLedgerState, error) {
	var si struct {
		Info struct {
			Validated struct {
				Seq        uint32  `json:"seq"`
				BaseFeeXRP float64 `json:"base_fee_xrp"`
				ReserveB   float64 `json:"reserve_base_xrp"`
				ReserveI   float64 `json:"reserve_inc_xrp"`
			} `json:"validated_ledger"`
			LoadFactor float64 `json:"load_factor"`
		} `json:"info"`
	}
	if err := x.call("server_info", map[string]any{}, &si); err != nil {
		return XRPLedgerState{}, err
	}
	var lg struct {
		Ledger struct {
			CloseTime int64 `json:"close_time"`
		} `json:"ledger"`
		LedgerIndex uint32 `json:"ledger_index"`
	}
	if err := x.call("ledger", map[string]any{"ledger_index": "validated"}, &lg); err != nil {
		return XRPLedgerState{}, err
	}
	v := si.Info.Validated
	if v.Seq == 0 || v.ReserveB <= 0 {
		return XRPLedgerState{}, errors.New("bad ledger state from the server")
	}
	lf := si.Info.LoadFactor
	if lf < 1 {
		lf = 1
	}
	base := int64(v.BaseFeeXRP*1e6 + 0.5)
	if base < 10 {
		base = 10
	}
	fee := int64(float64(base)*lf*1.2 + 0.999)
	if fee > MaxXRPFee {
		fee = MaxXRPFee
	}
	idx := lg.LedgerIndex
	if idx == 0 {
		idx = v.Seq
	}
	return XRPLedgerState{Index: idx, CloseTime: lg.Ledger.CloseTime + RippleEpoch,
		ReserveBase: int64(v.ReserveB*1e6 + 0.5), ReserveInc: int64(v.ReserveI*1e6 + 0.5), Fee: fee}, nil
}

// Submit sends a signed blob and returns the preliminary engine result.
func (x *XRPL) Submit(blob []byte) (string, error) {
	var r struct {
		EngineResult string `json:"engine_result"`
		Message      string `json:"engine_result_message"`
	}
	if err := x.call("submit", map[string]any{"tx_blob": strings.ToUpper(hex.EncodeToString(blob))}, &r); err != nil {
		return "", err
	}
	return r.EngineResult, nil
}

// XRPTxStatus is what the ledger knows of a transaction.
type XRPTxStatus struct {
	Found     bool
	Validated bool
	Result    string // e.g. tesSUCCESS, tecNO_PERMISSION
	Sequence  uint32
	Type      string
	Owner     string
	OfferSeq  uint32
	Fulfill   string
	Ledger    uint32 // ledger it was validated in
}

func (x *XRPL) Tx(hash string) (XRPTxStatus, error) {
	var r struct {
		Validated       bool   `json:"validated"`
		Sequence        uint32 `json:"Sequence"`
		TransactionType string `json:"TransactionType"`
		Owner           string `json:"Owner"`
		OfferSequence   uint32 `json:"OfferSequence"`
		Fulfillment     string `json:"Fulfillment"`
		LedgerIndex     uint32 `json:"ledger_index"`
		Meta            struct {
			Result string `json:"TransactionResult"`
		} `json:"meta"`
	}
	err := x.call("tx", map[string]any{"transaction": hash}, &r)
	if IsXRPLCode(err, "txnNotFound") {
		return XRPTxStatus{}, nil
	}
	if err != nil {
		return XRPTxStatus{}, err
	}
	return XRPTxStatus{true, r.Validated, r.Meta.Result, r.Sequence, r.TransactionType, r.Owner, r.OfferSequence, r.Fulfillment, r.LedgerIndex}, nil
}

// XRPEscrow is an escrow the ledger holds.
type XRPEscrow struct {
	Account, Destination string
	Amount               int64 // drops
	Condition            string
	CancelAfter          uint32
	FinishAfter          uint32
	PreviousTxnID        string
	DestTag              *uint32
}

// Escrows lists the escrows owned by (or naming) addr in the validated
// ledger, following the server's pages (marker) to the end.
func (x *XRPL) Escrows(addr string) ([]XRPEscrow, error) {
	var out []XRPEscrow
	var marker any
	for page := 0; page < 200; page++ {
		var r struct {
			Objects []struct {
				Account       string  `json:"Account"`
				Destination   string  `json:"Destination"`
				Amount        any     `json:"Amount"`
				Condition     string  `json:"Condition"`
				CancelAfter   uint32  `json:"CancelAfter"`
				FinishAfter   uint32  `json:"FinishAfter"`
				PreviousTxnID string  `json:"PreviousTxnID"`
				DestTag       *uint32 `json:"DestinationTag"`
			} `json:"account_objects"`
			Marker any `json:"marker"`
		}
		q := map[string]any{"account": addr, "type": "escrow", "ledger_index": "validated", "limit": 400}
		if marker != nil {
			q["marker"] = marker
		}
		err := x.call("account_objects", q, &r)
		if IsXRPLCode(err, "actNotFound") {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, o := range r.Objects {
			s, ok := o.Amount.(string) // XRP amounts are strings of drops; tokens are objects
			if !ok {
				continue
			}
			d, err := dropsOf(s)
			if err != nil {
				continue
			}
			out = append(out, XRPEscrow{o.Account, o.Destination, d, strings.ToUpper(o.Condition), o.CancelAfter, o.FinishAfter, o.PreviousTxnID, o.DestTag})
		}
		if r.Marker == nil {
			return out, nil
		}
		marker = r.Marker
	}
	return nil, errors.New("too many escrow pages from the server")
}

// AccountTxPage is one page of an account's validated transactions.
type AccountTxPage struct {
	Txs    []XRPTxStatus
	IDs    []string
	Marker any // nil on the last page
}

// AccountTxsFrom returns addr's validated transactions from ledger minLedger
// onward, oldest first, one page at a time (pass the previous page's
// Marker to continue).
func (x *XRPL) AccountTxsFrom(addr string, minLedger uint32, marker any) (AccountTxPage, error) {
	var r struct {
		Transactions []struct {
			Tx struct {
				Hash            string `json:"hash"`
				TransactionType string `json:"TransactionType"`
				Owner           string `json:"Owner"`
				OfferSequence   uint32 `json:"OfferSequence"`
				Fulfillment     string `json:"Fulfillment"`
				Sequence        uint32 `json:"Sequence"`
				LedgerIndex     uint32 `json:"ledger_index"`
			} `json:"tx"`
			Meta struct {
				Result string `json:"TransactionResult"`
			} `json:"meta"`
			Validated bool `json:"validated"`
		} `json:"transactions"`
		Marker any `json:"marker"`
	}
	min := int64(minLedger)
	if minLedger == 0 {
		min = -1
	}
	q := map[string]any{"account": addr, "ledger_index_min": min, "ledger_index_max": -1, "limit": 200, "forward": true}
	if marker != nil {
		q["marker"] = marker
	}
	err := x.call("account_tx", q, &r)
	if IsXRPLCode(err, "actNotFound") {
		return AccountTxPage{}, nil
	}
	if err != nil {
		return AccountTxPage{}, err
	}
	var p AccountTxPage
	for _, t := range r.Transactions {
		p.Txs = append(p.Txs, XRPTxStatus{true, t.Validated, t.Meta.Result, t.Tx.Sequence, t.Tx.TransactionType, t.Tx.Owner, t.Tx.OfferSequence, t.Tx.Fulfillment, t.Tx.LedgerIndex})
		p.IDs = append(p.IDs, t.Tx.Hash)
	}
	p.Marker = r.Marker
	return p, nil
}

// XRPAddress turns an account ID into an r... address.
func XRPAddress(id [20]byte) string { return XRP.Main.PKHAddress(id) }
