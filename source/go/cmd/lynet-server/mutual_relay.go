package main

import (
	"sort"
	"time"

	"lynet/internal/proto"
)

const (
	// mutualRelaySwitchMarginMS is the minimum absolute RTT improvement (in
	// milliseconds) required to abandon the currently selected relay.
	mutualRelaySwitchMarginMS = 5
	// mutualRelaySwitchRatio is the minimum relative improvement required.
	// Both margin and ratio must be met, so a 100ms->95ms change does not
	// count as meaningful while a 20ms->10ms change does.
	mutualRelaySwitchRatio = 0.20
	// mutualRelayHoldTime is the minimum time a chosen relay is kept before a
	// better candidate can take over. Heartbeats are 10s apart; without a hold
	// time two close candidates could alternate every heartbeat.
	mutualRelayHoldTime = 30 * time.Second
	// mutualRelayMinReachability is the minimum number of verified direct
	// neighbours (including the target itself) a node must have before it can
	// act as a mutual-relay hop. A node reachable only from its target is an
	// isolated pair: every other requester would send its packets into a hop
	// it cannot reach, so the route is dead on arrival.
	mutualRelayMinReachability = 2
	// mutualRelayRttMaxAge is how old a reported RTT batch may be before it is
	// ignored for relay selection. A symmetric-NAT node can punch through once,
	// report an RTT, then silently lose the mapping; without an age bound that
	// stale record keeps luring traffic into a dead relay hop. Set a little
	// above two heartbeat intervals so normal jitter never disqualifies a
	// healthy path. A zero timestamp (old client) is treated as fresh.
	mutualRelayRttMaxAge = 25 * time.Second
)

// autoRelayPick records the relay last chosen for a target and when it was
// chosen. Stored on the server (not persisted) and protected by s.mu.
type autoRelayPick struct {
	via string
	at  time.Time
}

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

// rttBatchFresh reports whether a node's RTT matrix is recent enough to trust
// for relay routing. A zero timestamp means an older client that does not
// report measurement time; those are accepted for backward compatibility so a
// mixed-version network keeps working during a rolling upgrade.
func rttBatchFresh(n *nodeState, now time.Time) bool {
	if n == nil {
		return false
	}
	if n.RttsAt == 0 {
		return true
	}
	return now.Sub(time.Unix(0, n.RttsAt)) <= mutualRelayRttMaxAge
}

// linkRttMsVerified is the mutual-relay-grade RTT check. Unlike linkRttMs,
// which accepts a one-sided report, this requires BOTH endpoints to have
// freshly reported a direct path to each other. This matters for symmetric
// NAT: such a node can send a PING that the other side answers, so only one
// side records an RTT, but the reverse path is actually dead. Requiring both
// directions to be fresh filters out these half-open links, which must never
// be used as a relay hop. Returns 0 when the link is not verified.
func linkRttMsVerified(aID, bID string, a, b *nodeState, now time.Time) int64 {
	if a == nil || b == nil {
		return 0
	}
	if !rttBatchFresh(a, now) || !rttBatchFresh(b, now) {
		return 0
	}
	av := a.Rtts[bID]
	bv := b.Rtts[aID]
	if av <= 0 || bv <= 0 {
		return 0
	}
	// Both directions are proven, so use the smaller value as the cost estimate
	// (consistent with linkRttMs). The key guarantee here is that BOTH exist.
	if av < bv {
		return av
	}
	return bv
}

// reachablePeerCountLocked counts how many other online, same-segment, non-banned
// nodes have a proven direct path to/from relayID. A count of 1 means the relay
// is only connected to its intended target (an isolated pair) and therefore
// cannot serve arbitrary requesters that need to reach that target. Callers
// must hold s.mu.
func (s *server) reachablePeerCountLocked(relayID string, relay *nodeState, seg string, nowUnix int64) int {
	n := 0
	for peerID, peer := range s.st.Nodes {
		if peerID == relayID || peer == nil || peer.Banned || !nodeOnline(peer, nowUnix) {
			continue
		}
		if segmentIDForNode(s, peer) != seg {
			continue
		}
		// 枢纽可达性用单向 RTT 即可：能收到多个节点的包，说明它是大家都能
		// 抵达的共享中转。末跳（中转->目标）的双向严格校验在候选筛选处做。
		if linkRttMs(relayID, peerID, relay, peer) > 0 {
			n++
		}
	}
	return n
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
//   - To avoid route flapping on 10-second heartbeats, an already chosen relay
//     is kept unless a new candidate is meaningfully faster (both an absolute
//     and a relative margin) AND the hold time has elapsed. Equal RTTs are
//     broken deterministically by relay ID. Admin relay edits call
//     bumpRelayEpochLocked, which clears the history so changes apply at once.
//   - Nodes with an explicit manual relay are skipped so manual choice always
//     wins. A node that opted out of being a relay (NoRelay) is never chosen as
//     R, but can still be a target that others relay to.
//
// Callers must hold s.mu.
func (s *server) computeMutualRelaysLocked() map[string]string {
	out := map[string]string{}
	now := time.Now()
	nowUnix := now.Unix()
	if s.autoRelayPrev == nil {
		s.autoRelayPrev = map[string]autoRelayPick{}
	}
	for targetID, target := range s.st.Nodes {
		if target == nil || target.Banned || !nodeOnline(target, nowUnix) {
			delete(s.autoRelayPrev, targetID)
			continue
		}
		// Explicit manual relay wins: don't compute a competing auto route.
		if _, manual := s.st.Relays[targetID]; manual {
			delete(s.autoRelayPrev, targetID)
			continue
		}
		if !effectiveMutualRelay(s.st.MutualRelay, target) {
			delete(s.autoRelayPrev, targetID)
			continue
		}
		seg := segmentIDForNode(s, target)
		type candidate struct {
			id  string
			rtt int64
		}
		var candidates []candidate
		for relayID, relay := range s.st.Nodes {
			if relay == nil || relayID == targetID || relay.Banned || relay.NoRelay || !nodeOnline(relay, nowUnix) {
				continue
			}
			if segmentIDForNode(s, relay) != seg {
				continue
			}
			// 相互中继要求"目标 ↔ 中转"两段都 freshly 验证过直连：
			// 对称 NAT 半通路径只有单向 RTT，用 linkRttMsVerified 会被判为
			// 不可信，从根源上排除"末跳已断却仍被选中"的死路。
			rtt := linkRttMsVerified(targetID, relayID, target, relay, now)
			if rtt <= 0 {
				continue
			}
			// Reachability guard: a relay proven to reach only this target is an
			// isolated pair. Any requester other than the target itself would
			// send packets to a hop it cannot reach. Require at least one more
			// proven direct neighbour so the hop is a genuine shared hub.
			if s.reachablePeerCountLocked(relayID, relay, seg, nowUnix) < mutualRelayMinReachability {
				continue
			}
			candidates = append(candidates, candidate{id: relayID, rtt: rtt})
		}
		if len(candidates) == 0 {
			delete(s.autoRelayPrev, targetID)
			continue
		}
		// Deterministic ordering: lower RTT wins; equal RTT is broken by relay
		// ID instead of Go's randomized map iteration order.
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].rtt != candidates[j].rtt {
				return candidates[i].rtt < candidates[j].rtt
			}
			return candidates[i].id < candidates[j].id
		})
		best := candidates[0]
		pick := autoRelayPick{via: best.id, at: now}
		if prev, ok := s.autoRelayPrev[targetID]; ok && prev.via != "" {
			if prev.via == best.id {
				// Same winner: keep the original timestamp. Refreshing it would
				// restart the hold timer every heartbeat and block future switches.
				pick = prev
			} else {
				for _, c := range candidates {
					if c.id != prev.via {
						continue
					}
					improvement := c.rtt - best.rtt
					meaningful := improvement >= mutualRelaySwitchMarginMS &&
						float64(improvement) >= float64(c.rtt)*mutualRelaySwitchRatio
					if !meaningful || now.Sub(prev.at) < mutualRelayHoldTime {
						pick = prev
					}
					break
				}
			}
		}
		out[targetID] = pick.via
		s.autoRelayPrev[targetID] = pick
	}
	for id := range s.autoRelayPrev {
		if _, ok := out[id]; !ok {
			delete(s.autoRelayPrev, id)
		}
	}
	return out
}
