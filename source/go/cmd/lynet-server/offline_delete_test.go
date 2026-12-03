package main

import (
	"io"
	"log"
	"testing"
	"time"
)

func TestAdminDeleteOffline(t *testing.T) {
	now := time.Now().Unix()
	s := &server{st: &state{}, lg: log.New(io.Discard, "", 0)}
	s.st.Nodes = map[string]*nodeState{
		"online":  {ID: "online", Name: "Online", IP: "10.88.0.2", LastSeen: now},
		"offline": {ID: "offline", Name: "Offline", IP: "10.88.0.3", LastSeen: now - 3600},
		"never":   {ID: "never", Name: "Never", IP: "10.88.0.4", LastSeen: 0},
	}
	s.st.Leases = map[string]*leaseState{
		"online":  {IP: "10.88.0.2", Name: "Online"},
		"offline": {IP: "10.88.0.3", Name: "Offline"},
		"never":   {IP: "10.88.0.4", Name: "Never"},
	}
	n, err := s.adminDeleteOffline()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("removed=%d, want 2", n)
	}
	if s.st.Nodes["online"] == nil || s.st.Leases["online"] == nil {
		t.Fatal("online node/lease must be kept")
	}
	if s.st.Nodes["offline"] != nil || s.st.Leases["offline"] != nil {
		t.Fatal("offline node/lease must be deleted")
	}
	if s.st.Nodes["never"] != nil || s.st.Leases["never"] != nil {
		t.Fatal("never-seen node/lease must be deleted")
	}
}
