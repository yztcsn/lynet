package main

import (
	"path/filepath"
	"testing"
)

func TestNormalizeHeartbeatServer(t *testing.T) {
	s := newTestServer()
	cases := []struct {
		in   string
		want string
	}{
		{"203.0.113.100", "203.0.113.100:7788"},
		{"203.0.113.100:9999", "203.0.113.100:9999"},
		{"http://example.invalid:8080/", "example.invalid:8080"},
		{"  example.invalid  ", "example.invalid:7788"},
	}
	for _, c := range cases {
		got, err := s.normalizeHeartbeatServer(c.in)
		if err != nil {
			t.Fatalf("normalize(%q) failed: %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("normalize(%q)=%q, want %q", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"", "203.0.113.100:0", "203.0.113.100:70000", "203.0.113.100:abc", "203.0.113.100/x"} {
		if _, err := s.normalizeHeartbeatServer(bad); err == nil {
			t.Fatalf("normalize(%q) must fail", bad)
		}
	}
}

func TestSetMigrationSequenceAndClear(t *testing.T) {
	s := newTestServer()
	s.cfg.StatePath = filepath.Join(t.TempDir(), "state.json")
	if err := s.setMigration("203.0.113.100"); err != nil {
		t.Fatalf("setMigration failed: %v", err)
	}
	first := s.migrationLocked()
	if first == nil || first.Server != "203.0.113.100:7788" || first.Seq == 0 {
		t.Fatalf("unexpected migration: %+v", first)
	}
	if err := s.setMigration("110.42.45.160:9000"); err != nil {
		t.Fatalf("second setMigration failed: %v", err)
	}
	second := s.migrationLocked()
	if second.Seq <= first.Seq || second.Server != "110.42.45.160:9000" {
		t.Fatalf("sequence must increase: first=%+v second=%+v", first, second)
	}
	if err := s.setMigration(""); err != nil {
		t.Fatalf("clear migration failed: %v", err)
	}
	if s.migrationLocked() != nil {
		t.Fatal("migration must be cleared")
	}
}
