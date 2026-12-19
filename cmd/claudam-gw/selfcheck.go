package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"claudam/internal/guest/gwapi"
)

// Targets are the self-check's probe targets (04 §6.5). They are part of
// the template recipe; tests point them at local servers.
type Targets struct {
	DirectBlocked string    // must not be reachable without the proxy
	TCP           [2]string // through the proxy
	EgressIP      [2]string // URLs fetched through the local `self` inbound
	UDP           [2]string // DNS servers asked through the UDP relay
	DNSNames      [2]string // asked from the local DNS inbound
	DNSServer     string    // the local DNS inbound
	SelfProxy     string    // the local `self` inbound
}

// DefaultTargets are the recommended values of 04 §6.5.
func DefaultTargets() Targets {
	return Targets{
		DirectBlocked: "1.1.1.1:443",
		TCP:           [2]string{"1.1.1.1:443", "8.8.8.8:443"},
		EgressIP:      [2]string{"https://1.1.1.1/cdn-cgi/trace", "https://checkip.amazonaws.com/"},
		UDP:           [2]string{"1.1.1.1:53", "8.8.8.8:53"},
		DNSNames:      [2]string{"example.com", "www.gstatic.com"},
		DNSServer:     net.JoinHostPort("127.0.0.1", strconv.Itoa(gwapi.PortDNS)),
		SelfProxy:     net.JoinHostPort("127.0.0.1", strconv.Itoa(gwapi.PortSelf)),
	}
}

type selfcheckOpts struct {
	rounds   int
	interval time.Duration
	timeout  time.Duration
	budget   time.Duration // the whole run, within the agent's 150 s
}

func parseSelfcheckFlags(args []string) (selfcheckOpts, error) {
	fs := flag.NewFlagSet("selfcheck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rounds := fs.Int("rounds", 2, "rounds")
	interval := fs.Int("interval", 30, "seconds between rounds")
	timeout := fs.Int("timeout", 15, "per-probe timeout in seconds")
	budget := fs.Int("budget", 135, "seconds for the whole self-check")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return selfcheckOpts{}, errors.New("usage: claudam-gw selfcheck [--rounds N] [--interval S] [--timeout S] [--budget S]")
	}
	if *rounds < 1 || *rounds > 5 || *interval < 0 || *interval > 300 || *timeout < 1 || *timeout > 60 || *budget < 1 || *budget > 600 {
		return selfcheckOpts{}, errors.New("selfcheck: value out of range")
	}
	return selfcheckOpts{rounds: *rounds, interval: time.Duration(*interval) * time.Second, timeout: time.Duration(*timeout) * time.Second,
		budget: time.Duration(*budget) * time.Second}, nil
}

// gwConfig is what the self-check reads back from the applied files.
type gwConfig struct {
	applied  bool
	egIf, gw string
	proxy    string // ip:port
	user     string
	pass     string
	relay    int
}

func loadGWConfig(e *env) gwConfig {
	var c gwConfig
	_, c.applied = readApplied(e)
	if b, err := readFileAbs(e, FileInterfaces); err == nil {
		c.egIf, c.gw = interfacesInfo(b)
	}
	sb, err := readSingBox(e)
	if err != nil {
		c.applied = false
		return c
	}
	for _, o := range sb.Outbounds {
		if o.Tag == "exit" {
			c.proxy = net.JoinHostPort(o.Server, strconv.Itoa(o.ServerPort))
			c.user, c.pass = o.Username, o.Password
		}
	}
	for _, in := range sb.Inbounds {
		if in.Tag == "mgmt-in" {
			c.relay = in.ListenPort
		}
	}
	if c.proxy == "" {
		c.applied = false
	}
	return c
}

type roundResult struct {
	checks   gwapi.Checks
	verdict  string
	detail   string
	egressIP string
	cut      bool // the budget ran out during the round
}

// detailDeadline is the Inconclusive detail when the budget ran out.
const detailDeadline = "deadline"

// selfcheck is `claudam-gw selfcheck` (04 §6.5).
//
// It answers within o.budget (04 §6.5): every wait is cut to what is left,
// and when the budget runs out the verdict is Inconclusive/deadline.
func selfcheck(ctx context.Context, e *env, o selfcheckOpts) (gwapi.SelfcheckOutput, error) {
	start := e.now()
	cfg := loadGWConfig(e)
	bctx, cancel := context.WithTimeout(ctx, o.budget)
	defer cancel()
	var results []roundResult
	cut := false
	for i := 0; i < o.rounds && !cut; i++ {
		if i > 0 && o.interval > 0 {
			select {
			case <-bctx.Done():
				cut = true
				continue
			case <-time.After(o.interval):
			}
		}
		r := checkRound(bctx, e, cfg, o.timeout)
		results = append(results, r)
		cut = r.cut
		if r.verdict == gwapi.VerdictLocalFault && !cut {
			break // a local fault needs no second opinion
		}
	}
	if ctx.Err() != nil {
		return gwapi.SelfcheckOutput{}, ctx.Err() // stopped from outside, not the budget
	}
	last := results[len(results)-1]
	out := gwapi.SelfcheckOutput{Schema: gwapi.Schema, Rounds: len(results), Checks: last.checks,
		DurationMs: e.now().Sub(start).Milliseconds()}
	verdict, detail := combine(results)
	if cut {
		verdict, detail = gwapi.VerdictInconclusive, detailDeadline
	}
	out.Verdict = verdict
	if detail != "" {
		out.Detail = &detail
	}
	if verdict == gwapi.VerdictPass {
		out.EgressIP = last.egressIP
	}
	return out, nil
}

// combine applies "proxy-side verdicts need two matching rounds".
func combine(rs []roundResult) (string, string) {
	last := rs[len(rs)-1]
	if last.verdict == gwapi.VerdictLocalFault {
		return last.verdict, last.detail
	}
	for _, r := range rs[1:] {
		if r.verdict != rs[0].verdict || r.detail != rs[0].detail || r.egressIP != rs[0].egressIP {
			return gwapi.VerdictInconclusive, "rounds"
		}
	}
	return rs[0].verdict, rs[0].detail
}

func checkRound(ctx context.Context, e *env, cfg gwConfig, timeout time.Duration) (r roundResult) {
	defer func() { r.cut = ctx.Err() != nil }()
	c := &r.checks
	t := e.targets
	if !cfg.applied {
		c.Services = gwapi.Check{Error: "no configuration applied"}
		r.verdict, r.detail = gwapi.VerdictLocalFault, gwapi.DetailServiceDown
		return r
	}
	// services: sing-box and nftables running, five ports listening.
	svcOK := serviceState(ctx, e, "sing-box") == "started" && serviceState(ctx, e, "nftables") == "started"
	var down []string
	for p, ok := range listeners(e) {
		if !ok {
			down = append(down, p)
		}
	}
	c.Services = gwapi.Check{OK: svcOK && len(down) == 0}
	if !c.Services.OK {
		c.Services.Error = fmt.Sprintf("services running: %v; ports not listening: %v", svcOK, down)
	}
	// gatewayReach: ARP on the egress interface.
	secs := strconv.Itoa(max(1, int(timeout/time.Second)))
	if _, code, err := e.run(ctx, "arping", "-c", "2", "-w", secs, "-I", cfg.egIf, cfg.gw); err == nil && code == 0 {
		c.GatewayReach.OK = true
	} else {
		c.GatewayReach.Error = "no ARP reply from " + cfg.gw
	}
	// directBlocked: a direct connection must fail.
	if conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", t.DirectBlocked); err == nil {
		conn.Close()
		c.DirectBlocked.Error = "a direct connection to " + t.DirectBlocked + " succeeded"
	} else {
		c.DirectBlocked.OK = true
	}

	proxy := &socksClient{proxy: cfg.proxy, user: cfg.user, pass: cfg.pass, timeout: timeout}
	// proxyHandshake: greeting and authentication only.
	hsStart := time.Now()
	hsConn, hsErr := proxy.handshake(ctx)
	if hsErr == nil {
		hsConn.Close()
		c.ProxyHandshake = gwapi.Check{OK: true, Ms: time.Since(hsStart).Milliseconds()}
	} else {
		c.ProxyHandshake = gwapi.Check{Error: scrubError(cfg, hsErr)}
		// The verdict is decided (connect, auth or handshake failure come
		// before the rest in the table): the rest would only wait out
		// their timeouts against a proxy that does not answer (R7, 04 §6.5).
		notRun(c, t, true, "not run: the proxy handshake failed")
		r.verdict, r.detail = verdict(c, hsErr, "")
		return r
	}
	// tcp through the proxy.
	c.TCP.Targets = make([]gwapi.Target, 2)
	for i, tg := range t.TCP {
		s := time.Now()
		conn, err := proxy.connect(ctx, tg)
		if err == nil {
			conn.Close()
			c.TCP.Targets[i] = gwapi.Target{Target: tg, OK: true, Ms: time.Since(s).Milliseconds()}
		} else {
			c.TCP.Targets[i] = gwapi.Target{Target: tg, Error: scrubError(cfg, err)}
		}
	}
	c.TCP.OK = c.TCP.Targets[0].OK && c.TCP.Targets[1].OK
	if !c.TCP.Targets[0].OK && !c.TCP.Targets[1].OK {
		notRun(c, t, false, "not run: no TCP target answered through the proxy")
		r.verdict, r.detail = verdict(c, nil, "")
		return r
	}
	// egressIP through the local self inbound (the real outbound path).
	self := &socksClient{proxy: t.SelfProxy, timeout: timeout}
	c.EgressIP.Targets = make([]gwapi.Target, 2)
	for i, u := range t.EgressIP {
		ip, err := fetchIP(ctx, self, u, timeout)
		if err == nil {
			c.EgressIP.Targets[i] = gwapi.Target{Target: u, OK: true, IP: ip}
		} else {
			c.EgressIP.Targets[i] = gwapi.Target{Target: u, Error: scrubError(cfg, err)}
		}
	}
	ips := c.EgressIP.Targets
	c.EgressIP.OK = ips[0].OK && ips[1].OK && ips[0].IP == ips[1].IP
	if c.EgressIP.OK {
		r.egressIP = ips[0].IP
	}
	udpDetail := checkUDP(ctx, cfg, proxy, t, timeout, &c.UDPRelay)
	checkDNS(ctx, t, timeout, &c.DNS)

	r.verdict, r.detail = verdict(c, hsErr, udpDetail)
	return r
}

// notRun fills the checks after the handshake (from tcp when tcp is set,
// else from egressIP) as not run, keeping the output's shape.
func notRun(c *gwapi.Checks, t Targets, tcp bool, why string) {
	if tcp {
		c.TCP = gwapi.TargetCheck{Targets: []gwapi.Target{{Target: t.TCP[0], Error: why}, {Target: t.TCP[1], Error: why}}}
	}
	c.EgressIP = gwapi.TargetCheck{Targets: []gwapi.Target{{Target: t.EgressIP[0], Error: why}, {Target: t.EgressIP[1], Error: why}}}
	c.UDPRelay = gwapi.UDPCheck{Error: why, Targets: []gwapi.Target{{Target: t.UDP[0], Error: why}, {Target: t.UDP[1], Error: why}}}
	c.DNS = gwapi.DNSCheck{Targets: []gwapi.DNSTarget{{Name: t.DNSNames[0], Answers: []string{}, Error: why},
		{Name: t.DNSNames[1], Answers: []string{}, Error: why}}}
}

// until is now plus d, or ctx's deadline when that comes first: no wait
// outlasts the self-check's budget.
func until(ctx context.Context, d time.Duration) time.Time {
	t := time.Now().Add(d)
	if dl, ok := ctx.Deadline(); ok && dl.Before(t) {
		return dl
	}
	return t
}

// verdict is the ordered table of 04 §6.5 for one round.
func verdict(c *gwapi.Checks, hsErr error, udpDetail string) (string, string) {
	both := func(ts []gwapi.Target) (all, none bool) {
		return ts[0].OK && ts[1].OK, !ts[0].OK && !ts[1].OK
	}
	tcpAll, tcpNone := both(c.TCP.Targets)
	switch {
	case !c.Services.OK:
		return gwapi.VerdictLocalFault, gwapi.DetailServiceDown
	case !c.GatewayReach.OK:
		return gwapi.VerdictLocalFault, gwapi.DetailNoGateway
	case !c.DirectBlocked.OK:
		return gwapi.VerdictLocalFault, gwapi.DetailDirectNotBlocked
	case hsErr != nil && socksKind(hsErr) == socksConnect:
		return gwapi.VerdictProxyUnreachable, gwapi.DetailConnectFailed
	case hsErr != nil && socksKind(hsErr) == socksAuth:
		return gwapi.VerdictProxyAuthFailed, ""
	case hsErr != nil:
		return gwapi.VerdictInconclusive, "proxyHandshake"
	case tcpNone:
		return gwapi.VerdictProxyUnreachable, gwapi.DetailUpstreamFailed
	case udpDetail != "":
		return gwapi.VerdictProxyNoUDP, udpDetail
	}
	dnsFailed := 0
	for _, d := range c.DNS.Targets {
		if !d.OK {
			dnsFailed++
		}
	}
	switch {
	case tcpAll && dnsFailed == len(c.DNS.Targets):
		return gwapi.VerdictProxyDNSFailed, ""
	case !tcpAll:
		return gwapi.VerdictInconclusive, "tcp"
	case !c.UDPRelay.OK:
		return gwapi.VerdictInconclusive, "udpRelay"
	case !c.EgressIP.OK:
		return gwapi.VerdictInconclusive, "egressIP"
	case !c.DNS.OK:
		return gwapi.VerdictInconclusive, "dns"
	}
	return gwapi.VerdictPass, ""
}

// checkUDP fills the udpRelay check and returns a ProxyNoUDP detail when
// the relay is refused, sits on another IP, or answers neither target.
func checkUDP(ctx context.Context, cfg gwConfig, proxy *socksClient, t Targets, timeout time.Duration, out *gwapi.UDPCheck) string {
	out.Targets = []gwapi.Target{{Target: t.UDP[0]}, {Target: t.UDP[1]}}
	ctrl, relay, err := proxy.udpAssociate(ctx)
	if err != nil {
		out.Error = scrubError(cfg, err)
		if socksKind(err) == socksReply {
			return gwapi.DetailRefused
		}
		return "" // the handshake verdict covers connect/auth failures
	}
	defer ctrl.Close()
	proxyIP, _, _ := net.SplitHostPort(cfg.proxy)
	pip, _ := netip.ParseAddr(proxyIP)
	if relay.Addr().IsUnspecified() {
		relay = netip.AddrPortFrom(pip, relay.Port())
	}
	out.RelayAddress = relay.String()
	if relay.Addr().Unmap() != pip {
		out.Error = "the relay is not on the proxy's address"
		return gwapi.DetailRelayAddressMismatch
	}
	uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(relay))
	if err != nil {
		out.Error = err.Error()
		return gwapi.DetailNoReply
	}
	defer uc.Close()
	for i, tg := range t.UDP {
		q, id, _ := dnsQuery("example.com", typeA)
		pkt, err := udpPacket(tg, q)
		if err != nil {
			out.Targets[i].Error = err.Error()
			continue
		}
		s := time.Now()
		ok := false
		for attempt := 0; attempt < 2 && !ok; attempt++ {
			_ = uc.SetDeadline(until(ctx, timeout/2))
			if _, err := uc.Write(pkt); err != nil {
				break
			}
			buf := make([]byte, 2048)
			for {
				n, err := uc.Read(buf)
				if err != nil {
					break
				}
				p, err := udpPayload(buf[:n])
				if err != nil {
					continue
				}
				if _, err := dnsParse(p, id, typeA); err == nil {
					ok = true
					break
				}
			}
		}
		out.Targets[i].OK = ok
		if ok {
			out.Targets[i].Ms = time.Since(s).Milliseconds()
		} else {
			out.Targets[i].Error = "no reply through the relay"
		}
	}
	out.OK = out.Targets[0].OK && out.Targets[1].OK
	if !out.Targets[0].OK && !out.Targets[1].OK {
		return gwapi.DetailNoReply
	}
	return ""
}

// checkDNS asks the local DNS inbound (DoH through the exit).
func checkDNS(ctx context.Context, t Targets, timeout time.Duration, out *gwapi.DNSCheck) {
	out.Targets = make([]gwapi.DNSTarget, 2)
	ok := true
	for i, name := range t.DNSNames {
		dt := gwapi.DNSTarget{Name: name, Answers: []string{}}
		a, err := lookup(ctx, t.DNSServer, name, typeA, timeout)
		switch {
		case err != nil:
			dt.Error = err.Error()
		case a.rcode != 0 || len(a.addrs) == 0:
			dt.Error = fmt.Sprintf("rcode %d with %d addresses", a.rcode, len(a.addrs))
		default:
			dt.OK = true
			for _, ip := range a.addrs {
				dt.Answers = append(dt.Answers, ip.String())
				if !isPublic(ip) {
					dt.OK = false
					dt.Error = "answer " + ip.String() + " is not a public address"
				}
			}
		}
		ok = ok && dt.OK
		out.Targets[i] = dt
	}
	a, err := lookup(ctx, t.DNSServer, t.DNSNames[0], typeAAAA, timeout)
	out.AAAAEmpty = err == nil && a.rcode == 0 && a.count == 0
	out.OK = ok && out.AAAAEmpty
}

func lookup(ctx context.Context, server, name string, qtype uint16, timeout time.Duration) (dnsAnswer, error) {
	q, id, err := dnsQuery(name, qtype)
	if err != nil {
		return dnsAnswer{}, err
	}
	conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "udp", server)
	if err != nil {
		return dnsAnswer{}, err
	}
	defer conn.Close()
	var lastErr error = errors.New("no reply")
	for attempt := 0; attempt < 2; attempt++ {
		_ = conn.SetDeadline(until(ctx, timeout/2))
		if _, err := conn.Write(q); err != nil {
			return dnsAnswer{}, err
		}
		buf := make([]byte, 4096)
		n, err := conn.Read(buf)
		if err != nil {
			lastErr = err
			continue
		}
		return dnsParse(buf[:n], id, qtype)
	}
	return dnsAnswer{}, lastErr
}

// fetchIP GETs a URL through a SOCKS5 proxy and reads an IPv4 address
// from it: an "ip=" line (cdn-cgi/trace) or the whole body (checkip).
func fetchIP(ctx context.Context, via *socksClient, url string, timeout time.Duration) (string, error) {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return via.connect(ctx, addr)
		},
		TLSHandshakeTimeout: timeout,
		DisableKeepAlives:   true,
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: timeout}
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

func scrubError(cfg gwConfig, err error) string {
	return scrubber{cfg.pass, cfg.user}.clean(err.Error())
}

func readFileAbs(e *env, p string) ([]byte, error) {
	return readFile(e.abs(p))
}
