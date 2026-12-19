// Command claudam-gw runs inside each gateway VM (04 §6). The agent calls it
// only through the PVE Guest Agent; secrets arrive on stdin, never on the
// command line. It is not a daemon: each call does one thing and exits.
//
//	claudam-gw apply              read the configuration on stdin and apply it
//	claudam-gw status             report the applied state, read-only
//	claudam-gw selfcheck [flags]  check the egress path through the proxy
//	claudam-gw restart-services   restart nftables and sing-box
//	claudam-gw version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"claudam/internal/guest/gwapi"
	"claudam/internal/version"
)

// Files claudam-gw renders or reads (04 §6.1).
const (
	FileInterfaces = "/etc/network/interfaces"
	FileNftables   = "/etc/nftables.nft"
	FileSingBox    = "/etc/sing-box/config.json"
	FileApplied    = "/etc/claudam-gw/applied.json"
	DirBackup      = "/etc/claudam-gw/backup"
	FileAlpine     = "/etc/alpine-release"
	SingBoxBin     = "/usr/local/bin/sing-box"
	RunlevelLink   = "/etc/runlevels/default/sing-box"
)

// Runner runs a command and returns its combined output and exit code.
// err is set only when the command could not be run at all.
type Runner func(ctx context.Context, name string, args ...string) (out string, code int, err error)

// env is everything claudam-gw touches outside its own memory, so tests can
// replace it.
type env struct {
	root   string
	run    Runner
	ifaces func() ([]net.Interface, error)
	now    func() time.Time
	// settle is how long to wait before the first check that the services
	// came up; upWait bounds the whole wait and upPoll is the check
	// interval (04 §6.2).
	settle, upWait, upPoll time.Duration
	stdout                 io.Writer
	// targets of the self-check (tests point them at local servers).
	targets Targets
}

func (e *env) abs(p string) string { return filepath.Join(e.root, p) }

func execRunner(ctx context.Context, name string, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// Never inherit stdin: the apply input holds the proxy password.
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
	return &env{root: "/", run: execRunner, ifaces: net.Interfaces, now: time.Now, settle: 2 * time.Second, upWait: 20 * time.Second, upPoll: 500 * time.Millisecond,
		stdout: os.Stdout, targets: DefaultTargets()}
}

func main() {
	os.Exit(run(context.Background(), defaultEnv(), os.Args[1:], os.Stdin))
}

func run(ctx context.Context, e *env, args []string, stdin io.Reader) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: claudam-gw apply|status|selfcheck|restart-services|version")
		return gwapi.ExitUsage
	}
	switch args[0] {
	case "apply":
		if len(args) != 1 {
			return gwapi.ExitUsage
		}
		out, code := apply(ctx, e, stdin)
		return emit(e, out, code)
	case "status":
		if len(args) != 1 {
			return gwapi.ExitUsage
		}
		out, err := status(ctx, e)
		if err != nil {
			return gwapi.ExitInternal
		}
		return emit(e, out, gwapi.ExitOK)
	case "selfcheck":
		opts, err := parseSelfcheckFlags(args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return gwapi.ExitUsage
		}
		out, err := selfcheck(ctx, e, opts)
		if err != nil {
			return gwapi.ExitInternal
		}
		return emit(e, out, gwapi.ExitOK)
	case "restart-services":
		if len(args) != 1 {
			return gwapi.ExitUsage
		}
		out, code := restartServices(ctx, e)
		return emit(e, out, code)
	case "version":
		fmt.Fprintln(e.stdout, version.Version)
		return gwapi.ExitOK
	}
	return gwapi.ExitUsage
}

// emit prints v as one line of JSON; if that fails the exit code is 40.
func emit(e *env, v any, code int) int {
	b, err := json.Marshal(v)
	if err != nil {
		return gwapi.ExitInternal
	}
	if _, err := fmt.Fprintf(e.stdout, "%s\n", b); err != nil {
		return gwapi.ExitInternal
	}
	return code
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
