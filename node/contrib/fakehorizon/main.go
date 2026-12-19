// Command fakehorizon is a simulated Stellar network with a Horizon-like
// API for the swap end-to-end test (see internal/altcoin/xlmtest for what
// it enforces). A ledger closes every -every. /friendbot?addr= funds an
// account with 10,000 XLM.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin/xlmtest"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:47120", "address")
	every := flag.Duration("every", time.Second, "ledger interval")
	flag.Parse()
	l := xlmtest.New()
	l.Log = true
	go func() {
		for range time.Tick(*every) {
			l.Close()
		}
	}()
	log.Printf("fake Stellar Horizon on %s, a ledger every %s", *listen, *every)
	log.Fatal(http.ListenAndServe(*listen, l.Handler()))
}
