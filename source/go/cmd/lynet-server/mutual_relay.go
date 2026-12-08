package main

import (
	"time"

	"lynet/internal/proto"
)

// relayPolicyLocked 返回服务端视角下某个目标节点的中继策略标签，
// 用于客户端 peers 表与移动端节点列表展示。调用方必须持有 s.mu。
func (s *server) relayPolicyLocked(targetID string, auto map[string]string) string {
	switch s.st.Relays[targetID] {
	case proto.DirectRelayIDHex:
		return "直连（拒绝中继）"
	case proto.ServerRelayIDHex:
		return "服务器中继"
	}
	if r := s.st.Relays[targetID]; r != "" {
		return "指定的中继设备"
	}
	if auto[targetID] != "" {
		return "相互中继"
	}
	return "跟随默认"
}

// effectiveMutualRelay reports whether a node participates in mutual relay,
// combining the global switch with the per-node tri-state:
//   - MutualRelayOff  → false (explicit per-device opt-out wins over global ON)
//   - MutualRelay     → true  (explicit per-device opt-in wins over global OFF)
//   - neither set     → follow the global switch
//
// This is what makes the global switch light up every device capsule by
// default: with global ON an unset node is effectively ON.
func effectiveMutualRelay(global bool, n *nodeState) bool {
	if n == nil {
		return global
	}
	if n.MutualRelayOff {
		return false
	}
	if n.MutualRelay {
		return true
	}
	return global
}

// linkRttMs returns the measured RTT (milliseconds) between two nodes. Either
// direction's report is usable: a PONG proves a two-way direct path, so one
// side's measurement is enough to know the pair can relay through each other.
// The smaller recent value wins; 0 means "no proven direct path".
func linkRttMs(aID, bID string, a, b *nodeState) int64 {
	best := int64(0)
	if a != nil {
		if v := a.Rtts[bID]; v > 0 && (best == 0 || v < best) {
			best = v
		}
	}
	if b != nil {
		if v := b.Rtts[aID]; v > 0 && (best == 0 || v < best) {
			best = v
		}
	}
	return best
}

// computeMutualRelaysLocked returns target->relay entries for latency-aware
// mutual relay, delivered via SyncResp.AutoRelays.
//
// Semantics:
//   - Global switch (state.MutualRelay) enables it for every node by default;
//     a per-device opt-out (nodeState.MutualRelayOff) excludes a single node,
//     and a per-device opt-in (nodeState.MutualRelay) includes one even when the
//     global switch is off. See effectiveMutualRelay for the tri-state rules.
//   - For each eligible target B, pick the third party R with the smallest
//     measured RTT to B that is online, in the same segment, not banned and has
//     not opted out with NoRelay. A proven direct RTT means R can reach B, so
//     relaying A -> R -> B is viable.
//   - Nodes with an explicit manual relay are skipped so manual choice always
//     wins. A node that opted out of being a relay (NoRelay) is never chosen as
//     R, but can still be a target that others relay to.
//
// Callers must hold s.mu.
func (s *server) computeMutualRelaysLocked() map[string]string {
	out := map[string]string{}
	now := time.Now().Unix()
	for targetID, target := range s.st.Nodes {
		if target == nil || target.Banned || !nodeOnline(target, now) {
			continue
		}
		// Explicit manual relay wins: don't compute a competing auto route.
		if _, manual := s.st.Relays[targetID]; manual {
			continue
		}
		if !effectiveMutualRelay(s.st.MutualRelay, target) {
			continue
		}
		seg := segmentIDForNode(s, target)
		bestID, bestRtt := "", int64(0)
		for relayID, relay := range s.st.Nodes {
			if relay == nil || relayID == targetID || relay.Banned || relay.NoRelay || !nodeOnline(relay, now) {
				continue
			}
			if segmentIDForNode(s, relay) != seg {
				continue
			}
			rtt := linkRttMs(targetID, relayID, target, relay)
			if rtt <= 0 {
				continue
			}
			if bestID == "" || rtt < bestRtt {
				bestID, bestRtt = relayID, rtt
			}
		}
		if bestID != "" {
			out[targetID] = bestID
		}
	}
	return out
}
