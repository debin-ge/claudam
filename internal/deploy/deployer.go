package deploy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Deployer runs the commands of 09 §13 against one host.
type Deployer struct {
	Cfg    Config
	Remote Remote
	// Out is what the owner sees: every script before it runs on the
	// host, and what it found or changed. Never a secret.
	Out    io.Writer
	Prompt Prompter
	// WaitTimeout bounds the wait for claudam-control to answer with the
	// expected version after a start (default 2 minutes).
	WaitTimeout time.Duration
	// Dial and Roots are how services-check connects from this computer
	// and which CAs it trusts there; tests set them.
	Dial  func(ctx context.Context, network, addr string) (net.Conn, error)
	Roots *x509.CertPool

	facts  facts
	unlock func()
	mu     sync.Mutex
}

// facts are what scriptFacts read.
type facts struct {
	node, codename, arch, opt, current, pg, pgdata, listen, avail, ntp string
	missing                                                            []string
}

func (d *Deployer) printf(format string, args ...any) { fmt.Fprintf(d.Out, format, args...) }

// section prints the heading of one step.
func (d *Deployer) section(title string) { d.printf("\n== %s\n", title) }

// shellQuote quotes s for sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// script is a script with its variables, as sent to the host.
type script struct {
	vars [][2]string
	body string
}

func (s script) text() string {
	var b strings.Builder
	b.WriteString(prelude)
	for _, v := range s.vars {
		b.WriteString(v[0] + "=" + shellQuote(v[1]) + "\n")
	}
	b.WriteString(s.body)
	return b.String()
}

// show prints the script as it runs on the host, without the prelude.
func (d *Deployer) show(s script) {
	for _, v := range s.vars {
		d.printf("  host# %s=%s\n", v[0], shellQuote(v[1]))
	}
	for _, l := range strings.Split(strings.TrimRight(s.body, "\n"), "\n") {
		d.printf("  host# %s\n", l)
	}
}

type runOpts struct {
	stdin io.Reader
	// what the input is, printed instead of it (e.g. "the key directory
	// as a tar stream").
	stdinNote string
	// quiet: stderr may quote the input (psql); only "ERROR:" lines are
	// shown, cut short.
	quiet bool
	// capture: stdout is data for the deployer, not shown.
	capture bool
}

// run shows a script, runs it on the host and returns its standard output.
func (d *Deployer) run(ctx context.Context, s script, o runOpts) (string, error) {
	d.show(s)
	if o.stdinNote != "" {
		d.printf("  (standard input: %s)\n", o.stdinNote)
	}
	var out bytes.Buffer
	var stdout io.Writer = &out
	if !o.capture {
		stdout = io.MultiWriter(&out, &prefixWriter{w: d.Out, prefix: "  "})
	}
	var stderr io.Writer = &prefixWriter{w: d.Out, prefix: "  ! "}
	if o.quiet {
		stderr = io.Discard
	}
	err := d.Remote.Run(ctx, s.text(), o.stdin, stdout, stderr)
	var ee *ExitError
	if o.quiet && errors.As(err, &ee) {
		ee.Stderr = errorLines(ee.Stderr)
	}
	return out.String(), err
}

// errorLines keeps the "ERROR:" lines of psql's output, cut short: the
// rest may quote the dump.
func errorLines(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if i := strings.Index(l, "ERROR:"); i >= 0 {
			l = l[i:]
			if len(l) > 160 {
				l = l[:160] + "…"
			}
			keep = append(keep, l)
		}
	}
	if len(keep) == 0 {
		return "(details withheld: they may quote the database dump)"
	}
	return strings.Join(keep, "\n")
}

// prefixWriter prefixes every line.
type prefixWriter struct {
	w      io.Writer
	prefix string
	mid    bool
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	for _, c := range b {
		if !p.mid {
			if _, err := io.WriteString(p.w, p.prefix); err != nil {
				return 0, err
			}
			p.mid = true
		}
		if _, err := p.w.Write([]byte{c}); err != nil {
			return 0, err
		}
		if c == '\n' {
			p.mid = false
		}
	}
	return len(b), nil
}

// Begin checks that the host is the right one and takes the deploy lock
// for the rest of the run. End releases it.
func (d *Deployer) Begin(ctx context.Context) error {
	d.printf("claudam-deploy: %s (node %s) over SSH as root; host key %s\n", d.Cfg.sshAddr(), d.Cfg.Node, d.Cfg.SSHHostKey)
	if err := d.lock(ctx); err != nil {
		return err
	}
	if err := d.readFacts(ctx); err != nil {
		return err
	}
	if d.facts.node != d.Cfg.Node {
		return fmt.Errorf("the host calls itself %q, not NODE %q: wrong machine? stopping", d.facts.node, d.Cfg.Node)
	}
	return nil
}

// End releases the lock.
func (d *Deployer) End() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unlock != nil {
		d.unlock()
		d.unlock = nil
	}
}

// lock holds /run/claudam-deploy.lock on the host while this run lasts,
// so that two runs never interleave.
func (d *Deployer) lock(ctx context.Context) error {
	pr, pw := io.Pipe()
	out := &lineWaiter{ch: make(chan string, 1)}
	done := make(chan error, 1)
	lctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() { done <- d.Remote.Run(lctx, prelude+scriptLock, pr, out, io.Discard) }()
	select {
	case l := <-out.ch:
		if l != "locked" {
			cancel()
			_ = pw.Close()
			return fmt.Errorf("taking the deploy lock: %q", l)
		}
	case err := <-done:
		cancel()
		_ = pw.Close()
		var ee *ExitError
		if errors.As(err, &ee) && ee.Code == 1 {
			return errors.New("another claudam-deploy is running against this host (/run/claudam-deploy.lock): wait for it")
		}
		return fmt.Errorf("taking the deploy lock: %v", err)
	case <-ctx.Done():
		cancel()
		_ = pw.Close()
		return ctx.Err()
	}
	d.unlock = func() {
		_ = pw.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		cancel()
	}
	return nil
}

type lineWaiter struct {
	buf  []byte
	ch   chan string
	sent bool
}

func (w *lineWaiter) Write(b []byte) (int, error) {
	if !w.sent {
		w.buf = append(w.buf, b...)
		if i := bytes.IndexByte(w.buf, '\n'); i >= 0 {
			w.ch <- string(w.buf[:i])
			w.sent = true
		}
	}
	return len(b), nil
}

func (d *Deployer) readFacts(ctx context.Context) error {
	out, err := d.run(ctx, script{body: scriptFacts}, runOpts{capture: true})
	if err != nil {
		return fmt.Errorf("reading the host: %w", err)
	}
	f := facts{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		v = strings.TrimSpace(v)
		switch k {
		case "node":
			f.node = v
		case "codename":
			f.codename = v
		case "arch":
			f.arch = v
		case "opt":
			f.opt = v
		case "current":
			f.current = v
		case "pg":
			f.pg = v
		case "pgdata":
			f.pgdata = v
		case "listen":
			f.listen = v
		case "avail":
			f.avail = v
		case "ntp":
			f.ntp = v
		case "missing":
			f.missing = append(f.missing, v)
		}
	}
	sort.Strings(f.missing)
	d.facts = f
	return nil
}

// currentVersion is the version /opt/claudam/current points at, or "".
func (d *Deployer) currentVersion() string {
	return strings.TrimPrefix(d.facts.current, "releases/")
}

// pkgArch is the package's architecture: the host's. The host is amd64;
// test/hostlab on an arm64 computer uses arm64 packages.
func (d *Deployer) pkgArch() (string, error) {
	switch d.facts.arch {
	case "amd64", "arm64":
		return d.facts.arch, nil
	}
	return "", fmt.Errorf("no release package for the host's architecture %q", d.facts.arch)
}

// Run connects to the host, checks it is the right one, takes the lock
// and runs do.
func Run(ctx context.Context, cfg Config, out io.Writer, p Prompter, do func(context.Context, *Deployer) error) error {
	r, err := DialSSH(ctx, cfg.sshAddr(), cfg.SSHKey, cfg.SSHHostKey)
	if err != nil {
		return err
	}
	defer r.Close()
	d := &Deployer{Cfg: cfg, Remote: r, Out: out, Prompt: p}
	if err := d.Begin(ctx); err != nil {
		return err
	}
	defer d.End()
	return do(ctx, d)
}
