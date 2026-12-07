// NAT 端口映射：NAT-PMP 优先，失败后退到 UPnP IGD。
//
// 目的不是"必须成功"，而是在网关允许时把本机 UDP 端口暴露成可直接回连的
// 公网端点。映射结果只是新增打洞候选，失败时原有 P2P 流程完全不受影响。
package node

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	natPMPPort        = 5351
	natPMPLifetime    = 7200 // 秒
	natPMPRefresh     = 45 * time.Minute
	upnpLifetime      = 3600
	upnpRefresh       = 25 * time.Minute
	natMapHTTPTimeout = 3 * time.Second
)

var (
	upnpServiceTypeRe = regexp.MustCompile(`(?is)<serviceType>\s*([^<]*(?:WANIPConnection|WANPPPConnection)[^<]*)\s*</serviceType>`)
	upnpControlRe     = regexp.MustCompile(`(?is)<controlURL>\s*([^<]+)\s*</controlURL>`)
	upnpExternalRe    = regexp.MustCompile(`(?is)<NewExternalIPAddress>\s*([^<]+)\s*</NewExternalIPAddress>`)
)

// upnpDesc 是 IGD 描述文件里一个可用的 WAN 连接服务。
type upnpDesc struct {
	serviceType string
	controlURL  string
	descURL     string
}

// natMapping 是一条成功的端口映射，到期前需要续约。
type natMapping struct {
	external netip.AddrPort
	renew    func() error
	interval time.Duration
}

// consumeNATResponse 把网关回给主 UDP 端口的 NAT-PMP 应答转交给映射协程。
// 由 handleUDPPacket 在通用分发之前调用，避免应答被当成普通隧道报文丢弃。
func (n *Node) consumeNATResponse(pkt []byte, addr netip.AddrPort) bool {
	if addr.Port() != natPMPPort || len(pkt) < 4 || pkt[0] != 0 {
		return false
	}
	if pkt[1] != 128 && pkt[1] != 129 { // PUBLIC / MAP 应答
		return false
	}
	select {
	case n.natPMPResp <- append([]byte(nil), pkt...):
	default:
	}
	return true
}

// gatewayIP 读取默认网关。Windows 用 route print（数字字段不受系统语言影响），
// Linux 用 /proc/net/route，其余平台从一个不实际发包的 UDP 连接推断本地网段后取 .1。
func gatewayIP() (netip.Addr, error) {
	if runtime.GOOS == "windows" {
		out, err := execRoutePrint()
		if err == nil {
			for _, line := range strings.Split(out, "\n") {
				f := strings.Fields(line)
				if len(f) < 3 || f[0] != "0.0.0.0" || f[1] != "0.0.0.0" {
					continue
				}
				if gw, err := netip.ParseAddr(f[2]); err == nil && gw.Is4() {
					return gw, nil
				}
			}
		}
	} else if b, err := os.ReadFile("/proc/net/route"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 3 || f[1] != "00000000" || f[2] == "00000000" {
				continue
			}
			// 网关地址是 little-endian 的十六进制字符串。
			v, err := strconv.ParseUint(f[2], 16, 32)
			if err != nil || v == 0 {
				continue
			}
			b4 := [4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
			return netip.AddrFrom4(b4), nil
		}
	}
	// 兜底：向网关方向的常见公共地址建立 UDP 连接，取本机源 IP，假定网关为网段 .1。
	c, err := net.Dial("udp4", "8.8.8.8:53")
	if err != nil {
		return netip.Addr{}, err
	}
	defer c.Close()
	la, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || la.IP.To4() == nil {
		return netip.Addr{}, fmt.Errorf("无法确定本地网卡地址")
	}
	ip, ok := netip.AddrFromSlice(la.IP.To4())
	if !ok {
		return netip.Addr{}, fmt.Errorf("本地网卡地址非法")
	}
	b := ip.As4()
	b[3] = 1
	return netip.AddrFrom4(b), nil
}

// localIPForGateway 返回能到达网关的本地 IPv4 地址。
func localIPForGateway(gw netip.Addr) (netip.Addr, error) {
	c, err := net.Dial("udp4", netip.AddrPortFrom(gw, 5351).String())
	if err != nil {
		return netip.Addr{}, err
	}
	defer c.Close()
	if la, ok := c.LocalAddr().(*net.UDPAddr); ok && la.IP.To4() != nil {
		ip, ok := netip.AddrFromSlice(la.IP.To4())
		if ok {
			return ip, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("无法确定网关 %s 对应的本地地址", gw)
}

// ---------------------------------------------------------------- NAT-PMP

func (n *Node) pmpRequest(op byte, body []byte) ([]byte, error) {
	gw, err := gatewayIP()
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 4, 4+len(body))
	buf[0], buf[1] = 0, op
	buf = append(buf, body...)
	if _, err := n.udp.WriteToUDPAddrPort(buf, netip.AddrPortFrom(gw, natPMPPort)); err != nil {
		return nil, err
	}
	t := time.NewTimer(1500 * time.Millisecond)
	defer t.Stop()
	select {
	case resp := <-n.natPMPResp:
		if len(resp) < 4 || resp[1] != op+128 {
			return nil, fmt.Errorf("NAT-PMP 应答类型不匹配: %d", resp[1])
		}
		if op == 1 && len(resp) >= 4 && binary.BigEndian.Uint16(resp[2:4]) != 0 {
			return nil, fmt.Errorf("NAT-PMP 映射被拒绝: code=%d", binary.BigEndian.Uint16(resp[2:4]))
		}
		return resp, nil
	case <-t.C:
		return nil, fmt.Errorf("NAT-PMP 网关 %s 无应答", gw)
	case <-n.stop:
		return nil, fmt.Errorf("节点正在停止")
	}
}

func (n *Node) pmpMapPort(port uint16) (*natMapping, error) {
	body := make([]byte, 8)
	binary.BigEndian.PutUint16(body[0:2], port) // 内部端口
	binary.BigEndian.PutUint16(body[2:4], port) // 请求保留同一外部端口
	binary.BigEndian.PutUint32(body[4:8], natPMPLifetime)
	resp, err := n.pmpRequest(1, body)
	if err != nil {
		return nil, err
	}
	if len(resp) < 12 {
		return nil, fmt.Errorf("NAT-PMP 映射应答过短")
	}
	// 先取网关公网 IP（PUBLIC 请求），失败时仍可用"网关 IP"作为候选提示，
	// 服务端/对端观测到的真实观测地址会覆盖它。
	var extIP netip.Addr
	if pub, err := n.pmpRequest(0, nil); err == nil && len(pub) >= 12 {
		extIP = netip.AddrFrom4([4]byte{pub[8], pub[9], pub[10], pub[11]})
	}
	if !extIP.IsValid() {
		extIP, _ = gatewayIP()
	}
	if !extIP.IsValid() {
		return nil, fmt.Errorf("NAT-PMP 未返回公网地址")
	}
	externalPort := binary.BigEndian.Uint16(resp[10:12])
	ap := netip.AddrPortFrom(extIP, externalPort)
	m := &natMapping{
		external: ap,
		interval: natPMPRefresh,
	}
	m.renew = func() error {
		_, err := n.pmpRequest(1, body)
		return err
	}
	return m, nil
}

// ---------------------------------------------------------------- UPnP

func upnpHTTP(method, rawURL string, body []byte, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	cl := &http.Client{Timeout: natMapHTTPTimeout}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return b, nil
}

func findUPnP(gw netip.Addr) (*upnpDesc, error) {
	paths := []string{
		"/rootDesc.xml", "/upnp/desc.xml", "/upnp/IGD.xml", "/setup.xml",
		"/igd.xml", "/WANIPConn1.xml", "/description.xml",
	}
	for _, path := range paths {
		u := "http://" + gw.String() + path
		b, err := upnpHTTP("GET", u, nil, nil)
		if err != nil || !bytes.Contains(b, []byte("serviceType")) {
			continue
		}
		st := upnpServiceTypeRe.FindSubmatch(b)
		if len(st) < 2 {
			continue
		}
		// 服务块与控制 URL 的相对顺序不固定，取紧随 serviceType 之后的第一个 controlURL。
		tail := b
		if i := bytes.Index(b, st[0]); i >= 0 {
			tail = b[i:]
		}
		cu := upnpControlRe.FindSubmatch(tail)
		if len(cu) < 2 {
			continue
		}
		base, err := url.Parse(u)
		if err != nil {
			continue
		}
		ref := strings.TrimSpace(string(cu[1]))
		rel, err := url.Parse(ref)
		if err != nil {
			continue
		}
		return &upnpDesc{
			serviceType: strings.TrimSpace(string(st[1])),
			controlURL:  base.ResolveReference(rel).String(),
			descURL:     u,
		}, nil
	}
	return nil, fmt.Errorf("网关 %s 未发现 UPnP IGD", gw)
}

func (d *upnpDesc) soap(action string, args string) ([]byte, error) {
	env := `<?xml version="1.0" encoding="utf-8"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` +
		`<s:Body><u:` + action + ` xmlns:u="` + d.serviceType + `">` + args + `</u:` + action + `></s:Body></s:Envelope>`
	return upnpHTTP("POST", d.controlURL, []byte(env), map[string]string{
		"Content-Type": `text/xml; charset="utf-8"`,
		"SOAPACTION":   `"` + d.serviceType + `#` + action + `"`,
	})
}

func (d *upnpDesc) externalIP() (netip.Addr, error) {
	b, err := d.soap("GetExternalIPAddress", "")
	if err != nil {
		return netip.Addr{}, err
	}
	m := upnpExternalRe.FindSubmatch(b)
	if len(m) < 2 {
		return netip.Addr{}, fmt.Errorf("UPnP 未返回外网 IP")
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(string(m[1])))
	if err != nil || !ip.Is4() {
		return netip.Addr{}, fmt.Errorf("UPnP 外网 IP 非法: %s", m[1])
	}
	return ip, nil
}

func (n *Node) upnpMapPort(port uint16, localIP netip.Addr) (*natMapping, error) {
	gw, err := gatewayIP()
	if err != nil {
		return nil, err
	}
	d, err := findUPnP(gw)
	if err != nil {
		return nil, err
	}
	extIP, err := d.externalIP()
	if err != nil {
		extIP, _ = gatewayIP()
	}
	args := fmt.Sprintf(
		"<NewRemoteHost></NewRemoteHost><NewExternalPort>%d</NewExternalPort>"+
			"<NewProtocol>UDP</NewProtocol><NewInternalPort>%d</NewInternalPort>"+
			"<NewInternalClient>%s</NewInternalClient><NewEnabled>1</NewEnabled>"+
			"<NewPortMappingDescription>lynet</NewPortMappingDescription>"+
			"<NewLeaseDuration>%d</NewLeaseDuration>",
		port, port, localIP.String(), upnpLifetime,
	)
	if _, err := d.soap("AddPortMapping", args); err != nil {
		return nil, err
	}
	m := &natMapping{
		external: netip.AddrPortFrom(extIP, port),
		interval: upnpRefresh,
	}
	m.renew = func() error {
		_, err := d.soap("AddPortMapping", args)
		return err
	}
	return m, nil
}

// ---------------------------------------------------------------- 调度

// startPortMappingLoop 在后台尝试端口映射，成功后把公网端点写入 n.natMappings，
// localEndpoints 会自动把它加入 KEEP/SyncReq 候选。失败静默，30 秒后重试。
func (n *Node) startPortMappingLoop() {
	if n.Cfg == nil || !n.Cfg.PortMapping {
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		gw, err := gatewayIP()
		if err != nil {
			return
		}
		localIP, err := localIPForGateway(gw)
		if err != nil {
			return
		}
		ports := []uint16{uint16(n.localPort.Load())}
		if p := n.udpAuxPort.Load(); p > 0 && p != int32(ports[0]) {
			ports = append(ports, uint16(p))
		}
		retry := time.NewTicker(30 * time.Second)
		defer retry.Stop()
		var mapped []*natMapping
		var renew *time.Ticker
		defer func() {
			if renew != nil {
				renew.Stop()
			}
			for _, m := range mapped {
				_ = m.renew // 保活由定时器负责；进程退出时映射随 lease 过期
			}
		}()
		for {
			if len(mapped) == 0 {
				mapped = nil
				for _, p := range ports {
					m, err := n.pmpMapPort(p)
					if err != nil {
						m, err = n.upnpMapPort(p, localIP)
					}
					if err == nil && m.external.IsValid() {
						mapped = append(mapped, m)
					}
				}
				if len(mapped) > 0 {
					eps := make([]netip.AddrPort, 0, len(mapped))
					for _, m := range mapped {
						eps = append(eps, m.external)
					}
					n.natMappings.Store(eps)
					n.log.Printf("网关端口映射成功，公网端点: %v", eps)
					renew = time.NewTicker(natPMPRefresh)
				}
			}
			select {
			case <-n.stop:
				return
			case <-retry.C:
				if len(mapped) > 0 {
					continue
				}
			case <-func() <-chan time.Time {
				if renew == nil {
					return make(chan time.Time)
				}
				return renew.C
			}():
				if renew == nil {
					continue
				}
				ok := true
				for _, m := range mapped {
					if err := m.renew(); err != nil {
						ok = false
					}
				}
				if !ok {
					n.natMappings.Store([]netip.AddrPort{})
					mapped = nil
					renew.Stop()
					renew = nil
				}
			}
		}
	}()
}
