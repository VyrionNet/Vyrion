// Command fakebase is a simulated Base network for the swap end-to-end
// tests: the real VyrionHTLC bytecode and a USDC-like token run on the
// built-in EVM (internal/altcoin/basetest), with a block every -every.
//
//	POST /            JSON-RPC (what the wallets use)
//	GET  /faucet?addr=&eth=&usdc=   fund an address
//	GET  /info        chain id and contract addresses
//
// For browser tests it also acts as a dev wallet for one key (-devkey, hex):
// eth_accounts, personal_sign and eth_sendTransaction on POST /dev, so a
// mock EIP-1193 provider in the page can forward wallet calls here.
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/altcoin/basetest"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:47130", "address")
	every := flag.Duration("every", 2*time.Second, "block interval")
	chainID := flag.Uint64("chainid", 84532, "chain id")
	devkey := flag.String("devkey", "", "hex private key of the dev wallet served on /dev (tests)")
	flag.Parse()
	c := basetest.New(*chainID)
	c.AutoMine = false
	c.Log = true
	go func() {
		for range time.Tick(*every) {
			c.Mine()
		}
	}()
	chain := c.Handler()
	mux := http.NewServeMux()
	mux.Handle("/", chain)
	if *devkey != "" {
		kb, err := hex.DecodeString(strings.TrimPrefix(*devkey, "0x"))
		if err != nil || len(kb) != 32 {
			log.Fatal("devkey: 32 bytes hex")
		}
		k := altcoin.KeyFromBytes(kb)
		log.Printf("dev wallet %s", k.EVMAddress())
		mux.HandleFunc("POST /dev", func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			var req struct {
				ID     json.RawMessage   `json:"id"`
				Method string            `json:"method"`
				Params []json.RawMessage `json:"params"`
			}
			if json.Unmarshal(body, &req) != nil {
				http.Error(w, "bad request", 400)
				return
			}
			reply := func(res any, err error) {
				out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
				if err != nil {
					out["error"] = map[string]any{"code": -32000, "message": err.Error()}
				} else {
					out["result"] = res
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(out)
			}
			// forward a chain call and decode its result
			chainCall := func(method string, params ...any) (json.RawMessage, error) {
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
				rec := httptest.NewRecorder()
				chain.ServeHTTP(rec, httptest.NewRequest("POST", "/", bytes.NewReader(b)))
				var res struct {
					Result json.RawMessage
					Error  *struct{ Message string }
				}
				json.Unmarshal(rec.Body.Bytes(), &res)
				if res.Error != nil {
					return nil, &rpcError{res.Error.Message}
				}
				return res.Result, nil
			}
			switch req.Method {
			case "eth_accounts", "eth_requestAccounts":
				reply([]string{k.EVMAddress().String()}, nil)
			case "personal_sign":
				var msgHex string
				json.Unmarshal(req.Params[0], &msgHex)
				msg, err := hex.DecodeString(strings.TrimPrefix(msgHex, "0x"))
				if err != nil {
					reply(nil, err)
					return
				}
				log.Printf("dev wallet signs: %q", msg)
				reply("0x"+hex.EncodeToString(k.SignEIP191(msg)), nil)
			case "eth_sendTransaction":
				var tx struct{ To, Data, Value, Gas string }
				json.Unmarshal(req.Params[0], &tx)
				to, err := altcoin.ParseEVMAddress(tx.To)
				if err != nil {
					reply(nil, err)
					return
				}
				data, _ := hex.DecodeString(strings.TrimPrefix(tx.Data, "0x"))
				val := new(big.Int)
				if tx.Value != "" {
					val.SetString(strings.TrimPrefix(tx.Value, "0x"), 16)
				}
				nr, err := chainCall("eth_getTransactionCount", k.EVMAddress().String(), "pending")
				if err != nil {
					reply(nil, err)
					return
				}
				var ns string
				json.Unmarshal(nr, &ns)
				n, _ := new(big.Int).SetString(strings.TrimPrefix(ns, "0x"), 16)
				// estimate like a wallet would (a reverting call is refused here, as wallets warn)
				call := map[string]string{"from": k.EVMAddress().String(), "to": to.String(), "data": tx.Data, "value": "0x" + val.Text(16)}
				gr, err := chainCall("eth_estimateGas", call)
				if err != nil {
					reply(nil, err)
					return
				}
				var gs string
				json.Unmarshal(gr, &gs)
				g, _ := new(big.Int).SetString(strings.TrimPrefix(gs, "0x"), 16)
				t := &altcoin.EVMTx{ChainID: *chainID, Nonce: n.Uint64(), TipCap: big.NewInt(1_000_000), FeeCap: big.NewInt(1_000_000_000),
					Gas: g.Uint64() * 13 / 10, To: to, Value: val, Data: data}
				t.Sign(k)
				hr, err := chainCall("eth_sendRawTransaction", "0x"+hex.EncodeToString(t.Raw()))
				var h string
				json.Unmarshal(hr, &h)
				reply(h, err)
			default:
				http.Error(w, "not a dev wallet method", 400)
			}
		})
	}
	log.Printf("fake Base (chain %d) on %s, a block every %s: swap contract %s, USDC %s", *chainID, *listen, *every, c.HTLC, c.USDC)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

type rpcError struct{ msg string }

func (e *rpcError) Error() string { return e.msg }
