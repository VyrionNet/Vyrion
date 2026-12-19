package altcoin

import (
	"fmt"
	"strings"
)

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
//	Bitcoin Cash Node 29: CashAddr "bitcoincash" (test "bchtest"), legacy
//	  P2PKH 0, P2SH 5 (test 111/196); min relay fee 1,000 sat/kB, dust relay
//	  fee 1,000; SIGHASH_FORKID mandatory (BIP143-style hash with the amount);
//	  BIP65 at 388,381, CSV at 419,328; 10-minute blocks.
//	XRP Ledger: accounts (r..., HASH160 of the key, Ripple base58), native
//	  escrows with PREIMAGE-SHA-256 conditions and CancelAfter; validated
//	  ledgers are final (about 4 s); reserves (1 XRP + 0.2 XRP per object
//	  as of 2024) are read from the ledger, not fixed here.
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
	FeeReserve int64    // kept on top of a swap's amount for network fees
	ConfSteps  []Step   // confirmations to wait for, by lock size
	CypherPath string   // BlockCypher chain path, e.g. "doge/main"
	SegWit     bool     // the chain has SegWit transactions (parse them)
	ForkID     bool     // signatures use SIGHASH_FORKID (Bitcoin Cash)
	Electrum   []string // default public Electrum servers ("host:port", TLS) when there is no BlockCypher
	Ledger     bool     // an account ledger with escrows (XRP), not UTXOs
	Decimals   int      // decimals the coin has (8, or 6 for XRP); amounts stay in 8-decimal units
	RPC        []string // default public JSON-RPC servers (XRP)
	TxExplorer string   // a public explorer URL for a txid (prefix)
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

// CheckAmount refuses amounts finer than the coin allows (XRP: 6 decimals).
func (c *Chain) CheckAmount(units int64) error {
	if c.Decimals > 0 && c.Decimals < 8 {
		step := int64(1)
		for i := c.Decimals; i < 8; i++ {
			step *= 10
		}
		if units%step != 0 {
			return fmt.Errorf("%s has %d decimals at most", c.Ticker, c.Decimals)
		}
	}
	return nil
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
	BCH = &Chain{
		Ticker: "BCH", Name: "Bitcoin Cash", KeyTag: "vyrion bitcoin cash key v1",
		FeePerKB: 2_000, MinOutput: 1_000, // 2 sat/byte, 0.00001 BCH
		MinSwap: Coin / 100, MaxSwap: 5_000 * Coin, FeeReserve: Coin / 10_000,
		// 10-minute blocks: the largest step still confirms well inside the
		// 6 hours the taker has to lock
		ConfSteps: []Step{{10 * Coin, 6}, {100 * Coin, 10}, {0, 15}},
		ForkID:    true, TxExplorer: "https://blockchair.com/bitcoin-cash/transaction/",
		// Electron Cash's public servers (electroncash/servers.json) on
		// ordinary domain names; certificates must be valid.
		Electrum: []string{"bch.imaginary.cash:50002", "electrum.imaginary.cash:50002", "electroncash.dk:50002",
			"bch2.electroncash.dk:50002", "bch.loping.net:50002", "cashnode.bch.ninja:50002",
			"electrum.bitcoinverde.org:50002", "fulcrum.criptolayer.net:50002", "bch.crypto.mldlabs.com:50002",
			"node.minisatoshi.cash:50002", "blackie.c3-soft.com:50002", "electron.jochen-hoenicke.de:51002"},
	}
	XRP = &Chain{
		Ticker: "XRP", Name: "XRP", KeyTag: "vyrion xrp key v1", Ledger: true, Decimals: 6,
		// units: 8 decimals (1 XRP = 100,000,000 units = 1,000,000 drops)
		MinSwap: 10 * Coin, MaxSwap: 1_000_000 * Coin, MinOutput: Coin / 1_000_000, // 1 drop
		FeeReserve: Coin / 10,      // fees, and the owner reserve each open escrow holds (0.2 XRP, read from the ledger)
		ConfSteps:  []Step{{0, 1}}, // validated ledgers are final
		TxExplorer: "https://livenet.xrpl.org/transactions/",
		RPC:        []string{"https://xrplcluster.com/", "https://s1.ripple.com:51234/", "https://s2.ripple.com:51234/"},
	}
	// Chains in the order the wallet shows them.
	Chains = []*Chain{DOGE, LTC, DASH, BCH, XRP}
)

func init() {
	DOGE.Main = &Net{Name: "main", PubKey: 30, Script: 22, Starts: "D, A or 9"}
	DOGE.Test = &Net{Name: "test", PubKey: 113, Script: 196, Starts: "n or 2"}
	LTC.Main = &Net{Name: "main", PubKey: 48, Script: 50, ScriptAlt: 5, HRP: "ltc", Starts: "L, M, 3 or ltc1"}
	LTC.Test = &Net{Name: "test", PubKey: 111, Script: 58, ScriptAlt: 196, HRP: "tltc", Starts: "m, n, Q, 2 or tltc1"}
	DASH.Main = &Net{Name: "main", PubKey: 76, Script: 16, Starts: "X or 7"}
	DASH.Test = &Net{Name: "test", PubKey: 140, Script: 19, Starts: "y or 8"}
	BCH.Main = &Net{Name: "main", PubKey: 0, Script: 5, CashAddr: "bitcoincash", Starts: "bitcoincash:q (or 1/3 legacy)"}
	BCH.Test = &Net{Name: "test", PubKey: 111, Script: 196, CashAddr: "bchtest", Starts: "bchtest:q (or m/n/2 legacy)"}
	XRP.Main = &Net{Name: "main", PubKey: 0, Alphabet: rippleAlphabet, NoScript: true, Starts: "r"}
	XRP.Test = &Net{Name: "test", PubKey: 0, Alphabet: rippleAlphabet, NoScript: true, Starts: "r"}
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
