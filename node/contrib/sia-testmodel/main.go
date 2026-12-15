// Command sia-testmodel writes a small random GGUF model for testing SIA's
// pooled model on a private network (see contrib/e2e-sia-pooled.sh).
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/vyrion-network/vyrion-node/internal/shard/shardtest"
)

func main() {
	out := flag.String("o", "sia-test.gguf", "output file")
	layers := flag.Int("layers", 12, "layers")
	embd := flag.Int("embd", 128, "embedding size (multiple of 32)")
	flag.Parse()
	s := shardtest.Default
	s.Layers, s.Embd, s.FF = *layers, *embd, *embd*2
	if err := shardtest.Write(*out, s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
