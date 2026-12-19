// Command fakexrpl is a simulated XRP Ledger for the swap end-to-end test
// (see internal/altcoin/xrpltest for what it enforces). A ledger closes
// every -every.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin/xrpltest"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:47110", "address")
	every := flag.Duration("every", time.Second, "ledger interval")
	flag.Parse()
	l := xrpltest.New()
	l.Log = true
	go func() {
		for range time.Tick(*every) {
			l.Close()
		}
	}()
	log.Printf("fake XRP Ledger on %s, a ledger every %s", *listen, *every)
	log.Fatal(http.ListenAndServe(*listen, l.Handler()))
}
