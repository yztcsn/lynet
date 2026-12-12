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

// PurgeInfo 是管理员下发的"清除幽灵节点"指令。
// 服务端删除同名旧身份的离线节点后，把被删节点 ID 列表随心跳下发给所有
// 在线客户端；客户端按 Seq 去重，清理本地直连路径记忆与内存中的旧 peer。
// IDs 为空但 Seq 更新表示管理员清除了幽灵却无需客户端删缓存（向后兼容）。
type PurgeInfo struct {
	Seq int64    `json:"seq"`
	IDs []string `json:"ids,omitempty"`
	At  int64    `json:"at,omitempty"`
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
	// NeedP2P 告知服务端本节点希望被其它节点优先直连。服务端据此把本节点
	// 作为锚点主动撮合，让同网段节点在会合时隙主动打过来。
	NeedP2P bool `json:"need_p2p,omitempty"`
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
	// Purge delivers the pending ghost-node cleanup command at registration so
	// a client that reconnects still applies it before the first heartbeat.
	Purge *PurgeInfo `json:"purge,omitempty"`
	Error string     `json:"error"`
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
	// NeedP2P mirrors RegisterReq.NeedP2P on every heartbeat so the server
	// picks up runtime config changes without a re-register.
	NeedP2P bool `json:"need_p2p,omitempty"`
	// Rtts 是本节点实测到的各 peer 的往返时延，key 为 peer 的 16 进制 ID，
	// 值为毫秒。服务端据此为"相互中继"挑选两段延迟之和最小的中转节点。
	// 只有最近确认直连（confirmedRx 有效）的对端才会上报。
	Rtts map[string]int64 `json:"rtts,omitempty"`
	// RttsAt 是本批 Rtts 的测量时刻（UnixNano）。相互中继选路要求这个时间
	// 足够新：对称 NAT 节点偶发打洞成功会留下一条"曾经直连"的 RTT，若不加
	// 时效校验，服务端会拿这条已失效的记录把流量引向一个末跳已断的中转。
	// 旧客户端不上报此字段（为 0），服务端按旧逻辑处理，保持向后兼容。
	RttsAt int64 `json:"rtts_at,omitempty"`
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
	// NeedP2P marks a node that asked to be connected preferentially. Clients use
	// it to punch toward such nodes proactively even when the server did not
	// hand down an explicit PunchHint. Older clients ignore this field.
	NeedP2P bool `json:"need_p2p,omitempty"`
	// RelayPolicy 是该节点在服务端当前配置下的中继策略（给 CLI/移动端展示用）：
	// 直连（拒绝中继）/ 指定的中继设备 / 服务器中继 / 相互中继 / 跟随默认。
	RelayPolicy string `json:"relay_policy,omitempty"`
	// NoRelay 表示该节点不允许作为其他节点的中转节点。
	NoRelay bool `json:"no_relay,omitempty"`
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
	// AutoRelays carries server-computed "mutual relay" routes (target hex ->
	// relay hex). Unlike manual Relays these are obeyed even when the client's
	// local relay_enabled is false, because the admin explicitly turned the
	// feature on in the server console. Priority sits below explicit direct and
	// above the local relay_enabled gate / learned routes.
	AutoRelays map[string]string `json:"auto_relays,omitempty"`
	// DefaultServerRelay, when enabled, makes the server relay traffic for any
	// node pair that has no direct path and no explicit client relay configured.
	DefaultServerRelay bool `json:"default_server_relay,omitempty"`
	// RelayEpoch changes on every relay configuration edit. Clients clear their
	// learned relayVia cache when it differs from the value they last saw.
	RelayEpoch int64 `json:"relay_epoch,omitempty"`
	// Migration is the administrator-configured heartbeat server switch.
	Migration *MigrationInfo `json:"migration,omitempty"`
	Update    *UpdateInfo    `json:"update,omitempty"`
	// Purge carries the administrator's "clear ghost nodes" command. Clients
	// compare Seq and drop cached peers/memorized paths for the listed IDs.
	Purge *PurgeInfo `json:"purge,omitempty"`
	Error string     `json:"error"`
}

// RelayPullReq 是客户端向服务器主动拉取"待转发的服务器中继帧"的请求。
// 对称 NAT 节点无法被服务器按 observed 地址回连（端口持续漂移），因此除了
// UDP 直发快路径外，服务器还会把帧短期缓存；节点用已建立的心跳 TCP 连接
// 主动取回，彻底绕开 NAT 映射失效。Seq 是客户端已处理到的最大帧序号。
type RelayPullReq struct {
	ID    string `json:"id"`
	Seq   uint64 `json:"seq"`
	Token string `json:"token"`
}

// QueuedRelay 是一个缓存的中继下行帧。Seq 用于在 UDP 快路径与回源拉取之间
// 去重——同一帧可能同时到达两条通道，客户端只处理序号更大的新帧。
type QueuedRelay struct {
	Seq  uint64 `json:"seq"`
	Data []byte `json:"data"` // 完整的 LYF 下行帧（含 origin + 加密载荷）
}

// RelayPullResp 是回源拉取应答。Frames 为按 Seq 升序排列、Seq 大于请求值
// 且未过期的帧。空列表表示暂无待取帧，客户端无需任何处理。
type RelayPullResp struct {
	Frames []QueuedRelay `json:"frames,omitempty"`
	Seq    uint64        `json:"seq,omitempty"` // 服务器当前最新帧序号
	Error  string        `json:"error,omitempty"`
}
