package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/agents"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/board"
	"github.com/vyrion-network/vyrion-node/internal/chainnode"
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
	stratumURL string, bd *board.Board, log *slog.Logger) (*http.Server, error) {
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
		Log:       log,
		Board:     bd,
		BaseAppID: cfg.BaseAppID,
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

// swapBoard builds the swap offer board (config swapboard=1, with the public
// explorer): sellers' wallets publish offers to it; buyers on Base take them
// at /swap. The board holds no coins and cannot move any.
func swapBoard(cfg *config.Config, params *blockchain.Params, svc *chainnode.Service, log *slog.Logger) (*board.Board, error) {
	if !cfg.SwapBoard {
		return nil, nil
	}
	uc, _, err := chainnode.BaseFor(params.Name, cfg.BaseAPI, cfg.BaseContract, cfg.BaseUSDC)
	if err != nil {
		return nil, err
	}
	if uc == nil {
		log.Warn("swapboard=1 but no Base swap contract is set (basecontract): the offer board is off")
		return nil, nil
	}
	sv := chainnode.SwapVyrion{S: svc}
	bd := &board.Board{
		Dir:     filepath.Join(cfg.DataDir, "swapboard-"+params.Name),
		Network: params.Name,
		VerifyVyrion: func(address, sig, message string) bool {
			ok, err := svc.Wallet.VerifyMessage(address, sig, message)
			return err == nil && ok
		},
		ValidVyrion: sv.ValidAddress,
		Base:        uc.RPC,
		USDC:        uc.USDC,
		ChainID:     uc.ChainID,
		HTLC:        uc.HTLC,
		Ready:       uc.Check, // the contract's code must be exactly the Vyrion swap contract
		Lock: func(id string) (board.LockView, bool) {
			l, ok := sv.Lock(id)
			if !ok {
				return board.LockView{}, false
			}
			return board.LockView{Status: l.Status, Claim: l.Claim, Amount: l.Amount, Hash: hex.EncodeToString(l.Hash[:]),
				ExpiryTime: l.ExpiryTime, Confs: int(l.Confirmations), Recommend: int(l.Recommended)}, true
		},
	}
	if cfg.SwapBoardClaim {
		bd.ClaimFor = func(lockID, secretHex string) (string, error) {
			var sec [32]byte
			b, err := hex.DecodeString(secretHex)
			if err != nil || len(b) != 32 {
				return "", errors.New("bad secret")
			}
			copy(sec[:], b)
			return sv.Claim(lockID, sec)
		}
		go bd.Watch(make(chan struct{}))
	}
	log.Info("swap offer board on", "contract", uc.HTLC.String(), "claims", cfg.SwapBoardClaim)
	return bd, nil
}
