package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"lynet/internal/model"
)

// defaultHeartbeatPort is the port used when an administrator enters only an
// IP address. It follows the server's own listen port when configured, with
// 7788 as the project default.
func (s *server) defaultHeartbeatPort() int {
	_, port, err := net.SplitHostPort(s.cfg.Listen)
	if err == nil {
		if p, e := strconv.Atoi(port); e == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return 7788
}

// normalizeHeartbeatServer accepts "host", "host:port", "http://host:port"
// and fills in the default port when it is missing.
func (s *server) normalizeHeartbeatServer(input string) (string, error) {
	v := strings.TrimSpace(input)
	v = strings.TrimSuffix(v, "/")
	if strings.Contains(v, "://") {
		i := strings.Index(v, "://")
		v = v[i+3:]
	}
	v = strings.TrimSpace(v)
	if v == "" || strings.ContainsAny(v, "/ \t\r\n") {
		return "", fmt.Errorf("心跳服务器地址非法")
	}
	host, port, err := net.SplitHostPort(v)
	if err != nil {
		// A bare host or IPv4 address has no port; append the default one.
		if strings.Count(v, ":") > 1 {
			return "", fmt.Errorf("心跳服务器地址非法: %v", err)
		}
		host, port = v, strconv.Itoa(s.defaultHeartbeatPort())
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return "", fmt.Errorf("心跳服务器地址缺少主机")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "", fmt.Errorf("端口必须在 1-65535 之间")
	}
	return net.JoinHostPort(host, strconv.Itoa(p)), nil
}

// migrationLocked returns a copy of the current migration instruction.
// Callers must hold s.mu.
func (s *server) migrationLocked() *model.MigrationInfo {
	m := s.st.Migration
	if m == nil || strings.TrimSpace(m.Server) == "" {
		return nil
	}
	cp := *m
	return &cp
}

// setMigration stores a new migration target (or clears it when server is
// empty) and increments the sequence so clients can detect the change.
func (s *server) setMigration(serverAddr string) error {
	var m *model.MigrationInfo
	if serverAddr != "" {
		norm, err := s.normalizeHeartbeatServer(serverAddr)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		var seq int64 = now
		s.mu.Lock()
		if s.st.Migration != nil {
			seq = s.st.Migration.Seq + 1
		}
		s.mu.Unlock()
		m = &model.MigrationInfo{Server: norm, Seq: seq, At: now}
	}
	s.mu.Lock()
	s.st.Migration = m
	s.mu.Unlock()
	s.save()
	return nil
}

// signReauth issues a short-lived cookie proving the administrator just
// re-entered their credentials for a sensitive setting.
func (s *server) signReauth() string {
	s.mu.Lock()
	key, _ := hex.DecodeString(s.admin.Key)
	s.mu.Unlock()
	payload := fmt.Sprintf("reauth|%d", time.Now().Add(15*time.Minute).Unix())
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	return payload + "|" + hex.EncodeToString(m.Sum(nil))
}

func (s *server) checkReauth(r *http.Request) bool {
	c, err := r.Cookie("lynet_reauth")
	if err != nil {
		return false
	}
	parts := strings.Split(c.Value, "|")
	if len(parts) != 3 || parts[0] != "reauth" {
		return false
	}
	var exp int64
	if _, err := fmt.Sscanf(parts[1], "%d", &exp); err != nil || time.Now().Unix() > exp {
		return false
	}
	s.mu.Lock()
	a := s.admin
	s.mu.Unlock()
	if a == nil {
		return false
	}
	key, _ := hex.DecodeString(a.Key)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(parts[0] + "|" + parts[1]))
	return hmac.Equal([]byte(hex.EncodeToString(m.Sum(nil))), []byte(parts[2]))
}

// registerMigrationRoutes adds the second-factor unlock and the migration
// settings API to the admin mux.
func (s *server) registerMigrationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/admin/reauth", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "未登录"})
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
		s.mu.Lock()
		a := s.admin
		s.mu.Unlock()
		if a == nil || req.User != a.User || !s.checkPass(a, req.Pass) {
			time.Sleep(400 * time.Millisecond)
			writeJSON(w, map[string]any{"error": "用户名或密码错误"})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "lynet_reauth", Value: s.signReauth(), Path: "/", HttpOnly: true, MaxAge: 900})
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/admin/migration", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) || !s.checkReauth(r) {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "需要重新验证管理员密码"})
			return
		}
		if r.Method == http.MethodPost {
			var req struct {
				Server string `json:"server"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, map[string]any{"error": "请求格式错误"})
				return
			}
			if err := s.setMigration(req.Server); err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			s.lg.Printf("管理员设置心跳服务器迁移目标: %q", strings.TrimSpace(req.Server))
		}
		s.mu.Lock()
		m := s.migrationLocked()
		s.mu.Unlock()
		serverAddr, seq, at := "", int64(0), int64(0)
		if m != nil {
			serverAddr, seq, at = m.Server, m.Seq, m.At
		}
		writeJSON(w, map[string]any{
			"server":       serverAddr,
			"seq":          seq,
			"at":           at,
			"default_port": s.defaultHeartbeatPort(),
			"ok":           true,
		})
	})
}
