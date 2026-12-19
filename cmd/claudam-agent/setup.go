package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/probe"
	"claudam/internal/agent/setup"
)

// initCmd is `claudam-agent init` (04 §10.2): prints a JSON result on stdout.
func initCmd(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	root := fs.String("root", "/", "filesystem root (tests only)")
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := setup.Init(ctx, setup.Options{Paths: config.Paths{Root: *root}, Run: host.ExecRunner{Timeout: time.Minute}})
	if err != nil {
		return err
	}
	return printJSON(res)
}

// probeCmd is `claudam-agent probe` (04 §10.3): read-only; prints the report on
// stdout. The exit status is 0 whenever a report was produced; the caller
// reads `pass`.
func probeCmd(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	root := fs.String("root", "/", "filesystem root (tests only)")
	record := fs.String("record", "", "directory to store redacted PVE responses in (06 M2)")
	noEgress := fs.Bool("no-egress", false, "skip the outbound HTTPS checks")
	trialWrite := fs.Bool("trial", false, "trial writes: create and remove a temporary VNet and VM (changes PVE; 04 §10.3)")
	_ = fs.Parse(args)

	paths := config.Detect(*root)
	y, err := config.LoadAgentYAML(paths.AgentYAML())
	if err != nil {
		return err
	}
	tokenFile := paths.PVEToken()
	if y.PVE.TokenFile != "" {
		tokenFile = paths.Abs(y.PVE.TokenFile)
	}
	id, secret, err := pve.LoadToken(tokenFile)
	if err != nil {
		return fmt.Errorf("pve token (run claudam-agent init first): %w", err)
	}
	cfg := pve.Config{Endpoint: y.PVE.Endpoint, Node: y.Node, TokenID: id, TokenSecret: secret,
		CertFingerprint: y.PVE.CertFingerprint, RequestTimeout: 30 * time.Second}
	var rec *probe.Recorder
	if *record != "" {
		if err := os.MkdirAll(*record, 0o700); err != nil {
			return err
		}
		rec = &probe.Recorder{Dir: *record}
		cfg.Record = rec.Record
	}
	if *trialWrite {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		rep := probe.Trial(ctx, probe.TrialEnv{Paths: paths, Y: y, PVE: pve.New(cfg), Run: host.ExecRunner{Timeout: time.Minute}})
		if rec != nil {
			if errs := rec.Errors(); len(errs) > 0 {
				fmt.Fprintln(os.Stderr, "claudam-agent probe: recording:", errors.Join(errs...))
			}
		}
		return printJSON(rep)
	}
	env := probe.Env{Paths: paths, Y: y, PVE: pve.New(cfg), Run: host.ExecRunner{Timeout: time.Minute}}
	if !*noEgress {
		env.HTTP = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rep := probe.Run(ctx, env)
	if rec != nil {
		if errs := rec.Errors(); len(errs) > 0 {
			fmt.Fprintln(os.Stderr, "claudam-agent probe: recording:", errors.Join(errs...))
		}
	}
	return printJSON(rep)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
