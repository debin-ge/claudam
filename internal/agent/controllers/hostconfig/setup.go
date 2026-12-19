package hostconfig

import (
	"claudam/internal/agent/observers"
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/fwtx"
	"claudam/internal/agent/sdntx"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Options tune the managers (tests); zero values are production defaults.
type Options struct {
	Run          host.Runner
	SSHProbeAddr string
	CanaryAddr   string // default <publicAddress>:<canaryPort>
	FW           func(m *fwtx.Manager)
	SDN          func(m *sdntx.Manager)
	UplinkEvery  time.Duration
}

// Setup builds the HostConfig controller with its firewall and SDN
// managers, registers it and its actions, and hooks startup recovery and
// the periodic uplink check (04 §4.2) into the agent.
func Setup(a *agent.Agent, o Options) *Controller {
	y := a.AgentYAML()
	paths := a.Paths()
	run := o.Run
	if run == nil {
		run = host.ExecRunner{Timeout: time.Minute}
	}
	canary := o.CanaryAddr
	if canary == "" {
		canary = net.JoinHostPort(y.PublicAddress, strconv.Itoa(y.CanaryPort))
	}
	fw := &fwtx.Manager{Paths: paths, Node: y.Node, WAN: y.WANBridge, PVE: a.PVE, Run: run, DB: a.DB, Engine: a.Engine,
		Clock: a.Clock(), Log: a.Log(), CanaryAddr: canary, CanaryPort: y.CanaryPort,
		OnChange: func() { a.Enqueue(resources.KindHostConfig, y.Node) }}
	if o.FW != nil {
		o.FW(fw)
	}
	sdn := &sdntx.Manager{Root: paths.Root, Node: y.Node, Identity: a.Identity(), PVE: a.PVE, Run: run, DB: a.DB,
		Engine: a.Engine, Clock: a.Clock(), Log: a.Log()}
	if o.SDN != nil {
		o.SDN(sdn)
	}
	c := &Controller{FW: fw, SDN: sdn,
		Settings: &host.Settings{Host: &host.Host{Paths: paths, Run: run}, SSHProbeAddr: o.SSHProbeAddr, Now: a.Clock().Now}}
	a.SystemDisks = func(ctx context.Context) ([]string, error) { return host.SystemDiskIDs(ctx, run, paths) }
	Register(a, c)
	c.RegisterActions()
	c.Observers = observers.Register(a, run)
	every := o.UplinkEvery
	if every <= 0 {
		every = time.Minute
	}
	a.OnStart(func(ctx context.Context) error {
		var spec *resources.HostConfigSpec
		if _, s, err := c.load(ctx, y.Node); err == nil {
			spec = s
		} else if !errors.Is(err, sqlite.ErrNotFound) {
			return err
		}
		if err := fw.Recover(ctx, spec); err != nil {
			return err
		}
		if err := sdn.Recover(ctx); err != nil && reconcile.ClassOf(err) != reconcile.ClassInProgress && reconcile.ClassOf(err) != reconcile.ClassBlocked {
			a.Log().Warn("sdn recovery", "err", err)
		}
		go sdn.Watch(context.WithoutCancel(ctx), every)
		return nil
	})
	a.OnClose(fw.Close)
	return c
}
