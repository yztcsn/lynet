package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"lynet/internal/ctl"
	"lynet/internal/node"
)

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("编码 JSON 失败: %v", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("写入 %s 失败: %v", path, err)
	}
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("分配本地端口失败: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

type fakeCtlManager struct {
	statuses []node.Status
}

func (f *fakeCtlManager) Statuses() []node.Status      { return f.statuses }
func (f *fakeCtlManager) Links() []ctl.LinkInfo        { return nil }
func (f *fakeCtlManager) Join(string, bool) error      { return nil }
func (f *fakeCtlManager) AddServer(string, bool) error { return nil }
func (f *fakeCtlManager) Leave(string) error           { return nil }

func TestDiskStatusesReadsPerLinkAndLegacyStatus(t *testing.T) {
	dir := t.TempDir()
	store := struct {
		Links []linkBrief `json:"links"`
	}{
		Links: []linkBrief{
			{ID: "a", Server: "s1:7788", Name: "A", CIDR: "10.88.0.0/16"},
			{ID: "b", Server: "s2:7788", Name: "B", CIDR: "10.0.0.0/16"},
			{ID: "c", Server: "s3:7788", Name: "C", CIDR: "10.10.0.0/16"},
		},
	}
	writeJSONFile(t, filepath.Join(dir, "links.json"), store)
	writeJSONFile(t, filepath.Join(dir, "links", "a", "status.json"), node.Status{
		NodeID: "a-node", Name: "A-live", VirtualIP: "10.88.0.2", Server: "s1:7788",
		CIDR: "10.88.0.0/16", ServerConnected: true,
	})
	writeJSONFile(t, filepath.Join(dir, "status.json"), node.Status{
		NodeID: "b-node", Name: "B-live", VirtualIP: "10.0.0.2", Server: "s2:7788",
		CIDR: "10.0.0.0/16", ServerConnected: true,
	})

	got := diskStatuses(dir)
	if len(got) != 3 {
		t.Fatalf("diskStatuses 返回 %d 条，期望 3 条: %+v", len(got), got)
	}
	if got[0].VirtualIP != "10.88.0.2" || got[0].Name != "A-live" {
		t.Fatalf("第一条未使用 per-link status.json: %+v", got[0])
	}
	if got[1].VirtualIP != "10.0.0.2" || got[1].Name != "B-live" {
		t.Fatalf("第二条未使用旧版 status.json: %+v", got[1])
	}
	if got[2].VirtualIP != "" || got[2].Server != "s3:7788" || got[2].CIDR != "10.10.0.0/16" {
		t.Fatalf("第三条未生成配置占位状态: %+v", got[2])
	}
}

func TestDiskStatusesWithoutLinksReturnsNil(t *testing.T) {
	dir := t.TempDir()
	if got := diskStatuses(dir); got != nil {
		t.Fatalf("没有 links.json 时应返回 nil，实际 %+v", got)
	}
	writeJSONFile(t, filepath.Join(dir, "links.json"), struct {
		Links []linkBrief `json:"links"`
	}{})
	if got := diskStatuses(dir); got != nil {
		t.Fatalf("空链路清单应返回 nil，实际 %+v", got)
	}
}

func TestMergeStatusesKeepsDiskConfiguredLinks(t *testing.T) {
	disk := []node.Status{
		{Name: "A", Server: "s1:7788", CIDR: "10.88.0.0/16"},
		{Name: "B", Server: "s2:7788", CIDR: "10.0.0.0/16"},
		{Name: "C", Server: "s3:7788", CIDR: "10.10.0.0/16"},
	}
	live := []node.Status{
		{Name: "A-live", Server: "s1:7788", CIDR: "10.88.0.0/16", VirtualIP: "10.88.0.2"},
		{Name: "X-live", Server: "s9:7788", CIDR: "10.99.0.0/16", VirtualIP: "10.99.0.2"},
	}

	got := mergeStatuses(disk, live)
	if len(got) != 4 {
		t.Fatalf("mergeStatuses 返回 %d 条，期望 4 条: %+v", len(got), got)
	}
	if got[0].Name != "A-live" || got[0].VirtualIP != "10.88.0.2" {
		t.Fatalf("匹配链路未用实时状态覆盖: %+v", got[0])
	}
	if got[1].Name != "B" || got[2].Name != "C" {
		t.Fatalf("磁盘中配置但控制通道缺失的链路被丢弃: %+v", got)
	}
	if got[3].Name != "X-live" {
		t.Fatalf("控制通道多出的链路被丢弃: %+v", got[3])
	}
}

func TestMergeStatusesHandlesEmptyDiskCIDRWithoutReusingLive(t *testing.T) {
	disk := []node.Status{
		{Name: "A", Server: "s1:7788"},
		{Name: "B", Server: "s1:7788"},
	}
	live := []node.Status{
		{Name: "A-live", Server: "s1:7788", CIDR: "10.88.0.0/16", VirtualIP: "10.88.0.2"},
		{Name: "B-live", Server: "s1:7788", CIDR: "10.0.0.0/16", VirtualIP: "10.0.0.2"},
	}

	got := mergeStatuses(disk, live)
	if len(got) != 2 {
		t.Fatalf("mergeStatuses 返回 %d 条，期望 2 条: %+v", len(got), got)
	}
	if got[0].Name != "A-live" || got[1].Name != "B-live" {
		t.Fatalf("同一服务器多条链路匹配错误: %+v", got)
	}
}

func TestLiveStatusesMergesDiskLinksWhenControlHasOnlyOneStatus(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "lynet.json")
	writeJSONFile(t, cfgPath, map[string]any{
		"server":   "s1:7788",
		"data_dir": dir,
		"control":  freeTCPAddr(t),
	})
	store := struct {
		Links []linkBrief `json:"links"`
	}{
		Links: []linkBrief{
			{ID: "default", Server: "s1:7788", Name: "A", CIDR: "10.88.0.0/16"},
			{ID: "net2", Server: "s2:7788", Name: "B", CIDR: "10.0.0.0/16"},
			{ID: "net3", Server: "s3:7788", Name: "C", CIDR: "10.10.0.0/16"},
		},
	}
	writeJSONFile(t, filepath.Join(dir, "links.json"), store)

	c := loadCfg(cfgPath)
	if c == nil {
		t.Fatal("测试配置加载失败")
	}
	mgr := &fakeCtlManager{statuses: []node.Status{{
		Name: "A-live", Server: "s1:7788", CIDR: "10.88.0.0/16", VirtualIP: "10.88.0.2",
	}}}
	srv, err := ctl.Serve(c.Control, mgr, func() {})
	if err != nil {
		t.Fatalf("启动测试控制通道失败: %v", err)
	}
	defer srv.Close()

	got := liveStatuses(cfgPath)
	if len(got) != 3 {
		t.Fatalf("liveStatuses 返回 %d 条，期望 3 条: %+v", len(got), got)
	}
	if got[0].VirtualIP != "10.88.0.2" {
		t.Fatalf("第一条未使用控制通道实时状态: %+v", got[0])
	}
	if got[1].Server != "s2:7788" || got[2].Server != "s3:7788" {
		t.Fatalf("磁盘中已配置的其他网络仍然丢失: %+v", got)
	}
}

func TestMergeStatusesPreservesOrderOfExtraLiveLinks(t *testing.T) {
	disk := []node.Status{{Name: "A", Server: "s1:7788", CIDR: "10.88.0.0/16"}}
	live := []node.Status{
		{Name: "A-live", Server: "s1:7788", CIDR: "10.88.0.0/16", VirtualIP: "10.88.0.2"},
		{Name: "B", Server: "s2:7788", CIDR: "10.0.0.0/16", VirtualIP: "10.0.0.2"},
		{Name: "C", Server: "s3:7788", CIDR: "10.10.0.0/16", VirtualIP: "10.10.0.2"},
	}
	want := []string{"A-live", "B", "C"}
	got := mergeStatuses(disk, live)
	names := make([]string, 0, len(got))
	for _, st := range got {
		names = append(names, st.Name)
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("链路顺序错误: got %v want %v", names, want)
	}
}
