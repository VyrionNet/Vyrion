// vyrion-quantum-address shows a wallet's first address and its quantum-ready
// twin (0.20, blockchain/hybrid.go). It only reads an existing wallet.dat and
// saves the derived SLH-DSA public key into it: it never starts a node, never
// creates a wallet, and refuses while a node is using the folder.
//
//	vyrion-quantum-address [data folder]      (default: the standard Vyrion folder)
package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/config"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

var errAlreadyRunning = errors.New("already running")

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "\nERROR:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := config.DefaultDataDir()
	if len(os.Args) > 1 {
		dir = strings.Trim(strings.TrimSpace(strings.Join(os.Args[1:], " ")), `"`)
	}
	dir = strings.TrimRight(dir, `\/`)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	fmt.Println("Data folder:     " + dir)
	path := filepath.Join(dir, wallet.FileName)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return fmt.Errorf("no wallet.dat in %s - check the folder (nothing was changed)", dir)
	}
	unlock, err := lockDataDir(filepath.Join(dir, "vyriond.lock"))
	if errors.Is(err, errAlreadyRunning) {
		return fmt.Errorf("a Vyrion node is running with this folder - stop it first (close it, or vyrion-cli stop), then run this again")
	}
	if err != nil {
		return err
	}
	defer unlock()
	w, err := wallet.OpenFile(path)
	if err != nil {
		return err
	}
	w.SetNetwork(blockchain.Mainnet.AddrVersion)
	q, err := w.QuantumAddress(0)
	if errors.Is(err, wallet.ErrLocked) {
		fmt.Print("This wallet is encrypted. Passphrase: ")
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
