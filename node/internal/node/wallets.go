package node

// Extra wallets: besides the default wallet (datadir/wallet.dat, which keeps
// the node's identity, AI agents and mining defaults), the user can open other
// wallet files (e.g. a mining or liquidity wallet from another data folder)
// and switch between them in the wallet UI to see balances, receive and send.
// The list is kept in datadir/wallets.json and reopened on start; a wallet
// that can't be opened is shown with the reason and never stops the node.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/safefile"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

const walletsFile = "wallets.json"

// ErrFolderInUse is returned by WalletSet.Lock when a running node owns the folder.
var ErrFolderInUse = errors.New("folder in use by a running Vyrion node")

type extraWallet struct {
	ID     string
	Name   string
	Path   string
	W      *wallet.Wallet
	Err    string
	unlock func()
}

// WalletSet holds the extra wallets.
type WalletSet struct {
	DataDir string
	Version byte // address version of this network
	Default *wallet.Wallet
	// Lock takes the "node running" lock of a data folder (path of its
	// vyriond.lock), so a node can't start on a folder whose wallet is open
	// here (two programs writing one wallet file would lose changes).
	Lock func(lockPath string) (func(), error)
	// MethodsFor returns the wallet methods acting on w.
	MethodsFor func(w *wallet.Wallet) map[string]rpc.Method
	// Summary returns balance info for w (for the wallet picker).
	Summary func(w *wallet.Wallet) map[string]any
	Log     *slog.Logger

	mu   sync.Mutex
	list []*extraWallet
}

type walletsFileFormat struct {
	Wallets []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"wallets"`
}

func walletID(path string) string {
	h := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(path))))
	return hex.EncodeToString(h[:6])
}

// Load reopens the saved list (errors are kept per wallet, never returned).
func (ws *WalletSet) Load() {
	b, _, err := safefile.Read(filepath.Join(ws.DataDir, walletsFile), func(b []byte) error {
		return json.Unmarshal(b, &walletsFileFormat{})
	})
	if err != nil {
		return
	}
	var f walletsFileFormat
	_ = json.Unmarshal(b, &f)
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for _, e := range f.Wallets {
		x := &extraWallet{ID: walletID(e.Path), Name: e.Name, Path: e.Path}
		if err := ws.openLocked(x); err != nil {
			x.Err = err.Error()
			if ws.Log != nil {
				ws.Log.Warn("could not open saved wallet", "name", e.Name, "path", e.Path, "err", err)
			}
		}
		ws.list = append(ws.list, x)
	}
}

func (ws *WalletSet) saveLocked() error {
	var f walletsFileFormat
	for _, x := range ws.list {
		f.Wallets = append(f.Wallets, struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}{x.Name, x.Path})
	}
	b, _ := json.MarshalIndent(f, "", "  ")
	return safefile.Write(filepath.Join(ws.DataDir, walletsFile), b, 0o600)
}

// looksLikeDataDir: a folder a Vyrion node runs in (so it has a node lock).
func looksLikeDataDir(dir string) bool {
	for _, n := range []string{"vyrion.conf", "vyriond.lock", "vyriond.pid", "debug.log"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			return true
		}
	}
	m, _ := filepath.Glob(filepath.Join(dir, "blocks-*"))
	return len(m) > 0
}

func samePath(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	if err1 == nil && err2 == nil {
		return os.SameFile(sa, sb)
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// openLocked opens x.Path (taking the folder's node lock when it is a data
// folder) and checks it isn't the default or an already open wallet.
func (ws *WalletSet) openLocked(x *extraWallet) error {
	if ws.Default != nil && samePath(x.Path, ws.Default.Path()) {
		return errors.New("that is the default wallet of this node (it is always open)")
	}
	if _, err := os.Stat(x.Path); err != nil {
		return fmt.Errorf("no wallet file at %s", x.Path)
	}
	dir := filepath.Dir(x.Path)
	var unlock func()
	if ws.Lock != nil && looksLikeDataDir(dir) {
		u, err := ws.Lock(filepath.Join(dir, "vyriond.lock"))
		if err != nil {
			if errors.Is(err, ErrFolderInUse) {
				return fmt.Errorf("a Vyrion node is running with the folder %s - stop that node first (two programs must not use one wallet file at the same time)", dir)
			}
			return err
		}
		unlock = u
	}
	w, err := wallet.OpenFile(x.Path)
	if err != nil {
		if unlock != nil {
			unlock()
		}
		return err
	}
	w.SetNetwork(ws.Version)
	pub := string(w.PublicKey())
	dup := ws.Default != nil && string(ws.Default.PublicKey()) == pub
	for _, o := range ws.list {
		if o != x && o.W != nil && string(o.W.PublicKey()) == pub {
			dup = true
		}
	}
	if dup {
		if unlock != nil {
			unlock()
		}
		return errors.New("this wallet is already open (same keys)")
	}
	x.W, x.unlock, x.Err = w, unlock, ""
	return nil
}

func cleanName(s, fallback string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	if s == "" {
		return fallback
	}
	return s
}

// Add opens an existing wallet file (or a data folder containing wallet.dat).
func (ws *WalletSet) Add(path, name string) (string, error) {
	path = strings.Trim(strings.TrimSpace(path), `"`)
	if path == "" {
		return "", errors.New("give the path of a wallet file (wallet.dat) or of its data folder")
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		path = filepath.Join(path, wallet.FileName)
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for _, o := range ws.list {
		if samePath(o.Path, path) {
			return "", errors.New("this wallet is already in the list")
		}
	}
	if len(ws.list) >= 32 {
		return "", errors.New("at most 32 extra wallets")
	}
	def := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if strings.EqualFold(filepath.Base(path), wallet.FileName) {
		def = filepath.Base(filepath.Dir(path))
	}
	x := &extraWallet{ID: walletID(path), Name: cleanName(name, def), Path: path}
	if err := ws.openLocked(x); err != nil {
		return "", err
	}
	ws.list = append(ws.list, x)
	if err := ws.saveLocked(); err != nil {
		return x.ID, fmt.Errorf("opened, but the list could not be saved: %w", err)
	}
	return x.ID, nil
}

var slugRe = regexp.MustCompile(`[^a-z0-9-]+`)

// Create makes a new wallet in datadir/wallets/<name>/wallet.dat and opens it.
func (ws *WalletSet) Create(name string) (string, error) {
	name = cleanName(name, "")
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if slug == "" {
		return "", errors.New("give the new wallet a name")
	}
	dir := filepath.Join(ws.DataDir, "wallets", slug)
	if _, err := os.Stat(filepath.Join(dir, wallet.FileName)); err == nil {
		return "", fmt.Errorf("a wallet named %q already exists (%s)", name, dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if _, _, err := wallet.Open(dir); err != nil {
		return "", err
	}
	return ws.Add(filepath.Join(dir, wallet.FileName), name)
}

// Remove closes a wallet and takes it off the list (the file is kept).
func (ws *WalletSet) Remove(id string) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for i, x := range ws.list {
		if x.ID == id {
			if x.unlock != nil {
				x.unlock()
			}
			ws.list = append(ws.list[:i], ws.list[i+1:]...)
			return ws.saveLocked()
		}
	}
	return errors.New("no such wallet")
}

// Get returns an open extra wallet.
func (ws *WalletSet) Get(id string) (*wallet.Wallet, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for _, x := range ws.list {
		if x.ID == id {
			if x.W == nil {
				return nil, errors.New("this wallet is not open: " + x.Err)
			}
			return x.W, nil
		}
	}
	return nil, errors.New("no such wallet (it may have been removed)")
}

// Retry tries to open a wallet that failed earlier (e.g. its node was running).
func (ws *WalletSet) Retry(id string) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for _, x := range ws.list {
		if x.ID == id {
			if x.W != nil {
				return nil
			}
			err := ws.openLocked(x)
			if err != nil {
				x.Err = err.Error()
			}
			return err
		}
	}
	return errors.New("no such wallet")
}

// Close releases folder locks (node shutdown).
func (ws *WalletSet) Close() {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for _, x := range ws.list {
		if x.unlock != nil {
			x.unlock()
			x.unlock = nil
		}
	}
}

func (ws *WalletSet) entry(id, name, path string, w *wallet.Wallet, errText string, isDefault bool) map[string]any {
	e := map[string]any{"id": id, "name": name, "path": path, "default": isDefault, "open": w != nil}
	if errText != "" {
		e["error"] = errText
	}
	if w != nil {
		info := w.Info()
		e["address"], e["encrypted"], e["locked"] = w.DefaultAddress(), info.Encrypted, info.Locked
		if ws.Summary != nil {
			for k, v := range ws.Summary(w) {
				e[k] = v
			}
		}
	}
	return e
}

// Methods are the RPC methods for managing and using extra wallets.
func (ws *WalletSet) Methods() map[string]rpc.Method {
	m := map[string]rpc.Method{}
	add := func(name, help string, fn func(p []json.RawMessage) (any, error)) {
		m[name] = rpc.Method{Help: help, Fn: fn}
	}
	walletMethodNames := func() []string {
		var names []string
		if ws.MethodsFor != nil {
			for k := range ws.MethodsFor(ws.Default) {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		return names
	}
	add("listwallets", "The default wallet and the other wallet files opened in this node.", func(p []json.RawMessage) (any, error) {
		out := []map[string]any{ws.entry("default", "Default wallet", ws.Default.Path(), ws.Default, "", true)}
		ws.mu.Lock()
		list := append([]*extraWallet(nil), ws.list...)
		ws.mu.Unlock()
		for _, x := range list {
			out = append(out, ws.entry(x.ID, x.Name, x.Path, x.W, x.Err, false))
		}
		return map[string]any{"wallets": out, "wallet_methods": walletMethodNames()}, nil
	})
	add("loadwallet", "loadwallet \"path\" ( \"name\" )\nOpen another wallet file (wallet.dat or its data folder) next to the default wallet.", func(p []json.RawMessage) (any, error) {
		path, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		name, _ := rpc.String(p, 1, "", false)
		id, err := ws.Add(path, name)
		if err != nil && id == "" {
			return nil, err
		}
		return map[string]any{"id": id}, err
	})
	add("createwallet", "createwallet \"name\"\nMake a new wallet (in the data folder's wallets/ folder) and open it. Back it up!", func(p []json.RawMessage) (any, error) {
		name, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		id, err := ws.Create(name)
		if err != nil && id == "" {
			return nil, err
		}
		return map[string]any{"id": id}, err
	})
	add("unloadwallet", "unloadwallet \"id\"\nClose an extra wallet and remove it from the list (the file is not deleted).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		return nil, ws.Remove(id)
	})
	add("retrywallet", "retrywallet \"id\"\nTry again to open a wallet that could not be opened.", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		return nil, ws.Retry(id)
	})
	add("walletrun", "walletrun \"id\" \"method\" ( params... )\nRun a wallet method (getbalance, sendtoaddress, listtransactions, ...) on another opened wallet.", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		method, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		w, err := ws.Get(id)
		if err != nil {
			return nil, err
		}
		if ws.MethodsFor == nil {
			return nil, errors.New("not available")
		}
		fn, ok := ws.MethodsFor(w)[method]
		if !ok {
			return nil, rpc.ParamError{Msg: method + " is not a wallet method"}
		}
		return fn.Fn(p[2:])
	})
	return m
}
