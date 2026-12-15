package shard

import "testing"

func TestDraftAndSampler(t *testing.T) {
	h := []int32{5, 6, 7, 8, 9, 10, 1, 2, 6, 7, 8}
	d := Draft(h, 4)
	if len(d) != 4 || d[0] != 9 || d[1] != 10 || d[3] != 2 {
		t.Fatal(d)
	}
	if Draft([]int32{1, 2, 3}, 4) != nil {
		t.Fatal("draft from nothing")
	}
	c := []Cand{{3, 10}, {4, 2}, {5, 1}}
	if NewSampler(0, 0.9, 1).Pick(c, nil) != 3 {
		t.Fatal("greedy")
	}
	s := NewSampler(1, 0.95, 1)
	n := map[int32]int{}
	for i := 0; i < 1000; i++ {
		n[s.Pick(c, nil)]++
	}
	if n[3] < 990 {
		t.Fatal(n)
	}
	s2 := NewSampler(5, 1, 2)
	n = map[int32]int{}
	for i := 0; i < 2000; i++ {
		n[s2.Pick(c, nil)]++
	}
	if n[4] == 0 || n[5] == 0 {
		t.Fatal(n)
	}
}
