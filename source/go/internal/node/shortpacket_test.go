package node

import (
	"net/netip"
	"testing"
)

// TestShortPacketDoesNotPanic 覆盖远程 DoS：曾有一个 4 字节 LY 包让掩码头
// 循环越界读取并 panic。这里用各种长度的畸形包确认长度守卫在所有路径之前。
func TestShortPacketDoesNotPanic(t *testing.T) {
	n := newScanNode(t)
	r := &nodeReader{Node: n}
	addr := netip.MustParseAddrPort("203.0.113.9:12345")
	packets := [][]byte{
		{'L', 'Y', 1, 0},
		{'L', 'Y', 1, 4, 1, 2, 3, 4},
		{'L', 'Y', 1, 4, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20},
		{0x11, 0x22, 0x33},
		make([]byte, 48),
	}
	for i, pkt := range packets {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					t.Fatalf("packet %d panicked: %v", i, rec)
				}
			}()
			r.handlePeerPacket(pkt, addr)
		}()
	}
}
