package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHasWorldCIDR(t *testing.T) {
	cases := map[string]bool{"0.0.0.0/0": true, "::/0": true, " 0.0.0.0/0 ": true, "10.0.0.0/8": false, "1.2.3.4/32": false, "junk": false}
	for c, want := range cases {
		if got := hasWorldCIDR([]string{c}); got != want {
			t.Errorf("hasWorldCIDR(%q) = %v, want %v", c, got, want)
		}
	}
}

func TestBodyHeaderToken(t *testing.T) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"header":{"token":" abc "},"payload":{}}`))
	if got := bodyHeaderToken(r); got != "abc" {
		t.Fatalf("got %q", got)
	}
	if bodyHeaderToken(httptest.NewRequest("POST", "/", strings.NewReader("not json"))) != "" {
		t.Fatal("non-JSON must yield no token")
	}
}
