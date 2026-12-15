// Package pool turns a Stratum server into a shared mining pool (PPLNS).
//
// Blocks mined through the pool pay the pool's own address. When the pool
// finds a block, its reward (the miner's half of the block plus fees) is
// split over the last shares worth WindowFactor x the network difficulty, in
// proportion to each miner's work; FeePercent of it goes to FeeAddr. Credits
// become payable when the block is mature (and are dropped if it was
// orphaned). Payable balances of at least MinPayout are paid automatically.
//
// Money safety:
//   - balances only come from mature blocks still in the main chain;
//   - a payout is signed once and stored (with its raw bytes) before it is
//     broadcast, and the balance is debited at the same time; if it vanishes
//     the identical transaction is re-broadcast (same nonce, same txid), so it
//     can never be paid twice;
//   - no payout is made unless the pool address holds enough spendable coins;
//   - state is written atomically after every change of money.
package pool

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/stratum"
)

type Config struct {
	Dir          string              // where pool.key and state live
	FeePercent   float64             // e.g. 1 = 1%
	FeeAddr      blockchain.AddrHash // receives the fee
	MinPayout    uint64              // units
	WindowFactor float64             // PPLNS window in network difficulties (default 2)
	PayEvery     time.Duration       // payout cycle (default 10 min)
	Maturity     uint64              // blocks before a round is payable (default CoinbaseMaturity+1)
	PayoutConfs  uint64              // confirmations to call a payout done (default 6)
	URL          string              // public stratum URL (for display)
}

type Deps struct {
	Chain   *blockchain.Chain
	Mempool *blockchain.Mempool
	Submit  func(*blockchain.Tx) error
	FeeRate func() uint64
	Stats   func() stratum.Stats // the pool Stratum server's live stats
	Log     *slog.Logger
	Now     func() time.Time
}

const (
	stateVersion  = 1
	maxRounds     = 1000
	maxPayouts    = 5000
	historyEvery  = 5 * time.Minute
	historyKeep   = 288 // 24 h
	payoutBatch   = 50
	maxShareCount = 2_000_000
)

type share struct {
	A blockchain.AddrHash `json:"a"`
	D float64             `json:"d"`
	T int64               `json:"t"`
}

// Round is one block found by the pool.
type Round struct {
	Height   uint64            `json:"height"`
	Hash     string            `json:"hash"`
	Reward   uint64            `json:"reward"`
	Fee      uint64            `json:"fee"`
	Credits  map[string]uint64 `json:"credits"` // address -> units (fee address included)
	Status   string            `json:"status"`  // immature | confirmed | orphaned
	Found    int64             `json:"found"`
	Finder   string            `json:"finder"`
	Worker   string            `json:"worker"`
	Effort   float64           `json:"effort"` // work since the previous block / network difficulty
	NetDiff  float64           `json:"net_diff"`
	WindowSh int               `json:"window_shares"`
}

// Payout is one transaction from the pool address.
type Payout struct {
	TxID    string `json:"txid"`
	Raw     string `json:"raw"` // the signed transaction, re-broadcast as is if it vanishes
	To      string `json:"to"`
	Amount  uint64 `json:"amount"` // what the miner receives
	TxFee   uint64 `json:"tx_fee"`
	Nonce   uint64 `json:"nonce"`
	Created int64  `json:"created"`
	Status  string `json:"status"` // pending | confirmed
	Height  uint64 `json:"height,omitempty"`
}

type sample struct {
	T        int64   `json:"t"`
	Hashrate float64 `json:"h"`
	Miners   int     `json:"m"`
	Workers  int     `json:"w"`
}

type state struct {
	Version   int               `json:"version"`
	Rounds    []*Round          `json:"rounds"`
	Balances  map[string]uint64 `json:"balances"` // payable, unpaid
	Paid      map[string]uint64 `json:"paid"`     // confirmed payouts, all time
	Payouts   []*Payout         `json:"payouts"`
	PaidTotal uint64            `json:"paid_total"`
	FeeTotal  uint64            `json:"fee_total"`
	RoundWork float64           `json:"round_work"` // share work since the last block found
	RoundFrom int64             `json:"round_from"`
}

type sharesFile struct {
	Shares  []share  `json:"shares"`
	History []sample `json:"history"`
}

type Pool struct {
	cfg  Config
	d    Deps
	key  blockchain.Key
	Addr blockchain.AddrHash

	mu       sync.Mutex
	st       state
	shares   []share
	history  []sample
	minerH   map[blockchain.AddrHash][]float64 // per-miner 24 h samples (memory only)
	lastHist time.Time
	lastPay  time.Time
	lastSave time.Time
	alert    string
	quit     chan struct{}
	done     chan struct{}
	started  bool
	closed   bool
}

// Open loads (or creates) the pool key and state in cfg.Dir.
func Open(cfg Config, d Deps) (*Pool, error) {
	if cfg.WindowFactor <= 0 {
		cfg.WindowFactor = 2
	}
	if cfg.PayEvery <= 0 {
		cfg.PayEvery = 10 * time.Minute
	}
	if cfg.Maturity == 0 {
		cfg.Maturity = blockchain.CoinbaseMaturity + 1
	}
	if cfg.PayoutConfs == 0 {
		cfg.PayoutConfs = 6
	}
	if cfg.FeePercent < 0 || cfg.FeePercent > 10 {
		return nil, errors.New("pool fee must be from 0 to 10 percent")
	}
	if cfg.MinPayout < blockchain.Coin/100 {
		return nil, errors.New("pool minimum payout must be at least 0.01 VYRN")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	key, err := loadKey(filepath.Join(cfg.Dir, "pool.key"))
	if err != nil {
		return nil, err
	}
	p := &Pool{cfg: cfg, d: d, key: key, Addr: blockchain.HashPub(key.Public),
		minerH: map[blockchain.AddrHash][]float64{}, quit: make(chan struct{}), done: make(chan struct{})}
	if p.Addr == cfg.FeeAddr {
		return nil, errors.New("the fee address must not be the pool's own address")
	}
	p.st = state{Version: stateVersion, Balances: map[string]uint64{}, Paid: map[string]uint64{}, RoundFrom: d.Now().Unix()}
	if b, err := os.ReadFile(p.statePath()); err == nil {
		var st state
		if err := json.Unmarshal(b, &st); err != nil {
			return nil, fmt.Errorf("pool state %s is damaged (%v); restore it from %s.bak, nothing was changed", p.statePath(), err, p.statePath())
		}
		if st.Balances == nil {
			st.Balances = map[string]uint64{}
		}
		if st.Paid == nil {
			st.Paid = map[string]uint64{}
		}
		p.st = st
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if b, err := os.ReadFile(p.sharesPath()); err == nil {
		var sf sharesFile
		if json.Unmarshal(b, &sf) == nil {
			p.shares, p.history = sf.Shares, sf.History
		}
	}
	return p, nil
}

func loadKey(path string) (blockchain.Key, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		seed := make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return blockchain.Key{}, err
		}
		tmp := path + ".new"
		if err := os.WriteFile(tmp, []byte(hex.EncodeToString(seed)+"\n"), 0o600); err != nil {
			return blockchain.Key{}, err
		}
		if err := os.Rename(tmp, path); err != nil {
			return blockchain.Key{}, err
		}
		return blockchain.KeyFromSeed(seed), nil
	}
	if err != nil {
		return blockchain.Key{}, err
	}
	seed, err := hex.DecodeString(string(trimSpace(b)))
	if err != nil || len(seed) != 32 {
		return blockchain.Key{}, fmt.Errorf("%s is not a pool key (64 hex characters)", path)
	}
	return blockchain.KeyFromSeed(seed), nil
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

func (p *Pool) statePath() string  { return filepath.Join(p.cfg.Dir, "pool-state.json") }
func (p *Pool) sharesPath() string { return filepath.Join(p.cfg.Dir, "pool-shares.json") }

func (p *Pool) addr(a blockchain.AddrHash) string {
	return blockchain.EncodeAddress(a, p.d.Chain.P.AddrVersion)
}

// writeAtomic writes b to path via a synced temp file and a rename, keeping
// the previous version as path.bak.
func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		_ = os.Rename(path, path+".bak")
	}
	return os.Rename(tmp, path)
}

// saveStateLocked persists balances, rounds and payouts (caller holds p.mu).
func (p *Pool) saveStateLocked() error {
	b, err := json.Marshal(p.st)
	if err != nil {
		return err
	}
	if err := writeAtomic(p.statePath(), b); err != nil {
		p.alert = "cannot save pool state: " + err.Error()
		p.d.Log.Error("pool: cannot save state", "err", err)
		return err
	}
	return nil
}

func (p *Pool) saveSharesLocked() {
	b, err := json.Marshal(sharesFile{Shares: p.shares, History: p.history})
	if err == nil {
		err = writeAtomic(p.sharesPath(), b)
	}
	if err != nil {
		p.d.Log.Warn("pool: cannot save shares", "err", err)
	}
	p.lastSave = p.d.Now()
}

// ---- Stratum hooks ---------------------------------------------------------

// OnShare records an accepted share.
func (p *Pool) OnShare(miner blockchain.AddrHash, worker string, diff, netDiff float64) {
	if diff <= 0 || math.IsNaN(diff) || math.IsInf(diff, 0) {
		return
	}
	if miner == p.Addr { // nobody may mine "for" the pool address itself
		miner = p.cfg.FeeAddr
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shares = append(p.shares, share{A: miner, D: diff, T: p.d.Now().Unix()})
	p.st.RoundWork += diff
	p.pruneSharesLocked(netDiff)
}

// pruneSharesLocked drops shares older than any window could need: keep
// 4 x the window at the current difficulty (difficulty can fall between
// blocks), and at most maxShareCount shares.
func (p *Pool) pruneSharesLocked(netDiff float64) {
	if len(p.shares) < 1024 {
		return
	}
	keep := 4 * p.cfg.WindowFactor * netDiff
	var sum float64
	cut := 0
	for i := len(p.shares) - 1; i >= 0; i-- {
		sum += p.shares[i].D
		if sum > keep {
			cut = i
			break
		}
	}
	if n := len(p.shares) - maxShareCount; n > cut {
		cut = n
	}
	if cut > len(p.shares)/4 { // compact in chunks, not on every share
		p.shares = append([]share(nil), p.shares[cut:]...)
	}
}

// split shares reward out over the PPLNS window (window = work units);
// it returns credits by address string (fee included) and the fee.
func split(shares []share, window float64, reward uint64, feeBPS uint64, feeAddr string, enc func(blockchain.AddrHash) string) (map[string]uint64, uint64, int) {
	fee := reward * feeBPS / 10_000
	dist := reward - fee
	w := map[string]float64{}
	var total float64
	n := 0
	for i := len(shares) - 1; i >= 0 && total < window; i-- {
		d := shares[i].D
		if total+d > window {
			d = window - total // the oldest share counts only partly
		}
		w[enc(shares[i].A)] += d
		total += d
		n++
	}
	credits := map[string]uint64{}
	if total <= 0 {
		credits[feeAddr] += reward
		return credits, reward, 0
	}
	// Exact integer split: floor of each miner's part, the rest (dust) to the fee.
	keys := make([]string, 0, len(w))
	for k := range w {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var given uint64
	tw := new(big.Float).SetFloat64(total)
	for _, k := range keys {
		part := new(big.Float).Mul(new(big.Float).SetUint64(dist), new(big.Float).SetFloat64(w[k]))
		part.Quo(part, tw)
		v, _ := part.Uint64()
		if v > dist-given {
			v = dist - given
		}
		if v > 0 {
			credits[k] += v
			given += v
		}
	}
	fee += dist - given
	if fee > 0 {
		credits[feeAddr] += fee
	}
	return credits, fee, n
}

// OnPoolBlock records a block found by the pool and splits its reward.
func (p *Pool) OnPoolBlock(b *blockchain.Block, finder blockchain.AddrHash, worker string) {
	if len(b.Txs) == 0 {
		return
	}
	cb := b.Txs[0]
	if cb.Kind != blockchain.TxCoinbase || cb.Payout != p.Addr {
		p.d.Log.Error("pool: block found through the pool does not pay the pool address", "hash", b.Header.ID().String())
		return
	}
	n := p.d.Chain.Node(b.Header.ID())
	if n == nil {
		return
	}
	netDiff := stratumDiff(b.Header.Bits)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.st.Rounds {
		if r.Hash == b.Header.ID().String() {
			return // already recorded
		}
	}
	feeBPS := uint64(math.Round(p.cfg.FeePercent * 100))
	credits, fee, used := split(p.shares, p.cfg.WindowFactor*netDiff, cb.Amount, feeBPS, p.addr(p.cfg.FeeAddr), p.addr)
	r := &Round{Height: n.Height, Hash: b.Header.ID().String(), Reward: cb.Amount, Fee: fee, Credits: credits,
		Status: "immature", Found: p.d.Now().Unix(), Finder: p.addr(finder), Worker: worker,
		Effort: p.st.RoundWork / netDiff, NetDiff: netDiff, WindowSh: used}
	p.st.Rounds = append(p.st.Rounds, r)
	p.st.RoundWork, p.st.RoundFrom = 0, p.d.Now().Unix()
	p.trimLocked()
	_ = p.saveStateLocked()
	p.saveSharesLocked()
	p.d.Log.Info("POOL BLOCK", "height", r.Height, "reward", blockchain.FormatUnits(r.Reward), "miners", len(credits), "effort", fmt.Sprintf("%.0f%%", r.Effort*100))
}

// stratumDiff is the Scrypt stratum difficulty of a block target.
func stratumDiff(bits uint32) float64 {
	diff1 := new(big.Int).Lsh(big.NewInt(0xFFFF), 208)
	r := new(big.Rat).SetFrac(new(big.Int).Mul(diff1, big.NewInt(65536)), blockchain.CompactToBig(bits))
	f, _ := r.Float64()
	return f
}

func (p *Pool) trimLocked() {
	// keep unresolved rounds and the newest maxRounds
	if len(p.st.Rounds) > maxRounds {
		var keep []*Round
		drop := len(p.st.Rounds) - maxRounds
		for i, r := range p.st.Rounds {
			if i < drop && r.Status != "immature" {
				continue
			}
			keep = append(keep, r)
		}
		p.st.Rounds = keep
	}
	if len(p.st.Payouts) > maxPayouts {
		var keep []*Payout
		drop := len(p.st.Payouts) - maxPayouts
		for i, x := range p.st.Payouts {
			if i < drop && x.Status == "confirmed" {
				continue
			}
			keep = append(keep, x)
		}
		p.st.Payouts = keep
	}
}

// ---- maturity and payouts ----------------------------------------------------

// Tick runs maturity, payouts, history and share saving; Start calls it
// every 15 s (tests call it directly).
func (p *Pool) Tick() {
	now := p.d.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.matureLocked()
	p.checkPayoutsLocked()
	if now.Sub(p.lastPay) >= p.cfg.PayEvery {
		p.lastPay = now
		p.payLocked()
	}
	if now.Sub(p.lastHist) >= historyEvery {
		p.lastHist = now
		p.sampleLocked(now)
	}
	if now.Sub(p.lastSave) >= time.Minute {
		p.saveSharesLocked()
	}
}

func (p *Pool) matureLocked() {
	tip := p.d.Chain.Height()
	changed := false
	for _, r := range p.st.Rounds {
		if r.Status != "immature" || tip < r.Height+p.cfg.Maturity {
			continue
		}
		n := p.d.Chain.NodeAt(r.Height)
		if n != nil && n.Hash.String() == r.Hash {
			r.Status = "confirmed"
			for a, v := range r.Credits {
				p.st.Balances[a] += v
			}
			p.st.FeeTotal += r.Fee
			p.d.Log.Info("pool: block mature, credits payable", "height", r.Height, "miners", len(r.Credits))
		} else {
			r.Status = "orphaned"
			p.d.Log.Warn("pool: block orphaned, its credits are dropped", "height", r.Height, "hash", r.Hash)
		}
		changed = true
	}
	if changed {
		_ = p.saveStateLocked()
	}
}

// checkPayoutsLocked confirms payouts and re-broadcasts vanished ones.
func (p *Pool) checkPayoutsLocked() {
	tip := p.d.Chain.Height()
	changed := false
	for _, x := range p.st.Payouts {
		if x.Status != "pending" {
			continue
		}
		id, err := blockchain.ParseHash(x.TxID)
		if err != nil {
			continue
		}
		if loc, ok := p.d.Chain.TxLocation(id); ok {
			x.Height = loc.Height
			if tip+1 >= loc.Height+p.cfg.PayoutConfs {
				x.Status = "confirmed"
				p.st.Paid[x.To] += x.Amount
				p.st.PaidTotal += x.Amount
				changed = true
			}
			continue
		}
		x.Height = 0
		if p.d.Now().Unix()-x.Created > 3600 {
			p.alert = "payout " + x.TxID + " has not confirmed for over an hour: payouts wait for it"
		}
		if p.d.Mempool.Get(id) != nil {
			continue
		}
		raw, err := hex.DecodeString(x.Raw)
		if err != nil {
			continue
		}
		t, err := blockchain.DecodeTx(raw)
		if err != nil {
			continue
		}
		if err := p.d.Submit(t); err != nil {
			p.d.Log.Warn("pool: re-broadcasting a payout failed (will retry)", "txid", x.TxID, "err", err)
		} else {
			p.d.Log.Info("pool: payout re-broadcast", "txid", x.TxID)
		}
	}
	if changed {
		_ = p.saveStateLocked()
	}
}

func (p *Pool) pendingLocked() int {
	n := 0
	for _, x := range p.st.Payouts {
		if x.Status == "pending" {
			n++
		}
	}
	return n
}

// payLocked pays balances of at least MinPayout, one transaction each.
func (p *Pool) payLocked() {
	if p.pendingLocked() > 0 {
		return // one batch at a time
	}
	type due struct {
		a   string
		h   blockchain.AddrHash
		bal uint64
	}
	var list []due
	for a, bal := range p.st.Balances {
		if bal < p.cfg.MinPayout {
			continue
		}
		h, err := blockchain.DecodeAddress(a, p.d.Chain.P.AddrVersion)
		if err != nil {
			continue
		}
		list = append(list, due{a, h, bal})
	}
	if len(list) == 0 {
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].bal > list[j].bal })
	if len(list) > payoutBatch {
		list = list[:payoutBatch]
	}
	acct := p.d.Chain.Account(p.Addr)
	avail := acct.Available()
	if out := p.d.Mempool.PendingOut(p.Addr); out < avail {
		avail -= out
	} else {
		avail = 0
	}
	var need uint64
	for _, x := range list {
		need += x.bal
	}
	if need > avail {
		p.alert = fmt.Sprintf("pool address has %s VYRN spendable but %s VYRN is due: payouts paused", blockchain.FormatUnits(avail), blockchain.FormatUnits(need))
		p.d.Log.Error("pool: " + p.alert)
		return
	}
	p.alert = ""
	nonce := p.d.Mempool.NextNonce(p.Addr)
	rate := p.d.FeeRate()
	for _, x := range list {
		t := &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: p.d.Chain.P.Magic, To: x.h, Nonce: nonce, Message: []byte("Vyrion pool payout")}
		t.Fee = blockchain.FeeFor(t, rate)
		if t.Fee >= x.bal {
			continue
		}
		t.Amount = x.bal - t.Fee // the network fee comes out of the payout
		t.Sign(p.key)
		po := &Payout{TxID: t.ID().String(), Raw: hex.EncodeToString(t.Bytes()), To: x.a, Amount: t.Amount, TxFee: t.Fee,
			Nonce: nonce, Created: p.d.Now().Unix(), Status: "pending"}
		// Record first (debit + stored tx), then broadcast.
		p.st.Balances[x.a] -= x.bal
		if p.st.Balances[x.a] == 0 {
			delete(p.st.Balances, x.a)
		}
		p.st.Payouts = append(p.st.Payouts, po)
		if err := p.saveStateLocked(); err != nil {
			// could not record: undo in memory and stop, nothing was sent
			p.st.Balances[x.a] += x.bal
			p.st.Payouts = p.st.Payouts[:len(p.st.Payouts)-1]
			return
		}
		if err := p.d.Submit(t); err != nil {
			// The node refused it, so it was never relayed: give the balance back.
			p.st.Balances[x.a] += x.bal
			p.st.Payouts = p.st.Payouts[:len(p.st.Payouts)-1]
			_ = p.saveStateLocked()
			p.d.Log.Error("pool: payout refused by the node", "to", x.a, "err", err)
			return // keep nonces in order: stop this batch
		}
		p.d.Log.Info("pool: payout sent", "to", x.a, "amount", blockchain.FormatUnits(t.Amount), "txid", po.TxID)
		nonce++
	}
}

func (p *Pool) sampleLocked(now time.Time) {
	st := p.d.Stats()
	miners := map[string]float64{}
	for _, w := range st.Workers {
		miners[w.Address] += w.Hashrate
	}
	p.history = append(p.history, sample{T: now.Unix(), Hashrate: st.HashrateEst, Miners: len(miners), Workers: len(st.Workers)})
	if len(p.history) > historyKeep {
		p.history = p.history[len(p.history)-historyKeep:]
	}
	seen := map[blockchain.AddrHash]bool{}
	for a, h := range miners {
		ah, err := blockchain.DecodeAddress(a, p.d.Chain.P.AddrVersion)
		if err != nil {
			continue
		}
		seen[ah] = true
		s := append(p.minerH[ah], h)
		if len(s) > historyKeep {
			s = s[len(s)-historyKeep:]
		}
		p.minerH[ah] = s
	}
	for a, s := range p.minerH { // miners that left: record zero, forget after a day
		if !seen[a] {
			s = append(s, 0)
			if len(s) > historyKeep {
				s = s[len(s)-historyKeep:]
			}
			allZero := true
			for _, v := range s {
				if v != 0 {
					allZero = false
					break
				}
			}
			if allZero && len(s) >= historyKeep {
				delete(p.minerH, a)
			} else {
				p.minerH[a] = s
			}
		}
	}
}

// Start runs Tick every 15 s until Close.
func (p *Pool) Start() {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return
	}
	p.started = true
	p.mu.Unlock()
	go func() {
		defer close(p.done)
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		p.Tick()
		for {
			select {
			case <-p.quit:
				return
			case <-t.C:
				p.Tick()
			}
		}
	}()
}

func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	started := p.started
	p.mu.Unlock()
	close(p.quit)
	if started {
		<-p.done
	}
	p.mu.Lock()
	p.saveSharesLocked()
	_ = p.saveStateLocked()
	p.mu.Unlock()
}
