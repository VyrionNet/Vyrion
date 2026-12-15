package aiengine

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeServer writes a llama-server stand-in: it "runs out of graphics memory"
// when asked to put layers on the GPU, and otherwise serves /health.
func fakeServer(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in")
	}
	py := `import sys,http.server
a=sys.argv[1:]
if "-ngl" in a and a[a.index("-ngl")+1]!="0":
    print("ggml_cuda: out of memory"); sys.exit(1)
p=int(a[a.index("--port")+1])
class H(http.server.BaseHTTPRequestHandler):
    def log_message(s,*x): pass
    def do_GET(s): s.send_response(200); s.end_headers(); s.wfile.write(b"{}")
http.server.HTTPServer(("127.0.0.1",p),H).serve_forever()
`
	os.MkdirAll(filepath.Join(dir, "rt"), 0o755)
	os.WriteFile(filepath.Join(dir, "rt", "fake.py"), []byte(py), 0o644)
	os.WriteFile(filepath.Join(dir, "rt", "llama-server"), []byte("#!/bin/sh\nexec python3 \"$(dirname \"$0\")/fake.py\" \"$@\"\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "model.gguf"), []byte("x"), 0o644)
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestGPUFallbackAndRestart(t *testing.T) {
	dir := t.TempDir()
	fakeServer(t, dir)
	restartDelay = 200 * time.Millisecond
	e := New(dir, fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), nil)
	e.cfg = savedConfig{Model: "x", ModelFile: filepath.Join(dir, "model.gguf"), Variant: "cuda", RuntimeDir: filepath.Join(dir, "rt"), Autostart: true}
	if err := e.Start(); err != nil {
		t.Fatalf("should fall back to the CPU: %v", err)
	}
	st := e.Status()
	if !st.Ready || st.Source != "managed" || !strings.Contains(st.Detail, "processor") {
		t.Fatalf("status %+v", st)
	}
	// It crashes later: the node restarts it by itself.
	e.mu.Lock()
	p := e.cmd.Process
	e.mu.Unlock()
	p.Kill()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if s := e.Status(); s.Ready && s.State == "running" {
			e.mu.Lock()
			restarted := e.cmd != nil && e.cmd.Process.Pid != p.Pid
			e.mu.Unlock()
			if restarted {
				e.Stop()
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("not restarted: %+v", e.Status())
}

// Status must answer at once even when looking for a server is slow.
func TestStatusDoesNotBlock(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0") // accepts but never answers
	defer ln.Close()
	e := New(t.TempDir(), "http://"+ln.Addr().String(), nil)
	_ = e.Status() // first look (synchronous, ~2 s timeout)
	e.mu.Lock()
	e.lastDetect = time.Now().Add(-time.Minute)
	e.mu.Unlock()
	t0 := time.Now()
	for i := 0; i < 20; i++ {
		_ = e.Ready()
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Fatalf("20 status calls took %v", d)
	}
}

// The server it was using (the old node's engine, after an update) goes away:
// the node starts its own.
func TestTakesOverWhenExternalServerGoes(t *testing.T) {
	dir := t.TempDir()
	fakeServer(t, dir)
	port := freePort(t)
	old := New(dir, fmt.Sprintf("http://127.0.0.1:%d", port), nil)
	old.cfg = savedConfig{Model: "x", ModelFile: filepath.Join(dir, "model.gguf"), Variant: "cpu", RuntimeDir: filepath.Join(dir, "rt"), Autostart: true}
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	e := New(dir, fmt.Sprintf("http://127.0.0.1:%d", port), nil)
	e.cfg = old.cfg
	e.Boot()
	if st := e.Status(); st.State != "external" {
		t.Fatalf("should use the running server first: %+v", st)
	}
	old.Stop() // waits until the process is gone
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		e.lastDetect = time.Time{}.Add(time.Nanosecond) // look again now
		e.mu.Unlock()
		if st := e.Status(); st.State == "running" {
			e.Stop()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("did not take over: %+v", e.Status())
}
