package main

// 多网段支持：一个服务端最多 255 个 /16 网段（10.0.0.0/16 ~ 10.254.0.0/16）。
// 每个节点和租约都绑定到唯一网段；心跳只下发同网段对端，从而做到网段隔离。
// 网段名称只在管理端可见，客户端必须知道名称才能加入。

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
)

// segmentState 是一个虚拟网段的持久化定义。
type segmentState struct {
	ID        string `json:"id"`   // "0" ~ "254"，兼容旧配置时为 "base"
	Name      string `json:"name"` // 加入名称，仅管理端可见
	CIDR      string `json:"cidr"` // 10.N.0.0/16
	CreatedAt int64  `json:"created_at,omitempty"`
}

func segmentNameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func segmentCIDR(n int) string {
	return fmt.Sprintf("10.%d.0.0/16", n)
}

// ensureSegmentsLocked 把旧版 state.json 升级为多网段结构。
// 旧配置的单一 cfg.CIDR 成为默认网段；所有调用方持有 s.mu。
func (s *server) ensureSegmentsLocked() {
	if s.st == nil {
		return
	}
	if s.st.Segments == nil {
		s.st.Segments = map[string]*segmentState{}
	}
	if s.st.Denied == nil {
		s.st.Denied = map[string]int64{}
	}
	if len(s.st.Segments) == 0 {
		pfx, err := netip.ParsePrefix(s.cfg.CIDR)
		if err != nil || !pfx.Addr().Is4() {
			pfx = netip.MustParsePrefix("10.88.0.0/16")
		}
		a := pfx.Addr().As4()
		id := "base"
		if a[0] == 10 && pfx.Bits() == 16 {
			id = strconv.Itoa(int(a[1]))
		}
		s.st.Segments[id] = &segmentState{ID: id, CIDR: pfx.String(), CreatedAt: time.Now().Unix()}
		s.st.DefaultSegment = id
	}
	if s.st.Segments[s.st.DefaultSegment] == nil {
		// 优先选择与服务端配置一致的网段，否则取 ID 最小的一段。
		pfx, _ := netip.ParsePrefix(s.cfg.CIDR)
		for id, seg := range s.st.Segments {
			if seg != nil && pfx.IsValid() && seg.CIDR == pfx.String() {
				s.st.DefaultSegment = id
				return
			}
		}
		fallback := ""
		for id := range s.st.Segments {
			if fallback == "" || id < fallback {
				fallback = id
			}
		}
		s.st.DefaultSegment = fallback
	}
}

// segmentByIDLocked 返回指定网段；id 为空时返回默认网段。
func (s *server) segmentByIDLocked(id string) *segmentState {
	s.ensureSegmentsLocked()
	if id == "" {
		id = s.st.DefaultSegment
	}
	return s.st.Segments[id]
}

func (s *server) defaultSegmentLocked() *segmentState {
	s.ensureSegmentsLocked()
	return s.st.Segments[s.st.DefaultSegment]
}

func (s *server) segmentByNameLocked(name string) *segmentState {
	s.ensureSegmentsLocked()
	key := segmentNameKey(name)
	if key == "" {
		return nil
	}
	var match *segmentState
	for _, seg := range s.st.Segments {
		if seg != nil && segmentNameKey(seg.Name) == key {
			// 精确匹配优先，名称唯一性由创建/重命名保证。
			if seg.Name == strings.TrimSpace(name) {
				return seg
			}
			match = seg
		}
	}
	return match
}

// segmentForNodeLocked 返回节点所属网段；旧节点没有 SegmentID 时视为默认网段。
func (s *server) segmentForNodeLocked(n *nodeState) *segmentState {
	if n == nil {
		return s.defaultSegmentLocked()
	}
	if seg := s.segmentByIDLocked(n.SegmentID); seg != nil {
		return seg
	}
	return s.defaultSegmentLocked()
}

func segmentIDForNode(s *server, n *nodeState) string {
	if seg := s.segmentForNodeLocked(n); seg != nil {
		return seg.ID
	}
	return ""
}

// inSegmentLocked 判断 IP 是否落在指定网段内。
func (s *server) inSegmentLocked(segID, ipStr string) bool {
	seg := s.segmentByIDLocked(segID)
	if seg == nil {
		return false
	}
	pfx, err := netip.ParsePrefix(seg.CIDR)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(ipStr)
	return err == nil && pfx.Contains(ip)
}

// createSegmentLocked 自动挑选一个空闲的 10.N.0.0/16 网段，并绑定加入名称。
func (s *server) createSegmentLocked(name string) (*segmentState, error) {
	return s.createSegmentLockedAt(name, -1)
}

// createSegmentLockedAt 创建网段；mid < 0 表示自动挑选空闲段号，否则使用指定的 0-254。
func (s *server) createSegmentLockedAt(name string, mid int) (*segmentState, error) {
	s.ensureSegmentsLocked()
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 64 {
		return nil, errors.New("网段名称长度需在 1-64 之间")
	}
	if s.segmentByNameLocked(name) != nil {
		return nil, errors.New("网段名称已存在")
	}
	if mid >= 0 && (mid > 254 || s.st.Segments[strconv.Itoa(mid)] != nil) {
		return nil, errors.New("该网段号已存在或超出 0-254 范围")
	}
	used := map[string]bool{}
	for _, seg := range s.st.Segments {
		if seg != nil {
			used[seg.CIDR] = true
		}
	}
	if mid >= 0 {
		cidr := segmentCIDR(mid)
		if used[cidr] {
			return nil, errors.New("该网段号已被使用")
		}
		id := strconv.Itoa(mid)
		seg := &segmentState{ID: id, Name: name, CIDR: cidr, CreatedAt: time.Now().Unix()}
		s.st.Segments[id] = seg
		s.lg.Printf("管理端：创建网段 %s（名称 %s）", cidr, name)
		return seg, nil
	}
	for n := 0; n <= 254; n++ {
		id := strconv.Itoa(n)
		if s.st.Segments[id] != nil {
			continue
		}
		cidr := segmentCIDR(n)
		if used[cidr] {
			continue
		}
		seg := &segmentState{ID: id, Name: name, CIDR: cidr, CreatedAt: time.Now().Unix()}
		s.st.Segments[id] = seg
		s.lg.Printf("管理端：创建网段 %s（名称 %s）", cidr, name)
		return seg, nil
	}
	return nil, errors.New("255 个网段已全部创建，无法再新建")
}

func (s *server) renameSegmentLocked(id, name string) error {
	s.ensureSegmentsLocked()
	seg := s.st.Segments[id]
	if seg == nil {
		return errors.New("网段不存在")
	}
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 64 {
		return errors.New("网段名称长度需在 1-64 之间")
	}
	if other := s.segmentByNameLocked(name); other != nil && other.ID != id {
		return errors.New("网段名称已存在")
	}
	seg.Name = name
	s.lg.Printf("管理端：网段 %s 的加入名称改为 %s", seg.CIDR, name)
	return nil
}

func (s *server) setDefaultSegmentLocked(id string) error {
	s.ensureSegmentsLocked()
	seg := s.st.Segments[id]
	if seg == nil {
		return errors.New("网段不存在")
	}
	s.st.DefaultSegment = id
	s.lg.Printf("管理端：新装客户端默认网段改为 %s", seg.CIDR)
	return nil
}

func (s *server) deleteSegmentLocked(id string) error {
	s.ensureSegmentsLocked()
	seg := s.st.Segments[id]
	if seg == nil {
		return errors.New("网段不存在")
	}
	if id == s.st.DefaultSegment {
		return errors.New("默认网段不能删除，请先切换默认网段")
	}
	for _, n := range s.st.Nodes {
		if segmentIDForNode(s, n) == id {
			return errors.New("网段内仍有客户端，请先迁移或删除")
		}
	}
	for _, lease := range s.st.Leases {
		if lease != nil && lease.SegmentID == id {
			return errors.New("网段内仍有租约，请先释放")
		}
	}
	delete(s.st.Segments, id)
	s.lg.Printf("管理端：删除网段 %s", seg.CIDR)
	return nil
}

// moveIPToSegment 保持 IP 后两段（主机位）不变，只替换网段第二段。
func moveIPToSegment(oldIP string, target *segmentState) (string, error) {
	ip, err := netip.ParseAddr(oldIP)
	if err != nil || !ip.Is4() {
		return "", errors.New("客户端当前 IP 非法")
	}
	pfx, err := netip.ParsePrefix(target.CIDR)
	if err != nil || !pfx.Addr().Is4() {
		return "", errors.New("目标网段非法")
	}
	old := ip.As4()
	base := pfx.Masked().Addr().As4()
	moved := netip.AddrFrom4([4]byte{base[0], base[1], old[2], old[3]})
	if !pfx.Contains(moved) || pfx.Addr() == moved {
		return "", errors.New("保持 IP 后缀后地址不在目标网段内")
	}
	last := u32ToAddr(addrToU32(pfx.Addr()) + (uint32(1) << (32 - pfx.Bits())) - 1)
	if moved == last {
		return "", errors.New("保持 IP 后缀后命中广播地址")
	}
	return moved.String(), nil
}

// adminMoveSegment 批量把客户端迁移到指定网段，保留 IP 后缀。
func (s *server) adminMoveSegment(ids []string, segID string) (int, error) {
	if len(ids) == 0 {
		return 0, errors.New("未选择任何客户端")
	}
	s.mu.Lock()
	seg := s.segmentByIDLocked(segID)
	if seg == nil {
		s.mu.Unlock()
		return 0, errors.New("目标网段不存在")
	}
	moved := 0
	for _, id := range ids {
		ns := s.st.Nodes[id]
		if ns == nil || segmentIDForNode(s, ns) == seg.ID {
			continue
		}
		newIP, err := moveIPToSegment(ns.IP, seg)
		if err != nil {
			s.mu.Unlock()
			return moved, fmt.Errorf("节点 %s：%w", ns.Name, err)
		}
		for oid, other := range s.st.Nodes {
			if oid != id && other != nil && other.IP == newIP {
				s.mu.Unlock()
				return moved, fmt.Errorf("目标地址 %s 已被 %s 占用，无法为 %s 保留 IP 后缀", newIP, other.Name, ns.Name)
			}
		}
		for oid, lease := range s.st.Leases {
			if oid != id && lease != nil && lease.IP == newIP {
				s.mu.Unlock()
				return moved, fmt.Errorf("目标地址 %s 已被节点 %s 的租约占用，无法为 %s 保留 IP 后缀", newIP, oid, ns.Name)
			}
		}
		s.lg.Printf("管理端：节点 %s (%s) 由 %s 迁移到 %s，IP %s -> %s", ns.Name, id,
			segmentIDForNode(s, ns), seg.CIDR, ns.IP, newIP)
		ns.IP = newIP
		ns.SegmentID = seg.ID
		if lease := s.st.Leases[id]; lease != nil {
			lease.IP = newIP
			lease.SegmentID = seg.ID
		}
		// 原网段的中继关系跨段无效，清掉并通知客户端刷新路由。
		s.cleanupRelaysLocked(id)
		moved++
	}
	s.mu.Unlock()
	if moved > 0 {
		s.save()
	}
	return moved, nil
}

// adminSegments 返回管理页需要的网段列表。
func (s *server) adminSegments() map[string]any {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureSegmentsLocked()
	counts := map[string]int{}
	for _, n := range s.st.Nodes {
		if n != nil && nodeOnline(n, now) {
			counts[segmentIDForNode(s, n)]++
		}
	}
	list := make([]segmentView, 0, len(s.st.Segments))
	for _, seg := range s.st.Segments {
		if seg == nil {
			continue
		}
		list = append(list, segmentView{ID: seg.ID, Name: seg.Name, CIDR: seg.CIDR,
			Default: seg.ID == s.st.DefaultSegment, Online: counts[seg.ID]})
	}
	sort.Slice(list, func(i, j int) bool {
		a, errA := strconv.Atoi(list[i].ID)
		b, errB := strconv.Atoi(list[j].ID)
		if errA == nil && errB == nil {
			return a < b
		}
		return list[i].ID < list[j].ID
	})
	type deniedView struct {
		ID string `json:"id"`
		At string `json:"at"`
	}
	denied := make([]deniedView, 0, len(s.st.Denied))
	for id, at := range s.st.Denied {
		denied = append(denied, deniedView{ID: id, At: time.Unix(at, 0).Format("2006-01-02 15:04:05")})
	}
	sort.Slice(denied, func(i, j int) bool { return denied[i].ID < denied[j].ID })
	return map[string]any{"ok": true, "segments": list, "default_segment": s.st.DefaultSegment,
		"cidr": s.cfg.CIDR, "denied": denied}
}

// segmentView 是管理页展示用的网段摘要。
type segmentView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	CIDR    string `json:"cidr"`
	Default bool   `json:"default"`
	Online  int    `json:"online"`
}
