package agents

import "testing"

// Workers joining one by one end up covering every layer at least twice.
func TestShardPickSpanSpreads(t *testing.T) {
	for _, L := range []int{8, 28, 80} {
		for _, k := range []int{2, 5, 9} {
			lb := make([]int64, L)
			for i := range lb {
				lb[i] = 100
			}
			cov := make([]int, L)
			nodes := 0
			for {
				ok := true
				for _, c := range cov {
					ok = ok && c >= 2
				}
				if ok {
					break
				}
				a, b := shardPickSpan(lb, 10, 10, int64(k*100+20), cov, uint64(nodes*7919+1))
				if b <= a {
					t.Fatal("no span")
				}
				for l := a; l < b; l++ {
					cov[l]++
				}
				nodes++
				if nodes > 4*L {
					t.Fatalf("L=%d k=%d: never covered: %v", L, k, cov)
				}
			}
			ideal := (2*L + min(k, (L*6+9)/10) - 1) / min(k, (L*6+9)/10)
			if float64(nodes) > float64(ideal)*1.35+2 {
				t.Errorf("L=%d k=%d: %d nodes to cover twice (ideal %d): %v", L, k, nodes, ideal, cov)
			}
		}
	}
}
