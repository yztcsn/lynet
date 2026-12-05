package app

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"lynet/internal/cfg"
)

func TestLoadLinkStoreCreatesDefaultLink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	base := &cfg.Config{Server: "1.2.3.4:7788", Secret: "s", Name: "host", Iface: "lynet", Listen: 7789}
	st, err := loadLinkStore(path, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Links) != 1 || st.Links[0].ID != "default" || st.Links[0].Listen != 7789 {
		t.Fatalf("unexpected default link: %#v", st.Links)
	}
	// 第二次加载不能重复创建默认链路。
	st2, err := loadLinkStore(path, base)
	if err != nil || len(st2.Links) != 1 {
		t.Fatalf("reload: %#v %v", st2, err)
	}
}

func TestDerivedIdentity(t *testing.T) {
	m := &Manager{ident: &cfg.Identity{ID: "0123456789abcdef", PrivKey: "priv", PubKey: "pub"}}
	a := m.derivedIdentity("server-a|team-a")
	b := m.derivedIdentity("server-a|team-a")
	c := m.derivedIdentity("server-a|team-b")
	if a.ID != b.ID {
		t.Fatalf("同一链路身份不稳定: %s != %s", a.ID, b.ID)
	}
	if a.ID == c.ID {
		t.Fatal("不同网段使用了相同节点 ID")
	}
	if len(a.ID) != 16 || a.PrivKey != "priv" || a.PubKey != "pub" {
		t.Fatalf("派生身份非法: %#v", a)
	}
}

func TestSanitizeID(t *testing.T) {
	if got := sanitizeID("ab:/cd_12"); got != "ab__cd_12" {
		t.Fatalf("unexpected sanitized id: %s", got)
	}
}

func TestFindJoinTargetAcrossServers(t *testing.T) {
	m := &Manager{}
	links := []Link{
		{Server: "1.1.1.1:7788", Secret: "s1"},
		{Server: "1.1.1.1:7788", Secret: "s1"},
		{Server: "2.2.2.2:7788", Secret: "s2"},
	}
	calls := 0
	target, err := m.findJoinTarget(links, "office", func(server, secret, name string) (string, error) {
		calls++
		if server == "1.1.1.1:7788" {
			return "", errors.New("网段名称不存在")
		}
		if server != "2.2.2.2:7788" || secret != "s2" || name != "office" {
			t.Fatalf("unexpected resolve args: %s %s %s", server, secret, name)
		}
		return "10.77.0.0/16", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if target.Server != "2.2.2.2:7788" || target.Secret != "s2" || target.CIDR != "10.77.0.0/16" {
		t.Fatalf("wrong target: %#v", target)
	}
	if calls != 2 {
		t.Fatalf("同一服务器应只查询一次，实际 %d 次", calls)
	}

	_, err = m.findJoinTarget(links, "missing", func(server, secret, name string) (string, error) {
		return "", errors.New("网段名称不存在")
	})
	if err == nil || !strings.Contains(err.Error(), "所有心跳服务器") {
		t.Fatalf("找不到网段时应汇总错误: %v", err)
	}
}
