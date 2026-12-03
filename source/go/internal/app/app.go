// Package app 组装节点、代理、控制接口与托盘，供命令行调用。
package app

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"lynet/internal/cfg"
	"lynet/internal/ctl"
	"lynet/internal/node"
	"lynet/internal/proxy"
)

// Run 启动常驻进程（前台），由 systemd / 计划任务 / lynet start 拉起。
func Run(cfgPath string, lg *log.Logger) error {
	tuneWindows()
	c, err := cfg.Load(cfgPath)
	if err != nil {
		return err
	}
	id, priv, err := cfg.LoadOrCreateIdentity(c.DataDir)
	if err != nil {
		return fmt.Errorf("加载身份失败: %w", err)
	}
	lg.Printf("lynet %s 启动，节点 %s (%s)，模式 %s，服务器 %s", node.Version, c.Name, id.ID, c.Mode, c.Server)

	n, err := node.New(c, id, priv, lg)
	if err != nil {
		return err
	}
	if err := n.Start(); err != nil {
		return err
	}
	if c.Mode == "proxy" {
		proxy.Start(n, c.Socks, c.Forwards, lg)
	}

	done := make(chan struct{}, 1)
	shutdown := func() {
		select {
		case done <- struct{}{}:
		default:
		}
	}
	if c.Control != "" {
		ctlSrv, err := ctl.Serve(c.Control, n, shutdown)
		if err != nil {
			lg.Printf("本地控制接口不可用（%s）: %v", c.Control, err)
		} else {
			defer ctlSrv.Close()
		}
	}
	if !c.NoTray {
		startTray(n, shutdown, lg.Printf)
	}

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-ch:
	case <-done:
	}
	lg.Printf("正在退出")
	n.Stop()
	time.Sleep(100 * time.Millisecond)
	return nil
}

// StatusText 生成托盘/消息框里显示的状态摘要。
func StatusText(n *node.Node) string {
	st := n.Snapshot()
	s := fmt.Sprintf("节点：%s\n虚拟 IP：%s\n服务器：%s（%s）\n对端：%d 个\n",
		st.Name, st.VirtualIP, st.Server, map[bool]string{true: "已连接", false: "未连接"}[st.ServerConnected], len(st.Peers))
	for _, p := range st.Peers {
		direct := "未直连"
		if p.Direct {
			direct = "直连"
		}
		s += fmt.Sprintf("  · %s  %s  %s\n", p.Name, p.IP, direct)
	}
	return s
}
