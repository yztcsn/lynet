package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const cliUsage = `lynet-server - lynet 协调服务器管理

用法:
  lynet-server status          查看服务状态与在线节点
  lynet-server nodes           只列出节点表
  lynet-server start           启动服务（systemd）
  lynet-server stop            停止服务
  lynet-server restart         重启服务
  lynet-server logs [行数]      查看最近日志（默认 50 行）
  lynet-server version         显示版本
  lynet-server run [-config p]  前台运行（由 systemd 调用）

Web 管理界面: http://127.0.0.1:19999（默认仅本机可访问，需对外开放请配置 admin_listen）
`

// handleCLI 处理管理子命令；若不是子命令则返回 false，继续按服务端运行。
func handleCLI(args []string) bool {
	if len(args) < 2 {
		fmt.Print(cliUsage)
		return true
	}
	switch args[1] {
	case "status":
		serverStatus()
	case "nodes":
		serverNodes()
	case "start", "stop", "restart":
		if err := systemctl(args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "操作失败: %v\n", err)
			os.Exit(1)
		}
	case "logs":
		n := "50"
		if len(args) > 2 {
			if _, err := strconv.Atoi(args[2]); err == nil {
				n = args[2]
			}
		}
		cmd := exec.Command("journalctl", "-u", "lynet-server", "-n", n, "--no-pager")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		_ = cmd.Run()
	case "version", "-v", "--version":
		fmt.Printf("lynet-server %s\n", Version)
	case "help", "-h", "--help":
		fmt.Print(cliUsage)
	case "run":
		return false
	default:
		return false
	}
	return true
}

func systemctl(action string) error {
	out, err := exec.Command("systemctl", action, "lynet-server").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("lynet-server 已%s\n", map[string]string{"start": "启动", "stop": "停止", "restart": "重启"}[action])
	return nil
}

func serverCfg() Config {
	cfg := Config{Listen: "0.0.0.0:7788", CIDR: "10.88.0.0/16", StatePath: "/var/lib/lynet/state.json", AdminListen: "127.0.0.1:19999"}
	if b, err := os.ReadFile("/etc/lynet/server.json"); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	return cfg
}

func loadState(path string) *state {
	st := &state{Nodes: map[string]*nodeState{}}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, st)
	}
	if st.Nodes == nil {
		st.Nodes = map[string]*nodeState{}
	}
	return st
}

func serverStatus() {
	cfg := serverCfg()
	active := "未运行"
	if out, err := exec.Command("systemctl", "is-active", "lynet-server").Output(); err == nil {
		active = strings.TrimSpace(string(out))
	}
	st := loadState(cfg.StatePath)
	now := time.Now().Unix()
	online := 0
	for _, n := range st.Nodes {
		if now-n.LastSeen < 30 {
			online++
		}
	}
	fmt.Printf("服务状态   : %s\n", active)
	fmt.Printf("版本       : %s\n", Version)
	fmt.Printf("节点端口   : %s（TCP 注册/心跳 + UDP 打洞信令）\n", cfg.Listen)
	fmt.Printf("Web 管理   : http://%s\n", adminURL(cfg))
	fmt.Printf("虚拟网段   : %s\n", cfg.CIDR)
	fmt.Printf("节点总数   : %d（在线 %d）\n", len(st.Nodes), online)
	fmt.Printf("数据文件   : %s\n", cfg.StatePath)
	if len(st.Nodes) > 0 {
		fmt.Println()
		serverNodes()
	}
}

func adminURL(cfg Config) string {
	host, port, err := splitHostPort(cfg.AdminListen)
	if err != nil || host == "0.0.0.0" || host == "" {
		host = cfg.Advertise
		if h, _, err := splitHostPort(host); err == nil {
			host = h
		}
		if host == "" {
			host = "127.0.0.1"
		}
	}
	if port == "" {
		port = "19999"
	}
	return host + ":" + port
}

func splitHostPort(addr string) (string, string, error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return addr, "", fmt.Errorf("缺少端口")
	}
	return addr[:i], addr[i+1:], nil
}

func serverNodes() {
	cfg := serverCfg()
	st := loadState(cfg.StatePath)
	if len(st.Nodes) == 0 {
		fmt.Println("暂无节点")
		return
	}
	list := make([]*nodeState, 0, len(st.Nodes))
	for _, n := range st.Nodes {
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool { return lessIP(list[i].IP, list[j].IP) })

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "名称\t虚拟IP\t平台\t状态\t最后在线\t观测地址\t节点ID")
	now := time.Now().Unix()
	for _, n := range list {
		status := "离线"
		if now-n.LastSeen < 30 {
			status = "在线"
		}
		if n.Banned {
			status = "已禁用"
		}
		last := time.Unix(n.LastSeen, 0).Format("01-02 15:04:05")
		name := n.Name
		if name == "" {
			name = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", name, n.IP, n.Platform, status, last, dash(n.Observed), n.ID)
	}
	_ = w.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// lessIP 按点分十进制数值排序。
func lessIP(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 4 && i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return a < b
}
