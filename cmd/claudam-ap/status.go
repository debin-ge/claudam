package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
	"claudam/internal/version"
)

// status is `claudam-ap status` (04 §14.8): read-only, quick.
func status(ctx context.Context, e *env) (apapi.StatusOutput, error) {
	out := apapi.StatusOutput{Schema: apapi.Schema, Services: map[string]string{}, Listeners: map[string]bool{},
		Accounts: map[string]apapi.AccountState{}}
	if rec, ok := readApplied(e); ok {
		d := rec.ConfigDigest
		out.ConfigDigest = &d
		out.AppliedAt = rec.AppliedAt
		out.FilesIntact = rec.FilesDigest == filesDigest(e)
	}
	recorded := recordedGroups(e)
	svcs := []string{"nftables", "chronyd"}
	for _, id := range recorded {
		svcs = append(svcs, service(id))
	}
	out.Services = serviceStates(ctx, e, svcs)
	ls := tcpListeners(e)
	for _, id := range recorded {
		if r, ok := readAccount(e, id); ok {
			out.Listeners[r.Listen] = listening(e, ls, filesOf(id).pid, r.Listen)
		}
	}
	users := tenantUsers(e)
	for _, id := range tracedGroups(e, users) {
		st := apapi.AccountState{}
		if r, ok := readAccount(e, id); ok && accountIntact(e, id, r, users) {
			if fp, err := apapi.HostKeyFingerprint(string(readOrNil(e.abs(filesOf(id).hostKey)))); err == nil {
				st = apapi.AccountState{Digest: r.AccountDigest, HostKeyFingerprint: fp}
			}
		}
		out.Accounts[id] = st
	}
	out.Sessions = sessions(e, users)
	out.MemAvailableKB = memAvailable(e)
	if b, err := os.ReadFile(e.abs("/proc/uptime")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			v, _ := strconv.ParseFloat(f[0], 64)
			out.UptimeSeconds = int64(v)
		}
	}
	out.Versions = apapi.Versions{AP: version.Version, Recipe: apapi.RecipeVersion, OpenSSH: apkVersion(e, "openssh-server")}
	if b, err := os.ReadFile(e.abs(FileAlpine)); err == nil {
		out.Versions.Alpine = strings.TrimSpace(string(b))
	}
	return out, nil
}

// recordedGroups are the ids with an account record, sorted.
func recordedGroups(e *env) []string {
	var ids []string
	ents, _ := os.ReadDir(e.abs(DirAccounts))
	for _, d := range ents {
		if id, ok := strings.CutSuffix(d.Name(), ".json"); ok && core.ValidTenantID(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// tracedGroups are the ids with any trace on the access point: a record,
// a group's sshd configuration or service, a host key, or a system
// account in claudamtenant (04 §14.8). Names that are not tenant ids are not
// claudam-ap's and are left alone.
func tracedGroups(e *env, users map[string]passwdEntry) []string {
	set := map[string]bool{}
	add := func(id string) {
		if core.ValidTenantID(id) {
			set[id] = true
		}
	}
	for _, id := range recordedGroups(e) {
		add(id)
	}
	for _, dir := range []struct{ path, prefix, suffix string }{
		{DirSSHD, "", ".conf"},
		{DirInitD, "sshd.", ""},
		{DirConfD, "sshd.", ""},
		{DirHostKeys, "", ""},
	} {
		ents, _ := os.ReadDir(e.abs(dir.path))
		for _, d := range ents {
			n, ok := strings.CutPrefix(d.Name(), dir.prefix)
			if !ok {
				continue
			}
			if n, ok = strings.CutSuffix(n, dir.suffix); ok {
				add(n)
			}
		}
	}
	for n := range users {
		add(n)
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// accountIntact: every file in the record still has its digest, the
// service link and runlevel entry are in place, and the system account is
// in claudamtenant with "*" as its password field.
func accountIntact(e *env, id string, r accountRecord, users map[string]passwdEntry) bool {
	f := filesOf(id)
	for p, h := range r.Files {
		if fileHash(e.abs(p)) != h {
			return false
		}
	}
	if len(r.Files) != len(accountFileSet(id)) {
		return false
	}
	if l, err := os.Readlink(e.abs(f.initD)); err != nil || l != "sshd" {
		return false
	}
	if !exists(e.abs(f.runlevel)) {
		return false
	}
	u, ok := users[id]
	if !ok || u.home != f.home || u.shell != "/bin/sh" {
		return false
	}
	if pw, ok := shadowField(e, id); !ok || pw != "*" {
		return false
	}
	return true
}

// sessions counts ssh client processes under tenant accounts: one per
// session (04 §14.8 claudam-ap connect).
func sessions(e *env, users map[string]passwdEntry) int {
	uids := map[int]bool{}
	for _, u := range users {
		uids[u.uid] = true
	}
	n := 0
	for _, p := range procs(e) {
		if p.comm == "ssh" && uids[p.uid] {
			n++
		}
	}
	return n
}

func memAvailable(e *env) int64 {
	b, err := os.ReadFile(e.abs("/proc/meminfo"))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(l, "MemAvailable:"); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				v, _ := strconv.ParseInt(f[0], 10, 64)
				return v
			}
		}
	}
	return 0
}

// apkVersion reads a package's version from apk's database (P: name, V:
// version, one blank-line separated block per package).
func apkVersion(e *env, pkg string) string {
	b, err := os.ReadFile(e.abs(FileApkDB))
	if err != nil {
		return ""
	}
	for _, block := range strings.Split(string(b), "\n\n") {
		var name, ver string
		for _, l := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(l, "P:"); ok {
				name = v
			}
			if v, ok := strings.CutPrefix(l, "V:"); ok {
				ver = v
			}
		}
		if name == pkg {
			return ver
		}
	}
	return ""
}

// restartServices is `claudam-ap restart-services` (04 §14.8): restart only what
// is not up, then wait for it.
func restartServices(ctx context.Context, e *env, stdin io.Reader) (apapi.RestartOutput, int) {
	type item struct {
		svc, listen, pidFile string
		code                 int
	}
	fail := func(code int, msg string) (apapi.RestartOutput, int) {
		return apapi.RestartOutput{Schema: apapi.Schema, Services: map[string]string{}, Error: msg}, code
	}
	// The groups to look after: those the agent lists, or every recorded
	// one when stdin is empty (an older agent). Either way only a group
	// with an intact record: one half deleted (its keys already gone) is
	// left to the agent's account pass, never started again here.
	raw, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err != nil {
		return fail(apapi.ExitInternal, "reading stdin failed")
	}
	groups := recordedGroups(e)
	if len(bytes.TrimSpace(raw)) > 0 {
		var in apapi.RestartInput
		if code, msg := decodeInput(bytes.NewReader(raw), &in); code != apapi.ExitOK {
			return fail(code, msg)
		}
		if err := apapi.ValidateRestartInput(&in); err != nil {
			return fail(apapi.ExitInvalid, err.Error())
		}
		groups = slices.Clone(in.Tenants)
		sort.Strings(groups)
	}
	users := tenantUsers(e)
	items := []item{{svc: "nftables", code: apapi.ExitNftables}, {svc: "chronyd", code: apapi.ExitInternal}}
	for _, id := range groups {
		if r, ok := readAccount(e, id); ok && accountIntact(e, id, r, users) {
			items = append(items, item{svc: service(id), listen: r.Listen, pidFile: filesOf(id).pid, code: apapi.ExitSSHD})
		}
	}
	up := func(it item, ls map[string]string) bool {
		if serviceState(ctx, e, it.svc) != "started" {
			return false
		}
		return it.listen == "" || listening(e, ls, it.pidFile, it.listen)
	}
	ls := tcpListeners(e)
	var todo []item
	for _, it := range items {
		if !up(it, ls) {
			todo = append(todo, it)
		}
	}
	var failed []item
	var msg string
	for _, it := range todo {
		if out, code, err := e.run(ctx, "rc-service", it.svc, "restart"); err != nil || code != 0 {
			failed = append(failed, it)
			msg = it.svc + " did not start: " + clean(out)
		}
	}
	if len(failed) == 0 && len(todo) > 0 {
		var last item
		msg = waitUp(ctx, e, func() string {
			ls := tcpListeners(e)
			for _, it := range todo {
				if !up(it, ls) {
					last = it
					return it.svc + " is not up"
				}
			}
			return ""
		})
		if msg != "" {
			failed = append(failed, last)
		}
	}
	svcs := make([]string, len(items))
	for i, it := range items {
		svcs[i] = it.svc
	}
	out := apapi.RestartOutput{Schema: apapi.Schema, OK: len(failed) == 0, Services: serviceStates(ctx, e, svcs)}
	if len(failed) == 0 {
		return out, apapi.ExitOK
	}
	out.Error = clean(msg)
	// nftables first, then a group's sshd, then the rest (chronyd).
	code := apapi.ExitInternal
	for _, f := range failed {
		if f.code == apapi.ExitNftables {
			return out, f.code
		}
		if f.code == apapi.ExitSSHD {
			code = f.code
		}
	}
	return out, code
}
