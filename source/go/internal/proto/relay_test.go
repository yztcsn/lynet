package proto

import (
	"bytes"
	"testing"
)

func TestRelayEnvelopeRoundTrip(t *testing.T) {
	var target, origin [8]byte
	target[0], origin[0] = 3, 1
	inner := append([]byte{InnerIP}, []byte("payload")...)

	req := EncodeRelayRequest(target, origin, inner)
	mode, gotTarget, gotOrigin, payload, ok := DecodeRelay(req)
	if !ok || mode != RelayRequest || gotTarget != target || gotOrigin != origin {
		t.Fatalf("request decode failed: mode=%d target=%x origin=%x ok=%v", mode, gotTarget, gotOrigin, ok)
	}
	if !bytes.Equal(payload, inner) {
		t.Fatalf("request payload=%x, want %x", payload, inner)
	}

	fwd := EncodeRelayForward(origin, inner)
	mode, _, gotOrigin, payload, ok = DecodeRelay(fwd)
	if !ok || mode != RelayForward || gotOrigin != origin {
		t.Fatalf("forward decode failed: mode=%d origin=%x ok=%v", mode, gotOrigin, ok)
	}
	if !bytes.Equal(payload, inner) {
		t.Fatalf("forward payload=%x, want %x", payload, inner)
	}
}

func TestDecodeRelayRejectsMalformed(t *testing.T) {
	cases := [][]byte{
		nil,
		{InnerRelay},
		{InnerRelay, RelayRequest, 1, 2, 3},
		{InnerRelay, RelayForward, 1},
		{InnerRelay, 99, 1, 2, 3, 4, 5, 6, 7, 8},
	}
	for _, c := range cases {
		if _, _, _, _, ok := DecodeRelay(c); ok {
			t.Fatalf("DecodeRelay(%x) unexpectedly succeeded", c)
		}
	}
}
