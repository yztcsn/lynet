package main

import (
	"encoding/hex"
	"io"
	"log"
	"net"
	"net/netip"
	"testing"
	"time"

	"lynet/internal/proto"
)

// TestForwardRelay verifies the server forwards an authenticated upstream frame
// to the target's observed address as a downstream envelope, without decrypting.
func TestForwardRelay(t *testing.T) {
	// Target's fake UDP listener.
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)

	// The server's own UDP socket (we only write to it via forwardRelay).
	srvConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	token := "secret-token"
	now := time.Now().Unix()
	s := &server{
		st: &state{
			Nodes: map[string]*nodeState{
				originID: {ID: originID, Token: token, LastSeen: now},
				targetID: {ID: targetID, LastSeen: now,
					Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
			},
			Relays: map[string]string{targetID: proto.ServerRelayIDHex},
		},
		lg: log.New(io.Discard, "", 0),
	}

	// Build an upstream frame: LYR 1 | target(8) | origin(8) | toklen | token | opaque frame.
	opaqueFrame := []byte{proto.Magic0, proto.Magic1, proto.Version, proto.TypeData, 0xAA, 0xBB, 0xCC}
	up := make([]byte, 0, proto.RelayUpHeadLen+len(token)+len(opaqueFrame))
	up = append(up, proto.RelayUp0, proto.RelayUp1, proto.RelayUp2, proto.RelayEnvVer)
	up = append(up, []byte{8, 7, 6, 5, 4, 3, 2, 1}...)
	up = append(up, []byte{1, 2, 3, 4, 5, 6, 7, 8}...)
	up = append(up, byte(len(token)))
	up = append(up, token...)
	up = append(up, opaqueFrame...)

	s.forwardRelay(srvConn, up, false)

	buf := make([]byte, 65536)
	targetConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := targetConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("target did not receive relayed frame: %v", err)
	}
	got := buf[:n]
	if got[0] != proto.RelayDown0 || got[1] != proto.RelayDown1 || got[2] != proto.RelayDown2 || got[3] != proto.RelayEnvVer {
		t.Fatalf("bad downstream magic: %x", got[:4])
	}
	var downOrigin [8]byte
	copy(downOrigin[:], got[4:12])
	if hex.EncodeToString(downOrigin[:]) != originID {
		t.Fatalf("origin mismatch: %s", hex.EncodeToString(downOrigin[:]))
	}
	frame := got[proto.RelayDownHeadLen:]
	if string(frame) != string(opaqueFrame) {
		t.Fatalf("frame mismatch: %x vs %x", frame, opaqueFrame)
	}
}

// TestForwardRelayRejectsBadToken verifies a wrong token is not forwarded.
func TestForwardRelayRejectsBadToken(t *testing.T) {
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)
	srvConn, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	now := time.Now().Unix()
	s := &server{st: &state{
		Nodes: map[string]*nodeState{
			originID: {ID: originID, Token: "right", LastSeen: now},
			targetID: {ID: targetID, LastSeen: now,
				Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
		},
		Relays: map[string]string{targetID: proto.ServerRelayIDHex},
	}}
	up := make([]byte, 0, proto.RelayUpHeadLen+5+1)
	up = append(up, proto.RelayUp0, proto.RelayUp1, proto.RelayUp2, proto.RelayEnvVer)
	up = append(up, []byte{8, 7, 6, 5, 4, 3, 2, 1}...)
	up = append(up, []byte{1, 2, 3, 4, 5, 6, 7, 8}...)
	up = append(up, 5)
	up = append(up, []byte("wrong")...)
	up = append(up, 0xAA)
	s.forwardRelay(srvConn, up, false)

	targetConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 1024)
	if _, err := targetConn.Read(buf); err == nil {
		t.Fatal("frame with bad token was forwarded")
	}
}

// buildTestRelayUp builds a minimal LYR upstream frame for the tests below.
func buildTestRelayUp(token string) []byte {
	up := make([]byte, 0, proto.RelayUpHeadLen+len(token)+1)
	up = append(up, proto.RelayUp0, proto.RelayUp1, proto.RelayUp2, proto.RelayEnvVer)
	up = append(up, []byte{8, 7, 6, 5, 4, 3, 2, 1}...)
	up = append(up, []byte{1, 2, 3, 4, 5, 6, 7, 8}...)
	up = append(up, byte(len(token)))
	up = append(up, token...)
	up = append(up, 0xAA)
	return up
}

// TestForwardRelayRejectsClearedRelay verifies that once the admin clears the
// relay ("直连"), a stale client frame is dropped immediately even though the
// origin token is valid and both nodes are online.
func TestForwardRelayRejectsClearedRelay(t *testing.T) {
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)
	srvConn, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	now := time.Now().Unix()
	s := &server{st: &state{Nodes: map[string]*nodeState{
		originID: {ID: originID, Token: "right", LastSeen: now},
		targetID: {ID: targetID, LastSeen: now,
			Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
	}}} // no Relays, default switch off

	s.forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 1024)
	if _, err := targetConn.Read(buf); err == nil {
		t.Fatal("frame was forwarded after relay was cleared")
	}
}

// TestForwardRelayAllowedByDefault verifies the global default switch still
// authorizes relaying when no explicit client relay is configured.
func TestForwardRelayAllowedByDefault(t *testing.T) {
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)
	srvConn, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	now := time.Now().Unix()
	s := &server{st: &state{
		Nodes: map[string]*nodeState{
			originID: {ID: originID, Token: "right", LastSeen: now},
			targetID: {ID: targetID, LastSeen: now,
				Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
		},
		DefaultServerRelay: true,
	}}

	s.forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	if _, err := targetConn.Read(buf); err != nil {
		t.Fatalf("default server relay did not forward: %v", err)
	}
}

// TestForwardRelayRejectsClientRelay verifies a targeted client relay wins over
// the server path: the server must not forward LYR in that case.
func TestForwardRelayRejectsClientRelay(t *testing.T) {
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)
	srvConn, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	now := time.Now().Unix()
	s := &server{st: &state{
		Nodes: map[string]*nodeState{
			originID: {ID: originID, Token: "right", LastSeen: now},
			targetID: {ID: targetID, LastSeen: now,
				Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
		},
		Relays: map[string]string{targetID: "0011223344556677"},
	}}

	s.forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 1024)
	if _, err := targetConn.Read(buf); err == nil {
		t.Fatal("frame was forwarded while a client relay was configured")
	}
}

// TestForwardRelayAllowedByOriginConfig verifies that selecting the server
// relay on one endpoint also authorizes the reverse direction, which clients
// learn from the first relayed packet.
func TestForwardRelayAllowedByOriginConfig(t *testing.T) {
	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer targetConn.Close()
	targetAddr := targetConn.LocalAddr().(*net.UDPAddr)
	srvConn, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srvConn.Close()

	originID := hex.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	targetID := hex.EncodeToString([]byte{8, 7, 6, 5, 4, 3, 2, 1})
	now := time.Now().Unix()
	s := &server{st: &state{
		Nodes: map[string]*nodeState{
			originID: {ID: originID, Token: "right", LastSeen: now},
			targetID: {ID: targetID, LastSeen: now,
				Observed: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(targetAddr.Port)).String()},
		},
		Relays: map[string]string{originID: proto.ServerRelayIDHex},
	}}

	s.forwardRelay(srvConn, buildTestRelayUp("right"), false)
	targetConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	if _, err := targetConn.Read(buf); err != nil {
		t.Fatalf("reverse server relay was not forwarded: %v", err)
	}
}
