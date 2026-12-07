// lynet 客户端命令行：lynet start|stop|restart|status|peers|ip|join|server|links|leave|run|init|version
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"lynet/internal/app"
	"lynet/internal/cfg"
	"lynet/internal/ctl"
	"lynet/internal/node"
)

const usage = `lynet - 自建异地虚拟局域网（P2P，无中继）

用法:
  lynet                     进入交互式命令行
  lynet start               启动后台节点
  lynet stop                停止后台节点
  lynet restart             重启后台节点
  lynet status              查看本节点状态（虚拟 IP / 对端 / 直连情况）
  lynet peers               列出局域网对端
  lynet ip                  仅输出本机虚拟 IP
  lynet join <网段名>        申请加入指定网段（可同时加入多个网段）
  lynet server <地址:端口>   同时连接另一台心跳服务器（使用其默认网段）
  lynet links               列出所有服务器/网段链路
  lynet leave <链路ID>       退出指定网段
  lynet run                 前台运行（由系统服务调用）
  lynet init [参数]          生成配置文件
  lynet version             显示版本

  -config <path>            指定配置文件路径
`

func main() {
	// Thread/scheduler tuning is intentionally disabled; use Go defaults.
	// 性能诊断：LYNET_PPROF=127.0.0.1:6060 时开启 pprof
	if addr := os.Getenv("LYNET_PPROF"); addr != "" {
		go func() { _ = http.ListenAndServe(addr, nil) }()
	}

	args, cfgPath := splitArgs(os.Args[1:])

	fs := flag.NewFlagSet("lynet", flag.ContinueOnError)
	server := fs.String("server", "", "init: 服务端地址 host:port")
	secret := fs.String("secret", "", "init: 网络密钥")
	name := fs.String("name", "", "init: 节点名称")
	listen := fs.Int("listen", 0, "init: 本地 UDP 端口")
	iface := fs.String("iface", "", "init: TUN 设备名")
	notray := fs.Bool("notray", false, "init: 无托盘（无界面）运行")
	fs.Usage = func() { fmt.Print(usage) }

	if len(args) == 0 {
		repl(cfgPath)
		return
	}
	sub := args[0]
	_ = fs.Parse(args[1:])

	// 除 init/version/help/run 外，其余命令都依赖客户端配置
	switch sub {
	case "run", "daemon", "init", "version", "-v", "--version", "help", "-h", "--help":
	default:
		if _, err := os.Stat(cfgPath); err != nil {
			fmt.Fprintf(os.Stderr, "未找到客户端配置：%s\n", cfgPath)
			fmt.Fprintln(os.Stderr, "本机没有安装 lynet 客户端（或配置被删除）。")
			if _, e := os.Stat("/usr/local/bin/lynet-server"); e == nil {
				fmt.Fprintln(os.Stderr, "检测到本机是 lynet 服务端，请改用：lynet-server status | nodes | restart")
			} else {
				fmt.Fprintln(os.Stderr, "安装客户端：bash install.sh client -s <服务器IP:7788> -k <网络密钥> -n <节点名>")
			}
			os.Exit(1)
		}
	}

	switch sub {
	case "run", "daemon":
		lg := newLogger(cfg.DefaultDataDir())
		if c, err := cfg.Load(cfgPath); err == nil {
			lg = newLogger(c.DataDir)
		}
		if err := app.Run(cfgPath, lg); err != nil {
			fmt.Fprintf(os.Stderr, "运行失败: %v\n", err)
			os.Exit(1)
		}
	case "start", "stop", "restart":
		if err := serviceCtl(sub, cfgPath); err != nil {
			fmt.Fprintf(os.Stderr, "操作失败: %v\n", err)
			os.Exit(1)
		}
	case "status":
		printStatus(cfgPath, fs.NArg() > 0)
	case "peers", "ls":
		printPeers(cfgPath)
	case "ip", "myip":
		printIP(cfgPath)
	case "join":
		if fs.NArg() < 1 {
			fmt.Fprintln(os.Stderr, "用法: lynet join <网段名称>")
			os.Exit(2)
		}
		joinSegment(cfgPath, fs.Arg(0))
	case "server":
		if fs.NArg() < 1 {
			fmt.Fprintln(os.Stderr, "用法: lynet server <服务器地址:端口>")
			os.Exit(2)
		}
		addServer(cfgPath, fs.Arg(0))
	case "links", "link":
		printLinks(cfgPath)
	case "leave":
		if fs.NArg() < 1 {
			fmt.Fprintln(os.Stderr, "用法: lynet leave <链路ID>，可用 lynet links 查看")
			os.Exit(2)
		}
		if err := ctlClient(cfgPath).Leave(fs.Arg(0)); err != nil {
			fmt.Fprintf(os.Stderr, "退出网段失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("已退出该网段")
	case "init":
		err := initConfig(cfgPath, map[string]string{
			"server": *server, "secret": *secret, "name": *name,
			"iface":  *iface,
			"notray": fmt.Sprint(*notray),
			"listen": fmt.Sprint(*listen),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "初始化失败: %v\n", err)
			os.Exit(1)
		}
	case "version", "-v", "--version":
		fmt.Printf("lynet %s (%s/%s)\n", node.Version, runtime.GOOS, runtime.GOARCH)
	default:
		fmt.Print(usage)
		os.Exit(2)
	}
}

// splitArgs 支持 -config 出现在任意位置。
func splitArgs(args []string) ([]string, string) {
	cfgPath := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-config" || a == "--config" {
			if i+1 < len(args) {
				cfgPath = args[i+1]
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-config=") {
			cfgPath = strings.TrimPrefix(a, "-config=")
			continue
		}
		rest = append(rest, a)
	}
	if cfgPath == "" {
		cfgPath = cfg.DefaultConfigPath()
	}
	return rest, cfgPath
}

func initConfig(path string, kv map[string]string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	c := cfg.New(path)
	c.Server = kv["server"]
	c.Secret = kv["secret"]
	c.Name = kv["name"]
	c.Mode = "tun"
	c.Iface = kv["iface"]
	c.MTU = 1380
	c.FastMode = true
	c.RawMode = true
	c.AggressivePunch = true
	c.MTUProbe = true
	// v2.0.3：三项打洞增强默认开启。
	c.PortMapping = true
	c.SecondaryPort = true
	c.MemorizedPaths = true
	// v2.0.0：中继默认关闭，纯 P2P。需要中继时在配置里显式写 "relay_enabled": true。
	c.RelayEnabled = false
	c.BlockedPorts = []int{9993}
	c.DataDir = filepath.Dir(path)
	if v := kv["listen"]; v != "" && v != "0" {
		fmt.Sscanf(v, "%d", &c.Listen)
	}
	if c.Name == "" {
		h, _ := os.Hostname()
		c.Name = h
	}
	c.NoTray = kv["notray"] == "true"
	if c.Server == "" {
		return fmt.Errorf("缺少 -server 参数")
	}
	if c.Secret == "" {
		return fmt.Errorf("缺少 -secret 参数")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := c.Save(); err != nil {
		return err
	}
	fmt.Printf("已生成配置: %s\n", path)
	return nil
}

func newLogger(dataDir string) *log.Logger {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return log.New(os.Stdout, "", log.LstdFlags)
	}
	p := filepath.Join(dataDir, "lynet.log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 5<<20 {
		_ = os.Remove(p)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return log.New(os.Stdout, "", log.LstdFlags)
	}
	return log.New(io.MultiWriter(os.Stdout, f), "", log.LstdFlags)
}

func loadCfg(path string) *cfg.Config {
	c, err := cfg.Load(path)
	if err != nil {
		return nil
	}
	return c
}

func ctlClient(path string) *ctl.Client {
	c := loadCfg(path)
	addr := "127.0.0.1:11079"
	if c != nil && c.Control != "" {
		addr = c.Control
	}
	return ctl.NewClient(addr)
}

func serviceCtl(action, path string) error {
	if runtime.GOOS != "windows" {
		out, err := exec.Command("systemctl", action, "lynet").CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		fmt.Printf("lynet 服务已%s\n", map[string]string{"start": "启动", "stop": "停止", "restart": "重启"}[action])
		return nil
	}
	cli := ctlClient(path)
	switch action {
	case "start":
		if cli.Alive() {
			fmt.Println("lynet 已在运行")
			return nil
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if err := spawnDetached(self, path); err != nil {
			return err
		}
		// 先等控制接口就绪。不再在中途盲目补 spawn：旧进程可能只是尚未
		// 释放端口/TUN，补一次会拉起第二个实例争抢资源，反而导致新进程
		// 注册失败（unreachable network）、peers 为空，必须再 restart 一次。
		up := false
		for i := 0; i < 75; i++ {
			time.Sleep(200 * time.Millisecond)
			if cli.Alive() {
				up = true
				break
			}
		}
		if !up {
			return fmt.Errorf("启动超时，请查看日志 %s", filepath.Join(cfg.DefaultDataDir(), "lynet.log"))
		}
		// 控制口就绪后继续等链路真正连上服务器，再向用户报告成功。
		waitLinksConnected(cli, 25*time.Second)
		fmt.Println("lynet 已启动，托盘图标已就绪")
		return nil
	case "stop":
		if !cli.Alive() {
			fmt.Println("lynet 未在运行")
			return nil
		}
		_ = cli.Stop()
		for i := 0; i < 40; i++ {
			time.Sleep(200 * time.Millisecond)
			if !cli.Alive() {
				break
			}
		}
		if cli.Alive() {
			_ = killAllLynet()
			time.Sleep(400 * time.Millisecond)
		}
		fmt.Println("lynet 已停止")
	case "restart":
		if cli.Alive() {
			_ = cli.Stop()
			// 优雅退出：控制接口在 m.Stop() 完成后才 Close，关闭 Wintun/
			// UDP 端口需要时间。给足 8 秒，避免过早走强杀路径。
			for i := 0; i < 40; i++ {
				time.Sleep(200 * time.Millisecond)
				if !cli.Alive() {
					break
				}
			}
			if cli.Alive() {
				// 仍未退出才强杀，且排除自身 PID（见 killAllLynet）。
				_ = killAllLynet()
				// 强杀后控制口会立即消失，但 TUN/端口可能还在释放，
				// 固定等待让系统回收资源，避免新进程抢占时注册失败。
				time.Sleep(800 * time.Millisecond)
			}
		}
		return serviceCtl("start", path)
	}
	return nil
}

// killAllLynet 无控制台窗口地强制结束残留 lynet 进程。
// 两个关键点：
//  1. exec.Command("taskkill", ...) 默认会新建控制台窗口并一闪而过，
//     CREATE_NO_WINDOW 可消除该闪烁。
//  2. 必须排除当前 CLI 自身的 PID：执行 restart/stop 命令的也是 lynet.exe，
//     不加过滤会把自己一起杀掉，导致命令在等待中途"消失"、既不打印成功
//     也不等待链路就绪，用户看到的正是"restart 后连不上、要再按一次"。
func killAllLynet() error {
	args := []string{"/F", "/IM", "lynet.exe"}
	if self := os.Getpid(); self > 0 {
		args = append(args, "/FI", fmt.Sprintf("PID ne %d", self))
	}
	cmd := exec.Command("taskkill", args...)
	cmd.SysProcAttr = noWindowSysProcAttr()
	return cmd.Run()
}

// waitLinksConnected 等待所有链路的 ServerConnected 变为 true。
// 控制接口在链路启动之前就绑定（见 app.Run），仅 cli.Alive() 返回成功
// 只代表控制口就绪，节点可能还没注册到服务器——此时 lynet peers 为空。
// 这里等待链路真正连上，避免 restart 一返回就查 peers 得到"暂无对端节点"。
func waitLinksConnected(cli *ctl.Client, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		links, err := cli.Links()
		if err == nil && len(links) > 0 {
			allConnected := true
			for _, l := range links {
				if !l.Connected {
					allConnected = false
					break
				}
			}
			if allConnected {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// linkBrief 是 links.json 里一条链路的最小描述，用于保证命令行始终列出
// 所有"已配置"的链路，即使控制通道连到的实例只加载了其中一部分。
type linkBrief struct {
	ID     string `json:"id"`
	Server string `json:"server"`
	Name   string `json:"name"`
	CIDR   string `json:"cidr"`
}

// diskStatuses 从磁盘 links.json + 每链路 status.json 构造状态清单。
// 优先读取 links/<id>/status.json 的实时状态；读不到时用配置生成占位状态，
// 这样升级重启 / 多实例竞态时也不会漏掉已经加入的网络。
func diskStatuses(dir string) []node.Status {
	b, err := os.ReadFile(filepath.Join(dir, "links.json"))
	if err != nil {
		return nil
	}
	var store struct {
		Links []linkBrief `json:"links"`
	}
	if json.Unmarshal(b, &store) != nil || len(store.Links) == 0 {
		return nil
	}
	out := make([]node.Status, 0, len(store.Links))
	for _, l := range store.Links {
		var st node.Status
		p := filepath.Join(dir, "links", l.ID, "status.json")
		if sb, e := os.ReadFile(p); e == nil && json.Unmarshal(sb, &st) == nil && st.VirtualIP != "" {
			out = append(out, st)
			continue
		}
		// 老布局：单链路 status.json 直接放在 data_dir 下。
		if sb, e := os.ReadFile(filepath.Join(dir, "status.json")); e == nil &&
			json.Unmarshal(sb, &st) == nil && st.VirtualIP != "" &&
			(len(store.Links) == 1 || st.Server == l.Server) {
			out = append(out, st)
			continue
		}
		out = append(out, node.Status{Name: l.Name, Server: l.Server, CIDR: l.CIDR})
	}
	return out
}

// mergeStatuses 合并"控制通道实时状态"与"磁盘已配置链路"。
// 磁盘清单保证不漏链路；控制通道的同一条（server+cidr 匹配）用实时状态覆盖。
func mergeStatuses(disk, live []node.Status) []node.Status {
	used := make([]bool, len(live))
	out := make([]node.Status, 0, len(disk)+len(live))
	for _, d := range disk {
		matched := false
		for i, lv := range live {
			if used[i] || lv.Server == "" {
				continue
			}
			if lv.Server == d.Server && (d.CIDR == "" || lv.CIDR == d.CIDR) {
				out = append(out, lv)
				used[i] = true
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, d)
		}
	}
	for i, lv := range live {
		if !used[i] {
			out = append(out, lv)
		}
	}
	return out
}

func liveStatuses(path string) []node.Status {
	cli := ctlClient(path)
	live, _ := cli.Statuses()
	c := loadCfg(path)
	dir := cfg.DefaultDataDir()
	if c != nil {
		dir = c.DataDir
	}
	disk := diskStatuses(dir)
	if merged := mergeStatuses(disk, live); len(merged) > 0 {
		return merged
	}
	// 控制通道可用但没有 Statuses（旧实例）时退回单节点 Status。
	if st, err := cli.Status(); err == nil && st != nil && st.VirtualIP != "" {
		return []node.Status{*st}
	}
	return nil
}

func liveStatus(path string) *node.Status {
	list := liveStatuses(path)
	if len(list) == 0 {
		return nil
	}
	return &list[0]
}

func printStatus(path string, verbose bool) {
	list := liveStatuses(path)
	if len(list) == 0 {
		fmt.Println("无法获取运行状态：节点可能未启动，请执行 lynet start")
		os.Exit(1)
	}
	for i, st := range list {
		if len(list) > 1 {
			fmt.Printf("--- 链路 %d/%d ---\n", i+1, len(list))
		}
		state := "未连接"
		if st.ServerConnected {
			state = "已连接"
		}
		name := st.Name
		if i > 0 && len(list) > 1 && name == "" {
			name = "-"
		}
		fmt.Printf("节点名称   : %s\n", name)
		fmt.Printf("节点 ID    : %s\n", st.NodeID)
		fmt.Printf("虚拟 IP    : %s (%s)\n", st.VirtualIP, st.CIDR)
		fmt.Printf("运行模式   : %s\n", st.Mode)
		fmt.Printf("服务器     : %s [%s]\n", st.Server, state)
		fmt.Printf("最近同步   : %s\n", st.LastSync)
		if st.LastError != "" {
			fmt.Printf("最近错误   : %s\n", strings.TrimPrefix(st.LastError, "LYNET_DELETED:"))
		}
		fmt.Printf("在线对端   : %d\n", len(st.Peers))
		if verbose || len(st.Peers) > 0 {
			printPeerTable(&st)
		}
	}
}

func printPeers(path string) {
	list := liveStatuses(path)
	if len(list) == 0 {
		fmt.Println("无法获取运行状态：节点可能未启动")
		os.Exit(1)
	}
	for i := range list {
		if len(list) > 1 {
			fmt.Printf("--- 链路 %d/%d（%s）---\n", i+1, len(list), list[i].CIDR)
		}
		printPeerTable(&list[i])
	}
}

func printIP(path string) {
	// Every joined link has its own virtual IP. Print all of them (deduplicated),
	// one per line; single-link installs keep the original one-line output.
	list := liveStatuses(path)
	var ips []string
	for _, st := range list {
		if st.VirtualIP != "" {
			dup := false
			for _, x := range ips {
				if x == st.VirtualIP {
					dup = true
					break
				}
			}
			if !dup {
				ips = append(ips, st.VirtualIP)
			}
		}
	}
	if len(ips) == 0 {
		fmt.Fprintln(os.Stderr, "暂无虚拟 IP（节点未启动或尚未注册）")
		os.Exit(1)
	}
	for _, ip := range ips {
		fmt.Println(ip)
	}
}

// askReplace 在遇到本地重复网段时询问用户：退出冲突网段，还是更换名称。
func askReplace(err error) bool {
	fmt.Println(strings.TrimPrefix(err.Error(), "LYNET_DUP:"))
	fmt.Print("输入 y 退出冲突网段后继续，输入 n 更换网段名称，其它键取消: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

func joinSegment(path, name string) {
	cli := ctlClient(path)
	err := cli.Join(name, false)
	if err != nil && strings.Contains(err.Error(), "LYNET_DUP") {
		if !askReplace(err) {
			return
		}
		err = cli.Join(name, true)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "加入网段失败: %s\n", strings.TrimPrefix(err.Error(), "LYNET_DUP:"))
		os.Exit(1)
	}
	fmt.Printf("已开始加入网段 %q，虚拟 IP 将在下一次心跳后生效\n", name)
}

func addServer(path, server string) {
	cli := ctlClient(path)
	err := cli.AddServer(server, false)
	if err != nil && strings.Contains(err.Error(), "LYNET_DUP") {
		if !askReplace(err) {
			return
		}
		err = cli.AddServer(server, true)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "添加心跳服务器失败: %s\n", strings.TrimPrefix(err.Error(), "LYNET_DUP:"))
		os.Exit(1)
	}
	fmt.Printf("已开始连接心跳服务器 %s\n", server)
}

func printLinks(path string) {
	links, err := ctlClient(path).Links()
	if err != nil || len(links) == 0 {
		fmt.Println("无法获取链路信息：节点可能未启动")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "链路ID\t服务器\t网段名\t虚拟网段\t虚拟IP\t状态")
	for _, l := range links {
		// 网段名称不对外展示，只知道 CIDR；客户端必须自行记住名称才能加入。
		seg := "(默认)"
		if l.SegmentName != "" {
			seg = "(已设置)"
		}
		state := "离线"
		if l.Connected {
			state = "已连接"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", l.ID, l.Server, seg, l.CIDR, l.IP, state)
	}
	tw.Flush()
}

// 行标记在 tabwriter 排版完成后再替换成 ANSI 颜色，避免颜色码被算进列宽。
// 有中继的行优先标蓝；非直连且无中继标红；直连行保持默认色。
const (
	peerRowRed  = "\x01"
	peerRowBlue = "\x02"
)

func printPeerTable(st *node.Status) {
	if len(st.Peers) == 0 {
		fmt.Println("（暂无对端节点）")
		return
	}
	// 每个网段（链路）内：非直连在前、直连在后；组内按名称排序保证稳定。
	peers := append([]node.PeerStatus(nil), st.Peers...)
	sort.SliceStable(peers, func(i, j int) bool {
		if peers[i].Direct != peers[j].Direct {
			return !peers[i].Direct
		}
		return peers[i].Name < peers[j].Name
	})

	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "名称\t虚拟IP\t平台\t直连\tCost\tRTT\t中继\t中继策略\t对端地址")
	for _, p := range peers {
		direct := "否"
		if p.Direct {
			direct = "是"
		}
		rtt := "-"
		if p.RTTms > 0 {
			rtt = fmt.Sprintf("%dms", p.RTTms)
		}
		relay := p.Relay
		if relay == "" {
			relay = "-"
		}
		policy := p.RelayPolicy
		if policy == "" {
			policy = "跟随默认"
		}
		ep := p.Endpoint
		if ep == "" {
			ep = "-"
		}
		mark := ""
		switch {
		case p.Relay != "":
			mark = peerRowBlue
		case !p.Direct:
			mark = peerRowRed
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s%s\n", p.Name, p.IP, p.Platform, direct, p.Cost, rtt, relay, policy, ep, mark)
	}
	_ = tw.Flush()

	color := stdoutIsTerminal()
	for _, line := range strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n") {
		switch {
		case strings.HasSuffix(line, peerRowBlue):
			line = strings.TrimSuffix(line, peerRowBlue)
			if color {
				line = "\x1b[34m" + line + "\x1b[0m"
			}
		case strings.HasSuffix(line, peerRowRed):
			line = strings.TrimSuffix(line, peerRowRed)
			if color {
				line = "\x1b[31m" + line + "\x1b[0m"
			}
		}
		fmt.Println(line)
	}
}

// repl 是 Windows 上常用的交互式命令行。
func repl(path string) {
	fmt.Printf("lynet %s 交互式命令行（输入 help 查看命令，exit 退出）\n", node.Version)
	sc := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("lynet> ")
		if !sc.Scan() {
			return
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		switch fields[0] {
		case "help", "?", "h":
			fmt.Print(usage)
		case "status", "st":
			printStatus(path, true)
		case "peers", "ls":
			printPeers(path)
		case "ip":
			printIP(path)
		case "join":
			if len(fields) > 1 {
				joinSegment(path, strings.Join(fields[1:], " "))
			} else {
				fmt.Println("用法: join <网段名称>")
			}
		case "server":
			if len(fields) > 1 {
				addServer(path, fields[1])
			} else {
				fmt.Println("用法: server <服务器地址:端口>")
			}
		case "links":
			printLinks(path)
		case "leave":
			if len(fields) > 1 {
				if err := ctlClient(path).Leave(fields[1]); err != nil {
					fmt.Fprintf(os.Stderr, "退出网段失败: %v\n", err)
				} else {
					fmt.Println("已退出该网段")
				}
			} else {
				fmt.Println("用法: leave <链路ID>")
			}
		case "start", "stop", "restart":
			if err := serviceCtl(fields[0], path); err != nil {
				fmt.Fprintf(os.Stderr, "操作失败: %v\n", err)
			}
		case "version":
			fmt.Printf("lynet %s (%s/%s)\n", node.Version, runtime.GOOS, runtime.GOARCH)
		case "exit", "quit", "q":
			return
		default:
			fmt.Printf("未知命令: %s（输入 help 查看）\n", fields[0])
		}
	}
}
