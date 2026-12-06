package node

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"lynet/internal/model"
)

// 进程级去重：多链路时同一个进程有多个 Node 实例，不能并发自替换。
var updateOnce sync.Mutex
var updateRunning bool

// statePathOfUpdate 返回进程级更新状态文件，记录已执行过的最大 seq。
// 放在可执行文件同目录，重启后仍能防止多链路重复更新。
func updateStatePath() string {
	exe, err := os.Executable()
	if err != nil {
		return filepath.Join(os.TempDir(), ".lynet-update-seq")
	}
	return filepath.Join(filepath.Dir(exe), ".lynet-update-seq")
}

func readAppliedUpdateSeq() int64 {
	b, err := os.ReadFile(updateStatePath())
	if err != nil {
		return 0
	}
	var n int64
	_, _ = fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &n)
	return n
}

func markAppliedUpdateSeq(seq int64) {
	p := updateStatePath()
	tmp := p + ".tmp"
	_ = os.WriteFile(tmp, []byte(fmt.Sprintf("%d\n", seq)), 0o600)
	_ = os.Rename(tmp, p)
}

// applyUpdate 处理服务端下发的强制更新指令。
// 只下载与本机 runtime.GOOS 匹配的包，校验 SHA256 与大小后替换自身。
func (n *Node) applyUpdate(u *model.UpdateInfo) {
	if u == nil || u.Seq <= 0 {
		return
	}
	platform := runtime.GOOS
	if platform != "windows" && platform != "linux" {
		return
	}
	file, ok := u.Platforms[platform]
	if !ok || file.URL == "" || file.SHA256 == "" {
		return
	}
	updateOnce.Lock()
	if updateRunning {
		updateOnce.Unlock()
		return
	}
	if u.Seq <= readAppliedUpdateSeq() {
		updateOnce.Unlock()
		return
	}
	updateRunning = true
	updateOnce.Unlock()

	go func() {
		defer func() {
			updateOnce.Lock()
			updateRunning = false
			updateOnce.Unlock()
		}()
		if err := n.downloadAndApply(file, u); err != nil {
			n.log.Printf("自动更新失败: %v", err)
			n.setErr("自动更新失败: " + err.Error())
			return
		}
	}()
}

func (n *Node) downloadAndApply(file model.UpdateFile, u *model.UpdateInfo) error {
	serverAddr, _ := n.serverAddr.Load().(string)
	if serverAddr == "" {
		serverAddr = n.Cfg.Server
	}
	if serverAddr == "" {
		return fmt.Errorf("没有可用的服务器地址")
	}
	url := strings.TrimSpace(file.URL)
	if strings.HasPrefix(url, "/") {
		url = "http://" + serverAddr + url
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Lynet-Secret", n.Cfg.Secret)
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载返回 HTTP %d", resp.StatusCode)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".lynet-pkg-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, file.Size+1))
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return fmt.Errorf("写入更新包失败: %v %v", err, closeErr)
	}
	if written != file.Size {
		return fmt.Errorf("更新包大小不符: got %d want %d", written, file.Size)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if sum != strings.ToLower(strings.TrimSpace(file.SHA256)) {
		return fmt.Errorf("更新包 SHA256 不符: got %s want %s", sum, file.SHA256)
	}
	n.log.Printf("收到强制更新指令 seq=%d version=%s，安装包校验通过，准备替换自身", u.Seq, u.Version)
	// seq 的落盘交由各平台 replaceAndRestart 负责：必须在替换真正成功后才标记，
	// 否则 Windows 上 move 失败时同一 seq 会被永久跳过，无法重试。
	return replaceAndRestart(tmpPath, exe, os.Args, os.Environ(), u.Seq)
}
