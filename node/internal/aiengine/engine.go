// Package aiengine runs the node's local AI: it finds an AI server that is
// already running (llama.cpp or Ollama) or installs and supervises its own
// llama.cpp server with an open-weights model, so agents think on the
// owner's own computer with no cloud service involved.
package aiengine

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/safefile"
)

// ErrNoModel: no AI server is available yet.
var ErrNoModel = errors.New("no AI model is running on this node yet: open the wallet, go to AI Agents and install the AI engine (one click)")

const OllamaURL = "http://127.0.0.1:11434"

type savedConfig struct {
	Model      string `json:"model"`
	ModelFile  string `json:"model_file"`
	Variant    string `json:"variant"`
	RuntimeDir string `json:"runtime_dir"`
	Autostart  bool   `json:"autostart"`
	CPUOnly    bool   `json:"cpu_only,omitempty"`    // never use the graphics card
	OllamaPick string `json:"ollama_pick,omitempty"` // the Ollama model the owner chose
}

// Status is shown in the wallet.
type Status struct {
	State       string        `json:"state"` // none | installing | starting | running | external | ollama | stopped | error
	Detail      string        `json:"detail"`
	Ready       bool          `json:"ready"`
	Source      string        `json:"source"` // managed | external | ollama | ""
	URL         string        `json:"url"`
	Model       string        `json:"model"`
	ModelName   string        `json:"model_name"`
	Variant     string        `json:"variant"`
	Installed   bool          `json:"installed"`
	Stage       string        `json:"stage,omitempty"`
	Done        int64         `json:"done_bytes,omitempty"`
	Total       int64         `json:"total_bytes,omitempty"`
	Progress    float64       `json:"progress,omitempty"`
	Error       string        `json:"error,omitempty"`
	LlamaTag    string        `json:"llama_release"`
	Models      []Model       `json:"models"`
	Runtimes    []RuntimeInfo `json:"runtimes"`
	OllamaModel string        `json:"ollama_model,omitempty"`
	OllamaList  []string      `json:"ollama_models,omitempty"` // chat models installed in Ollama
	Family      string        `json:"family,omitempty"`        // model family (llama, qwen, gemma, ...)
}

type RuntimeInfo struct {
	Variant string `json:"variant"`
	Label   string `json:"label"`
}

type Engine struct {
	Dir string // <datadir>/ai
	URL string // where the llama.cpp server listens, e.g. http://127.0.0.1:8080
	Log *slog.Logger

	// Test hooks: override download sources.
	RuntimeOverride *Runtime
	ModelOverride   *Model

	client     *http.Client
	mu         sync.Mutex
	cfg        savedConfig
	state      string
	detail     string
	stage      string
	done       int64
	total      int64
	errMsg     string
	cmd        *exec.Cmd
	ollama     string // model name when using Ollama
	ollamaList []string
	stopCh     chan struct{}

	restarts     []time.Time   // automatic restarts after a crash
	exitedCh     chan struct{} // closed when the managed process has exited
	lastDetect   time.Time     // when we last looked for a running AI server
	detecting    atomic.Bool
	extModel     string // the model an external server reports
	autoStarting bool
}

// detectEvery: how often Status looks for an AI server started outside the node.
// Looking needs network calls (on Windows a closed local port takes ~2 s to
// refuse), so it runs in the background and Status never waits for it.
const detectEvery = 10 * time.Second

var restartDelay = 10 * time.Second // before restarting a crashed engine

func New(dir, serverURL string, log *slog.Logger) *Engine {
	if log == nil {
		log = slog.Default()
	}
	e := &Engine{Dir: dir, URL: strings.TrimRight(serverURL, "/"), Log: log, state: "none",
		client: &http.Client{Timeout: 0}}
	_ = os.MkdirAll(dir, 0o700)
	if b, _, err := safefile.Read(filepath.Join(dir, "engine.json"), func(b []byte) error { var c any; return json.Unmarshal(b, &c) }); err == nil {
		_ = json.Unmarshal(b, &e.cfg)
	}
	return e
}

func (e *Engine) save() {
	b, _ := json.MarshalIndent(e.cfg, "", "  ")
	_ = safefile.Write(filepath.Join(e.Dir, "engine.json"), b, 0o600)
}

func (e *Engine) installed() bool {
	if e.cfg.ModelFile == "" || e.cfg.RuntimeDir == "" {
		return false
	}
	if _, err := os.Stat(e.cfg.ModelFile); err != nil {
		return false
	}
	_, err := findServer(e.cfg.RuntimeDir)
	return err == nil
}

// localPort returns the port to run the managed server on, if URL is local.
func (e *Engine) localPort() (string, bool) {
	u, err := url.Parse(e.URL)
	if err != nil {
		return "", false
	}
	h := u.Hostname()
	if h != "127.0.0.1" && h != "localhost" && h != "::1" {
		return "", false
	}
	p := u.Port()
	if p == "" {
		p = "80"
	}
	return p, true
}

func (e *Engine) healthy(base string) bool {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(base + "/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

// ollamaModels lists the chat models installed in a local Ollama and picks
// one: the owner's choice when installed, otherwise a Llama or Qwen model.
func ollamaModels(pick string) (string, []string) {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(OllamaURL + "/api/tags")
	if err != nil {
		return "", nil
	}
	defer resp.Body.Close()
	var r struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r) != nil {
		return "", nil
	}
	var list []string
	for _, m := range r.Models {
		if !strings.Contains(strings.ToLower(m.Name), "embed") {
			list = append(list, m.Name)
		}
	}
	best := ""
	for _, n := range list { // unchanged default: the last Llama/Qwen model, else the first
		l := strings.ToLower(n)
		if best == "" || strings.Contains(l, "llama") || strings.Contains(l, "qwen") {
			best = n
		}
	}
	for _, n := range list {
		if pick != "" && n == pick {
			best = n
		}
	}
	if len(list) > 50 {
		list = list[:50]
	}
	return best, list
}

// ollamaModel returns a chat model installed in a local Ollama, if any.
func ollamaModel() string { m, _ := ollamaModels(""); return m }

// SetOllamaModel chooses which installed Ollama model the node uses.
func (e *Engine) SetOllamaModel(name string) error {
	_, list := ollamaModels("")
	found := false
	for _, x := range list {
		found = found || x == name
	}
	if name != "" && !found {
		return errors.New("that model is not installed in Ollama (run: ollama pull " + name + ")")
	}
	e.mu.Lock()
	e.cfg.OllamaPick = name
	e.save()
	e.mu.Unlock()
	e.detect()
	return nil
}

// Boot detects what is available and starts the managed engine if it is installed.
func (e *Engine) Boot() {
	e.mu.Lock()
	inst, auto := e.installed(), e.cfg.Autostart
	e.mu.Unlock()
	if inst && auto {
		if err := e.Start(); err == nil {
			return
		}
	}
	e.detect()
}

// detect looks for an AI server that is already running (network calls are
// made without holding the lock).
func (e *Engine) detect() {
	e.mu.Lock()
	busy := e.cmd != nil || e.state == "installing" || e.state == "starting"
	e.mu.Unlock()
	if busy {
		return
	}
	ext := e.healthy(e.URL)
	oll, extName := "", ""
	var ollList []string
	e.mu.Lock()
	pick := e.cfg.OllamaPick
	e.mu.Unlock()
	if !ext {
		oll, ollList = ollamaModels(pick)
	} else {
		extName = serverModelName(e.URL)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lastDetect = time.Now()
	if e.cmd != nil || e.state == "installing" || e.state == "starting" {
		return
	}
	e.ollama, e.extModel, e.ollamaList = oll, extName, ollList
	wasExternal := e.state == "external"
	defer func() {
		// The server we were using went away (typically: the previous node's
		// engine, just after an update or restart). Start our own.
		if wasExternal && e.state == "stopped" && e.cfg.Autostart && !e.autoStarting {
			e.autoStarting = true
			go func() {
				_ = e.Start()
				e.mu.Lock()
				e.autoStarting = false
				e.mu.Unlock()
			}()
		}
	}()
	switch {
	case ext:
		e.state, e.detail = "external", "Using the AI server already running at "+e.URL
	case oll != "":
		e.state, e.detail = "ollama", "Using Ollama ("+oll+")"
	case e.state == "error":
		// keep the error visible until the user retries
	case e.installed():
		e.state, e.detail = "stopped", "AI engine installed but not running"
	default:
		e.state, e.detail = "none", "No AI engine yet"
	}
}

// Status refreshes detection (cheaply) and reports state.
func (e *Engine) Status() Status {
	e.mu.Lock()
	st, first, stale := e.state, e.lastDetect.IsZero(), time.Since(e.lastDetect) > detectEvery
	e.mu.Unlock()
	if (st == "none" || st == "stopped" || st == "external" || st == "ollama") && stale && e.detecting.CompareAndSwap(false, true) {
		if first {
			e.detect() // the very first status: look once so it is accurate
			e.detecting.Store(false)
		} else {
			go func() { defer e.detecting.Store(false); e.detect() }()
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Status{State: e.state, Detail: e.detail, URL: e.URL, Model: e.cfg.Model, Variant: e.cfg.Variant,
		Installed: e.installed(), Stage: e.stage, Done: e.done, Total: e.total, Error: e.errMsg,
		LlamaTag: LlamaTag, Models: Models, OllamaModel: e.ollama, OllamaList: e.ollamaList}
	if m, ok := modelByID(e.cfg.Model); ok {
		s.ModelName = m.Name
	} else if e.cfg.ModelFile != "" {
		s.ModelName = filepath.Base(e.cfg.ModelFile)
	}
	for _, r := range Runtimes() {
		s.Runtimes = append(s.Runtimes, RuntimeInfo{r.Variant, r.Label})
	}
	if e.total > 0 {
		s.Progress = float64(e.done) / float64(e.total)
	}
	switch e.state {
	case "running":
		s.Ready, s.Source = true, "managed"
	case "external":
		s.Ready, s.Source = true, "external"
		if e.extModel != "" {
			s.ModelName = e.extModel
		}
	case "ollama":
		s.Ready, s.Source = true, "ollama"
		s.ModelName = e.ollama
	}
	s.Family = Family(s.ModelName)
	return s
}

// Ready reports whether chat can be served right now.
func (e *Engine) Ready() bool { return e.Status().Ready }

// Chat implements inference.Chatter using whichever AI server is available.
func (e *Engine) Chat(ctx context.Context, msgs []inference.ChatMsg, maxTokens int) (string, error) {
	out, _, err := e.ChatUsage(ctx, msgs, maxTokens)
	return out, err
}

// model is the model server currently in use (nil if none).
func (e *Engine) model() *inference.LlamaCpp {
	st := e.Status()
	switch st.Source {
	case "managed", "external":
		return inference.NewLlamaCpp(e.URL, "")
	case "ollama":
		l := inference.NewLlamaCpp(OllamaURL, "")
		l.ChatModel = st.OllamaModel
		return l
	}
	return nil
}

// ChatUsage returns the reply with the token counts the model server reports
// (agents bill per token).
func (e *Engine) ChatUsage(ctx context.Context, msgs []inference.ChatMsg, maxTokens int) (string, inference.Usage, error) {
	if c := e.model(); c != nil {
		return c.ChatUsage(ctx, msgs, maxTokens)
	}
	return "", inference.Usage{}, ErrNoModel
}

// Tokenize counts tokens with the running model's own tokenizer (llama.cpp).
func (e *Engine) Tokenize(ctx context.Context, text string) ([]int, error) {
	if c := e.model(); c != nil && e.Status().Source != "ollama" {
		return c.Tokenize(ctx, text)
	}
	return nil, ErrNoModel
}

// ---- install ---------------------------------------------------------------

// Install downloads the llama.cpp runtime and a model in the background, then
// starts the engine. modelID "" = the recommended model; variant "" = default.
func (e *Engine) Install(modelID, variant string) error {
	var m Model
	if e.ModelOverride != nil {
		m = *e.ModelOverride
	} else {
		if modelID == "" {
			for _, x := range Models {
				if x.Default {
					modelID = x.ID
				}
			}
		}
		var ok bool
		if strings.HasPrefix(modelID, "https://") && strings.HasSuffix(strings.ToLower(strings.SplitN(modelID, "?", 2)[0]), ".gguf") {
			base := filepath.Base(strings.SplitN(modelID, "?", 2)[0])
			m, ok = Model{ID: "custom", Name: base, URL: modelID, File: base}, true
		} else if m, ok = modelByID(modelID); !ok {
			return fmt.Errorf("unknown model %q (use one of the listed models or an https URL of a .gguf file)", modelID)
		}
	}
	var rt Runtime
	if e.RuntimeOverride != nil {
		rt = *e.RuntimeOverride
	} else {
		rts := Runtimes()
		if len(rts) == 0 {
			return fmt.Errorf("no prebuilt AI engine for %s/%s: run llama.cpp or Ollama yourself and the node will use it", runtime.GOOS, runtime.GOARCH)
		}
		rt = rts[0]
		for _, r := range rts {
			if r.Variant == variant {
				rt = r
			}
		}
	}
	if _, ok := e.localPort(); !ok {
		return fmt.Errorf("modelurl %s is not on this computer; the built-in engine needs a local address like http://127.0.0.1:8080", e.URL)
	}
	e.mu.Lock()
	if e.state == "installing" {
		e.mu.Unlock()
		return errors.New("installation already in progress")
	}
	e.state, e.detail, e.errMsg = "installing", "Downloading the AI engine", ""
	e.mu.Unlock()
	go func() {
		err := e.install(m, rt)
		e.mu.Lock()
		e.stage, e.done, e.total = "", 0, 0
		if err != nil {
			e.state, e.detail, e.errMsg = "error", "Installation failed", err.Error()
			e.mu.Unlock()
			e.Log.Error("AI engine install failed", "err", err)
			return
		}
		e.mu.Unlock()
		if err := e.Start(); err != nil {
			e.Log.Error("AI engine start failed", "err", err)
		}
	}()
	return nil
}

func (e *Engine) progress(stage string, done, total int64) {
	e.mu.Lock()
	e.stage, e.done, e.total = stage, done, total
	e.detail = stage
	e.mu.Unlock()
}

func (e *Engine) install(m Model, rt Runtime) error {
	_ = e.Stop()
	rtDir := filepath.Join(e.Dir, "llama-"+LlamaTag+"-"+rt.Variant)
	if _, err := findServer(rtDir); err != nil {
		assets := append([]Asset{{URL: rt.URL, SHA256: rt.SHA256}}, rt.Extra...)
		for i, a := range assets {
			label := fmt.Sprintf("Downloading AI engine (llama.cpp %s, part %d of %d)", LlamaTag, i+1, len(assets))
			file := filepath.Join(e.Dir, filepath.Base(a.URL))
			if err := e.download(label, a.URL, file, a.SHA256, false); err != nil {
				return err
			}
			e.progress("Unpacking AI engine", 0, 0)
			if err := extract(file, rtDir); err != nil {
				return fmt.Errorf("unpacking %s: %w", filepath.Base(file), err)
			}
			_ = os.Remove(file)
		}
		if _, err := findServer(rtDir); err != nil {
			return err
		}
	}
	modelPath := filepath.Join(e.Dir, "models", m.File)
	if _, err := os.Stat(modelPath); err != nil {
		if err := os.MkdirAll(filepath.Dir(modelPath), 0o700); err != nil {
			return err
		}
		if err := e.download("Downloading AI model: "+m.Name, m.URL, modelPath, "", true); err != nil {
			return err
		}
	}
	e.mu.Lock()
	e.cfg = savedConfig{Model: m.ID, ModelFile: modelPath, Variant: rt.Variant, RuntimeDir: rtDir, Autostart: true}
	e.save()
	e.mu.Unlock()
	return nil
}

// download fetches url into dst (resuming a partial file) and verifies its
// SHA-256: against want if given, else against the hash Hugging Face
// publishes for the file (X-Linked-Etag), when useHubHash is set.
func (e *Engine) download(label, src, dst, want string, useHubHash bool) error {
	part := dst + ".part"
	var hubHash string
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 10 {
			return errors.New("too many redirects")
		}
		if r := req.Response; r != nil && hubHash == "" {
			hubHash = strings.Trim(r.Header.Get("X-Linked-Etag"), `"`)
		}
		return nil
	}}
	var have int64
	if fi, err := os.Stat(part); err == nil {
		have = fi.Size()
	}
	req, err := http.NewRequest("GET", src, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "vyriond")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not download %s (%v). Check the internet connection and try again, pick another model, or run Ollama/llama.cpp yourself", filepath.Base(dst), err)
	}
	defer resp.Body.Close()
	if hubHash == "" {
		hubHash = strings.Trim(resp.Header.Get("X-Linked-Etag"), `"`)
	}
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		have = 0
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		have, flags = 0, flags|os.O_TRUNC
		resp.Body.Close()
		_ = os.Remove(part)
		return e.download(label, src, dst, want, useHubHash)
	default:
		return fmt.Errorf("could not download %s (server said %s). Try again later or pick another model", filepath.Base(dst), resp.Status)
	}
	total := have + resp.ContentLength
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	done := have
	last := time.Time{}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return fmt.Errorf("writing %s (disk full?): %w", filepath.Base(dst), werr)
			}
			done += int64(n)
			if time.Since(last) > 300*time.Millisecond {
				e.progress(label, done, total)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return fmt.Errorf("download interrupted (it will resume next time): %w", rerr)
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	e.progress("Verifying "+filepath.Base(dst), 0, 0)
	got, err := fileSHA256(part)
	if err != nil {
		return err
	}
	if want == "" && useHubHash && len(hubHash) == 64 {
		want = hubHash
	}
	if want != "" && !strings.EqualFold(got, want) {
		_ = os.Remove(part)
		return fmt.Errorf("%s failed its checksum (got %s, expected %s); the file was deleted", filepath.Base(dst), got[:16], want[:16])
	}
	return os.Rename(part, dst)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extract unpacks a .zip or .tar.gz into dir, dropping a single top-level
// folder and refusing paths that escape dir.
func extract(archive, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	safe := func(name string) (string, bool) {
		name = filepath.FromSlash(name)
		if i := strings.IndexRune(name, filepath.Separator); i >= 0 && strings.HasPrefix(name, "llama-") {
			name = name[i+1:] // strip "llama-bNNNN/"
		}
		if name == "" {
			return "", false
		}
		p := filepath.Join(dir, name)
		if !strings.HasPrefix(p, filepath.Clean(dir)+string(filepath.Separator)) {
			return "", false
		}
		return p, true
	}
	write := func(p string, r io.Reader, mode os.FileMode) error {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, r); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	if strings.HasSuffix(archive, ".zip") {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer z.Close()
		for _, f := range z.File {
			if f.FileInfo().IsDir() {
				continue
			}
			p, ok := safe(f.Name)
			if !ok {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = write(p, rc, 0o755)
			rc.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		p, ok := safe(h.Name)
		if !ok {
			continue
		}
		switch h.Typeflag {
		case tar.TypeReg:
			if err := write(p, tr, os.FileMode(h.Mode)&0o755|0o600); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if strings.Contains(h.Linkname, "..") || filepath.IsAbs(h.Linkname) {
				continue
			}
			_ = os.Remove(p)
			if err := os.Symlink(h.Linkname, p); err != nil {
				return err
			}
		}
	}
}

func findServer(dir string) (string, error) {
	name := "llama-server"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var found string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name && found == "" {
			found = p
		}
		return nil
	})
	if found == "" {
		return "", fmt.Errorf("%s not found in %s", name, dir)
	}
	return found, nil
}

// ---- run -------------------------------------------------------------------

// Start launches the installed engine and waits until the model is loaded.
// If a GPU build crashes while loading (typically: the graphics card's memory
// is taken, e.g. by GPU mining), it retries on the CPU so agents keep working.
func (e *Engine) Start() error {
	e.mu.Lock()
	gpu := e.cfg.Variant != "" && e.cfg.Variant != "cpu" && !e.cfg.CPUOnly
	e.mu.Unlock()
	layers := 0
	if gpu {
		layers = 99
	}
	err, crashed := e.startWith(layers)
	if err != nil && crashed && layers > 0 {
		e.Log.Warn("AI engine failed to load on the graphics card; retrying on the CPU", "err", err)
		e.mu.Lock()
		e.errMsg = ""
		e.mu.Unlock()
		if err2, _ := e.startWith(0); err2 == nil {
			e.mu.Lock()
			if e.state == "running" {
				e.detail = "AI engine running on this computer's processor (the graphics card's memory was busy, for example with GPU mining)"
			}
			e.mu.Unlock()
			return nil
		} else {
			err = err2
		}
	}
	if err != nil {
		e.mu.Lock()
		if e.cmd == nil && e.state != "running" && e.state != "external" {
			e.state, e.detail, e.errMsg = "error", "The AI engine could not start", err.Error()
		}
		e.mu.Unlock()
	}
	return err
}

func (e *Engine) startWith(layers int) (err error, crashed bool) {
	e.mu.Lock()
	if e.cmd != nil {
		e.mu.Unlock()
		return nil, false
	}
	if !e.installed() {
		e.mu.Unlock()
		return errors.New("the AI engine is not installed yet"), false
	}
	port, ok := e.localPort()
	if !ok {
		e.mu.Unlock()
		return fmt.Errorf("modelurl %s is not local", e.URL), false
	}
	e.state, e.detail, e.errMsg = "starting", "Starting the AI engine", ""
	e.mu.Unlock()
	if e.healthy(e.URL) { // something (maybe our old process) already serves it
		e.mu.Lock()
		e.state, e.detail = "external", "Using the AI server already running at "+e.URL
		e.mu.Unlock()
		return nil, false
	}
	// The port may still be held by our previous process (after an update or
	// restart it can take a moment to exit, or it is still loading the model).
	free := false
	for i := 0; i < 60; i++ {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+port); err == nil {
			ln.Close()
			free = true
			break
		}
		if e.healthy(e.URL) {
			e.mu.Lock()
			e.state, e.detail = "external", "Using the AI server already running at "+e.URL
			e.mu.Unlock()
			return nil, false
		}
		time.Sleep(time.Second)
	}
	if !free {
		e.mu.Lock()
		e.state = "error"
		e.mu.Unlock()
		return fmt.Errorf("port %s is in use by another program; close it (or an old llama-server) or set modelurl= in vyrion.conf to a free port", port), false
	}
	e.mu.Lock()
	if e.cmd != nil {
		e.mu.Unlock()
		return nil, false
	}
	bin, err := findServer(e.cfg.RuntimeDir)
	if err != nil {
		e.state = "error"
		e.mu.Unlock()
		return err, false
	}
	logf, _ := os.Create(filepath.Join(e.Dir, "llama-server.log"))
	args := []string{"-m", e.cfg.ModelFile, "--host", "127.0.0.1", "--port", port, "-c", "8192",
		"--no-webui", "--alias", "vyrion-agent"}
	if layers > 0 {
		args = append(args, "-ngl", strconv.Itoa(layers))
	} else if e.cfg.Variant != "cpu" {
		args = append(args, "-ngl", "0")
	}
	threads := runtime.NumCPU() - 1
	if threads < 1 {
		threads = 1
	}
	args = append(args, "-t", strconv.Itoa(threads))
	cmd := exec.Command(bin, args...)
	cmd.Dir = filepath.Dir(bin)
	cmd.Stdout, cmd.Stderr = logf, logf
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		e.state = "error"
		e.mu.Unlock()
		if logf != nil {
			logf.Close()
		}
		return fmt.Errorf("starting AI engine: %w", err), false
	}
	e.cmd = cmd
	e.state, e.detail, e.errMsg = "starting", "Loading the AI model into memory", ""
	stop := make(chan struct{})
	e.stopCh = stop
	gone := make(chan struct{})
	e.exitedCh = gone
	e.mu.Unlock()
	e.Log.Info("AI engine starting", "model", e.cfg.ModelFile, "variant", e.cfg.Variant, "gpu_layers", layers, "port", port)

	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
		close(gone)
		if logf != nil {
			logf.Close()
		}
	}()
	go e.supervise(cmd, exited, stop)
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		cur := e.cmd
		e.mu.Unlock()
		if cur != cmd {
			return errors.New("the AI engine stopped while loading: " + e.lastLog()), true
		}
		if e.healthy(e.URL) {
			e.mu.Lock()
			if e.cmd == cmd {
				e.state, e.detail = "running", "AI engine running on this computer"
			}
			e.mu.Unlock()
			e.Log.Info("AI engine ready", "url", e.URL)
			return nil, false
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("the AI engine is taking too long to load the model"), false
}

func (e *Engine) supervise(cmd *exec.Cmd, exited chan error, stop chan struct{}) {
	select {
	case <-stop:
		return
	case err := <-exited:
		e.mu.Lock()
		wasRunning := false
		if e.cmd == cmd {
			wasRunning = e.state == "running"
			e.cmd = nil
			e.state, e.detail = "error", "The AI engine stopped unexpectedly"
			e.errMsg = fmt.Sprintf("%v: %s", err, e.lastLogLocked())
		}
		// Restart a crashed engine by itself (at most 3 times in 30 minutes).
		now := time.Now()
		var recent []time.Time
		for _, t := range e.restarts {
			if now.Sub(t) < 30*time.Minute {
				recent = append(recent, t)
			}
		}
		again := wasRunning && len(recent) < 3
		if again {
			e.restarts = append(recent, now)
		}
		e.mu.Unlock()
		e.Log.Warn("AI engine exited", "err", err, "restart", again)
		if again {
			go func() {
				time.Sleep(restartDelay)
				e.mu.Lock()
				still := e.cmd == nil && e.state == "error"
				e.mu.Unlock()
				if still {
					_ = e.Start()
				}
			}()
		}
	}
}

func (e *Engine) lastLog() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastLogLocked()
}

func (e *Engine) lastLogLocked() string {
	b, err := os.ReadFile(filepath.Join(e.Dir, "llama-server.log"))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return strings.Join(lines, " | ")
}

// Stop shuts the managed engine down (external servers are left alone).
func (e *Engine) Stop() error {
	e.mu.Lock()
	cmd := e.cmd
	e.cmd = nil
	if e.stopCh != nil {
		close(e.stopCh)
		e.stopCh = nil
	}
	if cmd != nil {
		e.state, e.detail = "stopped", "AI engine stopped"
	}
	e.mu.Unlock()
	gone := e.exitedCh
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	_ = cmd.Process.Kill()
	if gone != nil { // wait until it is really gone, so its port and memory are free
		select {
		case <-gone:
		case <-time.After(15 * time.Second):
		}
	}
	return nil
}

// SetAutostart turns starting with the node on or off.
func (e *Engine) SetAutostart(on bool) {
	e.mu.Lock()
	e.cfg.Autostart = on
	e.save()
	e.mu.Unlock()
}

// UseFile registers a GGUF model the user already has (with the installed runtime).
func (e *Engine) UseFile(path string) error {
	if !strings.HasSuffix(strings.ToLower(path), ".gguf") {
		return errors.New("choose a .gguf model file")
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	e.mu.Lock()
	e.cfg.Model, e.cfg.ModelFile = "", path
	e.save()
	running := e.cmd != nil
	e.mu.Unlock()
	if running {
		_ = e.Stop()
		return e.Start()
	}
	return nil
}

// serverModelName asks an OpenAI-compatible server which model it serves.
func serverModelName(base string) string {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(strings.TrimRight(base, "/") + "/v1/models")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var r struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&r) != nil || len(r.Data) == 0 {
		return ""
	}
	name := filepath.Base(r.Data[0].ID)
	if len(name) > 80 {
		name = name[:80]
	}
	return name
}
