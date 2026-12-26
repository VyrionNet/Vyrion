// vyriond — the Vyrion node daemon. Headless; run under systemd or in a terminal.
//
//	vyriond [-datadir DIR] [-conf FILE] [-role miner|validator|full] [-setting=value ...]
//
// Any vyrion.conf setting can be given as a flag: -addnode=http://host:9737
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/acme"
	"github.com/vyrion-network/vyrion-node/internal/agents"
	"github.com/vyrion-network/vyrion-node/internal/aiengine"
	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/bizterms"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/chainnode"
	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/identity"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/nat"
	"github.com/vyrion-network/vyrion-node/internal/node"
	"github.com/vyrion-network/vyrion-node/internal/pool"
	"github.com/vyrion-network/vyrion-node/internal/reports"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/shard"
	"github.com/vyrion-network/vyrion-node/internal/stratum"
	"github.com/vyrion-network/vyrion-node/internal/swap"
	"github.com/vyrion-network/vyrion-node/internal/tlsmux"
	"github.com/vyrion-network/vyrion-node/internal/ui"
	"github.com/vyrion-network/vyrion-node/internal/update"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
	"github.com/vyrion-network/vyrion-node/internal/work"
)

// settingFlags collects "-key=value" pairs that map onto config settings.
type settingFlags []string

func (s *settingFlags) String() string     { return strings.Join(*s, ",") }
func (s *settingFlags) Set(v string) error { *s = append(*s, v); return nil }

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, errRestartForUpdate) {
			os.Exit(75)
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(args []string) (retErr error) {
	cfg := config.Defaults()
	fs := flag.NewFlagSet("vyriond", flag.ContinueOnError)
	dataDir := fs.String("datadir", cfg.DataDir, "data directory")
	confPath := fs.String("conf", "", "config file (default: <datadir>/vyrion.conf)")
	version := fs.Bool("version", false, "print version and exit")
	rollback := fs.Bool("rollback", false, "restore the program files from before the last update and exit")
	updateStart := fs.Bool("updatestart", false, "internal: started by an update; wait for the previous process to exit")
	showAddr := fs.String("showaddress", "", "print this wallet's first address for a network (main|test|regtest) and exit; works before mainnet launch")
	showQuantum := fs.Bool("quantum", false, "with -showaddress: also print the quantum-ready twin of that address (asks for the passphrase if the wallet is encrypted)")
	mineGenesis := fs.String("minegenesis", "", "developers: mine and print the genesis nonce for a network (main|test|regtest) and exit")
	var sets settingFlags
	// Every conf key is also accepted as a flag.
	for _, k := range []string{"role", "listen", "externalurl", "addnode", "maxpeers", "rpcbind", "rpcport",
		"rpcuser", "rpcpassword", "modelbackend", "modelurl", "modelid", "principal", "genesisunix",
		"epochsecs", "samplerate", "spotchecks", "chain", "dfxcanister", "dfxnetwork", "dfxidentity",
		"logfile", "printtoconsole", "network", "testnet", "regtest", "stratum", "stratumbind", "stratumport",
		"stratumdiff", "pool", "poolport", "poolfee", "poolfeeaddress", "poolminpayout", "poolpayinterval", "gen", "genproclimit", "mineaddress", "upnp", "natpmp", "relay", "relayserve", "relaymax",
		"minrelaytxfee", "paytxfee", "lockmaxamount", "dogeapi", "dogeapitoken", "swaptimescale", "seeds", "seednode", "dnsseed", "mineoffline", "updatecheck", "autoupdate", "updateurl", "gpumine", "gpu", "gpudevices", "gpuintensity", "gpuallowcpu", "explorer", "explorerbind", "walletnotify", "blocknotify", "p2pinfer"} {
		key := k
		fs.Func(key, "see vyrion.conf.example", func(v string) error { return sets.Set(key + "=" + v) })
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *version {
		fmt.Printf("Vyrion daemon v%s (protocol %d, consensus %d, %s build)\n", node.Version, node.ProtocolVersion, blockchain.ConsensusVersion, BuildKind)
		return nil
	}
	if *rollback {
		if err := update.Rollback(); err != nil {
			return err
		}
		fmt.Println("Restored the previous version. Start the node again (vyrion-start).")
		return nil
	}

	cfg.DataDir = *dataDir
	if *mineGenesis != "" {
		p := map[string]*blockchain.Params{"main": blockchain.Mainnet, "test": blockchain.Testnet, "regtest": blockchain.Regtest}[*mineGenesis]
		if p == nil {
			return fmt.Errorf("unknown network %q", *mineGenesis)
		}
		p.GenesisNonce = blockchain.MineGenesisNonce(p)
		g := blockchain.Genesis(p)
		fmt.Printf("network=%s time=%d bits=%08x nonce=%d hash=%s\n", p.Name, p.GenesisTime, p.GenesisBits, p.GenesisNonce, g.Header.ID())
		return nil
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	if *showAddr != "" {
		p := map[string]*blockchain.Params{"main": blockchain.Mainnet, "test": blockchain.Testnet, "regtest": blockchain.Regtest}[*showAddr]
		if p == nil {
			return fmt.Errorf("unknown network %q", *showAddr)
		}
		w, created, err := wallet.Open(cfg.DataDir)
		if err != nil {
			return err
		}
		w.SetNetwork(p.AddrVersion)
		if created {
			fmt.Fprintf(os.Stderr, "created a new wallet: %s (back it up)\n", filepath.Join(cfg.DataDir, wallet.FileName))
		}
		if !*showQuantum {
			fmt.Println(w.DefaultAddress())
			return nil
		}
		// Deriving saves the key into wallet.dat: never while a node uses it.
		unlockDir, err := lockDataDir(filepath.Join(cfg.DataDir, "vyriond.lock"))
		if errors.Is(err, errAlreadyRunning) {
			return fmt.Errorf("a Vyrion node is running with %s: stop it first (Settings → Stop, or vyrion-cli stop), then run this again", cfg.DataDir)
		}
		if err != nil {
			return err
		}
		defer unlockDir()
		q, err := w.QuantumAddress(0)
		if errors.Is(err, wallet.ErrLocked) {
			fmt.Fprint(os.Stderr, "Wallet passphrase: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if err := w.Unlock(strings.TrimRight(line, "\r\n"), 60); err != nil {
				return fmt.Errorf("unlock: %w", err)
			}
			q, err = w.QuantumAddress(0)
			_ = w.Lock()
		}
		if err != nil {
			return err
		}
		fmt.Println("address:         " + w.DefaultAddress())
		fmt.Println("quantum-ready:   " + q)
		return nil
	}
	cp := *confPath
	if cp == "" {
		cp = filepath.Join(cfg.DataDir, config.ConfFileName)
	}
	if err := config.ParseFile(cp, &cfg); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, kv := range sets {
		k, v, _ := strings.Cut(kv, "=")
		if err := cfg.Set(k, v); err != nil {
			return err
		}
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	params, err := blockchain.ParamsFor(cfg.Network)
	if err != nil {
		return err
	}
	// Built-in seed nodes: a new node finds the real chain with no setup.
	if cfg.Seeds {
		for _, seed := range params.Seeds {
			u := config.NormalizePeerURL(seed)
			if u != cfg.ExternalURL && !slices.Contains(cfg.AddNodes, u) && !sameHost(u, cfg.ExternalURL) {
				cfg.AddNodes = append(cfg.AddNodes, u)
			}
		}
	}
	if cfg.Network == "regtest" { // own ports so a regtest node can run beside a real one
		if !cfg.IsSet("listen") {
			cfg.Listen = fmt.Sprintf("0.0.0.0:%d", params.P2PPort)
		}
		if !cfg.IsSet("rpcport") {
			cfg.RPCPort = params.RPCPort
		}
	}

	// Logging: debug.log in datadir (or logfile), plus stdout if printtoconsole.
	logPath := cfg.LogFile
	if logPath == "" {
		logPath = filepath.Join(cfg.DataDir, "debug.log")
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	var out io.Writer = lf
	if cfg.PrintToConsole {
		out = io.MultiWriter(lf, os.Stdout)
	}
	log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelInfo}))

	defer func() { // startup errors also go to debug.log (the background node has no console)
		if retErr != nil {
			log.Error("vyriond stopped", "err", retErr)
		}
	}()

	// Single instance per datadir: an OS lock, released automatically on exit
	// or crash. vyriond.pid is still written for scripts, but never trusted.
	unlock, err := lockDataDir(filepath.Join(cfg.DataDir, "vyriond.lock"))
	for i := 0; *updateStart && errors.Is(err, errAlreadyRunning) && i < 120; i++ { // the old version is still shutting down
		time.Sleep(500 * time.Millisecond)
		unlock, err = lockDataDir(filepath.Join(cfg.DataDir, "vyriond.lock"))
	}
	if err != nil {
		if errors.Is(err, errAlreadyRunning) {
			return fmt.Errorf("vyriond is already running with data folder %s (stop it with vyrion-stop)", cfg.DataDir)
		}
		return err
	}
	defer unlock()
	pidPath := filepath.Join(cfg.DataDir, "vyriond.pid")
	if err := os.WriteFile(pidPath, []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
		return err
	}
	defer os.Remove(pidPath)

	id, created, err := identity.LoadOrCreate(cfg.DataDir)
	if err != nil {
		return err
	}
	if created {
		log.Info("created new node key", "path", filepath.Join(cfg.DataDir, identity.KeyFile))
	}
	backend, err := inference.New(cfg.ModelBackend, cfg.ModelURL, cfg.ModelID)
	if err != nil {
		return err
	}
	store, err := work.NewStore(cfg.DataDir, node.RetainEpochs)
	if err != nil {
		return err
	}
	sub := reports.New(cfg.Chain, cfg.DataDir, cfg.DfxCanister, cfg.DfxNetwork, cfg.DfxIdentity)
	n := node.New(&cfg, id, backend, store, sub, log)

	w, wcreated, err := wallet.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	if wcreated {
		log.Info("created new wallet", "path", filepath.Join(cfg.DataDir, wallet.FileName))
	}
	n.Wallet = w
	if w.Recovered != "" {
		log.Warn("wallet.dat was damaged (crash or power cut?); restored the last good copy", "from", w.Recovered)
	}
	w.SetNetwork(params.AddrVersion)

	// Local AI: use a running llama.cpp/Ollama, or the engine installed from the wallet.
	engine := aiengine.New(filepath.Join(cfg.DataDir, "ai"), cfg.ModelURL, log)
	if cfg.ModelBackend == "mock" { // tests: answer with the built-in test model
		engine = nil
	}

	// The Vyrion blockchain.
	// One folder per network *and* genesis block, so a restarted testnet starts
	// clean automatically and old data is simply left unused.
	chainDir := filepath.Join(cfg.DataDir, "blocks-"+params.Name+"-"+blockchain.Genesis(params).Header.ID().String()[:8])
	bc, err := blockchain.Open(params, chainDir)
	if err != nil {
		return err
	}
	defer bc.Close()
	mp := blockchain.NewMempool(bc)
	mp.SetMinRate(perByte(cfg.MinRelayTxFee))
	svc := chainnode.New(params, bc, mp, w, log)
	dualPolicy := svc.DualFor // quantum stage 2: when wallets sign with both keys
	wallet.DualPolicy.Store(&dualPolicy)
	svc.Self = cfg.ExternalURL
	svc.MineOffline = cfg.MineOffline
	svc.WalletNotify, svc.BlockNotify = cfg.WalletNotify, cfg.BlockNotify
	svc.Version = node.Version
	isSeedHost := func(host string) bool {
		for _, seed := range params.Seeds {
			if u, err := url.Parse(seed); err == nil && host != "" && u.Hostname() == host {
				return true
			}
		}
		return false
	}
	for _, seed := range params.Seeds {
		if sameHost(seed, cfg.ExternalURL) {
			svc.IsSeed.Store(true)
		}
	}
	if cfg.PayTxFee > 0 {
		svc.PayTxFee.Store(max(perByte(cfg.PayTxFee), mp.MinRate()))
	}
	if cfg.LockMaxAmount > 0 {
		svc.LockMaxAmount.Store(uint64(cfg.LockMaxAmount*float64(blockchain.Coin) + 0.5))
	}
	svc.Peers = func() []string {
		var urls []string
		for _, p := range n.Peers() {
			urls = append(urls, p.URL)
		}
		return urls
	}
	if cfg.Stratum {
		port := cfg.StratumPort
		if port == 0 {
			port = params.StratumPort
		}
		st := &stratum.Server{Chain: bc, Mempool: mp, Log: log, Difficulty: cfg.StratumDiff, VarDiff: true, ShareSecs: 15, Ready: svc.MiningReady}
		addr := net.JoinHostPort(cfg.StratumBind, fmt.Sprint(port))
		if err := st.Listen(addr); err != nil {
			return fmt.Errorf("stratum listen %s: %w (set stratum=0 to disable)", addr, err)
		}
		defer st.Close()
		svc.Stratum = st
		host := "<this-computer-ip>"
		if u, err := url.Parse(cfg.ExternalURL); err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
		svc.StratumURL = fmt.Sprintf("stratum+tcp://%s:%d", host, port)
	}
	if w != nil {
		if err := startSwaps(&cfg, params, svc, log); err != nil {
			return err
		}
		defer svc.Swaps.Close()
	}
	if cfg.Pool {
		if err := startPool(&cfg, params, bc, mp, svc, log); err != nil {
			return err
		}
		defer svc.PoolStratum.Close()
		defer svc.Pool.Close()
	}
	if cfg.Gen {
		if err := svc.SetGenerate(true, cfg.GenProcLimit, cfg.MineAddress); err != nil {
			return err
		}
	}

	// On-chain AI agents hosted on this node.
	agents.SIAVersion = node.Version
	if bk := os.Getenv("VYRION_BUSINESS_KEYS"); bk != "" && cfg.Network == "regtest" { // tests only: other business keys
		bizterms.TrustedKeys = strings.Split(bk, ",")
	}
	if lp := os.Getenv("VYRION_SIA_LADDER"); lp != "" { // private networks and tests: another model ladder
		if err := shard.LoadLadder(lp); err != nil {
			return fmt.Errorf("VYRION_SIA_LADDER: %w", err)
		}
		log.Info("SIA pooled model ladder from file", "path", lp)
	}
	am, err := agents.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	if am.Notice != "" {
		log.Warn(am.Notice)
		fmt.Fprintln(os.Stderr, "Warning:", am.Notice)
	}
	am.P, am.Chain, am.Mempool, am.Submit, am.Wallet, am.Log = params, bc, mp, svc.SubmitTx, w, log
	am.FeeRate = svc.WalletFeeRate
	am.SetSelf(cfg.ExternalURL)
	if params.Name == "regtest" { // test hooks for internet learning (regtest only)
		if ep := os.Getenv("VYRION_LEARN_ENDPOINTS"); ep != "" {
			var m map[string]string
			if json.Unmarshal([]byte(ep), &m) == nil {
				am.Web = &agents.WebClient{Endpoints: m, AllowPrivate: os.Getenv("VYRION_LEARN_ALLOW_PRIVATE") == "1"}
			}
		}
	}
	aiBooted := make(chan struct{}) // closed once the AI engine has started (or given up)
	if engine != nil {
		am.AI, am.AIReady = engine, engine.Ready
		eng := engine
		am.ModelName = func() string { return eng.Status().ModelName }
		go func() { defer close(aiBooted); eng.Boot() }()
		defer engine.Stop()
	} else {
		close(aiBooted)
		if ch, ok := backend.(inference.Chatter); ok {
			am.AI = ch
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// RPC (localhost by default).
	user, pass := cfg.RPCUser, cfg.RPCPassword
	if pass == "" {
		if user, pass, err = rpc.WriteCookie(cfg.DataDir); err != nil {
			return err
		}
		defer rpc.RemoveCookie(cfg.DataDir)
	}
	methods := n.RPCMethods(cancel)
	for k, v := range n.WalletMethods() {
		methods[k] = v
	}
	for k, v := range svc.Methods() { // on-chain methods take precedence
		methods[k] = v
	}
	if engine == nil {
		engine = aiengine.New(filepath.Join(cfg.DataDir, "ai"), "http://127.0.0.1:1", log) // status only
	}
	for k, v := range am.Methods(engine, svc.Send) {
		methods[k] = v
	}
	// Other wallet files opened next to the default wallet (wallet picker).
	wset := &node.WalletSet{DataDir: cfg.DataDir, Version: params.AddrVersion, Default: w, Log: log,
		Lock: func(p string) (func(), error) {
			u, err := lockDataDir(p)
			if errors.Is(err, errAlreadyRunning) {
				return nil, node.ErrFolderInUse
			}
			return u, err
		},
		MethodsFor: func(x *wallet.Wallet) map[string]rpc.Method {
			m := n.WalletKeyMethodsFor(x)
			for k, v := range svc.WalletMethodsFor(x) {
				m[k] = v
			}
			return m
		}}
	wset.Summary = func(x *wallet.Wallet) map[string]any {
		if b, err := svc.WalletMethodsFor(x)["getbalances"].Fn(nil); err == nil {
			return map[string]any{"balances": b}
		}
		return nil
	}
	wset.Load()
	defer wset.Close()
	for k, v := range wset.Methods() {
		methods[k] = v
	}
	methods["getmodelstatus"] = rpc.Method{Help: "Is the local AI ready?", Fn: func(p []json.RawMessage) (any, error) {
		if am.AI != nil && am.AIReady == nil { // test backend
			return map[string]any{"ok": true, "detail": "test model", "model_id": backend.ModelID()}, nil
		}
		st := engine.Status()
		return map[string]any{"ok": st.Ready, "detail": st.Detail, "model_id": st.ModelName, "state": st.State}, nil
	}}
	// Reachability: direct, router port mapping, or a relay when behind NAT.
	var reachMode atomic.Value
	reachMode.Store("checking")
	relay := &nat.Relay{Max: cfg.RelayMax, Log: log, Enabled: func() bool {
		m, _ := reachMode.Load().(string)
		return cfg.RelayServe && m != "relay" && m != "unreachable" && m != "checking"
	}}
	natSrv := &nat.Server{Log: log, Relay: relay, Probe: svc.ProbePeer, Learn: func(u string) {
		// A node that can be reached directly: keep it as a peer so the rest
		// of the network hears about it (/p2p/peers) and can connect to it.
		if n.LearnPeer(u) {
			log.Info("new reachable node", "peer", u)
			go n.RefreshPeers(context.Background())
		}
	}}
	p2pHandler := p2pMux(svc.Handler(), am.Handler(), natSrv.Handler(), n.P2PHandler())
	_, p2pPort, _ := net.SplitHostPort(cfg.Listen)
	port, _ := strconv.Atoi(p2pPort)
	reach := nat.NewManager(nat.Options{Port: port, ExternalURL: cfg.ExternalURL, UPnP: cfg.UPnP && cfg.Network != "regtest",
		RelayURL: map[bool]string{true: "", false: cfg.Relay}[cfg.Relay == "auto" || cfg.Relay == "0"],
		UseRelay: cfg.Relay != "0", DataDir: cfg.DataDir, Peers: svc.Peers, Handler: p2pHandler, Log: log,
		OnChange: func(st nat.Status) {
			reachMode.Store(st.Mode)
			if isSeedHost(st.ExternalIP) { // we are the network's seed node
				if !svc.IsSeed.Load() {
					log.Info("this node is a built-in seed: it may mine before others connect")
				}
				svc.IsSeed.Store(true)
			}
			if st.Mode == "relay" {
				svc.SetSelf("") // peers can't sync from us directly
			} else if st.URL != "" {
				svc.SetSelf(st.URL)
			}
			if st.URL != "" {
				am.SetSelf(st.URL)
				go am.SyncHosts()
			}
		}})
	httpsSvc, httpsBase := setupHTTPS(&cfg, log, reach, port)
	relay.HTTPS = httpsBase // relays with https let NATed nodes take hands-free calls
	am.CallBase = func(ctx context.Context) (string, bool, string) {
		st := reach.Status()
		if strings.HasPrefix(st.URL, "https://") {
			return st.URL, true, "your configured https address"
		}
		if b := httpsBase(); b != "" && st.Mode != "relay" && st.Mode != "unreachable" {
			return b, true, "your own https address"
		}
		if b := reach.SecureBase(ctx); b != "" {
			return b, true, "https through a relay node (set up automatically)"
		}
		if st.URL != "" {
			return st.URL, false, "plain http: callers talk with their keyboard's microphone key; add a DuckDNS name for hands-free calls"
		}
		return "", false, "this node is not reachable from the internet yet"
	}
	methods["gethttps"] = rpc.Method{Help: "This node's https address for hands-free calls (DuckDNS name and certificate status).", Fn: func(p []json.RawMessage) (any, error) {
		return httpsView(httpsSvc, httpsBase, reach), nil
	}}
	methods["sethttps"] = rpc.Method{Help: "sethttps {\"name\":\"mynode\",\"token\":\"...\"} -- give this node an https address (free DuckDNS name; empty name turns it off).", Fn: func(p []json.RawMessage) (any, error) {
		var a struct{ Name, Token string }
		if len(p) > 0 {
			if json.Unmarshal(p[0], &a) != nil {
				_ = json.Unmarshal(p[0], &a.Name)
				if len(p) > 1 {
					_ = json.Unmarshal(p[1], &a.Token)
				}
			}
		}
		if err := httpsSvc.Set(a.Name, a.Token); err != nil {
			return nil, err
		}
		return httpsView(httpsSvc, httpsBase, reach), nil
	}}
	var upd *update.Updater // set below, before the servers start
	if ni, ok := methods["getnetworkinfo"]; ok {
		netInfo := ni.Fn
		methods["getnetworkinfo"] = rpc.Method{Help: ni.Help, Fn: func(p []json.RawMessage) (any, error) {
			res, err := netInfo(p)
			if m, ok := res.(map[string]any); ok && err == nil {
				in := svc.InboundPeers()
				m["inbound_connections"], m["inbound_peers"] = len(in), in
				if c, ok := m["connections"].(int); ok {
					m["connections"] = c + len(in)
				}
				m["is_seed"] = svc.IsSeed.Load()
			}
			return res, err
		}}
	}
	// Updates: signed releases from GitHub.
	var restartMode atomic.Value // "", "spawned", "service"
	startExe, err := os.Executable()
	if err == nil {
		if p, e := filepath.EvalSymlinks(startExe); e == nil {
			startExe = p
		}
	}
	upd = &update.Updater{Exe: startExe, Repo: "VyrionNet/Vyrion", URL: cfg.UpdateURL, Version: node.Version, Consensus: blockchain.ConsensusVersion,
		BuildKind: BuildKind, Network: params.Name, DataDir: cfg.DataDir, Height: bc.Height, Log: log,
		Restart: func() error {
			if os.Getenv("INVOCATION_ID") != "" { // running under systemd: exit and let it restart us
				restartMode.Store("service")
				cancel()
				return nil
			}
			// The path captured at startup: after the swap, os.Executable may
			// name the renamed old binary (vyriond.old) on Linux.
			exe := startExe
			args := append([]string{}, os.Args[1:]...)
			if !slices.Contains(args, "-updatestart") {
				args = append(args, "-updatestart")
			}
			cmd := exec.Command(exe, args...)
			detach(cmd)
			if err := cmd.Start(); err != nil {
				return fmt.Errorf("could not start the new version: %w (run vyrion-start)", err)
			}
			_ = cmd.Process.Release()
			restartMode.Store("spawned")
			go func() { time.Sleep(300 * time.Millisecond); cancel() }()
			return nil
		}}
	upd.Off = !cfg.UpdateCheck
	if *updateStart {
		upd.FirstCheck = 3 * time.Second // just updated: confirm "up to date" quickly
	}
	svc.Halt = upd.Halted
	methods["getupdateinfo"] = rpc.Method{Help: "Software update status (current and latest release, optional or required).", Fn: func(p []json.RawMessage) (any, error) {
		return upd.Status(), nil
	}}
	methods["checkupdate"] = rpc.Method{Help: "Check GitHub for a new signed release now.", Fn: func(p []json.RawMessage) (any, error) {
		ctx2, c2 := context.WithTimeout(context.Background(), time.Minute)
		defer c2()
		err := upd.Check(ctx2)
		return upd.Status(), err
	}}
	methods["installupdate"] = rpc.Method{Help: "Download, verify and install the latest release, then restart the node (wallet and data are kept; the previous version is kept for vyriond -rollback).", Fn: func(p []json.RawMessage) (any, error) {
		if st := upd.Status(); st.Installing != "" {
			return nil, errors.New("an update is already being installed")
		} else if !st.CanInstall {
			if st.Instructions != "" {
				return nil, errors.New(st.Instructions)
			}
			return nil, fmt.Errorf("no update to install (status: %s); run checkupdate first", st.State)
		}
		go func() {
			ctx2, c2 := context.WithTimeout(context.Background(), 15*time.Minute)
			defer c2()
			if err := upd.Install(ctx2); err != nil {
				log.Warn("update failed", "err", err)
			}
		}()
		return map[string]string{"status": "installing", "note": "the node restarts when done; watch getupdateinfo"}, nil
	}}
	methods["getnetworkreach"] = rpc.Method{Help: "How this node is reachable from the internet (direct, router port mapping, or relay).", Fn: func(p []json.RawMessage) (any, error) {
		return reach.Status(), nil
	}}
	gpu := setupGPU(&cfg, svc, methods, log, func() { // let the AI model load onto the graphics card first
		select {
		case <-aiBooted:
		case <-time.After(3 * time.Minute):
		}
	})
	defer gpu.Stop()
	nodeInfo := methods["getinfo"].Fn
	methods["getinfo"] = rpc.Method{Help: "Node, chain, wallet and mining summary.", Fn: func(p []json.RawMessage) (any, error) {
		res, err := nodeInfo(p)
		if m, ok := res.(map[string]any); ok && err == nil {
			tip := bc.Tip()
			m["network"], m["blocks"], m["bestblockhash"] = params.Name, tip.Height, tip.Hash.String()
			m["difficulty"] = blockchain.Difficulty(bc.NextBits())
			if b, e := methods["getbalance"].Fn(nil); e == nil {
				m["balance"] = b
			}
			m["syncing"] = svc.Syncing()
			in := len(svc.InboundPeers())
			if c, ok := m["connections"].(int); ok {
				m["connections"] = c + in
			}
			m["inbound_connections"] = in
			m["is_seed"] = svc.IsSeed.Load()
			m["headers"] = max(svc.BestPeerHeight(), tip.Height)
			us := upd.Status()
			m["version"], m["update_state"], m["update_latest"] = node.Version, us.State, us.Latest
		}
		return res, err
	}}
	uiSrv := ui.New(methods, w.BackupBytes)
	uiSrv.Avatar = func(id string, remote bool) []byte {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return am.AvatarPNG(ctx, id, remote)
	}
	uiSrv.Creation = func(agent, creator, id string) (string, []byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return am.CreationFile(ctx, agent, creator, id)
	}
	uiSrv.AgentFile = am.AgentFile
	uiSrv.SessionFile = filepath.Join(cfg.DataDir, "ui-sessions.json")
	uiSrv.LoadSessions()
	defer uiSrv.SaveSessions()
	uiBase := fmt.Sprintf("http://127.0.0.1:%d", cfg.RPCPort)
	methods["getuiurl"] = rpc.Method{Help: "One-time login URL for the wallet UI (valid 2 minutes).", Fn: func(p []json.RawMessage) (any, error) {
		return uiBase + "/ui/login?token=" + uiSrv.NewLoginToken(), nil
	}}
	mux := http.NewServeMux()
	mux.Handle("/ui/", uiSrv.Handler())
	mux.Handle("/", &rpc.Server{User: user, Pass: pass, Methods: methods})
	rpcSrv := &http.Server{
		Addr:              net.JoinHostPort(cfg.RPCBind, fmt.Sprint(cfg.RPCPort)),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      15 * time.Minute, // agent conversations can run for minutes
		IdleTimeout:       2 * time.Minute,
	}
	p2pSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           p2pHandler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      5 * time.Minute, // bulk block downloads
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	servers := []*http.Server{rpcSrv, p2pSrv}
	if cfg.Explorer {
		bd, err := swapBoard(&cfg, params, svc, log)
		if err != nil {
			return err
		}
		ex, err := publicExplorer(&cfg, params, methods, am, svc.StratumURL, bd, log)
		if err != nil {
			return err
		}
		servers = append(servers, ex)
		log.Info("public explorer", "listen", ex.Addr)
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		srv := s
		ln, err := net.Listen("tcp", srv.Addr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", srv.Addr, err)
		}
		if srv == p2pSrv { // https on the same port once there is a certificate
			ln = tlsmux.Listener(ln, httpsSvc.TLSConfig)
		}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}

	log.Info("Vyrion daemon started", "version", node.Version, "node_id", id.ID, "role", cfg.Role,
		"model", backend.ModelID(), "p2p", cfg.Listen, "rpc", rpcSrv.Addr, "network", params.Name,
		"height", bc.Height(), "stratum", svc.StratumURL, "poi_reports", sub.Name(), "datadir", cfg.DataDir)
	log.Info("wallet", "default_address", w.DefaultAddress())

	go n.Run(ctx)
	go svc.Run(ctx)
	go am.Run(ctx)
	defer am.Close() // write pending agent changes before exiting
	go reach.Run(ctx)
	httpsSvc.Start(ctx)
	go func() { // keep the https call route open for links already sent out
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			if am.HasCallLinks() {
				cctx, cancel := context.WithTimeout(ctx, time.Minute)
				am.CallBase(cctx)
				cancel()
			}
		}
	}()
	if cfg.UpdateCheck {
		go upd.Run(ctx, cfg.AutoUpdate)
	}
	select {
	case <-ctx.Done():
	case err := <-errc:
		log.Error("server error", "err", err)
		cancel()
	}
	log.Info("shutting down")
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	for _, srv := range servers {
		_ = srv.Shutdown(sctx)
	}
	log.Info("shutdown complete")
	if restartMode.Load() == "service" {
		return errRestartForUpdate
	}
	return nil
}

var errAlreadyRunning = errors.New("already running")

// BuildKind is "release" for official builds (set by the Makefile's release
// target), which can update themselves; anything else is a source build.
var BuildKind = "source"

// errRestartForUpdate makes the process exit with code 75 so a service
// manager (systemd Restart=on-failure) starts the new version.
var errRestartForUpdate = errors.New("restarting to finish the update")

// p2pMux routes /p2p/chain/* to the blockchain service, /p2p/agent/* to the
// agents, reachability and relay paths (/p2p/net/, /p2p/relay/, /r/) to the
// NAT server and the rest to the node.
func p2pMux(chainH, agentH, natH, nodeH http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/p2p/chain/"):
			chainH.ServeHTTP(w, r)
		case strings.HasPrefix(p, "/p2p/agent/"):
			agentH.ServeHTTP(w, r)
		case strings.HasPrefix(p, "/p2p/net/"), strings.HasPrefix(p, "/p2p/relay/"), strings.HasPrefix(p, "/r/"):
			natH.ServeHTTP(w, r)
		default:
			nodeH.ServeHTTP(w, r)
		}
	})
}

// perByte converts a fee rate in VYRN per kB to base units per byte (rounded up).
func perByte(vyrnPerKB float64) uint64 {
	if vyrnPerKB <= 0 {
		return 0
	}
	return uint64(math.Ceil(vyrnPerKB * 1e8 / 1000))
}

// setupHTTPS prepares the node's own https address (DuckDNS + Let's Encrypt,
// served on the P2P port). The returned func gives its base URL once a
// certificate is ready ("" otherwise).
func setupHTTPS(cfg *config.Config, log *slog.Logger, reach *nat.Manager, port int) (*acme.Service, func() string) {
	s := &acme.Service{Dir: filepath.Join(cfg.DataDir, "https"), Log: log}
	if cfg.Network == "regtest" { // test servers (Pebble, a fake DuckDNS)
		s.Directory, s.DuckBase = os.Getenv("VYRION_ACME_DIRECTORY"), os.Getenv("VYRION_DUCKDNS_BASE")
		if ca := os.Getenv("VYRION_ACME_CA"); ca != "" {
			if b, err := os.ReadFile(ca); err == nil {
				pool := x509.NewCertPool()
				pool.AppendCertsFromPEM(b)
				s.HTTP = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
			}
			s.Wait = 1
		}
	}
	base := func() string {
		d, ok := s.Domain()
		if !ok {
			return ""
		}
		p := strconv.Itoa(port)
		if u, err := url.Parse(reach.Status().URL); err == nil && u.Port() != "" {
			p = u.Port() // the port the internet sees
		}
		if p == "443" {
			return "https://" + d
		}
		return "https://" + d + ":" + p
	}
	return s, base
}

func httpsView(s *acme.Service, base func() string, reach *nat.Manager) map[string]any {
	v := s.View()
	st := reach.Status()
	out := map[string]any{"name": v.Name, "domain": v.Domain, "has_token": v.HasToken, "state": v.State,
		"expires": v.Expires, "error": v.Error, "url": base(), "reach": st.Mode}
	if v.State == "ready" && (st.Mode == "relay" || st.Mode == "unreachable") {
		out["note"] = "certificate ready, but this node is not reachable directly (port forwarding needed); calls use a relay instead"
	}
	return out
}

// sameHost reports whether two peer URLs name the same machine: the same host
// name and port, or names that resolve to a shared address on the same port
// (a seed listed by domain, e.g. vyrionnet.com, on the server whose
// externalurl is its IP). It keeps a seed from dialing itself.
func sameHost(a, b string) bool {
	ua, err1 := url.Parse(config.NormalizePeerURL(a))
	ub, err2 := url.Parse(config.NormalizePeerURL(b))
	if err1 != nil || err2 != nil || ua.Hostname() == "" || ub.Hostname() == "" || ua.Port() != ub.Port() {
		return false
	}
	if strings.EqualFold(ua.Hostname(), ub.Hostname()) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips := func(h string) []string {
		if net.ParseIP(h) != nil {
			return []string{h}
		}
		l, _ := net.DefaultResolver.LookupHost(ctx, h)
		return l
	}
	ia := ips(ua.Hostname())
	for _, x := range ips(ub.Hostname()) {
		if slices.Contains(ia, x) {
			return true
		}
	}
	return false
}

// startPool runs the shared mining pool: its own Stratum server whose blocks
// pay the pool address, and the pool's accounting and payouts.
func startPool(cfg *config.Config, params *blockchain.Params, bc *blockchain.Chain, mp *blockchain.Mempool, svc *chainnode.Service, log *slog.Logger) error {
	feeStr := cfg.PoolFeeAddr
	if feeStr == "" {
		feeStr = params.DevAddressAt(bc.Height() + 1)
	}
	feeAddr, err := blockchain.DecodeAddress(feeStr, params.AddrVersion)
	if err != nil {
		return fmt.Errorf("poolfeeaddress: %w", err)
	}
	host := "<this-computer-ip>"
	if u, err := url.Parse(cfg.ExternalURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	st := &stratum.Server{Chain: bc, Mempool: mp, Log: log, Difficulty: cfg.StratumDiff, VarDiff: true, ShareSecs: 15,
		Ready: svc.MiningReady, Tag: "Vyrion pool"}
	pdir := filepath.Join(cfg.DataDir, "pool")
	if params.Name != "main" { // never mix a test network's pool records with mainnet's
		pdir += "-" + params.Name
	}
	pl, err := pool.Open(pool.Config{Dir: pdir, FeePercent: cfg.PoolFee, FeeAddr: feeAddr,
		MinPayout: uint64(cfg.PoolMinPayout*float64(blockchain.Coin) + 0.5), PayEvery: time.Duration(cfg.PoolPayEvery) * time.Minute, URL: fmt.Sprintf("stratum+tcp://%s:%d", host, cfg.PoolPort)},
		pool.Deps{Chain: bc, Mempool: mp, Submit: svc.SubmitTx, FeeRate: svc.WalletFeeRate, Stats: st.Stats, Log: log})
	if err != nil {
		return fmt.Errorf("pool: %w", err)
	}
	addr := pl.Addr
	st.PoolAddr = &addr
	st.OnShare = pl.OnShare
	st.OnPoolBlock = pl.OnPoolBlock
	if err := st.Listen(net.JoinHostPort(cfg.StratumBind, fmt.Sprint(cfg.PoolPort))); err != nil {
		pl.Close()
		return fmt.Errorf("pool stratum port %d: %w (set pool=0 to disable)", cfg.PoolPort, err)
	}
	pl.Start()
	svc.Pool, svc.PoolStratum = pl, st
	log.Info("mining pool running", "port", cfg.PoolPort, "fee", fmt.Sprintf("%g%%", cfg.PoolFee), "fee_address", feeStr,
		"pool_address", blockchain.EncodeAddress(addr, params.AddrVersion), "key", filepath.Join(pdir, "pool.key"))
	return nil
}

// startSwaps runs the atomic swap engine (VYRN against DOGE, LTC and DASH)
// for the main wallet.
func startSwaps(cfg *config.Config, params *blockchain.Params, svc *chainnode.Service, log *slog.Logger) error {
	tok := func(own string) string {
		if own != "" {
			return own
		}
		return cfg.DogeAPIToken // one BlockCypher account serves every coin
	}
	settings := []struct {
		c          *altcoin.Chain
		api, token string
	}{
		{altcoin.DOGE, cfg.DogeAPI, cfg.DogeAPIToken},
		{altcoin.LTC, cfg.LtcAPI, tok(cfg.LtcAPIToken)},
		{altcoin.DASH, cfg.DashAPI, tok(cfg.DashAPIToken)},
		{altcoin.BCH, cfg.BchAPI, ""},
	}
	var alts []*swap.Alt
	for _, st := range settings {
		be, net, err := chainnode.BackendFor(st.c, params.Name, st.api, st.token)
		if err != nil {
			return err
		}
		if be == nil {
			continue // testnets: only coins with a data service set
		}
		c := st.c
		key := func() (altcoin.Key, error) { return svc.Wallet.AltKey(c.KeyTag, 0) }
		if c == altcoin.DOGE {
			key = func() (altcoin.Key, error) { return svc.Wallet.DogeKey(0) }
		}
		alts = append(alts, &swap.Alt{Chain: c, Net: net, Backend: be, Key: key})
	}
	if x, net, err := chainnode.XRPLFor(params.Name, cfg.XrpAPI); err != nil {
		return err
	} else if x != nil {
		alts = append(alts, &swap.Alt{Chain: altcoin.XRP, Net: net, XRPL: x,
			Key: func() (altcoin.Key, error) { return svc.Wallet.AltKey(altcoin.XRP.KeyTag, 0) }})
	}
	if h, net, err := chainnode.HorizonFor(params.Name, cfg.XlmAPI); err != nil {
		return err
	} else if h != nil {
		alts = append(alts, &swap.Alt{Chain: altcoin.XLM, Net: net, Horizon: h,
			Key: func() (altcoin.Key, error) { return svc.Wallet.AltKey(altcoin.XLM.KeyTag, 0) }})
	}
	uc, ec, err := chainnode.BaseFor(params.Name, cfg.BaseAPI, cfg.BaseContract, cfg.BaseUSDC)
	if err != nil {
		return err
	}
	if uc != nil {
		baseKey := func() (altcoin.Key, error) { return svc.Wallet.AltKey(altcoin.ETH.KeyTag, 0) }
		alts = append(alts, &swap.Alt{Chain: altcoin.USDC, Net: altcoin.USDC.Net(params.Name), Base: uc, Key: baseKey},
			&swap.Alt{Chain: altcoin.ETH, Net: altcoin.ETH.Net(params.Name), Base: ec, Key: baseKey})
	}
	dir := filepath.Join(cfg.DataDir, "swaps")
	if params.Name != "main" {
		dir += "-" + params.Name
	}
	eng, err := swap.Open(dir, chainnode.SwapVyrion{S: svc}, alts, log)
	if err != nil {
		return err
	}
	every := 20 * time.Second
	if cfg.SwapTimeScale > 1 {
		if params.Name != "regtest" {
			return errors.New("swaptimescale is for regtest tests only")
		}
		eng.T = swap.Default.Scaled(cfg.SwapTimeScale)
		every = time.Second
	}
	if uc != nil {
		url := cfg.SwapBoardURL
		if url == "" && params.Name == "main" {
			url = "https://vyrionnet.com"
		}
		if url != "" && url != "off" {
			eng.Board = &swap.BoardLink{URL: url, Sign: svc.Wallet.SignMessage}
		}
	}
	svc.Swaps = eng
	eng.Run(every)
	return nil
}
