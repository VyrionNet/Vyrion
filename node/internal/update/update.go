// Package update keeps nodes on the current release.
//
// Releases are published on GitHub with a signed manifest (vyrion-update.json
// + vyrion-update.json.sig). The signature (ed25519) must come from one of the
// developer keys built into the node, so a compromised GitHub account, mirror
// or network cannot push software to everyone.
//
//   - Optional updates (no consensus change) are offered in the wallet and
//     installed with one click (or automatically, if the user opts in).
//   - Required updates (new consensus rules) pause mining and sending once
//     they take effect, until the node is updated; nothing else stops and no
//     data is touched.
//   - Installing never touches the data folder: the wallet and agents are
//     backed up first, the new binaries are verified (signed hash, then run
//     with -version), the old ones are kept for rollback, and the node
//     restarts itself.
//   - Source builds (git checkout + make) are told the commands instead.
package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ManifestName = "vyrion-update.json"
	SigName      = ManifestName + ".sig"
	maxAsset     = 200 << 20
)

// TrustedKeys are the developer release-signing public keys (hex ed25519).
// A manifest signed by any of them is accepted; rotating keys = shipping a
// release (signed by an existing key) that adds the new one.
var TrustedKeys = []string{
	"f80268a912389780a852f931852651bca2b206da462fa9fd0183682e021199af", // Vyrion release key 1 (2026-10-31)
}

// Asset is one platform's download.
type Asset struct {
	File   string `json:"file"`
	URL    string `json:"url,omitempty"` // absolute, or relative to the manifest's location
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Required describes a consensus upgrade on one network.
type Required struct {
	Height uint64 `json:"height"` // takes effect at this block height (0 = immediately)
}

// Manifest is the signed description of a release.
type Manifest struct {
	Version   string              `json:"version"`
	Released  string              `json:"released"`
	Protocol  int                 `json:"protocol"`  // node-to-node protocol
	Consensus int                 `json:"consensus"` // consensus rules version
	Notes     string              `json:"notes"`
	Required  map[string]Required `json:"required,omitempty"` // network -> consensus upgrade
	// Activations (0.21+): network -> consensus version -> the height its rules
	// start. A node on version c must update by the start of version c+1, so
	// one manifest serves nodes several versions behind. Older nodes ignore it
	// and use Required.
	Activations map[string]map[string]uint64 `json:"activations,omitempty"`
	Assets      map[string]Asset             `json:"assets"`           // "windows-amd64", "linux-amd64", ...
	Source      string                       `json:"source,omitempty"` // git tag for source builds
}

// Status is what the wallet shows.
type Status struct {
	Current        string `json:"current"`
	Latest         string `json:"latest,omitempty"`
	State          string `json:"state"` // up_to_date | available | required | halted | checking | error | disabled
	Notes          string `json:"notes,omitempty"`
	Released       string `json:"released,omitempty"`
	RequiredHeight uint64 `json:"required_height,omitempty"`
	BlocksLeft     int64  `json:"blocks_left,omitempty"`
	CanInstall     bool   `json:"can_install"` // a verified asset exists for this platform and this is a release build
	BuildKind      string `json:"build_kind"`  // release | source
	Platform       string `json:"platform"`
	Instructions   string `json:"instructions,omitempty"` // for source builds
	Checked        int64  `json:"checked,omitempty"`
	Error          string `json:"error,omitempty"`
	Installing     string `json:"installing,omitempty"` // progress text
	Repo           string `json:"repo"`
}

// Updater checks for and installs releases.
type Updater struct {
	Repo      string // "owner/name" on GitHub
	URL       string // override: a manifest URL (or a GitHub-API-compatible releases URL); for testing / mirrors
	Version   string
	Consensus int
	BuildKind string // "release" builds can self-install; "source" builds get instructions
	Network   string
	Exe       string // this program, resolved at startup
	DataDir   string
	Height    func() uint64
	Log       *slog.Logger
	Client    *http.Client
	Keys      []string // trusted keys (default TrustedKeys)
	// Restart starts the new binary and shuts this process down.
	Restart func() error
	// Off: automatic checks are turned off (updatecheck=0); manual checks still work.
	Off bool
	// FirstCheck is the delay before the first automatic check (default 20s).
	FirstCheck time.Duration

	mu       sync.Mutex
	st       Status
	manifest *Manifest
	base     string // URL the manifest was loaded from (for relative asset URLs)
	busy     bool
}

func (u *Updater) platform() string { return runtime.GOOS + "-" + runtime.GOARCH }

func (u *Updater) keys() []string {
	if len(u.Keys) > 0 {
		return u.Keys
	}
	return TrustedKeys
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

// Status returns the current update state.
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.st
	st.Current, st.BuildKind, st.Platform, st.Repo = u.Version, u.BuildKind, u.platform(), u.Repo
	if st.State == "" {
		st.State = "checking"
		if u.Off {
			st.State = "disabled"
		}
	}
	if u.manifest != nil {
		st.State, st.RequiredHeight, st.BlocksLeft = u.stateLocked(), 0, 0
		u.applyRequiredLocked(&st)
	}
	return st
}

// Halted reports whether a required update has taken effect on this network:
// mining and sending must pause until the node is updated.
func (u *Updater) Halted() string {
	st := u.Status()
	if st.State == "halted" {
		return fmt.Sprintf("Vyrion %s is required by the network (new consensus rules); update to continue mining and sending", st.Latest)
	}
	return ""
}

func (u *Updater) applyRequiredLocked(st *Status) {
	m := u.manifest
	if cmpVersion(m.Version, u.Version) <= 0 {
		return
	}
	req, ok := m.Required[u.Network]
	if m.Consensus <= u.Consensus {
		return
	}
	if h, found := m.Activations[u.Network][strconv.Itoa(u.Consensus+1)]; found {
		req, ok = Required{Height: h}, true
	}
	if !ok {
		return
	}
	st.State, st.RequiredHeight = "required", req.Height
	if u.Height != nil {
		h := u.Height()
		st.BlocksLeft = int64(req.Height) - int64(h)
		if h >= req.Height {
			st.State, st.BlocksLeft = "halted", 0
		}
	}
}

// Run checks at start (after a short delay) and every 6 hours.
func (u *Updater) Run(ctx context.Context, autoInstall bool) {
	first := u.FirstCheck
	if first <= 0 {
		first = 20 * time.Second
	}
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := u.Check(ctx); err != nil {
			u.Log.Info("update check failed", "err", err)
		} else if st := u.Status(); autoInstall && st.CanInstall && (st.State == "available" || st.State == "required" || st.State == "halted") {
			u.Log.Info("installing update automatically", "version", st.Latest)
			if err := u.Install(ctx); err != nil {
				u.Log.Warn("automatic update failed", "err", err)
			}
		}
		t.Reset(6 * time.Hour)
	}
}

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("User-Agent", "vyriond/"+u.Version)
	if strings.Contains(url, "api.github.com") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: too large", url)
	}
	return b, nil
}

// releaseURLs finds the manifest and signature URLs of the latest release.
func (u *Updater) releaseURLs(ctx context.Context) (manifest, sig, base string, err error) {
	if strings.HasSuffix(u.URL, ".json") { // direct manifest (mirror / tests)
		return u.URL, u.URL + ".sig", u.URL[:strings.LastIndex(u.URL, "/")+1], nil
	}
	api := u.URL
	if api == "" {
		api = "https://api.github.com/repos/" + u.Repo + "/releases/latest"
	}
	b, err := u.get(ctx, api, 4<<20)
	if err != nil {
		return "", "", "", err
	}
	var rel struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(b, &rel); err != nil {
		return "", "", "", err
	}
	urls := map[string]string{}
	for _, a := range rel.Assets {
		urls[a.Name] = a.URL
	}
	if urls[ManifestName] == "" || urls[SigName] == "" {
		return "", "", "", fmt.Errorf("latest release %s has no signed %s", rel.Tag, ManifestName)
	}
	m := urls[ManifestName]
	return m, urls[SigName], m[:strings.LastIndex(m, "/")+1], nil
}

// VerifyManifest checks a manifest signature against the trusted keys.
func VerifyManifest(data, sigHex []byte, keys []string) error {
	sig, err := hex.DecodeString(strings.TrimSpace(string(sigHex)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("malformed release signature")
	}
	for _, k := range keys {
		pub, err := hex.DecodeString(k)
		if err == nil && len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, data, sig) {
			return nil
		}
	}
	return errors.New("release is not signed by a Vyrion developer key")
}

// Check fetches and verifies the latest release manifest.
func (u *Updater) Check(ctx context.Context) error {
	setErr := func(err error) error {
		u.mu.Lock()
		u.st.State, u.st.Error, u.st.Checked = "error", err.Error(), time.Now().Unix()
		if u.manifest != nil { // keep the last good result visible
			u.st.State = u.stateLocked()
		}
		u.mu.Unlock()
		return err
	}
	mu, su, base, err := u.releaseURLs(ctx)
	if err != nil {
		return setErr(err)
	}
	data, err := u.get(ctx, mu, 1<<20)
	if err != nil {
		return setErr(err)
	}
	sig, err := u.get(ctx, su, 4096)
	if err != nil {
		return setErr(err)
	}
	if err := VerifyManifest(data, sig, u.keys()); err != nil {
		return setErr(err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return setErr(fmt.Errorf("bad manifest: %w", err))
	}
	if _, err := parseVersion(m.Version); err != nil {
		return setErr(err)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.manifest, u.base = &m, base
	u.st = Status{Latest: m.Version, Notes: m.Notes, Released: m.Released, Checked: time.Now().Unix()}
	u.st.State = u.stateLocked()
	asset, has := m.Assets[u.platform()]
	u.st.CanInstall = has && u.BuildKind == "release" && u.st.State != "up_to_date"
	if u.st.CanInstall && u.Exe != "" {
		if dir := filepath.Dir(u.Exe); writable(dir) != nil {
			// e.g. a systemd service with binaries in /usr/local/bin: update by hand.
			u.st.CanInstall = false
			dl := asset.URL
			if dl == "" {
				dl = base + asset.File
			}
			u.st.Instructions = fmt.Sprintf("This node cannot replace its own program files in %s (installed as a system service or by an administrator). Update it by hand:\n  curl -LO %s\n  sha256sum %s   # must be %s\n  tar xzf %s\n  sudo install -m 0755 %s/vyriond %s/vyrion-cli %s/\n  sudo systemctl restart vyriond\nYour data folder and wallet are not touched.",
				dir, dl, asset.File, asset.SHA256, asset.File, strings.TrimSuffix(strings.TrimSuffix(asset.File, ".tar.gz"), ".zip"), strings.TrimSuffix(strings.TrimSuffix(asset.File, ".tar.gz"), ".zip"), dir)
		}
	}
	if u.BuildKind != "release" && u.st.State != "up_to_date" {
		tag := m.Source
		if tag == "" {
			tag = "v" + m.Version
		}
		u.st.Instructions = fmt.Sprintf("This node was built from source. Update it with:\n  git fetch --tags && git checkout %s\n  cd node && make build\nthen restart the node (your data folder is not affected).", tag)
	}
	return nil
}

func (u *Updater) stateLocked() string {
	if u.manifest == nil || cmpVersion(u.manifest.Version, u.Version) <= 0 {
		return "up_to_date"
	}
	_, act := u.manifest.Activations[u.Network][strconv.Itoa(u.Consensus+1)]
	if _, ok := u.manifest.Required[u.Network]; (ok || act) && u.manifest.Consensus > u.Consensus {
		return "required"
	}
	return "available"
}

func (u *Updater) progress(s string) {
	u.mu.Lock()
	u.st.Installing = s
	u.mu.Unlock()
	if s != "" {
		u.Log.Info("update", "step", s)
	}
}

// Install downloads, verifies and installs the latest release, then restarts.
func (u *Updater) Install(ctx context.Context) (err error) {
	u.mu.Lock()
	if u.busy {
		u.mu.Unlock()
		return errors.New("an update is already being installed")
	}
	m := u.manifest
	base := u.base
	u.busy = true
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		u.busy = false
		if err != nil {
			u.st.Installing, u.st.Error = "", "update failed: "+err.Error()
		}
		u.mu.Unlock()
	}()
	if m == nil || cmpVersion(m.Version, u.Version) <= 0 {
		return errors.New("no newer version to install")
	}
	if u.BuildKind != "release" {
		return errors.New("this node was built from source: update it with git (see instructions)")
	}
	asset, ok := m.Assets[u.platform()]
	if !ok {
		return fmt.Errorf("release %s has no build for %s", m.Version, u.platform())
	}
	exe := u.Exe
	if exe == "" {
		if exe, err = os.Executable(); err != nil {
			return err
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return err
		}
	}
	binDir := filepath.Dir(exe)
	if err := writable(binDir); err != nil {
		return fmt.Errorf("cannot write to %s (%v); update with administrator rights or reinstall", binDir, err)
	}

	// 1. Download and verify against the signed manifest.
	u.progress("downloading " + asset.File)
	url := asset.URL
	if url == "" {
		url = asset.File
	}
	if !strings.Contains(url, "://") {
		url = base + url
	}
	data, err := u.get(ctx, url, maxAsset)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), asset.SHA256) {
		return errors.New("download does not match the signed checksum; not installed")
	}

	// 2. Unpack into the data folder's staging area.
	u.progress("unpacking")
	stage := filepath.Join(u.DataDir, "updates", m.Version)
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	if strings.HasSuffix(asset.File, ".zip") {
		err = unzip(data, stage)
	} else {
		err = untargz(data, stage)
	}
	if err != nil {
		return fmt.Errorf("unpacking: %w", err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	names := []string{"vyriond" + ext, "vyrion-cli" + ext}
	if runtime.GOOS == "windows" {
		names = append(names, "vyriond-bg.exe")
	}
	// optional: the standalone GPU miner (Linux and Windows archives from
	// 0.22.4); installed next to the node when the archive has it
	names = append(names, "vyrion-gpuminer"+ext)
	found := map[string]string{}
	_ = filepath.Walk(stage, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			for _, n := range names {
				if fi.Name() == n {
					found[n] = p
				}
			}
		}
		return nil
	})
	if found["vyriond"+ext] == "" || found["vyrion-cli"+ext] == "" {
		return errors.New("the release archive is missing vyriond or vyrion-cli")
	}

	// 3. The new daemon must run and report the expected version.
	u.progress("testing the new version")
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	vc := exec.CommandContext(tctx, found["vyriond"+ext], "-version")
	hideWindow(vc)
	out, err := vc.CombinedOutput()
	cancel()
	if err != nil || !strings.Contains(string(out), "v"+m.Version) {
		return fmt.Errorf("the new version did not start correctly (%v: %s); not installed", err, strings.TrimSpace(string(out)))
	}

	// 4. Back up the wallet and agents (never modified by updates, but be safe).
	u.progress("backing up wallet")
	if err := backup(u.DataDir, u.Version); err != nil {
		return fmt.Errorf("backup failed, update cancelled: %w", err)
	}

	// 5. Swap binaries: current -> .old (kept for rollback), new -> current.
	u.progress("installing")
	var swapped []string
	rollback := func() {
		for _, n := range swapped {
			dst := filepath.Join(binDir, n)
			_ = os.Remove(dst)
			_ = os.Rename(dst+".old", dst)
		}
	}
	for _, n := range names {
		src := found[n]
		if src == "" {
			continue
		}
		dst := filepath.Join(binDir, n)
		_ = os.Remove(dst + ".old")
		if _, err := os.Stat(dst); err == nil {
			if err := os.Rename(dst, dst+".old"); err != nil { // works for running programs on Windows too
				rollback()
				return fmt.Errorf("could not replace %s: %w", n, err)
			}
		}
		if err := moveFile(src, dst); err != nil {
			_ = os.Rename(dst+".old", dst)
			rollback()
			return fmt.Errorf("could not install %s: %w", n, err)
		}
		swapped = append(swapped, n)
	}
	_ = os.WriteFile(filepath.Join(u.DataDir, "updates", "last-update.json"),
		[]byte(fmt.Sprintf(`{"from":%q,"to":%q,"time":%q,"bin":%q}`, u.Version, m.Version, time.Now().Format(time.RFC3339), binDir)), 0o600)
	_ = os.RemoveAll(stage)
	u.progress("restarting with " + m.Version)
	u.Log.Info("update installed", "from", u.Version, "to", m.Version, "bin", binDir)
	if u.Restart != nil {
		return u.Restart()
	}
	return nil
}

// Rollback restores the binaries kept from before the last update.
func Rollback() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	dir := filepath.Dir(exe)
	n := 0
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".old") {
			continue
		}
		cur := filepath.Join(dir, strings.TrimSuffix(e.Name(), ".old"))
		_ = os.Rename(cur, cur+".rolledback")
		if err := os.Rename(filepath.Join(dir, e.Name()), cur); err != nil {
			return err
		}
		n++
	}
	if n == 0 {
		return errors.New("no previous version kept to roll back to")
	}
	return nil
}

// ---- helpers --------------------------------------------------------------------

func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".vyrion-write-test-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src) // different volume: copy
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// backup copies wallet and agent files to <datadir>/backups/<date>-before-<ver>/.
func backup(dataDir, ver string) error {
	dir := filepath.Join(dataDir, "backups", time.Now().Format("2006-01-02-150405")+"-before-update-from-"+ver)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, n := range []string{"wallet.dat", "agents.json", "vyrion.conf", "node.key", "relay.json"} {
		b, err := os.ReadFile(filepath.Join(dataDir, n))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func safeJoin(root, name string) (string, error) {
	p := filepath.Join(root, filepath.FromSlash(name))
	if !strings.HasPrefix(p, filepath.Clean(root)+string(os.PathSeparator)) {
		return "", fmt.Errorf("unsafe path in archive: %s", name)
	}
	return p, nil
}

func unzip(data []byte, dst string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		p, err := safeJoin(dst, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(p, 0o700)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeFile(p, io.LimitReader(rc, maxAsset), 0o755)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func untargz(data []byte, dst string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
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
		p, err := safeJoin(dst, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(p, 0o700)
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return err
			}
			if err := writeFile(p, io.LimitReader(tr, maxAsset), 0o755); err != nil {
				return err
			}
		}
	}
}

func writeFile(p string, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ---- versions -------------------------------------------------------------------

func parseVersion(v string) ([3]int, error) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(parts) != 3 {
		return out, fmt.Errorf("bad version %q", v)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, fmt.Errorf("bad version %q", v)
		}
		out[i] = n
	}
	return out, nil
}

// cmpVersion compares two "x.y.z" versions (-1, 0, 1).
func cmpVersion(a, b string) int {
	va, _ := parseVersion(a)
	vb, _ := parseVersion(b)
	for i := 0; i < 3; i++ {
		if va[i] != vb[i] {
			if va[i] < vb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}
