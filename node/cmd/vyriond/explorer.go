package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/agents"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/explorer"
	"github.com/vyrion-network/vyrion-node/internal/node"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/ui"
)

// publicExplorer builds the public explorer's web server (config explorer=1).
// It gets its own copy of only the read-only methods in
// explorer.AllowedMethods, plus sendrawtransaction for broadcasting, so it can
// never reach the wallet, mining controls or any other node method.
func publicExplorer(cfg *config.Config, params *blockchain.Params, methods map[string]rpc.Method, am *agents.Manager,
	stratumURL string, log *slog.Logger) (*http.Server, error) {
	allowed := make(map[string]rpc.Method, len(explorer.AllowedMethods))
	for _, name := range explorer.AllowedMethods {
		m, ok := methods[name]
		if !ok {
			return nil, fmt.Errorf("explorer: node has no %s method", name)
		}
		allowed[name] = m
	}
	send, ok := methods["sendrawtransaction"]
	if !ok {
		return nil, errors.New("explorer: node has no sendrawtransaction method")
	}
	call := func(m rpc.Method, params ...any) (any, error) {
		raw := make([]json.RawMessage, len(params))
		for i, p := range params {
			b, err := json.Marshal(p)
			if err != nil {
				return nil, err
			}
			raw[i] = b
		}
		return m.Fn(raw)
	}
	ex := &explorer.Server{
		Call: func(method string, params ...any) (any, error) {
			m, ok := allowed[method]
			if !ok {
				return nil, fmt.Errorf("%s is not available in the public explorer", method)
			}
			return call(m, params...)
		},
		Broadcast: func(hex string) (any, error) { return call(send, hex) },
		Avatar: func(ctx context.Context, id string) []byte {
			return am.AvatarPNG(ctx, id, true)
		},
		Assets: ui.StaticFS(),
		Info: explorer.Info{Network: params.Name, Version: node.Version, ChainID: params.Magic, AddrVersion: params.AddrVersion,
			HybridHeight: params.HybridHeight, Stratum: stratumURL, P2P: cfg.ExternalURL},
		Log: log,
	}
	return &http.Server{
		Addr:              cfg.ExplorerBind,
		Handler:           ex.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second, // places may be fetched from the builder's node
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}, nil
}
