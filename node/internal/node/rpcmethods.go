package node

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

// RPCMethods exposes the node over JSON-RPC. `stop` is called by the "stop" method.
func (n *Node) RPCMethods(stop func()) map[string]rpc.Method {
	return map[string]rpc.Method{
		"getinfo": {Help: "Node, network and mining summary.", Fn: func(p []json.RawMessage) (any, error) {
			jobs, tokens, up := n.Stats()
			return map[string]any{
				"version":         Version,
				"protocolversion": ProtocolVersion,
				"node_id":         n.ID.ID,
				"role":            n.Cfg.Role,
				"model_id":        n.Backend.ModelID(),
				"principal":       n.Cfg.Principal,
				"epoch":           n.CurrentEpoch(),
				"connections":     len(n.ActivePeerURLs()),
				"jobs_served":     jobs,
				"tokens_served":   tokens,
				"uptime":          int64(up.Seconds()),
				"poi_reports":     n.Chain.Name(),
				"connections_all": len(n.Peers()),
			}, nil
		}},
		"getnodeid": {Help: "This node's ID and public key.", Fn: func(p []json.RawMessage) (any, error) {
			return map[string]string{"node_id": n.ID.ID, "pubkey": n.ID.PubHex()}, nil
		}},
		"getnetworkinfo": {Help: "P2P settings and peer counts.", Fn: func(p []json.RawMessage) (any, error) {
			peers := n.Peers()
			byRole := map[string]int{}
			for _, pr := range peers {
				if pr.Hello != nil {
					byRole[pr.Hello.Role]++
				}
			}
			return map[string]any{
				"version": Version, "protocolversion": ProtocolVersion, "listen": n.Cfg.Listen,
				"externalurl": n.Cfg.ExternalURL, "known_peers": len(peers),
				"connections": len(n.ActivePeerURLs()), "peers_by_role": byRole,
			}, nil
		}},
		"getpeerinfo": {Help: "Known peers with their signed hello.", Fn: func(p []json.RawMessage) (any, error) {
			return n.Peers(), nil
		}},
		"addnode": {Help: "addnode \"url\"\nAdd a peer, e.g. http://203.0.113.5:9737", Fn: func(p []json.RawMessage) (any, error) {
			u, err := rpc.String(p, 0, "", true)
			if err != nil {
				return nil, err
			}
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				return nil, rpc.ParamError{Msg: "url must start with http:// or https://"}
			}
			n.AddPeer(strings.TrimRight(u, "/"))
			go n.RefreshPeers(context.Background())
			return nil, nil
		}},
		"getpoiinfo": {Help: "Proof-of-Inference: epoch, role and this epoch's AI work.", Fn: func(p []json.RawMessage) (any, error) {
			e := n.CurrentEpoch()
			rs := n.Store.Receipts(e)
			var tok int
			for _, r := range rs {
				tok += r.NumTokens
			}
			end := n.Cfg.GenesisUnix + (e+1)*n.Cfg.EpochSecs
			return map[string]any{
				"epoch": e, "epoch_secs": n.Cfg.EpochSecs, "seconds_left": end - n.Now().Unix(),
				"genesis_unix": n.Cfg.GenesisUnix, "started": n.Now().Unix() >= n.Cfg.GenesisUnix,
				"role": n.Cfg.Role, "model_id": n.Backend.ModelID(), "principal": n.Cfg.Principal,
				"jobs_this_epoch": len(rs), "tokens_this_epoch": tok,
				"last_validated": n.LastValidated(),
			}, nil
		}},
		"listreceipts": {Help: "listreceipts ( epoch )\nSigned work receipts (default: current epoch).", Fn: func(p []json.RawMessage) (any, error) {
			e, err := rpc.Int(p, 0, n.CurrentEpoch())
			if err != nil {
				return nil, err
			}
			return n.Store.Receipts(e), nil
		}},
		"infer": {Help: "infer \"prompt\" ( max_tokens )\nRun a job locally (miners) and return text + signed receipt.", Fn: func(p []json.RawMessage) (any, error) {
			prompt, err := rpc.String(p, 0, "", true)
			if err != nil {
				return nil, err
			}
			max, err := rpc.Int(p, 1, 128)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			return n.Infer(ctx, prompt, int(max), "rpc")
		}},
		"validateepoch": {Help: "validateepoch epoch ( submit )\nValidators: check miners' work for a finished epoch.", Fn: func(p []json.RawMessage) (any, error) {
			if n.Cfg.Role != "validator" {
				return nil, fmt.Errorf("this node is not a validator (set role=validator)")
			}
			e, err := rpc.Int(p, 0, n.CurrentEpoch()-1)
			if err != nil {
				return nil, err
			}
			if e >= n.CurrentEpoch() {
				return nil, fmt.Errorf("epoch %d has not finished", e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			submit := len(p) > 1 && strings.TrimSpace(string(p[1])) == "true"
			if submit {
				return n.ValidateAndSubmit(ctx, e), nil
			}
			return n.EvaluateEpoch(ctx, e), nil
		}},
		"getvalidation": {Help: "getvalidation epoch\nA validator's stored verdict for an epoch.", Fn: func(p []json.RawMessage) (any, error) {
			e, err := rpc.Int(p, 0, n.CurrentEpoch()-1)
			if err != nil {
				return nil, err
			}
			r, ok := n.Validated(e)
			if !ok {
				return nil, fmt.Errorf("epoch %d not validated by this node", e)
			}
			return r, nil
		}},
		"uptime": {Help: "Seconds since the daemon started.", Fn: func(p []json.RawMessage) (any, error) {
			_, _, up := n.Stats()
			return int64(up.Seconds()), nil
		}},
		"stop": {Help: "Stop the daemon.", Fn: func(p []json.RawMessage) (any, error) {
			go func() { time.Sleep(200 * time.Millisecond); stop() }()
			return "Vyrion server stopping", nil
		}},
	}
}
