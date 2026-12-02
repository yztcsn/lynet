// lynet 客户端命令行：lynet start|stop|restart|status|peers|ip|run|init|version
package main

import (
	"bufio"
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
  lynet run                 前台运行（由系统服务调用）
  lynet init [参数]          生成配置文件
  lynet version             显示版本

  -config <path>            指定配置文件路径
`

func main() {
	// Windows 数据面只有 2 个收包协程 + 1 个 TUN 协程，限制 P 数量可减少
	// 调度器跨核唤醒开销；Linux 侧负载不同，保持默认。
	if runtime.GOOS == "windows" {
		runtime.GOMAXPROCS(2)
	}
	// 性能诊断：LYNET_PPROF=127.0.0.1:6060 时开启 pprof
	if addr := os.Getenv("LYNET_PPROF"); addr != "" {
		go func() { _ = http.ListenAndServe(addr, nil) }()
	}

	args, cfgPath := splitArgs(os.Args[1:])

	fs := flag.NewFlagSet("lynet", flag.ContinueOnError)
	server := fs.String("server", "", "init: 服务端地址 host:port")
	secret := fs.String("secret", "", "init: 网络密钥")
	name := fs.String("name", "", "init: 节点名称")
	mode := fs.String("mode", "", "init: 运行模式 tun|proxy")
	socks := fs.String("socks", "", "init: SOCKS5 监听地址")
	listen := fs.Int("listen", 0, "init: 本地 UDP 端口")
	iface := fs.String("iface", "", "init: TUN 设备名")
	notray := fs.Bool("notray", false, "init: 无托盘（无界面）运行")
	forwards := fs.String("forward", "", "init: 端口映射，多个用逗号分隔")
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
	case "init":
		err := initConfig(cfgPath, map[string]string{
			"server": *server, "secret": *secret, "name": *name,
			"mode": *mode, "socks": *socks, "iface": *iface, "forward": *forwards,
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
	c.Mode = kv["mode"]
	c.Iface = kv["iface"]
	c.Socks = kv["socks"]
	c.MTU = 1400
	c.FastMode = true
	c.RawMode = true
	c.BlockedPorts = []int{9993}
	c.DataDir = filepath.Dir(path)
	if v := kv["listen"]; v != "" && v != "0" {
		fmt.Sscanf(v, "%d", &c.Listen)
	}
	if v := kv["forward"]; v != "" {
		c.Forwards = strings.Split(v, ",")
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
		for i := 0; i < 75; i++ {
			time.Sleep(200 * time.Millisecond)
			if cli.Alive() {
				fmt.Println("lynet 已启动，托盘图标已就绪")
				return nil
			}
			if i == 30 {
				// 第一次拉起可能因端口/文件占用失败，再补一次
				_ = spawnDetached(self, path)
			}
		}
		return fmt.Errorf("启动超时，请查看日志 %s", filepath.Join(cfg.DefaultDataDir(), "lynet.log"))
	case "stop":
		if !cli.Alive() {
			fmt.Println("lynet 未在运行")
			return nil
		}
		_ = cli.Stop()
		time.Sleep(600 * time.Millisecond)
		if cli.Alive() {
			_ = exec.Command("taskkill", "/F", "/IM", "lynet.exe").Run()
		}
		fmt.Println("lynet 已停止")
	case "restart":
		if cli.Alive() {
			_ = cli.Stop()
			for i := 0; i < 25; i++ {
				time.Sleep(200 * time.Millisecond)
				if !cli.Alive() {
					break
				}
			}
			if cli.Alive() {
				_ = exec.Command("taskkill", "/F", "/IM", "lynet.exe").Run()
				for i := 0; i < 10; i++ {
					time.Sleep(300 * time.Millisecond)
					if !cli.Alive() {
						break
					}
				}
			}
		}
		return serviceCtl("start", path)
	}
	return nil
}

func liveStatus(path string) *node.Status {
	if st, err := ctlClient(path).Status(); err == nil {
		return st
	}
	c := loadCfg(path)
	dir := cfg.DefaultDataDir()
	if c != nil {
		dir = c.DataDir
	}
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return nil
	}
	var st node.Status
	if json.Unmarshal(b, &st) != nil {
		return nil
	}
	return &st
}

func printStatus(path string, verbose bool) {
	st := liveStatus(path)
	if st == nil {
		fmt.Println("无法获取运行状态：节点可能未启动，请执行 lynet start")
		os.Exit(1)
	}
	state := "未连接"
	if st.ServerConnected {
		state = "已连接"
	}
	fmt.Printf("节点名称   : %s\n", st.Name)
	fmt.Printf("节点 ID    : %s\n", st.NodeID)
	fmt.Printf("虚拟 IP    : %s (%s)\n", st.VirtualIP, st.CIDR)
	fmt.Printf("运行模式   : %s\n", st.Mode)
	fmt.Printf("服务器     : %s [%s]\n", st.Server, state)
	fmt.Printf("最近同步   : %s\n", st.LastSync)
	if st.LastError != "" {
		fmt.Printf("最近错误   : %s\n", st.LastError)
	}
	fmt.Printf("在线对端   : %d\n", len(st.Peers))
	if verbose || len(st.Peers) > 0 {
		printPeerTable(st)
	}
}

func printPeers(path string) {
	st := liveStatus(path)
	if st == nil {
		fmt.Println("无法获取运行状态：节点可能未启动")
		os.Exit(1)
	}
	printPeerTable(st)
}

func printIP(path string) {
	st := liveStatus(path)
	if st == nil || st.VirtualIP == "" {
		c := loadCfg(path)
		if c != nil {
			if b, err := os.ReadFile(filepath.Join(c.DataDir, "status.json")); err == nil {
				var s node.Status
				if json.Unmarshal(b, &s) == nil && s.VirtualIP != "" {
					fmt.Println(s.VirtualIP)
					return
				}
			}
		}
		fmt.Fprintln(os.Stderr, "暂无虚拟 IP（节点未启动或尚未注册）")
		os.Exit(1)
	}
	fmt.Println(st.VirtualIP)
}

func printPeerTable(st *node.Status) {
	if len(st.Peers) == 0 {
		fmt.Println("（暂无对端节点）")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "名称\t虚拟IP\t平台\t直连\tRTT\t对端地址")
	for _, p := range st.Peers {
		direct := "否"
		if p.Direct {
			direct = "是"
		}
		rtt := "-"
		if p.RTTms > 0 {
			rtt = fmt.Sprintf("%dms", p.RTTms)
		}
		ep := p.Endpoint
		if ep == "" {
			ep = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.IP, p.Platform, direct, rtt, ep)
	}
	tw.Flush()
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
