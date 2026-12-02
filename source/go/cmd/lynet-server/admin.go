package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------- 管理员账户

type adminAccount struct {
	User    string `json:"user"`
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
	Key     string `json:"session_key"`
	Created int64  `json:"created"`
}

func (s *server) adminPath() string {
	return filepath.Join(filepath.Dir(s.cfg.StatePath), "admin.json")
}

func (s *server) loadAdmin() {
	b, err := os.ReadFile(s.adminPath())
	if err != nil {
		return
	}
	var a adminAccount
	if json.Unmarshal(b, &a) == nil && a.User != "" {
		s.admin = &a
	}
}

func (s *server) saveAdmin(a *adminAccount) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	_ = os.MkdirAll(filepath.Dir(s.adminPath()), 0o755)
	return os.WriteFile(s.adminPath(), b, 0o600)
}

// pbkdf2 是 PBKDF2-HMAC-SHA256 的最小实现（避免引入第三方依赖）。
func pbkdf2(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	blocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, blocks*hashLen)
	u := make([]byte, hashLen)
	for b := 1; b <= blocks; b++ {
		prf.Reset()
		prf.Write(salt)
		prf.Write([]byte{byte(b >> 24), byte(b >> 16), byte(b >> 8), byte(b)})
		u = prf.Sum(u[:0])
		t := make([]byte, hashLen)
		copy(t, u)
		for n := 2; n <= iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for i := range t {
				t[i] ^= u[i]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func (s *server) hashPass(pass string) (saltB64, hashB64 string) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	h := pbkdf2([]byte(pass), salt, 120000, 32)
	return base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(h)
}

func (s *server) checkPass(a *adminAccount, pass string) bool {
	salt, err := base64.StdEncoding.DecodeString(a.Salt)
	if err != nil {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(a.Hash)
	if err != nil {
		return false
	}
	got := pbkdf2([]byte(pass), salt, 120000, 32)
	return subtle.ConstantTimeCompare(got, want) == 1
}

func (s *server) signSession(user string) string {
	s.mu.Lock()
	key, _ := hex.DecodeString(s.admin.Key)
	s.mu.Unlock()
	exp := time.Now().Add(24 * time.Hour).Unix()
	payload := fmt.Sprintf("%s|%d", user, exp)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return payload + "|" + hex.EncodeToString(m.Sum(nil))
}

func (s *server) checkSession(tok string) bool {
	parts := strings.Split(tok, "|")
	if len(parts) != 3 {
		return false
	}
	var exp int64
	if _, err := fmt.Sscanf(parts[1], "%d", &exp); err != nil || time.Now().Unix() > exp {
		return false
	}
	s.mu.Lock()
	key, _ := hex.DecodeString(s.admin.Key)
	user := s.admin.User
	s.mu.Unlock()
	if parts[0] != user {
		return false
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(parts[0] + "|" + parts[1]))
	want := hex.EncodeToString(m.Sum(nil))
	return hmac.Equal([]byte(want), []byte(parts[2]))
}

func (s *server) authed(r *http.Request) bool {
	c, err := r.Cookie("lynet_admin")
	if err != nil {
		return false
	}
	return s.checkSession(c.Value)
}

// ---------------------------------------------------------------- 路由

func (s *server) adminMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(adminHTML))
	})
	mux.HandleFunc("/api/admin/anonymous", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		init := s.admin != nil
		s.mu.Unlock()
		writeJSON(w, map[string]any{"initialized": init, "authed": s.authed(r)})
	})
	mux.HandleFunc("/api/admin/setup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		var req struct {
			User string `json:"user"`
			Pass string `json:"pass"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		req.User = strings.TrimSpace(req.User)
		if len(req.User) < 2 || len(req.Pass) < 6 {
			writeJSON(w, map[string]any{"error": "用户名至少 2 位，密码至少 6 位"})
			return
		}
		s.mu.Lock()
		if s.admin != nil {
			s.mu.Unlock()
			writeJSON(w, map[string]any{"error": "管理员已存在"})
			return
		}
		salt, hash := s.hashPass(req.Pass)
		k := make([]byte, 32)
		_, _ = rand.Read(k)
		a := &adminAccount{User: req.User, Salt: salt, Hash: hash, Key: hex.EncodeToString(k), Created: time.Now().Unix()}
		err := s.saveAdmin(a)
		s.admin = a
		s.mu.Unlock()
		if err != nil {
			writeJSON(w, map[string]any{"error": "保存失败: " + err.Error()})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "lynet_admin", Value: s.signSession(a.User), Path: "/", HttpOnly: true, MaxAge: 86400})
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			User string `json:"user"`
			Pass string `json:"pass"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		s.mu.Lock()
		a := s.admin
		s.mu.Unlock()
		if a == nil {
			writeJSON(w, map[string]any{"error": "尚未初始化"})
			return
		}
		if req.User != a.User || !s.checkPass(a, req.Pass) {
			time.Sleep(400 * time.Millisecond)
			writeJSON(w, map[string]any{"error": "用户名或密码错误"})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "lynet_admin", Value: s.signSession(a.User), Path: "/", HttpOnly: true, MaxAge: 86400})
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/logout", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "lynet_admin", Value: "", Path: "/", MaxAge: -1})
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/nodes", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		writeJSON(w, s.adminNodes())
	})
	mux.HandleFunc("/api/admin/action", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		var req struct {
			Action string   `json:"action"`
			ID     string   `json:"id"`
			IDs    []string `json:"ids"`
			Value  string   `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		if req.Action == "releaseips" {
			n, err := s.adminReleaseLeases(req.IDs)
			if err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "released": n})
			return
		}
		if err := s.adminAction(req.Action, req.ID, req.Value); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/admin/leases", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(401)
			writeJSON(w, map[string]any{"error": "未登录"})
			return
		}
		writeJSON(w, s.adminLeases())
	})
	return mux
}

type adminNode struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	Platform  string `json:"platform"`
	Online    bool   `json:"online"`
	Banned    bool   `json:"banned"`
	Observed  string `json:"observed"`
	LastSeen  string `json:"last_seen"`
	AgeSec    int64  `json:"age_sec"`
	CreatedAt string `json:"created_at"`
}

func (s *server) adminNodes() map[string]any {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]adminNode, 0, len(s.st.Nodes))
	for id, n := range s.st.Nodes {
		an := adminNode{
			ID: id, Name: n.Name, IP: n.IP, Platform: n.Platform, Banned: n.Banned,
			Observed: n.Observed, Online: nodeOnline(n, now),
		}
		if n.LastSeen > 0 {
			an.LastSeen = time.Unix(n.LastSeen, 0).Format("2006-01-02 15:04:05")
			if age := now - n.LastSeen; age > 0 {
				an.AgeSec = age
			}
		}
		if n.CreatedAt > 0 {
			an.CreatedAt = time.Unix(n.CreatedAt, 0).Format("2006-01-02 15:04:05")
		}
		list = append(list, an)
	}
	sort.Slice(list, func(i, j int) bool {
		a, _ := netip.ParseAddr(list[i].IP)
		b, _ := netip.ParseAddr(list[j].IP)
		return a.Less(b)
	})
	return map[string]any{"ok": true, "cidr": s.cfg.CIDR, "nodes": list}
}

// adminLease 是管理端看到的租约条目。即使节点已被删除，租约仍会出现在这里。
type adminLease struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	CreatedAt string `json:"created_at"`
	HasNode   bool   `json:"has_node"` // 节点是否仍在册
	Online    bool   `json:"online"`
}

func (s *server) adminLeases() map[string]any {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]adminLease, 0, len(s.st.Leases))
	for id, lease := range s.st.Leases {
		if lease == nil {
			continue
		}
		item := adminLease{ID: id, Name: lease.Name, IP: lease.IP}
		if lease.CreatedAt > 0 {
			item.CreatedAt = time.Unix(lease.CreatedAt, 0).Format("2006-01-02 15:04:05")
		}
		if n := s.st.Nodes[id]; n != nil {
			item.HasNode = true
			item.Online = nodeOnline(n, now)
			if item.Name == "" {
				item.Name = n.Name
			}
		}
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		a, _ := netip.ParseAddr(list[i].IP)
		b, _ := netip.ParseAddr(list[j].IP)
		return a.Less(b)
	})
	return map[string]any{"ok": true, "cidr": s.cfg.CIDR, "leases": list}
}

// adminReleaseLeases 批量释放永久租约；对已删除节点的孤儿租约同样有效。
func (s *server) adminReleaseLeases(ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, fmt.Errorf("未选择任何租约")
	}
	s.mu.Lock()
	released := 0
	for _, id := range ids {
		lease := s.st.Leases[id]
		if lease == nil {
			continue
		}
		delete(s.st.Leases, id)
		released++
		s.lg.Printf("管理端：批量释放租约 %s (%s) -> %s", lease.Name, id, lease.IP)
	}
	s.mu.Unlock()
	if released > 0 {
		s.save()
	}
	return released, nil
}

func (s *server) adminAction(action, id, value string) error {
	s.mu.Lock()
	err := s.applyActionLocked(action, id, value)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.save()
	return nil
}

func (s *server) applyActionLocked(action, id, value string) error {
	ns := s.st.Nodes[id]
	switch action {
	case "rename":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		v := strings.TrimSpace(value)
		if v == "" || len(v) > 32 {
			return fmt.Errorf("名称长度需在 1-32 之间")
		}
		ns.Name = v
		ns.CustomName = true
		s.lg.Printf("管理端：%s 重命名为 %s", id, v)
	case "setip":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		ip, err := netip.ParseAddr(strings.TrimSpace(value))
		if err != nil || !ip.Is4() {
			return fmt.Errorf("IP 格式错误")
		}
		pfx, err := netip.ParsePrefix(s.cfg.CIDR)
		if err != nil || !pfx.Contains(ip) {
			return fmt.Errorf("IP 不在网段 %s 内", s.cfg.CIDR)
		}
		base := pfx.Masked().Addr()
		if ip == base || ip == base.Next() {
			return fmt.Errorf("该 IP 为保留地址")
		}
		for oid, on := range s.st.Nodes {
			if oid != id && on.IP == ip.String() {
				return fmt.Errorf("IP 已被 %s 占用", on.Name)
			}
		}
		// 永久租约也可能占用该 IP（节点离线/已删除但租约仍在）
		for oid, leased := range s.st.Leases {
			if oid != id && leased != nil && leased.IP == ip.String() {
				return fmt.Errorf("IP 已被节点 %s 的永久租约占用", oid)
			}
		}
		old := ns.IP
		ns.IP = ip.String()
		if s.st.Leases == nil {
			s.st.Leases = map[string]*leaseState{}
		}
		lease := s.st.Leases[id]
		if lease == nil {
			lease = &leaseState{CreatedAt: time.Now().Unix()}
			s.st.Leases[id] = lease
		}
		lease.IP = ip.String()
		lease.Name = ns.Name
		s.lg.Printf("管理端：%s 的 IP 由 %s 改为 %s", id, old, ns.IP)
	case "delete":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		// 永久租约：删除节点不释放 IP，同 ID 客户端重连仍取回原地址。
		// 需要彻底回收时请先用「释放IP」操作。
		delete(s.st.Nodes, id)
		s.lg.Printf("管理端：删除节点 %s (%s)，IP %s 的租约保留", ns.Name, id, ns.IP)
	case "releaseip":
		// 显式释放永久租约；节点若在线，下一次心跳会随机获得新地址。
		// 节点可能已被删除（孤儿租约），ns 为 nil 时不能取 ns.Name。
		lease := s.st.Leases[id]
		if lease == nil {
			return fmt.Errorf("该节点没有永久租约")
		}
		name := lease.Name
		if name == "" && ns != nil {
			name = ns.Name
		}
		s.releaseLease(id)
		s.lg.Printf("管理端：释放节点 %s (%s) 的永久租约 %s", name, id, lease.IP)
	case "ban":
		if ns == nil {
			return fmt.Errorf("节点不存在")
		}
		ns.Banned = value == "1"
		// 禁用时清掉在线状态，客户端下次同步即被拒绝
		if ns.Banned {
			ns.LastSeen = 0
		}
		s.lg.Printf("管理端：%s 禁用状态 = %v", ns.Name, ns.Banned)
	default:
		return fmt.Errorf("未知操作")
	}
	return nil
}

func (s *server) startAdmin() error {
	s.loadAdmin()
	addr := s.cfg.AdminListen
	if addr == "" {
		addr = fmt.Sprintf("0.0.0.0:%d", 19999)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("Web 管理端口监听失败 %s: %w", addr, err)
	}
	srv := &http.Server{Handler: s.adminMux(), ReadHeaderTimeout: 10 * time.Second}
	s.lg.Printf("Web 管理端已启动: http://%s", addr)
	go func() {
		if err := srv.Serve(ln); err != nil {
			s.lg.Printf("Web 管理端退出: %v", err)
		}
	}()
	return nil
}

const adminHTML = `<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>lynet 管理控制台</title>
<style>
*{box-sizing:border-box}
body{margin:0;font-family:-apple-system,"Segoe UI","Microsoft YaHei",sans-serif;background:#0f1420;color:#e6ebf5}
a{color:#6ea8fe}
.wrap{max-width:1280px;margin:40px auto;padding:0 20px}
.card{background:#161d2d;border:1px solid #232d42;border-radius:12px;padding:28px}
h1{font-size:20px;margin:0 0 6px}
.sub{color:#8b98ad;font-size:13px;margin-bottom:22px}
label{display:block;font-size:13px;color:#9aa8bd;margin:14px 0 6px}
input{width:100%;padding:10px 12px;border-radius:8px;border:1px solid #2a3550;background:#0f1522;color:#e6ebf5;font-size:14px;outline:none}
input:focus{border-color:#3d6ff0}
button{cursor:pointer;border:0;border-radius:8px;padding:10px 16px;font-size:14px;background:#3d6ff0;color:#fff}
button:hover{background:#2f5cd8}
button.ghost{background:#222c42;color:#c8d4e6}
button.danger{background:#a63b3b}
button.small{padding:6px 10px;font-size:12px}
.msg{margin-top:14px;font-size:13px;color:#ff8a8a;min-height:18px}
table{width:100%;min-width:1120px;border-collapse:collapse;font-size:13px}
.table-wrap{overflow-x:auto}
th,td{text-align:left;padding:10px 8px;border-bottom:1px solid #222c42;vertical-align:middle}
th{color:#8b98ad;font-weight:500;font-size:12px}
.dot{display:inline-block;width:8px;height:8px;border-radius:50%;margin-right:6px}
.on{background:#31c48d}.off{background:#5b6478}
.tag{font-size:11px;padding:2px 6px;border-radius:4px;background:#25314a;color:#9fb0c9}
.bar{display:flex;justify-content:space-between;align-items:center;margin-bottom:18px}
.row{display:flex;gap:8px;flex-wrap:wrap}
.mono{font-family:ui-monospace,Consolas,monospace;font-size:12px;color:#9fb0c9}
.hide{display:none}
input[type=checkbox]{width:auto;cursor:pointer}
.section-title{font-size:14px;color:#c8d4e6;margin:26px 0 10px;font-weight:500}
.count{color:#6ea8fe}
.bar-actions{display:flex;gap:8px;align-items:center}
</style></head>
<body>
<div class="wrap">
  <div id="setup" class="card hide">
    <h1>初始化 lynet 管理账户</h1>
    <div class="sub">首次使用，请创建管理员账户（仅本机服务器端有效）</div>
    <label>用户名</label><input id="su" autocomplete="username" placeholder="admin">
    <label>密码（至少 6 位）</label><input id="sp" type="password" autocomplete="new-password">
    <label>确认密码</label><input id="sp2" type="password" autocomplete="new-password">
    <div class="msg" id="smsg"></div>
    <button onclick="doSetup()">创建并登录</button>
  </div>

  <div id="login" class="card hide" style="max-width:420px">
    <h1>lynet 管理控制台</h1>
    <div class="sub">请登录后管理虚拟局域网节点</div>
    <label>用户名</label><input id="lu" autocomplete="username">
    <label>密码</label><input id="lp" type="password" autocomplete="current-password">
    <div class="msg" id="lmsg"></div>
    <button onclick="doLogin()">登录</button>
  </div>

  <div id="app" class="hide">
    <div class="bar">
      <div>
        <h1 style="margin:0">lynet 管理控制台</h1>
        <div class="sub" id="cidr" style="margin:4px 0 0"></div>
      </div>
      <div class="row">
        <button class="ghost" onclick="load()">刷新</button>
        <button class="ghost" onclick="doLogout()">退出</button>
      </div>
    </div>
    <div class="card table-wrap" style="padding:8px 16px">
      <div class="bar-actions" style="margin:8px 0">
        <label style="margin:0;display:inline-flex;align-items:center;gap:6px"><input type="checkbox" id="allNode" onchange="toggleAll(this.checked)"> 全选</label>
        <button class="danger small" onclick="releaseSelected()">批量释放选中 IP</button>
        <span class="sub" style="margin:0">勾选后批量释放永久租约；节点删除后的孤儿租约同样在此列示并可选中释放。</span>
      </div>
      <table>
        <thead><tr><th style="width:36px"></th><th>状态</th><th>名称</th><th>虚拟 IP</th><th>平台</th><th>公网地址</th><th>加入时间</th><th>最近在线</th><th style="width:250px">操作</th></tr></thead>
        <tbody id="tb"></tbody>
      </table>
    </div>
    <div class="sub" style="margin-top:14px">提示：IP 分配为随机且永久绑定节点（租约）。删除节点后该客户端重连仍取回原 IP；如需换 IP 请先「释放IP」，或「改IP」手动指定。彻底拒绝请先「禁用」。改 IP 会在客户端下一次心跳（约 10 秒）后生效。</div>
  </div>
</div>
<script>
var $=function(id){return document.getElementById(id)};
function api(p,body){return fetch(p,{method:body?'POST':'GET',headers:{'Content-Type':'application/json'},body:body?JSON.stringify(body):null}).then(function(r){return r.json()})}
function show(v){['setup','login','app'].forEach(function(k){$(k).classList.add('hide')});$(v).classList.remove('hide')}
function boot(){api('/api/admin/anonymous').then(function(d){
  if(!d.initialized){show('setup')}else if(d.authed){show('app');load()}else{show('login')}
})}
function doSetup(){
  var u=$('su').value.trim(),p=$('sp').value,p2=$('sp2').value;
  if(p!==p2){$('smsg').textContent='两次输入的密码不一致';return}
  api('/api/admin/setup',{user:u,pass:p}).then(function(d){
    if(d.error){$('smsg').textContent=d.error;return}
    show('app');load()
  })
}
function doLogin(){
  api('/api/admin/login',{user:$('lu').value.trim(),pass:$('lp').value}).then(function(d){
    if(d.error){$('lmsg').textContent=d.error;return}
    show('app');load()
  })
}
function doLogout(){api('/api/admin/logout',{}).then(function(){show('login')})}
function esc(s){return String(s==null?'':s).replace(/[&<>"']/g,function(c){return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]})}
function load(){
  Promise.all([api('/api/admin/nodes'),api('/api/admin/leases')]).then(function(arr){
    var d=arr[0],ld=arr[1];
    if(d.error){show('login');return}
    var leases=(ld&&ld.leases)||[];
    var byId={};d.nodes.forEach(function(n){byId[n.id]=n});
    // 以租约为基础：在册节点显示节点详情，节点已删除的孤儿租约也保留在表中。
    var rows=[];
    leases.forEach(function(l){
      var n=byId[l.id]||{};
      rows.push({
        id:l.id,name:l.name||n.name||l.id,ip:l.ip,
        hasNode:!!byId[l.id],online:n.online||false,banned:n.banned||false,
        platform:n.platform||'',observed:n.observed||'',
        createdAt:n.created_at||l.created_at||'',lastSeen:n.last_seen||'',ageSec:n.age_sec||0
      });
    });
    // 兼容极少数有节点但尚无租约的旧数据
    d.nodes.forEach(function(n){
      if(!leases.some(function(l){return l.id===n.id})){
        rows.push({id:n.id,name:n.name,ip:n.ip,hasNode:true,online:n.online,banned:n.banned,
          platform:n.platform,observed:n.observed,createdAt:n.created_at,lastSeen:n.last_seen,ageSec:n.age_sec||0})
      }
    });
    $('cidr').textContent='虚拟网段 '+d.cidr+' · 共 '+d.nodes.length+' 个节点 · '+rows.length+' 条租约';
    rows.sort(function(a,b){
      var x=a.ip.split('.').map(Number),y=b.ip.split('.').map(Number);
      for(var i=0;i<4;i++){if((x[i]||0)!==(y[i]||0))return (x[i]||0)-(y[i]||0)}
      return 0
    });
    var tb=$('tb');tb.innerHTML='';$('allNode').checked=false;
    rows.forEach(function(n){
      var tr=document.createElement('tr');
      var age=n.ageSec||0;
      var ageText=age<2?'刚刚':(age<60?age+' 秒前':(age<3600?Math.floor(age/60)+' 分钟前':Math.floor(age/3600)+' 小时前'));
      var state=!n.hasNode?'<span class="tag">节点已删除</span>':('<span class="dot '+(n.online?'on':'off')+'"></span>'+(n.online?'在线':'离线'));
      tr.innerHTML='<td><input type="checkbox" class="node-chk" value="'+esc(n.id)+'"></td>'+
        '<td>'+state+'</td>'+
        '<td>'+esc(n.name)+(n.banned?' <span class="tag">已禁用</span>':'')+'</td>'+
        '<td class="mono">'+esc(n.ip)+'</td>'+
        '<td>'+esc(n.platform||'-')+'</td>'+
        '<td class="mono">'+esc(n.observed||'-')+'</td>'+
        '<td>'+esc(n.createdAt||'-')+'</td>'+
        '<td>'+esc(n.lastSeen||'-')+(n.lastSeen?' <span class="sub">('+ageText+')</span>':'')+'</td>'+
        '<td></td>';
      var td=tr.lastElementChild;
      if(n.hasNode){
        td.appendChild(btn('重命名',function(){
          var v=prompt('新的节点名称',n.name); if(v===null)return;
          act('rename',n.id,v)
        }));
        td.appendChild(btn('改IP',function(){
          var v=prompt('新的虚拟 IP（网段 '+d.cidr+'）',n.ip); if(v===null)return;
          act('setip',n.id,v.trim())
        }));
        td.appendChild(btn(n.banned?'启用':'禁用',function(){act('ban',n.id,n.banned?'0':'1')}));
      }
      td.appendChild(btn('释放IP',function(){
        if(!confirm('确认释放 '+(n.hasNode?'节点 ':'租约 ')+n.name+' 的永久租约 '+n.ip+'？释放后 IP 回到随机地址池。'))return;
        api('/api/admin/action',{action:'releaseips',ids:[n.id]}).then(function(r){
          if(r.error){alert(r.error);return}
          load()
        })
      },'danger'));
      if(n.hasNode){
        td.appendChild(btn('删除',function(){
          if(!confirm('确认删除节点 '+n.name+'？（租约保留，可在表中释放）'))return;
          act('delete',n.id)
        },'danger'));
      }
      tb.appendChild(tr);
    });
  })
}
function toggleAll(checked){document.querySelectorAll('.node-chk').forEach(function(c){c.checked=checked})}
function releaseSelected(){
  var ids=[];document.querySelectorAll('.node-chk').forEach(function(c){if(c.checked)ids.push(c.value)})
  if(!ids.length){alert('请先勾选要释放的租约');return}
  if(!confirm('确认批量释放 '+ids.length+' 条租约？释放后 IP 将回到随机地址池。'))return
  api('/api/admin/action',{action:'releaseips',ids:ids}).then(function(d){
    if(d.error){alert(d.error);return}
    load()
  })
}
function btn(text,fn,cls){
  var b=document.createElement('button');
  b.className='small '+(cls||'ghost');b.textContent=text;b.style.marginRight='6px';
  b.onclick=fn;return b
}
function act(action,id,value){
  api('/api/admin/action',{action:action,id:id,value:value||''}).then(function(d){
    if(d.error){alert(d.error);return}
    load()
  })
}
boot()
// Auto refresh: node state turns offline within 30s after uninstall/disconnect.
var loading=false;
setInterval(function(){
  if(document.hidden||loading)return;
  if(!$('app')||$('app').classList.contains('hide'))return;
  loading=true;
  api('/api/admin/nodes').then(function(d){
    if(d&&d.error){show('login');loading=false;return}
    load();loading=false
  }).catch(function(){loading=false})
},5000)
</script>
</body></html>`
