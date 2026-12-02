package proto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"testing"
)

func TestFastHeaderRoundTrip(t *testing.T) {
	a, _ := ecdh.X25519().GenerateKey(rand.Reader)
	b, _ := ecdh.X25519().GenerateKey(rand.Reader)
	sa, err := NewSession(a, b.PublicKey().Bytes(), [8]byte{1}, [8]byte{2})
	if err != nil {
		t.Fatal(err)
	}
	sb, err := NewSession(b, a.PublicKey().Bytes(), [8]byte{2}, [8]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{0x45, 0, 0, 0, 0, 0, 0, 0, 0, 6}, 142)
	pkt, err := sa.SealFastInto(nil, [8]byte{1}, [8]byte{2}, payload)
	if err != nil {
		t.Fatal(err)
	}
	if pkt[3] == TypeFast {
		t.Fatal("高速模式头部未隐藏")
	}
	if !bytes.Equal(pkt[FastHeaderLen:], payload) {
		t.Fatal("高速模式载荷不是原始数据")
	}
	typ, got, err := OpenInto(nil, pkt, sb)
	if err != nil || typ != TypeFast || !bytes.Equal(got, payload) {
		t.Fatalf("高速报文解析失败: typ=%d err=%v", typ, err)
	}
	pkt[32] ^= 1
	if _, _, err := OpenInto(nil, pkt, sb); err == nil {
		t.Fatal("伪造头部未被认证拒绝")
	}
}
