// Package ctl 提供本地控制接口，供 lynet 命令行与常驻进程通信。
package ctl

import (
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
	return &Client{Addr: addr, HTTP: &http.Client{Timeout: 3 * time.Second}}
}

// Status 读取运行中节点的实时状态。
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

// Server 是本地控制接口，Close 在进程退出时释放监听器。
type Server struct {
	ln  net.Listener
	srv *http.Server
}

func (s *Server) Close() {
	_ = s.srv.Close()
	_ = s.ln.Close()
}

// Serve 启动控制接口。
func Serve(addr string, n *node.Node, stop func()) (*Server, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ctl/ping", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/ctl/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(n.Snapshot())
	})
	mux.HandleFunc("/ctl/stop", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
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
