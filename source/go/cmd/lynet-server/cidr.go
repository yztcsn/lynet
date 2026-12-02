package main

import "net/netip"

// inCIDRLocked 判断地址是否落在当前虚拟网段内（调用方需持有锁或仅读 cfg）。
func (s *server) inCIDRLocked(ipStr string) bool {
	pfx, err := netip.ParsePrefix(s.cfg.CIDR)
	if err != nil {
		return true
	}
	ip, err := netip.ParseAddr(ipStr)
	if err != nil {
		return false
	}
	return pfx.Contains(ip)
}
