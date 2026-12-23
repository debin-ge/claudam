package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"claudam/internal/guest/gwapi"
)

// maxInput bounds stdin (the Guest Agent's input-data limit, 07 §2.1).
const maxInput = 64 * 1024

// appliedRecord is /etc/claudam-gw/applied.json (04 §6.1).
type appliedRecord struct {
	ConfigDigest  string `json:"configDigest"`
	SecretVersion int64  `json:"secretVersion"`
	FilesDigest   string `json:"filesDigest"`
	AppliedAt     string `json:"appliedAt"`
	// ServicePorts are the service ports of that input: closing one of
	// them needs a sing-box restart (04 §6.2).
	ServicePorts []int `json:"servicePorts,omitempty"`
}

// managed are the three rendered files with the service each belongs to.
var managed = []struct{ path, part string }{
	{FileInterfaces, "network"},
	{FileNftables, "nftables"},
	{FileSingBox, "sing-box"},
}

func fail(stage, format string, a ...any) gwapi.ApplyOutput {
	return gwapi.ApplyOutput{Schema: gwapi.Schema, OK: false, Stage: stage, Error: fmt.Sprintf(format, a...)}
}

// scrubber removes the proxy credentials from any text that leaves claudam-gw
// (tool output quoted in an error, 04 §6.2: error never carries them).
type scrubber []string

func (s scrubber) clean(text string) string {
	for _, v := range s {
		if v != "" {
			text = strings.ReplaceAll(text, v, "<redacted>")
		}
	}
	if len(text) > 512 {
		text = text[:512]
	}
	return strings.TrimSpace(text)
}

func apply(ctx context.Context, e *env, stdin io.Reader) (gwapi.ApplyOutput, int) {
	start := e.now()
	raw, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err != nil {
		return fail(gwapi.StageInternal, "reading stdin failed"), gwapi.ExitInternal
	}
	if len(raw) > maxInput {
		return fail(gwapi.StageValidate, "input larger than %d bytes", maxInput), gwapi.ExitInvalid
	}
	var head struct {
		Schema *int `json:"schema"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return fail(gwapi.StageValidate, "input is not a JSON object"), gwapi.ExitInvalid
	}
	if head.Schema == nil {
		return fail(gwapi.StageValidate, "schema: missing"), gwapi.ExitInvalid
	}
	if *head.Schema != gwapi.Schema {
		return fail(gwapi.StageValidate, "schema %d not supported", *head.Schema), gwapi.ExitSchema
	}
	var in gwapi.ApplyInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		// Decoder errors name fields and types, never values.
		return fail(gwapi.StageValidate, "%v", err), gwapi.ExitInvalid
	}
	if dec.More() {
		return fail(gwapi.StageValidate, "trailing data after the JSON object"), gwapi.ExitInvalid
	}
	if err := gwapi.Validate(&in); err != nil {
		return fail(gwapi.StageValidate, "%v", err), gwapi.ExitInvalid
	}
	scrub := scrubber{in.Proxy.Password, in.Proxy.Username}

	egIf, lanIf, err := findInterfaces(e, in.Egress.MAC, in.Inner.MAC)
	if err != nil {
		return fail(gwapi.StageValidate, "%v", err), gwapi.ExitInvalid
	}
	files, err := render(&in, egIf, lanIf)
	if err != nil {
		return fail(gwapi.StageRender, "%v", err), gwapi.ExitPrecheck
	}
	want := map[string][]byte{FileInterfaces: files.interfaces, FileNftables: files.nftables, FileSingBox: files.singBox}

	// Idempotent: the same digest and intact files change nothing.
	rec, ok := readApplied(e)
	// settled: the files in place are those of the last apply that finished,
	// so the services run with them. Otherwise an earlier apply was cut
	// short, or the files were touched, and what runs is not known.
	settled := ok && rec.FilesDigest == filesDigest(e)
	if settled && rec.ConfigDigest == in.ConfigDigest && filesEqual(e, want) {
		return gwapi.ApplyOutput{Schema: gwapi.Schema, OK: true, ConfigDigest: in.ConfigDigest, Changed: []string{},
			Services: services(ctx, e), DurationMs: e.now().Sub(start).Milliseconds()}, gwapi.ExitOK
	}

	var changed []string
	for _, m := range managed {
		cur, err := os.ReadFile(e.abs(m.path))
		if err != nil || !bytes.Equal(cur, want[m.path]) {
			changed = append(changed, m.part)
		}
	}

	// Render to temporary files and check them before touching anything.
	tmp := map[string]string{}
	defer func() {
		for _, p := range tmp {
			_ = os.Remove(p)
		}
	}()
	for _, m := range managed {
		p := e.abs(m.path) + ".claudam-gw-new"
		if err := writeFile(p, want[m.path], fileMode(m.path)); err != nil {
			return fail(gwapi.StageRender, "writing %s failed", m.path), gwapi.ExitPrecheck
		}
		tmp[m.path] = p
	}
	if out, code, err := e.run(ctx, "nft", "-c", "-f", tmp[FileNftables]); err != nil || code != 0 {
		return fail(gwapi.StagePrecheck, "nft -c rejected the rules: %s", scrub.clean(out)), gwapi.ExitPrecheck
	}
	if out, code, err := e.run(ctx, SingBoxBin, "check", "-c", tmp[FileSingBox]); err != nil || code != 0 {
		return fail(gwapi.StagePrecheck, "sing-box check rejected the configuration: %s", scrub.clean(out)), gwapi.ExitPrecheck
	}

	if len(changed) > 0 || !settled {
		backups, err := backup(e)
		if err != nil {
			return fail(gwapi.StageInternal, "backing up the current files failed"), gwapi.ExitInternal
		}
		for _, m := range managed {
			if err := os.Rename(tmp[m.path], e.abs(m.path)); err != nil {
				restore(e, backups)
				return fail(gwapi.StageInternal, "replacing %s failed", m.path), gwapi.ExitInternal
			}
			delete(tmp, m.path)
		}
		what := restarts{network: slices.Contains(changed, "network")}
		// sing-box carries every connection of this group, the work VM's own
		// too, so it is only restarted when it has to be (04 §6.2). A port
		// that was closed is such a case although its configuration does not
		// name the ports: connections already open no longer pass the rules
		// and would go on for as long as they like.
		what.singBox = what.network || !settled || slices.Contains(changed, "sing-box") ||
			portClosed(rec.ServicePorts, in.Services) || !singBoxUp(ctx, e)
		if stage, code, msg := restartServicesOf(ctx, e, what); stage != "" {
			restore(e, backups)
			what.singBox = true
			_, _, _ = restartServicesOf(ctx, e, what)
			return fail(stage, "%s; the previous files were restored", scrub.clean(msg)), code
		}
	}
	if err := enableSingBox(ctx, e); err != nil {
		return fail(gwapi.StageSingBox, "enabling sing-box at boot failed"), gwapi.ExitSingBox
	}
	rec = appliedRecord{ConfigDigest: in.ConfigDigest, SecretVersion: in.Proxy.SecretVersion, FilesDigest: filesDigest(e),
		AppliedAt: e.now().UTC().Format(time.RFC3339)}
	if in.Services != nil {
		rec.ServicePorts = in.Services.Ports
	}
	b, _ := json.Marshal(rec)
	if err := writeFile(e.abs(FileApplied), append(b, '\n'), 0o600); err != nil {
		return fail(gwapi.StageInternal, "writing the applied record failed"), gwapi.ExitInternal
	}
	if changed == nil {
		changed = []string{}
	}
	return gwapi.ApplyOutput{Schema: gwapi.Schema, OK: true, ConfigDigest: in.ConfigDigest, Changed: changed,
		Services: services(ctx, e), DurationMs: e.now().Sub(start).Milliseconds()}, gwapi.ExitOK
}

func fileMode(path string) fs.FileMode {
	if path == FileSingBox {
		return 0o600
	}
	return 0o644
}

// findInterfaces maps the two MACs to interface names (04 §6.2: never
// assume eth0/eth1 order).
func findInterfaces(e *env, egMAC, lanMAC string) (string, string, error) {
	ifs, err := e.ifaces()
	if err != nil {
		return "", "", fmt.Errorf("listing interfaces failed")
	}
	var eg, lan string
	for _, i := range ifs {
		switch {
		case strings.EqualFold(i.HardwareAddr.String(), egMAC):
			eg = i.Name
		case strings.EqualFold(i.HardwareAddr.String(), lanMAC):
			lan = i.Name
		}
	}
	if eg == "" {
		return "", "", errors.New("egress.mac: no interface has this MAC")
	}
	if lan == "" {
		return "", "", errors.New("inner.mac: no interface has this MAC")
	}
	return eg, lan, nil
}

// portClosed reports whether a port open at the last apply no longer is.
func portClosed(before []int, now *gwapi.Services) bool {
	return slices.ContainsFunc(before, func(p int) bool { return now == nil || !slices.Contains(now.Ports, p) })
}

// singBoxUp reports whether sing-box runs with everything the configuration
// in place wants it to listen on.
func singBoxUp(ctx context.Context, e *env) bool {
	stage, _, _ := servicesUp(ctx, e, serviceSteps[2:])
	return stage == ""
}

// restarts says which of the optional restarts an apply needs; nftables is
// always restarted.
type restarts struct{ network, singBox bool }

type serviceStep struct {
	svc, stage string
	code       int
}

// serviceSteps are the services in start order.
var serviceSteps = []serviceStep{
	{"networking", gwapi.StageNetwork, gwapi.ExitNetwork},
	{"nftables", gwapi.StageNftables, gwapi.ExitNftables},
	{"sing-box", gwapi.StageSingBox, gwapi.ExitSingBox},
}

// restartServicesOf restarts in the order network, nftables, sing-box and
// waits until they are up. It returns the failing stage, its exit code and a
// message.
func restartServicesOf(ctx context.Context, e *env, what restarts) (string, int, string) {
	for _, s := range serviceSteps {
		if s.svc == "networking" && !what.network || s.svc == "sing-box" && !what.singBox {
			continue
		}
		out, code, err := e.run(ctx, "rc-service", s.svc, "restart")
		if err != nil || code != 0 {
			return s.stage, s.code, s.svc + " did not start: " + out
		}
	}
	// supervise-daemon reports a start before the program has read its
	// configuration, and keeps reporting "started" while it respawns a
	// sing-box that exits at once (respawn_max=0; 04 §6.8). Up means: both
	// services "started" and sing-box itself listening on its ports.
	wait := func(d time.Duration) bool {
		if d <= 0 {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	deadline := e.now().Add(e.settle + e.upWait)
	wait(e.settle)
	for {
		stage, code, msg := servicesUp(ctx, e, serviceSteps[1:])
		if stage == "" {
			return "", 0, ""
		}
		if !e.now().Before(deadline) || !wait(e.upPoll) {
			return stage, code, msg
		}
	}
}

// servicesUp checks the services once; see restartServicesOf.
func servicesUp(ctx context.Context, e *env, steps []serviceStep) (string, int, string) {
	for _, s := range steps {
		if st := serviceState(ctx, e, s.svc); st != "started" {
			return s.stage, s.code, s.svc + " is " + st
		}
	}
	var missing []string
	for p, ok := range listeners(e) {
		if !ok {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return gwapi.StageSingBox, gwapi.ExitSingBox, "sing-box is not listening on " + strings.Join(missing, ", ")
	}
	return "", 0, ""
}

// restartServices is `claudam-gw restart-services` (04 §6.6).
func restartServices(ctx context.Context, e *env) (gwapi.RestartOutput, int) {
	stage, code, msg := restartServicesOf(ctx, e, restarts{singBox: true})
	out := gwapi.RestartOutput{Schema: gwapi.Schema, OK: stage == "", Services: services(ctx, e)}
	if stage != "" {
		// Service output never holds the password, but scrub anyway.
		cfg, _ := readSingBox(e)
		out.Error = credsScrubber(cfg).clean(msg)
		return out, code
	}
	return out, gwapi.ExitOK
}

func services(ctx context.Context, e *env) map[string]string {
	return map[string]string{
		"networking": serviceState(ctx, e, "networking"),
		"nftables":   serviceState(ctx, e, "nftables"),
		"sing-box":   serviceState(ctx, e, "sing-box"),
	}
}

func enableSingBox(ctx context.Context, e *env) error {
	if _, err := os.Lstat(e.abs(RunlevelLink)); err == nil {
		return nil
	}
	_, code, err := e.run(ctx, "rc-update", "add", "sing-box", "default")
	if err != nil || code != 0 {
		return errors.New("rc-update failed")
	}
	return nil
}

// backupSet remembers, per file, whether it existed before.
type backupSet map[string]bool

func backup(e *env) (backupSet, error) {
	set := backupSet{}
	if err := os.MkdirAll(e.abs(DirBackup), 0o700); err != nil {
		return nil, err
	}
	for _, m := range managed {
		b, err := os.ReadFile(e.abs(m.path))
		if errors.Is(err, fs.ErrNotExist) {
			set[m.path] = false
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := writeFile(filepath.Join(e.abs(DirBackup), filepath.Base(m.path)), b, 0o600); err != nil {
			return nil, err
		}
		set[m.path] = true
	}
	return set, nil
}

func restore(e *env, set backupSet) {
	for _, m := range managed {
		existed, ok := set[m.path]
		if !ok {
			continue
		}
		if !existed {
			_ = os.Remove(e.abs(m.path))
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.abs(DirBackup), filepath.Base(m.path)))
		if err == nil {
			_ = writeFile(e.abs(m.path), b, fileMode(m.path))
		}
	}
}

// writeFile writes atomically (temporary file, fsync, rename).
func writeFile(path string, b []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".claudam-gw-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readApplied(e *env) (appliedRecord, bool) {
	var r appliedRecord
	b, err := os.ReadFile(e.abs(FileApplied))
	if err != nil || json.Unmarshal(b, &r) != nil || r.ConfigDigest == "" {
		return r, false
	}
	return r, true
}

// filesDigest is 04 §6.4: each file's SHA-256, combined once more. A
// missing file counts as empty.
func filesDigest(e *env) string {
	var lines []string
	for _, m := range managed {
		b, _ := os.ReadFile(e.abs(m.path))
		s := sha256.Sum256(b)
		lines = append(lines, m.path+" "+hex.EncodeToString(s[:]))
	}
	sort.Strings(lines)
	s := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	return "sha256:" + hex.EncodeToString(s[:])
}

func filesEqual(e *env, want map[string][]byte) bool {
	for p, w := range want {
		b, err := os.ReadFile(e.abs(p))
		if err != nil || !bytes.Equal(b, w) {
			return false
		}
	}
	return true
}

func readSingBox(e *env) (singBoxConfig, error) {
	var c singBoxConfig
	b, err := os.ReadFile(e.abs(FileSingBox))
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func credsScrubber(c singBoxConfig) scrubber {
	var s scrubber
	for _, o := range c.Outbounds {
		s = append(s, o.Password, o.Username)
	}
	return s
}

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }
