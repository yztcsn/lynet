package main

import (
	"strconv"
	"testing"
)

// TestExpandPunchEndpoints 验证 hint 候选按“精确端口 -> +1 -> -1 ...”顺序展开，
// 且 IPv6 地址格式、去重和非法地址保底都正确。
func TestExpandPunchEndpoints(t *testing.T) {
	eps := expandPunchEndpoints([]string{"1.2.3.4:7789"})
	if want := 1 + 2*punchPortSpan; len(eps) != want {
		t.Fatalf("len=%d, want %d", len(eps), want)
	}
	wantHead := []string{
		"1.2.3.4:7789", "1.2.3.4:7790", "1.2.3.4:7788",
		"1.2.3.4:7791", "1.2.3.4:7787",
	}
	for i, w := range wantHead {
		if eps[i] != w {
			t.Fatalf("eps[%d]=%s, want %s", i, eps[i], w)
		}
	}
	pos := 2*punchPortSpan - 1
	wantTail := []string{
		"1.2.3.4:" + strconv.Itoa(7789+punchPortSpan),
		"1.2.3.4:" + strconv.Itoa(7789-punchPortSpan),
	}
	if eps[pos] != wantTail[0] || eps[pos+1] != wantTail[1] {
		t.Fatalf("tail=%v / %v, want %v", eps[pos], eps[pos+1], wantTail)
	}

	v6 := expandPunchEndpoints([]string{"[240e:3a2::1]:7789"})
	if v6[0] != "[240e:3a2::1]:7789" || v6[1] != "[240e:3a2::1]:7790" {
		t.Fatalf("IPv6 expand wrong: %v", v6[:2])
	}

	// 两个相邻观测端口的预测区间会重叠，必须去重。
	both := expandPunchEndpoints([]string{"1.2.3.4:7789", "1.2.3.4:7790"})
	if want := 2 * (punchPortSpan + 1); len(both) != want {
		t.Fatalf("dedup len=%d, want %d", len(both), want)
	}

	bad := expandPunchEndpoints([]string{"not-an-endpoint"})
	if len(bad) != 1 || bad[0] != "not-an-endpoint" {
		t.Fatalf("invalid endpoint preserved wrong: %v", bad)
	}
}
