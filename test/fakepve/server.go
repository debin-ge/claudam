// Package fakepve is an in-process simulation of the PVE 9.3.1 HTTP API used
// by the agent (06 §3, M1-03). It models asynchronous tasks with UPIDs, clone
// locks, SDN locking and pending changes, firewall, pools, storage content
// and a Guest Agent with delayed readiness, and offers fault injection:
// failing a request, and "accept the request but never respond" (06 §4.1).
//
// Behaviour follows 07 §2.1 fact by fact; facts still marked "待核" in the
// design are simulated in the most conservative way and flagged in comments.
package fakepve

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server is a fake PVE node (single-node cluster).
type Server struct {
	Node  string
	Token string // full "user@realm!id=secret" expected in Authorization

	mu sync.Mutex

	vms      map[int]*VM
	tasks    map[string]*Task
	taskSeq  int64
	storages map[string]*Storage
	pools    map[string]*Pool
	sdn      *sdnState
	fw       map[string]*fwScope
	// bridges are the bridges in the node's kernel: the configured ones
	// (static and the applied VNets) and those a reload could not remove
	// while VM ports were on them (07 §2.31). PVE's network listing shows
	// the configured ones only.
	bridges    map[string]bool
	static     map[string]bool     // bridges in /etc/network/interfaces (vmbr0, AddBridge)
	extraPorts map[string][]string // ports on a bridge that are not VM NICs (AddPort)
	ifupWarns  []string            // ifupdown2's "cant remove bridge" warnings
	aptRepos   []AptRepo
	disks      []Disk
	execs      map[int]map[int]*execState
	agentCalls map[int]int // Guest Agent requests per VM, answered or not
	execSeq    int
	rrd        map[int]RRDFunc
	rrdNow     time.Time
	rrdReplay  map[int]map[string][]map[string]any
	macSeq     int

	// Permissions is what GET /access/permissions answers for the token
	// (path -> privilege -> propagate). Nil means the full agent role on /.
	Permissions map[string]map[string]int

	// Node facts.
	Threads   int
	MemoryMiB int64
	PVEVer    string
	Kernel    string
	BootID    string

	// EtcPVE, when set, backs the cluster and node firewall with files under
	// this directory (see fwfiles.go).
	EtcPVE string
	// InterfacesNew, when set, is the path of the host's
	// /etc/network/interfaces.new: its existence replaces the in-memory flag
	// and the node network reload renames it into place (07 §2.1).
	InterfacesNew string
	// InterfacesDiffHook, when set, sees (and may replace) the
	// interfaces-diff of every SDN dry-run. Called with s.mu held.
	InterfacesDiffHook func(diff string) string
	// SNATHooks, when set (SNATHooksQuoted or SNATHooksPlain), renders the
	// SNAT hook lines of subnets with snat=1 into the SDN file, with
	// SNATSource as the address; set it before the first apply, change it
	// later with SetSNATHooks. Off by default: not calibrated beyond the
	// 2026-12-16 readback (07 §2.20).
	SNATHooks  string
	SNATSource string
	// FirewallLag is how long the simulated pve-firewall daemon takes to
	// pick up file changes (10 s on PVE); zero applies them at once.
	FirewallLag time.Duration
	fwStopped   bool
	compiled    *compiledFW
	compiledAt  time.Time

	// TaskDuration is how long asynchronous tasks run.
	TaskDuration time.Duration
	// GuestReadyDelay is how long after start the Guest Agent answers.
	GuestReadyDelay time.Duration
	// Guest handles agent/exec; nil means every command succeeds silently.
	Guest GuestHandler

	interceptors []*interceptor
	reqCount     atomic.Int64
	writes       []string // log of write requests "METHOD path"
	ts           *httptest.Server
	unreachable  atomic.Bool
	tokenRevoked atomic.Bool
	readOnlyFS   atomic.Bool
	heldTasks    map[string]bool
	connReqs     sync.Map // net.Conn -> *atomic.Int64
	hookRebooted func()
}

// New returns a fake node named node with sensible defaults: storage local
// (dir, 1 TiB) and the vmbr0 bridge.
func New(node, token string) *Server {
	s := &Server{
		Node: node, Token: token,
		vms: map[int]*VM{}, tasks: map[string]*Task{}, storages: map[string]*Storage{},
		pools: map[string]*Pool{}, fw: map[string]*fwScope{}, bridges: map[string]bool{"vmbr0": true},
		static: map[string]bool{"vmbr0": true}, extraPorts: map[string][]string{},
		Threads: 32, MemoryMiB: 128 * 1024, PVEVer: "9.3.1", Kernel: "6.17.2-1-pve", BootID: "boot-1",
		TaskDuration: 30 * time.Millisecond, GuestReadyDelay: 50 * time.Millisecond,
		heldTasks: map[string]bool{}, execs: map[int]map[int]*execState{},
		aptRepos: []AptRepo{
			{Path: "/etc/apt/sources.list.d/pve-enterprise.sources", Enabled: false, Components: "pve-enterprise"},
			{Path: "/etc/apt/sources.list.d/proxmox.sources", Enabled: true, Components: "pve-no-subscription"},
		},
	}
	s.sdn = newSDN()
	s.storages["local"] = &Storage{ID: "local", Type: "dir", Path: "/var/lib/vz", Content: "iso,vztmpl,backup", TotalBytes: 1 << 40, Active: true, volumes: map[string]*Volume{}}
	return s
}

// Start serves the API over TLS. It returns the base URL
// (https://127.0.0.1:port) and the SHA-256 fingerprint of the certificate.
func (s *Server) Start() (string, string) {
	ts := httptest.NewUnstartedServer(s)
	ts.EnableHTTP2 = false
	ts.Config.IdleTimeout = 5 * time.Second // pveproxy: idle keep-alive 5 s (07 §2.1)
	ts.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, c)
	}
	ts.StartTLS()
	s.ts = ts
	cert := ts.TLS.Certificates[0].Certificate[0]
	sum := sha256.Sum256(cert)
	return ts.URL, colonHex(sum[:])
}

type connKey struct{}

// Close stops the server.
func (s *Server) Close() {
	if s.ts != nil {
		s.ts.Close()
	}
}

// URL returns the server base URL.
func (s *Server) URL() string { return s.ts.URL }

// TLSConfig returns the server certificate pool helpers for clients.
func (s *Server) Certificate() *tls.Certificate { return &s.ts.TLS.Certificates[0] }

func colonHex(b []byte) string {
	parts := make([]string, len(b))
	for i, x := range b {
		parts[i] = fmt.Sprintf("%02X", x)
	}
	return strings.Join(parts, ":")
}

// SetUnreachable makes every request fail at the connection level.
func (s *Server) SetUnreachable(v bool) { s.unreachable.Store(v) }

// SetTokenRevoked makes every request fail authentication, as after the
// agent's API token was deleted or its secret changed.
func (s *Server) SetTokenRevoked(v bool) { s.tokenRevoked.Store(v) }

// SetReadOnlyFS makes every configuration write fail as if /etc/pve were
// read-only.
func (s *Server) SetReadOnlyFS(v bool) { s.readOnlyFS.Store(v) }

// Writes returns the log of write requests seen so far.
func (s *Server) Writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.writes...)
}

// ---------- fault injection ----------

// Behavior of an intercepted request.
type Behavior int

const (
	// Fail returns an HTTP error without performing the request.
	Fail Behavior = iota
	// AcceptNoResponse performs the request and then never answers
	// (holds the connection until the client gives up).
	AcceptNoResponse
	// Delay performs the request after a pause.
	Delay
	// Hook runs a function first and then performs the request (an
	// outside change that lands just before it).
	Hook
)

type interceptor struct {
	method string
	path   *regexp.Regexp
	b      Behavior
	status int
	msg    string
	delay  time.Duration
	fn     func()
	times  int // remaining; <0 means forever
}

// Intercept registers a fault for requests matching method and the path
// regular expression (matched against the path after /api2/json). times < 0
// applies forever.
func (s *Server) Intercept(method, pathRE string, b Behavior, status int, msg string, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interceptors = append(s.interceptors, &interceptor{method: method, path: regexp.MustCompile(pathRE), b: b, status: status, msg: msg, times: times})
}

// OnRequest runs f just before matching requests are performed, times
// times (<0: forever).
func (s *Server) OnRequest(method, pathRE string, f func(), times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interceptors = append(s.interceptors, &interceptor{method: method, path: regexp.MustCompile(pathRE), b: Hook, fn: f, times: times})
}

// ClearIntercepts removes all interceptors.
func (s *Server) ClearIntercepts() {
	s.mu.Lock()
	s.interceptors = nil
	s.mu.Unlock()
}

func (s *Server) match(method, path string) *interceptor {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ic := range s.interceptors {
		if ic.times == 0 {
			continue
		}
		if (ic.method == "" || ic.method == method) && ic.path.MatchString(path) {
			if ic.times > 0 {
				ic.times--
			}
			c := *ic
			return &c
		}
	}
	return nil
}

// ---------- HTTP plumbing ----------

type apiError struct {
	status int
	msg    string
	errors map[string]string
	// bare: status line only, empty body. pveproxy answers this way when
	// an error message still holds a CR after it is cut to one line
	// (07 §2.1, "存储").
	bare bool
}

func (e *apiError) Error() string { return e.msg }

func errf(status int, format string, args ...any) *apiError {
	return &apiError{status: status, msg: fmt.Sprintf(format, args...)}
}

func paramErr(field, msg string) *apiError {
	return &apiError{status: 400, msg: "Parameter verification failed.", errors: map[string]string{field: msg}}
}

type req struct {
	method string
	path   string
	parts  []string
	params url.Values
	upload *uploadFile
	ctx    context.Context
}

type uploadFile struct {
	name string
	data []byte
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.unreachable.Load() {
		if hj, ok := w.(http.Hijacker); ok {
			c, _, _ := hj.Hijack()
			_ = c.Close()
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	// pveproxy: at most 100 requests per connection (07 §2.1).
	if c, ok := r.Context().Value(connKey{}).(net.Conn); ok {
		v, _ := s.connReqs.LoadOrStore(c, new(atomic.Int64))
		if v.(*atomic.Int64).Add(1) >= 100 {
			w.Header().Set("Connection", "close")
		}
	}
	s.reqCount.Add(1)
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	if !s.authorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"data":null}`))
		return
	}
	q, err := parseParams(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q.path = path
	q.parts = strings.Split(strings.Trim(path, "/"), "/")
	q.ctx = r.Context()
	if r.Method != http.MethodGet {
		s.mu.Lock()
		s.writes = append(s.writes, r.Method+" "+path)
		s.mu.Unlock()
	}
	ic := s.match(r.Method, path)
	if ic != nil && ic.b == Fail {
		writeErr(w, errf(ic.status, "%s", ic.msg))
		return
	}
	if ic != nil && ic.b == Delay {
		time.Sleep(ic.delay)
	}
	if ic != nil && ic.b == Hook {
		ic.fn()
	}
	if r.Method != http.MethodGet && s.readOnlyFS.Load() && !strings.Contains(path, "/agent/") && !strings.HasSuffix(path, "/status") {
		writeErr(w, errf(500, "unable to open file '/etc/pve/nodes/%s/...' - Read-only file system", s.Node))
		return
	}
	data, err := s.route(q)
	if ic != nil && ic.b == AcceptNoResponse {
		<-r.Context().Done()
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (s *Server) authorized(r *http.Request) bool {
	if s.tokenRevoked.Load() {
		return false
	}
	if s.Token == "" {
		return true
	}
	return r.Header.Get("Authorization") == "PVEAPIToken="+s.Token
}

func writeErr(w http.ResponseWriter, err error) {
	ae, ok := err.(*apiError)
	if !ok {
		ae = &apiError{status: 500, msg: err.Error()}
	}
	if ae.bare {
		w.WriteHeader(ae.status)
		return
	}
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	w.WriteHeader(ae.status)
	body := map[string]any{"data": nil}
	if ae.errors != nil {
		body["errors"] = ae.errors
	}
	// PVE puts the message in the status line; mirror it in "message" too.
	body["message"] = ae.msg
	_ = json.NewEncoder(w).Encode(body)
}

func parseParams(r *http.Request) (req, error) {
	q := req{method: r.Method, params: url.Values{}}
	for k, v := range r.URL.Query() {
		q.params[k] = v
	}
	if r.Body == nil {
		return q, nil
	}
	ct, ctParams, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch ct {
	case "application/json":
		var m map[string]any
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil && err != io.EOF {
			return q, errf(400, "invalid JSON body: %v", err)
		}
		for k, v := range m {
			// decode_json turns null into undef, which pveproxy treats as
			// not given; "" stays an empty string (07 §2.19).
			if v == nil {
				continue
			}
			q.params.Set(k, stringify(v))
		}
	case "multipart/form-data":
		if err := parseUpload(r.Body, ctParams["boundary"], &q); err != nil {
			return q, err
		}
	default:
		if err := r.ParseForm(); err == nil {
			// decode_urlencoded splits "key=" into a key with no value,
			// which counts as not given (07 §2.19).
			for k, v := range r.PostForm {
				v = slices.DeleteFunc(v, func(x string) bool { return x == "" })
				if len(v) > 0 {
					q.params[k] = v
				}
			}
		}
	}
	return q, nil
}

// uploadFields are the only form fields pveproxy reads ahead of the file
// part, each optional, in this order (pve-http-server AnyEvent.pm,
// file_upload_multipart; 07 §2.1).
var uploadFields = []string{"content", "checksum-algorithm", "checksum"}

// parseUpload reads a file upload the way pveproxy does: the fields of
// uploadFields in order, then the file part named "filename" with a
// filename attribute. Anything else makes pveproxy's part regex span into
// the next part and die with a message holding a CR, which goes out as a
// bare 400. (pveproxy would write parts after the file into the file; the
// fake refuses them so a test notices.)
func parseUpload(body io.Reader, boundary string, q *req) error {
	bad := &apiError{status: 400, bare: true}
	mr := multipart.NewReader(body, boundary)
	next := 0
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil || q.upload != nil {
			return bad
		}
		b, _ := io.ReadAll(p)
		if p.FileName() != "" {
			if p.FormName() != "filename" {
				return errf(500, "wrong field name '%s' for file upload, expected 'filename'", p.FormName())
			}
			q.upload = &uploadFile{name: p.FileName(), data: b}
			continue
		}
		i := slices.Index(uploadFields[next:], p.FormName())
		if i < 0 {
			return bad
		}
		next += i + 1
		q.params.Set(p.FormName(), strings.TrimSpace(string(b)))
	}
	return nil
}

func stringify(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "1"
		}
		return "0"
	case []any:
		b, _ := json.Marshal(x)
		return string(b)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func (q req) get(k string) string { return q.params.Get(k) }

func (q req) has(k string) bool { _, ok := q.params[k]; return ok }

func (q req) bool(k string) bool {
	v := q.params.Get(k)
	return v == "1" || v == "true"
}

func (q req) int(k string) (int, bool) {
	v := q.params.Get(k)
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

// route dispatches by path. Callers hold no lock.
func (s *Server) route(q req) (any, error) {
	p := q.parts
	if len(p) == 0 || p[0] == "" {
		return nil, errf(404, "no such path")
	}
	switch p[0] {
	case "version":
		return map[string]any{"version": s.PVEVer, "release": "9.3", "repoid": "fake"}, nil
	case "cluster":
		return s.routeCluster(q, p[1:])
	case "access":
		if len(p) == 2 && p[1] == "permissions" && q.method == http.MethodGet {
			return s.permissions(), nil
		}
		return nil, errf(501, "not implemented: %s", q.path)
	case "nodes":
		if len(p) == 1 && q.method == http.MethodGet {
			return []any{map[string]any{"node": s.Node, "status": "online", "type": "node"}}, nil
		}
		if len(p) < 2 || p[1] != s.Node {
			return nil, errf(595, "no such node")
		}
		return s.routeNode(q, p[2:])
	case "pools":
		return s.routePools(q, p[1:])
	case "storage":
		return s.routeStorageConfig(q, p[1:])
	}
	return nil, errf(501, "Method '%s %s' not implemented", q.method, q.path)
}

func (s *Server) routeCluster(q req, p []string) (any, error) {
	if len(p) == 0 {
		return nil, errf(404, "not found")
	}
	switch p[0] {
	case "nextid":
		s.mu.Lock()
		defer s.mu.Unlock()
		if id, ok := q.int("vmid"); ok {
			if _, used := s.vms[id]; used {
				return nil, errf(400, "VM %d already exists", id)
			}
			return strconv.Itoa(id), nil
		}
		for id := 100; ; id++ {
			if _, used := s.vms[id]; !used {
				return strconv.Itoa(id), nil
			}
		}
	case "sdn":
		return s.routeSDN(q, p[1:])
	case "firewall":
		return s.routeFirewall(q, "cluster", p[1:])
	case "resources":
		return s.clusterResources(), nil
	}
	return nil, errf(501, "not implemented: %s", q.path)
}

func (s *Server) routeNode(q req, p []string) (any, error) {
	if len(p) == 0 {
		return []any{}, nil
	}
	switch p[0] {
	case "status":
		if q.method == http.MethodPost {
			return s.nodePower(q)
		}
		return s.nodeStatus(), nil
	case "qemu":
		return s.routeQemu(q, p[1:])
	case "tasks":
		return s.routeTasks(q, p[1:])
	case "storage":
		return s.routeNodeStorage(q, p[1:])
	case "network":
		return s.nodeNetwork(q), nil
	case "firewall":
		return s.routeFirewall(q, "node", p[1:])
	case "apt":
		if len(p) > 1 && p[1] == "repositories" {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.aptRepositories(), nil
		}
	case "disks":
		return s.routeDisks(q, p[1:])
	case "version":
		return map[string]any{"version": s.PVEVer}, nil
	}
	return nil, errf(501, "not implemented: %s", q.path)
}

// FullPrivileges is the agent role (04 §3.2), kept in step with
// setup.Privileges by a test.
var FullPrivileges = []string{
	"Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.AllocateTemplate", "Datastore.Audit",
	"Pool.Allocate", "Pool.Audit", "SDN.Allocate", "SDN.Audit", "SDN.Use",
	"Sys.AccessNetwork", "Sys.Audit", "Sys.Modify", "Sys.PowerMgmt",
	"VM.Allocate", "VM.Audit", "VM.Clone", "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk",
	"VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options",
	"VM.GuestAgent.Audit", "VM.GuestAgent.Unrestricted", "VM.PowerMgmt",
}

func (s *Server) permissions() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Permissions != nil {
		return s.Permissions
	}
	root := map[string]int{}
	for _, p := range FullPrivileges {
		root[p] = 1
	}
	return map[string]any{"/": root}
}

func (s *Server) nodeStatus() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{
		"cpuinfo":    map[string]any{"cpus": s.Threads, "sockets": 1, "cores": s.Threads / 2, "model": "Fake CPU"},
		"memory":     map[string]any{"total": s.MemoryMiB << 20, "used": int64(8) << 30, "free": (s.MemoryMiB - 8*1024) << 20},
		"pveversion": "pve-manager/" + s.PVEVer,
		"kversion":   "Linux " + s.Kernel,
		"uptime":     1000,
	}
}

// SetRebootHook sets a function run when a node reboot is requested.
func (s *Server) SetRebootHook(f func()) {
	s.mu.Lock()
	s.hookRebooted = f
	s.mu.Unlock()
}

func (s *Server) nodePower(q req) (any, error) {
	cmd := q.get("command")
	if cmd != "reboot" && cmd != "shutdown" {
		return nil, paramErr("command", "value must be one of reboot, shutdown")
	}
	s.mu.Lock()
	f := s.hookRebooted
	s.mu.Unlock()
	if f != nil {
		go f()
	}
	return nil, nil
}

func (s *Server) clusterResources() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []any
	for _, id := range s.sortedVMIDs() {
		vm := s.vms[id]
		out = append(out, map[string]any{"type": "qemu", "vmid": id, "node": s.Node, "name": vm.Name, "status": vm.Status, "template": b2i(vm.Template)})
	}
	return out
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Server) sortedVMIDs() []int {
	ids := make([]int, 0, len(s.vms))
	for id := range s.vms {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

// ---------- apt ----------

// AptRepo is a configured repository.
type AptRepo struct {
	Path       string
	Enabled    bool
	Components string
}

func (s *Server) aptRepositories() any {
	var files []any
	for _, r := range s.aptRepos {
		files = append(files, map[string]any{"path": r.Path, "repositories": []any{map[string]any{
			"Enabled": b2i(r.Enabled), "Components": []string{r.Components}, "Types": []string{"deb"}}}})
	}
	return map[string]any{"files": files}
}

// SetAptRepos replaces the repository list.
func (s *Server) SetAptRepos(r []AptRepo) {
	s.mu.Lock()
	s.aptRepos = r
	s.mu.Unlock()
}
