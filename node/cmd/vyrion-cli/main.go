// vyrion-cli — command-line RPC client for vyriond (bitcoin-cli style).
//
//	vyrion-cli [-datadir DIR] [-rpcport N] [-rpcuser U -rpcpassword P] <method> [params...]
//	vyrion-cli -wallet FILE [-network main] signoffline <hex> [from]   (offline signer, no node)
//
// Params that parse as JSON (numbers, true/false, objects) are sent as JSON;
// anything else is sent as a string.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// BuildParams converts CLI words into JSON-RPC params.
func BuildParams(words []string) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(words))
	for _, w := range words {
		var v any
		if json.Unmarshal([]byte(w), &v) == nil {
			out = append(out, json.RawMessage(w))
			continue
		}
		b, _ := json.Marshal(w)
		out = append(out, b)
	}
	return out
}

func run(args []string, stdout, stderr io.Writer) int {
	def := config.Defaults()
	fs := flag.NewFlagSet("vyrion-cli", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("datadir", def.DataDir, "data directory (for .cookie)")
	host := fs.String("rpcconnect", "127.0.0.1", "RPC host")
	port := fs.Int("rpcport", def.RPCPort, "RPC port")
	user := fs.String("rpcuser", "", "RPC user (default: cookie)")
	pass := fs.String("rpcpassword", "", "RPC password (default: cookie)")
	walletFile := fs.String("wallet", "", "wallet file for signoffline (no node needed)")
	network := fs.String("network", def.Network, "network for signoffline (main|test|regtest)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: vyrion-cli [options] <method> [params...]   (try: vyrion-cli help)")
		return 2
	}
	if fs.Arg(0) == "signoffline" {
		return signOffline(*walletFile, *network, fs.Args()[1:], os.Stdin, stdout, stderr)
	}
	u, p := *user, *pass
	if p == "" {
		var err error
		if u, p, err = rpc.ReadCookie(*dataDir); err != nil {
			fmt.Fprintf(stderr, "error: could not read RPC credentials from %s/.cookie (is vyriond running?): %v\n", *dataDir, err)
			return 1
		}
	}
	method := fs.Arg(0)
	openUI := method == "openwallet"
	if openUI {
		method = "getuiurl"
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "1.0", "id": "vyrion-cli", "method": method, "params": BuildParams(fs.Args()[1:]),
	})
	req, _ := http.NewRequest(http.MethodPost, "http://"+net.JoinHostPort(*host, fmt.Sprint(*port))+"/", bytes.NewReader(body))
	req.SetBasicAuth(u, p)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "error: couldn't connect to vyriond at %s:%d: %v\n", *host, *port, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		fmt.Fprintln(stderr, "error: incorrect rpcuser or rpcpassword")
		return 1
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		fmt.Fprintln(stderr, "error: bad response:", err)
		return 1
	}
	if r.Error != nil {
		fmt.Fprintf(stderr, "error code: %d\nerror message:\n%s\n", r.Error.Code, r.Error.Message)
		return 1
	}
	if openUI {
		var url string
		_ = json.Unmarshal(r.Result, &url)
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(stdout, "Open this link in your browser within 2 minutes:\n%s\n", url)
		}
		return 0
	}
	// Strings print raw (like bitcoin-cli); everything else pretty JSON.
	var s string
	if json.Unmarshal(r.Result, &s) == nil {
		fmt.Fprintln(stdout, strings.TrimRight(s, "\n"))
		return 0
	}
	if string(r.Result) == "null" {
		return 0
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, r.Result, "", "  ") == nil {
		fmt.Fprintln(stdout, pretty.String())
	} else {
		fmt.Fprintln(stdout, string(r.Result))
	}
	return 0
}
