// Package socks5 is a local SOCKS5 server for tests: CONNECT and UDP
// ASSOCIATE, optional username/password, and switches to make it fail
// the ways a real proxy fails (04 §6.5, 06 M4: closed, wrong password,
// no UDP).
package socks5

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
)

// Server is a running test proxy on 127.0.0.1.
type Server struct {
	User, Pass string
	// NoUDP answers UDP ASSOCIATE with "command not supported".
	NoUDP atomic.Bool
	// RelayIP, when set, is reported as the relay address instead of
	// 127.0.0.1 (the relay still listens on 127.0.0.1).
	RelayIP atomic.Pointer[netip.Addr]
	// DropUDP makes the relay swallow datagrams.
	DropUDP atomic.Bool
	// Mute accepts connections and never answers (a proxy that hangs).
	Mute atomic.Bool

	ln     net.Listener
	mu     sync.Mutex
	conns  map[net.Conn]bool
	closed bool
}

// Start listens on 127.0.0.1 on a free port (or on addr when not empty).
func Start(user, pass, addr string) (*Server, error) {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{User: user, Pass: pass, ln: ln, conns: map[net.Conn]bool{}}
	go s.serve()
	return s, nil
}

// Addr is host:port.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Port is the listening port.
func (s *Server) Port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// Close stops the server and drops its connections.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.ln.Close()
}

func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		c.Close()
		return false
	}
	s.conns[c] = true
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	c.Close()
}

func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		if !s.track(c) {
			continue
		}
		go func() {
			defer s.untrack(c)
			_ = s.handle(c)
		}()
	}
}

func (s *Server) handle(c net.Conn) error {
	if s.Mute.Load() {
		_, _ = io.Copy(io.Discard, c) // until the client gives up
		return nil
	}
	var h [2]byte
	if _, err := io.ReadFull(c, h[:]); err != nil || h[0] != 5 {
		return errors.New("bad greeting")
	}
	methods := make([]byte, h[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return err
	}
	want := byte(0)
	if s.User != "" {
		want = 2
	}
	found := false
	for _, m := range methods {
		found = found || m == want
	}
	if !found {
		_, _ = c.Write([]byte{5, 0xFF})
		return errors.New("no method")
	}
	if _, err := c.Write([]byte{5, want}); err != nil {
		return err
	}
	if want == 2 {
		var v [2]byte
		if _, err := io.ReadFull(c, v[:]); err != nil {
			return err
		}
		u := make([]byte, v[1])
		if _, err := io.ReadFull(c, u); err != nil {
			return err
		}
		var pl [1]byte
		if _, err := io.ReadFull(c, pl[:]); err != nil {
			return err
		}
		p := make([]byte, pl[0])
		if _, err := io.ReadFull(c, p); err != nil {
			return err
		}
		if string(u) != s.User || string(p) != s.Pass {
			_, _ = c.Write([]byte{1, 1})
			return errors.New("auth")
		}
		if _, err := c.Write([]byte{1, 0}); err != nil {
			return err
		}
	}
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil {
		return err
	}
	target, err := readAddr(c, req[3])
	if err != nil {
		return err
	}
	switch req[1] {
	case 1:
		up, err := net.Dial("tcp", target)
		if err != nil {
			_, _ = c.Write(reply(5, netip.AddrPort{}))
			return err
		}
		defer up.Close()
		if _, err := c.Write(reply(0, netip.MustParseAddrPort("0.0.0.0:0"))); err != nil {
			return err
		}
		go func() { _, _ = io.Copy(up, c); up.Close() }()
		_, _ = io.Copy(c, up)
		return nil
	case 3:
		if s.NoUDP.Load() {
			_, _ = c.Write(reply(7, netip.AddrPort{}))
			return nil
		}
		pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return err
		}
		defer pc.Close()
		ap := pc.LocalAddr().(*net.UDPAddr).AddrPort()
		if ip := s.RelayIP.Load(); ip != nil {
			ap = netip.AddrPortFrom(*ip, ap.Port())
		}
		if _, err := c.Write(reply(0, ap)); err != nil {
			return err
		}
		go s.relay(pc)
		_, _ = io.Copy(io.Discard, c) // the association lives as long as the control connection
		return nil
	}
	_, _ = c.Write(reply(7, netip.AddrPort{}))
	return nil
}

func (s *Server) relay(pc *net.UDPConn) {
	buf := make([]byte, 65535)
	for {
		n, from, err := pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if s.DropUDP.Load() || n < 4 {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		go func() {
			hdrLen, target, err := parseUDPHeader(pkt)
			if err != nil {
				return
			}
			up, err := net.Dial("udp", target)
			if err != nil {
				return
			}
			defer up.Close()
			if _, err := up.Write(pkt[hdrLen:]); err != nil {
				return
			}
			resp := make([]byte, 65535)
			m, err := up.Read(resp)
			if err != nil {
				return
			}
			_, _ = pc.WriteToUDPAddrPort(append(append([]byte(nil), pkt[:hdrLen]...), resp[:m]...), from)
		}()
	}
}

func parseUDPHeader(b []byte) (int, string, error) {
	if len(b) < 4 {
		return 0, "", errors.New("short")
	}
	switch b[3] {
	case 1:
		if len(b) < 10 {
			return 0, "", errors.New("short")
		}
		ip := netip.AddrFrom4([4]byte(b[4:8]))
		return 10, netip.AddrPortFrom(ip, binary.BigEndian.Uint16(b[8:10])).String(), nil
	case 3:
		n := int(b[4])
		if len(b) < 5+n+2 {
			return 0, "", errors.New("short")
		}
		return 5 + n + 2, net.JoinHostPort(string(b[5:5+n]), strconv.Itoa(int(binary.BigEndian.Uint16(b[5+n:])))), nil
	}
	return 0, "", errors.New("address type")
}

func readAddr(r io.Reader, atyp byte) (string, error) {
	var host string
	switch atyp {
	case 1:
		var a [4]byte
		if _, err := io.ReadFull(r, a[:]); err != nil {
			return "", err
		}
		host = netip.AddrFrom4(a).String()
	case 3:
		var n [1]byte
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return "", err
		}
		b := make([]byte, n[0])
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		host = string(b)
	default:
		return "", errors.New("address type")
	}
	var p [2]byte
	if _, err := io.ReadFull(r, p[:]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(p[:])))), nil
}

func reply(code byte, ap netip.AddrPort) []byte {
	b := []byte{5, code, 0, 1}
	a := ap.Addr()
	if !a.IsValid() {
		a = netip.IPv4Unspecified()
	}
	b = append(b, a.AsSlice()...)
	return binary.BigEndian.AppendUint16(b, ap.Port())
}
