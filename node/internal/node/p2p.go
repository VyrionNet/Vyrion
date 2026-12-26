package node

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

type inferRequest struct {
	Prompt    string `json:"prompt"`
	MaxTokens int    `json:"max_tokens"`
	Requester string `json:"requester"`
}

// P2PHandler serves the public peer-to-peer API.
//
//	GET  /p2p/hello              signed node description
//	GET  /p2p/peers              peers we can vouch for
//	POST /p2p/infer              run a job (miners)
//	GET  /p2p/receipts?epoch=N   signed receipts for an epoch (miners)
//	GET  /p2p/transcript?job=ID  full job record for spot-checks (miners)
func (n *Node) P2PHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p2p/hello", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, n.Hello())
	})
	mux.HandleFunc("GET /p2p/peers", func(w http.ResponseWriter, r *http.Request) {
		urls := n.ActivePeerURLs()
		if urls == nil {
			urls = []string{}
		}
		writeJSON(w, 200, urls)
	})
	mux.HandleFunc("POST /p2p/infer", func(w http.ResponseWriter, r *http.Request) {
		if !n.Cfg.P2PInfer {
			writeErr(w, 404, "open inference is off on this node (p2pinfer=1 turns it on)")
			return
		}
		select { // at most two jobs at once from the network
		case n.inferSem <- struct{}{}:
			defer func() { <-n.inferSem }()
		default:
			writeErr(w, 503, "busy, retry later")
			return
		}
		var req inferRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxPromptBytes+4096)).Decode(&req); err != nil {
			writeErr(w, 400, "bad request")
			return
		}
		res, err := n.Infer(r.Context(), req.Prompt, req.MaxTokens, req.Requester)
		if errors.Is(err, ErrNotMiner) {
			writeErr(w, 403, err.Error())
			return
		}
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("GET /p2p/receipts", func(w http.ResponseWriter, r *http.Request) {
		e, err := strconv.ParseInt(r.URL.Query().Get("epoch"), 10, 64)
		if err != nil {
			writeErr(w, 400, "epoch required")
			return
		}
		writeJSON(w, 200, n.Store.Receipts(e))
	})
	mux.HandleFunc("GET /p2p/transcript", func(w http.ResponseWriter, r *http.Request) {
		t, ok := n.Store.Transcript(r.URL.Query().Get("job"))
		if !ok {
			writeErr(w, 404, "unknown job")
			return
		}
		writeJSON(w, 200, t)
	})
	return mux
}
