// Package blockchain is the Vyrion chain: Bitcoin-style 80-byte headers with
// Scrypt proof of work (minerd/cgminer/ASIC compatible via Stratum), an
// account-based ledger, 60-second blocks with per-block LWMA difficulty, a 21M
// hard cap and zero premine.
package blockchain

import (
	"encoding/hex"
	"fmt"
	"math/big"
)

const (
	Coin = 100_000_000 // base units per VYRN

	MaxSupply = 21_000_000 * Coin

	// Reward split of each block's subsidy, in basis points.
	HashMinerBPS = 5_000 // to the miner who finds the block (plus all fees)
	// Dev share by era: 10% (years 0-4), 2.5% (4-8), 0 afterwards (consensus 6,
	// 0.21.0: era 0 was 5% after the launch period; no block before 129,601
	// is affected). About 1.18M VYRN (~5.6% of max supply) in total.
	// The remainder is the Proof-of-Inference allowance: reserved for verified
	// AI work and validators, minted only when that work is proven (never otherwise).

	// Launch period (first LaunchBlocks blocks, ~90 days on mainnet): the dev
	// share is 10% (as for the rest of era 0) and a further 10% funds exchange
	// liquidity. Both come out of
	// the unminted AI-work reserve, so miners keep their full 50%. Nothing is
	// minted before block 1, and both shares mature like mining rewards.
	LaunchDevBPS = 1_000
	LiquidityBPS = 1_000

	MaxBlockBytes = 1_000_000
	MaxMemoBytes  = 64
	// MinRelayFeeRate is the default policy minimum fee rate, in base units
	// per byte (10 units/byte = 0.0000001 VYRN/byte, about 0.000015 VYRN for a
	// plain transfer). It is not a consensus rule: fees are a market, miners
	// fill blocks by fee rate and each node can raise its own minimum.
	MinRelayFeeRate  = 10
	CoinbaseMaturity = 100 // blocks before a coinbase reward can be spent (as Bitcoin/Litecoin)
)

var devBPSByEra = []uint64{1000, 250}

type Params struct {
	Name        string
	Magic       uint32
	AddrVersion byte
	P2PPort     int
	// Seeds are peers every new node contacts so it joins the real chain
	// without any setup (in addition to addnode=). Disable with seeds=0.
	Seeds []string
	// SpaceReviewBlocks: after an AgentSpace job is delivered, the poster has
	// this many blocks to release or dispute before the agent may claim.
	SpaceReviewBlocks uint64
	RPCPort           int
	StratumPort       int
	TargetSpacing     int64 // seconds per block
	HalvingInterval   uint64
	PowLimitBits      uint32
	LWMAWindow        int
	// LWMANoCapHeight: from this block height on, LWMA counts each block's
	// real solve time (no 6-minute limit), so difficulty falls back within
	// hours, not days, after a burst of rented hashrate leaves. 0 = never.
	LWMANoCapHeight uint64
	MaxFutureSecs   int64
	DevAddress      string // receives the dev share; fixed at genesis
	LiquidityAddr   string // receives the launch liquidity share; fixed at genesis
	// HybridHeight: from this block on, transactions may use quantum-ready
	// (hybrid Ed25519 + SLH-DSA) keys (hybrid.go). 0 = not enabled.
	HybridHeight uint64
	// From HybridHeight, the dev and liquidity shares go to these
	// quantum-ready addresses of the same wallets (empty = unchanged).
	DevAddressHybrid    string
	LiquidityAddrHybrid string
	// PQHeight: quantum stage 2 readiness (pq.go). From this block on, spends
	// from quantum-ready addresses may also carry an SLH-DSA signature, and the
	// quantum switch (signed by all PQSwitchKeys) can make that signature
	// required from a later height. 0 = not enabled.
	PQHeight uint64
	// PQSwitchKeys: Ed25519 public keys (hex) that must all sign the switch.
	PQSwitchKeys []string
	// PQSwitchMinDelay / PQSwitchMaxDelay: the switch's start height must be
	// this many blocks after the block that carries it (at least / at most).
	PQSwitchMinDelay uint64
	PQSwitchMaxDelay uint64
	// LockHeight: hash locks (hashlock.go) are valid from this block (0 = not
	// enabled). A lock must expire between LockMin* and LockMax* after the
	// block that creates it, in blocks and in seconds of median time.
	LockHeight     uint64
	LockMinBlocks  uint64
	LockMaxBlocks  uint64
	LockMinSecs    uint64
	LockMaxSecs    uint64
	LaunchBlocks   uint64 // length of the launch period (blocks 1..LaunchBlocks)
	GenesisTime    int64
	GenesisBits    uint32
	GenesisNonce   uint32
	GenesisMessage string
	EpochBlocks    uint64          // blocks per Proof-of-Inference epoch
	AllowMineRPC   bool            // generatetoaddress (regtest only)
	NoRetarget     bool            // regtest: fixed difficulty (like Bitcoin regtest)
	Checkpoints    map[uint64]Hash // known-good block ids (added at releases)
}

func (p *Params) PowLimit() *big.Int { return CompactToBig(p.PowLimitBits) }

// InitialSubsidy is MaxSupply / (2 * HalvingInterval) so the halving series
// converges just under the cap.
func (p *Params) InitialSubsidy() uint64 { return MaxSupply / (2 * p.HalvingInterval) }

func (p *Params) Subsidy(height uint64) uint64 {
	era := height / p.HalvingInterval
	if era >= 64 {
		return 0
	}
	return p.InitialSubsidy() >> era
}

func (p *Params) inLaunch(height uint64) bool { return height >= 1 && height <= p.LaunchBlocks }

func (p *Params) DevBPS(height uint64) uint64 {
	if p.inLaunch(height) {
		return LaunchDevBPS
	}
	era := height / p.HalvingInterval
	if era < uint64(len(devBPSByEra)) {
		return devBPSByEra[era]
	}
	return 0
}

// LiquidityShare is the launch-period liquidity share of a block (0 after).
func (p *Params) LiquidityShare(height uint64) uint64 {
	if !p.inLaunch(height) {
		return 0
	}
	return p.Subsidy(height) * LiquidityBPS / 10_000
}

// Split of a block subsidy: miner, dev, PoI allowance. The liquidity share
// (LiquidityShare) is the rest: miner + dev + liquidity + poi = subsidy.
func (p *Params) Split(height uint64) (miner, dev, poi uint64) {
	s := p.Subsidy(height)
	miner = s * HashMinerBPS / 10_000
	dev = s * p.DevBPS(height) / 10_000
	poi = s - miner - dev - p.LiquidityShare(height)
	return
}

var (
	// Mainnet: live since 24 Nov 2026 (genesis below).
	Mainnet = &Params{
		Name: "main", Magic: 0x56595231, AddrVersion: 70, P2PPort: 9737, RPCPort: 9736, StratumPort: 3333,
		// Seeds: the main seed by name (vyrionnet.com, the VPS), the same
		// server by IP in case DNS fails, then the home node (backup only).
		Seeds:         []string{"http://vyrionnet.com:9737", "http://77.216.203.102:9737", "http://24.115.249.51:9737"},
		TargetSpacing: 60, HalvingInterval: 2_103_840, PowLimitBits: 0x1e0fffff, LWMAWindow: 60, MaxFutureSecs: 300,
		LWMANoCapHeight: 20_000, // consensus 4 (0.19.0)
		HybridHeight:    21_000, // consensus 5 (0.20.0): quantum-ready addresses
		PQHeight:        24_000, // consensus 6 (0.21.0): quantum stage 2 readiness
		// The quantum switch needs all three business keys (the same keys as
		// business mode, internal/bizterms) and starts at least a day later.
		PQSwitchKeys: []string{
			"24c01b70d7a406a0555a3f77d55b822bd3b2bfb6622790f9be238f9b1197c92a",
			"8005e9aba99e1eae760e464ce5dc7b696ce22be58ce96742c7f1c9ccd302518e",
			"fb4624bfca8cf4c72829009b0e1d26106c5737974fa86714fa0e571e62500a4d",
		},
		PQSwitchMinDelay: 1_440,   // ~1 day
		PQSwitchMaxDelay: 525_600, // ~1 year
		// Hash locks (consensus 7, 0.22.0): expiry 30 min .. 2 years ahead.
		LockHeight:    27_500,
		LockMinBlocks: 30, LockMaxBlocks: 1_051_200,
		LockMinSecs: 1_800, LockMaxSecs: 2 * 366 * 24 * 3600,
		LaunchBlocks:      129_600,                              // ~90 days
		SpaceReviewBlocks: 4_320,                                // ~3 days
		LiquidityAddr:     "VHs8buiDnzX7htNPKdvDyczCwZGMCuRMHJ", // launch liquidity: 10% of blocks 1..129,600
		DevAddress:        "VXuG3Km3Y4PAx5FYHUUxY2QyTS8jwpQa75", // dev fund: 10% (to year 4) → 2.5% → 0
		// From HybridHeight (21,000): the same two wallets' quantum-ready addresses.
		DevAddressHybrid:    "VF3oyKuXULuH7EAVfbumr6QaDfRnQ2fudm",
		LiquidityAddrHybrid: "VGMif76x9B8oVXB79N3A4PnqrWsQdsoKr1",
		GenesisTime:         1795478400, GenesisBits: 0x1e0fffff, GenesisNonce: 2981425, // 2026-11-24 00:00 UTC
		GenesisMessage: "Vyrion 2026-11-24: AI agents that live on-chain. No premine.",
		EpochBlocks:    60,
		// Checkpoints (0.23.3): blocks of the live chain; a fork that
		// disagrees with one of them is refused.
		Checkpoints: map[uint64]Hash{
			10_000: mustHash("709e1813d55cef4be485b6b95f442741dd2005c71972417ceb8d250d6d1b7c1a"),
			20_000: mustHash("e3e9728537d88d318cd8ba7a3eaa98ab45dd70405be80b84cddc434c11cc8ccb"),
			30_000: mustHash("fb1b398ebde7b28c93c503b8a5690681e8b04a50aeee7aaf4e6451894a406368"),
			40_000: mustHash("6400fe6a6179196d4395c295f6afbc3762e19e824fe75aa430f713790ebbaedf"),
		},
	}
	// Testnet: public test network; coins have no value.
	Testnet = &Params{
		Name: "test", Magic: 0x56595254, AddrVersion: 127, P2PPort: 9737, RPCPort: 9736, StratumPort: 3333, // same ports as mainnet until launch
		Seeds:         []string{"http://24.115.249.51:9737"},
		TargetSpacing: 60, HalvingInterval: 2_103_840, PowLimitBits: 0x1f00ffff, LWMAWindow: 60, MaxFutureSecs: 300,
		DevAddress:        "", // derived below from a public phrase (testnet only)
		LaunchBlocks:      129_600,
		SpaceReviewBlocks: 4_320,
		GenesisTime:       1792800000, GenesisBits: 0x1f00ffff, GenesisNonce: 14525,
		GenesisMessage: "Vyrion testnet 2026-10-25 r3 agents",
		EpochBlocks:    60,
	}
	// Regtest: private, trivially easy blocks for development and tests.
	Regtest = &Params{
		Name: "regtest", Magic: 0x56595252, AddrVersion: 127, P2PPort: 29737, RPCPort: 29736, StratumPort: 23333,
		TargetSpacing: 60, HalvingInterval: 150, PowLimitBits: 0x207fffff, LWMAWindow: 60, MaxFutureSecs: 300,
		GenesisTime: 1792800000, GenesisBits: 0x207fffff, GenesisNonce: 1,
		GenesisMessage:    "Vyrion regtest",
		LaunchBlocks:      20,
		SpaceReviewBlocks: 5,
		EpochBlocks:       10, AllowMineRPC: true, NoRetarget: true,
		HybridHeight:     150, // quantum-ready addresses, so local tests cross the switch-over
		PQHeight:         200, // quantum stage 2 readiness
		PQSwitchMinDelay: 10, PQSwitchMaxDelay: 1_000,
		LockHeight:    220, // hash locks
		LockMinBlocks: 3, LockMaxBlocks: 100_000, LockMinSecs: 60, LockMaxSecs: 30 * 24 * 3600,
	}
)

func init() {
	// Testnet/regtest dev share goes to a key derived from a public phrase,
	// so anyone can see these coins are test coins.
	for _, p := range []*Params{Testnet, Regtest} {
		k := KeyFromPhrase("vyrion " + p.Name + " dev fund (public test key)")
		p.DevAddress = AddressFromPub(k.Public, p.AddrVersion)
		l := KeyFromPhrase("vyrion " + p.Name + " liquidity (public test key)")
		p.LiquidityAddr = AddressFromPub(l.Public, p.AddrVersion)
	}
	// Regtest quantum switch keys: derived from public phrases so local tests
	// can sign the switch (RegtestSwitchKey).
	for i := 0; i < 3; i++ {
		Regtest.PQSwitchKeys = append(Regtest.PQSwitchKeys, hex.EncodeToString(RegtestSwitchKey(i).Public))
	}
}

// RegtestSwitchKey is regtest's i-th quantum switch key (public test key).
func RegtestSwitchKey(i int) Key {
	return KeyFromPhrase(fmt.Sprintf("vyrion regtest quantum switch key %d (public test key)", i))
}

func ParamsFor(name string) (*Params, error) {
	switch name {
	case "main", "mainnet":
		if Mainnet.DevAddress == "" || Mainnet.LiquidityAddr == "" {
			return nil, fmt.Errorf("mainnet has not launched yet (dev fund or liquidity address not set); use network=test")
		}
		return Mainnet, nil
	case "test", "testnet":
		return Testnet, nil
	case "regtest":
		return Regtest, nil
	}
	return nil, fmt.Errorf("unknown network %q (main, test, regtest)", name)
}

// ConsensusVersion numbers the block-validity rules. A release that changes
// them raises it; nodes on a lower version must update before the new rules
// take effect (see internal/update). 1 = launch rules, 2 = market fees (0.5),
// 3 = AgentSpace (0.6), 4 = LWMA without the solve-time limit from
// LWMANoCapHeight (0.19.0), 5 = quantum-ready (hybrid) addresses from
// HybridHeight, stage 1 (0.20.0), 6 = quantum stage 2 readiness from
// PQHeight: optional SLH-DSA signatures and the quantum switch (0.21.0),
// 7 = hash locks from LockHeight (0.22.0).
const ConsensusVersion = 7

func mustHash(s string) Hash {
	h, err := ParseHash(s)
	if err != nil {
		panic("bad checkpoint " + s)
	}
	return h
}
