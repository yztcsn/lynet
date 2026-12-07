package node

import (
	"crypto/ecdh"
	"encoding/hex"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lynet/internal/cfg"
)

func testNode(t *testing.T, dir string, secondary bool) *Node {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(newTestRand())
	if err != nil {
		t.Fatal(err)
	}
	idb := make([]byte, 8)
	if _, err := newTestRand().Read(idb); err != nil {
		t.Fatal(err)
	}
	id := &cfg.Identity{
		ID:      hex.EncodeToString(idb),
		PrivKey: "",
	}
	_ = id
	c := &cfg.Config{
		Server:         "127.0.0.1:7788",
		DataDir:        dir,
		Listen:         0,
		MemorizedPaths: true,
		SecondaryPort:  secondary,
	}
	n, err := New(c, &cfg.Identity{ID: hex.EncodeToString(idb)}, priv, log.New(os.Stderr, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func newTestRand() *testRand { return &testRand{} }

type testRand struct{ i byte }

func (r *testRand) Read(p []byte) (int, error) {
	for i := range p {
		r.i++
		p[i] = r.i
	}
	return len(p), nil
}

func TestV203SecondaryPortAdvertised(t *testing.T) {
	dir := t.TempDir()
	n := testNode(t, dir, true)
	defer n.Stop()
	if n.udpAux == nil || n.udpAuxPort.Load() <= 0 {
		t.Fatal("副 UDP 端口未启用")
	}
	eps := n.localEndpoints()
	found := false
	suffix := ":" + itoa(int(n.udpAuxPort.Load()))
	for _, ep := range eps {
		if strings.HasSuffix(ep, suffix) {
			found = true
		}
	}
	if !found {
		t.Fatalf("localEndpoints 未包含副端口 %s: %v", suffix, eps)
	}
}

func TestV203MemorizedPathsPersist(t *testing.T) {
	dir := t.TempDir()
	n1 := testNode(t, dir, false)
	var id [8]byte
	id[0] = 1
	ap := netip.MustParseAddrPort("203.0.113.10:7789")
	n1.rememberDirect(id, ap)
	n1.saveDirectPaths()
	n1.Stop()

	n2 := testNode(t, dir, false)
	defer n2.Stop()
	got := n2.memorizedEndpoints(id)
	if len(got) != 1 || got[0] != ap {
		t.Fatalf("记忆路径未恢复: %v", got)
	}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func TestV203DirectPathsFileInDataDir(t *testing.T) {
	dir := t.TempDir()
	n := testNode(t, dir, false)
	defer n.Stop()
	if got := n.directPathsPath(); got != filepath.Join(dir, "direct_paths.json") {
		t.Fatalf("记忆路径文件位置错误: %s", got)
	}
}
