package blockchain

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// BlockNode is a header in the block tree.
type BlockNode struct {
	Hash    Hash
	Header  Header
	Height  uint64
	Parent  *BlockNode
	Work    *big.Int // cumulative chain work up to and including this block
	Invalid bool
	Size    int
}

type TxLoc struct {
	Block  Hash
	Height uint64
	Index  int
}

var (
	ErrOrphan    = errors.New("unknown parent block")
	ErrDuplicate = errors.New("block already known")
)

// Chain holds every known block, the best (most-work) chain and its state.
type Chain struct {
	P   *Params
	Now func() time.Time

	mu      sync.RWMutex
	nodes   map[Hash]*BlockNode
	raw     map[Hash][]byte   // memory-only chains (and genesis)
	pos     map[Hash]blockPos // where each block sits in blocks.dat
	size    int64             // bytes in blocks.dat
	undos   map[Hash]*undo    // undo data for recent main-chain blocks
	best    *BlockNode
	main    []*BlockNode // main chain by height
	state   *State
	txIndex map[Hash]TxLoc
	addrTxs map[AddrHash][]Hash
	store   *os.File
	notify  []func(*Block)
}

// MaxForkDepth: blocks that fork off the main chain more than this many blocks
// below the tip are refused (anti-DoS: cheap low-difficulty side chains), and
// undo data is kept for this many recent blocks so reorgs never replay the chain.
const MaxForkDepth = 100

type blockPos struct {
	off int64
	n   uint32
}

// Genesis builds the network's genesis block (no coins: fair launch).
func Genesis(p *Params) *Block {
	cb := &Tx{Kind: TxCoinbase, Height: 0, Message: []byte(p.GenesisMessage)}
	b := &Block{Header: Header{Version: 1, Time: uint32(p.GenesisTime), Bits: p.GenesisBits, Nonce: p.GenesisNonce}, Txs: []*Tx{cb}}
	b.Header.MerkleRoot = b.ComputeMerkle()
	return b
}

// MineGenesisNonce finds a nonce meeting the genesis target (run once; the
// result is hard-coded into Params).
func MineGenesisNonce(p *Params) uint32 {
	b := Genesis(p)
	target := CompactToBig(p.GenesisBits)
	for n := uint32(0); ; n++ {
		b.Header.Nonce = n
		if HashToBig(b.Header.PoW()).Cmp(target) <= 0 {
			return n
		}
	}
}

// Open loads (or creates) the chain in dir. dir="" keeps it in memory only.
func Open(p *Params, dir string) (*Chain, error) {
	c := &Chain{P: p, Now: time.Now, nodes: map[Hash]*BlockNode{}, raw: map[Hash][]byte{},
		pos: map[Hash]blockPos{}, undos: map[Hash]*undo{},
		txIndex: map[Hash]TxLoc{}, addrTxs: map[AddrHash][]Hash{}, state: NewState()}
	g := Genesis(p)
	if HashToBig(g.Header.PoW()).Cmp(CompactToBig(g.Header.Bits)) > 0 {
		return nil, fmt.Errorf("%s genesis nonce %d does not meet its target", p.Name, p.GenesisNonce)
	}
	gn := &BlockNode{Hash: g.Header.ID(), Header: g.Header, Work: Work(g.Header.Bits), Size: len(g.Bytes())}
	c.nodes[gn.Hash] = gn
	c.raw[gn.Hash] = g.Bytes()
	c.best = gn
	c.main = []*BlockNode{gn}
	c.indexBlock(g, gn)
	if dir == "" {
		return c, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "blocks.dat")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	c.store = f
	r := bufio.NewReader(f)
	var lenBuf [4]byte
	var off int64
	for {
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			break
		}
		n := binary.LittleEndian.Uint32(lenBuf[:])
		if n == 0 || n > MaxBlockBytes { // zero-filled or garbage tail after a crash
			break
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			break // torn last write after a crash
		}
		_, _ = c.process(data, off+4, true)
		off += 4 + int64(n)
	}
	// Drop a torn tail so new blocks append cleanly.
	if err := f.Truncate(off); err != nil {
		return nil, err
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	c.size = off
	return c, nil
}

// rawOf returns a block's bytes from memory or blocks.dat (caller holds mu).
func (c *Chain) rawOf(h Hash) []byte {
	if b := c.raw[h]; b != nil {
		return b
	}
	p, ok := c.pos[h]
	if !ok || c.store == nil {
		return nil
	}
	b := make([]byte, p.n)
	if _, err := c.store.ReadAt(b, p.off); err != nil {
		return nil
	}
	return b
}

func (c *Chain) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store != nil {
		c.store.Close()
		c.store = nil
	}
}

// OnNewTip registers a callback for every block that becomes the new tip.
func (c *Chain) OnNewTip(f func(*Block)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notify = append(c.notify, f)
}

// ---- reads -------------------------------------------------------------------

func (c *Chain) Tip() *BlockNode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.best
}

func (c *Chain) Height() uint64 { return c.Tip().Height }

func (c *Chain) NodeAt(h uint64) *BlockNode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if h >= uint64(len(c.main)) {
		return nil
	}
	return c.main[h]
}

func (c *Chain) Node(h Hash) *BlockNode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.nodes[h]
}

func (c *Chain) Block(h Hash) (*Block, error) {
	c.mu.RLock()
	raw := c.rawOf(h)
	c.mu.RUnlock()
	if raw == nil {
		return nil, errors.New("block not found")
	}
	return DecodeBlock(raw)
}

func (c *Chain) RawBlock(h Hash) []byte {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rawOf(h)
}

// IsMain reports whether a block is on the best chain.
func (c *Chain) IsMain(h Hash) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := c.nodes[h]
	return n != nil && n.Height < uint64(len(c.main)) && c.main[n.Height] == n
}

func (c *Chain) Account(a AddrHash) Account {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state.Account(a)
}

// LockCheck validates a hash lock transaction against the chain tip, as the
// next block would (mempool admission and revalidation). A claim or refund
// must name a lock already in the chain.
func (c *Chain) LockCheck(t *Tx) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	h, mtp := c.state.Height+1, medianTimePast(c.best)
	if t.Lock.Op == LockCreate {
		return checkLockCreateAt(c.P, t, h, mtp)
	}
	return checkLockSpend(c.P, t, c.state.Locks[t.Lock.ID], h, mtp)
}

// TipMTP is the median time past of the tip: the clock a hash lock in the
// next block is judged by.
func (c *Chain) TipMTP() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return medianTimePast(c.best)
}

// Lock returns a hash lock (a copy) and the tip height and median time past.
func (c *Chain) Lock(id Hash) (l HashLock, ok bool, height uint64, mtp int64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if r := c.state.Locks[id]; r != nil {
		l, ok = *r, true
	}
	return l, ok, c.state.Height, medianTimePast(c.best)
}

// LocksFor returns the ids of hash locks whose owner, claim or refund address
// is in addrs (all locks if addrs is nil).
func (c *Chain) LocksFor(addrs map[AddrHash]bool) []Hash {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []Hash
	for id, l := range c.state.Locks {
		if addrs == nil || addrs[l.Owner] || addrs[l.Claim] || addrs[l.Refund] {
			out = append(out, id)
		}
	}
	return out
}

// PQRequiredAt is the block from which quantum-ready addresses must sign
// with both keys (0 = the quantum switch is not set), and the tip height.
func (c *Chain) PQRequiredAt() (requiredAt, height uint64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state.PQRequiredAt, c.state.Height
}

type StateInfo struct {
	Height       uint64 `json:"height"`
	Minted       uint64 `json:"minted"`
	DevPaid      uint64 `json:"dev_paid"`
	Liquidity    uint64 `json:"liquidity_paid"`
	PoIAllowance uint64 `json:"poi_allowance"`
	Fees         uint64 `json:"fees"`
	TxCount      uint64 `json:"tx_count"`
	Accounts     int    `json:"accounts"`
}

func (c *Chain) Info() StateInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.state
	return StateInfo{Height: s.Height, Minted: s.Minted, DevPaid: s.DevPaid, Liquidity: s.Liquidity,
		PoIAllowance: s.PoIAllowance, Fees: s.Fees, TxCount: s.TxCount, Accounts: len(s.Accounts)}
}

func (c *Chain) TxLocation(id Hash) (TxLoc, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	l, ok := c.txIndex[id]
	return l, ok
}

// AddressTxs lists confirmed tx ids touching an address, oldest first.
func (c *Chain) AddressTxs(a AddrHash) []Hash {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]Hash(nil), c.addrTxs[a]...)
}

// Locator lists main-chain hashes (dense near the tip, then exponential)
// so a peer can find where our chains diverge.
func (c *Chain) Locator() []Hash {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []Hash
	step := uint64(1)
	for h := int64(len(c.main) - 1); h >= 0; h -= int64(step) {
		out = append(out, c.main[h].Hash)
		if len(out) >= 10 {
			step *= 2
		}
	}
	if out[len(out)-1] != c.main[0].Hash {
		out = append(out, c.main[0].Hash)
	}
	return out
}

// BlocksAfter returns up to max raw main-chain blocks following the first
// locator hash we know.
func (c *Chain) BlocksAfter(locator []Hash, max int) [][]byte {
	c.mu.RLock()
	defer c.mu.RUnlock()
	start := uint64(0)
	for _, h := range locator {
		if n := c.nodes[h]; n != nil && n.Height < uint64(len(c.main)) && c.main[n.Height] == n {
			start = n.Height
			break
		}
	}
	var out [][]byte
	for h := start + 1; h < uint64(len(c.main)) && len(out) < max; h++ {
		out = append(out, c.rawOf(c.main[h].Hash))
	}
	return out
}

// ---- consensus checks --------------------------------------------------------------

// medianTimePast of the 11 blocks ending at n.
// parentMTP is the median time past of n's parent: the clock hash locks in
// block n are judged by (0 for genesis).
func parentMTP(n *BlockNode) int64 {
	if n == nil || n.Parent == nil {
		return 0
	}
	return medianTimePast(n.Parent)
}

func medianTimePast(n *BlockNode) int64 {
	var ts []int64
	for i := 0; i < 11 && n != nil; i++ {
		ts = append(ts, int64(n.Header.Time))
		n = n.Parent
	}
	sort.Slice(ts, func(a, b int) bool { return ts[a] < ts[b] })
	return ts[len(ts)/2]
}

// ExpectedBits for a block whose parent is `parent`.
func (c *Chain) expectedBits(parent *BlockNode) uint32 {
	if c.P.NoRetarget {
		return c.P.PowLimitBits
	}
	n := c.P.LWMAWindow + 1
	var times []int64
	var bits []uint32
	for x := parent; x != nil && len(times) < n; x = x.Parent {
		times = append(times, int64(x.Header.Time))
		bits = append(bits, x.Header.Bits)
	}
	if len(times) < n {
		return c.P.PowLimitBits
	}
	for i, j := 0, len(times)-1; i < j; i, j = i+1, j-1 {
		times[i], times[j] = times[j], times[i]
		bits[i], bits[j] = bits[j], bits[i]
	}
	return NextBitsAt(c.P, parent.Height+1, times, bits)
}

func (c *Chain) NextBits() uint32 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.expectedBits(c.best)
}

func (c *Chain) MinTime() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return medianTimePast(c.best) + 1
}

// checkHeader validates a header against its parent. replay=true (re-reading
// our own blocks.dat at startup) skips the proof-of-work hash and the clock check.
func (c *Chain) checkHeader(h *Header, parent *BlockNode, replay bool) error {
	if h.Version < 1 {
		return invalid("bad version")
	}
	if want := c.expectedBits(parent); h.Bits != want {
		return invalid("difficulty bits %08x, expected %08x", h.Bits, want)
	}
	if int64(h.Time) <= medianTimePast(parent) {
		return invalid("timestamp too old")
	}
	if replay {
		return nil
	}
	if int64(h.Time) > c.Now().Unix()+c.P.MaxFutureSecs {
		return invalid("timestamp too far in the future")
	}
	if HashToBig(h.PoW()).Cmp(CompactToBig(h.Bits)) > 0 {
		return invalid("proof of work does not meet target")
	}
	return nil
}

func checkBody(p *Params, b *Block) error {
	if b.ComputeMerkle() != b.Header.MerkleRoot {
		return invalid("merkle root mismatch")
	}
	if len(b.Txs) == 0 || b.Txs[0].Kind != TxCoinbase {
		return invalid("missing coinbase")
	}
	// Reject repeated transactions here, before the block is cached: with
	// Bitcoin-style merkle trees a block with its last tx duplicated has the
	// same root and id as the honest block (CVE-2012-2459).
	seen := make(map[Hash]struct{}, len(b.Txs))
	for i, t := range b.Txs {
		id := t.ID()
		if _, dup := seen[id]; dup {
			return invalid("duplicate transaction")
		}
		seen[id] = struct{}{}
		if i == 0 {
			continue
		}
		if t.Kind != TxTransfer && t.Kind != TxAgent && t.Kind != TxSpace && t.Kind != TxQuantum && t.Kind != TxLock {
			return invalid("tx %d: only the first transaction may be a coinbase", i)
		}
		if err := CheckTxStateless(p, t); err != nil {
			return invalid("%v", err)
		}
	}
	return nil
}

// ---- processing ------------------------------------------------------------------------

// ProcessBlock validates and stores a block; it becomes the tip if its chain
// has the most work. Returns true if the tip changed.
func (c *Chain) ProcessBlock(data []byte) (bool, error) {
	c.mu.Lock()
	changed, err := c.process(data, -1, false)
	var tip *Block
	var cbs []func(*Block)
	if changed {
		tip, _ = DecodeBlock(c.rawOf(c.best.Hash))
		cbs = append(cbs, c.notify...)
	}
	c.mu.Unlock()
	for _, f := range cbs {
		f(tip)
	}
	return changed, err
}

// process validates and links a block. off >= 0 means it is being replayed
// from blocks.dat at that offset; otherwise it is appended to blocks.dat.
func (c *Chain) process(data []byte, off int64, replay bool) (bool, error) {
	b, err := DecodeBlock(data)
	if err != nil {
		return false, invalid("%v", err)
	}
	id := b.Header.ID()
	if c.nodes[id] != nil {
		return false, ErrDuplicate
	}
	parent := c.nodes[b.Header.PrevBlock]
	if parent == nil {
		return false, ErrOrphan
	}
	if parent.Invalid {
		return false, invalid("parent is invalid")
	}
	if parent.Height+MaxForkDepth < c.best.Height {
		return false, invalid("fork at height %d is more than %d blocks below the tip (%d)", parent.Height, MaxForkDepth, c.best.Height)
	}
	if want, ok := c.P.Checkpoints[parent.Height+1]; ok && want != id {
		return false, invalid("block %d does not match the checkpoint", parent.Height+1)
	}
	if err := c.checkHeader(&b.Header, parent, replay); err != nil {
		return false, err
	}
	if err := checkBody(c.P, b); err != nil {
		return false, err // not cached: a mutated copy can't poison the real block's id
	}
	n := &BlockNode{Hash: id, Header: b.Header, Height: parent.Height + 1, Parent: parent,
		Work: new(big.Int).Add(parent.Work, Work(b.Header.Bits)), Size: len(data)}
	c.nodes[id] = n
	switch {
	case c.store == nil:
		c.raw[id] = data
	case off >= 0:
		c.pos[id] = blockPos{off, uint32(len(data))}
	default:
		var lb [4]byte
		binary.LittleEndian.PutUint32(lb[:], uint32(len(data)))
		if _, err := c.store.Write(append(lb[:], data...)); err != nil {
			delete(c.nodes, id)
			return false, fmt.Errorf("writing block: %w", err)
		}
		c.pos[id] = blockPos{c.size + 4, uint32(len(data))}
		c.size += 4 + int64(len(data))
	}
	if n.Work.Cmp(c.best.Work) <= 0 {
		return false, nil // side chain (kept for a possible reorg)
	}
	if parent == c.best {
		u, err := c.state.applyBlock(c.P, b, n.Height, parentMTP(n))
		if err != nil {
			n.Invalid = true
			return false, err
		}
		c.connect(b, n, u)
		return true, nil
	}
	return c.reorganize(n)
}

// onMain reports whether n is on the current main chain (caller holds mu).
func (c *Chain) onMain(n *BlockNode) bool {
	return n.Height < uint64(len(c.main)) && c.main[n.Height] == n
}

func (c *Chain) connect(b *Block, n *BlockNode, u *undo) {
	c.best = n
	c.main = append(c.main, n)
	c.indexBlock(b, n)
	c.undos[n.Hash] = u
	if n.Height > MaxForkDepth+1 {
		delete(c.undos, c.main[n.Height-MaxForkDepth-1].Hash)
	}
}

func (c *Chain) disconnect() *Block {
	n := c.best
	b, _ := DecodeBlock(c.rawOf(n.Hash))
	c.unindexBlock(b) // before the undo: claims and refunds look up their lock
	c.state.undoBlock(c.undos[n.Hash])
	delete(c.undos, n.Hash)
	c.main = c.main[:len(c.main)-1]
	c.best = n.Parent
	return b
}

// reorganize switches to newTip's branch by undoing main-chain blocks back to
// the fork point and applying the new ones; if any new block is invalid the
// old chain is restored.
func (c *Chain) reorganize(newTip *BlockNode) (bool, error) {
	var branch []*BlockNode
	x := newTip
	for ; x != nil && !c.onMain(x); x = x.Parent {
		branch = append(branch, x)
	}
	fork := x
	for i, j := 0, len(branch)-1; i < j; i, j = i+1, j-1 {
		branch[i], branch[j] = branch[j], branch[i]
	}
	for h := fork.Height + 1; h <= c.best.Height; h++ {
		if c.undos[c.main[h].Hash] == nil {
			return c.rebuild(newTip) // undo data gone (should not happen within MaxForkDepth)
		}
	}
	var old []*BlockNode
	for c.best != fork {
		old = append(old, c.best)
		c.disconnect()
	}
	for i, n := range branch {
		b, _ := DecodeBlock(c.rawOf(n.Hash))
		u, err := c.state.applyBlock(c.P, b, n.Height, parentMTP(n))
		if err != nil {
			for _, bad := range branch[i:] {
				bad.Invalid = true
			}
			for c.best != fork {
				c.disconnect()
			}
			for k := len(old) - 1; k >= 0; k-- {
				ob, _ := DecodeBlock(c.rawOf(old[k].Hash))
				ou, oerr := c.state.applyBlock(c.P, ob, old[k].Height, parentMTP(old[k]))
				if oerr != nil { // cannot happen: these blocks were valid
					return c.rebuild(old[0])
				}
				c.connect(ob, old[k], ou)
			}
			return false, err
		}
		c.connect(b, n, u)
	}
	return true, nil
}

// rebuild recomputes state from genesis along newTip's branch (fallback).
func (c *Chain) rebuild(newTip *BlockNode) (bool, error) {
	var path []*BlockNode
	for x := newTip; x != nil; x = x.Parent {
		path = append(path, x)
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	st := NewState()
	blocks := make([]*Block, len(path))
	undos := map[Hash]*undo{}
	for i, n := range path {
		b, _ := DecodeBlock(c.rawOf(n.Hash))
		blocks[i] = b
		if i == 0 {
			continue // genesis
		}
		u, err := st.applyBlock(c.P, b, n.Height, parentMTP(n))
		if err != nil {
			for x := newTip; x != nil && x != n.Parent; x = x.Parent {
				x.Invalid = true
			}
			return false, err
		}
		if n.Height+MaxForkDepth+1 > newTip.Height {
			undos[n.Hash] = u
		}
	}
	c.state = st
	c.best = newTip
	c.main = path
	c.undos = undos
	c.txIndex = map[Hash]TxLoc{}
	c.addrTxs = map[AddrHash][]Hash{}
	for i, n := range path {
		c.indexBlock(blocks[i], n)
	}
	return true, nil
}

func (c *Chain) indexBlock(b *Block, n *BlockNode) {
	for i, t := range b.Txs {
		id := t.ID()
		c.txIndex[id] = TxLoc{Block: n.Hash, Height: n.Height, Index: i}
		if t.Kind == TxCoinbase {
			if n.Height > 0 {
				c.addrTxs[t.Payout] = append(c.addrTxs[t.Payout], id)
			}
			continue
		}
		from := t.From()
		c.addrTxs[from] = append(c.addrTxs[from], id)
		if t.Kind == TxTransfer && t.To != from {
			c.addrTxs[t.To] = append(c.addrTxs[t.To], id)
		}
		for _, a := range c.lockAddrs(t) {
			if a != from {
				c.addrTxs[a] = append(c.addrTxs[a], id)
			}
		}
	}
}

// lockAddrs are the addresses a hash lock transaction concerns besides its
// signer: a new lock's claim and refund addresses, and the address a claim or
// refund pays (from the lock in the state).
func (c *Chain) lockAddrs(t *Tx) []AddrHash {
	if t.Kind != TxLock {
		return nil
	}
	switch t.Lock.Op {
	case LockCreate:
		if t.Lock.Refund != t.To {
			return []AddrHash{t.To, t.Lock.Refund}
		}
		return []AddrHash{t.To}
	case LockClaim:
		if l := c.state.Locks[t.Lock.ID]; l != nil {
			return []AddrHash{l.Claim}
		}
	case LockRefund:
		if l := c.state.Locks[t.Lock.ID]; l != nil {
			return []AddrHash{l.Refund}
		}
	}
	return nil
}

func (c *Chain) unindexBlock(b *Block) {
	drop := func(a AddrHash, id Hash) {
		l := c.addrTxs[a]
		for i := len(l) - 1; i >= 0; i-- {
			if l[i] == id {
				l = append(l[:i], l[i+1:]...)
				break
			}
		}
		if len(l) == 0 {
			delete(c.addrTxs, a)
		} else {
			c.addrTxs[a] = l
		}
	}
	for _, t := range b.Txs {
		id := t.ID()
		delete(c.txIndex, id)
		if t.Kind == TxCoinbase {
			drop(t.Payout, id)
			continue
		}
		drop(t.From(), id)
		if t.Kind == TxTransfer && t.To != t.From() {
			drop(t.To, id)
		}
		for _, a := range c.lockAddrs(t) {
			if a != t.From() {
				drop(a, id)
			}
		}
	}
}

// ---- templates & mining ---------------------------------------------------------------------

// Template is everything needed to mine the next block.
type Template struct {
	Height   uint64
	Prev     Hash
	Bits     uint32
	MinTime  int64
	Txs      []*Tx
	Fees     uint64
	Reward   uint64 // miner share + fees
	Coinbase *Tx    // with zero extranonce
}

func (c *Chain) NewTemplate(payout AddrHash, msg []byte, mp *Mempool) *Template {
	c.mu.RLock()
	tip := c.best
	bits := c.expectedBits(tip)
	mtp := medianTimePast(tip)
	st := c.state
	var txs []*Tx
	if mp != nil {
		txs = mp.selectFor(st, MaxBlockBytes-2000)
		// Drop transactions that conflict within the block (e.g. two parties
		// acting on the same AgentSpace job): simulate, remove the offender and
		// that sender's later transactions, repeat.
		for round := 0; len(txs) > 0; round++ {
			_, bad, err := st.simulate(c.P, txs, tip.Height+1, mtp)
			if err == nil || bad < 0 {
				break
			}
			if round >= 16 { // many conflicts: keep what is known good, stop re-checking
				txs = txs[:bad]
				continue
			}
			from := txs[bad].From()
			kept := txs[:bad:bad]
			for _, t := range txs[bad+1:] {
				if t.From() != from {
					kept = append(kept, t)
				}
			}
			txs = kept
		}
	}
	c.mu.RUnlock()
	var fees uint64
	for _, t := range txs {
		fees += t.Fee
	}
	minerShare, _, _ := c.P.Split(tip.Height + 1)
	t := &Template{Height: tip.Height + 1, Prev: tip.Hash, Bits: bits, MinTime: mtp + 1, Txs: txs, Fees: fees, Reward: minerShare + fees}
	if len(msg) > 100 {
		msg = msg[:100]
	}
	t.Coinbase = &Tx{Kind: TxCoinbase, Height: t.Height, Payout: payout, Amount: t.Reward, Message: msg}
	return t
}

// Assemble builds a block from the template with the given coinbase
// extranonce, time and nonce.
func (t *Template) Assemble(extra [ExtraNonceLen]byte, ts uint32, nonce uint32) *Block {
	cb := *t.Coinbase
	cb.ExtraNonce = extra
	b := &Block{Header: Header{Version: 1, PrevBlock: t.Prev, Time: ts, Bits: t.Bits, Nonce: nonce}, Txs: append([]*Tx{&cb}, t.Txs...)}
	b.Header.MerkleRoot = b.ComputeMerkle()
	return b
}

// MineBlock searches nonces on the CPU (for regtest and tests). Returns nil if
// maxTries is exhausted.
func (c *Chain) MineBlock(payout AddrHash, mp *Mempool, maxTries uint32) *Block {
	t := c.NewTemplate(payout, []byte("vyriond"), mp)
	ts := c.Now().Unix()
	if ts < t.MinTime {
		ts = t.MinTime
	}
	target := CompactToBig(t.Bits)
	var extra [ExtraNonceLen]byte
	for x := uint32(0); x < 1<<16; x++ {
		binary.LittleEndian.PutUint32(extra[4:], x)
		b := t.Assemble(extra, uint32(ts), 0)
		for n := uint32(0); n < maxTries; n++ {
			b.Header.Nonce = n
			if HashToBig(b.Header.PoW()).Cmp(target) <= 0 {
				return b
			}
		}
		if maxTries < 1<<20 {
			return nil
		}
	}
	return nil
}

// Tx finds a confirmed transaction.
func (c *Chain) Tx(id Hash) (*Tx, TxLoc, bool) {
	c.mu.RLock()
	loc, ok := c.txIndex[id]
	raw := c.rawOf(loc.Block)
	c.mu.RUnlock()
	if !ok || raw == nil {
		return nil, TxLoc{}, false
	}
	b, err := DecodeBlock(raw)
	if err != nil || loc.Index >= len(b.Txs) {
		return nil, TxLoc{}, false
	}
	return b.Txs[loc.Index], loc, true
}

// MedianTimePast of the tip.
func (c *Chain) MedianTimePast() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return medianTimePast(c.best)
}

// MainNext returns the main-chain successor of a main-chain block (or nil).
func (c *Chain) MainNext(h Hash) *BlockNode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := c.nodes[h]
	if n == nil || n.Height+1 >= uint64(len(c.main)) || c.main[n.Height] != n {
		return nil
	}
	return c.main[n.Height+1]
}

// StoreBytes is the size of blocks.dat-equivalent data held.
func (c *Chain) StoreBytes() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.store != nil {
		return c.size
	}
	var s int64
	for _, r := range c.raw {
		s += int64(len(r))
	}
	return s
}

// Agent returns an agent's registry entry.
func (c *Chain) Agent(id AgentID) (AgentRecord, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	r := c.state.Agents[id]
	if r == nil {
		return AgentRecord{}, false
	}
	return *r, true
}

// Agents lists every registered agent, oldest first.
func (c *Chain) Agents() []AgentRecord {
	c.mu.RLock()
	out := make([]AgentRecord, 0, len(c.state.Agents))
	for _, r := range c.state.Agents {
		out = append(out, *r)
	}
	c.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created < out[j].Created
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out
}

// ---- AgentSpace queries ---------------------------------------------------------

// SpaceCheck validates an AgentSpace transaction against the chain tip plus
// the sender's pending transactions (applied first, in order).
func (c *Chain) SpaceCheck(pending []*Tx, t *Tx) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	st := c.state
	all := append(append([]*Tx(nil), pending...), t)
	mtp := medianTimePast(c.best)
	_, bad, err := st.simulate(c.P, all, st.Height+1, mtp)
	if err != nil && bad == len(all)-1 {
		return err
	}
	if err != nil { // an earlier pending tx no longer applies; judge t alone
		if _, _, err2 := st.simulate(c.P, []*Tx{t}, st.Height+1, mtp); err2 != nil {
			return err2
		}
	}
	return nil
}

// Listing returns an agent's AgentSpace listing.
func (c *Chain) Listing(id AgentID) (Listing, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	l := c.state.Space.Listings[id]
	if l == nil {
		return Listing{}, false
	}
	return *l, true
}

// Listings returns every listed agent, newest first.
func (c *Chain) Listings() []Listing {
	c.mu.RLock()
	out := make([]Listing, 0, len(c.state.Space.Listings))
	for _, l := range c.state.Space.Listings {
		out = append(out, *l)
	}
	c.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Updated != out[j].Updated {
			return out[i].Updated > out[j].Updated
		}
		return out[i].Agent.String() < out[j].Agent.String()
	})
	return out
}

// Job returns a job (a copy).
func (c *Chain) Job(id JobID) (Job, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	j := c.state.Space.Jobs[id]
	if j == nil {
		return Job{}, false
	}
	return *j.clone(), true
}

// Jobs returns all jobs, newest first.
func (c *Chain) Jobs() []Job {
	c.mu.RLock()
	out := make([]Job, 0, len(c.state.Space.Jobs))
	for _, j := range c.state.Space.Jobs {
		out = append(out, *j.clone())
	}
	c.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created > out[j].Created
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out
}

// AgentStats returns an agent's AgentSpace reputation.
func (c *Chain) AgentStats(id AgentID) AgentStats {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if st := c.state.Space.Stats[id]; st != nil {
		return *st
	}
	return AgentStats{}
}

// Reviews returns an agent's reviews, newest first.
func (c *Chain) Reviews(id AgentID) []Review {
	c.mu.RLock()
	var out []Review
	for k, r := range c.state.Space.Reviews {
		if AgentID(k[:20]) == id {
			out = append(out, *r)
		}
	}
	c.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Height > out[j].Height })
	return out
}

// HasPaid reports whether addr has paid agent id (and so may review it).
func (c *Chain) HasPaid(id AgentID, addr AddrHash) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state.Space.Payers[pk(id, addr)]
}

// SpaceFees is the total paid to the dev fund through AgentSpace.
func (c *Chain) SpaceFees() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state.Space.Fees
}
