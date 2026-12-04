package mcp

import (
	"slices"
	"testing"
)

func TestInsufficientBearerScope(t *testing.T) {
	tests := []struct {
		name       string
		header     string
		want       []string
		recognized bool
	}{
		{"Bearer", `Bearer scope="write read", error="insufficient_scope"`, []string{"write", "read"}, true},
		{"multiple challenges", `Basic realm="a,b", Bearer error="insufficient_scope", scope="write", Digest scope="other"`, []string{"write"}, true},
		{"no cross-scheme scope", `Bearer error="insufficient_scope", Basic scope="other"`, nil, true},
		{"no cross-scheme error", `Basic error="insufficient_scope", Bearer scope="write"`, nil, false},
		{"wrong error", `Bearer error="invalid_token", scope="write"`, nil, false},
		{"unusable scope", `Bearer error="insufficient_scope", scope="read\\"write"`, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scopes, ok := InsufficientBearerScope([]string{tc.header})
			if !slices.Equal(scopes, tc.want) || ok != tc.recognized {
				t.Fatalf("got %v, %v, want %v, %v", scopes, ok, tc.want, tc.recognized)
			}
		})
	}
}
