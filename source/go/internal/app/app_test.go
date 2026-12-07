package app

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lynet/internal/ctl"
	"lynet/internal/node"
)

func testLogger() *log.Logger { return log.New(io.Discard, "", 0) }

type testCtlManager struct{}

func (testCtlManager) Statuses() []node.Status      { return nil }
func (testCtlManager) Links() []ctl.LinkInfo        { return nil }
func (testCtlManager) Join(string, bool) error      { return nil }
func (testCtlManager) AddServer(string, bool) error { return nil }
func (testCtlManager) Leave(string) error           { return nil }

func TestRunExitsWhenControlPortAlreadyOwned(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("分配本地端口失败: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv, err := ctl.Serve(addr, testCtlManager{}, func() {})
	if err != nil {
		t.Fatalf("启动已有实例模拟服务失败: %v", err)
	}
	defer srv.Close()

	cfgPath := filepath.Join(dir, "lynet.json")
	b, err := json.Marshal(map[string]any{
		"server":   "127.0.0.1:7788",
		"control":  addr,
		"data_dir": dir,
		"no_tray":  true,
	})
	if err != nil {
		t.Fatalf("编码配置失败: %v", err)
	}
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}

	err = Run(cfgPath, testLogger())
	if err == nil {
		t.Fatal("控制端口被占用且已有实例存活时，Run 应返回错误")
	}
	if !strings.Contains(err.Error(), "lynet 已在运行") {
		t.Fatalf("错误信息不正确: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "links", "default.json")); !os.IsNotExist(err) {
		t.Fatalf("重复实例不应开始创建链路配置，实际 stat 错误: %v", err)
	}
}
