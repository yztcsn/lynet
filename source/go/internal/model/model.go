// Package model 定义客户端与服务端之间的 JSON 结构。
package model

// RegisterReq 注册请求。
type RegisterReq struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	PubKey   string `json:"pubkey"`
	UDPPort  int    `json:"udp_port"`
	Version  string `json:"version"`
}

// RegisterResp 注册应答。
type RegisterResp struct {
	Token     string `json:"token"`
	IP        string `json:"ip"`
	CIDR      string `json:"cidr"`
	ServerUDP string `json:"server_udp"`
	Error     string `json:"error"`
}

// SyncReq 心跳/同步请求。
type SyncReq struct {
	ID             string   `json:"id"`
	Token          string   `json:"token"`
	Name           string   `json:"name"`
	Platform       string   `json:"platform"`
	PubKey         string   `json:"pubkey"`
	UDPPort        int      `json:"udp_port"`
	LocalEndpoints []string `json:"local_endpoints"`
}

// PeerInfo 一个对端节点。
type PeerInfo struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Platform  string   `json:"platform"`
	IP        string   `json:"ip"`
	PubKey    string   `json:"pubkey"`
	Endpoints []string `json:"endpoints"`
	Online    bool     `json:"online"`
	LastSeen  int64    `json:"last_seen"`
}

// SyncResp 同步应答。
type SyncResp struct {
	IP        string     `json:"ip"`
	CIDR      string     `json:"cidr"`
	ServerUDP string     `json:"server_udp"`
	Peers     []PeerInfo `json:"peers"`
	Now       int64      `json:"now"`
	// RendezvousAt 是服务端建议的下一个全局会合打洞时刻（Unix 秒）。
	// 所有节点对齐到同一批时隙同时发包，提高 NAT 同时打洞的命中率。
	RendezvousAt int64 `json:"rendezvous_at"`
	Error        string `json:"error"`
}
