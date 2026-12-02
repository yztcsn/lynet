//go:build !windows

package node

import "net/netip"

func physicalMTU(tunnelIface string, tunnelPrefix netip.Prefix) int { return 0 }

func effectiveMTU(cfgMTU int, tunnelIface string, tunnelPrefix netip.Prefix) int {
	mtu := cfgMTU
	if mtu <= 0 {
		mtu = 1400
	}
	if mtu < 576 {
		mtu = 576
	}
	return mtu
}
