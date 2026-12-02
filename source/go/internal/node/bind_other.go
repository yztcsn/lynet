//go:build !windows

package node

import (
	"net"
	"net/netip"
)

// bindOutboundInterface 在非 Windows 平台无需特殊处理。
func bindOutboundInterface(conn *net.UDPConn, tunnelPrefix netip.Prefix, tunnelIface string) {}
