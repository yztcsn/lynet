// Package proxy 实现代理模式的本地转发：SOCKS5 与端口映射。
package proxy

import (
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"strings"
	"time"

	"lynet/internal/node"
)

// Start 启动 SOCKS5 与端口映射。
func Start(n *node.Node, socksAddr string, forwards []string, lg *log.Logger) {
	if socksAddr != "" && socksAddr != "off" {
		go serveSocks(n, socksAddr, lg)
	}
	for _, f := range forwards {
		f := strings.TrimSpace(f)
		if f == "" {
			continue
		}
		parts := strings.SplitN(f, "=", 2)
		if len(parts) != 2 {
			lg.Printf("忽略无效端口映射: %s", f)
			continue
		}
		go serveForward(n, parts[0], parts[1], lg)
	}
}

// dialTunnel 根据目标地址选择本机直连或经对端隧道。
func dialTunnel(n *node.Node, dst netip.AddrPort) (io.ReadWriteCloser, error) {
	if n.IsSelfIP(dst.Addr()) || dst.Addr().IsLoopback() {
		c, err := net.DialTimeout("tcp", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), dst.Port()).String(), 10*time.Second)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	p := n.PeerByIP(dst.Addr())
	if p == nil {
		return nil, errors.New("目标不在 lynet 局域网内")
	}
	return n.Dial(p, dst)
}

func pump(n *node.Node, dst netip.AddrPort, c net.Conn, lg *log.Logger) {
	tunConn, err := dialTunnel(n, dst)
	if err != nil {
		lg.Printf("转发 %s -> %s 失败: %v", c.RemoteAddr(), dst, err)
		c.Close()
		return
	}
	lg.Printf("转发建立 %s -> %s", c.RemoteAddr(), dst)
	if st, ok := tunConn.(interface{ Pump(net.Conn) }); ok {
		st.Pump(c)
		return
	}
	go func() { _, _ = io.Copy(tunConn, c); c.Close() }()
	go func() { _, _ = io.Copy(c, tunConn); c.Close() }()
}

func serveForward(n *node.Node, listen, target string, lg *log.Logger) {
	if !strings.Contains(listen, ":") {
		listen = "127.0.0.1:" + listen
	}
	dst, err := netip.ParseAddrPort(target)
	if err != nil {
		lg.Printf("端口映射目标非法 %s: %v", target, err)
		return
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		lg.Printf("端口映射监听失败 %s: %v", listen, err)
		return
	}
	lg.Printf("端口映射 %s -> %s", listen, dst)
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go pump(n, dst, c, lg)
	}
}

func serveSocks(n *node.Node, addr string, lg *log.Logger) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		lg.Printf("SOCKS5 监听失败 %s: %v", addr, err)
		return
	}
	lg.Printf("SOCKS5 代理已监听 %s", addr)
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go handleSocks(n, c, lg)
	}
}

func handleSocks(n *node.Node, c net.Conn, lg *log.Logger) {
	defer func() {
		if r := recover(); r != nil {
			c.Close()
		}
	}()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	buf := make([]byte, 512)
	// 握手
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		c.Close()
		return
	}
	if buf[0] != 5 {
		c.Close()
		return
	}
	nm := int(buf[1])
	if nm == 0 || nm > len(buf) {
		c.Close()
		return
	}
	if _, err := io.ReadFull(c, buf[:nm]); err != nil {
		c.Close()
		return
	}
	// 客户端必须提供 NO AUTH(0) 方法；否则回复 0xFF 表示没有可接受的方法。
	noAuth := false
	for _, m := range buf[:nm] {
		if m == 0 {
			noAuth = true
			break
		}
	}
	if !noAuth {
		_, _ = c.Write([]byte{5, 255})
		c.Close()
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		c.Close()
		return
	}
	// 请求
	if _, err := io.ReadFull(c, buf[:4]); err != nil {
		c.Close()
		return
	}
	if buf[0] != 5 || buf[1] != 1 {
		c.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
		c.Close()
		return
	}
	var ip netip.Addr
	switch buf[3] {
	case 1:
		if _, err := io.ReadFull(c, buf[:4]); err != nil {
			c.Close()
			return
		}
		ip = netip.AddrFrom4([4]byte{buf[0], buf[1], buf[2], buf[3]})
	case 3:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			c.Close()
			return
		}
		l := int(buf[0])
		if _, err := io.ReadFull(c, buf[:l]); err != nil {
			c.Close()
			return
		}
		host := string(buf[:l])
		addrs, err := net.LookupIP(host)
		if err != nil || len(addrs) == 0 {
			_, _ = c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
			c.Close()
			return
		}
		// 遍历全部解析结果：优先取 IPv4，全是 IPv6 时退回首个可用地址。
		for _, a := range addrs {
			v4 := a.To4()
			if v4 != nil {
				if got, ok := netip.AddrFromSlice(v4); ok {
					ip = got
					break
				}
			} else if !ip.IsValid() {
				if got, ok := netip.AddrFromSlice(a); ok {
					ip = got
				}
			}
		}
		if !ip.IsValid() {
			_, _ = c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
			c.Close()
			return
		}
	default:
		c.Write([]byte{5, 8, 0, 1, 0, 0, 0, 0, 0, 0})
		c.Close()
		return
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		c.Close()
		return
	}
	port := binary.BigEndian.Uint16(buf[:2])
	dst := netip.AddrPortFrom(ip, port)
	c.SetDeadline(time.Time{})

	conn, err := dialTunnel(n, dst)
	if err != nil {
		lg.Printf("SOCKS5 目标不可达 %s: %v", dst, err)
		c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		c.Close()
		return
	}
	c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	if st, ok := conn.(interface{ Pump(net.Conn) }); ok {
		st.Pump(c)
		return
	}
	go func() { _, _ = io.Copy(conn, c); c.Close() }()
	go func() { _, _ = io.Copy(c, conn); c.Close() }()
}
