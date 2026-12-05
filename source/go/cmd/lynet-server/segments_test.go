package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"lynet/internal/model"
)

func callRegister(t *testing.T, s *server, req model.RegisterReq) model.RegisterResp {
	t.Helper()
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	s.handleRegister(w, httptest.NewRequest("POST", "/api/register", bytes.NewReader(body)), body)
	var resp model.RegisterResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func callSync(t *testing.T, s *server, req model.SyncReq) model.SyncResp {
	t.Helper()
	body, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	s.handleSync(w, httptest.NewRequest("POST", "/api/sync", bytes.NewReader(body)), body)
	var resp model.SyncResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func newSegmentFixture(t *testing.T) (*server, *segmentState) {
	t.Helper()
	s := newTestServer()
	s.mu.Lock()
	seg, err := s.createSegmentLocked("team-a")
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return s, seg
}

// 按名称加入的客户端必须落到该网段，且拿到该网段的 CIDR。
func TestRegisterBySegmentName(t *testing.T) {
	s, seg := newSegmentFixture(t)
	resp := callRegister(t, s, model.RegisterReq{ID: "aaaaaaaaaaaaaaaa", Name: "A", PubKey: "key-a",
		SegmentName: "TEAM-A"})
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	if !strings.HasPrefix(resp.IP, "10.0.") || resp.CIDR != seg.CIDR {
		t.Fatalf("按名称加入失败: ip=%s cidr=%s want=%s", resp.IP, resp.CIDR, seg.CIDR)
	}
	bad := callRegister(t, s, model.RegisterReq{ID: "bbbbbbbbbbbbbbbb", Name: "B", PubKey: "key-b",
		SegmentName: "not-exist"})
	if !strings.Contains(bad.Error, "网段名称不存在") {
		t.Fatalf("未知网段名应被拒绝: %s", bad.Error)
	}
}

// 不同网段的节点互不可见；同网段节点正常出现在对端列表。
func TestSegmentIsolation(t *testing.T) {
	s, seg := newSegmentFixture(t)
	a := callRegister(t, s, model.RegisterReq{ID: "aaaaaaaaaaaaaaaa", Name: "A", PubKey: "key-a"})
	b := callRegister(t, s, model.RegisterReq{ID: "bbbbbbbbbbbbbbbb", Name: "B", PubKey: "key-b",
		SegmentName: seg.Name})
	if a.Error != "" || b.Error != "" {
		t.Fatalf("register: %s / %s", a.Error, b.Error)
	}
	sa := callSync(t, s, model.SyncReq{ID: "aaaaaaaaaaaaaaaa", Token: a.Token, Name: "A", PubKey: "key-a"})
	if len(sa.Peers) != 0 {
		t.Fatalf("跨网段对端不应出现: %#v", sa.Peers)
	}
	c := callRegister(t, s, model.RegisterReq{ID: "cccccccccccccccc", Name: "C", PubKey: "key-c"})
	sc := callSync(t, s, model.SyncReq{ID: "cccccccccccccccc", Token: c.Token, Name: "C", PubKey: "key-c"})
	if len(sc.Peers) != 1 || sc.Peers[0].ID != "aaaaaaaaaaaaaaaa" {
		t.Fatalf("同网段对端应可见: %#v", sc.Peers)
	}
}

// 批量迁移保留 IP 后两段。
func TestMoveSegmentKeepsIPSuffix(t *testing.T) {
	s, seg := newSegmentFixture(t)
	s.mu.Lock()
	ip, err := s.allocIPInSegmentLocked("aaaaaaaaaaaaaaaa", "A", s.st.DefaultSegment)
	if err == nil {
		s.st.Nodes["aaaaaaaaaaaaaaaa"] = &nodeState{ID: "aaaaaaaaaaaaaaaa", Name: "A", IP: ip,
			SegmentID: s.st.DefaultSegment, LastSeen: 1}
	}
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.adminMoveSegment([]string{"aaaaaaaaaaaaaaaa"}, seg.ID)
	if err != nil || n != 1 {
		t.Fatalf("move: n=%d err=%v", n, err)
	}
	s.mu.Lock()
	got := s.st.Nodes["aaaaaaaaaaaaaaaa"].IP
	lease := s.st.Leases["aaaaaaaaaaaaaaaa"]
	s.mu.Unlock()
	oldParts, newParts := strings.Split(ip, "."), strings.Split(got, ".")
	if !strings.HasPrefix(got, "10.0.") || oldParts[2] != newParts[2] || oldParts[3] != newParts[3] {
		t.Fatalf("IP 后缀未保留: %s -> %s", ip, got)
	}
	if lease == nil || lease.SegmentID != seg.ID || lease.IP != got {
		t.Fatalf("租约未同步迁移: %#v", lease)
	}
}

// 管理端可指定中间段号，重复或越界应被拒绝。
func TestCreateSegmentWithChosenMid(t *testing.T) {
	s := newTestServer()
	s.mu.Lock()
	err := s.applyActionLocked("createsegment", "", `{"name":"office-sh","mid":77}`)
	seg := s.st.Segments["77"]
	_, dupMid := s.createSegmentLockedAt("other", 77)
	_, dupName := s.createSegmentLockedAt("office-sh", 78)
	_, outOfRange := s.createSegmentLockedAt("other", 255)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if seg == nil || seg.CIDR != "10.77.0.0/16" || seg.Name != "office-sh" {
		t.Fatalf("指定段号创建失败: %#v", seg)
	}
	if dupMid == nil || dupName == nil || outOfRange == nil {
		t.Fatalf("重复/越界段号未拒绝: mid=%v name=%v range=%v", dupMid, dupName, outOfRange)
	}
}

// 被管理员删除的客户端不能再用同一 ID 申请网段。
func TestDeletedClientCannotRejoin(t *testing.T) {
	s := newTestServer()
	first := callRegister(t, s, model.RegisterReq{ID: "aaaaaaaaaaaaaaaa", Name: "A", PubKey: "key-a"})
	if first.Error != "" {
		t.Fatal(first.Error)
	}
	s.mu.Lock()
	err := s.applyActionLocked("delete", "aaaaaaaaaaaaaaaa", "")
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	again := callRegister(t, s, model.RegisterReq{ID: "aaaaaaaaaaaaaaaa", Name: "A", PubKey: "key-a"})
	if !strings.Contains(again.Error, "LYNET_DELETED") {
		t.Fatalf("删除后仍可重新注册: %s", again.Error)
	}
	syncResp := callSync(t, s, model.SyncReq{ID: "aaaaaaaaaaaaaaaa", Token: first.Token, Name: "A"})
	if !strings.Contains(syncResp.Error, "LYNET_DELETED") {
		t.Fatalf("删除后心跳未被拒绝: %s", syncResp.Error)
	}
	s.mu.Lock()
	err = s.applyActionLocked("deletedenied", "", `["aaaaaaaaaaaaaaaa"]`)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	again = callRegister(t, s, model.RegisterReq{ID: "aaaaaaaaaaaaaaaa", Name: "A", PubKey: "key-a"})
	if again.Error != "" {
		t.Fatalf("删除记录后仍无法重新加入: %s", again.Error)
	}
}
