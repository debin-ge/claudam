// Command claudam-agent is the data-plane agent (01 §6): it runs as root under
// systemd on each PVE host, serves the 9443 API, and converges declarations.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/upgrade"
	"claudam/internal/reconcile"
	"claudam/internal/version"
)

// extraControllers is filled by build-tagged files (the fake resource in
// test builds).
var extraControllers []func(a *agent.Agent)

// controllers is filled by the controller packages as they land (M3–M5).
var controllers []func(a *agent.Agent)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = run(os.Args[2:])
	case "init":
		err = initCmd(os.Args[2:])
	case "probe":
		err = probeCmd(os.Args[2:])
	case "version":
		fmt.Println(version.Version)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "claudam-agent:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: claudam-agent run | init | probe [--record DIR] | version")
}

func run(args []string) (err error) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	root := fs.String("root", "/", "filesystem root (tests only)")
	cfgPath := fs.String("config", config.AgentYAMLPath, "agent.yaml (relative to --root); "+config.LegacyAgentYAMLPath+" selects the cc-agent layout")
	taskPoll := fs.Duration("task-poll", time.Second, "PVE task poll interval")
	_ = fs.Parse(args)

	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	paths := config.ForConfig(*root, *cfgPath)
	hostExec := host.New(paths)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// The upgrader looks at trial.json before anything else, so that a
	// version under trial that fails to start rolls itself back (04 §11).
	up := &upgrade.Upgrader{Paths: paths, Run: host.ExecRunner{Timeout: time.Minute}, Clock: &reconcile.RealClock{},
		Version: version.Version, BootID: hostExec.BootID}
	if rerr := up.Recover(ctx); rerr != nil {
		log.Error("reading the upgrade trial", "err", rerr)
	}
	defer func() {
		if err != nil && up.InTrial() {
			log.Error("self-check failed during the upgrade trial; rolling back", "err", err)
			up.SelfCheckFailed(context.WithoutCancel(ctx))
		}
	}()

	y, err := config.LoadAgentYAML(paths.Abs(*cfgPath))
	if err != nil {
		return err
	}
	tokenFile := paths.PVEToken()
	if y.PVE.TokenFile != "" {
		tokenFile = paths.Abs(y.PVE.TokenFile)
	}
	id, secret, err := pve.LoadToken(tokenFile)
	if err != nil {
		return fmt.Errorf("pve token: %w", err)
	}
	pc := pve.New(pve.Config{Endpoint: y.PVE.Endpoint, Node: y.Node, TokenID: id, TokenSecret: secret, CertFingerprint: y.PVE.CertFingerprint})

	a, err := agent.New(ctx, agent.Options{Paths: paths, Identity: y, PVE: pc, Host: hostExec, Log: log, TaskPoll: *taskPoll})
	if err != nil {
		return err
	}
	defer a.Close()
	up.Clock = a.Clock()
	up.Attach(a.Engine)
	a.SetUpgrader(up)
	for _, f := range controllers {
		f(a)
	}
	for _, f := range extraControllers {
		f(a)
	}
	if err := a.LoadServerIdentity(); err != nil {
		return fmt.Errorf("agent certificate: %w", err)
	}
	if up.InTrial() {
		// Trial self-check: one call to the local PVE API (04 §11).
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, verr := pc.Version(cctx)
		cancel()
		if verr != nil {
			return fmt.Errorf("trial self-check: PVE API: %w", verr)
		}
	}
	listen := y.Listen
	if len(listen) == 0 {
		listen = []string{net.JoinHostPort(y.PublicAddress, "9443"), "127.0.0.1:9443"}
	}
	var lns []net.Listener
	for _, addr := range listen {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		lns = append(lns, ln)
	}
	if err := a.Recover(ctx); err != nil {
		return err
	}
	var wg sync.WaitGroup
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := a.Serve(ctx, ln); err != nil {
				errc <- err
			}
		}()
	}
	log.Info("claudam-agent started", "version", version.Version, "node", y.Node, "store", a.DB.StoreID(), "trial", up.InTrial())
	sdNotify("READY=1")
	go watchdog(ctx, a.Alive)
	runDone := make(chan struct{})
	go func() {
		a.Run(ctx)
		close(runDone)
	}()
	select {
	case <-ctx.Done():
	case err := <-errc:
		stop()
		<-runDone
		wg.Wait()
		return err
	}
	<-runDone
	wg.Wait()
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return ctx.Err()
}

// watchdog reports liveness every 20 seconds when systemd asks for it
// (WatchdogSec=60, 04 §2), and only while alive says the agent can still
// work: a wedged store stops the reports and systemd restarts the agent.
func watchdog(ctx context.Context, alive func(context.Context) error) {
	if os.Getenv("WATCHDOG_USEC") == "" {
		return
	}
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := alive(cctx)
			cancel()
			if err == nil {
				sdNotify("WATCHDOG=1")
			}
		}
	}
}

// sdNotify sends a state line to systemd (Type=notify).
func sdNotify(state string) {
	sock := os.Getenv("NOTIFY_SOCKET")
	if sock == "" {
		return
	}
	conn, err := net.Dial("unixgram", sock)
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(state))
}
