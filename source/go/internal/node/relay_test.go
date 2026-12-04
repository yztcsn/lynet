package node

import (
	"encoding/hex"
	"testing"
	"time"
)

func hexID(b byte) string {
	var id [8]byte
	id[0] = b
	return hex.EncodeToString(id[:])
}

func TestRelayForPrefersConfirmedDirect(t *testing.T) {
	var self, target, relay [8]byte
	self[0], target[0], relay[0] = 1, 2, 3
	n := &Node{ID: self, peers: map[[8]byte]*Peer{}}
	n.peers[target] = &Peer{ID: target, online: true, hasActive: true}
	n.peers[target].confirmedRx.Store(time.Now().UnixNano())
	n.applyRelayRoutes(map[string]string{hexID(2): hexID(3)})

	if _, ok := n.relayFor(target); ok {
		t.Fatal("confirmed direct path must not be routed through relay")
	}
	n.peers[target].confirmedRx.Store(time.Now().Add(-confirmedRxTTL - time.Second).UnixNano())
	if via, ok := n.relayFor(target); !ok || via != relay {
		t.Fatalf("stale direct path should use relay %x, got %x ok=%v", relay, via, ok)
	}
}

func TestRelayForLearnedReverseRoute(t *testing.T) {
	var self, origin, via [8]byte
	self[0], origin[0], via[0] = 1, 2, 3
	n := &Node{ID: self, peers: map[[8]byte]*Peer{}}
	n.peers[origin] = &Peer{ID: origin, online: true}

	n.noteRelayVia(origin, via)
	if got, ok := n.relayFor(origin); !ok || got != via {
		t.Fatalf("learned reverse route=%x ok=%v, want %x", got, ok, via)
	}
	n.relayVia[origin] = relayRoute{via: via, at: time.Now().Add(-relayRouteTTL - time.Second)}
	if _, ok := n.relayFor(origin); ok {
		t.Fatal("expired reverse route must be ignored")
	}
}

func TestApplyRelayRoutesRejectsInvalid(t *testing.T) {
	var self [8]byte
	self[0] = 1
	n := &Node{ID: self}
	n.applyRelayRoutes(map[string]string{
		hexID(2): hexID(3),
		hexID(1): hexID(3), // target is self
		hexID(4): hexID(4), // self relay
		"bad":    hexID(5),
	})
	routes, _ := n.relayRoutes.Load().(map[[8]byte][8]byte)
	if len(routes) != 1 {
		t.Fatalf("routes=%v, want exactly one valid route", routes)
	}
}
