package main

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// signOffline signs a transfer from createrawtransaction with a wallet file,
// with no node and no network (for a cold-storage machine):
//
//	vyrion-cli -wallet /path/to/wallet.dat [-network main] signoffline <hex> [from-address]
//
// The passphrase of an encrypted wallet is read from VYRION_WALLET_PASSPHRASE
// or, if that is not set, from the first line of standard input. What is
// being signed goes to stderr; the signed hex (for sendrawtransaction on an
// online node) goes to stdout.
func signOffline(walletFile, network string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(stderr, "error:", err); return 1 }
	if walletFile == "" {
		return fail(errors.New("signoffline needs -wallet /path/to/wallet.dat (a copy is fine)"))
	}
	if len(args) < 1 || len(args) > 2 {
		return fail(errors.New("usage: vyrion-cli -wallet FILE [-network main] signoffline <hex> [from-address]"))
	}
	p, err := blockchain.ParamsFor(network)
	if err != nil {
		return fail(err)
	}
	t, err := blockchain.DecodeUnsigned(args[0], p.Magic)
	if err != nil {
		return fail(err)
	}
	w, err := wallet.OpenFile(walletFile)
	if err != nil {
		return fail(fmt.Errorf("open wallet: %w", err))
	}
	w.SetNetwork(p.AddrVersion)
	var from blockchain.AddrHash
	switch {
	case len(t.PubKey) > 0:
		from = t.From()
	case len(args) == 2:
		if from, err = w.ParseAddress(args[1]); err != nil {
			return fail(fmt.Errorf("from address: %w", err))
		}
	default:
		return fail(errors.New("the transaction names no sender: add the from address after the hex"))
	}
	if _, mine := w.Hashes()[from]; !mine {
		return fail(fmt.Errorf("%s is not in this wallet", blockchain.EncodeAddress(from, p.AddrVersion)))
	}
	if w.Info().Encrypted {
		pass := os.Getenv("VYRION_WALLET_PASSPHRASE")
		if pass == "" {
			fmt.Fprint(stderr, "wallet passphrase: ")
			line, _ := bufio.NewReader(stdin).ReadString('\n')
			pass = strings.TrimRight(line, "\r\n")
		}
		if err := w.Unlock(pass, 60); err != nil {
			return fail(fmt.Errorf("unlock: %w", err))
		}
	}
	k, err := w.KeyFor(from)
	if err != nil {
		return fail(err)
	}
	if err := blockchain.SignTransfer(t, k, blockchain.MinRelayFeeRate); err != nil {
		return fail(err)
	}
	coins := func(u uint64) string { return fmt.Sprintf("%d.%08d", u/blockchain.Coin, u%blockchain.Coin) }
	fmt.Fprintf(stderr, "network %s\nfrom    %s\nto      %s\namount  %s VYRN\nfee     %s VYRN\nnonce   %d\n",
		p.Name, blockchain.EncodeAddress(from, p.AddrVersion), blockchain.EncodeAddress(t.To, p.AddrVersion), coins(t.Amount), coins(t.Fee), t.Nonce)
	if len(t.Message) > 0 {
		fmt.Fprintf(stderr, "memo    %q\n", t.Message)
	}
	fmt.Fprintf(stderr, "txid    %s\n", t.ID())
	fmt.Fprintln(stdout, hex.EncodeToString(t.Bytes()))
	return 0
}
