package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"
)

// A small SOCKS5 client (RFC 1928, RFC 1929) whose errors say which part
// failed, so the self-check can tell "cannot reach the proxy" from "the
// proxy refused the credentials" (04 §6.5).

// Failure kinds of a SOCKS5 exchange.
const (
	socksConnect = "connect" // TCP connection to the proxy failed
	socksAuth    = "auth"    // no acceptable method, or credentials refused
	socksProto   = "proto"   // garbage or a dropped connection mid-exchange
	socksReply   = "reply"   // the request was answered with an error code
)

type socksError struct {
	kind string
	rep  byte
	err  error
}

func (e *socksError) Error() string {
	if e.kind == socksReply {
		return fmt.Sprintf("socks5: request failed with code %d", e.rep)
	}
	if e.err != nil {
		return "socks5 " + e.kind + ": " + e.err.Error()
	}
	return "socks5 " + e.kind
}

func socksKind(err error) string {
	var se *socksError
	if errors.As(err, &se) {
		return se.kind
	}
	return socksProto
}

const (
	cmdConnect      = 1
	cmdUDPAssociate = 3
	repNotAllowed   = 2
	repCmdUnsupport = 7
)

type socksClient struct {
	proxy    string // host:port
	user     string
	pass     string
	timeout  time.Duration
	dialOver func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (c *socksClient) dial(ctx context.Context) (net.Conn, error) {
	d := c.dialOver
	if d == nil {
		nd := &net.Dialer{Timeout: c.timeout}
		d = nd.DialContext
	}
	conn, err := d(ctx, "tcp", c.proxy)
	if err != nil {
		return nil, &socksError{kind: socksConnect, err: err}
	}
	_ = conn.SetDeadline(until(ctx, c.timeout))
	return conn, nil
}

// handshake connects and authenticates; the returned connection is ready
// for a request.
func (c *socksClient) handshake(ctx context.Context) (net.Conn, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	method := byte(0x00)
	if c.user != "" {
		method = 0x02
	}
	if _, err := conn.Write([]byte{5, 1, method}); err != nil {
		conn.Close()
		return nil, &socksError{kind: socksProto, err: err}
	}
	var r [2]byte
	if _, err := io.ReadFull(conn, r[:]); err != nil {
		conn.Close()
		return nil, &socksError{kind: socksProto, err: err}
	}
	if r[0] != 5 {
		conn.Close()
		return nil, &socksError{kind: socksProto, err: errors.New("not a SOCKS5 server")}
	}
	if r[1] == 0xFF || r[1] != method {
		conn.Close()
		return nil, &socksError{kind: socksAuth, err: errors.New("no acceptable authentication method")}
	}
	if method == 0x02 {
		msg := []byte{1, byte(len(c.user))}
		msg = append(msg, c.user...)
		msg = append(msg, byte(len(c.pass)))
		msg = append(msg, c.pass...)
		if _, err := conn.Write(msg); err != nil {
			conn.Close()
			return nil, &socksError{kind: socksProto, err: err}
		}
		if _, err := io.ReadFull(conn, r[:]); err != nil {
			// Some servers close the connection instead of answering.
			conn.Close()
			return nil, &socksError{kind: socksAuth, err: errors.New("connection closed after authentication")}
		}
		if r[1] != 0 {
			conn.Close()
			return nil, &socksError{kind: socksAuth, err: errors.New("credentials refused")}
		}
	}
	return conn, nil
}

func encodeAddr(hostport string) ([]byte, error) {
	host, ps, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port < 0 || port > 65535 {
		return nil, fmt.Errorf("bad port in %q", hostport)
	}
	var b []byte
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is4() {
		b = append([]byte{1}, ip.AsSlice()...)
	} else {
		if len(host) > 255 {
			return nil, errors.New("host name too long")
		}
		b = append([]byte{3, byte(len(host))}, host...)
	}
	return binary.BigEndian.AppendUint16(b, uint16(port)), nil
}

// request sends a command and reads the reply's bound address.
func request(conn net.Conn, cmd byte, target string) (netip.AddrPort, error) {
	addr, err := encodeAddr(target)
	if err != nil {
		return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
	}
	if _, err := conn.Write(append([]byte{5, cmd, 0}, addr...)); err != nil {
		return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
	}
	var h [4]byte
	if _, err := io.ReadFull(conn, h[:]); err != nil {
		return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
	}
	if h[0] != 5 {
		return netip.AddrPort{}, &socksError{kind: socksProto, err: errors.New("bad reply version")}
	}
	if h[1] != 0 {
		return netip.AddrPort{}, &socksError{kind: socksReply, rep: h[1]}
	}
	var ip netip.Addr
	switch h[3] {
	case 1:
		var a [4]byte
		if _, err := io.ReadFull(conn, a[:]); err != nil {
			return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
		}
		ip = netip.AddrFrom4(a)
	case 4:
		var a [16]byte
		if _, err := io.ReadFull(conn, a[:]); err != nil {
			return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
		}
		ip = netip.AddrFrom16(a)
	case 3:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
		}
		if _, err := io.ReadFull(conn, make([]byte, n[0])); err != nil {
			return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
		}
	default:
		return netip.AddrPort{}, &socksError{kind: socksProto, err: errors.New("bad address type")}
	}
	var p [2]byte
	if _, err := io.ReadFull(conn, p[:]); err != nil {
		return netip.AddrPort{}, &socksError{kind: socksProto, err: err}
	}
	return netip.AddrPortFrom(ip, binary.BigEndian.Uint16(p[:])), nil
}

// connect opens a TCP connection to target through the proxy.
func (c *socksClient) connect(ctx context.Context, target string) (net.Conn, error) {
	conn, err := c.handshake(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := request(conn, cmdConnect, target); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// udpAssociate asks for a UDP relay. The control connection must stay
// open while the relay is used.
func (c *socksClient) udpAssociate(ctx context.Context) (net.Conn, netip.AddrPort, error) {
	conn, err := c.handshake(ctx)
	if err != nil {
		return nil, netip.AddrPort{}, err
	}
	relay, err := request(conn, cmdUDPAssociate, "0.0.0.0:0")
	if err != nil {
		conn.Close()
		return nil, netip.AddrPort{}, err
	}
	return conn, relay, nil
}

// udpPacket wraps a payload for the relay (RFC 1928 §7).
func udpPacket(target string, payload []byte) ([]byte, error) {
	addr, err := encodeAddr(target)
	if err != nil {
		return nil, err
	}
	return append(append([]byte{0, 0, 0}, addr...), payload...), nil
}

// udpPayload strips the relay header from a reply.
func udpPayload(b []byte) ([]byte, error) {
	if len(b) < 4 || b[2] != 0 {
		return nil, errors.New("bad relay packet")
	}
	n := 0
	switch b[3] {
	case 1:
		n = 4 + 4 + 2
	case 4:
		n = 4 + 16 + 2
	case 3:
		if len(b) < 5 {
			return nil, errors.New("bad relay packet")
		}
		n = 4 + 1 + int(b[4]) + 2
	default:
		return nil, errors.New("bad relay packet")
	}
	if len(b) < n {
		return nil, errors.New("short relay packet")
	}
	return b[n:], nil
}
