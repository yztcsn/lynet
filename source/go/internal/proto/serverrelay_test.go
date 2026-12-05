package proto

import (
	"crypto/ecdh"
	"testing"
)

// TestServerRelayEnvelopeRoundTrip verifies that a frame sealed by the origin
// for the target can be wrapped in an upstream envelope, parsed by the server,
// re-wrapped as a downstream envelope, and opened by the target with its own
// session. The server never needs a session of its own.
func TestServerRelayEnvelopeRoundTrip(t *testing.T) {
	curve := ecdh.X25519()
	aPriv, _ := curve.GenerateKey(&randReader{})
	bPriv, _ := curve.GenerateKey(&randReader{n: 100})
	aID := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	bID := [8]byte{8, 7, 6, 5, 4, 3, 2, 1}
	inner := []byte{InnerIP, 10, 0, 0, 1, 1, 2, 3}

	aSess, err := NewSession(aPriv, bPriv.PublicKey().Bytes(), aID, bID)
	if err != nil {
		t.Fatal(err)
	}
	bSess, err := NewSession(bPriv, aPriv.PublicKey().Bytes(), bID, aID)
	if err != nil {
		t.Fatal(err)
	}

	// Origin seals a normal data frame for the target.
	frame, err := aSess.Seal(TypeData, aID, bID, inner)
	if err != nil {
		t.Fatal(err)
	}

	// Client builds upstream envelope: LYR 1 | target(8) | origin(8) | toklen | token | frame.
	token := []byte("test-token-123")
	up := make([]byte, 0, RelayUpHeadLen+len(token)+len(frame))
	up = append(up, RelayUp0, RelayUp1, RelayUp2, RelayEnvVer)
	up = append(up, bID[:]...)
	up = append(up, aID[:]...)
	up = append(up, byte(len(token)))
	up = append(up, token...)
	up = append(up, frame...)

	// Server parses envelope (no decrypt) and re-wraps as downstream.
	if up[0] != RelayUp0 || up[1] != RelayUp1 || up[2] != RelayUp2 || up[3] != RelayEnvVer {
		t.Fatal("bad upstream magic")
	}
	var target, origin [8]byte
	copy(target[:], up[4:12])
	copy(origin[:], up[12:20])
	tokLen := int(up[20])
	gotTok := up[21 : 21+tokLen]
	srvFrame := up[21+tokLen:]
	if target != bID || origin != aID || string(gotTok) != string(token) {
		t.Fatalf("envelope fields mismatch: target=%x origin=%x token=%s", target, origin, gotTok)
	}
	down := make([]byte, 0, RelayDownHeadLen+len(srvFrame))
	down = append(down, RelayDown0, RelayDown1, RelayDown2, RelayEnvVer)
	down = append(down, origin[:]...)
	down = append(down, srvFrame...)

	// Target opens downstream frame with its own session to origin.
	var downOrigin [8]byte
	copy(downOrigin[:], down[4:12])
	if downOrigin != aID {
		t.Fatalf("downstream origin mismatch: %x", downOrigin)
	}
	typ, out, err := OpenInto(nil, down[RelayDownHeadLen:], bSess)
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}
	if typ != TypeData {
		t.Fatalf("type mismatch: %d", typ)
	}
	if len(out) != len(inner) || string(out) != string(inner) {
		t.Fatalf("payload mismatch: %x vs %x", out, inner)
	}
}

// randReader is a deterministic reader backed by a counter (enough for tests).
type randReader struct{ n byte }

func (r *randReader) Read(p []byte) (int, error) {
	for i := range p {
		r.n++
		p[i] = r.n
	}
	return len(p), nil
}

var _ = ServerRelayIDHex
