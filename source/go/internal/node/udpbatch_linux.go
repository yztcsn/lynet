//go:build linux && amd64

package node

// 本文件只在 linux/amd64 上编译：用 recvmmsg/sendmmsg 把 UDP 数据面的
// 系统调用合并成批量，降低高 pps 下的用户态/内核态切换开销。
//
// 设计约束（务必保持）：
//  1. 协议字节格式、加解密、打洞时序一律不变；本文件只改"一次 syscall
//     读写几个包"，不改任何包的内容与发送顺序。
//  2. 只优化数据面。控制面（注册/同步/打洞保活）仍走原来的单包路径。
//  3. 通过 net.Conn.SyscallConn().Read 回调执行 recvmmsg，与 Go netpoll
//     正确协作（fd 可读时才回调），不做忙轮询、不丢事件。
//  4. 每个收包协程/每次批量发送使用独立缓冲区，避免任何共享数据竞争。

import (
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// udpBatchCount 是单次 recvmmsg 最多读取的包数。16 足以在高 pps 下
	// 显著减少系统调用，又不至于让单批处理的延迟抖动过大。
	udpBatchCount = 16
	// udpBatchBufSize 取 UDP 理论最大载荷，保证任何合法包都不会被截断。
	udpBatchBufSize = 65536
	// sockaddrStorageSize 是 Linux sockaddr_storage 的字节数。
	sockaddrStorageSize = 128
	// sysSendmmsg 是 linux/amd64 的 __NR_sendmmsg。Go 标准库 syscall 包
	// 只导出了 SYS_RECVMMSG，没有导出 SYS_SENDMMSG，这里显式给出系统调用号。
	sysSendmmsg = 307
)

// rawMmsghdr 与内核 struct mmsghdr 内存布局一致（amd64）：
//
//	struct mmsghdr {
//	    struct msghdr msg_hdr;  // 56 bytes
//	    unsigned int  msg_len;  // 4 bytes
//	};                          // 对齐到 8 字节，共 64 字节
type rawMmsghdr struct {
	hdr syscall.Msghdr
	len uint32
	_   [4]byte
}

// recvState 是单个收包协程独占的批量接收缓冲。
type recvState struct {
	msgs  [udpBatchCount]rawMmsghdr
	iovs  [udpBatchCount]syscall.Iovec
	names [udpBatchCount][sockaddrStorageSize]byte
	data  [udpBatchCount][]byte
}

func newRecvState() *recvState {
	s := &recvState{}
	for i := range s.data {
		s.data[i] = make([]byte, udpBatchBufSize)
		s.iovs[i].Base = &s.data[i][0]
		s.iovs[i].Len = udpBatchBufSize
		s.msgs[i].hdr.Name = &s.names[i][0]
		s.msgs[i].hdr.Namelen = sockaddrStorageSize
		s.msgs[i].hdr.Iov = &s.iovs[i]
		s.msgs[i].hdr.Iovlen = 1
	}
	return s
}

// readUDPLoop 持续从 conn 读包，对每个包同步调用 fn（pkt 只在回调期间有效）。
// stop 关闭后返回；onErr 在读取异常时回调（由调用方决定是否重试/打日志）。
func readUDPLoop(conn *net.UDPConn, stop <-chan struct{}, onErr func(error), fn func(pkt []byte, addr netip.AddrPort)) {
	raw, err := conn.SyscallConn()
	if err != nil {
		// SyscallConn 理论上不会失败；万一失败退回单包路径，保证不中断组网。
		readUDPLoopFallback(conn, stop, onErr, fn)
		return
	}
	st := newRecvState()
	for {
		select {
		case <-stop:
			return
		default:
		}

		var callErr error
		readErr := raw.Read(func(fd uintptr) bool {
			for i := range st.msgs {
				st.msgs[i].hdr.Namelen = sockaddrStorageSize
				st.msgs[i].len = 0
			}
			n, _, errno := syscall.Syscall6(
				syscall.SYS_RECVMMSG, fd,
				uintptr(unsafe.Pointer(&st.msgs[0])),
				uintptr(udpBatchCount), 0, 0, 0,
			)
			if errno != 0 {
				// EAGAIN/EWOULDBLOCK/EINTR：本次没有取到数据，让 netpoll 继续等。
				if errno == syscall.EAGAIN || errno == syscall.EWOULDBLOCK || errno == syscall.EINTR {
					return false
				}
				callErr = errno
				return true
			}
			cnt := int(n)
			for i := 0; i < cnt; i++ {
				addr := sockaddrToAddrPort(st.names[i][:], st.msgs[i].hdr.Namelen)
				fn(st.data[i][:st.msgs[i].len], addr)
			}
			return true
		})
		if readErr != nil {
			callErr = readErr
		}
		if callErr != nil {
			select {
			case <-stop:
				return
			default:
			}
			if onErr != nil {
				onErr(callErr)
			}
		}
	}
}

// recvState 用不到下面的 fallback（在 other 文件里定义同签名函数），
// 这里给出 linux 版本，保证本文件自包含。
func readUDPLoopFallback(conn *net.UDPConn, stop <-chan struct{}, onErr func(error), fn func(pkt []byte, addr netip.AddrPort)) {
	buf := make([]byte, udpBatchBufSize)
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, addr, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			select {
			case <-stop:
				return
			default:
			}
			if onErr != nil {
				onErr(err)
			}
			continue
		}
		fn(buf[:n], addr)
	}
}

// sockaddrToAddrPort 从内核填充的 sockaddr_storage 解析出来源地址端口。
func sockaddrToAddrPort(raw []byte, n uint32) netip.AddrPort {
	if int(n) < 4 || len(raw) < 4 {
		return netip.AddrPort{}
	}
	family := binary.LittleEndian.Uint16(raw[0:2])
	port := binary.BigEndian.Uint16(raw[2:4])
	switch family {
	case syscall.AF_INET:
		if int(n) < 8 || len(raw) < 8 {
			return netip.AddrPort{}
		}
		var a4 [4]byte
		copy(a4[:], raw[4:8])
		return netip.AddrPortFrom(netip.AddrFrom4(a4), port)
	case syscall.AF_INET6:
		if int(n) < 24 || len(raw) < 24 {
			return netip.AddrPort{}
		}
		var a16 [16]byte
		copy(a16[:], raw[8:24])
		return netip.AddrPortFrom(netip.AddrFrom16(a16), port)
	}
	return netip.AddrPort{}
}

// sendState 是一次批量发送独占的缓冲，用池复用避免并发竞争与反复分配。
type sendState struct {
	msgs  [udpBatchCount]rawMmsghdr
	iovs  [udpBatchCount]syscall.Iovec
	names [udpBatchCount][sockaddrStorageSize]byte
}

var sendStatePool = sync.Pool{New: func() any { return new(sendState) }}

// fillSockaddr 把一个 AddrPort 写进 sockaddr_in/6，返回实际字节数。
func fillSockaddr(b []byte, ap netip.AddrPort) int {
	if ap.Addr().Is4In6() {
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	if ap.Addr().Is4() {
		a := ap.Addr().As4()
		binary.LittleEndian.PutUint16(b[0:2], uint16(syscall.AF_INET))
		binary.BigEndian.PutUint16(b[2:4], ap.Port())
		copy(b[4:8], a[:])
		return 16
	}
	a := ap.Addr().As16()
	binary.LittleEndian.PutUint16(b[0:2], uint16(syscall.AF_INET6))
	binary.BigEndian.PutUint16(b[2:4], ap.Port())
	copy(b[8:24], a[:])
	return 28
}

// writeUDPBatch 用一次 sendmmsg 把同一个 pkt 发给 dsts 中的前 min(len,16) 个地址。
// 返回实际成功入队的报文数。调用方负责保证 dsts 已过滤掉虚拟/overlay 网段。
func writeUDPBatch(conn *net.UDPConn, pkt []byte, dsts []netip.AddrPort) (int, error) {
	if len(pkt) == 0 || len(dsts) == 0 {
		return 0, nil
	}
	st := sendStatePool.Get().(*sendState)
	defer sendStatePool.Put(st)

	n := len(dsts)
	if n > udpBatchCount {
		n = udpBatchCount
	}
	for i := 0; i < n; i++ {
		sl := fillSockaddr(st.names[i][:], dsts[i])
		st.iovs[i].Base = &pkt[0]
		st.iovs[i].Len = uint64(len(pkt))
		st.msgs[i].hdr.Name = &st.names[i][0]
		st.msgs[i].hdr.Namelen = uint32(sl)
		st.msgs[i].hdr.Iov = &st.iovs[i]
		st.msgs[i].hdr.Iovlen = 1
		st.msgs[i].len = uint32(len(pkt))
	}

	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var sent int
	var callErr error
	werr := raw.Write(func(fd uintptr) bool {
		r, _, errno := syscall.Syscall6(
			sysSendmmsg, fd,
			uintptr(unsafe.Pointer(&st.msgs[0])),
			uintptr(n), 0, 0, 0,
		)
		if errno != 0 {
			if errno == syscall.EAGAIN || errno == syscall.EWOULDBLOCK || errno == syscall.EINTR {
				return false
			}
			callErr = errno
			return true
		}
		sent = int(r)
		return true
	})
	if werr != nil {
		callErr = werr
	}
	return sent, callErr
}
