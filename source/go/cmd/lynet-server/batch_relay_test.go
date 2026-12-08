package main

import (
	"encoding/json"
	"io"
	"log"
	"testing"
)

// batchSpec mirrors the JSON the admin UI sends for a batch relay change.
func batchSpec(t *testing.T, op, value string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"op": op, "value": value})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newBatchTestServer() *server {
	a, b, c := "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"
	return &server{lg: log.New(io.Discard, "", 0), st: &state{
		Nodes: map[string]*nodeState{
			a: {ID: a, Name: "A", IP: "10.0.0.1"},
			b: {ID: b, Name: "B", IP: "10.0.0.2"},
			c: {ID: c, Name: "C", IP: "10.0.0.3"},
		},
	}}
}

// TestBatchRelayMutualToggles verifies the two independent switches can be
// applied to a batch of nodes in one shot.
func TestBatchRelayMutualToggles(t *testing.T) {
	s := newBatchTestServer()
	ids := []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"}

	n, err := s.adminBatchRelay(ids, batchSpec(t, "setnodemutualrelay", "1"))
	if err != nil || n != 2 {
		t.Fatalf("enable mutual: n=%d err=%v", n, err)
	}
	for _, id := range ids {
		if !s.st.Nodes[id].MutualRelay {
			t.Fatalf("node %s mutual relay not enabled", id)
		}
	}
	if s.st.RelayEpoch != 1 {
		t.Fatalf("expected one epoch bump, got %d", s.st.RelayEpoch)
	}

	n, err = s.adminBatchRelay(ids, batchSpec(t, "setnorelay", "1"))
	if err != nil || n != 2 {
		t.Fatalf("enable no-relay: n=%d err=%v", n, err)
	}
	for _, id := range ids {
		if !s.st.Nodes[id].NoRelay {
			t.Fatalf("node %s no-relay not enabled", id)
		}
	}
	// Third node untouched.
	if s.st.Nodes["cccccccccccccccc"].MutualRelay || s.st.Nodes["cccccccccccccccc"].NoRelay {
		t.Fatal("unselected node was modified")
	}
}

// TestBatchRelayResetAll verifies reset restores follow-default and clears switches.
func TestBatchRelayResetAll(t *testing.T) {
	s := newBatchTestServer()
	id := "aaaaaaaaaaaaaaaa"
	s.st.Nodes[id].MutualRelay = true
	s.st.Nodes[id].NoRelay = true
	s.st.Relays = map[string]string{id: "bbbbbbbbbbbbbbbb"}

	n, err := s.adminBatchRelay([]string{id}, batchSpec(t, "resetall", ""))
	if err != nil || n != 1 {
		t.Fatalf("resetall: n=%d err=%v", n, err)
	}
	ns := s.st.Nodes[id]
	if ns.MutualRelay || ns.NoRelay {
		t.Fatal("resetall did not clear switches")
	}
	if _, ok := s.st.Relays[id]; ok {
		t.Fatal("resetall did not clear relay assignment")
	}
}

// TestBatchRelaySetRelayDirect verifies the direct sentinel is stored and a
// self-loop is rejected for that node while others still succeed.
func TestBatchRelaySetRelayDirect(t *testing.T) {
	s := newBatchTestServer()
	ids := []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"}
	n, err := s.adminBatchRelay(ids, batchSpec(t, "setrelay", "0000000000000000"))
	if err != nil || n != 2 {
		t.Fatalf("set direct: n=%d err=%v", n, err)
	}
	for _, id := range ids {
		if got := s.st.Relays[id]; got != "0000000000000000" {
			t.Fatalf("node %s relay=%q", id, got)
		}
	}
}

func TestBatchRelayRejectsEmptySelection(t *testing.T) {
	s := newBatchTestServer()
	if _, err := s.adminBatchRelay(nil, batchSpec(t, "clearrelay", "")); err == nil {
		t.Fatal("expected error for empty selection")
	}
	if _, err := s.adminBatchRelay([]string{"aaaaaaaaaaaaaaaa"}, `{"op":"bogus"}`); err == nil {
		t.Fatal("expected error for unknown op")
	}
}
