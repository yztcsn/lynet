package proto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"testing"
)

func TestRawRoundTrip(t *testing.T) {
	a, _ := ecdh.X25519().GenerateKey(rand.Reader)
	b, _ := ecdh.X25519().GenerateKey(rand.Reader)
	var idA, idB [8]byte
	copy(idA[:], "nodeaaaa")
	copy(idB[:], "nodebbbb")
	s, err := NewSession(a, b.PublicKey().Bytes(), idA, idB)
	if err != nil {
		t.Fatal(err)
	}
	inner := append([]byte{InnerIP}, bytes.Repeat([]byte{0x5a}, 1400)...)
	pkt := s.SealRawInto(make([]byte, 0, 2048), idA, idB, inner)
	if len(pkt) != RawHeaderLen+len(inner) {
		t.Fatalf("raw packet length = %d, want %d", len(pkt), RawHeaderLen+len(inner))
	}
	if pkt[3] != TypeRaw {
		t.Fatalf("type = %d, want TypeRaw", pkt[3])
	}
	got, ok := OpenRaw(pkt)
	if !ok || !bytes.Equal(got, inner) {
		t.Fatal("raw round trip failed")
	}
	typ, out, err := OpenInto(nil, pkt, s)
	if err != nil || typ != TypeRaw || !bytes.Equal(out, inner) {
		t.Fatalf("OpenInto raw failed: typ=%d err=%v", typ, err)
	}
	if sid, ok := SenderID(pkt); !ok || sid != idA {
		t.Fatal("SenderID must work on raw packets")
	}
}
