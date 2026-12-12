// Package cfg 负责客户端配置与身份文件的读写。
package cfg

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Config 是客户端配置。
type Config struct {
	Server string `json:"server"` // 公网服务器地址 host:port（TCP/UDP 同端口）
	// SegmentName 是服务端创建网段时设置的加入名称。留空表示申请服务端默认网段。
	// 名称不会由服务端下发给客户端，只会保存在本链路配置里。
	SegmentName string `json:"segment_name,omitempty"`
	// LinkID 标识本机的一条服务器/网段链路。多链路并存时每条配置独立保存。
	LinkID string `json:"link_id,omitempty"`
	Secret string `json:"secret"`  // 网络加入密钥，需与服务端一致
	NodeID string `json:"node_id"` // 16 位十六进制节点 ID
	Name   string `json:"name"`    // 节点名称
	Mode   string `json:"mode"`    // tun（主干版本仅支持 TUN 模式）
	Iface  string `json:"iface"`   // Linux TUN 设备名
	Listen int    `json:"listen"`  // 本地 UDP 监听端口，0 为随机
	MTU    int    `json:"mtu"`
	// FastMode 只加密并认证 20 字节报文头，数据载荷不加密；默认开启。
	// 设为 false 可恢复完整 AES-GCM。
	FastMode bool `json:"fast_mode"`
	// RawMode 与同样支持明文模式的对端协商后彻底关闭加密/认证。
	// 只有双方都在保活里声明 raw=1 才会生效，否则自动退回 fast_mode/全加密。
	RawMode bool `json:"raw_mode"`
	// LanNetworks 额外视为「同局域网」的网段。适用于本机没有直接网卡、但可通过网关
	// 低延迟到达的另一个内网（例如 192.168.1.0/24），打洞时会优先选这些地址。
	LanNetworks []string `json:"lan_networks"`
	// AggressivePunch 开启激进打洞：对长期打不通的公网候选做端口预测 + 随机端口
	// 扫描，并用 peer-reflexive 回包确认新路径。这是对称型 NAT 唯一可行的纯 P2P
	// 手段。默认开启；关闭后只做传统的候选地址互打，流量最小。
	AggressivePunch bool `json:"aggressive_punch"`
	// NeedP2P 宣告"优先直连本节点"：服务端会把本节点作为公网锚点主动撮合，
	// 让同网段其它节点在会合时隙主动向本节点打洞（即使对方未上报 Unconnected）。
	// 适用于有公网 IP / 端口未被 NAT 改写的机器（游戏服、固定入口）。
	// 默认关闭；显式写 true 开启。公有地址节点也可由服务端自动识别。
	NeedP2P bool `json:"need_p2p,omitempty"`
	// RelayEnabled 允许本节点经中继通信（服务端中继或管理员指定的客户端中继）。
	// v2.0.12 起默认开启：旧配置无此字段时按 true 处理，让打洞失败的孤岛节点
	// 升级后能自动走服务器中继，无需逐台改配置；显式写 false 可回到纯 P2P。
	// 注意此处不加 omitempty——显式 false 必须能被 Save 持久化，否则回写后
	// 字段会被省略，下次启动又被补成 true，导致"显式关闭"无法生效。
	RelayEnabled bool `json:"relay_enabled"`
	// MTUProbe 在启动时根据物理网卡 MTU 自动下调虚拟网卡 MTU，留出隧道封装开销，
	// 避免 1500 物理链路上因封装超长导致大包静默丢弃。默认开启。
	MTUProbe bool `json:"mtu_probe,omitempty"`
	// PortMapping 让客户端尝试通过 NAT-PMP / UPnP 在网关上映射 UDP 端口。
	// 映射成功后公网端点会被加入打洞候选，对端可直接回连。失败静默，
	// 不影响原有的纯 P2P 打洞流程。默认开启，显式 false 关闭。
	PortMapping bool `json:"port_mapping,omitempty"`
	// SecondaryPort 在主监听端口之外再开一个随机 UDP 端口参与打洞。
	// 同一 NAT 下多台机器常用相同内网端口，随机副端口可显著提高撞洞概率。
	// 默认开启，显式 false 关闭。
	SecondaryPort bool `json:"secondary_port,omitempty"`
	// MemorizedPaths 持久化最近成功的直连端点，重启或 NAT 重绑定后优先重试。
	// 默认开启，显式 false 关闭。
	MemorizedPaths bool `json:"memorized_paths,omitempty"`
	// BlockedPorts 禁止经 TUN 转发的 TCP/UDP 端口。
	// 典型用途：底层走 ZeroTier 时把 ZT 的 9993 拉黑，防止两个overlay互相嵌套形成流量环路。
	BlockedPorts []int `json:"blocked_ports"`
	// ExcludeNetworks 额外视为「不可作为 UDP 打洞候选」的网段。
	// 默认包含常见 overlay/容器网段（172.16/12、10.147/16 等），防止对方的
	// ZeroTier/Docker 地址被当成公网对端，形成隧道套隧道的流量环路。
	// 显式写 "exclude_networks": [] 可关闭默认过滤（不推荐）。
	ExcludeNetworks []string `json:"exclude_networks"`
	// Token 是服务端下发的节点所有权令牌。持久化保存，避免进程重启后
	// token 丢失被服务端当成冒领节点拒绝（403），导致节点永久无法入网。
	// 由客户端在注册成功后自动写回，用户不要手动修改。
	Token string `json:"token"`
	// MigrationSeq is the last heartbeat-server migration applied by this
	// client. Stored together with the target so stale instructions from an
	// old server cannot bounce the client back and forth.
	MigrationSeq    int64  `json:"migration_seq,omitempty"`
	MigrationTarget string `json:"migration_target,omitempty"`
	Control         string `json:"control"` // 本地控制接口地址
	DataDir         string `json:"data_dir"`
	NoTray          bool   `json:"no_tray"` // 无托盘（无界面运行）

	path string
}

// Identity 是持久化身份。
type Identity struct {
	ID      string `json:"id"`
	PrivKey string `json:"privkey"`
	PubKey  string `json:"pubkey"`
}

// DefaultDataDir 返回平台默认数据目录。
func DefaultDataDir() string {
	if runtime.GOOS == "windows" {
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "lynet")
	}
	return "/etc/lynet"
}

// DefaultConfigPath 返回平台默认配置文件路径。
func DefaultConfigPath() string {
	return filepath.Join(DefaultDataDir(), "lynet.json")
}

// New 创建一个绑定到指定路径的空配置。
func New(path string) *Config { return &Config{path: path} }

// Load 读取配置文件。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	if c.DataDir == "" {
		c.DataDir = filepath.Dir(path)
	}
	if c.Name == "" {
		if h, err := os.Hostname(); err == nil {
			c.Name = h
		}
	}
	if c.Mode == "" {
		c.Mode = "tun"
	}
	if c.Iface == "" {
		if runtime.GOOS == "windows" {
			c.Iface = "lynet"
		} else {
			c.Iface = "lynet0"
		}
	}
	if c.MTU == 0 {
		c.MTU = 1400
	}
	// 默认不限速；没有 fast_mode 字段的旧配置默认启用高速模式。
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) == nil {
		if _, exists := raw["fast_mode"]; !exists {
			c.FastMode = true
		}
		if _, exists := raw["raw_mode"]; !exists {
			c.RawMode = true
		}
		// 默认过滤 ZeroTier 的 9993 端口：两个 overlay 互相承载时会形成流量环路。
		// 显式写 "blocked_ports": [] 可关闭该保护。
		if _, exists := raw["blocked_ports"]; !exists {
			c.BlockedPorts = []int{9993}
		}
		// 默认开启激进打洞；显式写 "aggressive_punch": false 可关闭。
		if _, exists := raw["aggressive_punch"]; !exists {
			c.AggressivePunch = true
		}
		// v2.0.12 起默认开启中继：旧配置缺字段时补 true。配合服务端
		// default_server_relay，让对称 NAT / 打洞失败的节点也能双向走服务器中继。
		// 显式写 "relay_enabled": false 仍保持关闭（字段存在则不覆盖）。
		if _, exists := raw["relay_enabled"]; !exists {
			c.RelayEnabled = true
		}
		// v2.0.0 默认开启 MTU 探测；显式写 "mtu_probe": false 可关闭。
		// NeedP2P 默认 false，不在这里补默认值——写成 true 即可。
		// RelayEnabled 自 v2.0.12 起默认 true，见上方处理。
		if _, exists := raw["mtu_probe"]; !exists {
			c.MTUProbe = true
		}
		// v2.0.3 新增的三项打洞增强默认开启；旧配置缺字段时按开启处理，
		// 显式写 false 可关闭（便于排查兼容性问题）。
		if _, exists := raw["port_mapping"]; !exists {
			c.PortMapping = true
		}
		if _, exists := raw["secondary_port"]; !exists {
			c.SecondaryPort = true
		}
		if _, exists := raw["memorized_paths"]; !exists {
			c.MemorizedPaths = true
		}
		// 默认过滤常见 overlay/容器网段，防止隧道套隧道。
		// 显式写 "exclude_networks": [] 可关闭该保护。
		if _, exists := raw["exclude_networks"]; !exists {
			c.ExcludeNetworks = []string{
				"172.16.0.0/12", // Docker / Hyper-V / WSL / 部分 ZeroTier
				"10.147.0.0/16", // ZeroTier 默认网段
				"10.242.0.0/16", // 新版 ZeroTier 常见网段
			}
		}
	}
	if c.Listen == 0 {
		c.Listen = 7789
	}
	if c.Control == "" {
		c.Control = "127.0.0.1:11079"
	}
	if c.Server == "" {
		return nil, errors.New("配置缺少 server 字段")
	}
	c.path = path
	return c, nil
}

// Save 保存配置文件。
func (c *Config) Save() error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(c.path, b, 0o600)
}

// LoadOrCreateIdentity 读取或创建节点身份。
func LoadOrCreateIdentity(dataDir string) (*Identity, *ecdh.PrivateKey, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dataDir, "identity.json")
	var id Identity
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &id); err != nil {
			return nil, nil, fmt.Errorf("解析身份文件失败: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}
	if id.PrivKey == "" {
		priv, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, nil, err
		}
		idb := make([]byte, 8)
		if _, err := rand.Read(idb); err != nil {
			return nil, nil, err
		}
		id = Identity{
			ID:      hex.EncodeToString(idb),
			PrivKey: base64.StdEncoding.EncodeToString(priv.Bytes()),
			PubKey:  base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()),
		}
		b, _ := json.MarshalIndent(id, "", "  ")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, nil, err
		}
	}
	raw, err := base64.StdEncoding.DecodeString(id.PrivKey)
	if err != nil {
		return nil, nil, fmt.Errorf("身份私钥损坏: %w", err)
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, nil, err
	}
	// 身份文件完整性：公钥必须是由该私钥推导出的那个，否则节点间无法建立会话。
	pub := priv.PublicKey().Bytes()
	if id.PubKey == "" {
		id.PubKey = base64.StdEncoding.EncodeToString(pub)
	} else {
		stored, err := base64.StdEncoding.DecodeString(id.PubKey)
		if err != nil || !bytes.Equal(stored, pub) {
			return nil, nil, fmt.Errorf("身份文件损坏：公钥与私钥不匹配")
		}
	}
	return &id, priv, nil
}
