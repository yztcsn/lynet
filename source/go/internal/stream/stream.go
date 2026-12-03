// Package stream 在不可靠的 UDP 通道上实现一个简单的可靠字节流多路复用层，
// 供代理模式下的 TCP 端口转发 / SOCKS5 使用。
package stream

import (
	crand "crypto/rand"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"lynet/internal/proto"
)

// 子帧类型
const (
	subOpen   = 1
	subOpenOK = 2
	subData   = 3
	subAck    = 4
	subFin    = 5
	subRst    = 6
)

const (
	// MaxSeg 单个数据分片的最大字节数
	MaxSeg = 1000
	// WindowSegs 发送窗口（分片数）
	WindowSegs = 64
	// RTO 初始重传超时
	RTO = 400 * time.Millisecond
	// MaxRTO 最大重传超时
	MaxRTO = 5 * time.Second
	// OpenTimeout 建连超时
	OpenTimeout = 10 * time.Second
	// IdleTimeout 空闲回收时间
	IdleTimeout = 3600 * time.Second
)

// ErrClosed 流已关闭。
var ErrClosed = errors.New("lynet: stream closed")

type seg struct {
	seq  uint32
	data []byte
	sent time.Time
}

// Mux 管理一条链路（一个对端）上的所有流。
type Mux struct {
	mu      sync.Mutex
	streams map[uint32]*Stream
	nextID  uint32
	send    func([]byte) error
	dial    func(addr netip.AddrPort) (net.Conn, error)
	stop    chan struct{}
	once    sync.Once
}

// New 创建复用器。send 用于把帧发往对端，dial 用于在本地发起 TCP 连接。
func New(send func([]byte) error, dial func(netip.AddrPort) (net.Conn, error)) *Mux {
	// 本端发起的流用奇数 ID；随机起点使两端同时建流时几乎不会撞号。
	var seed [4]byte
	_, _ = crand.Read(seed[:])
	m := &Mux{
		streams: make(map[uint32]*Stream),
		nextID:  proto.U32(seed[:]) | 1,
		send:    send,
		dial:    dial,
		stop:    make(chan struct{}),
	}
	go m.bg()
	return m
}

// allocIDLocked 分配一个当前未被占用的奇数流 ID。调用方需持有 m.mu。
func (m *Mux) allocIDLocked() uint32 {
	for {
		id := m.nextID
		m.nextID += 2 // 保持奇数；uint32 溢出后回到 1
		if m.nextID == 0 {
			m.nextID = 1
		}
		if _, busy := m.streams[id]; !busy {
			return id
		}
	}
}

// Close 关闭复用器及全部流。
func (m *Mux) Close() {
	m.once.Do(func() { close(m.stop) })
	m.mu.Lock()
	for _, s := range m.streams {
		s.abort(ErrClosed)
	}
	m.streams = make(map[uint32]*Stream)
	m.mu.Unlock()
}

// Open 向对端地址发起一个流（对端会去连接该地址）。
func (m *Mux) Open(addr netip.AddrPort) (*Stream, error) {
	m.mu.Lock()
	id := m.allocIDLocked()
	s := newStream(id, addr, m)
	m.streams[id] = s
	m.mu.Unlock()

	f := make([]byte, 12)
	f[0] = subOpen
	proto.PutU32(f[1:], id)
	a4 := addr.Addr().As4()
	copy(f[5:9], a4[:])
	proto.PutU16(f[9:], addr.Port())
	if err := m.send(f); err != nil {
		m.remove(id)
		return nil, err
	}
	select {
	case err := <-s.openCh:
		if err != nil {
			m.remove(id)
			return nil, err
		}
		return s, nil
	case <-time.After(OpenTimeout):
		s.sendRst()
		m.remove(id)
		return nil, errors.New("lynet: 连接对端超时")
	}
}

func (m *Mux) remove(id uint32) {
	m.mu.Lock()
	delete(m.streams, id)
	m.mu.Unlock()
}

// Handle 处理来自对端的一个流复用帧。
func (m *Mux) Handle(f []byte) {
	if len(f) < 5 {
		return
	}
	sub := f[0]
	id := proto.U32(f[1:5])
	if sub == subOpen {
		if len(f) < 11 {
			return
		}
		var a4 [4]byte
		copy(a4[:], f[5:9])
		addr := netip.AddrPortFrom(netip.AddrFrom4(a4), proto.U16(f[9:11]))
		m.handleOpen(id, addr)
		return
	}
	m.mu.Lock()
	s := m.streams[id]
	m.mu.Unlock()
	if s == nil {
		if sub == subData {
			// 对端还在发数据但本端已回收，回一个 RST 让其结束
			m.sendRst(id)
		}
		return
	}
	s.touch()
	switch sub {
	case subOpenOK:
		s.signalOpen(nil)
	case subData:
		if len(f) < 11 {
			return
		}
		seq := proto.U32(f[5:9])
		n := int(proto.U16(f[9:11]))
		if 11+n > len(f) {
			return
		}
		s.onData(seq, f[11:11+n])
	case subAck:
		if len(f) < 11 {
			return
		}
		s.onAck(proto.U32(f[5:9]), proto.U16(f[9:11]))
	case subFin:
		s.onFin()
	case subRst:
		s.abort(io.EOF)
		m.remove(id)
	}
}

func (m *Mux) handleOpen(id uint32, addr netip.AddrPort) {
	// ID 已被本端发起的流占用时不能覆盖，否则双向同时建流会互相顶掉。
	// 回 RST 让对端结束，由它重试时使用新的 ID。
	m.mu.Lock()
	_, busy := m.streams[id]
	m.mu.Unlock()
	if busy {
		m.sendRst(id)
		return
	}
	conn, err := m.dial(addr)
	if err != nil {
		m.sendRst(id)
		return
	}
	s := newStream(id, addr, m)
	m.mu.Lock()
	if _, busy := m.streams[id]; busy {
		m.mu.Unlock()
		conn.Close()
		m.sendRst(id)
		return
	}
	m.streams[id] = s
	m.mu.Unlock()
	s.signalOpen(nil)
	f := make([]byte, 7)
	f[0] = subOpenOK
	proto.PutU32(f[1:], id)
	proto.PutU16(f[5:], 0)
	if err := m.send(f); err != nil {
		conn.Close()
		s.abort(err)
		m.remove(id)
		return
	}
	s.Pump(conn)
}

func (m *Mux) sendRst(id uint32) {
	f := make([]byte, 5)
	f[0] = subRst
	proto.PutU32(f[1:], id)
	m.send(f)
}

func (m *Mux) bg() {
	retx := time.NewTicker(100 * time.Millisecond)
	gc := time.NewTicker(30 * time.Second)
	defer retx.Stop()
	defer gc.Stop()
	for {
		select {
		case <-m.stop:
			return
		case now := <-retx.C:
			m.mu.Lock()
			list := make([]*Stream, 0, len(m.streams))
			for _, s := range m.streams {
				list = append(list, s)
			}
			m.mu.Unlock()
			for _, s := range list {
				s.retransmit(now)
			}
		case now := <-gc.C:
			m.mu.Lock()
			var dead []uint32
			for id, s := range m.streams {
				if now.Sub(s.lastActive()) > IdleTimeout {
					s.abort(errors.New("lynet: 流空闲超时"))
					dead = append(dead, id)
				}
			}
			for _, id := range dead {
				delete(m.streams, id)
			}
			m.mu.Unlock()
		}
	}
}

// Stream 是一个可靠字节流，实现 io.ReadWriteCloser。
type Stream struct {
	id   uint32
	addr netip.AddrPort
	m    *Mux

	mu     sync.Mutex
	cond   *sync.Cond
	openCh chan error

	opened bool

	unacked     []*seg
	nextSeq     uint32
	peerWnd     int
	writeClosed bool
	rto         time.Duration
	lastXmit    time.Time

	rcvNext   uint32
	ooo       map[uint32][]byte
	rbuf      []byte
	rcvClosed bool
	err       error
	act       time.Time
}

func newStream(id uint32, addr netip.AddrPort, m *Mux) *Stream {
	s := &Stream{
		id:      id,
		addr:    addr,
		m:       m,
		openCh:  make(chan error, 1),
		peerWnd: WindowSegs,
		rto:     RTO,
		ooo:     make(map[uint32][]byte),
		act:     time.Now(),
	}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// Addr 返回目标地址。
func (s *Stream) Addr() netip.AddrPort { return s.addr }

func (s *Stream) touch() {
	s.mu.Lock()
	s.act = time.Now()
	s.mu.Unlock()
}

func (s *Stream) lastActive() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.act
}

func (s *Stream) signalOpen(err error) {
	s.mu.Lock()
	if !s.opened {
		s.opened = true
		s.mu.Unlock()
		s.openCh <- err
		return
	}
	s.mu.Unlock()
}

// Pump 把流和本地 TCP 连接对接起来，并负责关闭。
func (s *Stream) Pump(c net.Conn) {
	go func() {
		_, err := io.Copy(s, c)
		if err != nil {
			s.sendRst()
			s.abort(err)
			c.Close()
			return
		}
		s.CloseWrite()
	}()
	go func() {
		_, _ = io.Copy(c, s)
		c.Close()
		s.Close()
	}()
}

// Read 实现 io.Reader。
func (s *Stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	for len(s.rbuf) == 0 {
		if s.err != nil {
			s.mu.Unlock()
			return 0, s.err
		}
		if s.rcvClosed {
			s.mu.Unlock()
			return 0, io.EOF
		}
		s.cond.Wait()
	}
	n := copy(p, s.rbuf)
	s.rbuf = s.rbuf[n:]
	s.act = time.Now()
	var ack []byte
	if len(s.rbuf) == 0 {
		s.rbuf = nil
		ack = s.ackFrameLocked()
	}
	s.mu.Unlock()
	if ack != nil {
		_ = s.m.send(ack)
	}
	return n, nil
}

// Write 实现 io.Writer。
func (s *Stream) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		s.mu.Lock()
		for s.err == nil && !s.writeClosed && len(s.unacked) >= s.windowLocked() {
			s.cond.Wait()
		}
		if s.err != nil {
			err := s.err
			s.mu.Unlock()
			return total, err
		}
		if s.writeClosed {
			s.mu.Unlock()
			return total, ErrClosed
		}
		n := len(p)
		if n > MaxSeg {
			n = MaxSeg
		}
		data := make([]byte, n)
		copy(data, p[:n])
		now := time.Now()
		s.unacked = append(s.unacked, &seg{seq: s.nextSeq, data: data, sent: now})
		s.nextSeq += uint32(n)
		s.act = now
		s.mu.Unlock()

		if err := s.m.send(encodeData(s.id, s.nextSeq-uint32(n), data)); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (s *Stream) windowLocked() int {
	if s.peerWnd <= 0 {
		return WindowSegs
	}
	if s.peerWnd > WindowSegs {
		return WindowSegs
	}
	return s.peerWnd
}

// CloseWrite 发送 FIN，表示本端不再发送数据。
func (s *Stream) CloseWrite() {
	s.mu.Lock()
	if s.writeClosed {
		s.mu.Unlock()
		return
	}
	s.writeClosed = true
	s.mu.Unlock()
	f := make([]byte, 5)
	f[0] = subFin
	proto.PutU32(f[1:], s.id)
	s.m.send(f)
}

// Close 关闭流。
func (s *Stream) Close() error {
	s.CloseWrite()
	s.mu.Lock()
	s.abortLocked(ErrClosed)
	s.mu.Unlock()
	s.m.remove(s.id)
	return nil
}

func (s *Stream) abort(err error) {
	s.mu.Lock()
	s.abortLocked(err)
	s.mu.Unlock()
}

func (s *Stream) abortLocked(err error) {
	if s.err == nil {
		s.err = err
	}
	s.rcvClosed = true
	s.writeClosed = true
	s.cond.Broadcast()
}

func (s *Stream) sendRst() {
	f := make([]byte, 5)
	f[0] = subRst
	proto.PutU32(f[1:], s.id)
	_ = s.m.send(f)
}

func (s *Stream) onData(seq uint32, data []byte) {
	s.mu.Lock()
	if seq == s.rcvNext {
		s.rbuf = append(s.rbuf, data...)
		s.rcvNext += uint32(len(data))
		for {
			d, ok := s.ooo[s.rcvNext]
			if !ok {
				break
			}
			delete(s.ooo, s.rcvNext)
			s.rbuf = append(s.rbuf, d...)
			s.rcvNext += uint32(len(d))
		}
	} else if int32(seq-s.rcvNext) > 0 {
		if len(s.ooo) < 2048 {
			if _, ok := s.ooo[seq]; !ok {
				cp := make([]byte, len(data))
				copy(cp, data)
				s.ooo[seq] = cp
			}
		}
	}
	s.act = time.Now()
	s.cond.Broadcast()
	ack := s.ackFrameLocked()
	s.mu.Unlock()
	_ = s.m.send(ack)
}

// ackFrameLocked 构造 ACK 帧；调用方需持有 s.mu，发送必须在解锁后进行。
func (s *Stream) ackFrameLocked() []byte {
	wnd := WindowSegs
	if len(s.rbuf) > 512*1024 {
		wnd = 4
	}
	f := make([]byte, 11)
	f[0] = subAck
	proto.PutU32(f[1:], s.id)
	proto.PutU32(f[5:], s.rcvNext)
	proto.PutU16(f[9:], uint16(wnd))
	return f
}

func (s *Stream) onAck(ack uint32, wnd uint16) {
	s.mu.Lock()
	keep := s.unacked[:0]
	for _, sg := range s.unacked {
		if sg.seq+uint32(len(sg.data)) > ack {
			keep = append(keep, sg)
		}
	}
	s.unacked = keep
	if wnd > 0 {
		s.peerWnd = int(wnd)
	}
	s.rto = RTO
	if len(s.unacked) == 0 {
		s.lastXmit = time.Time{}
	} else {
		s.unacked[0].sent = time.Now()
	}
	s.act = time.Now()
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *Stream) onFin() {
	s.mu.Lock()
	s.rcvClosed = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *Stream) retransmit(now time.Time) {
	s.mu.Lock()
	if len(s.unacked) == 0 || s.err != nil {
		s.mu.Unlock()
		return
	}
	if now.Sub(s.unacked[0].sent) < s.rto {
		s.mu.Unlock()
		return
	}
	pending := make([]*seg, len(s.unacked))
	copy(pending, s.unacked)
	s.rto *= 2
	if s.rto > MaxRTO {
		s.rto = MaxRTO
	}
	for _, sg := range pending {
		sg.sent = now
	}
	s.mu.Unlock()
	for _, sg := range pending {
		if err := s.m.send(encodeData(s.id, sg.seq, sg.data)); err != nil {
			return
		}
	}
}

func encodeData(id, seq uint32, data []byte) []byte {
	f := make([]byte, 11+len(data))
	f[0] = subData
	proto.PutU32(f[1:], id)
	proto.PutU32(f[5:], seq)
	proto.PutU16(f[9:], uint16(len(data)))
	copy(f[11:], data)
	return f
}
