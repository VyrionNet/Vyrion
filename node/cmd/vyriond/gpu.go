package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/vyrion-network/vyrion-node/internal/chainnode"
	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/gpuminer"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

// gpuSettings are remembered in the data folder so GPU mining resumes after a
// restart (including after an in-wallet update).
type gpuSettings struct {
	Enabled   bool   `json:"enabled"`
	Devices   []int  `json:"devices,omitempty"` // empty = all GPUs
	Intensity string `json:"intensity"`
	Address   string `json:"address,omitempty"`
}

func parseDevices(s string) ([]int, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "all" {
		return nil, nil
	}
	var out []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("devices must be \"all\" or GPU numbers like \"0,1\"")
		}
		out = append(out, n)
	}
	return out, nil
}

func rawString(p []json.RawMessage, i int) (string, bool) {
	if len(p) <= i {
		return "", false
	}
	var s string
	if json.Unmarshal(p[i], &s) == nil {
		return s, true
	}
	return strings.Trim(string(p[i]), `"`), true
}

// setupGPU creates the GPU miner, its RPC methods, and resumes saved mining.
func setupGPU(cfg *config.Config, svc *chainnode.Service, methods map[string]rpc.Method, log *slog.Logger, waitAI func()) *gpuminer.Miner {
	file := filepath.Join(cfg.DataDir, "gpu-settings.json")
	tuneFile := filepath.Join(cfg.DataDir, "gpu-tune.json")
	var set gpuSettings
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &set)
	}
	if set.Intensity == "" {
		set.Intensity = cfg.GPUIntensity
	}
	save := func() {
		b, _ := json.MarshalIndent(set, "", "  ")
		_ = os.WriteFile(file, b, 0o600)
	}
	g := &gpuminer.Miner{Log: log}
	g.Source = func(dev int, round uint32) (*gpuminer.Work, error) {
		j, err := svc.MiningWork(set.Address, "vyriond gpu", uint32(dev), round)
		if err != nil {
			return nil, err
		}
		return &gpuminer.Work{Header: j.Header, Target: j.Target, Height: j.Height, Submit: j.Submit, Stale: j.Stale}, nil
	}
	start := func() error {
		return g.Start(gpuminer.Config{Devices: set.Devices, Intensity: set.Intensity, AllowCPU: cfg.GPUAllowCPU, TuneFile: tuneFile})
	}

	methods["listgpus"] = rpc.Method{Help: "OpenCL GPUs the built-in GPU miner can use.", Fn: func(p []json.RawMessage) (any, error) {
		devs, err := gpuminer.ListDevices(cfg.GPUAllowCPU)
		if err != nil {
			return map[string]any{"devices": []any{}, "error": err.Error()}, nil
		}
		return map[string]any{"devices": devs}, nil
	}}
	methods["setgpumining"] = rpc.Method{Help: "setgpumining on ( \"devices\" \"intensity\" \"address\" )\nStart/stop the built-in GPU miner. devices: \"all\" or \"0,1\"; intensity: low | balanced | max (low keeps the desktop smooth).", Fn: func(p []json.RawMessage) (any, error) {
		on, _ := rawString(p, 0)
		enable, err := strconv.ParseBool(on)
		if err != nil {
			return nil, errors.New("first argument must be true or false")
		}
		if s, ok := rawString(p, 1); ok {
			d, err := parseDevices(s)
			if err != nil {
				return nil, err
			}
			set.Devices = d
		}
		if s, ok := rawString(p, 2); ok && s != "" {
			set.Intensity = strings.ToLower(s)
		}
		if s, ok := rawString(p, 3); ok {
			set.Address = strings.TrimSpace(s)
		}
		if !enable {
			g.Stop()
			set.Enabled = false
			save()
			return g.Status(), nil
		}
		if err := start(); err != nil {
			return nil, err
		}
		set.Enabled = true
		save()
		return g.Status(), nil
	}}
	methods["getgpuminerinfo"] = rpc.Method{Help: "getgpuminerinfo ( since_seq )\nGPU miner status per device, plus the live event feed after since_seq.", Fn: func(p []json.RawMessage) (any, error) {
		var since uint64
		if s, ok := rawString(p, 0); ok {
			since, _ = strconv.ParseUint(s, 10, 64)
		}
		evs, seq := g.Events(since, 200)
		st := g.Status()
		return map[string]any{"running": st.Running, "intensity": st.Intensity, "hashrate": st.HashRate, "blocks": st.Blocks,
			"devices": st.Devices, "error": st.Error, "address": set.Address, "selected": set.Devices, "events": evs, "seq": seq}, nil
	}}
	methods["gpuretune"] = rpc.Method{Help: "Forget saved GPU tuning and measure again (restarts GPU mining if it is on).", Fn: func(p []json.RawMessage) (any, error) {
		running := g.Running()
		g.Stop()
		if err := gpuminer.ClearTuning(tuneFile); err != nil {
			return nil, err
		}
		if running {
			if err := start(); err != nil {
				return nil, err
			}
		}
		return "tuning cleared", nil
	}}
	// getmininginfo also reports the GPU miner.
	if mi, ok := methods["getmininginfo"]; ok {
		methods["getmininginfo"] = rpc.Method{Help: mi.Help, Fn: func(p []json.RawMessage) (any, error) {
			res, err := mi.Fn(p)
			if m, ok := res.(map[string]any); ok && err == nil {
				st := g.Status()
				m["gpu_mining"], m["gpu_hashrate"], m["gpu_devices"], m["gpu_blocks"] = st.Running, st.HashRate, len(st.Devices), st.Blocks
			}
			return res, err
		}}
	}

	if cfg.GPUMine || set.Enabled {
		if cfg.GPUMine {
			if d, err := parseDevices(cfg.GPUDevices); err == nil && d != nil {
				set.Devices = d
			}
			if cfg.GPUIntensity != "" && !set.Enabled {
				set.Intensity = cfg.GPUIntensity
			}
		}
		go func() {
			// Resume GPU mining after the AI engine has loaded its model:
			// both want the graphics card's memory, and the miner would win.
			waitAI()
			if err := start(); err != nil {
				log.Warn("GPU mining not started", "err", err)
			}
		}()
	}
	return g
}
