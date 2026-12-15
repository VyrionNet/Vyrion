// vyrion-gpuminer: Vyrion's GPU miner (the same OpenCL Scrypt kernel as the
// wallet's built-in GPU miner) as a standalone Stratum miner for mining rigs
// such as HiveOS. It needs no Vyrion node on the rig: point it at any Vyrion
// node's Stratum port (3333) or a pool.
//
//	vyrion-gpuminer -o stratum+tcp://vyrionnet.com:3333 -u <your V address>.rig1 -p x
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/gpuminer"
	"github.com/vyrion-network/vyrion-node/internal/poolminer"
)

const version = "1.0.0"

type multi []string

func (m *multi) String() string { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error {
	for _, s := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ';' || r == '\n' }) {
		*m = append(*m, s)
	}
	return nil
}

func main() {
	var urls multi
	flag.Var(&urls, "o", "Stratum URL, e.g. stratum+tcp://host:3333 (repeat or comma-separate for failover)")
	user := flag.String("u", "", "worker: your Vyrion address, optionally .rigname (e.g. VAbc….rig1)")
	pass := flag.String("p", "x", "password")
	devs := flag.String("d", "", "GPUs to use, e.g. 0,1,3 (default: all)")
	inten := flag.String("i", "max", "intensity: low | balanced | max")
	api := flag.String("api", "127.0.0.1:60068", "local stats API address (empty = off); HiveOS reads it")
	list := flag.Bool("list", false, "list OpenCL GPUs and exit")
	allowCPU := flag.Bool("cpu", false, "also use OpenCL CPU devices (testing)")
	tune := flag.String("tune-file", "", "where per-GPU tuning is saved (default: next to the program)")
	ver := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if *ver {
		fmt.Println("vyrion-gpuminer", version)
		return
	}
	if *list {
		ds, err := gpuminer.ListDevices(*allowCPU)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for _, d := range ds {
			fmt.Printf("GPU%d  %s  (%s, %d MB, %d CUs, driver %s)\n", d.Index, d.Name, d.Platform, d.GlobalMemMB, d.ComputeUnits, d.Driver)
		}
		if len(ds) == 0 {
			fmt.Println("no OpenCL GPUs found")
		}
		return
	}
	if len(urls) == 0 || *user == "" {
		fmt.Fprintln(os.Stderr, "usage: vyrion-gpuminer -o stratum+tcp://<node>:3333 -u <your Vyrion address>[.rig] -p x [-i max] [-d 0,1]")
		os.Exit(2)
	}
	if addr, _, _ := strings.Cut(*user, "."); !strings.HasPrefix(addr, "V") && !strings.HasPrefix(addr, "t") {
		log.Warn("the worker name should start with your Vyrion address (mainnet addresses start with V)", "worker", *user)
	}
	var pick []int
	if *devs != "" {
		for _, s := range strings.Split(*devs, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil {
				fmt.Fprintln(os.Stderr, "bad -d:", s)
				os.Exit(2)
			}
			pick = append(pick, n)
		}
	}
	tf := *tune
	if tf == "" {
		if exe, err := os.Executable(); err == nil {
			tf = filepath.Join(filepath.Dir(exe), "vyrion-gpuminer-tune.json")
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	pc := &poolminer.Client{URLs: urls, User: *user, Pass: *pass, Agent: "vyrion-gpuminer/" + version, Log: log}
	go pc.Run(ctx)
	m := &gpuminer.Miner{Source: pc.Work, Log: log, Shares: true}
	if err := m.Start(gpuminer.Config{Devices: pick, Intensity: *inten, AllowCPU: *allowCPU, TuneFile: tf}); err != nil {
		fmt.Fprintln(os.Stderr, "cannot start mining:", err)
		os.Exit(1)
	}
	start := time.Now()
	if *api != "" {
		go serveAPI(ctx, *api, m, pc, start, log)
	}
	log.Info("vyrion-gpuminer started", "version", version, "pools", urls.String(), "worker", *user, "intensity", *inten)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			m.Stop()
			return
		case <-t.C:
			st, ps := m.Status(), pc.State()
			var parts []string
			for _, d := range st.Devices {
				parts = append(parts, fmt.Sprintf("GPU%d %s %s", d.Index, rate(d.HashRate), d.State))
			}
			conn := "connected"
			if !ps.Connected {
				conn = "NOT connected: " + ps.Error
			}
			fmt.Printf("%s | total %s | shares %d accepted, %d rejected, %d stale | blocks %d | diff %.4g | %s\n",
				strings.Join(parts, " | "), rate(st.HashRate), ps.Accepted, ps.Rejected, ps.Stale, ps.Blocks, ps.Difficulty, conn)
		}
	}
}

func rate(h float64) string {
	switch {
	case h >= 1e9:
		return fmt.Sprintf("%.2f GH/s", h/1e9)
	case h >= 1e6:
		return fmt.Sprintf("%.2f MH/s", h/1e6)
	case h >= 1e3:
		return fmt.Sprintf("%.2f kH/s", h/1e3)
	}
	return fmt.Sprintf("%.0f H/s", h)
}

// Stats is what the local API returns (HiveOS's h-stats.sh reads it).
type Stats struct {
	Miner    string          `json:"miner"`
	Version  string          `json:"version"`
	Algo     string          `json:"algo"`
	Uptime   int64           `json:"uptime"`
	Hashrate float64         `json:"hashrate"` // H/s, all GPUs
	GPUs     []GPU           `json:"gpus"`
	Pool     poolminer.State `json:"pool"`
	Error    string          `json:"error,omitempty"`
}

type GPU struct {
	Index    int     `json:"index"`
	Name     string  `json:"name"`
	Hashrate float64 `json:"hashrate"` // H/s
	Accepted uint64  `json:"accepted"`
	Rejected uint64  `json:"rejected"`
	HWErrors uint64  `json:"hw_errors"`
	State    string  `json:"state"`
	Detail   string  `json:"detail,omitempty"`
}

func serveAPI(ctx context.Context, addr string, m *gpuminer.Miner, pc *poolminer.Client, start time.Time, log *slog.Logger) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		st := m.Status()
		out := Stats{Miner: "vyrion-gpuminer", Version: version, Algo: "scrypt", Uptime: int64(time.Since(start).Seconds()),
			Hashrate: st.HashRate, Pool: pc.State(), Error: st.Error, GPUs: []GPU{}}
		for _, d := range st.Devices {
			out.GPUs = append(out.GPUs, GPU{Index: d.Index, Name: d.Name, Hashrate: d.HashRate, Accepted: d.Blocks, Rejected: d.Rejected,
				HWErrors: d.HWErrors, State: d.State, Detail: d.Detail})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Warn("stats API not started", "addr", addr, "err", err)
		return
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	_ = srv.Serve(ln)
}
