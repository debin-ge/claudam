package enroll

// The layout migration (04 §15.5; rename proposal §5.3): the host's agent
// layout from before the rename to claudam (/etc/cc-agent, cc-agent.service,
// the PVE user cc-agent@pve) becomes the new one, over SSH with the
// control-plane key. Every step looks before it acts, so the whole
// migration can be run again after an interruption; a failure between
// stopping the old agent and checking the new one rolls back over a fresh
// connection.
//
// The new PVE token's secret never leaves the host: pvesh's answer is piped
// into a fixed perl script that writes the token file. Nothing that comes
// back to the control plane (outputs, errors) carries it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"

	"claudam/internal/agent/config"
	"claudam/internal/control/agentclient"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Steps of the layout migration, as recorded in hosts.enroll_step after
// "MigrateLayout/" (04 §15.5). StopAgent, InstallUnits, Start and Done are
// shared with the enrollment.
const (
	StepPreconditions     = "Preconditions"
	StepIdentity          = "Identity"
	StepMoveDirs          = "MoveDirs"
	StepRemoveOldUnits    = "RemoveOldUnits"
	StepRemoveOldIdentity = "RemoveOldIdentity"
	// StepRollback is shown while a failed migration is rolled back; the
	// step recorded at the end is the one that failed.
	StepRollback = "Rollback"
)

// MigrateStepPrefix starts hosts.enroll_step during a layout migration.
const MigrateStepPrefix = "MigrateLayout/"

// MinLayoutRevision is the lowest agent schema revision that runs on both
// layouts; the migration needs it on the host (04 §15.5 step 1).
const MinLayoutRevision = 4

// ErrAgentTooOld refuses a layout migration while the host's agent is older
// than MinLayoutRevision (or has not reported its revision yet).
var ErrAgentTooOld = fmt.Errorf("the host's agent must report schema revision %d or later before its layout is migrated "+
	"(upgrade the agent first, 04 §15.5)", MinLayoutRevision)

// ErrNotEnrolled refuses a layout migration of a host without an agent.
var ErrNotEnrolled = errors.New("the host has no enrolled agent")

// PVE identities of the two layouts (04 §3.1, §15.1). The new ones are
// those of internal/agent/setup; a test keeps them equal.
const (
	oldRoleID   = "CCAgent"
	oldUserID   = "cc-agent@pve"
	newRoleID   = "ClaudamAgent"
	newUserID   = "claudam-agent@pve"
	tokenSub    = "agent"
	newTokenID  = newUserID + "!" + tokenSub
	newTokenTmp = "pve-token.claudam-new"
	oldTokenBak = "pve-token.cc-agent"
	oldYAMLBak  = "agent.yaml.cc-agent"
	unitDir     = "/etc/systemd/system"
)

// The old layout's units, in the order they are disabled.
var oldUnits = []string{"cc-agent.service", "cc-agent-rollback.service", "cc-fw-guard.service"}

var (
	oldL = config.Paths{Legacy: true}
	newL = config.Paths{}
)

// holding keeps the old units and scripts between steps 6 and 8, outside
// the directories systemd reads (04 §15.5).
func holding(l config.Paths) string { return l.DataDir() + "/layout-migration" }

// CheckMigrateLayout is the control plane's part of step 1 (03 §4.3): the
// host has an enrolled agent that reported a schema revision of at least
// MinLayoutRevision.
func (e *Enroller) CheckMigrateLayout(ctx context.Context, host string) error {
	a, err := e.o.DB.GetAgent(ctx, host)
	if errors.Is(err, pg.ErrNotFound) || (err == nil && a.CertPin == "") {
		return ErrNotEnrolled
	}
	if err != nil {
		return err
	}
	if a.SchemaRevision < MinLayoutRevision {
		return ErrAgentTooOld
	}
	return nil
}

// MigrateLayout runs 04 §15.5.
func (e *Enroller) MigrateLayout(ctx context.Context, host string) error {
	if !e.lock(host) {
		return ErrBusy
	}
	defer e.unlock(host)
	return e.migrateLayout(ctx, host)
}

// StartMigrateLayout takes the host's lock now and runs MigrateLayout in
// the background with it held (as StartReinstall).
func (e *Enroller) StartMigrateLayout(ctx context.Context, host string) error {
	if !e.lock(host) {
		return ErrBusy
	}
	go func() {
		defer e.unlock(host)
		_ = e.migrateLayout(ctx, host)
	}()
	return nil
}

// MigrateLayoutReserved runs MigrateLayout for a host taken with Reserve
// (the API takes it before it looks at upgrades and firewall
// confirmations) and releases it at the end.
func (e *Enroller) MigrateLayoutReserved(ctx context.Context, host string, release func()) error {
	defer release()
	return e.migrateLayout(ctx, host)
}

// migration is one layout migration in progress.
type migration struct {
	*run
	changed []string
	info    agentclient.Info
	pin     string
	storeID string
}

func (m *migration) touched(step string) {
	if !slices.Contains(m.changed, step) {
		m.changed = append(m.changed, step)
	}
}

// rollsBack lists the steps after which a failure is rolled back: the old
// agent is stopped from step 3 on, and step 8 runs after the new agent was
// checked.
var rollsBack = map[string]bool{StepStopAgent: true, StepMoveDirs: true, StepInstallUnits: true, StepRemoveOldUnits: true, StepStart: true}

func (e *Enroller) migrateLayout(ctx context.Context, host string) (err error) {
	h, err := e.o.DB.GetHost(ctx, host)
	if err != nil {
		return err
	}
	x := &run{e: e, h: h, l: newL, setter: func(step string) {
		_ = e.o.DB.SetEnrollment(context.WithoutCancel(ctx), host, h.Phase, MigrateStepPrefix+step, "")
	}}
	m := &migration{run: x, changed: []string{}}
	defer func() {
		if x.r != nil {
			_ = x.r.Close()
		}
		bg := context.WithoutCancel(ctx)
		if err == nil {
			_ = e.o.DB.SetEnrollment(bg, host, h.Phase, MigrateStepPrefix+StepDone, "")
			_ = e.o.DB.AddEvent(bg, &host, resources.LevelInfo, resources.EvCPHostLayoutMigrated, resources.KindHostConfig, host,
				"agent layout migrated to claudam-agent", map[string]any{"changed": m.changed,
					"agent": map[string]any{"version": m.info.Version, "schemaRevision": m.info.SchemaRevision, "layout": m.info.Layout}})
			e.o.Log.Info("layout migrated", "host", host, "changed", m.changed)
			if e.o.Kick != nil {
				e.o.Kick(host)
			}
			return
		}
		failed := x.step
		details := map[string]any{"step": failed, "error": err.Error(), "rolledBack": false}
		level := resources.LevelWarning
		msg := "layout migration failed at " + failed + ": " + err.Error()
		if rollsBack[failed] {
			level = resources.LevelCritical
			if ctx.Err() != nil {
				details["rollbackError"] = "not rolled back: claudam-control is stopping"
			} else {
				x.at(StepRollback)
				answers, rbErr := m.rollback(ctx)
				details["agentAnswers"] = answers
				if rbErr != nil {
					details["rollbackError"] = rbErr.Error()
					msg += "; rollback failed: " + rbErr.Error()
				} else {
					details["rolledBack"] = true
					msg += "; rolled back"
					if answers {
						level = resources.LevelWarning
					} else {
						msg += ", but the old agent does not answer"
					}
				}
			}
		}
		_ = e.o.DB.SetEnrollment(bg, host, h.Phase, MigrateStepPrefix+failed, err.Error())
		_ = e.o.DB.AddEvent(bg, &host, level, resources.EvCPHostLayoutMigrationFailed, resources.KindHostConfig, host, msg, details)
		e.o.Log.Warn("layout migration failed", "host", host, "step", failed, "err", err, "rolledBack", details["rolledBack"])
	}()

	x.at(StepPreconditions)
	if err := e.CheckMigrateLayout(ctx, host); err != nil {
		return err
	}
	if e.o.AgentInfo == nil {
		return errors.New("no way to read the agent's /v1/info is configured")
	}
	a, err := e.o.DB.GetAgent(ctx, host)
	if err != nil {
		return err
	}
	m.pin, m.storeID = a.CertPin, a.StoreID
	x.r, err = Dial(ctx, net.JoinHostPort(h.Address, strconv.Itoa(h.SSHPort)), ssh.PublicKeys(e.o.Keys.SSHSigner), h.SSHHostKeyFPs, e.o.DialTimeout)
	if err != nil {
		return err
	}
	if err := m.preconditions(ctx); err != nil {
		return err
	}
	for _, s := range []struct {
		step string
		do   func(context.Context) (bool, error)
	}{
		{StepIdentity, m.identity},
		{StepStopAgent, m.stopOld},
		{StepMoveDirs, m.moveDirs},
		{StepInstallUnits, m.installNew},
		{StepRemoveOldUnits, m.removeOldUnits},
		{StepStart, m.startNew},
		{StepRemoveOldIdentity, m.removeOldIdentity},
	} {
		x.at(s.step)
		changed, err := s.do(ctx)
		if changed {
			m.touched(s.step)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// sh runs a fixed script and returns its output without surrounding space.
func (m *migration) sh(ctx context.Context, script string) (string, error) {
	out, err := m.r.Run(ctx, script, nil)
	return strings.TrimSpace(string(out)), err
}

// lines splits a script's output, which must end with "ok" (so a cut-off
// answer is not taken for an empty one).
func lines(out, what string) ([]string, error) {
	l := strings.Split(out, "\n")
	if l[len(l)-1] != "ok" {
		return nil, fmt.Errorf("%s: unexpected output", what)
	}
	return l[:len(l)-1], nil
}

// ---------- step 1 ----------

var preconditionText = map[string]string{
	"trial":           "the agent is in an upgrade trial (current and last-confirmed differ); wait until it is confirmed or rolled back",
	"no-release":      "neither /opt/cc-agent nor /opt/claudam-agent is on the host",
	"fw-pending":      "a firewall transaction is pending (fw-tx/pending); confirm it or let it roll back first",
	"upgrade-running": "an upgrade unit (cc-upgrade-*, claudam-upgrade-*) is running on the host",
	"interfaces-new":  "/etc/network/interfaces.new exists: network changes are pending in PVE",
	"no-pvesh":        "pvesh is not on the host",
	"no-json-pp":      "perl with JSON::PP is not on the host (07 §2.28)",
}

// preconditions is the host's part of step 1: it changes nothing.
func (m *migration) preconditions(ctx context.Context) error {
	p := m.p
	var b strings.Builder
	b.WriteString("set -e; n=0; for o in " + p(oldL.ReleaseDir()) + " " + p(newL.ReleaseDir()) + "; do if [ -d \"$o\" ]; then n=$((n+1)); " +
		"c=$(readlink \"$o/current\" || true); l=$(readlink \"$o/last-confirmed\" || true); " +
		"if [ -z \"$c\" ] || [ \"${c##*/}\" != \"${l##*/}\" ]; then echo trial; fi; fi; done; ")
	b.WriteString("if [ \"$n\" = 0 ]; then echo no-release; fi; ")
	b.WriteString("for t in " + p(oldL.FwTx()+"/pending") + " " + p(newL.FwTx()+"/pending") + "; do if [ -e \"$t\" ] || [ -L \"$t\" ]; then echo fw-pending; fi; done; ")
	b.WriteString("u=$(systemctl list-units --plain --no-legend --state=active,activating,deactivating,reloading 'cc-upgrade-*' 'claudam-upgrade-*'); " +
		"if [ -n \"$u\" ]; then echo upgrade-running; fi; ")
	b.WriteString("if [ -e " + p("/etc/network/interfaces.new") + " ]; then echo interfaces-new; fi; ")
	b.WriteString("if ! command -v pvesh >/dev/null 2>&1; then echo no-pvesh; fi; ")
	b.WriteString("if ! perl -MJSON::PP -e 1 >/dev/null 2>&1; then echo no-json-pp; fi; echo ok")
	out, err := m.sh(ctx, b.String())
	if err != nil {
		return err
	}
	found, err := lines(out, "checking the host")
	if err != nil {
		return err
	}
	var why []string
	for _, f := range found {
		t, ok := preconditionText[f]
		if !ok {
			return errors.New("checking the host: unexpected output")
		}
		if !slices.Contains(why, t) {
			why = append(why, t)
		}
	}
	if len(why) > 0 {
		return errors.New("the layout is not migrated now: " + strings.Join(why, "; "))
	}
	return nil
}

// ---------- step 2 ----------

var (
	privRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.]*$`)
	roleRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	aclPathRe = regexp.MustCompile(`^/[A-Za-z0-9_.@/-]*$`)
)

func (m *migration) pvesh(ctx context.Context, args ...string) ([]byte, error) {
	cmd := "pvesh"
	for _, a := range args {
		cmd += " " + q(a)
	}
	return m.r.Run(ctx, cmd, nil)
}

func (m *migration) pveGet(ctx context.Context, path string, out any) error {
	b, err := m.pvesh(ctx, "get", path, "--output-format", "json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("pvesh get %s: unexpected output", path)
	}
	return nil
}

type pveRole struct {
	RoleID string `json:"roleid"`
	Privs  string `json:"privs"`
}

type pveACL struct {
	Path      string `json:"path"`
	Type      string `json:"type"`
	UGID      string `json:"ugid"`
	RoleID    string `json:"roleid"`
	Propagate any    `json:"propagate"`
}

func (m *migration) roles(ctx context.Context) (map[string]string, error) {
	var roles []pveRole
	if err := m.pveGet(ctx, "/access/roles", &roles); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range roles {
		out[r.RoleID] = r.Privs
	}
	return out, nil
}

func (m *migration) users(ctx context.Context) (map[string]bool, error) {
	var users []struct {
		UserID string `json:"userid"`
	}
	if err := m.pveGet(ctx, "/access/users", &users); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, u := range users {
		out[u.UserID] = true
	}
	return out, nil
}

func (m *migration) tokens(ctx context.Context, user string) ([]string, error) {
	var toks []struct {
		TokenID string `json:"tokenid"`
	}
	if err := m.pveGet(ctx, "/access/users/"+user+"/token", &toks); err != nil {
		return nil, err
	}
	var out []string
	for _, t := range toks {
		out = append(out, t.TokenID)
	}
	return out, nil
}

// privList normalises a role's privileges: sorted, without blanks.
func privList(s string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !privRe.MatchString(p) {
			return nil, fmt.Errorf("unexpected privilege %q in the old role", p)
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

func propagates(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t == "1" || t == "true"
	case nil:
		return true // default 1 (07 §2.1)
	}
	return false
}

// identity is step 2: the new role, user, ACL and token.
func (m *migration) identity(ctx context.Context) (bool, error) {
	changed := false
	roles, err := m.roles(ctx)
	if err != nil {
		return changed, fmt.Errorf("reading roles: %w", err)
	}
	oldPrivs, haveOld := roles[oldRoleID]
	newPrivs, haveNew := roles[newRoleID]
	switch {
	case haveOld:
		want, err := privList(oldPrivs)
		if err != nil {
			return changed, err
		}
		have, _ := privList(newPrivs)
		switch {
		case !haveNew:
			if _, err := m.pvesh(ctx, "create", "/access/roles", "--roleid", newRoleID, "--privs", strings.Join(want, ",")); err != nil {
				return changed, fmt.Errorf("creating role %s: %w", newRoleID, err)
			}
			changed = true
		case !slices.Equal(have, want):
			if _, err := m.pvesh(ctx, "set", "/access/roles/"+newRoleID, "--privs", strings.Join(want, ",")); err != nil {
				return changed, fmt.Errorf("updating role %s: %w", newRoleID, err)
			}
			changed = true
		}
	case !haveNew:
		return changed, fmt.Errorf("neither role %s nor %s is in PVE", oldRoleID, newRoleID)
	}

	users, err := m.users(ctx)
	if err != nil {
		return changed, fmt.Errorf("reading users: %w", err)
	}
	if !users[newUserID] {
		if _, err := m.pvesh(ctx, "create", "/access/users", "--userid", newUserID, "--comment", "claudam agent"); err != nil {
			return changed, fmt.Errorf("creating user %s: %w", newUserID, err)
		}
		changed = true
	}

	var acl []pveACL
	if err := m.pveGet(ctx, "/access/acl", &acl); err != nil {
		return changed, fmt.Errorf("reading the ACL: %w", err)
	}
	type grant struct {
		path, role string
		propagate  bool
	}
	var want, have []grant
	for _, a := range acl {
		if a.Type != "user" {
			continue
		}
		g := grant{a.Path, a.RoleID, propagates(a.Propagate)}
		switch a.UGID {
		case oldUserID:
			if g.role == oldRoleID {
				g.role = newRoleID
			}
			want = append(want, g)
		case newUserID:
			have = append(have, g)
		}
	}
	if len(want) == 0 && len(have) == 0 {
		want = append(want, grant{"/", newRoleID, true})
	}
	for _, g := range want {
		if slices.Contains(have, g) {
			continue
		}
		if !aclPathRe.MatchString(g.path) || !roleRe.MatchString(g.role) {
			return changed, fmt.Errorf("unexpected ACL entry of %s: path %q, role %q", oldUserID, g.path, g.role)
		}
		prop := "0"
		if g.propagate {
			prop = "1"
		}
		if _, err := m.pvesh(ctx, "set", "/access/acl", "--path", g.path, "--users", newUserID, "--roles", g.role, "--propagate", prop); err != nil {
			return changed, fmt.Errorf("granting the ACL: %w", err)
		}
		have = append(have, g)
		changed = true
	}

	toks, err := m.tokens(ctx, newUserID)
	if err != nil {
		return changed, fmt.Errorf("reading tokens: %w", err)
	}
	exists := slices.Contains(toks, tokenSub)
	if exists {
		stored, err := m.newTokenStored(ctx)
		if err != nil {
			return changed, err
		}
		if stored {
			return changed, nil
		}
		// The secret is only in the token file; without it the token is
		// recreated (04 §3.1).
		if _, err := m.pvesh(ctx, "delete", "/access/users/"+newUserID+"/token/"+tokenSub); err != nil {
			return changed, fmt.Errorf("removing the token without a stored secret: %w", err)
		}
		changed = true
	}
	if _, err := m.r.Run(ctx, m.createTokenScript(), nil); err != nil {
		return true, fmt.Errorf("creating the token: %w", err)
	}
	return true, nil
}

// newTokenStored reports whether a token file on the host holds the new
// token. Only the token id before "=" is compared, on the host.
func (m *migration) newTokenStored(ctx context.Context) (bool, error) {
	var files []string
	for _, l := range []config.Paths{oldL, newL} {
		files = append(files, m.p(l.EtcDir()+"/"+newTokenTmp))
	}
	for _, l := range []config.Paths{oldL, newL} {
		files = append(files, m.p(l.PVEToken()))
	}
	out, err := m.sh(ctx, "for f in "+strings.Join(files, " ")+"; do if [ -f \"$f\" ] && [ \"$(head -n 1 \"$f\" | cut -s -d= -f1)\" = "+q(newTokenID)+
		" ]; then echo have; exit 0; fi; done; echo none")
	if err != nil {
		return false, err
	}
	switch out {
	case "have":
		return true, nil
	case "none":
		return false, nil
	}
	return false, errors.New("looking for the token file: unexpected output")
}

// tokenWriter reads pvesh's answer to the token creation on stdin and
// writes "<token id>=<secret>" to the file named by its argument. Its
// messages are fixed: nothing it read is printed. It is placed between
// single quotes on one line, so it has no quote and no comment.
const tokenWriter = `use strict; use warnings;
my $in = do { local $/; <STDIN> };
my $t = eval { JSON::PP->new->decode($in) };
undef $in;
if (!$t || ref($t) ne q{HASH} || !defined($t->{value}) || ref($t->{value}) || $t->{value} !~ /\A[A-Za-z0-9-]+\z/
  || (defined($t->{q{full-tokenid}}) && $t->{q{full-tokenid}} ne q{` + newTokenID + `})) {
  print STDERR qq{unexpected answer from pvesh\n}; exit 1;
}
open(my $f, q{>}, $ARGV[0]) or do { print STDERR qq{cannot write the token file\n}; exit 1; };
print $f q{` + newTokenID + `=}, $t->{value}, qq{\n};
close($f) or do { print STDERR qq{cannot write the token file\n}; exit 1; };
`

// createTokenScript creates the new token and stores its secret in
// pve-token.claudam-new in the etc directory that is there (the old one
// until step 4).
func (m *migration) createTokenScript() string {
	return "set -e; umask 077; if [ -d " + m.p(oldL.EtcDir()) + " ]; then d=" + m.p(oldL.EtcDir()) + "; elif [ -d " + m.p(newL.EtcDir()) +
		" ]; then d=" + m.p(newL.EtcDir()) + "; else echo 'no agent configuration directory' >&2; exit 1; fi; " +
		"f=\"$d/" + newTokenTmp + "\"; rm -f \"$f.claudam-tmp\"; " +
		"pvesh create " + q("/access/users/"+newUserID+"/token/"+tokenSub) + " --privsep 0 --output-format json | perl -MJSON::PP -e '" +
		strings.ReplaceAll(tokenWriter, "\n", " ") + "' \"$f.claudam-tmp\"; " +
		"chmod 0400 \"$f.claudam-tmp\"; mv -f \"$f.claudam-tmp\" \"$f\""
}

// ---------- steps 3 to 7 ----------

// stopOld is step 3.
// The old unit is disabled as well: should the host boot before step 7,
// the old agent does not start against directories already moved (its
// ExecStartPre would make /var/lib/cc-agent again). The rollback enables
// it again.
func (m *migration) stopOld(ctx context.Context) (bool, error) {
	out, err := m.sh(ctx, "set -e; if [ -f "+m.p(unitDir+"/cc-agent.service")+" ]; then "+
		"if systemctl is-enabled --quiet cc-agent.service; then systemctl disable cc-agent.service; echo stopping; fi; "+
		"if systemctl is-active --quiet cc-agent.service; then echo stopping; fi; systemctl stop cc-agent.service; fi; echo ok")
	return strings.HasPrefix(out, "stopping"), err
}

// dirPairs are the directories step 4 renames.
var dirPairs = [][2]string{{oldL.EtcDir(), newL.EtcDir()}, {oldL.DataDir(), newL.DataDir()}, {oldL.ReleaseDir(), newL.ReleaseDir()}}

// moveDirs is step 4.
func (m *migration) moveDirs(ctx context.Context) (bool, error) {
	var b strings.Builder
	for i, d := range dirPairs {
		fmt.Fprintf(&b, "if [ -e %s ] && [ -e %s ]; then echo %d; fi; ", m.p(d[0]), m.p(d[1]), i)
	}
	b.WriteString("echo ok")
	out, err := m.sh(ctx, b.String())
	if err != nil {
		return false, err
	}
	both, err := lines(out, "checking the directories")
	if err != nil {
		return false, err
	}
	if len(both) > 0 {
		i, err := strconv.Atoi(both[0])
		if err != nil || i < 0 || i >= len(dirPairs) {
			return false, errors.New("checking the directories: unexpected output")
		}
		return false, fmt.Errorf("both %s and %s exist; the migration stops so that someone looks at the host", dirPairs[i][0], dirPairs[i][1])
	}
	b.Reset()
	b.WriteString("set -e; ")
	for _, d := range dirPairs {
		fmt.Fprintf(&b, "if [ -e %s ] && [ ! -e %s ]; then mv %s %s; echo moved; fi; ", m.p(d[0]), m.p(d[1]), m.p(d[0]), m.p(d[1]))
	}
	b.WriteString("echo ok")
	out, err = m.sh(ctx, b.String())
	changed := strings.Contains(out, "moved")
	if err != nil {
		return changed, err
	}
	out, err = m.sh(ctx, "set -e; o="+m.p(newL.ReleaseDir())+"; for v in \"$o\"/releases/*; do [ -d \"$v\" ] || continue; for s in '' .sig; do "+
		"a=\"$v/cc-agent$s\"; n=\"$v/claudam-agent$s\"; if [ -e \"$a\" ]; then if [ -e \"$n\" ]; then "+
		"if cmp -s \"$a\" \"$n\"; then rm -f \"$a\"; echo moved; else echo \"$n and $a differ\" >&2; exit 1; fi; "+
		"else mv \"$a\" \"$n\"; echo moved; fi; fi; done; done; "+relinkScript("$o", true)+"echo ok")
	return changed || strings.Contains(out, "moved"), err
}

// relinkScript points current and last-confirmed under the release
// directory in shell variable dir at the same version under that directory.
// strict fails when that version is not there.
func relinkScript(dir string, strict bool) string {
	missing := ":"
	if strict {
		missing = "echo \"$l points at version ${t##*/}, which is not under " + dir + "\" >&2; exit 1"
	}
	return "for l in current last-confirmed; do if [ -L \"" + dir + "/$l\" ]; then t=$(readlink \"" + dir + "/$l\"); w=\"" + dir + "/releases/${t##*/}\"; " +
		"if [ \"$t\" != \"$w\" ]; then if [ -d \"$w\" ]; then ln -sfn \"$w\" \"" + dir + "/$l\"; echo moved; else " + missing + "; fi; fi; fi; done; "
}

// pathLine matches the three agent.yaml lines step 5 rewrites.
var pathLine = regexp.MustCompile(`^(\s*)(tokenFile|dataDir|releaseDir):(\s*)(\S+)(\s*)$`)

// RewriteAgentYAML turns the old layout's agent.yaml into the new one's
// (04 §15.5 step 5): the tokenFile, dataDir and releaseDir lines get the
// new directories and the leading comment is replaced; every other byte
// stays. changed is false when no line names an old directory. The file
// must be for node and name the old directories nowhere else.
func RewriteAgentYAML(b []byte, node string) (out []byte, changed bool, err error) {
	var before config.AgentYAML
	if err := strictYAML(b, &before); err != nil {
		return nil, false, err
	}
	if before.Node != node {
		return nil, false, fmt.Errorf("agent.yaml is for node %q, the host is %q", before.Node, node)
	}
	ls := strings.SplitAfter(string(b), "\n")
	for i, l := range ls {
		body := strings.TrimRight(l, "\n")
		mm := pathLine.FindStringSubmatch(body)
		if mm == nil {
			continue
		}
		v := mm[4]
		nv := v
		switch mm[2] {
		case "tokenFile":
			if v == oldL.PVEToken() {
				nv = newL.PVEToken()
			}
		case "dataDir":
			if v == oldL.DataDir() {
				nv = newL.DataDir()
			}
		case "releaseDir":
			if v == oldL.ReleaseDir() {
				nv = newL.ReleaseDir()
			}
		}
		if nv != v {
			ls[i] = mm[1] + mm[2] + ":" + mm[3] + nv + mm[5] + l[len(body):]
			changed = true
		}
	}
	for _, l := range ls {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			continue
		}
		for _, d := range []string{oldL.EtcDir(), oldL.DataDir(), oldL.ReleaseDir(), oldL.LibDir()} {
			if strings.Contains(t, d) {
				return nil, false, fmt.Errorf("agent.yaml names %s outside the tokenFile, dataDir and releaseDir lines", d)
			}
		}
	}
	if !changed {
		return b, false, nil
	}
	if len(ls) > 0 && strings.HasPrefix(ls[0], "#") {
		ls[0] = agentYAMLHeader + "\n"
	}
	out = []byte(strings.Join(ls, ""))
	var after config.AgentYAML
	if err := strictYAML(out, &after); err != nil {
		return nil, false, err
	}
	// Nothing but the three paths may differ.
	if after.PVE.TokenFile != "" {
		after.PVE.TokenFile = strings.Replace(after.PVE.TokenFile, newL.EtcDir()+"/", oldL.EtcDir()+"/", 1)
	}
	if after.DataDir == newL.DataDir() {
		after.DataDir = oldL.DataDir()
	}
	if after.ReleaseDir == newL.ReleaseDir() {
		after.ReleaseDir = oldL.ReleaseDir()
	}
	a1, _ := json.Marshal(before)
	a2, _ := json.Marshal(after)
	if !bytes.Equal(a1, a2) {
		return nil, false, errors.New("rewriting agent.yaml changed more than its paths")
	}
	return out, true, nil
}

// agentYAMLHeader is the leading comment of agent.yaml (AgentYAML).
const agentYAMLHeader = "# written by claudam-control at enrollment; the agent never changes it"

func strictYAML(b []byte, out *config.AgentYAML) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		// The decoder's message may quote the file; agent.yaml holds no
		// secret, but keep events short.
		return errors.New("agent.yaml does not parse")
	}
	return nil
}

// installNew is step 5.
func (m *migration) installNew(ctx context.Context) (bool, error) {
	changed, err := m.writeUnitFiles(ctx)
	if err != nil {
		return changed, err
	}
	yamlPath := newL.AgentYAML()
	cur, err := m.readFile(ctx, yamlPath)
	if err != nil {
		return changed, err
	}
	if len(cur) == 0 {
		return changed, fmt.Errorf("%s is missing", yamlPath)
	}
	next, rewrite, err := RewriteAgentYAML(cur, m.h.Name)
	if err != nil {
		return changed, err
	}
	if rewrite {
		if _, err := m.putFile(ctx, newL.EtcDir()+"/"+oldYAMLBak, "0600", cur, true); err != nil {
			return changed, fmt.Errorf("keeping the old agent.yaml: %w", err)
		}
		changed = true
		if _, err := m.putFile(ctx, yamlPath, "0600", next, false); err != nil {
			return changed, err
		}
	}
	e := m.p(newL.EtcDir())
	// A pve-token.claudam-new is always the latest token step 2 made: it
	// replaces the old token, which is kept aside, or a stale new one.
	out, err := m.sh(ctx, "set -e; e="+e+"; if [ -f \"$e/"+newTokenTmp+"\" ]; then "+
		"if [ -f \"$e/pve-token\" ] && [ \"$(head -n 1 \"$e/pve-token\" | cut -s -d= -f1)\" != "+q(newTokenID)+" ]; then "+
		"if [ -e \"$e/"+oldTokenBak+"\" ]; then echo \"$e/"+oldTokenBak+" is in the way\" >&2; exit 1; fi; "+
		"mv \"$e/pve-token\" \"$e/"+oldTokenBak+"\"; fi; "+
		"mv -f \"$e/"+newTokenTmp+"\" \"$e/pve-token\"; echo moved; fi; "+
		"if [ \"$(head -n 1 \"$e/pve-token\" | cut -s -d= -f1)\" != "+q(newTokenID)+" ]; then echo 'pve-token does not hold the new token' >&2; exit 1; fi; echo ok")
	if strings.Contains(out, "moved") {
		changed = true
	}
	if err != nil {
		return changed, err
	}
	out, err = m.sh(ctx, "set -e; systemctl daemon-reload; if ! systemctl is-enabled --quiet "+newL.FwGuardUnit()+"; then systemctl enable "+
		newL.FwGuardUnit()+"; echo enabled; fi; echo ok")
	return changed || strings.HasPrefix(out, "enabled"), err
}

// removeOldUnits is step 6.
func (m *migration) removeOldUnits(ctx context.Context) (bool, error) {
	out, err := m.sh(ctx, "set -e; s="+m.p(unitDir)+"; k="+m.p(holding(newL))+"; "+
		"for u in cc-agent.service cc-fw-guard.service; do if [ -f \"$s/$u\" ] && systemctl is-enabled --quiet \"$u\"; then systemctl disable \"$u\"; echo moved; fi; done; "+
		"for u in "+strings.Join(oldUnits, " ")+"; do if [ -e \"$s/$u\" ]; then mkdir -p \"$k\"; chmod 0700 \"$k\"; mv -f \"$s/$u\" \"$k/$u\"; echo moved; fi; done; "+
		"if [ -e "+m.p(oldL.LibDir())+" ]; then mkdir -p \"$k\"; chmod 0700 \"$k\"; rm -rf \"$k/cc-agent\"; mv "+m.p(oldL.LibDir())+" \"$k/cc-agent\"; echo moved; fi; "+
		"systemctl daemon-reload; echo ok")
	return strings.Contains(out, "moved"), err
}

// probeReport is the part of `claudam-agent probe` step 7 reads.
type probeReport struct {
	Node   string `json:"node"`
	Checks []struct {
		ID     string `json:"id"`
		Result string `json:"result"`
	} `json:"checks"`
}

// startNew is step 7.
func (m *migration) startNew(ctx context.Context) (bool, error) {
	out, err := m.r.Run(ctx, m.agentCmd("probe --no-egress"), nil)
	if err != nil {
		return false, err
	}
	var rep probeReport
	if err := json.Unmarshal(out, &rep); err != nil {
		return false, errors.New("claudam-agent probe: unexpected output")
	}
	if rep.Node != m.h.Name {
		return false, fmt.Errorf("the probe ran for node %q, the host is %q", rep.Node, m.h.Name)
	}
	tokenOK := false
	for _, c := range rep.Checks {
		if c.ID == "token.permissions" && c.Result == "Pass" {
			tokenOK = true
		}
	}
	if !tokenOK {
		return false, errors.New("the probe with the new token did not pass token.permissions; the old PVE identity is kept")
	}
	unit := newL.AgentUnit() + ".service"
	so, err := m.sh(ctx, "set -e; if ! systemctl is-enabled --quiet "+unit+"; then systemctl enable "+unit+"; echo started; fi; "+
		"if ! systemctl is-active --quiet "+unit+"; then systemctl start "+unit+"; echo started; fi; echo ok")
	changed := strings.HasPrefix(so, "started")
	if err != nil {
		return changed, err
	}
	m.info, err = m.waitInfo(ctx, func(i agentclient.Info) error {
		switch {
		case i.Node != m.h.Name || i.HostNumber != m.h.HostNumber:
			return fmt.Errorf("the agent answers as node %q, host number %d", i.Node, i.HostNumber)
		case i.SchemaRevision < MinLayoutRevision:
			return fmt.Errorf("the agent reports schema revision %d", i.SchemaRevision)
		case m.storeID != "" && i.StoreID != m.storeID:
			return fmt.Errorf("the agent reports store %q, not %q: its data directory was not carried over", i.StoreID, m.storeID)
		case i.Layout != "" && i.Layout != newL.Name():
			return fmt.Errorf("the agent reports layout %q", i.Layout)
		}
		return nil
	})
	return changed, err
}

// waitInfo reads /v1/info with the pinned certificate until it answers or
// AgentWait has passed; an answer check refuses fails at once.
func (m *migration) waitInfo(ctx context.Context, check func(agentclient.Info) error) (agentclient.Info, error) {
	deadline := time.Now().Add(m.e.o.AgentWait)
	for {
		info, err := m.e.o.AgentInfo(ctx, m.h, m.pin)
		if err == nil {
			if err := check(info); err != nil {
				return info, err
			}
			return info, nil
		}
		if time.Now().After(deadline) {
			return info, fmt.Errorf("agent not reachable on 9443: %w", err)
		}
		select {
		case <-ctx.Done():
			return info, ctx.Err()
		case <-time.After(min(2*time.Second, m.e.o.AgentWait)):
		}
	}
}

// ---------- step 8 ----------

// removeOldIdentity is step 8.
func (m *migration) removeOldIdentity(ctx context.Context) (bool, error) {
	out, err := m.sh(ctx, "set -e; for f in "+m.p(holding(newL))+" "+m.p(newL.EtcDir()+"/"+oldYAMLBak)+" "+m.p(newL.EtcDir()+"/"+oldTokenBak)+
		"; do if [ -e \"$f\" ]; then rm -rf \"$f\"; echo removed; fi; done; echo ok")
	changed := strings.Contains(out, "removed")
	if err != nil {
		return changed, err
	}
	users, err := m.users(ctx)
	if err != nil {
		return changed, fmt.Errorf("reading users: %w", err)
	}
	if users[oldUserID] {
		toks, err := m.tokens(ctx, oldUserID)
		if err != nil {
			return changed, fmt.Errorf("reading tokens: %w", err)
		}
		// Deleting the user leaves its tokens' secrets in token.cfg
		// (07 §2.28): the token goes first.
		if slices.Contains(toks, tokenSub) {
			if _, err := m.pvesh(ctx, "delete", "/access/users/"+oldUserID+"/token/"+tokenSub); err != nil {
				return true, fmt.Errorf("deleting the old token: %w", err)
			}
		}
		if _, err := m.pvesh(ctx, "delete", "/access/users/"+oldUserID); err != nil {
			return true, fmt.Errorf("deleting user %s: %w", oldUserID, err)
		}
		changed = true
	}
	roles, err := m.roles(ctx)
	if err != nil {
		return changed, fmt.Errorf("reading roles: %w", err)
	}
	if _, ok := roles[oldRoleID]; ok {
		if _, err := m.pvesh(ctx, "delete", "/access/roles/"+oldRoleID); err != nil {
			return true, fmt.Errorf("deleting role %s: %w", oldRoleID, err)
		}
		changed = true
	}
	return changed, nil
}

// ---------- rollback ----------

// rollback undoes steps 7 to 3 over a fresh connection (04 §15.5) and
// reports whether the old agent answers afterwards.
func (m *migration) rollback(ctx context.Context) (bool, error) {
	if m.r != nil {
		_ = m.r.Close()
	}
	var err error
	m.r, err = Dial(ctx, net.JoinHostPort(m.h.Address, strconv.Itoa(m.h.SSHPort)), ssh.PublicKeys(m.e.o.Keys.SSHSigner), m.h.SSHHostKeyFPs, m.e.o.DialTimeout)
	if err != nil {
		return false, err
	}
	if err := m.canRollBack(ctx); err != nil {
		return false, err
	}
	p := m.p
	s := p(unitDir)
	newUnits := []string{}
	for _, f := range []string{newL.AgentUnit() + ".service", newL.RollbackUnit(), newL.FwGuardUnit()} {
		newUnits = append(newUnits, "\"$s/"+f+"\"")
	}
	holds := p(holding(newL)) + " " + p(holding(oldL))
	etcs := p(newL.EtcDir()) + " " + p(oldL.EtcDir())
	steps := []string{
		// 7: the new unit.
		"set -e; if [ -f " + p(unitDir+"/claudam-agent.service") + " ]; then systemctl disable claudam-agent.service; systemctl stop claudam-agent.service; fi",
		// 6: the old units and scripts back from the holding directory.
		"set -e; s=" + s + "; for k in " + holds + "; do [ -d \"$k\" ] || continue; for u in " + strings.Join(oldUnits, " ") + "; do " +
			"if [ -f \"$k/$u\" ] && [ ! -e \"$s/$u\" ]; then mv \"$k/$u\" \"$s/$u\"; fi; done; " +
			"if [ -d \"$k/cc-agent\" ] && [ ! -e " + p(oldL.LibDir()) + " ]; then mv \"$k/cc-agent\" " + p(oldL.LibDir()) + "; fi; " +
			"rmdir \"$k\" 2>/dev/null || true; done",
		// 5: the new units and scripts, agent.yaml, the token files.
		"set -e; s=" + s + "; if [ -f \"$s/" + newL.FwGuardUnit() + "\" ]; then systemctl disable " + newL.FwGuardUnit() + "; fi; " +
			"rm -f " + strings.Join(newUnits, " ") + "; rm -rf " + p(newL.LibDir()) + "; " +
			"for e in " + etcs + "; do [ -d \"$e\" ] || continue; " +
			"if [ -f \"$e/" + oldYAMLBak + "\" ]; then mv -f \"$e/" + oldYAMLBak + "\" \"$e/agent.yaml\"; fi; " +
			"if [ -f \"$e/" + oldTokenBak + "\" ]; then " +
			"if [ -f \"$e/pve-token\" ] && [ \"$(head -n 1 \"$e/pve-token\" | cut -s -d= -f1)\" = " + q(newTokenID) + " ] && [ ! -e \"$e/" + newTokenTmp + "\" ]; then " +
			"mv \"$e/pve-token\" \"$e/" + newTokenTmp + "\"; fi; " +
			"if [ ! -e \"$e/pve-token\" ]; then mv \"$e/" + oldTokenBak + "\" \"$e/pve-token\"; fi; fi; done; systemctl daemon-reload",
		// 4: directories, program names, links.
		m.moveBackScript(),
		// 3: the old agent.
		"set -e; systemctl daemon-reload; systemctl enable cc-agent.service cc-fw-guard.service; systemctl reset-failed cc-agent.service || true; " +
			"systemctl start cc-agent.service",
	}
	for _, c := range steps {
		if _, err := m.r.Run(ctx, c, nil); err != nil {
			return false, err
		}
	}
	_, err = m.waitInfo(ctx, func(i agentclient.Info) error {
		if i.Node != m.h.Name {
			return fmt.Errorf("the agent answers as node %q", i.Node)
		}
		return nil
	})
	return err == nil, nil
}

func (m *migration) moveBackScript() string {
	var b strings.Builder
	b.WriteString("set -e; ")
	for _, d := range dirPairs {
		fmt.Fprintf(&b, "if [ -e %s ] && [ ! -e %s ]; then mv %s %s; fi; ", m.p(d[1]), m.p(d[0]), m.p(d[1]), m.p(d[0]))
	}
	b.WriteString("o=" + m.p(oldL.ReleaseDir()) + "; for v in \"$o\"/releases/*; do [ -d \"$v\" ] || continue; for s in '' .sig; do " +
		"if [ -e \"$v/claudam-agent$s\" ] && [ ! -e \"$v/cc-agent$s\" ]; then mv \"$v/claudam-agent$s\" \"$v/cc-agent$s\"; fi; done; done; ")
	b.WriteString(relinkScript("$o", false))
	b.WriteString("true")
	return b.String()
}

// canRollBack checks that the old layout can start again: its unit file,
// its scripts, its agent.yaml and its token are somewhere on the host.
func (m *migration) canRollBack(ctx context.Context) error {
	p := m.p
	holds := p(holding(newL)) + " " + p(holding(oldL))
	etcs := p(newL.EtcDir()) + " " + p(oldL.EtcDir())
	out, err := m.sh(ctx, "set -e; u=no; l=no; y=no; t=no; "+
		"if [ -f "+p(unitDir+"/cc-agent.service")+" ]; then u=yes; fi; if [ -d "+p(oldL.LibDir())+" ]; then l=yes; fi; "+
		"for k in "+holds+"; do if [ -f \"$k/cc-agent.service\" ]; then u=yes; fi; if [ -d \"$k/cc-agent\" ]; then l=yes; fi; done; "+
		"for e in "+etcs+"; do if [ -f \"$e/"+oldYAMLBak+"\" ]; then y=yes; fi; "+
		"if [ -f \"$e/agent.yaml\" ] && ! grep -v '^#' \"$e/agent.yaml\" | grep -q 'claudam-agent'; then y=yes; fi; "+
		"if [ -f \"$e/"+oldTokenBak+"\" ]; then t=yes; fi; "+
		"if [ -f \"$e/pve-token\" ] && [ \"$(head -n 1 \"$e/pve-token\" | cut -s -d= -f1)\" != "+q(newTokenID)+" ]; then t=yes; fi; done; "+
		"[ $u = yes ] || echo 'the unit file cc-agent.service'; [ $l = yes ] || echo 'the scripts of /usr/local/lib/cc-agent'; "+
		"[ $y = yes ] || echo 'the old agent.yaml'; [ $t = yes ] || echo 'the old token file'; echo ok")
	if err != nil {
		return err
	}
	missing, err := lines(out, "checking the rollback")
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return errors.New("not rolled back, the old agent could not start: missing " + strings.Join(missing, ", "))
	}
	return nil
}
