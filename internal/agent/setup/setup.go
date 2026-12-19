// Package setup implements `claudam-agent init` (04 §10.2): local keys, the
// local store, directories, and the agent's PVE identity (04 §3.1). Every
// step looks before it acts, so init can be re-run after an interruption.
package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/vault"
	"claudam/internal/pki"
	"claudam/internal/store/sqlite"
)

// PVE identity (04 §3.1).
const (
	RoleID   = "ClaudamAgent"
	UserID   = "claudam-agent@pve"
	TokenSub = "agent"
	TokenID  = UserID + "!" + TokenSub
)

// AccessNetwork is the privilege whose acceptance by 9.3.1 is not yet
// verified (04 §3.2, §13 #1).
const AccessNetwork = "Sys.AccessNetwork"

// Privileges is the role of 04 §3.2.
var Privileges = []string{
	"Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.AllocateTemplate", "Datastore.Audit",
	"Pool.Allocate", "Pool.Audit",
	"SDN.Allocate", "SDN.Audit", "SDN.Use",
	AccessNetwork, "Sys.Audit", "Sys.Modify", "Sys.PowerMgmt",
	"VM.Allocate", "VM.Audit", "VM.Clone",
	"VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk", "VM.Config.HWType",
	"VM.Config.Memory", "VM.Config.Network", "VM.Config.Options",
	"VM.GuestAgent.Audit", "VM.GuestAgent.Unrestricted",
	"VM.PowerMgmt",
}

// Result is init's JSON output.
type Result struct {
	CSR       string            `json:"csr"`
	KeyReused bool              `json:"keyReused"`
	DataKeyID string            `json:"dataKeyId"`
	StoreID   string            `json:"storeId"`
	PVE       map[string]string `json:"pve"`
	Warnings  []string          `json:"warnings"`
}

// Options configure init.
type Options struct {
	Paths config.Paths
	Run   host.Runner
	// SkipRootCheck is for tests running unprivileged.
	SkipRootCheck bool
}

// Init runs every step.
func Init(ctx context.Context, o Options) (*Result, error) {
	if !o.SkipRootCheck && os.Geteuid() != 0 {
		return nil, errors.New("claudam-agent init must run as root")
	}
	if o.Paths.Legacy || config.LegacyPresent(o.Paths.Root) {
		// A second identity next to the old one would leave two agents'
		// worth of PVE users and files; the old layout is migrated by the
		// control plane instead (04 §15.2).
		return nil, errors.New("this host still has the cc-agent layout (/etc/cc-agent); migrate the layout instead of running init")
	}
	y, err := config.LoadAgentYAML(o.Paths.AgentYAML())
	if err != nil {
		return nil, err
	}
	res := &Result{PVE: map[string]string{}, Warnings: []string{}}
	if err := makeDirs(o.Paths); err != nil {
		return nil, err
	}
	if err := tlsKey(o.Paths, y.Node, res); err != nil {
		return nil, err
	}
	if err := vault.Generate(o.Paths.DataKey()); err != nil {
		return nil, err
	}
	v, err := vault.Load(o.Paths.DataKey())
	if err != nil {
		return nil, err
	}
	res.DataKeyID = v.KeyID()
	db, err := sqlite.Open(o.Paths.DB(), sqlite.Options{})
	if err != nil {
		return nil, fmt.Errorf("local store: %w", err)
	}
	res.StoreID = db.StoreID()
	_ = db.Close()
	if err := pveIdentity(ctx, o, res); err != nil {
		return nil, err
	}
	return res, nil
}

func makeDirs(p config.Paths) error {
	dirs := []struct {
		path string
		mode os.FileMode
	}{
		{p.EtcDir(), 0o700}, {filepath.Dir(p.TLSKey()), 0o700},
		{p.DataDir(), 0o700}, {p.Artifacts(), 0o700}, {p.FwTx(), 0o700},
		{p.Upgrade(), 0o700}, {p.HostBackup(), 0o700}, {p.Tmp(), 0o700},
		{p.Releases(), 0o755},
	}
	for _, d := range dirs {
		abs := d.path
		if err := os.MkdirAll(abs, d.mode); err != nil {
			return err
		}
		if err := os.Chmod(abs, d.mode); err != nil {
			return err
		}
	}
	return nil
}

func tlsKey(p config.Paths, node string, res *Result) error {
	keyPEM, err := os.ReadFile(p.TLSKey())
	switch {
	case err == nil:
		csr, err := pki.CSRFromKey(keyPEM, node)
		if err != nil {
			return fmt.Errorf("existing TLS key: %w", err)
		}
		res.CSR, res.KeyReused = string(csr), true
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	keyPEM, csr, err := pki.NewKeyAndCSR(node)
	if err != nil {
		return err
	}
	if err := pki.WriteFileAtomic(p.TLSKey(), keyPEM, 0o600); err != nil {
		return err
	}
	res.CSR = string(csr)
	return nil
}

// ---------- PVE identity via pvesh (04 §3.1, 07 §2.1) ----------

func pvesh(ctx context.Context, r host.Runner, args ...string) ([]byte, error) {
	return r.Run(ctx, nil, "pvesh", args...)
}

func getJSON(ctx context.Context, r host.Runner, path string, out any) error {
	b, err := pvesh(ctx, r, "get", path, "--output-format", "json")
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func pveIdentity(ctx context.Context, o Options, res *Result) error {
	r := o.Run
	// Role.
	var roles []struct {
		RoleID string `json:"roleid"`
		Privs  string `json:"privs"`
	}
	if err := getJSON(ctx, r, "/access/roles", &roles); err != nil {
		return fmt.Errorf("reading roles: %w", err)
	}
	want := slices.Clone(Privileges)
	sort.Strings(want)
	var have *string
	for _, ro := range roles {
		if ro.RoleID == RoleID {
			p := ro.Privs
			have = &p
		}
	}
	privArg := func(ps []string) string { return strings.Join(ps, ",") }
	switch {
	case have == nil:
		if _, err := pvesh(ctx, r, "create", "/access/roles", "--roleid", RoleID, "--privs", privArg(want)); err != nil {
			// Sys.AccessNetwork may be unknown to this PVE version (04 §13 #1).
			without := slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == AccessNetwork })
			if _, err2 := pvesh(ctx, r, "create", "/access/roles", "--roleid", RoleID, "--privs", privArg(without)); err2 != nil {
				return fmt.Errorf("creating role: %w", err)
			}
			res.Warnings = append(res.Warnings, AccessNetwork+" was not accepted by this PVE; role created without it")
		}
		res.PVE["role"] = "created"
	case samePrivs(*have, want):
		res.PVE["role"] = "unchanged"
	case samePrivs(*have, without(want, AccessNetwork)):
		res.PVE["role"] = "unchanged"
		res.Warnings = append(res.Warnings, "role lacks "+AccessNetwork)
	default:
		if _, err := pvesh(ctx, r, "set", "/access/roles/"+RoleID, "--privs", privArg(want)); err != nil {
			return fmt.Errorf("updating role: %w", err)
		}
		res.PVE["role"] = "updated"
	}

	// User.
	var users []struct {
		UserID string `json:"userid"`
	}
	if err := getJSON(ctx, r, "/access/users", &users); err != nil {
		return fmt.Errorf("reading users: %w", err)
	}
	if slices.ContainsFunc(users, func(u struct {
		UserID string `json:"userid"`
	}) bool {
		return u.UserID == UserID
	}) {
		res.PVE["user"] = "unchanged"
	} else {
		if _, err := pvesh(ctx, r, "create", "/access/users", "--userid", UserID, "--comment", "claudam agent"); err != nil {
			return fmt.Errorf("creating user: %w", err)
		}
		res.PVE["user"] = "created"
	}

	// ACL.
	var acl []struct {
		Path      string `json:"path"`
		Type      string `json:"type"`
		UGID      string `json:"ugid"`
		RoleID    string `json:"roleid"`
		Propagate any    `json:"propagate"`
	}
	if err := getJSON(ctx, r, "/access/acl", &acl); err != nil {
		return fmt.Errorf("reading ACL: %w", err)
	}
	ok := false
	for _, a := range acl {
		if a.Path == "/" && a.Type == "user" && a.UGID == UserID && a.RoleID == RoleID && truthy(a.Propagate) {
			ok = true
		}
	}
	if ok {
		res.PVE["acl"] = "unchanged"
	} else {
		if _, err := pvesh(ctx, r, "set", "/access/acl", "--path", "/", "--users", UserID, "--roles", RoleID, "--propagate", "1"); err != nil {
			return fmt.Errorf("granting ACL: %w", err)
		}
		res.PVE["acl"] = "granted"
	}

	// Token: the secret exists only in pve-token; if that file is missing
	// the token is recreated.
	var tokens []struct {
		TokenID string `json:"tokenid"`
	}
	if err := getJSON(ctx, r, "/access/users/"+UserID+"/token", &tokens); err != nil {
		return fmt.Errorf("reading tokens: %w", err)
	}
	exists := false
	for _, t := range tokens {
		if t.TokenID == TokenSub {
			exists = true
		}
	}
	_, statErr := os.Stat(o.Paths.PVEToken())
	fileOK := statErr == nil
	switch {
	case exists && fileOK:
		res.PVE["token"] = "unchanged"
		return nil
	case exists:
		if _, err := pvesh(ctx, r, "delete", "/access/users/"+UserID+"/token/"+TokenSub); err != nil {
			return fmt.Errorf("removing token without a local secret: %w", err)
		}
		res.PVE["token"] = "recreated"
	default:
		res.PVE["token"] = "created"
	}
	out, err := pvesh(ctx, r, "create", "/access/users/"+UserID+"/token/"+TokenSub, "--privsep", "0", "--output-format", "json")
	if err != nil {
		return fmt.Errorf("creating token: %w", err)
	}
	var tok struct {
		FullTokenID string `json:"full-tokenid"`
		Value       string `json:"value"`
	}
	if err := json.Unmarshal(out, &tok); err != nil || tok.Value == "" {
		return errors.New("creating token: unexpected answer from pvesh")
	}
	clear(out)
	if tok.FullTokenID != "" && tok.FullTokenID != TokenID {
		return fmt.Errorf("creating token: got id %q", tok.FullTokenID)
	}
	line := []byte(TokenID + "=" + tok.Value + "\n")
	if err := os.MkdirAll(filepath.Dir(o.Paths.PVEToken()), 0o700); err != nil {
		return err
	}
	err = pki.WriteFileAtomic(o.Paths.PVEToken(), line, 0o400)
	clear(line)
	return err
}

func without(ps []string, drop string) []string {
	return slices.DeleteFunc(slices.Clone(ps), func(s string) bool { return s == drop })
}

func samePrivs(have string, want []string) bool {
	h := strings.Split(have, ",")
	for i := range h {
		h[i] = strings.TrimSpace(h[i])
	}
	h = slices.DeleteFunc(h, func(s string) bool { return s == "" })
	sort.Strings(h)
	return slices.Equal(h, want)
}

func truthy(v any) bool {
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
