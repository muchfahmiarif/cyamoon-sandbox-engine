package engine

import "testing"

func TestUpstreamHost(t *testing.T) {
	tests := []struct {
		name     string
		bindHost string
		want     string
	}{
		// A concrete bind address is also the address clients use.
		{"loopback", "127.0.0.1", "127.0.0.1"},
		{"container gateway", "172.18.0.1", "172.18.0.1"},
		// A wildcard bind means "all interfaces"; from the same host that is
		// loopback, which is what the probe and preview proxy need.
		{"wildcard v4", "0.0.0.0", "127.0.0.1"},
		{"wildcard v6", "::", "127.0.0.1"},
		{"unset", "", "127.0.0.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &Engine{bindHost: tt.bindHost}
			if got := e.upstreamHost(); got != tt.want {
				t.Errorf("upstreamHost() = %q, want %q", got, tt.want)
			}
		})
	}
}
