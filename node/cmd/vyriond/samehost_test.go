package main

import "testing"

func TestSameHost(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"http://77.216.203.102:9737", "http://77.216.203.102:9737/", true},
		{"http://localhost:9737", "http://127.0.0.1:9737", true},  // name resolving to the same address
		{"http://localhost:9737", "http://127.0.0.1:9738", false}, // other port
		{"http://24.115.249.51:9737", "http://77.216.203.102:9737", false},
		{"http://vyrionnet.com:9737", "", false},
	}
	for _, c := range cases {
		if got := sameHost(c.a, c.b); got != c.want {
			t.Errorf("sameHost(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
