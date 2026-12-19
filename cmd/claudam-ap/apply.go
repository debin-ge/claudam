package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
)

// appliedRecord is /etc/claudam-ap/applied.json (04 §14.8). Address and the port
// range are what account put needs: its listen address and the ports it
// may use.
type appliedRecord struct {
	ConfigDigest string `json:"configDigest"`
	FilesDigest  string `json:"filesDigest"`
	AppliedAt    string `json:"appliedAt"`
	Address      string `json:"address"`
	PortLo       int    `json:"portLo"`
	PortHi       int    `json:"portHi"`
}

// managed are the three rendered files with the part each belongs to.
var managed = []struct{ path, part string }{
	{FileInterfaces, "network"},
	{FileNftables, "nftables"},
	{FileCommon, "sshd"},
}

func applyFail(stage, format string, a ...any) apapi.ApplyOutput {
	return apapi.ApplyOutput{Schema: apapi.Schema, OK: false, Stage: stage, Error: fmt.Sprintf(format, a...)}
}

func apply(ctx context.Context, e *env, stdin io.Reader) (apapi.ApplyOutput, int) {
	start := e.now()
	var in apapi.ApplyInput
	if code, msg := decodeInput(stdin, &in); code != apapi.ExitOK {
		return applyFail(apapi.StageValidate, "%s", msg), code
	}
	if err := apapi.ValidateApply(&in); err != nil {
		return applyFail(apapi.StageValidate, "%v", err), apapi.ExitInvalid
	}
	ifName, err := findInterface(e, in.Net.MAC)
	if err != nil {
		return applyFail(apapi.StageValidate, "%v", err), apapi.ExitInvalid
	}
	files, err := render(&in, ifName)
	if err != nil {
		return applyFail(apapi.StageRender, "%v", err), apapi.ExitPrecheck
	}
	want := map[string][]byte{FileInterfaces: files.interfaces, FileNftables: files.nftables, FileCommon: files.common}
	base, _ := apapi.ParsePorts(in.Listen.Ports)
	lo, hi := core.AccessPortRange(base)
	rec := appliedRecord{ConfigDigest: in.ConfigDigest, Address: netip.MustParsePrefix(in.Net.Address).Addr().String(), PortLo: lo, PortHi: hi}

	// Idempotent: the same digest and intact files change nothing.
	if old, ok := readApplied(e); ok && old.ConfigDigest == in.ConfigDigest && old.FilesDigest == filesDigest(e) && filesEqual(e, want) {
		return apapi.ApplyOutput{Schema: apapi.Schema, OK: true, ConfigDigest: in.ConfigDigest, Changed: []string{},
			Services: applyServices(ctx, e), DurationMs: e.now().Sub(start).Milliseconds()}, apapi.ExitOK
	}

	changed := []string{}
	for _, m := range managed {
		if !sameFile(e.abs(m.path), want[m.path], 0o644) {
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
		p := e.abs(m.path) + ".claudam-ap-new"
		if err := e.writeFile(p, want[m.path], 0o644, -1, -1); err != nil {
			return applyFail(apapi.StageRender, "writing %s failed", m.path), apapi.ExitPrecheck
		}
		tmp[m.path] = p
	}
	if out, code, err := e.run(ctx, "nft", "-c", "-f", tmp[FileNftables]); err != nil || code != 0 {
		return applyFail(apapi.StagePrecheck, "nft -c rejected the rules: %s", clean(out)), apapi.ExitPrecheck
	}
	if msg := checkCommon(ctx, e, tmp[FileCommon], rec.Address, lo); msg != "" {
		return applyFail(apapi.StagePrecheck, "%s", msg), apapi.ExitPrecheck
	}

	if len(changed) > 0 {
		backups, err := backup(e)
		if err != nil {
			return applyFail(apapi.StageInternal, "backing up the current files failed"), apapi.ExitInternal
		}
		for _, m := range managed {
			if err := os.Rename(tmp[m.path], e.abs(m.path)); err != nil {
				restore(e, backups)
				return applyFail(apapi.StageInternal, "replacing %s failed", m.path), apapi.ExitInternal
			}
			delete(tmp, m.path)
		}
		if stage, code, msg := restartChanged(ctx, e, changed); stage != "" {
			restore(e, backups)
			_, _, _ = restartChanged(ctx, e, changed)
			return applyFail(stage, "%s; the previous files were restored", clean(msg)), code
		}
	}
	rec.FilesDigest = filesDigest(e)
	rec.AppliedAt = e.now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(rec)
	if err := e.writeFile(e.abs(FileApplied), append(b, '\n'), 0o600, -1, -1); err != nil {
		return applyFail(apapi.StageInternal, "writing the applied record failed"), apapi.ExitInternal
	}
	return apapi.ApplyOutput{Schema: apapi.Schema, OK: true, ConfigDigest: in.ConfigDigest, Changed: changed,
		Services: applyServices(ctx, e), DurationMs: e.now().Sub(start).Milliseconds()}, apapi.ExitOK
}

func applyServices(ctx context.Context, e *env) map[string]string {
	return serviceStates(ctx, e, []string{"networking", "nftables"})
}

// findInterface maps net0's MAC to its name (never assume eth0).
func findInterface(e *env, mac string) (string, error) {
	ifs, err := e.ifaces()
	if err != nil {
		return "", errors.New("listing interfaces failed")
	}
	for _, i := range ifs {
		if strings.EqualFold(i.HardwareAddr.String(), mac) {
			return i.Name, nil
		}
	}
	return "", errors.New("net.mac: no interface has this MAC")
}

// checkCommon runs sshd -t on a configuration shaped like a group's that
// includes the new common.conf, with a throwaway host key (04 §14.8):
// common.conf alone has no host key and no listen address.
func checkCommon(ctx context.Context, e *env, common, addr string, port int) string {
	dir := e.abs(DirCheck)
	if err := mkdirAll(dir, 0o700); err != nil {
		return "creating the check directory failed"
	}
	key := filepath.Join(dir, "hostkey")
	conf := filepath.Join(dir, "sshd.conf")
	defer os.Remove(key)
	defer os.Remove(conf)
	pemKey, err := throwawayKey()
	if err != nil {
		return "generating a throwaway host key failed"
	}
	if err := e.writeFile(key, pemKey, 0o600, -1, -1); err != nil {
		return "writing the throwaway host key failed"
	}
	c := groupConf(common, netip.AddrPortFrom(netip.MustParseAddr(addr), uint16(port)).String(), key, "claudam-ap-check", filepath.Join(DirRun, "sshd.claudam-ap-check.pid"))
	if err := e.writeFile(conf, c, 0o600, -1, -1); err != nil {
		return "writing the check configuration failed"
	}
	if out, code, err := e.run(ctx, SSHDBin, "-t", "-f", conf); err != nil || code != 0 {
		return "sshd -t rejected common.conf: " + clean(out)
	}
	return ""
}

func throwawayKey() ([]byte, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(blk), nil
}

// restartChanged restarts, in the order network → nftables → the groups'
// sshd, only what changed (04 §14.8), then waits until each is up. It
// returns the failing stage, its exit code and a message.
func restartChanged(ctx context.Context, e *env, changed []string) (string, int, string) {
	has := func(p string) bool {
		for _, c := range changed {
			if c == p {
				return true
			}
		}
		return false
	}
	type step struct {
		svc, stage string
		code       int
		listen     string // sshd only
		pidFile    string
	}
	var steps []step
	if has("network") {
		steps = append(steps, step{svc: "networking", stage: apapi.StageNetwork, code: apapi.ExitNetwork})
	}
	if has("nftables") {
		steps = append(steps, step{svc: "nftables", stage: apapi.StageNftables, code: apapi.ExitNftables})
	}
	if has("sshd") {
		for _, id := range recordedGroups(e) {
			r, ok := readAccount(e, id)
			if !ok {
				continue
			}
			steps = append(steps, step{svc: service(id), stage: apapi.StageSSHD, code: apapi.ExitSSHD,
				listen: r.Listen, pidFile: filesOf(id).pid})
		}
	}
	for _, s := range steps {
		out, code, err := e.run(ctx, "rc-service", s.svc, "restart")
		if err != nil || code != 0 {
			return s.stage, s.code, s.svc + " did not start: " + out
		}
	}
	var last step
	msg := waitUp(ctx, e, func() string {
		ls := tcpListeners(e)
		for _, s := range steps {
			if st := serviceState(ctx, e, s.svc); st != "started" {
				last = s
				return s.svc + " is " + st
			}
			if s.listen != "" && !listening(e, ls, s.pidFile, s.listen) {
				last = s
				return s.svc + " is not listening on " + s.listen
			}
		}
		return ""
	})
	if msg != "" {
		return last.stage, last.code, msg
	}
	return "", 0, ""
}

// backupSet remembers, per file, whether it existed before.
type backupSet map[string]bool

func backup(e *env) (backupSet, error) {
	set := backupSet{}
	if err := mkdirAll(e.abs(DirBackup), 0o700); err != nil {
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
		if err := e.writeFile(filepath.Join(e.abs(DirBackup), filepath.Base(m.path)), b, 0o600, -1, -1); err != nil {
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
			_ = e.writeFile(e.abs(m.path), b, 0o644, -1, -1)
		}
	}
}

func readApplied(e *env) (appliedRecord, bool) {
	var r appliedRecord
	b, err := os.ReadFile(e.abs(FileApplied))
	if err != nil || json.Unmarshal(b, &r) != nil || r.ConfigDigest == "" {
		return r, false
	}
	return r, true
}

// filesDigest is each managed file's SHA-256, combined once more (as
// claudam-gw, 04 §6.4). A missing file counts as empty.
func filesDigest(e *env) string {
	var lines []string
	for _, m := range managed {
		b, _ := os.ReadFile(e.abs(m.path))
		lines = append(lines, m.path+" "+sha256Hex(b))
	}
	sort.Strings(lines)
	return "sha256:" + sha256Hex([]byte(strings.Join(lines, "\n")+"\n"))
}

func filesEqual(e *env, want map[string][]byte) bool {
	for p, w := range want {
		if !bytes.Equal(readOrNil(e.abs(p)), w) {
			return false
		}
	}
	return true
}

func readOrNil(p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	return b
}
