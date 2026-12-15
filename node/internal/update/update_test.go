package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

type fakeGH struct {
	manifest []byte
	sig      []byte
	srv      *httptest.Server
}

func newFake(t *testing.T, priv ed25519.PrivateKey, m Manifest) *fakeGH {
	f := &fakeGH{}
	f.set(priv, m)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/x/y/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"tag_name": "v" + m.Version, "assets": []map[string]string{
			{"name": ManifestName, "browser_download_url": f.srv.URL + "/dl/" + ManifestName},
			{"name": SigName, "browser_download_url": f.srv.URL + "/dl/" + SigName}}})
	})
	mux.HandleFunc("/dl/"+ManifestName, func(w http.ResponseWriter, r *http.Request) { w.Write(f.manifest) })
	mux.HandleFunc("/dl/"+SigName, func(w http.ResponseWriter, r *http.Request) { w.Write(f.sig) })
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGH) set(priv ed25519.PrivateKey, m Manifest) {
	f.manifest, _ = json.Marshal(m)
	f.sig = []byte(hex.EncodeToString(ed25519.Sign(priv, f.manifest)))
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestCheckStates(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	plat := runtime.GOOS + "-" + runtime.GOARCH
	m := Manifest{Version: "0.8.1", Consensus: 3, Notes: "Faster sync", Assets: map[string]Asset{plat: {File: "x.tar.gz", SHA256: "00"}}}
	f := newFake(t, priv, m)
	h := uint64(100)
	u := &Updater{URL: f.srv.URL + "/repos/x/y/releases/latest", Version: "0.8.0", Consensus: 3, BuildKind: "release",
		Network: "test", Log: quiet(), Keys: []string{hex.EncodeToString(pub)}, Height: func() uint64 { return h }}
	ctx := context.Background()
	if err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if st := u.Status(); st.State != "available" || !st.CanInstall || st.Latest != "0.8.1" || u.Halted() != "" {
		t.Fatalf("optional update: %+v", st)
	}
	// Source builds get instructions, not a button.
	u.BuildKind = "source"
	u.Check(ctx)
	if st := u.Status(); st.CanInstall || !strings.Contains(st.Instructions, "git checkout v0.8.1") {
		t.Fatalf("source build: %+v", st)
	}
	u.BuildKind = "release"
	// Consensus upgrade at height 150: required, then halted at 150.
	m.Consensus, m.Required = 4, map[string]Required{"test": {Height: 150}}
	f.set(priv, m)
	u.Check(ctx)
	if st := u.Status(); st.State != "required" || st.BlocksLeft != 50 || u.Halted() != "" {
		t.Fatalf("required: %+v", st)
	}
	h = 150
	if st := u.Status(); st.State != "halted" || u.Halted() == "" {
		t.Fatalf("halted: %+v", st)
	}
	// Other networks are not affected by a testnet upgrade.
	u.Network = "main"
	if st := u.Status(); st.State != "available" || u.Halted() != "" {
		t.Fatalf("mainnet should not halt for a testnet upgrade: %+v", st)
	}
	u.Network = "test"
	// Same or older version: up to date.
	u.Version = "0.8.1"
	u.Check(ctx)
	if st := u.Status(); st.State != "up_to_date" || st.CanInstall || u.Halted() != "" {
		t.Fatalf("up to date: %+v", st)
	}
	u.Version = "0.8.0"
	// A manifest signed by someone else, or altered, is rejected.
	_, evil, _ := ed25519.GenerateKey(rand.Reader)
	f.set(evil, Manifest{Version: "9.9.9", Assets: map[string]Asset{}})
	if err := u.Check(ctx); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatalf("foreign signature accepted: %v", err)
	}
	f.set(priv, m)
	f.manifest = bytes.Replace(f.manifest, []byte("0.8.1"), []byte("0.9.9"), 1)
	if err := u.Check(ctx); err == nil {
		t.Fatal("altered manifest accepted")
	}
	if st := u.Status(); st.Latest != "0.8.1" { // last good result is kept
		t.Fatalf("lost last good check: %+v", st)
	}
}

func TestInstallRejectsBadDownloads(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	plat := runtime.GOOS + "-" + runtime.GOARCH
	payload := []byte("not the real archive")
	m := Manifest{Version: "0.8.1", Assets: map[string]Asset{plat: {File: "a.tar.gz", SHA256: strings.Repeat("ab", 32)}}}
	f := newFake(t, priv, m)
	mux := f.srv.Config.Handler.(*http.ServeMux)
	mux.HandleFunc("/dl/a.tar.gz", func(w http.ResponseWriter, r *http.Request) { w.Write(payload) })
	u := &Updater{URL: f.srv.URL + "/repos/x/y/releases/latest", Version: "0.8.0", BuildKind: "release", DataDir: t.TempDir(),
		Log: quiet(), Keys: []string{hex.EncodeToString(pub)}}
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := u.Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered download installed: %v", err)
	}
}

func TestArchivePathsAreSafe(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("x")
	tw.WriteHeader(&tar.Header{Name: "../../evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	gz.Close()
	if err := untargz(buf.Bytes(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("path traversal not refused: %v", err)
	}
}

func TestVersions(t *testing.T) {
	if cmpVersion("0.10.0", "0.9.9") != 1 || cmpVersion("1.0.0", "1.0.0") != 0 || cmpVersion("v0.7.0", "0.8.0") != -1 {
		t.Fatal("version compare")
	}
	if _, err := parseVersion("1.2"); err == nil {
		t.Fatal("bad version accepted")
	}
}

// One manifest gives each older consensus version its own deadline
// (Activations), and falls back to Required for versions it doesn't list.
func TestActivationsPerVersion(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	plat := runtime.GOOS + "-" + runtime.GOARCH
	m := Manifest{Version: "0.21.0", Consensus: 6, Assets: map[string]Asset{plat: {File: "x.tar.gz", SHA256: "00"}},
		Required:    map[string]Required{"main": {Height: 21000}},
		Activations: map[string]map[string]uint64{"main": {"4": 20000, "5": 21000, "6": 24000}}}
	f := newFake(t, priv, m)
	h := uint64(22000)
	mk := func(ver string, cons int) *Updater {
		u := &Updater{URL: f.srv.URL + "/repos/x/y/releases/latest", Version: ver, Consensus: cons, BuildKind: "release",
			Network: "main", Log: quiet(), Keys: []string{hex.EncodeToString(pub)}, Height: func() uint64 { return h }}
		if err := u.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		return u
	}
	// A consensus-5 node (0.21+ logic) gets until 24,000.
	if st := mk("0.20.9", 5).Status(); st.State != "required" || st.RequiredHeight != 24000 || st.BlocksLeft != 2000 {
		t.Fatalf("consensus 5: %+v", st)
	}
	// A consensus-4 node is past its start (21,000): halted.
	if st := mk("0.19.9", 4).Status(); st.State != "halted" || st.RequiredHeight != 21000 {
		t.Fatalf("consensus 4: %+v", st)
	}
	// A consensus-3 node: 4 started at 20,000.
	if st := mk("0.18.9", 3).Status(); st.State != "halted" || st.RequiredHeight != 20000 {
		t.Fatalf("consensus 3: %+v", st)
	}
	// A version the map doesn't list falls back to Required.
	if st := mk("0.10.0", 1).Status(); st.State != "halted" || st.RequiredHeight != 21000 {
		t.Fatalf("consensus 1: %+v", st)
	}
	// Up to date: nothing required.
	if st := mk("0.21.0", 6).Status(); st.State != "up_to_date" {
		t.Fatalf("current: %+v", st)
	}
	// Other networks unaffected.
	u := mk("0.20.9", 5)
	u.Network = "test"
	if st := u.Status(); st.State != "available" {
		t.Fatalf("testnet: %+v", st)
	}
}
