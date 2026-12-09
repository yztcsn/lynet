package node

import (
	"encoding/hex"
	"os"

	"lynet/internal/model"
)

// applyPurge 处理服务端下发的"清除幽灵节点"指令。
// 管理员在同公网出口/同名下发现旧的离线身份并删除后，会把被删 ID 列表随
// 心跳下发给所有客户端。这里按 Seq 去重，只清理一次：删除直连路径记忆
// （内存 + direct_paths.json）、内存中的旧 peer 与反向中继学习路由。
// peers 会在紧随其后的 applySync 中用服务端最新名单全量重建，因此这里删除
// 的旧 peer 不会被重新加回来——这正是清除幽灵的目的。
func (n *Node) applyPurge(p *model.PurgeInfo) {
	if p == nil || p.Seq <= 0 {
		return
	}
	if p.Seq <= n.purgeSeq.Load() {
		return
	}
	n.purgeSeq.Store(p.Seq)
	if len(p.IDs) == 0 {
		return
	}
	// 解析出合法的 8 字节 ID。
	ids := make([][8]byte, 0, len(p.IDs))
	keys := make([]string, 0, len(p.IDs))
	for _, s := range p.IDs {
		raw, err := hex.DecodeString(s)
		if err != nil || len(raw) != 8 {
			continue
		}
		var id [8]byte
		copy(id[:], raw)
		ids = append(ids, id)
		keys = append(keys, s)
	}
	if len(ids) == 0 {
		return
	}

	// 内存 peer + 反向中继路由：旧身份不应再出现在状态表或被当作中继下一跳。
	n.mu.Lock()
	for _, id := range ids {
		if id == n.ID {
			continue
		}
		delete(n.peers, id)
		if n.ipIndex != nil {
			// ipIndex 的值随 peer 一起失效；applySync 会按新名单重建。
			// 这里清理指向被删 peer 的索引项。
			for ip, p := range n.ipIndex {
				if p != nil && p.ID == id {
					delete(n.ipIndex, ip)
				}
			}
		}
	}
	n.mu.Unlock()

	n.relayViaMu.Lock()
	for origin, route := range n.relayVia {
		if containsID(ids, origin) || containsID(ids, route.via) {
			delete(n.relayVia, origin)
		}
	}
	n.relayViaMu.Unlock()

	// 直连路径记忆：内存清除后立即落盘，避免 30 秒后 periodic loop 把旧
	// 路径重新写回（memDirty 需要在删除后置 true）。
	n.memMu.Lock()
	for _, k := range keys {
		delete(n.memPaths, k)
	}
	n.memDirty = true
	n.memMu.Unlock()
	n.saveDirectPaths()

	n.log.Printf("已按服务端指令清除 %d 个幽灵节点的本地缓存", len(ids))
	// 若直连路径记忆功能关闭，direct_paths.json 可能仍残留旧文件，直接删除。
	if n.Cfg == nil || !n.Cfg.MemorizedPaths {
		_ = os.Remove(n.directPathsPath())
	}
}

func containsID(ids [][8]byte, target [8]byte) bool {
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}
