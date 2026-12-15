package shard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreDownloadAndLoad(t *testing.T) {
	src := os.Getenv("SHARD_REF")
	if src == "" {
		t.Skip("SHARD_REF not set")
	}
	path := filepath.Join(src, "llama-gqa-Q4_K_M.gguf")
	var served int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _ := os.Open(path)
		defer f.Close()
		fi, _ := f.Stat()
		cw := &countW{w: w}
		http.ServeContent(cw, r, "m.gguf", fi.ModTime(), f)
		served += cw.n
	}))
	defer srv.Close()
	dir := t.TempDir()
	st, err := NewStore(dir, srv.URL+"/m.gguf", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	f, fp, err := st.Header(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := ConfigOf(f)
	rs := Ranges(f, 1, 3, false, true)
	if err := st.Download(context.Background(), rs, nil); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	t.Logf("layers 1-3 + head of %d: downloaded %d of %d bytes (fp %s)", cfg.Layers, served, fi.Size(), fp)
	if served > (2<<20)+Total(rs) || Total(rs) >= fi.Size()-int64(f.DataOffset) {
		t.Fatalf("downloaded too much: %d (needed %d)", served, Total(rs))
	}
	m, err := Load(f, st.Reader(), 1, 3, false, true)
	if err != nil {
		t.Fatal(err)
	}
	// same as loading from the full file
	fh, _ := os.Open(path)
	defer fh.Close()
	full, _ := Load(f, func(off, n int64) ([]byte, error) { b := make([]byte, n); _, err := fh.ReadAt(b, off); return b, err }, 1, 3, false, true)
	x := [][]float32{make([]float32, cfg.Embd)}
	for i := range x[0] {
		x[0][i] = float32(i%7) * 0.1
	}
	a, _ := m.NewSession(8).Forward(0, x)
	b, _ := full.NewSession(8).Forward(0, x)
	for i := range a[0] {
		if a[0][i] != b[0][i] {
			t.Fatal("different results")
		}
	}
	// a fresh store finds the pieces on disk
	st2, _ := NewStore(dir, srv.URL+"/m.gguf", srv.Client())
	if !st2.Has(rs) {
		t.Fatal("pieces not found again")
	}
	st2.Prune(rs[:1])
	if st2.Has(rs) {
		t.Fatal("prune did nothing")
	}
}

type countW struct {
	w http.ResponseWriter
	n int64
}

func (c *countW) Header() http.Header         { return c.w.Header() }
func (c *countW) WriteHeader(code int)        { c.w.WriteHeader(code) }
func (c *countW) Write(b []byte) (int, error) { n, err := c.w.Write(b); c.n += int64(n); return n, err }
