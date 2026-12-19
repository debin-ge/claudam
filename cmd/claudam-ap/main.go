// Command claudam-ap runs inside the platform access point (04 §14.8). The agent
// calls it only through the PVE Guest Agent; private keys arrive on stdin,
// never on the command line. It is not a daemon: each call does one thing
// and exits.
//
//	claudam-ap apply              read the configuration on stdin and apply it
//	claudam-ap status             report the applied state and the accounts, read-only
//	claudam-ap account put        write one group's account (stdin)
//	claudam-ap account delete     remove one group's account (stdin)
//	claudam-ap check              check one account's relay host key (stdin)
//	claudam-ap restart-services   restart what is not up, of the groups on stdin
//	claudam-ap connect            sshd's forced command; not for the agent
//	claudam-ap version
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/syslog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"claudam/internal/guest/apapi"
	"claudam/internal/version"
)

// Files and directories claudam-ap renders or reads (04 §14.8).
const (
	FileInterfaces = "/etc/network/interfaces"
	FileNftables   = "/etc/nftables.nft"
	FileCommon     = "/etc/claudam-ap/sshd/common.conf"
	FileApplied    = "/etc/claudam-ap/applied.json"
	DirBackup      = "/etc/claudam-ap/backup"
	DirCheck       = "/etc/claudam-ap/check"
	DirSSHD        = "/etc/claudam-ap/sshd"
	DirHostKeys    = "/etc/claudam-ap/hostkeys"
	DirKeys        = "/etc/claudam-ap/keys"
	DirKnown       = "/etc/claudam-ap/known"
	DirRelay       = "/etc/claudam-ap/relay"
	DirAccounts    = "/etc/claudam-ap/accounts"
	DirInitD       = "/etc/init.d"
	DirConfD       = "/etc/conf.d"
	DirRunlevel    = "/etc/runlevels/default"
	DirHome        = "/home"
	DirRun         = "/run"
	FilePasswd     = "/etc/passwd"
	FileGroup      = "/etc/group"
	FileShadow     = "/etc/shadow"
	FileAlpine     = "/etc/alpine-release"
	FileApkDB      = "/lib/apk/db/installed"
	APBin          = apapi.Bin
	SSHDBin        = "/usr/sbin/sshd"
	SSHBin         = "/usr/bin/ssh"
	TenantGroup    = apapi.TenantGroup
	// MaxSessions is how many sessions one account may hold at once
	// (04 §14.8 claudam-ap connect, step 3).
	MaxSessions = 4
	// MaxConnsPerPort is how many connections one group's port may hold at
	// once in the access point's nftables (04 §14.2, §14.8).
	MaxConnsPerPort = 16
)

// Runner runs a command and returns its combined output and exit code.
// err is set only when the command could not be run at all.
type Runner func(ctx context.Context, name string, args ...string) (out string, code int, err error)

// env is everything claudam-ap touches outside its own memory, so tests can
// replace it.
type env struct {
	root   string
	run    Runner
	ifaces func() ([]net.Interface, error)
	now    func() time.Time
	// settle is how long to wait before the first check that a service
	// came up; upWait bounds the whole wait and upPoll is the check
	// interval (04 §14.8: "up" within 20 seconds).
	settle, upWait, upPoll time.Duration
	stdout, stderr         io.Writer
	chown                  func(path string, uid, gid int) error
	owner                  func(path string) (uid, gid int, ok bool)
	kill                   func(pid int) error
	dial                   func(ctx context.Context, network, addr string) (net.Conn, error)
	// checkTimeout bounds claudam-ap check (10 seconds).
	checkTimeout time.Duration
	// connect only: who we run as, the environment sshd gave us, the
	// exec of the ssh client and the login log line.
	getuid    func() int
	lookupEnv func(string) (string, bool)
	exec      func(argv0 string, argv, envv []string) error
	syslog    func(msg string)
}

func (e *env) abs(p string) string { return filepath.Join(e.root, p) }

func execRunner(ctx context.Context, name string, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// Never inherit stdin: the account input holds private keys.
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode(), nil
	}
	if err != nil {
		return string(out), -1, err
	}
	return string(out), 0, nil
}

func defaultEnv() *env {
	d := &net.Dialer{}
	return &env{root: "/", run: execRunner, ifaces: net.Interfaces, now: time.Now,
		settle: time.Second, upWait: 20 * time.Second, upPoll: 500 * time.Millisecond,
		stdout: os.Stdout, stderr: os.Stderr, chown: os.Lchown, owner: statOwner,
		kill:         func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) },
		dial:         d.DialContext,
		checkTimeout: 10 * time.Second,
		getuid:       os.Getuid, lookupEnv: os.LookupEnv, exec: syscall.Exec,
		syslog: func(msg string) {
			// Best effort: a missing syslog daemon must not stop a login;
			// sshd logs the login on its own as well.
			if w, err := syslog.New(syslog.LOG_AUTH|syslog.LOG_INFO, "claudam-ap"); err == nil {
				_ = w.Info(msg)
				_ = w.Close()
			}
		}}
}

func main() {
	// 04 §14.8: not the caller's umask. Under the Guest Agent that is
	// qemu-ga's; what claudam-ap starts (sshd, adduser) runs as at boot.
	syscall.Umask(0o022)
	os.Exit(run(context.Background(), defaultEnv(), os.Args[1:], os.Stdin))
}

const usage = "usage: claudam-ap apply|status|account put|account delete|check|restart-services|connect|version"

func run(ctx context.Context, e *env, args []string, stdin io.Reader) int {
	if len(args) == 0 {
		fmt.Fprintln(e.stderr, usage)
		return apapi.ExitUsage
	}
	one := len(args) == 1
	switch {
	case args[0] == "apply" && one:
		out, code := apply(ctx, e, stdin)
		return emit(e, out, code)
	case args[0] == "status" && one:
		out, err := status(ctx, e)
		if err != nil {
			return apapi.ExitInternal
		}
		return emit(e, out, apapi.ExitOK)
	case args[0] == "account" && len(args) == 2 && args[1] == "put":
		out, code := accountPut(ctx, e, stdin)
		return emit(e, out, code)
	case args[0] == "account" && len(args) == 2 && args[1] == "delete":
		out, code := accountDelete(ctx, e, stdin)
		return emit(e, out, code)
	case args[0] == "check" && one:
		out, code := check(ctx, e, stdin)
		return emit(e, out, code)
	case args[0] == "restart-services" && one:
		out, code := restartServices(ctx, e, stdin)
		return emit(e, out, code)
	case args[0] == "connect" && one:
		return connect(ctx, e)
	case args[0] == "version" && one:
		fmt.Fprintln(e.stdout, version.Version)
		return apapi.ExitOK
	}
	fmt.Fprintln(e.stderr, usage)
	return apapi.ExitUsage
}

// emit prints v as one line of JSON; if that fails the exit code is 40.
func emit(e *env, v any, code int) int {
	b, err := json.Marshal(v)
	if err != nil {
		return apapi.ExitInternal
	}
	if _, err := fmt.Fprintf(e.stdout, "%s\n", b); err != nil {
		return apapi.ExitInternal
	}
	return code
}

// maxInput bounds stdin (the Guest Agent's input-data limit, 07 §2.1).
const maxInput = 64 * 1024

// decodeInput reads one JSON object from stdin into v, strictly: schema
// first (11 when unknown), then no unknown fields and nothing after the
// object (10). Messages never quote the input: private keys travel in it.
func decodeInput(stdin io.Reader, v any) (int, string) {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err != nil {
		return apapi.ExitInternal, "reading stdin failed"
	}
	if len(raw) > maxInput {
		return apapi.ExitInvalid, fmt.Sprintf("input larger than %d bytes", maxInput)
	}
	var head struct {
		Schema *int `json:"schema"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return apapi.ExitInvalid, "input is not a JSON object"
	}
	if head.Schema == nil {
		return apapi.ExitInvalid, "schema: missing"
	}
	if *head.Schema != apapi.Schema {
		return apapi.ExitSchema, fmt.Sprintf("schema %d not supported", *head.Schema)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apapi.ExitInvalid, jsonError(err)
	}
	if dec.More() {
		return apapi.ExitInvalid, "trailing data after the JSON object"
	}
	return apapi.ExitOK, ""
}

// jsonError describes a decoding error without quoting the input: a
// syntax error's message holds a character of it, so only its offset is
// kept. Type and unknown-field errors name fields and types.
func jsonError(err error) string {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Sprintf("input is not valid JSON (offset %d)", se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Sprintf("%s: must be %s", te.Field, te.Type)
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "json: unknown field ") && len(msg) < 100 {
		return msg
	}
	return "input does not match the schema"
}

// serviceState asks OpenRC for a service's state ("started", "stopped",
// "crashed", ...).
func serviceState(ctx context.Context, e *env, svc string) string {
	out, code, err := e.run(ctx, "rc-service", svc, "status")
	if err != nil {
		return "unknown"
	}
	for _, l := range strings.Split(out, "\n") {
		if _, v, ok := strings.Cut(l, "status: "); ok {
			return strings.TrimSpace(v)
		}
	}
	if code == 0 {
		return "started"
	}
	return "stopped"
}

// serviceStates asks for several services at once, a few at a time: a
// status call runs a shell script, and there may be 240 groups.
func serviceStates(ctx context.Context, e *env, svcs []string) map[string]string {
	type res struct{ svc, st string }
	ch := make(chan res, len(svcs))
	sem := make(chan struct{}, 8)
	for _, s := range svcs {
		sem <- struct{}{}
		go func(s string) {
			defer func() { <-sem }()
			ch <- res{s, serviceState(ctx, e, s)}
		}(s)
	}
	m := make(map[string]string, len(svcs))
	for range svcs {
		r := <-ch
		m[r.svc] = r.st
	}
	return m
}

// sleep waits d unless the context ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// waitUp polls check until it reports nothing wrong or the time is up
// (settle first, then every upPoll, at most settle+upWait in all). It
// returns check's last complaint, empty when up.
func waitUp(ctx context.Context, e *env, check func() string) string {
	deadline := e.now().Add(e.settle + e.upWait)
	sleep(ctx, e.settle)
	for {
		msg := check()
		if msg == "" {
			return ""
		}
		if !e.now().Before(deadline) || !sleep(ctx, e.upPoll) {
			return msg
		}
	}
}

// clean trims tool output for an error message. Tool output never holds a
// private key (keys are passed as files), but it is cut short anyway.
func clean(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > 512 {
		text = text[:512]
	}
	return text
}
