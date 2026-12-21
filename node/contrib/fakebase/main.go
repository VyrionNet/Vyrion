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
	"fmt"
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
	devnobatch := flag.Bool("devnobatch", false, "the dev smart wallet cannot batch calls (EIP-5792 unsupported)")
	devsmart := flag.Bool("devsmart", false, "the dev wallet is a smart wallet owned by devkey (ERC-1271/6492 signatures, EIP-5792 calls)")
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
		account := k.EVMAddress()
		if *devsmart {
			account = c.SmartWalletAddr(k.EVMAddress())
			c.Fund(k.EVMAddress(), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil), nil) // the owner pays the gas
			log.Printf("dev smart wallet %s (owner %s)", account, k.EVMAddress())
		} else {
			log.Printf("dev wallet %s", k.EVMAddress())
		}
		calls := map[string]bool{}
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
		var sendFor func(toS, dataS, valueS string) (string, error)
		var ownerSend func(to altcoin.EVMAddress, val *big.Int, data []byte) (string, error)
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
			switch req.Method {
			case "eth_accounts", "eth_requestAccounts":
				reply([]string{account.String()}, nil)
			case "personal_sign":
				var msgHex string
				json.Unmarshal(req.Params[0], &msgHex)
				msg, err := hex.DecodeString(strings.TrimPrefix(msgHex, "0x"))
				if err != nil {
					reply(nil, err)
					return
				}
				log.Printf("dev wallet signs: %q", msg)
				if *devsmart {
					reply("0x"+hex.EncodeToString(c.SmartWalletSign(k, altcoin.EIP191Hash(msg))), nil)
					return
				}
				reply("0x"+hex.EncodeToString(k.SignEIP191(msg)), nil)
			case "wallet_getCapabilities":
				if !*devsmart || *devnobatch {
					reply(map[string]any{}, nil)
					return
				}
				reply(map[string]any{fmt.Sprintf("0x%x", *chainID): map[string]any{"atomic": map[string]string{"status": "supported"}}}, nil)
			case "wallet_getCallsStatus":
				var id string
				json.Unmarshal(req.Params[0], &id)
				if !calls[id] {
					reply(nil, &rpcError{"unknown bundle"})
					return
				}
				reply(map[string]any{"version": "2.0.0", "id": id, "status": 200, "atomic": true}, nil)
			case "wallet_sendCalls":
				if !*devsmart {
					reply(nil, &rpcError{"wallet_sendCalls not supported"})
					return
				}
				var b struct {
					Calls []struct{ To, Data, Value string }
				}
				json.Unmarshal(req.Params[0], &b)
				for _, cl := range b.Calls {
					if _, err := sendFor(cl.To, cl.Data, cl.Value); err != nil {
						reply(nil, err)
						return
					}
				}
				id := fmt.Sprintf("0x%064x", time.Now().UnixNano())
				calls[id] = true
				reply(map[string]string{"id": id}, nil)
			case "eth_sendTransaction":
				var tx struct{ To, Data, Value, Gas string }
				json.Unmarshal(req.Params[0], &tx)
				h, err := sendFor(tx.To, tx.Data, tx.Value)
				if err == nil && *devsmart {
					h = fmt.Sprintf("0x%064x", time.Now().UnixNano()) // like a user-operation id: not a transaction hash
				}
				reply(h, err)
			default:
				http.Error(w, "not a dev wallet method", 400)
			}
		})
		// sendFor sends a call as the dev wallet: directly, or (smart wallet)
		// through its owner calling execute, deploying the wallet first.
		sendFor = func(toS, dataS, valueS string) (string, error) {
			to, err := altcoin.ParseEVMAddress(toS)
			if err != nil {
				return "", err
			}
			data, _ := hex.DecodeString(strings.TrimPrefix(dataS, "0x"))
			val := new(big.Int)
			if valueS != "" {
				val.SetString(strings.TrimPrefix(valueS, "0x"), 16)
			}
			if *devsmart {
				if !c.SmartWalletDeployed(account) {
					if _, err := ownerSend(c.SmartWallets(), new(big.Int), altcoin.ABICall("createAccount(address)", k.EVMAddress())); err != nil {
						return "", err
					}
					for i := 0; i < 50 && !c.SmartWalletDeployed(account); i++ {
						time.Sleep(100 * time.Millisecond)
					}
				}
				sel := altcoin.Selector("execute(address,uint256,bytes)")
				ex := append(sel[:], altcoin.ABIEncode(to, val, big.NewInt(96), big.NewInt(int64(len(data))))...)
				ex = append(ex, data...)
				ex = append(ex, make([]byte, (32-len(data)%32)%32)...)
				h, err := ownerSend(account, new(big.Int), ex)
				if err == nil {
					for i := 0; i < 50; i++ { // like a bundler: back once included
						if r := c.Receipt(h); r != nil {
							break
						}
						time.Sleep(100 * time.Millisecond)
					}
				}
				return h, err
			}
			return ownerSend(to, val, data)
		}
		ownerSend = func(to altcoin.EVMAddress, val *big.Int, data []byte) (string, error) {
			nr, err := chainCall("eth_getTransactionCount", k.EVMAddress().String(), "pending")
			if err != nil {
				return "", err
			}
			var ns string
			json.Unmarshal(nr, &ns)
			n, _ := new(big.Int).SetString(strings.TrimPrefix(ns, "0x"), 16)
			// estimate like a wallet would (a reverting call is refused here, as wallets warn)
			call := map[string]string{"from": k.EVMAddress().String(), "to": to.String(), "data": "0x" + hex.EncodeToString(data), "value": "0x" + val.Text(16)}
			gr, err := chainCall("eth_estimateGas", call)
			if err != nil {
				return "", err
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
			return h, err
		}
	}
	log.Printf("fake Base (chain %d) on %s, a block every %s: swap contract %s, USDC %s", *chainID, *listen, *every, c.HTLC, c.USDC)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

type rpcError struct{ msg string }

func (e *rpcError) Error() string { return e.msg }
