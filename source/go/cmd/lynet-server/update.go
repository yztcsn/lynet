package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"lynet/internal/model"
)

// 客户端安装包存放在 state.json 同级的 updates/ 目录，文件名固定，便于
// 管理页覆盖上传和客户端按平台下载。
const (
	updateDirName   = "updates"
	updateWinName   = "lynet-client-windows-amd64.exe"
	updateLinuxName = "lynet-client-linux-amd64"
	maxUploadSize   = 128 << 20 // 128 MiB，足够容纳任何客户端二进制
)

// updateFile 是服务端保存的单个平台安装包信息。
type updateFile struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Uploaded int64  `json:"uploaded"`
}

// updateState 持久化在 state.json 的 update 字段。
type updateState struct {
	Seq     int64                  `json:"seq"`
	Version string                 `json:"version,omitempty"`
	At      int64                  `json:"at,omitempty"`
	Active  bool                   `json:"active,omitempty"`
	Targets []string               `json:"targets,omitempty"` // 被选中接收更新的节点 ID；空表示没有任何目标
	Files   map[string]*updateFile `json:"files,omitempty"`
}

func (s *server) updateDir() string {
	return filepath.Join(filepath.Dir(s.cfg.StatePath), updateDirName)
}

func (s *server) updatePathLocked(platform string) string {
	name := updateWinName
	if platform == "linux" {
		name = updateLinuxName
	}
	return filepath.Join(s.updateDir(), name)
}

// updateForClient 返回下发给指定节点的更新指令。
// 只有被管理员选中的节点才会收到指令；未激活、无目标或没有对应平台包时返回 nil。
// 调用方需持有 s.mu。
func (s *server) updateForClient(id string) *model.UpdateInfo {
	u := s.st.Update
	if u == nil || !u.Active || u.Seq <= 0 || id == "" {
		return nil
	}
	selected := false
	for _, target := range u.Targets {
		if target == id {
			selected = true
			break
		}
	}
	if !selected {
		return nil
	}
	out := &model.UpdateInfo{Seq: u.Seq, Version: u.Version, At: u.At, Platforms: map[string]model.UpdateFile{}}
	for platform, f := range u.Files {
		if f == nil || f.SHA256 == "" || f.Size <= 0 {
			continue
		}
		out.Platforms[platform] = model.UpdateFile{
			URL:    "/api/update/download?platform=" + platform,
			SHA256: f.SHA256,
			Size:   f.Size,
		}
	}
	if len(out.Platforms) == 0 {
		return nil
	}
	return out
}

// updateStatus 供管理页展示当前上传状态。
func (s *server) updateStatus() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.st.Update
	out := map[string]any{"seq": int64(0), "version": "", "at": int64(0), "active": false, "targets": []string{}, "files": map[string]any{}}
	if u == nil {
		return out
	}
	out["seq"], out["version"], out["at"], out["active"] = u.Seq, u.Version, u.At, u.Active
	if u.Targets != nil {
		out["targets"] = u.Targets
	}
	files := map[string]any{}
	for platform, f := range u.Files {
		if f == nil {
			continue
		}
		files[platform] = map[string]any{
			"name": f.Name, "sha256": f.SHA256, "size": f.Size, "uploaded": f.Uploaded,
		}
	}
	out["files"] = files
	return out
}

// registerUpdateRoutes 注册管理端上传/下发接口，以及供客户端下载的接口。
// 管理端复用 migration 的 15 分钟二次验证 cookie；下载接口用网络密钥鉴权。
func (s *server) registerAdminUpdateRoutes(admin *http.ServeMux) {
	admin.HandleFunc("/api/admin/update", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) || !s.checkReauth(r) {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "需要重新验证管理员密码"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, s.updateStatus())
		case http.MethodPost:
			// multipart 上传：platform=windows|linux，file=二进制
			if err := r.ParseMultipartForm(maxUploadSize); err != nil {
				writeJSON(w, map[string]any{"error": "读取上传数据失败: " + err.Error()})
				return
			}
			platform := strings.TrimSpace(r.FormValue("platform"))
			if platform != "windows" && platform != "linux" {
				writeJSON(w, map[string]any{"error": "平台只能是 windows 或 linux"})
				return
			}
			file, header, err := r.FormFile("file")
			if err != nil {
				writeJSON(w, map[string]any{"error": "缺少文件: " + err.Error()})
				return
			}
			defer file.Close()
			if header.Size <= 0 || header.Size > maxUploadSize {
				writeJSON(w, map[string]any{"error": "文件大小超出限制"})
				return
			}
			tmp, err := os.CreateTemp(s.updateDir(), ".upload-*")
			if err != nil {
				_ = os.MkdirAll(s.updateDir(), 0o755)
				tmp, err = os.CreateTemp(s.updateDir(), ".upload-*")
				if err != nil {
					writeJSON(w, map[string]any{"error": "创建临时文件失败: " + err.Error()})
					return
				}
			}
			tmpName := tmp.Name()
			defer os.Remove(tmpName)
			h := sha256.New()
			n, err := io.CopyN(io.MultiWriter(tmp, h), file, header.Size+1)
			_ = tmp.Close()
			if err != nil && err != io.EOF {
				writeJSON(w, map[string]any{"error": "写入文件失败: " + err.Error()})
				return
			}
			if n <= 0 || n > maxUploadSize {
				writeJSON(w, map[string]any{"error": "文件内容为空或过大"})
				return
			}
			// 校验是 ELF / PE 头，避免误传其它文件导致全网客户端变砖
			buf := make([]byte, 2)
			f, _ := os.Open(tmpName)
			_, _ = io.ReadFull(f, buf)
			_ = f.Close()
			valid := (platform == "linux" && buf[0] == 0x7f && buf[1] == 'E') ||
				(platform == "windows" && buf[0] == 'M' && buf[1] == 'Z')
			if !valid {
				writeJSON(w, map[string]any{"error": "文件不是对应平台的可执行程序（Linux 需 ELF，Windows 需 PE）"})
				return
			}
			s.mu.Lock()
			if s.st.Update == nil {
				s.st.Update = &updateState{}
			}
			if s.st.Update.Files == nil {
				s.st.Update.Files = map[string]*updateFile{}
			}
			final := s.updatePathLocked(platform)
			_ = os.Rename(tmpName, final)
			s.st.Update.Files[platform] = &updateFile{
				Name: header.Filename, Path: filepath.Base(final),
				SHA256: hex.EncodeToString(h.Sum(nil)), Size: n, Uploaded: time.Now().Unix(),
			}
			s.mu.Unlock()
			s.save()
			s.lg.Printf("管理员上传 %s 客户端安装包 (%d 字节)", platform, n)
			writeJSON(w, s.updateStatus())
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	admin.HandleFunc("/api/admin/update/send", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) || !s.checkReauth(r) {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "需要重新验证管理员密码"})
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Version string   `json:"version"`
			Active  *bool    `json:"active"`
			IDs     []string `json:"ids"`
			Targets []string `json:"targets"` // 兼容旧字段名
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"error": "请求格式错误"})
			return
		}
		active := true
		if req.Active != nil {
			active = *req.Active
		}
		rawIDs := req.IDs
		if len(rawIDs) == 0 {
			rawIDs = req.Targets
		}
		ids := make([]string, 0, len(rawIDs))
		seen := map[string]bool{}
		for _, id := range rawIDs {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
		if active && len(ids) == 0 {
			writeJSON(w, map[string]any{"error": "请至少勾选一个要更新的客户端"})
			return
		}
		s.mu.Lock()
		u := s.st.Update
		if u == nil || len(u.Files) == 0 {
			s.mu.Unlock()
			writeJSON(w, map[string]any{"error": "尚未上传任何客户端安装包"})
			return
		}
		if active {
			for _, id := range ids {
				if s.st.Nodes[id] == nil {
					s.mu.Unlock()
					writeJSON(w, map[string]any{"error": "节点 " + id + " 不存在，请刷新页面后重试"})
					return
				}
			}
			// 下发前确认文件仍在磁盘上，防止已删除的包被广泛推送
			for platform, f := range u.Files {
				if f == nil {
					s.mu.Unlock()
					writeJSON(w, map[string]any{"error": "平台 " + platform + " 文件信息缺失"})
					return
				}
				if st, err := os.Stat(s.updatePathLocked(platform)); err != nil || st.Size() != f.Size {
					s.mu.Unlock()
					writeJSON(w, map[string]any{"error": "平台 " + platform + " 安装包缺失或大小不符，请重新上传"})
					return
				}
			}
			u.Seq++
			u.Targets = ids
			u.Version = strings.TrimSpace(req.Version)
		}
		u.At = time.Now().Unix()
		u.Active = active
		seq := u.Seq
		targetCount := len(u.Targets)
		s.mu.Unlock()
		s.save()
		if active {
			s.lg.Printf("管理员下发定向更新指令 seq=%d version=%q targets=%d", seq, u.Version, targetCount)
		} else {
			s.lg.Printf("管理员取消更新指令")
		}
		writeJSON(w, map[string]any{"ok": true, "seq": seq, "active": active, "targets": targetCount})
	})

}

// registerClientUpdateRoute 在客户端 API 监听上注册下载端点，只校验网络密钥。
func (s *server) registerClientUpdateRoute(api *http.ServeMux) {
	api.HandleFunc("/api/update/download", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Lynet-Secret") != s.cfg.Secret {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"error": "网络密钥错误"})
			return
		}
		platform := strings.TrimSpace(r.URL.Query().Get("platform"))
		var f *updateFile
		s.mu.Lock()
		if s.st.Update != nil && s.st.Update.Files != nil {
			f = s.st.Update.Files[platform]
		}
		path := s.updatePathLocked(platform)
		s.mu.Unlock()
		if f == nil {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": "没有该平台的安装包"})
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": "安装包读取失败"})
			return
		}
		h := sha256.Sum256(data)
		if hex.EncodeToString(h[:]) != f.SHA256 {
			w.WriteHeader(http.StatusInternalServerError)
			writeJSON(w, map[string]any{"error": "安装包校验失败，请重新上传"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("X-Lynet-Update-SHA256", f.SHA256)
		_, _ = w.Write(data)
	})
}

// updateSummary 返回一行可读摘要，供 CLI/status 使用。
func (s *server) updateSummary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.st.Update
	if u == nil || !u.Active {
		return "未下发"
	}
	ps := make([]string, 0, len(u.Files))
	for p := range u.Files {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	return fmt.Sprintf("seq=%d version=%s platforms=%s", u.Seq, u.Version, strings.Join(ps, ","))
}
