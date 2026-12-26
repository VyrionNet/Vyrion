// Package config loads vyrion.conf (Bitcoin-style key=value) plus flag overrides.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// DefaultGenesisUnix is the testnet start (2026-11-01 00:00 UTC). Mainnet
// sets its own value at launch; it must equal the mining canister's genesis.
const DefaultGenesisUnix int64 = 1793491200

const (
	DefaultP2PPort = 9737
	DefaultRPCPort = 9736
	ConfFileName   = "vyrion.conf"
)

// Config holds every daemon setting. Field docs double as vyrion.conf docs.
type Config struct {
	DataDir string
	Role    string // miner | validator | full
	// P2PInfer: serve POST /p2p/infer (legacy open inference for role=miner;
	// off unless p2pinfer=1, since anyone could make the node run its model).
	P2PInfer bool

	Listen      string   // P2P listen address
	ExternalURL string   // how peers reach us, e.g. http://203.0.113.5:9737
	AddNodes    []string // seed peers (repeatable: addnode=)
	MaxPeers    int

	RPCBind     string
	RPCPort     int
	RPCUser     string
	RPCPassword string

	ModelBackend string // llamacpp | mock
	ModelURL     string // llama.cpp server, e.g. http://127.0.0.1:8080
	ModelID      string // network-wide model identifier (name + weights hash)

	Principal string // ICP principal this node registered with on the mining canister

	GenesisUnix int64 // must match the mining canister
	EpochSecs   int64

	SampleRate  float64 // validator: share of receipts spot-checked
	SpotChecks  int     // validator: token positions checked per sampled job
	Chain       string  // dfx | file | none
	DfxCanister string  // mining canister id (for chain=dfx)
	DfxNetwork  string  // ic | local
	DfxIdentity string

	LogFile        string
	PrintToConsole bool

	// Vyrion blockchain
	Network     string  // main | test | regtest
	Stratum     bool    // run the built-in Stratum server for miners
	StratumBind string  // interface for Stratum (default all)
	StratumPort int     // 0 = network default (3333)
	StratumDiff float64 // starting/minimum share difficulty (vardiff adjusts per miner)

	// Shared mining pool (PPLNS) on its own Stratum port; blocks pay the
	// pool, which pays miners (internal/pool). Off by default.
	Pool          bool
	PoolPort      int     // default 3334
	PoolFee       float64 // percent, default 1
	PoolFeeAddr   string  // default: the dev fund address
	PoolMinPayout float64 // VYRN, default 1
	PoolPayEvery  int     // minutes between payout runs, default 10
	Gen           bool    // start the built-in CPU miner at launch
	GenProcLimit  int     // CPU miner threads (0 = all cores but one)
	MineAddress   string  // payout address for the CPU miner (default: wallet's first address)

	// Reachability (so agents on home computers can be called)
	UPnP       bool   // ask the router to forward the P2P port (UPnP / NAT-PMP)
	Relay      string // "auto" (use a relay when behind NAT), "0" (never) or a relay node URL
	RelayServe bool   // act as a relay for nodes behind NAT when publicly reachable
	RelayMax   int    // tunnels this node will relay

	Seeds bool // also connect to the network's built-in seed nodes

	// Public block explorer and REST API (for a website such as vyrionnet.com,
	// normally behind a reverse proxy that adds https)
	Explorer     bool   // serve the public explorer
	ExplorerBind string // address:port it listens on

	// Updates (signed releases from GitHub)
	UpdateCheck bool   // check for new releases
	AutoUpdate  bool   // install them automatically (otherwise one click in the wallet)
	UpdateURL   string // mirror / test source instead of GitHub

	// Built-in GPU miner (OpenCL)
	GPUMine      bool   // start GPU mining at launch
	GPUDevices   string // "all" or indices like "0,2"
	GPUIntensity string // low | balanced | max
	GPUAllowCPU  bool   // also use OpenCL CPU devices (testing)

	MineOffline bool // allow mining with no peers (only for the very first node of a network)

	// Fees (VYRN per kB, like bitcoind)
	MinRelayTxFee float64 // lowest fee rate this node relays and mines
	PayTxFee      float64 // wallet fee rate (0 = automatic estimate)
	WalletNotify  string  // command run for each new or newly confirmed wallet tx (%s = txid)
	BlockNotify   string  // command run when the best block changes (%s = block hash)

	// LockMaxAmount: the wallet's cap on one hash lock in VYRN (0 = 1,000).
	LockMaxAmount float64

	// Atomic swaps: the Dogecoin data service ("" = BlockCypher on mainnet,
	// or a Blockbook server URL) and an optional BlockCypher token.
	DogeAPI        string
	DogeAPIToken   string // BlockCypher token; also used for LTC and DASH unless they set their own
	LtcAPI         string
	LtcAPIToken    string
	DashAPI        string
	DashAPIToken   string
	BchAPI         string  // electrum:host:port,... or a Blockbook URL; default: public Electrum servers
	XrpAPI         string  // XRP Ledger JSON-RPC server URLs; default: public servers
	XlmAPI         string  // Stellar Horizon server URLs; default: public servers
	BaseAPI        string  // Base JSON-RPC server URLs; default: public servers
	BaseContract   string  // Base swap contract address; default: the deployed one
	BaseUSDC       string  // Base USDC token address (tests only); default: Circle's
	SwapBoard      bool    // explorer: serve the swap offer board and the /swap page
	SwapBoardClaim bool    // explorer: send buyers' VYRN claims with this node's wallet if a seller's wallet does not
	SwapBoardURL   string  // wallet: the offer board to publish to; default https://vyrionnet.com on mainnet; off: none
	BaseAppID      string  // explorer: the /swap page's Base.dev app id (its base:app_id meta tag)
	SwapTimeScale  float64 // regtest only: divide swap deadlines (tests)

	explicit map[string]bool
}

// IsSet reports whether a setting was given explicitly (conf file or flag).
func (c *Config) IsSet(k string) bool { return c.explicit[strings.ToLower(k)] }

func Defaults() Config {
	return Config{
		DataDir:        DefaultDataDir(),
		Role:           "full",
		Listen:         fmt.Sprintf("0.0.0.0:%d", DefaultP2PPort),
		MaxPeers:       64,
		RPCBind:        "127.0.0.1",
		RPCPort:        DefaultRPCPort,
		ModelBackend:   "llamacpp",
		ModelURL:       "http://127.0.0.1:8080",
		ModelID:        "llama-3.1-8b-instruct-q8_0",
		EpochSecs:      3600,
		GenesisUnix:    DefaultGenesisUnix,
		SampleRate:     0.02,
		SpotChecks:     3,
		Chain:          "file",
		DfxNetwork:     "ic",
		PrintToConsole: true,
		Network:        "main", // mainnet since 24 Nov 2026; network=test for the testnet
		Stratum:        true,
		StratumBind:    "0.0.0.0",
		StratumDiff:    0.01,
		PoolPort:       3334,
		PoolFee:        1,
		PoolMinPayout:  1,
		PoolPayEvery:   10,
		UPnP:           true,
		Seeds:          true,
		ExplorerBind:   "127.0.0.1:8080",
		UpdateCheck:    true,
		GPUDevices:     "all",
		GPUIntensity:   "balanced",
		Relay:          "auto",
		RelayServe:     true,
		RelayMax:       64,
		MinRelayTxFee:  0.0001, // = 10 base units per byte
	}
}

func DefaultDataDir() string {
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "Vyrion")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".vyrion"
	}
	return filepath.Join(home, ".vyrion")
}

// ParseFile reads key=value lines. '#' starts a comment. Repeatable keys
// (addnode) accumulate. Unknown keys are errors so typos don't go unnoticed.
func ParseFile(path string, c *Config) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if i := strings.Index(raw, " #"); i >= 0 {
			raw = strings.TrimSpace(raw[:i])
		}
		k, v, ok := strings.Cut(raw, "=")
		if !ok {
			return fmt.Errorf("%s:%d: expected key=value", path, line)
		}
		if err := c.Set(strings.TrimSpace(k), strings.TrimSpace(v)); err != nil {
			return fmt.Errorf("%s:%d: %w", path, line, err)
		}
	}
	return sc.Err()
}

// Set applies one setting by its conf/flag name.
func (c *Config) Set(k, v string) error {
	var err error
	if c.explicit == nil {
		c.explicit = map[string]bool{}
	}
	c.explicit[strings.ToLower(k)] = true
	switch strings.ToLower(k) {
	case "datadir":
		c.DataDir = v
	case "p2pinfer":
		c.P2PInfer = v == "1" || strings.EqualFold(v, "true")
	case "role":
		v = strings.ToLower(v)
		if v != "miner" && v != "validator" && v != "full" {
			return fmt.Errorf("role must be miner, validator or full")
		}
		c.Role = v
	case "listen":
		c.Listen = v
	case "externalurl":
		c.ExternalURL = NormalizePeerURL(v)
	case "addnode":
		c.AddNodes = append(c.AddNodes, NormalizePeerURL(v))
	case "maxpeers":
		c.MaxPeers, err = strconv.Atoi(v)
	case "rpcbind":
		c.RPCBind = v
	case "rpcport":
		c.RPCPort, err = strconv.Atoi(v)
	case "rpcuser":
		c.RPCUser = v
	case "rpcpassword":
		c.RPCPassword = v
	case "modelbackend":
		if v != "llamacpp" && v != "mock" && v != "mock-cheat" {
			return fmt.Errorf("modelbackend must be llamacpp or mock")
		}
		c.ModelBackend = v
	case "modelurl":
		c.ModelURL = strings.TrimRight(v, "/")
	case "modelid":
		c.ModelID = v
	case "principal":
		c.Principal = v
	case "genesisunix":
		c.GenesisUnix, err = strconv.ParseInt(v, 10, 64)
	case "epochsecs":
		c.EpochSecs, err = strconv.ParseInt(v, 10, 64)
	case "samplerate":
		c.SampleRate, err = strconv.ParseFloat(v, 64)
	case "spotchecks":
		c.SpotChecks, err = strconv.Atoi(v)
	case "chain":
		if v != "dfx" && v != "file" && v != "none" {
			return fmt.Errorf("chain must be dfx, file or none")
		}
		c.Chain = v
	case "dfxcanister":
		c.DfxCanister = v
	case "dfxnetwork":
		c.DfxNetwork = v
	case "dfxidentity":
		c.DfxIdentity = v
	case "logfile":
		c.LogFile = v
	case "printtoconsole":
		c.PrintToConsole, err = strconv.ParseBool(v)
	case "network", "testnet", "regtest":
		switch strings.ToLower(k) {
		case "testnet":
			if v == "1" {
				v = "test"
			}
		case "regtest":
			if v == "1" {
				v = "regtest"
			}
		}
		v = strings.ToLower(strings.TrimSuffix(strings.ToLower(v), "net"))
		if v != "main" && v != "test" && v != "regtest" {
			return fmt.Errorf("network must be main, test or regtest")
		}
		c.Network = v
	case "stratum":
		c.Stratum, err = strconv.ParseBool(v)
	case "stratumbind":
		c.StratumBind = v
	case "stratumport":
		c.StratumPort, err = strconv.Atoi(v)
	case "stratumdiff":
		c.StratumDiff, err = strconv.ParseFloat(v, 64)
	case "pool":
		c.Pool, err = strconv.ParseBool(v)
	case "poolport":
		c.PoolPort, err = strconv.Atoi(v)
	case "poolfee":
		c.PoolFee, err = strconv.ParseFloat(v, 64)
		if err == nil && (c.PoolFee < 0 || c.PoolFee > 10) {
			err = errors.New("must be from 0 to 10 (percent)")
		}
	case "poolpayinterval":
		c.PoolPayEvery, err = strconv.Atoi(v)
		if err == nil && (c.PoolPayEvery < 1 || c.PoolPayEvery > 1440) {
			err = errors.New("must be from 1 to 1440 (minutes)")
		}
	case "poolfeeaddress":
		c.PoolFeeAddr = v
	case "poolminpayout":
		c.PoolMinPayout, err = strconv.ParseFloat(v, 64)
		if err == nil && (c.PoolMinPayout < 0.01 || c.PoolMinPayout > 1e6) {
			err = errors.New("must be from 0.01 to 1000000 VYRN")
		}
	case "gen":
		c.Gen, err = strconv.ParseBool(v)
	case "genproclimit":
		c.GenProcLimit, err = strconv.Atoi(v)
	case "mineaddress":
		c.MineAddress = strings.TrimSpace(v)
	case "explorer":
		c.Explorer, err = strconv.ParseBool(v)
	case "explorerbind":
		v = strings.TrimSpace(v)
		if _, _, e := net.SplitHostPort(v); e != nil {
			return fmt.Errorf("explorerbind must be address:port, like 127.0.0.1:8080")
		}
		c.ExplorerBind = v
	case "upnp", "natpmp":
		c.UPnP, err = strconv.ParseBool(v)
	case "relay":
		v = strings.TrimSpace(v)
		switch strings.ToLower(v) {
		case "", "auto", "1", "true":
			c.Relay = "auto"
		case "0", "false", "off":
			c.Relay = "0"
		default:
			c.Relay = NormalizePeerURL(v)
		}
	case "seeds", "seednode", "dnsseed":
		c.Seeds, err = strconv.ParseBool(v)
	case "updatecheck":
		c.UpdateCheck, err = strconv.ParseBool(v)
	case "autoupdate":
		c.AutoUpdate, err = strconv.ParseBool(v)
	case "updateurl":
		c.UpdateURL = strings.TrimSpace(v)
	case "mineoffline":
		c.MineOffline, err = strconv.ParseBool(v)
	case "gpumine", "gpu":
		c.GPUMine, err = strconv.ParseBool(v)
	case "gpudevices":
		c.GPUDevices = strings.TrimSpace(v)
	case "gpuintensity":
		c.GPUIntensity = strings.ToLower(strings.TrimSpace(v))
	case "gpuallowcpu":
		c.GPUAllowCPU, err = strconv.ParseBool(v)
	case "relayserve":
		c.RelayServe, err = strconv.ParseBool(v)
	case "relaymax":
		c.RelayMax, err = strconv.Atoi(v)
	case "minrelaytxfee":
		c.MinRelayTxFee, err = strconv.ParseFloat(v, 64)
	case "walletnotify":
		c.WalletNotify = v
	case "blocknotify":
		c.BlockNotify = v
	case "paytxfee":
		c.PayTxFee, err = strconv.ParseFloat(v, 64)
	case "dogeapi":
		c.DogeAPI = v
	case "dogeapitoken":
		c.DogeAPIToken = v
	case "ltcapi":
		c.LtcAPI = v
	case "ltcapitoken":
		c.LtcAPIToken = v
	case "dashapi":
		c.DashAPI = v
	case "dashapitoken":
		c.DashAPIToken = v
	case "bchapi":
		c.BchAPI = v
	case "xrpapi":
		c.XrpAPI = v
	case "xlmapi":
		c.XlmAPI = v
	case "baseapi":
		c.BaseAPI = v
	case "basecontract":
		c.BaseContract = v
	case "baseusdc":
		c.BaseUSDC = v
	case "swapboard":
		c.SwapBoard, err = strconv.ParseBool(v)
	case "swapboardclaim":
		c.SwapBoardClaim, err = strconv.ParseBool(v)
	case "basedevappid":
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`).MatchString(v) {
			err = errors.New("letters, digits, - and _ only")
		}
		c.BaseAppID = v
	case "swapboardurl":
		if v != "" && v != "off" && !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			err = errors.New("an https:// address, or off")
		}
		c.SwapBoardURL = v
	case "swaptimescale":
		c.SwapTimeScale, err = strconv.ParseFloat(v, 64)
	case "lockmaxamount":
		c.LockMaxAmount, err = strconv.ParseFloat(v, 64)
		if err == nil && (c.LockMaxAmount < 0 || c.LockMaxAmount > 1e9) {
			err = errors.New("must be from 0 to 1000000000 VYRN")
		}
	default:
		return fmt.Errorf("unknown setting %q", k)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	return nil
}

// Validate checks cross-field rules after loading.
func (c *Config) Validate() error {
	if c.EpochSecs <= 0 {
		return fmt.Errorf("epochsecs must be > 0")
	}
	if c.SampleRate <= 0 || c.SampleRate > 1 {
		return fmt.Errorf("samplerate must be in (0,1]")
	}
	if c.SpotChecks < 1 {
		return fmt.Errorf("spotchecks must be >= 1")
	}
	if c.Role == "validator" && c.Chain == "dfx" && c.DfxCanister == "" {
		return fmt.Errorf("chain=dfx needs dfxcanister")
	}
	if c.RPCBind != "127.0.0.1" && c.RPCBind != "localhost" && c.RPCBind != "::1" && c.RPCPassword == "" {
		return fmt.Errorf("binding RPC to %s requires rpcpassword", c.RPCBind)
	}
	return nil
}

// Epoch returns the epoch number for a unix time (matches the mining canister).
func (c *Config) Epoch(unix int64) int64 {
	if unix < c.GenesisUnix {
		return 0
	}
	return (unix - c.GenesisUnix) / c.EpochSecs
}

// NormalizePeerURL turns "1.2.3.4", "host:9737" or "http://host" into a full
// peer URL with scheme and port, e.g. http://1.2.3.4:9737.
func NormalizePeerURL(v string) string {
	v = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(v), "/"))
	if v == "" {
		return ""
	}
	if !strings.Contains(v, "://") {
		v = "http://" + v
	}
	scheme, rest, _ := strings.Cut(v, "://")
	host := rest
	path := ""
	if i := strings.Index(rest, "/"); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	hasPort := false
	if strings.HasPrefix(host, "[") { // IPv6 literal
		hasPort = strings.Contains(host, "]:")
	} else {
		hasPort = strings.Contains(host, ":")
	}
	if !hasPort {
		host = fmt.Sprintf("%s:%d", host, DefaultP2PPort)
	}
	return scheme + "://" + host + path
}
