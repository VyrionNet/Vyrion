package gpuminer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// DeviceInfo describes an OpenCL device.
type DeviceInfo struct {
	Index        int    `json:"index"`
	Platform     string `json:"platform"`
	Name         string `json:"name"`
	Vendor       string `json:"vendor"`
	Driver       string `json:"driver"`
	Type         string `json:"type"` // gpu | cpu | accelerator
	GlobalMemMB  uint64 `json:"memory_mb"`
	MaxAllocMB   uint64 `json:"max_alloc_mb"`
	ComputeUnits uint32 `json:"compute_units"`
	ClockMHz     uint32 `json:"clock_mhz"`
	id           uintptr
}

// ListDevices returns the OpenCL GPUs (and, with allowCPU, CPU devices) in a
// stable order. The index is what Config.Devices refers to.
func ListDevices(allowCPU bool) ([]DeviceInfo, error) {
	a, err := loadCL()
	if err != nil {
		return nil, err
	}
	plats, err := a.platforms()
	if err != nil {
		return nil, err
	}
	var out []DeviceInfo
	for _, p := range plats {
		pname := a.infoString(a.GetPlatformInfo, p, clPlatformName)
		devs, err := a.devices(p, clDeviceTypeAll)
		if err != nil {
			continue
		}
		for _, d := range devs {
			t := a.infoU64(a.GetDeviceInfo, d, clDeviceType)
			typ := "gpu"
			switch {
			case t&clDeviceTypeGPU != 0:
			case t&clDeviceTypeAccelerator != 0:
				typ = "accelerator"
			case t&clDeviceTypeCPU != 0:
				if !allowCPU {
					continue
				}
				typ = "cpu"
			default:
				continue
			}
			out = append(out, DeviceInfo{
				Index: len(out), Platform: pname, id: d, Type: typ,
				Name:         a.infoString(a.GetDeviceInfo, d, clDeviceName),
				Vendor:       a.infoString(a.GetDeviceInfo, d, clDeviceVendor),
				Driver:       a.infoString(a.GetDeviceInfo, d, clDriverVersion),
				GlobalMemMB:  a.infoU64(a.GetDeviceInfo, d, clDeviceGlobalMem) >> 20,
				MaxAllocMB:   a.infoU64(a.GetDeviceInfo, d, clDeviceMaxAlloc) >> 20,
				ComputeUnits: a.infoU32(a.GetDeviceInfo, d, clDeviceMaxComputeUnits),
				ClockMHz:     a.infoU32(a.GetDeviceInfo, d, clDeviceMaxClock),
			})
		}
	}
	return out, nil
}

// Work is one block template to mine.
type Work struct {
	Header []byte   // 80 bytes; the nonce (last 4 bytes) is ignored
	Target *big.Int // block target
	Height uint64
	Submit func(nonce uint32) (accepted bool, err error)
	Stale  func() bool // true when a new template should be fetched
}

// Source hands out work for a device; it returns an error while mining
// should wait (syncing, update required, …).
type Source func(dev int, round uint32) (*Work, error)

// Config selects devices and how hard to run them.
type Config struct {
	Devices   []int  // device indices; empty = all GPUs
	Intensity string // low | balanced | max
	AllowCPU  bool   // also accept OpenCL CPU devices (testing)
	TuneFile  string // where tuning results are kept
}

type intensity struct {
	kernelMs float64 // target time of one kernel launch
	memFrac  float64 // share of GPU memory to use
	duty     float64 // share of time the GPU is busy (sleeps between launches below 1)
}

var intensities = map[string]intensity{
	"low":      {kernelMs: 50, memFrac: 0.35, duty: 0.5},
	"balanced": {kernelMs: 140, memFrac: 0.6, duty: 1},
	"max":      {kernelMs: 260, memFrac: 0.85, duty: 1},
}

// Event is one entry in the live miner feed (shown in the wallet).
type Event struct {
	Seq    uint64  `json:"seq"`
	Time   int64   `json:"t"` // unix milliseconds
	Dev    int     `json:"dev"`
	Kind   string  `json:"kind"` // start selftest tune work batch block reject hwerror wait error stop
	Nonce  uint32  `json:"nonce,omitempty"`
	Count  uint64  `json:"count,omitempty"`
	Ms     float64 `json:"ms,omitempty"`
	Hash   string  `json:"hash,omitempty"`
	Diff   float64 `json:"diff,omitempty"`
	Height uint64  `json:"height,omitempty"`
	Msg    string  `json:"msg,omitempty"`
}

// DeviceStatus is a device's live state.
type DeviceStatus struct {
	DeviceInfo
	State      string  `json:"state"` // starting selftest tuning mining waiting error stopped
	Detail     string  `json:"detail,omitempty"`
	HashRate   float64 `json:"hashrate"`
	Hashes     uint64  `json:"hashes"`
	Batches    uint64  `json:"batches"`
	KernelMs   float64 `json:"kernel_ms"`
	Threads    uint64  `json:"threads"`
	LocalSize  uint64  `json:"local_size"`
	LookupGap  int     `json:"lookup_gap"`
	MemoryMB   uint64  `json:"memory_used_mb"`
	Candidates uint64  `json:"candidates"`
	Blocks     uint64  `json:"blocks"`
	Rejected   uint64  `json:"rejected"`
	HWErrors   uint64  `json:"hw_errors"`
	BestDiff   float64 `json:"best_share_diff"`
	Nonce      uint32  `json:"nonce"`
	Height     uint64  `json:"height"`
}

// Status of the whole miner.
type Status struct {
	Running   bool           `json:"running"`
	Intensity string         `json:"intensity"`
	HashRate  float64        `json:"hashrate"`
	Blocks    uint64         `json:"blocks"`
	Devices   []DeviceStatus `json:"devices"`
	Error     string         `json:"error,omitempty"`
}

// Miner runs one worker per selected device.
type Miner struct {
	Source Source
	Log    *slog.Logger
	Shares bool // work comes from a pool: hits are shares, not blocks (labels only)

	mu      sync.Mutex
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	cfg     Config
	workers []*worker
	lastErr string

	evMu   sync.Mutex
	events []Event
	seq    uint64
}

const maxEvents = 800

func (m *Miner) emit(e Event) {
	m.evMu.Lock()
	m.seq++
	e.Seq, e.Time = m.seq, time.Now().UnixMilli()
	m.events = append(m.events, e)
	if len(m.events) > maxEvents {
		m.events = append([]Event(nil), m.events[len(m.events)-maxEvents/2:]...)
	}
	m.evMu.Unlock()
}

// Events returns events after seq (at most max), and the latest seq.
func (m *Miner) Events(since uint64, max int) ([]Event, uint64) {
	m.evMu.Lock()
	defer m.evMu.Unlock()
	i := sort.Search(len(m.events), func(i int) bool { return m.events[i].Seq > since })
	out := m.events[i:]
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return append([]Event(nil), out...), m.seq
}

// Start (re)starts mining with cfg.
func (m *Miner) Start(cfg Config) error {
	m.Stop()
	if cfg.Intensity == "" {
		cfg.Intensity = "balanced"
	}
	if _, ok := intensities[cfg.Intensity]; !ok {
		return fmt.Errorf("intensity must be low, balanced or max")
	}
	devs, err := ListDevices(cfg.AllowCPU)
	if err != nil {
		m.setErr(err.Error())
		return err
	}
	var pick []DeviceInfo
	if len(cfg.Devices) == 0 {
		pick = devs
	} else {
		for _, i := range cfg.Devices {
			if i < 0 || i >= len(devs) {
				return fmt.Errorf("no GPU with index %d (found %d)", i, len(devs))
			}
			pick = append(pick, devs[i])
		}
	}
	if len(pick) == 0 {
		err := errors.New("no OpenCL GPU found; install or update your graphics driver, or use an external miner over Stratum")
		m.setErr(err.Error())
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.cancel, m.cfg, m.lastErr = cancel, cfg, ""
	m.workers = nil
	for _, d := range pick {
		w := &worker{m: m, info: d, cfg: cfg, in: intensities[cfg.Intensity]}
		w.st = DeviceStatus{DeviceInfo: d, State: "starting"}
		m.workers = append(m.workers, w)
		m.wg.Add(1)
		go func() { defer m.wg.Done(); w.run(ctx) }()
	}
	m.mu.Unlock()
	m.Log.Info("GPU mining started", "devices", len(pick), "intensity", cfg.Intensity)
	return nil
}

func (m *Miner) setErr(s string) {
	m.mu.Lock()
	m.lastErr = s
	m.mu.Unlock()
}

// Stop stops all workers and waits for them to release their GPUs.
func (m *Miner) Stop() {
	m.mu.Lock()
	c := m.cancel
	m.cancel = nil
	m.mu.Unlock()
	if c != nil {
		c()
		m.wg.Wait()
		m.Log.Info("GPU mining stopped")
		m.emit(Event{Dev: -1, Kind: "stop", Msg: "GPU mining stopped"})
	}
}

// Running reports whether mining is on.
func (m *Miner) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cancel != nil
}

// Status snapshot.
func (m *Miner) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Running: m.cancel != nil, Intensity: m.cfg.Intensity, Error: m.lastErr, Devices: []DeviceStatus{}}
	for _, w := range m.workers {
		w.mu.Lock()
		d := w.st
		w.mu.Unlock()
		if !st.Running {
			d.State, d.HashRate = "stopped", 0
		}
		st.HashRate += d.HashRate
		st.Blocks += d.Blocks
		st.Devices = append(st.Devices, d)
	}
	return st
}

// ---- tuning cache -----------------------------------------------------------------

type tuneResult struct {
	Gap     int     `json:"gap"`
	Threads uint64  `json:"threads"`
	Local   uint64  `json:"local"`
	Rate    float64 `json:"hashrate"`
	Ms      float64 `json:"kernel_ms"`
}

var tuneMu sync.Mutex

func kernelID() string {
	s := sha256.Sum256([]byte(kernelSource))
	return hex.EncodeToString(s[:4])
}

func tuneKey(d DeviceInfo, in string) string {
	return strings.Join([]string{d.Platform, d.Name, d.Driver, fmt.Sprint(d.GlobalMemMB), in, kernelID()}, "|")
}

func loadTune(path, key string) *tuneResult {
	if path == "" {
		return nil
	}
	tuneMu.Lock()
	defer tuneMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	m := map[string]tuneResult{}
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	if r, ok := m[key]; ok && r.Gap > 0 && r.Threads > 0 {
		return &r
	}
	return nil
}

func saveTune(path, key string, r tuneResult) {
	if path == "" {
		return
	}
	tuneMu.Lock()
	defer tuneMu.Unlock()
	m := map[string]tuneResult{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	m[key] = r
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// ClearTuning forgets saved tuning so devices are re-measured on next start.
func ClearTuning(path string) error {
	tuneMu.Lock()
	defer tuneMu.Unlock()
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ---- worker -----------------------------------------------------------------------

type worker struct {
	m    *Miner
	info DeviceInfo
	cfg  Config
	in   intensity

	mu sync.Mutex
	st DeviceStatus

	d        *clDev
	vBuf     uintptr
	hdrBuf   uintptr
	midBuf   uintptr
	resBuf   uintptr
	bestBuf  uintptr
	gap      int
	threads  uint64
	local    uint64
	lastShow time.Time
}

func (w *worker) set(f func(s *DeviceStatus)) {
	w.mu.Lock()
	f(&w.st)
	w.mu.Unlock()
}

func (w *worker) state(state, detail string) {
	w.set(func(s *DeviceStatus) { s.State, s.Detail = state, detail })
}

func (w *worker) fail(err error) {
	w.state("error", err.Error())
	w.m.emit(Event{Dev: w.info.Index, Kind: "error", Msg: err.Error()})
	w.m.Log.Warn("GPU miner", "device", w.info.Name, "err", err)
}

func (w *worker) run(ctx context.Context) {
	idx := w.info.Index
	w.m.emit(Event{Dev: idx, Kind: "start", Msg: fmt.Sprintf("%s · %d MB · %d compute units", w.info.Name, w.info.GlobalMemMB, w.info.ComputeUnits)})
	a, err := loadCL()
	if err != nil {
		w.fail(err)
		return
	}
	if w.d, err = a.open(w.info.id); err != nil {
		w.fail(err)
		return
	}
	defer func() {
		w.d.close()
		w.set(func(s *DeviceStatus) { s.State, s.HashRate = "stopped", 0 })
	}()
	for _, small := range []struct {
		p    *uintptr
		size uint64
		ro   bool
	}{{&w.hdrBuf, 20 * 4, true}, {&w.midBuf, 8 * 4, true}, {&w.resBuf, 256 * 4, false}, {&w.bestBuf, 2 * 4, false}} {
		flags := uint64(clMemReadWrite)
		if small.ro {
			flags = clMemReadOnly
		}
		if *small.p, err = w.d.buffer(flags, small.size); err != nil {
			w.fail(err)
			return
		}
	}

	key := tuneKey(w.info, w.cfg.Intensity)
	tr := loadTune(w.cfg.TuneFile, key)
	if tr != nil {
		w.m.emit(Event{Dev: idx, Kind: "tune", Msg: fmt.Sprintf("saved tuning: lookup gap %d, %d threads, %.0f H/s", tr.Gap, tr.Threads, tr.Rate)})
		if err := w.setup(tr.Gap, tr.Threads); err != nil {
			tr = nil // hardware or driver changed: tune again
		}
	}
	if tr == nil {
		w.state("tuning", "measuring the best settings for this card")
		if tr, err = w.tune(ctx); err != nil {
			if ctx.Err() == nil {
				w.fail(err)
			}
			return
		}
		saveTune(w.cfg.TuneFile, key, *tr)
		if err := w.setup(tr.Gap, tr.Threads); err != nil {
			w.fail(err)
			return
		}
	}

	w.state("selftest", "checking GPU results against the CPU")
	if err := w.selfTest(); err != nil {
		w.fail(err)
		return
	}
	w.m.emit(Event{Dev: idx, Kind: "selftest", Msg: "GPU hashes match the CPU"})
	w.mine(ctx)
}

// setup builds the kernel for a lookup gap and allocates the scratchpad.
func (w *worker) setup(gap int, threads uint64) error {
	if err := w.d.build(kernelSource, fmt.Sprintf("-D LOOKUP_GAP=%d -D MAX_OUT=255", gap)); err != nil {
		return err
	}
	wgMax, mult := w.d.workGroup("search")
	local := uint64(64)
	if mult > 0 && mult > local {
		local = mult
	}
	if wgMax > 0 && local > wgMax {
		local = wgMax
	}
	if local == 0 {
		local = 1
	}
	threads = threads / local * local
	if threads == 0 {
		threads = local
	}
	if w.vBuf != 0 {
		w.d.freeBuffer(w.vBuf)
		w.vBuf = 0
	}
	var err error
	if w.vBuf, err = w.d.buffer(clMemReadWrite, threads*perItem(gap)); err != nil {
		return err
	}
	w.gap, w.threads, w.local = gap, threads, local
	w.set(func(s *DeviceStatus) {
		s.LookupGap, s.Threads, s.LocalSize, s.MemoryMB = gap, threads, local, threads*perItem(gap)>>20
	})
	return nil
}

func perItem(gap int) uint64 { return uint64((1024+gap-1)/gap) * 128 }

func (w *worker) launch(threads uint64, base uint32, thi, tlo uint32) (time.Duration, error) {
	d := w.d
	for i, b := range []uintptr{w.hdrBuf, w.midBuf} {
		if err := d.argMem("search", i, b); err != nil {
			return 0, err
		}
	}
	for i, v := range map[int]uint32{2: base, 3: thi, 4: tlo} {
		if err := d.argU32("search", i, v); err != nil {
			return 0, err
		}
	}
	for i, b := range map[int]uintptr{5: w.vBuf, 6: w.resBuf, 7: w.bestBuf} {
		if err := d.argMem("search", i, b); err != nil {
			return 0, err
		}
	}
	if err := d.write(w.resBuf, []uint32{0}); err != nil {
		return 0, err
	}
	if err := d.write(w.bestBuf, []uint32{^uint32(0), 0}); err != nil {
		return 0, err
	}
	t0 := time.Now()
	err := d.run("search", threads, w.local)
	return time.Since(t0), err
}

// tune tries lookup gaps 1, 2, 4, 8 with the most threads memory allows and a
// launch time near the intensity's target, and keeps the fastest.
func (w *worker) tune(ctx context.Context) (*tuneResult, error) {
	idx := w.info.Index
	hdr := make([]byte, 80)
	for i := range hdr {
		hdr[i] = byte(i)
	}
	hw, mid := headerWords(hdr), midstate(hdr)
	var best *tuneResult
	var lastErr error
	globalMem := w.info.GlobalMemMB << 20
	maxAlloc := w.info.MaxAllocMB << 20
	for _, gap := range []int{1, 2, 4, 8} {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		memCap := uint64(float64(globalMem) * w.in.memFrac)
		if maxAlloc > 0 && maxAlloc < memCap {
			memCap = maxAlloc
		}
		maxThreads := memCap / perItem(gap)
		if maxThreads > 1<<22 {
			maxThreads = 1 << 22
		}
		var err error
		for ; maxThreads >= 64; maxThreads /= 2 { // shrink if the allocation fails
			if err = w.setup(gap, maxThreads); err == nil {
				break
			}
			if strings.Contains(err.Error(), "kernel build failed") {
				return nil, err
			}
		}
		if err != nil {
			lastErr = err
			continue
		}
		maxThreads = w.threads
		_ = w.d.write(w.hdrBuf, hw[:])
		_ = w.d.write(w.midBuf, mid[:])
		// Start small (well under GPU watchdog limits), then scale to the target time.
		t := w.local * uint64(max(1, int(w.info.ComputeUnits))) * 2
		t = min(max(t, w.local), maxThreads)
		if _, err := w.launch(t, 0, 0, 0); err != nil { // warm-up (driver compiles lazily)
			lastErr = err
			continue
		}
		el, err := w.launch(t, 0, 0, 0)
		if err != nil {
			lastErr = err
			continue
		}
		ms := float64(el.Microseconds()) / 1000
		if ms <= 0 {
			ms = 0.01
		}
		want := uint64(float64(t) * w.in.kernelMs / ms)
		want = min(max(want/w.local*w.local, w.local), maxThreads)
		var total time.Duration
		for i := 0; i < 2; i++ {
			el, err := w.launch(want, uint32(i)*uint32(want), 0, 0)
			if err != nil {
				lastErr = err
				break
			}
			total += el
		}
		if total == 0 {
			continue
		}
		avg := total.Seconds() / 2
		r := &tuneResult{Gap: gap, Threads: want, Local: w.local, Rate: float64(want) / avg, Ms: avg * 1000}
		w.m.emit(Event{Dev: idx, Kind: "tune", Count: want, Ms: r.Ms, Msg: fmt.Sprintf("lookup gap %d: %d threads, %.1f ms → %.0f H/s", gap, want, r.Ms, r.Rate)})
		if best == nil || r.Rate > best.Rate*1.02 {
			best = r
		}
	}
	if best == nil {
		if lastErr == nil {
			lastErr = errors.New("not enough GPU memory for scrypt")
		}
		return nil, lastErr
	}
	w.m.emit(Event{Dev: idx, Kind: "tune", Msg: fmt.Sprintf("best: lookup gap %d, %d threads, %.0f H/s", best.Gap, best.Threads, best.Rate)})
	return best, nil
}

// selfTest checks 32 GPU hashes against the CPU implementation.
func (w *worker) selfTest() error {
	hdr := make([]byte, 80)
	for i := range hdr {
		hdr[i] = byte(255 - i)
	}
	hw, mid := headerWords(hdr), midstate(hdr)
	n := uint64(32)
	out, err := w.d.buffer(clMemReadWrite, n*32)
	if err != nil {
		return err
	}
	defer w.d.freeBuffer(out)
	d := w.d
	if err := d.write(w.hdrBuf, hw[:]); err != nil {
		return err
	}
	if err := d.write(w.midBuf, mid[:]); err != nil {
		return err
	}
	for i, b := range []uintptr{w.hdrBuf, w.midBuf} {
		if err := d.argMem("hashes", i, b); err != nil {
			return err
		}
	}
	const base = 7000
	if err := d.argU32("hashes", 2, base); err != nil {
		return err
	}
	if err := d.argMem("hashes", 3, w.vBuf); err != nil {
		return err
	}
	if err := d.argMem("hashes", 4, out); err != nil {
		return err
	}
	local := min(w.local, n)
	if err := d.run("hashes", n, local); err != nil {
		return err
	}
	got := make([]uint32, n*8)
	if err := d.read(out, got); err != nil {
		return err
	}
	for i := uint64(0); i < n; i++ {
		h := append([]byte{}, hdr...)
		binary.LittleEndian.PutUint32(h[76:], uint32(base+i))
		want := blockchain.PoWHash(h)
		for k := 0; k < 8; k++ {
			if binary.BigEndian.Uint32(want[k*4:]) != got[i*8+uint64(k)] {
				return fmt.Errorf("self-test failed: GPU hash for nonce %d differs from the CPU (driver bug or unstable overclock); not mining on this device", base+i)
			}
		}
	}
	return nil
}

var diff1 = new(big.Int).Lsh(big.NewInt(0xFFFF), 208)

func shareDiff(v *big.Int) float64 {
	if v.Sign() <= 0 {
		return 0
	}
	f, _ := new(big.Rat).SetFrac(diff1, v).Float64()
	return f
}

func displayHash(h [32]byte) string {
	r := make([]byte, 32)
	for i := range h {
		r[i] = h[31-i]
	}
	return hex.EncodeToString(r)
}

func (w *worker) mine(ctx context.Context) {
	idx := w.info.Index
	d := w.d
	var round uint32
	waitMsg := ""
	res := make([]uint32, 256)
	best := make([]uint32, 2)
	for ctx.Err() == nil {
		work, err := w.m.Source(idx, round)
		round++
		if err != nil || work == nil {
			msg := "waiting for work"
			if err != nil {
				msg = err.Error()
			}
			w.state("waiting", msg)
			if msg != waitMsg {
				w.m.emit(Event{Dev: idx, Kind: "wait", Msg: msg})
				waitMsg = msg
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		waitMsg = ""
		hw, mid := headerWords(work.Header), midstate(work.Header)
		if err := d.write(w.hdrBuf, hw[:]); err != nil {
			w.fail(err)
			return
		}
		if err := d.write(w.midBuf, mid[:]); err != nil {
			w.fail(err)
			return
		}
		thi, tlo := splitTarget(work.Target)
		top := uint64(thi)<<32 | uint64(tlo)
		w.set(func(s *DeviceStatus) { s.State, s.Detail, s.Height = "mining", "", work.Height })
		w.m.emit(Event{Dev: idx, Kind: "work", Height: work.Height, Diff: shareDiff(work.Target), Msg: fmt.Sprintf("new work: block %d", work.Height)})
		hdr := append([]byte{}, work.Header...)
		var base uint32
	batches:
		for ctx.Err() == nil {
			el, err := w.launch(w.threads, base, thi, tlo)
			if err != nil {
				w.fail(err)
				return
			}
			if err := d.read(w.resBuf, res); err != nil {
				w.fail(err)
				return
			}
			if err := d.read(w.bestBuf, best); err != nil {
				w.fail(err)
				return
			}
			ms := float64(el.Microseconds()) / 1000
			rate := float64(w.threads) / el.Seconds()
			if w.in.duty < 1 {
				rate *= w.in.duty
			}
			w.set(func(s *DeviceStatus) {
				s.Hashes += w.threads
				s.Batches++
				s.KernelMs = ms
				s.Nonce = base
				if s.HashRate == 0 {
					s.HashRate = rate
				} else {
					s.HashRate = 0.8*s.HashRate + 0.2*rate
				}
			})
			// Show the best hash of the batch (computed on the CPU) a few times a second.
			ev := Event{Dev: idx, Kind: "batch", Nonce: base, Count: w.threads, Ms: ms, Height: work.Height}
			if time.Since(w.lastShow) > 300*time.Millisecond && best[0] != ^uint32(0) {
				w.lastShow = time.Now()
				binary.LittleEndian.PutUint32(hdr[76:], best[1])
				ph := blockchain.PoWHash(hdr)
				v := blockchain.HashToBig(blockchain.Hash(ph))
				ev.Hash, ev.Diff, ev.Nonce = displayHash(ph), shareDiff(v), best[1]
				w.set(func(s *DeviceStatus) {
					if ev.Diff > s.BestDiff {
						s.BestDiff = ev.Diff
					}
				})
			}
			w.m.emit(ev)

			stale := false
			for i := 0; i < int(min(res[0], 255)); i++ {
				n := res[1+i]
				binary.LittleEndian.PutUint32(hdr[76:], n)
				ph := blockchain.PoWHash(hdr)
				v := blockchain.HashToBig(blockchain.Hash(ph))
				if v.Cmp(work.Target) > 0 {
					if new(big.Int).Rsh(v, 192).Uint64() > top { // the GPU claimed a hash it did not compute
						w.set(func(s *DeviceStatus) { s.HWErrors++ })
						w.m.emit(Event{Dev: idx, Kind: "hwerror", Nonce: n, Hash: displayHash(ph), Msg: "GPU result failed the CPU check"})
					}
					continue
				}
				w.set(func(s *DeviceStatus) { s.Candidates++ })
				ok, err := work.Submit(n)
				if ok {
					w.set(func(s *DeviceStatus) { s.Blocks++ })
					if w.m.Shares {
						w.m.emit(Event{Dev: idx, Kind: "block", Nonce: n, Hash: displayHash(ph), Diff: shareDiff(v), Msg: "share accepted"})
						w.m.Log.Info("share accepted", "gpu", idx, "device", w.info.Name, "diff", fmt.Sprintf("%.4g", shareDiff(v)))
					} else {
						w.m.emit(Event{Dev: idx, Kind: "block", Nonce: n, Hash: displayHash(ph), Diff: shareDiff(v), Height: work.Height, Msg: fmt.Sprintf("BLOCK FOUND at height %d", work.Height)})
						w.m.Log.Info("BLOCK FOUND (gpu miner)", "device", w.info.Name, "height", work.Height)
					}
				} else {
					msg := "block not accepted (stale)"
					if w.m.Shares {
						msg = "share not accepted"
					}
					if err != nil {
						msg = err.Error()
					}
					w.set(func(s *DeviceStatus) { s.Rejected++ })
					w.m.emit(Event{Dev: idx, Kind: "reject", Nonce: n, Hash: displayHash(ph), Height: work.Height, Msg: msg})
				}
				stale = true
				break
			}
			next := base + uint32(w.threads)
			if stale || next < base || work.Stale() {
				break batches
			}
			base = next
			if w.in.duty < 1 { // leave the GPU idle part of the time
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Duration(float64(el) * (1 - w.in.duty) / w.in.duty)):
				}
			}
		}
	}
}
