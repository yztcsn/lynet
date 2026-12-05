package app

import (
	"path/filepath"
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
