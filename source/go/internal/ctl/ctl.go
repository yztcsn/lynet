// Package ctl 提供本地控制接口，供 lynet 命令行与常驻进程通信。
package ctl

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"lynet/internal/node"
)

// Client 是本地控制接口的客户端。
type Client struct {
	Addr string
	HTTP *http.Client
}

// NewClient 创建控制接口客户端。
func NewClient(addr string) *Client {
	return &Client{Addr: addr, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// Status 读取主链路的实时状态（兼容旧版单节点控制接口）。
func (c *Client) Status() (*node.Status, error) {
	resp, err := c.HTTP.Get("http://" + c.Addr + "/ctl/status")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var st node.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// Statuses 读取全部链路状态。旧版常驻进程没有该接口时返回错误，调用方回退到 Status。
func (c *Client) Statuses() ([]node.Status, error) {
	resp, err := c.HTTP.Get("http://" + c.Addr + "/ctl/statuses")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{code: resp.StatusCode}
	}
	var list []node.Status
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	return list, nil
}

type httpError struct{ code int }

func (e *httpError) Error() string { return "HTTP " + jsonNumber(e.code) }

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// LinkInfo 是命令行展示用的一条链路摘要。
type LinkInfo struct {
	ID          string `json:"id"`
	Server      string `json:"server"`
	SegmentName string `json:"segment_name"`
	CIDR        string `json:"cidr"`
	IP          string `json:"ip"`
	Connected   bool   `json:"connected"`
}

// Links 列出全部链路。
func (c *Client) Links() ([]LinkInfo, error) {
	resp, err := c.HTTP.Get("http://" + c.Addr + "/ctl/links")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var list []LinkInfo
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	return list, nil
}

// Join 按网段名称加入新链路。replace=true 时先退出冲突链路。
func (c *Client) Join(name string, replace bool) error {
	return c.post("/ctl/join", map[string]any{"name": name, "replace": replace})
}

// AddServer 新增一条心跳服务器链路。
func (c *Client) AddServer(server string, replace bool) error {
	return c.post("/ctl/server", map[string]any{"server": server, "replace": replace})
}

// Leave 退出指定链路。
func (c *Client) Leave(id string) error {
	return c.post("/ctl/leave", map[string]any{"id": id})
}

func (c *Client) post(path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Post("http://"+c.Addr+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if out.Error != "" {
		return &ctlError{out.Error}
	}
	if !out.OK {
		return &ctlError{"操作失败"}
	}
	return nil
}

type ctlError struct{ msg string }

func (e *ctlError) Error() string { return e.msg }

// Stop 请求常驻进程退出。
func (c *Client) Stop() error {
	resp, err := c.HTTP.Post("http://"+c.Addr+"/ctl/stop", "application/json", nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Alive 判断常驻进程是否在运行。
func (c *Client) Alive() bool {
	_, err := c.HTTP.Get("http://" + c.Addr + "/ctl/ping")
	return err == nil
}

// Manager 是常驻进程需要暴露给控制接口的操作集合。
type Manager interface {
	Statuses() []node.Status
	Links() []LinkInfo
	Join(name string, replace bool) error
	AddServer(server string, replace bool) error
	Leave(id string) error
}

// Server 是本地控制接口，Close 在进程退出时释放监听器。
type Server struct {
	ln  net.Listener
	srv *http.Server
}

func (s *Server) Close() {
	_ = s.srv.Close()
	_ = s.ln.Close()
}

func okJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func errJSON(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error()})
	_, _ = w.Write(b)
}

// Serve 启动控制接口。
func Serve(addr string, m Manager, stop func()) (*Server, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ctl/ping", func(w http.ResponseWriter, r *http.Request) { okJSON(w) })
	mux.HandleFunc("/ctl/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		list := m.Statuses()
		if len(list) == 0 {
			_ = json.NewEncoder(w).Encode(node.Status{})
			return
		}
		_ = json.NewEncoder(w).Encode(list[0])
	})
	mux.HandleFunc("/ctl/statuses", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(m.Statuses())
	})
	mux.HandleFunc("/ctl/links", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(m.Links())
	})
	mux.HandleFunc("/ctl/join", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name    string `json:"name"`
			Replace bool   `json:"replace"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, err)
			return
		}
		if err := m.Join(req.Name, req.Replace); err != nil {
			errJSON(w, err)
			return
		}
		okJSON(w)
	})
	mux.HandleFunc("/ctl/server", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Server  string `json:"server"`
			Replace bool   `json:"replace"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, err)
			return
		}
		if err := m.AddServer(req.Server, req.Replace); err != nil {
			errJSON(w, err)
			return
		}
		okJSON(w)
	})
	mux.HandleFunc("/ctl/leave", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			errJSON(w, err)
			return
		}
		if err := m.Leave(req.ID); err != nil {
			errJSON(w, err)
			return
		}
		okJSON(w)
	})
	mux.HandleFunc("/ctl/stop", func(w http.ResponseWriter, r *http.Request) {
		okJSON(w)
		go func() {
			time.Sleep(150 * time.Millisecond)
			stop()
		}()
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return &Server{ln: ln, srv: srv}, nil
}
