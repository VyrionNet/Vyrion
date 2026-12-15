package altcoin

import "strings"

// Chain is one UTXO coin the wallet can swap VYRN against. Values come from
// each coin's own node source (chainparams.cpp and policy/policy.h):
//
//	Dogecoin 1.14: P2PKH 30, P2SH 22 (test 113/196); recommended fee
//	  0.01 DOGE/kB, but 1.14.2-1.14.4 nodes reject outputs under 1 DOGE.
//	Litecoin 0.21: P2PKH 48, P2SH 50 and legacy 5 (test 111/58/196),
//	  bech32 "ltc"; min relay fee 1,000 sat/kB, dust relay fee 30,000 sat/kB
//	  (dust ≈ 5,460 sat for P2PKH); BIP65 at 918,684, CSV/BIP113 active.
//	Dash 22: P2PKH 76, P2SH 16 (test 140/19); min relay fee 1,000 duffs/kB,
//	  dust relay fee 3,000 (dust 546 duffs); BIP65 at 619,382, CSV active.
//
// All three judge time locks against median time past when relaying, which
// the refund grace period allows for. Fee rates are set well above the
// minimums so swap transactions confirm promptly.
type Chain struct {
	Ticker     string // DOGE
	Name       string // Dogecoin
	Main, Test *Net
	KeyTag     string // HMAC tag for the wallet-seed key (never change)
	FeePerKB   int64  // base units per 1000 bytes
	MinOutput  int64  // smallest output the wallet makes (also smallest change)
	MinSwap    int64
	MaxSwap    int64
	FeeReserve int64  // kept on top of a swap's amount for network fees
	ConfSteps  []Step // confirmations to wait for, by lock size
	CypherPath string // BlockCypher chain path, e.g. "doge/main"
	SegWit     bool   // the chain has SegWit transactions (parse them)
	TxExplorer string // a public explorer URL for a txid (prefix)
}

// Step: up to Upto base units, wait N confirmations (the last step is "more").
type Step struct {
	Upto int64
	N    int
}

// Confirmations to wait for on a lock of this size.
func (c *Chain) Confirmations(amount int64) int {
	for _, s := range c.ConfSteps {
		if s.Upto == 0 || amount <= s.Upto {
			return s.N
		}
	}
	return c.ConfSteps[len(c.ConfSteps)-1].N
}

// Net returns the chain's network: "main" for Vyrion mainnet, "test" otherwise.
func (c *Chain) Net(vyrionNet string) *Net {
	if vyrionNet == "main" {
		return c.Main
	}
	return c.Test
}

// Coin is 1 whole coin in base units (all three use 8 decimals).
const Coin = 100_000_000

var (
	DOGE = &Chain{
		Ticker: "DOGE", Name: "Dogecoin", KeyTag: "vyrion dogecoin key v1",
		FeePerKB: 1 * Coin, MinOutput: 1 * Coin,
		MinSwap: 10 * Coin, MaxSwap: 1_000_000 * Coin, FeeReserve: 1 * Coin,
		ConfSteps:  []Step{{10_000 * Coin, 10}, {100_000 * Coin, 30}, {0, 60}},
		CypherPath: "doge/main", TxExplorer: "https://live.blockcypher.com/doge/tx/",
	}
	LTC = &Chain{
		Ticker: "LTC", Name: "Litecoin", KeyTag: "vyrion litecoin key v1",
		FeePerKB: 30_000, MinOutput: 100_000, // 0.0003 LTC/kB (30 sat/byte), 0.001 LTC
		MinSwap: Coin / 50, MaxSwap: 10_000 * Coin, FeeReserve: Coin / 1000,
		ConfSteps:  []Step{{50 * Coin, 6}, {500 * Coin, 12}, {0, 24}},
		CypherPath: "ltc/main", SegWit: true, TxExplorer: "https://live.blockcypher.com/ltc/tx/",
	}
	DASH = &Chain{
		Ticker: "DASH", Name: "Dash", KeyTag: "vyrion dash key v1",
		FeePerKB: 10_000, MinOutput: 10_000, // 0.0001 DASH/kB (10 duffs/byte), 0.0001 DASH
		MinSwap: Coin / 20, MaxSwap: 50_000 * Coin, FeeReserve: Coin / 1000,
		ConfSteps:  []Step{{200 * Coin, 6}, {2_000 * Coin, 12}, {0, 24}},
		CypherPath: "dash/main", TxExplorer: "https://live.blockcypher.com/dash/tx/",
	}
	// Chains in the order the wallet shows them.
	Chains = []*Chain{DOGE, LTC, DASH}
)

func init() {
	DOGE.Main = &Net{Name: "main", PubKey: 30, Script: 22, Starts: "D, A or 9"}
	DOGE.Test = &Net{Name: "test", PubKey: 113, Script: 196, Starts: "n or 2"}
	LTC.Main = &Net{Name: "main", PubKey: 48, Script: 50, ScriptAlt: 5, HRP: "ltc", Starts: "L, M, 3 or ltc1"}
	LTC.Test = &Net{Name: "test", PubKey: 111, Script: 58, ScriptAlt: 196, HRP: "tltc", Starts: "m, n, Q, 2 or tltc1"}
	DASH.Main = &Net{Name: "main", PubKey: 76, Script: 16, Starts: "X or 7"}
	DASH.Test = &Net{Name: "test", PubKey: 140, Script: 19, Starts: "y or 8"}
	for _, c := range Chains {
		c.Main.Chain, c.Test.Chain = c, c
	}
	// Mainnet/Testnet keep their 0.22.1 meaning: Dogecoin.
	Mainnet, Testnet = DOGE.Main, DOGE.Test
}

// ChainByTicker finds a chain by its ticker or name (any case); "" is DOGE,
// which is what swap codes and records from 0.22.1 mean.
func ChainByTicker(t string) *Chain {
	t = strings.ToUpper(strings.TrimSpace(t))
	if t == "" {
		return DOGE
	}
	for _, c := range Chains {
		if c.Ticker == t || strings.ToUpper(c.Name) == t {
			return c
		}
	}
	return nil
}
