package aiengine

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/inference"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestExtractRefusesPathEscape(t *testing.T) {
	dir := t.TempDir()
	zp := filepath.Join(dir, "evil.zip")
	f, _ := os.Create(zp)
	zw := zip.NewWriter(f)
	w, _ := zw.Create("../../escape.txt")
	w.Write([]byte("x"))
	w2, _ := zw.Create("ok.txt")
	w2.Write([]byte("y"))
	zw.Close()
	f.Close()
	out := filepath.Join(dir, "out")
	if err := extract(zp, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
		t.Fatal("zip slip: file written outside the target folder")
	}
	if _, err := os.Stat(filepath.Join(out, "ok.txt")); err != nil {
		t.Fatal("normal file missing")
	}
}

func TestDownloadChecksumAndResume(t *testing.T) {
	payload := []byte(strings.Repeat("vyrion-model-bytes ", 5000))
	sum := sha256.Sum256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Linked-Etag", `"`+hex.EncodeToString(sum[:])+`"`)
		http.ServeContent(w, r, "m.gguf", time.Now(), strings.NewReader(string(payload)))
	}))
	defer srv.Close()
	e := New(t.TempDir(), "http://127.0.0.1:1", quiet())
	dst := filepath.Join(e.Dir, "m.gguf")
	// partial file from an interrupted download
	os.WriteFile(dst+".part", payload[:1000], 0o600)
	if err := e.download("test", srv.URL, dst, "", true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != string(payload) {
		t.Fatal("resumed download corrupted")
	}
	// wrong pinned hash must be refused and the file removed
	if err := e.download("test", srv.URL, dst+"2", strings.Repeat("0", 64), false); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("checksum mismatch not detected: %v", err)
	}
	if _, err := os.Stat(dst + "2"); err == nil {
		t.Fatal("bad file kept")
	}
}

func TestNoModelError(t *testing.T) {
	e := New(t.TempDir(), "http://127.0.0.1:1", quiet())
	if _, err := e.Chat(context.Background(), []inference.ChatMsg{{Role: "user", Content: "hi"}}, 8); err != ErrNoModel {
		t.Fatalf("want ErrNoModel, got %v", err)
	}
}

// TestInstallAndChatRealLlama installs the real pinned llama.cpp build and a
// small GGUF model through the full download/verify/unpack/start path, then
// chats. Set LLAMA_TARBALL (llama-<tag>-bin-ubuntu-x64.tar.gz) and LLAMA_GGUF.
func TestInstallAndChatRealLlama(t *testing.T) {
	tarball, gguf := os.Getenv("LLAMA_TARBALL"), os.Getenv("LLAMA_GGUF")
	if tarball == "" || gguf == "" {
		t.Skip("set LLAMA_TARBALL and LLAMA_GGUF")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/rt.tar.gz", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, tarball) })
	mux.HandleFunc("/model.gguf", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, gguf) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	sum, _ := fileSHA256(tarball)

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	e := New(t.TempDir(), "http://127.0.0.1:"+itoa(port), quiet())
	e.RuntimeOverride = &Runtime{Variant: "cpu", URL: srv.URL + "/rt.tar.gz", SHA256: sum}
	e.ModelOverride = &Model{ID: "test", Name: "Test", URL: srv.URL + "/model.gguf", File: "test.gguf"}
	if err := e.Install("", ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		st := e.Status()
		if st.Ready || st.State == "error" {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	st := e.Status()
	if !st.Ready || st.Source != "managed" {
		t.Fatalf("engine not running: %+v", st)
	}
	out, err := e.Chat(context.Background(), []inference.ChatMsg{{Role: "user", Content: "hello"}}, 8)
	if err != nil || out == "" {
		t.Fatalf("chat: %q %v", out, err)
	}
	t.Logf("reply from local llama.cpp: %q", out)
	// verifiable-inference path used by Proof-of-Inference miners
	toks, err := inference.NewLlamaCpp(e.URL, "test").Generate(context.Background(), "hello", 4)
	if err != nil || len(toks) == 0 {
		t.Fatalf("generate: %v", err)
	}
	e.Stop()
	time.Sleep(300 * time.Millisecond)
	if e.Status().Ready {
		t.Fatal("still running after Stop")
	}
	// restart from the saved install (what happens when the node restarts)
	e2 := New(e.Dir, e.URL, quiet())
	e2.Boot()
	if !e2.Status().Ready {
		t.Fatalf("not restarted on boot: %+v", e2.Status())
	}
	e2.Stop()
}

func itoa(n int) string {
	b := []byte{}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
