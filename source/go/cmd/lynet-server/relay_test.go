package main

import (
	"testing"
	"time"
)

func addRelayTestNode(s *server, id, name, ip string, online bool) {
	lastSeen := int64(0)
	if online {
		lastSeen = time.Now().Unix()
	}
	s.st.Nodes[id] = &nodeState{ID: id, Name: name, IP: ip, LastSeen: lastSeen}
}

func TestRelayActionsAndValidation(t *testing.T) {
	s := newTestServer()
	addRelayTestNode(s, "a", "Alpha", "10.88.0.2", true)
	addRelayTestNode(s, "b", "Bravo", "10.88.0.3", true)
	addRelayTestNode(s, "c", "Charlie", "10.88.0.4", true)

	if err := s.applyActionLocked("setrelay", "c", "b"); err != nil {
		t.Fatalf("setrelay failed: %v", err)
	}
	if got := s.st.Relays["c"]; got != "b" {
		t.Fatalf("relay=%q, want b", got)
	}
	routes := s.relayMapLocked()
	if routes["c"] != "b" {
		t.Fatalf("relayMapLocked=%v, want c->b", routes)
	}
	if err := s.applyActionLocked("setrelay", "c", "c"); err == nil {
		t.Fatal("self relay must be rejected")
	}
	if err := s.applyActionLocked("setrelay", "b", "c"); err == nil {
		t.Fatal("relay cycle must be rejected")
	}
	if err := s.applyActionLocked("clearrelay", "c", ""); err != nil {
		t.Fatalf("clearrelay failed: %v", err)
	}
	if _, ok := s.st.Relays["c"]; ok {
		t.Fatal("relay route was not cleared")
	}
}

func TestRelayMapSkipsOfflineAndBanned(t *testing.T) {
	s := newTestServer()
	addRelayTestNode(s, "a", "Alpha", "10.88.0.2", true)
	addRelayTestNode(s, "b", "Bravo", "10.88.0.3", false)
	addRelayTestNode(s, "c", "Charlie", "10.88.0.4", true)
	s.st.Relays = map[string]string{"a": "b", "c": "c"}

	routes := s.relayMapLocked()
	if len(routes) != 0 {
		t.Fatalf("offline relay and self relay must be skipped, got %v", routes)
	}
	addRelayTestNode(s, "b", "Bravo", "10.88.0.3", true)
	if got := s.relayMapLocked(); got["a"] != "b" {
		t.Fatalf("relayMapLocked=%v, want a->b", got)
	}
	s.st.Nodes["b"].Banned = true
	if got := s.relayMapLocked(); len(got) != 0 {
		t.Fatalf("banned relay must be skipped, got %v", got)
	}
}

func TestRelayCleanupOnDelete(t *testing.T) {
	s := newTestServer()
	addRelayTestNode(s, "a", "Alpha", "10.88.0.2", true)
	addRelayTestNode(s, "b", "Bravo", "10.88.0.3", true)
	s.st.Relays = map[string]string{"a": "b"}
	s.cleanupRelaysLocked("b")
	if len(s.st.Relays) != 0 {
		t.Fatalf("relay referencing deleted node was kept: %v", s.st.Relays)
	}
}
