package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"strings"
	"time"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
)

// accountRecord is /etc/claudam-ap/accounts/<id>.json (04 §14.8). It is written
// last, so its presence means every file it lists was in place.
type accountRecord struct {
	AccountDigest      string            `json:"accountDigest"`
	PlatformKeyVersion int64             `json:"platformKeyVersion"`
	HostKeyVersion     int64             `json:"hostKeyVersion"`
	Port               int               `json:"port"`
	Listen             string            `json:"listen"`
	Files              map[string]string `json:"files"`
	WrittenAt          string            `json:"writtenAt"`
}

func readAccount(e *env, id string) (accountRecord, bool) {
	var r accountRecord
	b, err := os.ReadFile(e.abs(filesOf(id).record))
	if err != nil || json.Unmarshal(b, &r) != nil || r.AccountDigest == "" || r.Listen == "" {
		return r, false
	}
	return r, true
}

// accountFileSet are the files a record lists with their digests.
func accountFileSet(id string) []string {
	f := filesOf(id)
	return []string{f.keys, f.known, f.relay, f.hostKey, f.platform, f.conf, f.confD}
}

// partOrder is the order of AccountPutOutput.Changed.
var partOrder = []string{apapi.PartAccount, apapi.PartKeys, apapi.PartKnown, apapi.PartRelay,
	apapi.PartPlatformKey, apapi.PartHostKey, apapi.PartSSHD}

type parts map[string]bool

func (p parts) list() []string {
	out := []string{}
	for _, k := range partOrder {
		if p[k] {
			out = append(out, k)
		}
	}
	return out
}

func putFail(tenant, stage, format string, a ...any) apapi.AccountPutOutput {
	return apapi.AccountPutOutput{Schema: apapi.Schema, OK: false, Tenant: tenant, Stage: stage, Error: fmt.Sprintf(format, a...)}
}

// wantFile is one file of a group with its content, mode, owner and part.
type wantFile struct {
	path     string
	content  []byte
	mode     fs.FileMode
	uid, gid int // -1: root, as created
	part     string
	restart  bool // a change needs this group's sshd restarted
}

// groupUp: the service is started and its own process listens on listen.
func groupUp(ctx context.Context, e *env, id, listen string) string {
	if st := serviceState(ctx, e, service(id)); st != "started" {
		return service(id) + " is " + st
	}
	if !listening(e, tcpListeners(e), filesOf(id).pid, listen) {
		return service(id) + " is not listening on " + listen
	}
	return ""
}

// accountPut is `claudam-ap account put` (04 §14.7, §14.8).
func accountPut(ctx context.Context, e *env, stdin io.Reader) (apapi.AccountPutOutput, int) {
	start := e.now()
	var in apapi.AccountPutInput
	if code, msg := decodeInput(stdin, &in); code != apapi.ExitOK {
		return putFail("", apapi.StageValidate, "%s", msg), code
	}
	if err := apapi.ValidateAccountPut(&in); err != nil {
		return putFail(tenantOf(in.Tenant), apapi.StageValidate, "%v", err), apapi.ExitInvalid
	}
	id := in.Tenant
	f := filesOf(id)
	hostKeyFP, err := apapi.HostKeyFingerprint(in.HostKey.PrivateKey)
	if err != nil {
		return putFail(id, apapi.StageValidate, "hostKey.privateKey: %v", err), apapi.ExitInvalid
	}

	// Preconditions (exit 20).
	applied, ok := readApplied(e)
	if !ok {
		return putFail(id, apapi.StagePrecheck, "claudam-ap apply has not run"), apapi.ExitPrecheck
	}
	if in.Port < applied.PortLo || in.Port > applied.PortHi {
		return putFail(id, apapi.StagePrecheck, "port is outside the applied range %d:%d", applied.PortLo, applied.PortHi), apapi.ExitPrecheck
	}
	for _, other := range recordedGroups(e) {
		if r, ok := readAccount(e, other); ok && other != id && r.Port == in.Port {
			return putFail(id, apapi.StagePrecheck, "port %d is held by account %s", in.Port, other), apapi.ExitPrecheck
		}
	}
	gid, ok := groupGID(e, TenantGroup)
	if !ok {
		return putFail(id, apapi.StagePrecheck, "group %s is missing", TenantGroup), apapi.ExitPrecheck
	}
	if u, ok := readPasswd(e)[id]; ok && u.gid != gid {
		return putFail(id, apapi.StagePrecheck, "a system account with this name exists outside %s", TenantGroup), apapi.ExitPrecheck
	}
	addr, err := netip.ParseAddr(applied.Address)
	if err != nil {
		return putFail(id, apapi.StagePrecheck, "the applied record has no listen address"), apapi.ExitPrecheck
	}
	listen := netip.AddrPortFrom(addr, uint16(in.Port)).String()

	want := []wantFile{
		{path: f.keys, content: []byte(strings.Join(in.AuthorizedKeys, "\n") + "\n"), mode: 0o644, uid: -1, gid: -1, part: apapi.PartKeys},
		{path: f.known, content: []byte("claudam-work " + in.WorkHostKey + "\n"), mode: 0o644, uid: -1, gid: -1, part: apapi.PartKnown},
		{path: f.relay, content: fmt.Appendf(nil, "%s %d\n", in.Relay.Address, in.Relay.Port), mode: 0o644, uid: -1, gid: -1, part: apapi.PartRelay},
		{path: f.hostKey, content: pemBytes(in.HostKey.PrivateKey), mode: 0o600, uid: -1, gid: -1, part: apapi.PartHostKey, restart: true},
		{path: f.conf, content: groupConf(FileCommon, listen, f.hostKey, id, f.pid), mode: 0o644, uid: -1, gid: -1, part: apapi.PartSSHD, restart: true},
		{path: f.confD, content: confD(id), mode: 0o644, uid: -1, gid: -1, part: apapi.PartSSHD, restart: true},
		// The platform key's owner is filled in once the account exists.
		{path: f.platform, content: pemBytes(in.PlatformKey.PrivateKey), mode: 0o400, part: apapi.PartPlatformKey},
	}

	// Nothing to do: the same digest, every file and the account intact,
	// and the group's sshd listening.
	if rec, ok := readAccount(e, id); ok && rec.AccountDigest == in.AccountDigest && rec.Listen == listen &&
		accountIntact(e, id, rec, tenantUsers(e)) && groupUp(ctx, e, id, listen) == "" {
		u := readPasswd(e)[id]
		same := true
		for _, w := range want {
			if w.path == f.platform {
				w.uid, w.gid = u.uid, u.gid
			}
			if !fileMatches(e, w) {
				same = false
				break
			}
		}
		if same {
			return apapi.AccountPutOutput{Schema: apapi.Schema, OK: true, Tenant: id, AccountDigest: in.AccountDigest,
				Changed: []string{}, HostKeyFingerprint: hostKeyFP, DurationMs: e.now().Sub(start).Milliseconds()}, apapi.ExitOK
		}
	}

	// Check the group's configuration with the new key before touching
	// anything (sshd -t loads the host key).
	if msg := checkGroup(ctx, e, id, listen, pemBytes(in.HostKey.PrivateKey)); msg != "" {
		return putFail(id, apapi.StagePrecheck, "%s", msg), apapi.ExitPrecheck
	}

	_, hadRecord := readAccount(e, id)
	changed := parts{}

	// The system account: in claudamtenant, home /home/<id>, shell /bin/sh,
	// password field "*".
	if _, ok := readPasswd(e)[id]; !ok {
		out, _, _ := e.run(ctx, "adduser", "-D", "-G", TenantGroup, "-s", "/bin/sh", "-h", f.home, id)
		if _, ok := readPasswd(e)[id]; !ok {
			return putFail(id, apapi.StageInternal, "adduser failed: %s", clean(out)), apapi.ExitInternal
		}
		changed[apapi.PartAccount] = true
	}
	u := readPasswd(e)[id]
	if u.gid != gid {
		return putFail(id, apapi.StageInternal, "the new account is not in %s", TenantGroup), apapi.ExitInternal
	}
	if u.home != f.home || u.shell != "/bin/sh" {
		if err := editLine(e, FilePasswd, id, func(fl []string) []string {
			if len(fl) == 7 {
				fl[5], fl[6] = f.home, "/bin/sh"
			}
			return fl
		}); err != nil {
			return putFail(id, apapi.StageInternal, "fixing the account's home and shell failed"), apapi.ExitInternal
		}
		changed[apapi.PartAccount] = true
	}
	if pw, ok := shadowField(e, id); !ok || pw != "*" {
		if err := setShadowStar(e, id); err != nil {
			return putFail(id, apapi.StageInternal, "setting the password field failed"), apapi.ExitInternal
		}
		changed[apapi.PartAccount] = true
	}
	if c, err := ensureHome(e, f.home, u.uid, u.gid); err != nil {
		return putFail(id, apapi.StageInternal, "%v", err), apapi.ExitInternal
	} else if c {
		changed[apapi.PartAccount] = true
	}

	// The files; the old content of what changes is kept for a rollback.
	type saved struct {
		w   wantFile
		old []byte // nil: did not exist
	}
	var rewritten []saved
	restart := false
	for i := range want {
		w := want[i]
		if w.path == f.platform {
			w.uid, w.gid = u.uid, u.gid
		}
		if fileMatches(e, w) {
			continue
		}
		old, err := os.ReadFile(e.abs(w.path))
		if err != nil {
			old = nil
		}
		if err := e.writeFile(e.abs(w.path), w.content, w.mode, w.uid, w.gid); err != nil {
			return putFail(id, apapi.StageInternal, "writing %s failed", w.path), apapi.ExitInternal
		}
		rewritten = append(rewritten, saved{w, old})
		changed[w.part] = true
		restart = restart || w.restart
	}
	if l, err := os.Readlink(e.abs(f.initD)); err != nil || l != "sshd" {
		_ = os.Remove(e.abs(f.initD))
		if err := os.Symlink("sshd", e.abs(f.initD)); err != nil {
			return putFail(id, apapi.StageInternal, "linking the service failed"), apapi.ExitInternal
		}
		changed[apapi.PartSSHD] = true
		restart = true
	}
	if !exists(e.abs(f.runlevel)) {
		if out, code, err := e.run(ctx, "rc-update", "add", service(id), "default"); err != nil || code != 0 {
			return putFail(id, apapi.StageSSHD, "rc-update add failed: %s", clean(out)), apapi.ExitSSHD
		}
		changed[apapi.PartSSHD] = true
	}
	if restart || groupUp(ctx, e, id, listen) != "" {
		changed[apapi.PartSSHD] = true
		msg := ""
		if out, code, err := e.run(ctx, "rc-service", service(id), "restart"); err != nil || code != 0 {
			msg = service(id) + " did not start: " + clean(out)
		} else {
			msg = waitUp(ctx, e, func() string { return groupUp(ctx, e, id, listen) })
		}
		if msg != "" {
			if hadRecord {
				// Put the group's previous files back and restart it.
				for _, s := range rewritten {
					if s.old == nil {
						_ = os.Remove(e.abs(s.w.path))
					} else {
						_ = e.writeFile(e.abs(s.w.path), s.old, s.w.mode, s.w.uid, s.w.gid)
					}
				}
				_, _, _ = e.run(ctx, "rc-service", service(id), "restart")
				return putFail(id, apapi.StageSSHD, "%s; the previous files were restored", clean(msg)), apapi.ExitSSHD
			}
			_, _, _ = e.run(ctx, "rc-service", service(id), "stop")
			_, _, _ = e.run(ctx, "rc-update", "del", service(id), "default")
			return putFail(id, apapi.StageSSHD, "%s; the new group's sshd was stopped", clean(msg)), apapi.ExitSSHD
		}
	}

	rec := accountRecord{AccountDigest: in.AccountDigest, PlatformKeyVersion: in.PlatformKey.SecretVersion,
		HostKeyVersion: in.HostKey.SecretVersion, Port: in.Port, Listen: listen, Files: map[string]string{},
		WrittenAt: e.now().UTC().Format(time.RFC3339)}
	for _, p := range accountFileSet(id) {
		rec.Files[p] = fileHash(e.abs(p))
	}
	b, _ := json.Marshal(rec)
	if err := e.writeFile(e.abs(f.record), append(b, '\n'), 0o600, -1, -1); err != nil {
		return putFail(id, apapi.StageInternal, "writing the account record failed"), apapi.ExitInternal
	}
	return apapi.AccountPutOutput{Schema: apapi.Schema, OK: true, Tenant: id, AccountDigest: in.AccountDigest,
		Changed: changed.list(), HostKeyFingerprint: hostKeyFP, DurationMs: e.now().Sub(start).Milliseconds()}, apapi.ExitOK
}

// tenantOf echoes a tenant id back only when it is one.
func tenantOf(s string) string {
	if core.ValidTenantID(s) {
		return s
	}
	return ""
}

// pemBytes ends a PEM text with exactly one newline, as ssh-keygen writes it.
func pemBytes(s string) []byte { return []byte(strings.TrimRight(s, "\n") + "\n") }

// fileMatches: content, mode and, for a tenant-owned file, owner.
func fileMatches(e *env, w wantFile) bool {
	if !sameFile(e.abs(w.path), w.content, w.mode) {
		return false
	}
	if w.uid >= 0 {
		uid, gid, ok := e.owner(e.abs(w.path))
		return ok && uid == w.uid && gid == w.gid
	}
	return true
}

// ensureHome makes /home/<id> a directory with mode 0700 owned by the
// account. It reports whether anything changed.
func ensureHome(e *env, home string, uid, gid int) (bool, error) {
	p := e.abs(home)
	fi, err := os.Lstat(p)
	changed := false
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(p, 0o700); err != nil {
			return false, errors.New("creating the home directory failed")
		}
		changed = true
	case err != nil:
		return false, errors.New("reading the home directory failed")
	case !fi.IsDir():
		return false, errors.New("the home path is not a directory")
	}
	if fi, err = os.Lstat(p); err != nil {
		return false, errors.New("reading the home directory failed")
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(p, 0o700); err != nil {
			return false, errors.New("setting the home directory's mode failed")
		}
		changed = true
	}
	if u, g, ok := e.owner(p); !ok || u != uid || g != gid {
		if err := e.chown(p, uid, gid); err != nil {
			return false, errors.New("setting the home directory's owner failed")
		}
		changed = true
	}
	return changed, nil
}

// checkGroup runs sshd -t on the group's configuration with the new host
// key in a scratch place (04 §14.8).
func checkGroup(ctx context.Context, e *env, id, listen string, key []byte) string {
	dir := e.abs(DirCheck)
	if err := mkdirAll(dir, 0o700); err != nil {
		return "creating the check directory failed"
	}
	keyPath := dir + "/" + id + ".key"
	confPath := dir + "/" + id + ".conf"
	defer os.Remove(keyPath)
	defer os.Remove(confPath)
	if err := e.writeFile(keyPath, key, 0o600, -1, -1); err != nil {
		return "writing the host key for the check failed"
	}
	if err := e.writeFile(confPath, groupConf(FileCommon, listen, keyPath, id, filesOf(id).pid), 0o600, -1, -1); err != nil {
		return "writing the configuration for the check failed"
	}
	if out, code, err := e.run(ctx, SSHDBin, "-t", "-f", confPath); err != nil || code != 0 {
		// sshd names the key file, never its content.
		return "sshd -t rejected the group's configuration: " + clean(out)
	}
	return ""
}

// editLine rewrites the line of name in a colon-separated file (passwd),
// keeping the file's mode and owner.
func editLine(e *env, file, name string, edit func([]string) []string) error {
	path := e.abs(file)
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	found := false
	for i, l := range lines {
		fl := strings.Split(l, ":")
		if fl[0] == name && len(fl) > 1 {
			lines[i] = strings.Join(edit(fl), ":")
			found = true
		}
	}
	if !found {
		return errors.New("no entry")
	}
	uid, gid, ok := e.owner(path)
	if !ok {
		uid, gid = -1, -1
	}
	return e.writeFile(path, []byte(strings.Join(lines, "\n")), fi.Mode().Perm(), uid, gid)
}

func deleteFail(tenant, stage, format string, a ...any) apapi.AccountDeleteOutput {
	return apapi.AccountDeleteOutput{Schema: apapi.Schema, OK: false, Tenant: tenant, Stage: stage, Error: fmt.Sprintf(format, a...)}
}

// accountDelete is `claudam-ap account delete` (04 §14.7, §14.8): cut access
// first, then remove the account and its files, the record last.
func accountDelete(ctx context.Context, e *env, stdin io.Reader) (apapi.AccountDeleteOutput, int) {
	start := e.now()
	var in apapi.TenantInput
	if code, msg := decodeInput(stdin, &in); code != apapi.ExitOK {
		return deleteFail("", apapi.StageValidate, "%s", msg), code
	}
	if err := apapi.ValidateTenantInput(&in); err != nil {
		return deleteFail(tenantOf(in.Tenant), apapi.StageValidate, "%v", err), apapi.ExitInvalid
	}
	id := in.Tenant
	f := filesOf(id)
	user, isTenant := tenantUsers(e)[id]
	_, inPasswd := readPasswd(e)[id]
	existed := isTenant
	for _, p := range []string{f.record, f.conf, f.confD, f.initD, f.runlevel, f.hostKey, f.keys, f.known, f.relay} {
		existed = existed || exists(e.abs(p))
	}

	// 1. Cut access: the group's public keys first (sshd reads them on
	// every connection, so no new login gets in even if a failure further
	// down leaves the sshd to be started again), then stop the group's
	// sshd and keep it from starting at boot; end every process of the
	// account.
	if err := os.Remove(e.abs(f.keys)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return deleteFail(id, apapi.StageInternal, "removing %s failed", f.keys), apapi.ExitInternal
	}
	if exists(e.abs(f.initD)) {
		_, _, _ = e.run(ctx, "rc-service", service(id), "stop")
	}
	if exists(e.abs(f.runlevel)) {
		_, _, _ = e.run(ctx, "rc-update", "del", service(id), "default")
		if exists(e.abs(f.runlevel)) {
			return deleteFail(id, apapi.StageSSHD, "rc-update del failed"), apapi.ExitInternal
		}
	}
	if pid := pidFromFile(e.abs(f.pid)); pid > 0 {
		for _, p := range procs(e) {
			if p.pid == pid && p.uid == 0 && strings.HasPrefix(p.comm, "sshd") {
				_ = e.kill(pid)
			}
		}
	}
	if isTenant {
		if err := killAll(ctx, e, user.uid); err != nil {
			return deleteFail(id, apapi.StageInternal, "%v", err), apapi.ExitInternal
		}
	}

	// 2. The account, its home and its files. A system account outside
	// claudamtenant is never claudam-ap's: it and its home are left alone.
	if isTenant {
		out, _, _ := e.run(ctx, "deluser", id)
		if _, still := readPasswd(e)[id]; still {
			return deleteFail(id, apapi.StageInternal, "deluser failed: %s", clean(out)), apapi.ExitInternal
		}
	}
	if isTenant || !inPasswd {
		if fi, err := os.Lstat(e.abs(f.home)); err == nil && fi.IsDir() {
			if err := os.RemoveAll(e.abs(f.home)); err != nil {
				return deleteFail(id, apapi.StageInternal, "removing the home directory failed"), apapi.ExitInternal
			}
		}
	}
	for _, p := range []string{f.conf, f.confD, f.initD, f.hostKey, f.keys, f.known, f.relay, f.pid} {
		if err := os.Remove(e.abs(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return deleteFail(id, apapi.StageInternal, "removing %s failed", p), apapi.ExitInternal
		}
	}

	// 3. The record, last.
	if err := os.Remove(e.abs(f.record)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return deleteFail(id, apapi.StageInternal, "removing the account record failed"), apapi.ExitInternal
	}
	return apapi.AccountDeleteOutput{Schema: apapi.Schema, OK: true, Tenant: id, Existed: existed,
		DurationMs: e.now().Sub(start).Milliseconds()}, apapi.ExitOK
}

// killAll ends every process of uid, a few rounds in case one forks.
func killAll(ctx context.Context, e *env, uid int) error {
	if uid == 0 {
		return errors.New("refusing to end root's processes")
	}
	for range 10 {
		var left []int
		for _, p := range procs(e) {
			if p.uid == uid {
				left = append(left, p.pid)
			}
		}
		if len(left) == 0 {
			return nil
		}
		for _, pid := range left {
			_ = e.kill(pid)
		}
		sleep(ctx, 100*time.Millisecond)
	}
	return errors.New("the account's processes did not end")
}
