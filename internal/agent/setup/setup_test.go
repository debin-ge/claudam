package setup

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
)

// fakePVESH keeps the access state pvesh would change.
type fakePVESH struct {
	mu            sync.Mutex
	roles         map[string]string
	users         map[string]bool
	acl           [][4]string // path, ugid, role, propagate
	tokens        map[string]bool
	rejectNetwork bool
	calls         [][]string
	secret        int
}

func newFake() *fakePVESH {
	return &fakePVESH{roles: map[string]string{"PVEAdmin": "Sys.Audit"}, users: map[string]bool{"root@pam": true}, tokens: map[string]bool{}}
}

func arg(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakePVESH) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	if name != "pvesh" || len(args) < 2 {
		return nil, &host.ExitError{Cmd: name, Code: 127}
	}
	verb, path := args[0], args[1]
	fail := func(msg string) ([]byte, error) { return nil, &host.ExitError{Cmd: name, Code: 255, Stderr: msg} }
	switch {
	case verb == "get" && path == "/access/roles":
		var out []map[string]any
		for k, v := range f.roles {
			out = append(out, map[string]any{"roleid": k, "privs": v, "special": 0})
		}
		return json.Marshal(out)
	case verb == "create" && path == "/access/roles":
		id := arg(args, "--roleid")
		if _, ok := f.roles[id]; ok {
			return fail("role already exists")
		}
		privs := arg(args, "--privs")
		if f.rejectNetwork && strings.Contains(privs, AccessNetwork) {
			return fail("invalid privilege name")
		}
		ps := strings.Split(privs, ",")
		slices.Sort(ps)
		f.roles[id] = strings.Join(ps, ",")
		return nil, nil
	case verb == "set" && strings.HasPrefix(path, "/access/roles/"):
		ps := strings.Split(arg(args, "--privs"), ",")
		slices.Sort(ps)
		f.roles[strings.TrimPrefix(path, "/access/roles/")] = strings.Join(ps, ",")
		return nil, nil
	case verb == "get" && path == "/access/users":
		var out []map[string]any
		for u := range f.users {
			out = append(out, map[string]any{"userid": u})
		}
		return json.Marshal(out)
	case verb == "create" && path == "/access/users":
		f.users[arg(args, "--userid")] = true
		return nil, nil
	case verb == "get" && path == "/access/acl":
		var out []map[string]any
		for _, a := range f.acl {
			out = append(out, map[string]any{"path": a[0], "type": "user", "ugid": a[1], "roleid": a[2], "propagate": 1})
		}
		return json.Marshal(out)
	case verb == "set" && path == "/access/acl":
		f.acl = append(f.acl, [4]string{arg(args, "--path"), arg(args, "--users"), arg(args, "--roles"), arg(args, "--propagate")})
		return nil, nil
	case verb == "get" && path == "/access/users/"+UserID+"/token":
		out := []map[string]any{}
		for t := range f.tokens {
			out = append(out, map[string]any{"tokenid": t, "privsep": 0})
		}
		return json.Marshal(out)
	case verb == "create" && path == "/access/users/"+UserID+"/token/"+TokenSub:
		if !f.users[UserID] {
			return fail("no such user")
		}
		if f.tokens[TokenSub] {
			return fail("token already exists")
		}
		f.tokens[TokenSub] = true
		f.secret++
		return json.Marshal(map[string]any{"full-tokenid": TokenID, "info": map[string]any{"privsep": 0}, "value": "secret-value-" + string(rune('0'+f.secret))})
	case verb == "delete" && path == "/access/users/"+UserID+"/token/"+TokenSub:
		delete(f.tokens, TokenSub)
		return nil, nil
	}
	return fail("unexpected " + strings.Join(args, " "))
}

func writeYAML(t *testing.T, p config.Paths) {
	t.Helper()
	if err := os.MkdirAll(p.Abs("/etc/claudam-agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	y := "schema: 1\nnode: pve01\nhostNumber: 1\npublicAddress: 203.0.113.121\n"
	if err := os.WriteFile(p.AgentYAML(), []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInitIdempotent(t *testing.T) {
	p := config.Paths{Root: t.TempDir()}
	writeYAML(t, p)
	f := newFake()
	o := Options{Paths: p, Run: f, SkipRootCheck: true}
	r1, err := Init(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r1.KeyReused || r1.CSR == "" || r1.StoreID == "" || r1.DataKeyID == "" {
		t.Fatalf("first run: %+v", r1)
	}
	for k, want := range map[string]string{"role": "created", "user": "created", "acl": "granted", "token": "created"} {
		if r1.PVE[k] != want {
			t.Errorf("first run %s = %s, want %s", k, r1.PVE[k], want)
		}
	}
	tok, _ := os.ReadFile(p.PVEToken())
	if string(tok) != TokenID+"=secret-value-1\n" {
		t.Fatalf("pve-token: %q", tok)
	}
	if fi, _ := os.Stat(p.PVEToken()); fi.Mode().Perm() != 0o400 {
		t.Fatalf("pve-token mode %v", fi.Mode().Perm())
	}
	// The token secret never appears in a command line.
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c, " "), "secret-value") {
			t.Fatalf("secret in command line: %v", c)
		}
	}

	r2, err := Init(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.KeyReused || r2.StoreID != r1.StoreID || r2.DataKeyID != r1.DataKeyID {
		t.Fatalf("second run changed local state: %+v", r2)
	}
	for _, k := range []string{"role", "user", "acl", "token"} {
		if r2.PVE[k] != "unchanged" {
			t.Errorf("second run %s = %s", k, r2.PVE[k])
		}
	}
	if len(f.acl) != 1 || len(f.tokens) != 1 {
		t.Fatalf("duplicated grants or tokens: %v %v", f.acl, f.tokens)
	}

	// Lost local token file: the token is recreated.
	_ = os.Chmod(p.PVEToken(), 0o600)
	_ = os.Remove(p.PVEToken())
	r3, err := Init(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r3.PVE["token"] != "recreated" {
		t.Fatalf("token after losing the file: %s", r3.PVE["token"])
	}
	if tok, _ := os.ReadFile(p.PVEToken()); string(tok) != TokenID+"=secret-value-2\n" {
		t.Fatalf("pve-token: %q", tok)
	}

	// A role changed by hand is set back.
	f.roles[RoleID] = "Sys.Audit"
	r4, _ := Init(context.Background(), o)
	if r4.PVE["role"] != "updated" || !samePrivs(f.roles[RoleID], Privileges) {
		t.Fatalf("role not restored: %s %s", r4.PVE["role"], f.roles[RoleID])
	}
}

func TestInitWithoutAccessNetwork(t *testing.T) {
	p := config.Paths{Root: t.TempDir()}
	writeYAML(t, p)
	f := newFake()
	f.rejectNetwork = true
	r, err := Init(context.Background(), Options{Paths: p, Run: f, SkipRootCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Warnings) == 0 || strings.Contains(f.roles[RoleID], AccessNetwork) {
		t.Fatalf("expected a warning and a role without %s: %+v %s", AccessNetwork, r, f.roles[RoleID])
	}
	r2, _ := Init(context.Background(), Options{Paths: p, Run: f, SkipRootCheck: true})
	if r2.PVE["role"] != "unchanged" {
		t.Fatalf("role churns when %s is rejected: %s", AccessNetwork, r2.PVE["role"])
	}
}

func TestInitRequiresRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if _, err := Init(context.Background(), Options{Paths: config.Paths{Root: t.TempDir()}, Run: newFake()}); err == nil {
		t.Fatal("init ran without root")
	}
}
