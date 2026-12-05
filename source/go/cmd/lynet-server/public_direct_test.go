package main

import (
	"testing"
	"time"
)

// A node whose observed port equals its listening port has a public IP with an
// un-rewritten port. Every other client can reach it directly without punching.
func TestPublicDirectEndpointPortMatch(t *testing.T) {
	now := time.Now().Unix()
	ns := &nodeState{
		UDPPort:    7789,
		Observed:   "203.0.113.10:7789",
		ObservedAt: now,
	}
	if got := publicDirectEndpoint(ns, now); got != "203.0.113.10:7789" {
		t.Fatalf("port match should yield public endpoint, got %q", got)
	}
}

// A NAT that rewrites the source port produces an observed port != listening
// port. That node is not directly reachable and must not be advertised.
func TestPublicDirectEndpointRewrittenPort(t *testing.T) {
	now := time.Now().Unix()
	ns := &nodeState{
		UDPPort:    7789,
		Observed:   "203.0.113.10:51234",
		ObservedAt: now,
	}
	if got := publicDirectEndpoint(ns, now); got != "" {
		t.Fatalf("rewritten port must not be advertised, got %q", got)
	}
}

// Loopback / RFC1918 / CGNAT addresses are not publicly routable even when the
// port matches (e.g. two clients on the same LAN behind the same server).
func TestPublicDirectEndpointRejectsNonPublicIP(t *testing.T) {
	now := time.Now().Unix()
	cases := []struct {
		name string
		ip   string
	}{
		{"loopback", "127.0.0.1"},
		{"rfc1918", "192.168.1.9"},
		{"cgnat", "100.64.3.7"},
		{"linklocal", "169.254.2.3"},
		{"multicast", "224.0.0.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns := &nodeState{
				UDPPort:    7789,
				Observed:   tc.ip + ":7789",
				ObservedAt: now,
			}
			if got := publicDirectEndpoint(ns, now); got != "" {
				t.Fatalf("%s must not be advertised, got %q", tc.name, got)
			}
		})
	}
}

func TestPublicDirectEndpointStaleAndUnknown(t *testing.T) {
	now := time.Now().Unix()
	// Observation older than the freshness window.
	stale := &nodeState{UDPPort: 7789, Observed: "203.0.113.10:7789", ObservedAt: now - 121}
	if got := publicDirectEndpoint(stale, now); got != "" {
		t.Fatalf("stale observation must not be advertised, got %q", got)
	}
	// Older client that did not report its listening port.
	unknown := &nodeState{UDPPort: 0, Observed: "203.0.113.10:7789", ObservedAt: now}
	if got := publicDirectEndpoint(unknown, now); got != "" {
		t.Fatalf("unknown port must not be advertised, got %q", got)
	}
}

// When the IPv4 observation was rewritten but the IPv6 one kept its port, the
// IPv6 endpoint is used as the direct route.
func TestPublicDirectEndpointIPv6Fallback(t *testing.T) {
	now := time.Now().Unix()
	ns := &nodeState{
		UDPPort:    7789,
		Observed:   "203.0.113.10:51234",
		ObservedV6: "[2001:db8::5]:7789",
		ObservedAt: now,
	}
	if got := publicDirectEndpoint(ns, now); got != "[2001:db8::5]:7789" {
		t.Fatalf("IPv6 direct endpoint expected, got %q", got)
	}
}
