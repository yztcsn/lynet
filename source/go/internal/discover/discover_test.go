package discover

import "testing"

func TestNormalizeServer(t *testing.T) {
	cases := []struct{ in, want string }{
		{"203.0.113.100", "203.0.113.100:7788"},
		{"203.0.113.100:9999", "203.0.113.100:9999"},
		{"http://lynet.example.com:8080/", "lynet.example.com:8080"},
	}
	for _, c := range cases {
		got, err := NormalizeServer(c.in, DefaultPort)
		if err != nil || got != c.want {
			t.Fatalf("NormalizeServer(%q)=%q,%v want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "1.2.3.4:0", "1.2.3.4:70000", "x/y"} {
		if _, err := NormalizeServer(bad, DefaultPort); err == nil {
			t.Fatalf("NormalizeServer(%q) must fail", bad)
		}
	}
}

func TestParsePage(t *testing.T) {
	cases := []struct{ body, want string }{
		{`<html><body>心跳服务器：<code>203.0.113.100:7788</code></body></html>`, "203.0.113.100:7788"},
		{`<script>var cfg={"server":"203.0.113.100:7788"}</script>`, "203.0.113.100:7788"},
		{`<a href="https://example.invalid/discovery1">discovery</a><p>server: 110.42.45.160</p>`, "110.42.45.160:7788"},
	}
	for _, c := range cases {
		got, err := Parse(c.body)
		if err != nil || got != c.want {
			t.Fatalf("Parse()=%q,%v want %q", got, err, c.want)
		}
	}
	if _, err := Parse(`<html>nothing here</html>`); err == nil {
		t.Fatal("Parse must reject a page without a server")
	}
}
