// Package model 定义客户端与服务端之间的 JSON 结构。
package model

// UpdateInfo 是管理员下发的客户端强制更新指令。客户端按 Seq 去重，
// 只下载与自身 runtime.GOOS 匹配的平台包，下载并校验通过后自替换重启。
type UpdateInfo struct {
	Seq       int64                 `json:"seq"`
	Version   string                `json:"version,omitempty"`
	At        int64                 `json:"at,omitempty"`
	Platforms map[string]UpdateFile `json:"platforms,omitempty"`
}

// UpdateFile 描述某个平台的客户端安装包。
type UpdateFile struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// RegisterReq 注册请求。
type RegisterReq struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	PubKey   string `json:"pubkey"`
	UDPPort  int    `json:"udp_port"`
	Version  string `json:"version"`
	// SegmentName 是管理员创建网段时设置的加入名称；留空表示申请服务端默认网段。
	// 名称只在管理端可见，客户端必须知道名称才能加入指定网段。
	SegmentName string `json:"segment_name,omitempty"`
}

// MigrationInfo tells a client to move its heartbeat server. Seq increases on
// every admin change so clients can ignore stale instructions from an old server.
type MigrationInfo struct {
	Server string `json:"server"`
	Seq    int64  `json:"seq"`
	At     int64  `json:"at,omitempty"`
}

// RegisterResp 注册应答。
type RegisterResp struct {
	Token     string         `json:"token"`
	IP        string         `json:"ip"`
	CIDR      string         `json:"cidr"`
	ServerUDP string         `json:"server_udp"`
	Migration *MigrationInfo `json:"migration,omitempty"`
	// DefaultServerRelay mirrors SyncResp; delivered at registration so the
	// setting also applies before the first heartbeat.
	DefaultServerRelay bool `json:"default_server_relay,omitempty"`
	// RelayEpoch is bumped by the server whenever any relay configuration
	// changes. Clients drop learned relayVia routes when it changes so a
	// cleared relay cannot survive in a local cache.
	RelayEpoch int64       `json:"relay_epoch,omitempty"`
	Update     *UpdateInfo `json:"update,omitempty"`
	Error      string      `json:"error"`
}

// SyncReq 心跳/同步请求。
type SyncReq struct {
	ID             string   `json:"id"`
	Token          string   `json:"token"`
	Name           string   `json:"name"`
	Platform       string   `json:"platform"`
	PubKey         string   `json:"pubkey"`
	UDPPort        int      `json:"udp_port"`
	Version        string   `json:"version,omitempty"`
	LocalEndpoints []string `json:"local_endpoints"`
	// Unconnected 是本机当前未直连的在线节点 ID 列表（hex）。
	// 服务端据此向双方下发定向打洞任务（PunchHint），在统一时隙用实时地址互打。
	Unconnected []string `json:"unconnected,omitempty"`
	// Prflx reports peer endpoints observed by this node in recent valid packets.
	// Format: "<peer-id-hex>=<ip:port>". The server returns these endpoints to
	// the observer as ICE-style peer-reflexive punch candidates.
	Prflx []string `json:"prflx,omitempty"`
}

// PunchHint 服务端下发的定向打洞任务：在 At 时刻朝 TargetID 的 Endpoints 发包。
// Endpoints 是服务端最近观测到的目标公网地址，比客户端本地缓存更准。
type PunchHint struct {
	TargetID  string   `json:"target_id"`
	Endpoints []string `json:"endpoints"`
	At        int64    `json:"at"`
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
	// PublicEP is the peer's server-observed public endpoint whose port equals
	// the peer's own listening port (i.e. its port was NOT rewritten by NAT).
	// Such a node is directly reachable from anywhere on the Internet, so other
	// clients may connect to it immediately without any hole-punching.
	// Empty when the node is not publicly reachable or is behind a NAT that
	// rewrites the port. Older clients simply ignore this field.
	PublicEP string `json:"public_ep,omitempty"`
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
	// PunchHints 是服务端为"互相连不上"的节点对计算的定向打洞任务。
	// 客户端在 At 时刻对指定目标用给定地址发包，与对端同时打开 NAT 映射。
	PunchHints []PunchHint `json:"punch_hints,omitempty"`
	// Relays maps target node ID (hex) to the node ID (hex) chosen by the
	// administrator as its relay. Clients use it only when direct is unavailable.
	// A value of ServerRelayIDHex means relay through the coordination server.
	Relays map[string]string `json:"relays,omitempty"`
	// DefaultServerRelay, when enabled, makes the server relay traffic for any
	// node pair that has no direct path and no explicit client relay configured.
	DefaultServerRelay bool `json:"default_server_relay,omitempty"`
	// RelayEpoch changes on every relay configuration edit. Clients clear their
	// learned relayVia cache when it differs from the value they last saw.
	RelayEpoch int64 `json:"relay_epoch,omitempty"`
	// Migration is the administrator-configured heartbeat server switch.
	Migration *MigrationInfo `json:"migration,omitempty"`
	Update    *UpdateInfo    `json:"update,omitempty"`
	Error     string         `json:"error"`
}
