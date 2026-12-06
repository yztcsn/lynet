// Package proto 定义 lynet 的节点间报文格式与端到端加密会话。
//
// 节点间所有 UDP 报文都使用静态 X25519 密钥协商出的 AES-256-GCM 会话密钥加密，
// 报文头只包含明文的收发节点 ID，用于快速路由。
package proto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sort"
	"sync/atomic"
)

// 节点间报文魔数 'L' 'Y'
const (
	Magic0  = 0x4c
	Magic1  = 0x59
	Version = 1

	// 报文类型
	TypePunch = 1 // 打洞/保活
	TypeData  = 2 // 完整加密数据
	TypeFast  = 3 // 仅认证/加密头部，数据载荷不加密
	TypeRaw   = 4 // 完全明文：20字节路由头 + 4字节序号，无任何加密/认证

	// 明文头长度: magic(2) ver(1) type(1) sender(8) receiver(8) nonce(12)
	HeaderLen = 32

	FastHeaderLen = 48 // 20字节掩码头部 + 12字节nonce + 16字节认证标签
	RawHeaderLen  = 24 // 20字节路由头 + 4字节序号，无 nonce/标签

	// 加密载荷内部类型
	InnerIP     = 1 // 原始 IPv4 报文
	InnerPing   = 2 // 探测时延
	InnerPong   = 3
	InnerStream = 4 // 可靠流复用帧（主干已停用；SOCKS/端口转发仅 ESET 定制版保留，此编号占位以保持协议号稳定）
	InnerKeep   = 5 // 保活 + 本地候选地址交换
	InnerBye    = 6 // 节点下线通知
	InnerRelay  = 7 // designated peer relay envelope
)

// Relay envelope modes. The sender node ID in the outer header is always the
// authenticated source, so the relay only has to trust its own session peer.
const (
	RelayRequest = 1 // source -> relay: carry target ID, origin ID and original inner frame
	RelayForward = 2 // relay -> target: carry origin ID and original inner frame
)

// Server-relay envelope magic. Unlike peer relays (which terminate an end-to-end
// session and can therefore read plaintext), the server is a pure forwarder: it
// never decrypts. A client wraps an already-encrypted LY frame in RelayUp and
// sends it to the server UDP port; the server relays it as RelayDown to the
// target's observed public address. End-to-end encryption is preserved.
//
// RelayUp   : 'L' 'Y' 'R' 1 | target(8) | origin(8) | toklen(1) | token(N) | encrypted LY frame
// RelayDown : 'L' 'Y' 'F' 1 | origin(8) | encrypted LY frame
// The token lets the server authenticate the origin (same credential as LYS
// registration) so an arbitrary host cannot inject relayed frames.
const (
	RelayUp0         = 0x4c // 'L'
	RelayUp1         = 0x59 // 'Y'
	RelayUp2         = 0x52 // 'R'
	RelayDown0       = 0x4c // 'L'
	RelayDown1       = 0x59 // 'Y'
	RelayDown2       = 0x46 // 'F'
	RelayEnvVer      = 1
	RelayUpHeadLen   = 4 + 8 + 8 + 1 // header before token bytes
	RelayDownHeadLen = 4 + 8         // header before encrypted frame
)

// ServerRelayIDHex is the reserved node ID meaning "relay through the server".
// It can never collide with a real node ID (which is random 8 bytes).
const ServerRelayIDHex = "ffffffffffffffff"

// DirectRelayIDHex is the reserved node ID meaning "explicitly direct only":
// the administrator deliberately disabled relaying for this node. It must be
// kept distinct from an absent entry (which means "follow the default relay
// fallback"), otherwise clearing a relay falls back to the global switch and
// traffic keeps flowing through a relay.
const DirectRelayIDHex = "0000000000000000"

// ErrShort 表示报文长度不足。
var ErrShort = errors.New("lynet: packet too short")

// Session 是两个节点之间的加密会话。
type Session struct {
	aead cipher.AEAD
	fast cipher.AEAD
	mask [20]byte
	// seq 为本会话明文报文单调递增序号，多路径并发时接收端据此重排。
	seq atomic.Uint32
}

// DeriveKey 由本端私钥与对端公钥推导会话密钥。
func DeriveKey(priv *ecdh.PrivateKey, peerPub []byte, a, b [8]byte) ([]byte, error) {
	pub, err := ecdh.X25519().NewPublicKey(peerPub)
	if err != nil {
		return nil, err
	}
	shared, err := priv.ECDH(pub)
	if err != nil {
		return nil, err
	}
	ids := [][8]byte{a, b}
	sort.Slice(ids[:], func(i, j int) bool {
		for k := 0; k < 8; k++ {
			if ids[i][k] != ids[j][k] {
				return ids[i][k] < ids[j][k]
			}
		}
		return false
	})
	salt := append(ids[0][:], ids[1][:]...)
	return hkdf(shared, salt, "lynet-session-v1", 32), nil
}

// NewSession 创建会话。
func NewSession(priv *ecdh.PrivateKey, peerPub []byte, self, peer [8]byte) (*Session, error) {
	key, err := DeriveKey(priv, peerPub, self, peer)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	fastBlock, err := aes.NewCipher(hkdf(key, nil, "lynet-fast-header-v1", 32))
	if err != nil {
		return nil, err
	}
	fast, err := cipher.NewGCM(fastBlock)
	if err != nil {
		return nil, err
	}
	var maskNonce [12]byte
	copy(maskNonce[:], "lynet-header")
	var mask [20]byte
	copy(mask[:], fast.Seal(nil, maskNonce[:], make([]byte, 20), nil))
	return &Session{aead: aead, fast: fast, mask: mask}, nil
}

// HeaderMask 返回高速报文头部的会话掩码。
func (s *Session) HeaderMask() [20]byte { return s.mask }

// AuthFast 校验高速报文头部认证标签。
func (s *Session) AuthFast(pkt, header []byte) error {
	if len(pkt) < FastHeaderLen+1 || len(header) != 20 {
		return ErrShort
	}
	if _, err := s.fast.Open(nil, pkt[20:32], pkt[32:48], header); err != nil {
		return ErrShort
	}
	return nil
}

// Seal 生成一个完整报文。
func (s *Session) Seal(typ byte, sender, receiver [8]byte, inner []byte) ([]byte, error) {
	pkt := make([]byte, HeaderLen, HeaderLen+len(inner)+s.aead.Overhead())
	pkt[0] = Magic0
	pkt[1] = Magic1
	pkt[2] = Version
	pkt[3] = typ
	copy(pkt[4:12], sender[:])
	copy(pkt[12:20], receiver[:])
	if _, err := rand.Read(pkt[20:32]); err != nil {
		return nil, err
	}
	pkt = s.aead.Seal(pkt, pkt[20:32], inner, pkt[:20])
	return pkt, nil
}

// SealFastInto 只对 20 字节头部做 AES-GCM 认证与加密，载荷原样复制。
// 外层仍为 32 字节头部，保持原协议的节点 ID 解析和 MTU 开销不变。
func (s *Session) SealFastInto(dst []byte, sender, receiver [8]byte, inner []byte) ([]byte, error) {
	need := FastHeaderLen + len(inner)
	if cap(dst) < need {
		dst = make([]byte, FastHeaderLen, need)
	}
	pkt := dst[:FastHeaderLen]
	pkt[0], pkt[1], pkt[2], pkt[3] = Magic0, Magic1, Version, TypeFast
	copy(pkt[4:12], sender[:])
	copy(pkt[12:20], receiver[:])
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	var header [20]byte
	copy(header[:], pkt[:20])
	// 纯 AAD 认证：header 只作为附加认证数据，Seal 输出即 16 字节标签。
	tag := s.fast.Seal(nil, nonce[:], nil, header[:])
	for i := 0; i < 20; i++ {
		pkt[i] ^= s.mask[i]
	}
	copy(pkt[20:32], nonce[:])
	copy(pkt[32:48], tag)
	return append(pkt, inner...), nil
}

// SealRawInto 构造完全明文的报文：只有 20 字节路由头和 4 字节序号。
// 无任何加密、认证、随机数生成，是延迟与 CPU 开销最低的数据面。
func (s *Session) SealRawInto(dst []byte, sender, receiver [8]byte, inner []byte) []byte {
	need := RawHeaderLen + len(inner)
	if cap(dst) < need {
		dst = make([]byte, RawHeaderLen, need)
	}
	pkt := dst[:RawHeaderLen]
	pkt[0], pkt[1], pkt[2], pkt[3] = Magic0, Magic1, Version, TypeRaw
	copy(pkt[4:12], sender[:])
	copy(pkt[12:20], receiver[:])
	binary.BigEndian.PutUint32(pkt[20:24], s.seq.Add(1))
	return append(pkt, inner...)
}

// OpenRaw 校验并拆出一个明文报文。
func OpenRaw(pkt []byte) ([]byte, bool) {
	if len(pkt) < RawHeaderLen+1 || pkt[0] != Magic0 || pkt[1] != Magic1 ||
		pkt[2] != Version || pkt[3] != TypeRaw {
		return nil, false
	}
	return pkt[RawHeaderLen:], true
}

// SealInto 把报文加密到 dst 的容量里（容量足够时不分配内存），返回完整报文。
// 调用方必须保证 dst 在报文发送完成前不被复用。
func (s *Session) SealInto(dst []byte, typ byte, sender, receiver [8]byte, inner []byte) ([]byte, error) {
	need := HeaderLen + len(inner) + s.aead.Overhead()
	if cap(dst) < need {
		dst = make([]byte, HeaderLen, need)
	}
	pkt := dst[:HeaderLen]
	pkt[0] = Magic0
	pkt[1] = Magic1
	pkt[2] = Version
	pkt[3] = typ
	copy(pkt[4:12], sender[:])
	copy(pkt[12:20], receiver[:])
	if _, err := rand.Read(pkt[20:32]); err != nil {
		return nil, err
	}
	return s.aead.Seal(pkt, pkt[20:32], inner, pkt[:20]), nil
}

// OpenInto 解密到 dst（容量足够时零分配），返回内部类型与明文。
func OpenInto(dst, pkt []byte, s *Session) (typ byte, inner []byte, err error) {
	if len(pkt) < RawHeaderLen+1 {
		return 0, nil, ErrShort
	}
	if pkt[0] == Magic0 && pkt[1] == Magic1 && pkt[2] == Version && pkt[3] == TypeRaw {
		return TypeRaw, pkt[RawHeaderLen:], nil
	}
	if len(pkt) < HeaderLen+16 {
		return 0, nil, ErrShort
	}
	if pkt[0] != Magic0 || pkt[1] != Magic1 || pkt[2] != Version {
		var header [20]byte
		for i := range header {
			header[i] = pkt[i] ^ s.mask[i]
		}
		if header[0] != Magic0 || header[1] != Magic1 || header[2] != Version || header[3] != TypeFast {
			return 0, nil, ErrShort
		}
		if len(pkt) < FastHeaderLen+1 {
			return 0, nil, ErrShort
		}
		if _, err := s.fast.Open(nil, pkt[20:32], pkt[32:48], header[:]); err != nil {
			return 0, nil, err
		}
		return TypeFast, pkt[FastHeaderLen:], nil
	}
	inner, err = s.aead.Open(dst, pkt[20:32], pkt[HeaderLen:], pkt[:20])
	if err != nil {
		return 0, nil, err
	}
	return pkt[3], inner, nil
}

// Open 解密一个报文，返回内部类型与明文。
func Open(pkt []byte, s *Session) (typ byte, inner []byte, err error) {
	if len(pkt) < RawHeaderLen+1 {
		return 0, nil, ErrShort
	}
	if pkt[0] == Magic0 && pkt[1] == Magic1 && pkt[2] == Version && pkt[3] == TypeRaw {
		return TypeRaw, pkt[RawHeaderLen:], nil
	}
	if len(pkt) < HeaderLen+16 {
		return 0, nil, ErrShort
	}
	if pkt[0] != Magic0 || pkt[1] != Magic1 || pkt[2] != Version {
		return 0, nil, ErrShort
	}
	inner, err = s.aead.Open(nil, pkt[20:32], pkt[HeaderLen:], pkt[:20])
	if err != nil {
		return 0, nil, err
	}
	return pkt[3], inner, nil
}

// SenderID 取完整加密报文的发送方 ID；高速报文头部被掩码隐藏。
func SenderID(pkt []byte) ([8]byte, bool) {
	var id [8]byte
	if len(pkt) < RawHeaderLen {
		return id, false
	}
	copy(id[:], pkt[4:12])
	return id, true
}

// ReceiverID 取报文里的接收方 ID（不校验）。
func ReceiverID(pkt []byte) ([8]byte, bool) {
	var id [8]byte
	if len(pkt) < RawHeaderLen {
		return id, false
	}
	copy(id[:], pkt[12:20])
	return id, true
}

func hkdf(secret, salt []byte, info string, n int) []byte {
	ex := hmac.New(sha256.New, salt)
	ex.Write(secret)
	prk := ex.Sum(nil)
	var out, t []byte
	for i := byte(1); len(out) < n; i++ {
		m := hmac.New(sha256.New, prk)
		m.Write(t)
		m.Write([]byte(info))
		m.Write([]byte{i})
		t = m.Sum(nil)
		out = append(out, t...)
	}
	return out[:n]
}

// KeepFastToken 是保活载荷里的能力标记：对端支持"仅认证头部、不加密载荷"的高速模式。
// 旧版节点会把它当作地址串解析失败后忽略，天然向后兼容。
const KeepFastToken = "fast=1"

// KeepRawToken 是保活载荷里的能力标记：双方都支持时彻底关闭报文加密与认证。
const KeepRawToken = "raw=1"

// EncodeKeep 生成保活载荷：若干 "ip:port" 字符串。
// 端点个数只有一个字节，最多保留 255 个；过长或空端点直接丢弃，
// 保证首字节计数与实际写入的条目数一致，DecodeKeep 不会读到尾部垃圾。
func EncodeKeep(endpoints []string) []byte {
	valid := make([]string, 0, len(endpoints))
	for _, e := range endpoints {
		if e == "" || len(e) > 255 {
			continue
		}
		valid = append(valid, e)
		if len(valid) == 255 {
			break
		}
	}
	buf := make([]byte, 0, 1+len(valid)*32)
	buf = append(buf, byte(len(valid)))
	for _, e := range valid {
		buf = append(buf, byte(len(e)))
		buf = append(buf, e...)
	}
	return buf
}

// DecodeKeep 解析保活载荷。
func DecodeKeep(b []byte) []string {
	if len(b) < 1 {
		return nil
	}
	n := int(b[0])
	out := make([]string, 0, n)
	p := 1
	for i := 0; i < n && p < len(b); i++ {
		l := int(b[p])
		p++
		if p+l > len(b) {
			break
		}
		out = append(out, string(b[p:p+l]))
		p += l
	}
	return out
}

// EncodeRelayRequest wraps an inner frame for delivery through a relay.
// Layout: InnerRelay | RelayRequest | target(8) | origin(8) | original inner.
func EncodeRelayRequest(target, origin [8]byte, inner []byte) []byte {
	out := make([]byte, 18, 18+len(inner))
	out[0] = InnerRelay
	out[1] = RelayRequest
	copy(out[2:10], target[:])
	copy(out[10:18], origin[:])
	return append(out, inner...)
}

// EncodeRelayForward wraps an inner frame for the final target. The target
// learns the reverse route from the origin ID and processes the inner frame.
func EncodeRelayForward(origin [8]byte, inner []byte) []byte {
	out := make([]byte, 10, 10+len(inner))
	out[0] = InnerRelay
	out[1] = RelayForward
	copy(out[2:10], origin[:])
	return append(out, inner...)
}

// DecodeRelay parses a relay envelope. For RelayForward the target is zero.
func DecodeRelay(inner []byte) (mode byte, target, origin [8]byte, payload []byte, ok bool) {
	if len(inner) < 10 || inner[0] != InnerRelay {
		return 0, target, origin, nil, false
	}
	mode = inner[1]
	switch mode {
	case RelayRequest:
		if len(inner) < 18 {
			return 0, target, origin, nil, false
		}
		copy(target[:], inner[2:10])
		copy(origin[:], inner[10:18])
		return mode, target, origin, inner[18:], true
	case RelayForward:
		copy(origin[:], inner[2:10])
		return mode, target, origin, inner[10:], true
	default:
		return 0, target, origin, nil, false
	}
}

// PutU32/PutU16 便于内部帧编码。
func PutU32(b []byte, v uint32) { binary.BigEndian.PutUint32(b, v) }
func PutU16(b []byte, v uint16) { binary.BigEndian.PutUint16(b, v) }
func U32(b []byte) uint32       { return binary.BigEndian.Uint32(b) }
func U16(b []byte) uint16       { return binary.BigEndian.Uint16(b) }
