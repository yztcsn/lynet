package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"lynet/internal/model"
)

func testPullServer() *server {
	return &server{
		cfg:        Config{Secret: "test"},
		st:         &state{Nodes: map[string]*nodeState{}, Leases: map[string]*leaseState{}, Relays: map[string]string{}},
		relayQueue: map[string][]queuedRelay{},
	}
}

func pull(s *server, id, token string, seq uint64) model.RelayPullResp {
	body, _ := json.Marshal(model.RelayPullReq{ID: id, Token: token, Seq: seq})
	w := httptest.NewRecorder()
	s.handleRelayPull(w, httptest.NewRequest("POST", "/api/relay/pull", bytes.NewReader(body)), body)
	var resp model.RelayPullResp
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return resp
}

// 回源拉取：入队后按序号取回；取过的旧帧不再重复下发。
func TestRelayPullReturnsNewFrames(t *testing.T) {
	s := testPullServer()
	id := "0011223344556677"
	s.st.Nodes[id] = &nodeState{ID: id, Token: "tok", LastSeen: time.Now().Unix()}

	s.enqueueRelay(id, []byte("LYF-A"))
	s.enqueueRelay(id, []byte("LYF-B"))

	resp := pull(s, id, "tok", 0)
	if len(resp.Frames) != 2 {
		t.Fatalf("应从 seq0 取回 2 帧, got %d (%v)", len(resp.Frames), resp)
	}
	if resp.Frames[0].Seq >= resp.Frames[1].Seq {
		t.Fatalf("帧应按序号升序, got %v", resp.Frames)
	}
	if string(resp.Frames[0].Data) != "LYF-A" || string(resp.Frames[1].Data) != "LYF-B" {
		t.Fatalf("帧内容错乱: %v", resp.Frames)
	}
	last := resp.Frames[1].Seq

	// 客户端带已处理序号再拉：不应拿到旧帧。
	resp2 := pull(s, id, "tok", last)
	if len(resp2.Frames) != 0 {
		t.Fatalf("不应重复下发已处理帧, got %v", resp2.Frames)
	}
	// 新入队一帧：应能取回。
	s.enqueueRelay(id, []byte("LYF-C"))
	resp3 := pull(s, id, "tok", last)
	if len(resp3.Frames) != 1 || string(resp3.Frames[0].Data) != "LYF-C" {
		t.Fatalf("应取回新帧 LYF-C, got %v", resp3.Frames)
	}
}

// 鉴权：令牌错误不得取回任何帧。
func TestRelayPullRejectsWrongToken(t *testing.T) {
	s := testPullServer()
	id := "0011223344556677"
	s.st.Nodes[id] = &nodeState{ID: id, Token: "right", LastSeen: time.Now().Unix()}
	s.enqueueRelay(id, []byte("SECRET"))

	resp := pull(s, id, "wrong", 0)
	if resp.Error == "" || len(resp.Frames) != 0 {
		t.Fatalf("错误令牌应被拒绝, got %v", resp)
	}
}

// 过期帧不得下发：模拟对称 NAT 恢复后客户端重新拉取。
func TestRelayPullDropsExpired(t *testing.T) {
	s := testPullServer()
	id := "0011223344556677"
	s.st.Nodes[id] = &nodeState{ID: id, Token: "tok", LastSeen: time.Now().Unix()}
	s.enqueueRelay(id, []byte("STALE"))
	// 手动把帧时间改旧。
	s.mu.Lock()
	for i := range s.relayQueue[id] {
		s.relayQueue[id][i].at = time.Now().Add(-relayQueueTTL - time.Second)
	}
	s.mu.Unlock()

	resp := pull(s, id, "tok", 0)
	if len(resp.Frames) != 0 {
		t.Fatalf("过期帧不应下发, got %v", resp.Frames)
	}
}

// enqueueRelay 是 enqueueRelayLocked 的测试别名（后者语义上已自带加锁）。
func (s *server) enqueueRelay(id string, down []byte) { s.enqueueRelayLocked(id, down) }
