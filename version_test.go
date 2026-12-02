package main

import "testing"

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{{"1.1.0", "1.0.9", true}, {"1.0.10", "1.0.9", true}, {"2.0.0", "1.99.99", true}, {"1.0.0", "1.0.0", false},
		{"1.0.0", "1.0.1", false}, {"v1.2.0", "1.1.0-dev+abc123", true}, {"1.1.0", "1.1.0-dev+abc", false}, {"junk", "1.0.0", false}}
	for _, c := range cases {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
