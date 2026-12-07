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
)

// Run 启动常驻进程（前台），由 systemd / 计划任务 / lynet start 拉起。
func Run(cfgPath string, lg *log.Logger) error {
	tuneWindows()
	m, err := NewManager(cfgPath, lg)
	if err != nil {
		return err
	}
	c, err := cfg.Load(cfgPath)
	if err != nil {
		return err
	}
	done := make(chan struct{}, 1)
	shutdown := func() {
		select {
		case done <- struct{}{}:
		default:
		}
	}
	// 控制接口必须在链路启动之前绑定：若端口已被另一个 lynet 实例占用，
	// 本实例直接退出，避免重复实例争抢 UDP/TUN 端口、以及留下没有控制
	// 接口的僵尸进程（升级重启时计划任务与应用自启动最容易触发）。
	if c.Control != "" {
		ctlSrv, err := ctl.Serve(c.Control, m, shutdown)
		if err != nil {
			if ctl.NewClient(c.Control).Alive() {
				return fmt.Errorf("lynet 已在运行（控制接口 %s 被占用），本实例退出", c.Control)
			}
			lg.Printf("本地控制接口不可用（%s）: %v，数据面继续运行", c.Control, err)
		} else {
			defer ctlSrv.Close()
		}
	}

	lg.Printf("lynet %s 启动，节点 %s，链路 %d 条，服务器 %s", node.Version,
		m.ident.ID, len(m.snapshotLinks()), c.Server)

	if err := m.Start(); err != nil {
		return err
	}
	if !c.NoTray {
		if n := m.FirstNode(); n != nil {
			startTray(n, shutdown, lg.Printf)
		}
	}

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-ch:
	case <-done:
	}
	lg.Printf("正在退出")
	m.Stop()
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
