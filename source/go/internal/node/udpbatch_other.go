//go:build !linux || !amd64

package node

// 非 linux/amd64 平台（Windows、macOS、Android、其他架构）的统一回退实现：
// 保持原来的逐包 ReadFromUDPAddrPort / WriteToUDPAddrPort 行为，与批量版
// 提供完全相同的函数签名，让平台无关的 node.go 无需关心差异。

import (
	"net"
	"net/netip"
	"time"
)

// readUDPLoop 逐包读取。协议、时序与原实现完全一致。
func readUDPLoop(conn *net.UDPConn, stop <-chan struct{}, onErr func(error), fn func(pkt []byte, addr netip.AddrPort)) {
	buf := make([]byte, 65536)
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, addr, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			select {
			case <-stop:
				return
			default:
			}
			if onErr != nil {
				onErr(err)
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		fn(buf[:n], addr)
	}
}

// writeUDPBatch 逐包发送（回退）。返回成功发送的个数。
func writeUDPBatch(conn *net.UDPConn, pkt []byte, dsts []netip.AddrPort) (int, error) {
	sent := 0
	var lastErr error
	for _, d := range dsts {
		if _, err := conn.WriteToUDPAddrPort(pkt, d); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	return sent, lastErr
}
