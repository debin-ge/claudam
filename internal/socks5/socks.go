// Package socks5 implements the SOCKS5 checks shared by the gateway and the proxy pool.
package socks5

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// A small SOCKS5 client (RFC 1928, RFC 1929) whose errors say which part
// failed, so the self-check can tell "cannot reach the proxy" from "the
// proxy refused the credentials" (04 §6.5).

// Failure kinds of a SOCKS5 exchange.
const (
	Dial     = "connect" // TCP connection to the proxy failed
	Auth     = "auth"    // no acceptable method, or credentials refused
	Protocol = "proto"   // garbage or a dropped connection mid-exchange
	Reply    = "reply"   // the request was answered with an error code
)

type socksError struct {
	kind string
	rep  byte
	err  error
}

func (e *socksError) Error() string {
	if e.kind == Reply {
		return fmt.Sprintf("socks5: request failed with code %d", e.rep)
	}
	if e.err != nil {
		return "socks5 " + e.kind + ": " + e.err.Error()
	}
	return "socks5 " + e.kind
}

// Kind classifies a handshake or request failure.
func Kind(err error) string {
	var se *socksError
	if errors.As(err, &se) {
		return se.kind
	}
	return Protocol
}

const (
	cmdConnect      = 1
	cmdUDPAssociate = 3
)

// EgressTargets are the two independent exit address checks (04 §6.5).
func EgressTargets() [2]string {
	return [2]string{"https://1.1.1.1/cdn-cgi/trace", "https://checkip.amazonaws.com/"}
}

// New constructs a client for one proxy. An empty user selects no authentication.
func New(proxy, user, pass string, timeout time.Duration) *Client {
	return &Client{proxy: proxy, user: user, pass: pass, timeout: timeout}
}

// Client speaks SOCKS5 over TCP.
type Client struct {
	proxy   string // host:port
	user    string
	pass    string
	timeout time.Duration
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	d := &net.Dialer{Timeout: c.timeout}
	conn, err := d.DialContext(ctx, "tcp", c.proxy)
	if err != nil {
		return nil, &socksError{kind: Dial, err: err}
	}
	_ = conn.SetDeadline(Deadline(ctx, c.timeout))
	return conn, nil
}

// Handshake connects and authenticates; the returned connection is ready
// for a request.
func (c *Client) Handshake(ctx context.Context) (net.Conn, error) {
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
		return nil, &socksError{kind: Protocol, err: err}
	}
	var r [2]byte
	if _, err := io.ReadFull(conn, r[:]); err != nil {
		conn.Close()
		return nil, &socksError{kind: Protocol, err: err}
	}
	if r[0] != 5 {
		conn.Close()
		return nil, &socksError{kind: Protocol, err: errors.New("not a SOCKS5 server")}
	}
	if r[1] == 0xFF || r[1] != method {
		conn.Close()
		return nil, &socksError{kind: Auth, err: errors.New("no acceptable authentication method")}
	}
	if method == 0x02 {
		msg := []byte{1, byte(len(c.user))}
		msg = append(msg, c.user...)
		msg = append(msg, byte(len(c.pass)))
		msg = append(msg, c.pass...)
		if _, err := conn.Write(msg); err != nil {
			conn.Close()
			return nil, &socksError{kind: Protocol, err: err}
		}
		if _, err := io.ReadFull(conn, r[:]); err != nil {
			// Some servers close the connection instead of answering.
			conn.Close()
			return nil, &socksError{kind: Auth, err: errors.New("connection closed after authentication")}
		}
		if r[0] != 1 || r[1] != 0 {
			conn.Close()
			return nil, &socksError{kind: Auth, err: errors.New("credentials refused")}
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
		return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
	}
	if _, err := conn.Write(append([]byte{5, cmd, 0}, addr...)); err != nil {
		return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
	}
	var h [4]byte
	if _, err := io.ReadFull(conn, h[:]); err != nil {
		return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
	}
	if h[0] != 5 {
		return netip.AddrPort{}, &socksError{kind: Protocol, err: errors.New("bad reply version")}
	}
	if h[1] != 0 {
		return netip.AddrPort{}, &socksError{kind: Reply, rep: h[1]}
	}
	var ip netip.Addr
	switch h[3] {
	case 1:
		var a [4]byte
		if _, err := io.ReadFull(conn, a[:]); err != nil {
			return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
		}
		ip = netip.AddrFrom4(a)
	case 4:
		var a [16]byte
		if _, err := io.ReadFull(conn, a[:]); err != nil {
			return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
		}
		ip = netip.AddrFrom16(a)
	case 3:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
		}
		if _, err := io.ReadFull(conn, make([]byte, n[0])); err != nil {
			return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
		}
	default:
		return netip.AddrPort{}, &socksError{kind: Protocol, err: errors.New("bad address type")}
	}
	var p [2]byte
	if _, err := io.ReadFull(conn, p[:]); err != nil {
		return netip.AddrPort{}, &socksError{kind: Protocol, err: err}
	}
	return netip.AddrPortFrom(ip, binary.BigEndian.Uint16(p[:])), nil
}

// Connect opens a TCP connection to target through the proxy.
func (c *Client) Connect(ctx context.Context, target string) (net.Conn, error) {
	conn, err := c.Handshake(ctx)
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

// UDPAssociate asks for a UDP relay. The control connection must stay
// open while the relay is used.
func (c *Client) UDPAssociate(ctx context.Context) (net.Conn, netip.AddrPort, error) {
	conn, err := c.Handshake(ctx)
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

// UDPPacket wraps a payload for the relay (RFC 1928 §7).
func UDPPacket(target string, payload []byte) ([]byte, error) {
	addr, err := encodeAddr(target)
	if err != nil {
		return nil, err
	}
	return append(append([]byte{0, 0, 0}, addr...), payload...), nil
}

// UDPPayload strips the relay header from a reply.
func UDPPayload(b []byte) ([]byte, error) {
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

// Deadline is now plus d, or ctx's deadline when that comes first: no wait
// outlasts the self-check's budget.
func Deadline(ctx context.Context, d time.Duration) time.Time {
	t := time.Now().Add(d)
	if dl, ok := ctx.Deadline(); ok && dl.Before(t) {
		return dl
	}
	return t
}

// FetchIP GETs a URL through a SOCKS5 proxy and reads an IPv4 address
// from it: an "ip=" line (cdn-cgi/trace) or the whole body (checkip).
func (via *Client) FetchIP(ctx context.Context, url string) (string, error) {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return via.Connect(ctx, addr)
		},
		TLSHandshakeTimeout: via.timeout,
		DisableKeepAlives:   true,
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: via.timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	for _, l := range strings.Split(string(body), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ip="); ok {
			if a, err := netip.ParseAddr(v); err == nil && a.Is4() {
				return a.String(), nil
			}
		}
	}
	if a, err := netip.ParseAddr(strings.TrimSpace(string(body))); err == nil && a.Is4() {
		return a.String(), nil
	}
	return "", errors.New("no IPv4 address in the reply")
}
