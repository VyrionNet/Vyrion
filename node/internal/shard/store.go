package shard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Source is one model of SIA's model ladder.
type Source struct {
	ID     string `json:"id"`   // short stable id, e.g. "qwen2.5-7b"
	Name   string `json:"name"` // shown to people
	URL    string `json:"url"`  // a single-file GGUF that serves HTTP range requests
	Size   int64  `json:"size"` // file size in bytes (approximate is fine)
	Params int    `json:"params_b"`
}

// Ladder is the list of models SIA can pool, smallest first. The pool runs
// the largest one its members can hold together (twice over, for spares).
// All are the same family, so answers keep the same voice as the pool grows.
var Ladder = []Source{
	{ID: "qwen2.5-3b", Name: "Qwen2.5 3B Instruct", Params: 3, Size: 1_930_000_000,
		URL: "https://huggingface.co/lmstudio-community/Qwen2.5-3B-Instruct-GGUF/resolve/main/Qwen2.5-3B-Instruct-Q4_K_M.gguf"},
	{ID: "qwen2.5-7b", Name: "Qwen2.5 7B Instruct", Params: 7, Size: 4_680_000_000,
		URL: "https://huggingface.co/lmstudio-community/Qwen2.5-7B-Instruct-GGUF/resolve/main/Qwen2.5-7B-Instruct-Q4_K_M.gguf"},
	{ID: "qwen2.5-14b", Name: "Qwen2.5 14B Instruct", Params: 14, Size: 8_990_000_000,
		URL: "https://huggingface.co/lmstudio-community/Qwen2.5-14B-Instruct-GGUF/resolve/main/Qwen2.5-14B-Instruct-Q4_K_M.gguf"},
	{ID: "qwen2.5-32b", Name: "Qwen2.5 32B Instruct", Params: 32, Size: 19_900_000_000,
		URL: "https://huggingface.co/lmstudio-community/Qwen2.5-32B-Instruct-GGUF/resolve/main/Qwen2.5-32B-Instruct-Q4_K_M.gguf"},
	{ID: "qwen2.5-72b", Name: "Qwen2.5 72B Instruct", Params: 72, Size: 47_400_000_000,
		URL: "https://huggingface.co/lmstudio-community/Qwen2.5-72B-Instruct-GGUF/resolve/main/Qwen2.5-72B-Instruct-Q4_K_M.gguf"},
}

// LoadLadder replaces the ladder from a JSON file (for private networks and tests).
func LoadLadder(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var l []Source
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	if len(l) == 0 {
		return errors.New("empty ladder")
	}
	for _, s := range l {
		if !reID.MatchString(s.ID) || !strings.HasPrefix(s.URL, "http") || s.Size <= 0 {
			return fmt.Errorf("bad ladder entry %q", s.ID)
		}
	}
	sort.Slice(l, func(a, b int) bool { return l[a].Size < l[b].Size })
	Ladder = l
	return nil
}

var reID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,40}$`)

// SourceByID finds a ladder entry.
func SourceByID(id string) (Source, bool) {
	for _, s := range Ladder {
		if s.ID == id {
			return s, true
		}
	}
	return Source{}, false
}

// Range is a byte range [Lo, Hi) of a model file.
type Range struct{ Lo, Hi int64 }

// Ranges lists the byte ranges a part needs: one per layer (so a part that
// moves keeps the layers it already has), plus the ends of the model.
func Ranges(f *File, a, b int, embed, head bool) []Range {
	group := func(ts []*TensorInfo) []Range {
		var rs []Range
		sort.Slice(ts, func(i, j int) bool { return ts[i].Offset < ts[j].Offset })
		for _, t := range ts {
			lo := int64(f.DataOffset + t.Offset)
			hi := lo + int64(t.Size)
			if n := len(rs); n > 0 && lo-rs[n-1].Hi < 1<<20 && lo >= rs[n-1].Lo {
				rs[n-1].Hi = max(rs[n-1].Hi, hi)
				continue
			}
			rs = append(rs, Range{lo, hi})
		}
		return rs
	}
	var out []Range
	for i := a; i < b; i++ {
		var ts []*TensorInfo
		for _, n := range f.LayerTensors(i) {
			ts = append(ts, f.Tensors[n])
		}
		out = append(out, group(ts)...)
	}
	var ends []*TensorInfo
	for _, t := range NeededTensors(f, 0, 0, embed, head) {
		ends = append(ends, t)
	}
	out = append(out, group(ends)...)
	sort.Slice(out, func(i, j int) bool { return out[i].Lo < out[j].Lo })
	// drop duplicates (tied embeddings)
	var uniq []Range
	for _, r := range out {
		if n := len(uniq); n > 0 && uniq[n-1] == r {
			continue
		}
		uniq = append(uniq, r)
	}
	return uniq
}

// Total is the byte count of ranges.
func Total(rs []Range) int64 {
	var n int64
	for _, r := range rs {
		n += r.Hi - r.Lo
	}
	return n
}

// Store keeps the downloaded pieces of one model file on disk, one file per
// range, and reads tensors back from them.
type Store struct {
	Dir    string
	URL    string
	Client *http.Client

	mu   sync.Mutex
	dl   sync.Mutex // one download at a time
	open map[string]*os.File
	have map[Range]bool
}

// NewStore opens (or creates) a store directory.
func NewStore(dir, url string, client *http.Client) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if client == nil {
		client = &http.Client{Timeout: 0}
	}
	s := &Store{Dir: dir, URL: url, Client: client, open: map[string]*os.File{}, have: map[Range]bool{}}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if r, ok := parseChunk(e.Name()); ok {
			if fi, err := e.Info(); err == nil && fi.Size() == r.Hi-r.Lo {
				s.have[r] = true
			}
		}
	}
	return s, nil
}

func chunkName(r Range) string { return fmt.Sprintf("r-%d-%d.bin", r.Lo, r.Hi) }

func parseChunk(n string) (Range, bool) {
	if !strings.HasPrefix(n, "r-") || !strings.HasSuffix(n, ".bin") {
		return Range{}, false
	}
	p := strings.Split(strings.TrimSuffix(strings.TrimPrefix(n, "r-"), ".bin"), "-")
	if len(p) != 2 {
		return Range{}, false
	}
	lo, e1 := strconv.ParseInt(p[0], 10, 64)
	hi, e2 := strconv.ParseInt(p[1], 10, 64)
	if e1 != nil || e2 != nil || lo < 0 || hi <= lo {
		return Range{}, false
	}
	return Range{lo, hi}, true
}

// Header downloads (or reads the saved copy of) the file's GGUF header and
// returns it with its fingerprint: the SHA-256 of the header bytes, which
// pins the model's metadata and tensor layout.
func (s *Store) Header(ctx context.Context) (*File, string, error) {
	hp := filepath.Join(s.Dir, "header.gguf")
	if b, err := os.ReadFile(hp); err == nil {
		if f, err := ReadHeader(bytes.NewReader(b)); err == nil && int(f.HeaderSize) <= len(b) {
			return f, fingerprint(b[:f.HeaderSize]), nil
		}
	}
	var buf []byte
	for n := int64(2 << 20); n <= 256<<20; n *= 4 {
		b, err := s.get(ctx, int64(len(buf)), n)
		if err != nil {
			return nil, "", err
		}
		buf = append(buf, b...)
		f, err := ReadHeader(bytes.NewReader(buf))
		if err == nil {
			buf = buf[:f.HeaderSize]
			if err := os.WriteFile(hp, buf, 0o600); err != nil {
				return nil, "", err
			}
			return f, fingerprint(buf), nil
		}
		if !strings.Contains(err.Error(), "EOF") || int64(len(b)) < n {
			return nil, "", err
		}
	}
	return nil, "", errors.New("model header too large")
}

func fingerprint(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}

// get fetches [off, off+n) (or less at the end of the file).
func (s *Store) get(ctx context.Context, off, n int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", s.URL, nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("model server: %s (range requests are required)", resp.Status)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", off)) {
		return nil, errors.New("model server sent the wrong range")
	}
	return io.ReadAll(io.LimitReader(resp.Body, n))
}

// Has reports whether every range is on disk.
func (s *Store) Has(rs []Range) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rs {
		if !s.have[r] {
			return false
		}
	}
	return true
}

// HaveBytes is how much of rs is on disk (counting partial downloads).
func (s *Store) HaveBytes(rs []Range) int64 {
	var n int64
	for _, r := range rs {
		s.mu.Lock()
		ok := s.have[r]
		s.mu.Unlock()
		if ok {
			n += r.Hi - r.Lo
		} else if fi, err := os.Stat(filepath.Join(s.Dir, chunkName(r)+".part")); err == nil {
			n += min(fi.Size(), r.Hi-r.Lo)
		}
	}
	return n
}

// Download fetches the missing ranges, resuming partial ones. progress is
// called now and then with the bytes on disk.
func (s *Store) Download(ctx context.Context, rs []Range, progress func(have, total int64)) error {
	s.dl.Lock()
	defer s.dl.Unlock()
	total := Total(rs)
	for _, r := range rs {
		s.mu.Lock()
		ok := s.have[r]
		s.mu.Unlock()
		if ok {
			continue
		}
		if err := s.fetch(ctx, r, func() {
			if progress != nil {
				progress(s.HaveBytes(rs), total)
			}
		}); err != nil {
			return err
		}
	}
	if progress != nil {
		progress(total, total)
	}
	return nil
}

func (s *Store) fetch(ctx context.Context, r Range, tick func()) error {
	part := filepath.Join(s.Dir, chunkName(r)+".part")
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	fails := 0
	for {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		have := fi.Size()
		if have >= r.Hi-r.Lo {
			break
		}
		// a stalled connection is cut after a minute without data, then resumed
		rctx, cancel := context.WithCancel(ctx)
		stall := time.AfterFunc(time.Minute, cancel)
		req, _ := http.NewRequestWithContext(rctx, "GET", s.URL, nil)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", r.Lo+have, r.Hi-1))
		resp, err := s.Client.Do(req)
		if err == nil && (resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", r.Lo+have))) {
			resp.Body.Close()
			err = fmt.Errorf("model server: %s", resp.Status)
		}
		if err == nil {
			last := time.Now()
			buf := make([]byte, 1<<20)
			for {
				n, rerr := resp.Body.Read(buf)
				stall.Reset(time.Minute)
				if n > 0 {
					want := r.Hi - r.Lo - have
					if int64(n) > want {
						n = int(want)
					}
					if _, werr := f.Write(buf[:n]); werr != nil {
						resp.Body.Close()
						stall.Stop()
						cancel()
						return werr
					}
					have += int64(n)
					fails = 0
					if time.Since(last) > 2*time.Second {
						tick()
						last = time.Now()
					}
				}
				if rerr != nil || have >= r.Hi-r.Lo {
					break
				}
			}
			resp.Body.Close()
			stall.Stop()
			cancel()
			continue
		}
		stall.Stop()
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fails++
		if fails > 6 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(fails*fails) * time.Second):
		}
	}
	f.Close()
	if err := os.Rename(part, filepath.Join(s.Dir, chunkName(r))); err != nil {
		return err
	}
	s.mu.Lock()
	s.have[r] = true
	s.mu.Unlock()
	tick()
	return nil
}

// Reader reads tensor bytes from the downloaded ranges.
func (s *Store) Reader() Reader {
	return func(off, n int64) ([]byte, error) {
		s.mu.Lock()
		var hit Range
		found := false
		for r := range s.have {
			if r.Lo <= off && off+n <= r.Hi {
				hit, found = r, true
				break
			}
		}
		var f *os.File
		var err error
		if found {
			name := chunkName(hit)
			if f = s.open[name]; f == nil {
				if f, err = os.Open(filepath.Join(s.Dir, name)); err == nil {
					s.open[name] = f
				}
			}
		}
		s.mu.Unlock()
		if !found {
			return nil, fmt.Errorf("bytes %d+%d were not downloaded", off, n)
		}
		if err != nil {
			return nil, err
		}
		b := make([]byte, n)
		if _, err := f.ReadAt(b, off-hit.Lo); err != nil {
			return nil, err
		}
		return b, nil
	}
}

// Prune deletes downloaded ranges not in keep, and closes open files.
func (s *Store) Prune(keep []Range) {
	k := map[Range]bool{}
	for _, r := range keep {
		k[r] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for n, f := range s.open {
		f.Close()
		delete(s.open, n)
	}
	for r := range s.have {
		if !k[r] {
			os.Remove(filepath.Join(s.Dir, chunkName(r)))
			delete(s.have, r)
		}
	}
	ents, _ := os.ReadDir(s.Dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".part") {
			if r, ok := parseChunk(strings.TrimSuffix(e.Name(), ".part")); ok && !k[r] {
				os.Remove(filepath.Join(s.Dir, e.Name()))
			}
		}
	}
}

// Close closes open files.
func (s *Store) Close() { s.Prune(s.keepAll()) }

func (s *Store) keepAll() []Range {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Range
	for r := range s.have {
		out = append(out, r)
	}
	return out
}
