package pve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// ---------- VMs ----------

// VMSummary is an entry of GET /nodes/{node}/qemu.
type VMSummary struct {
	VMID     int
	Name     string
	Status   string
	Template bool
	Lock     string
	CPUs     int
	MaxMem   int64
}

// ListVMs lists VMs on the node.
func (c *Client) ListVMs(ctx context.Context) ([]VMSummary, error) {
	var raw []map[string]any
	if err := c.Get(ctx, c.N("/qemu"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]VMSummary, 0, len(raw))
	for _, m := range raw {
		out = append(out, VMSummary{VMID: int(Int(m["vmid"])), Name: Str(m["name"]), Status: Str(m["status"]),
			Template: Str(m["template"]) == "1", Lock: Str(m["lock"]), CPUs: int(Int(m["cpus"])), MaxMem: Int(m["maxmem"])})
	}
	return out, nil
}

// VMConfig reads a VM configuration as strings. ok is false when the VM
// does not exist.
func (c *Client) VMConfig(ctx context.Context, vmid int) (map[string]string, bool, error) {
	var raw map[string]any
	err := c.Get(ctx, c.N("/qemu/%d/config", vmid), nil, &raw)
	if err != nil {
		if IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return StrMap(raw), true, nil
}

// VMState is GET status/current.
type VMState struct {
	Exists bool
	Status string
	Lock   string
	Agent  bool
	// Uptime is how long the QEMU process has run, in seconds; 0 when
	// stopped (07 §2.13).
	Uptime int64
}

// VMStatus reads the run state of a VM.
func (c *Client) VMStatus(ctx context.Context, vmid int) (VMState, error) {
	var raw map[string]any
	err := c.Get(ctx, c.N("/qemu/%d/status/current", vmid), nil, &raw)
	if err != nil {
		if IsNotFound(err) {
			return VMState{}, nil
		}
		return VMState{}, err
	}
	return VMState{Exists: true, Status: Str(raw["status"]), Lock: Str(raw["lock"]), Agent: Str(raw["agent"]) == "1", Uptime: Int(raw["uptime"])}, nil
}

// InProgress reports whether a VM is locked or has an active task; either
// means "in progress", never "failed" (04 §4.1).
func (c *Client) InProgress(ctx context.Context, vmid int, cfg map[string]string) (bool, error) {
	b, err := c.Busy(ctx, vmid, cfg)
	return b != nil, err
}

// Busy says why a VM is in progress (its lock and active tasks), or nil
// when it is not (04 §4.1). The lock comes from cfg when given.
func (c *Client) Busy(ctx context.Context, vmid int, cfg map[string]string) (*resources.VMBusy, error) {
	b := &resources.VMBusy{VMID: vmid}
	if cfg != nil {
		b.Lock = cfg["lock"]
	}
	ts, err := c.ActiveTasksFor(ctx, vmid)
	if err != nil {
		if b.Lock != "" {
			// Locked is enough to wait; the task list only explains it.
			b.Foreign = true
			return b, nil
		}
		return nil, err
	}
	own := false
	for _, t := range ts {
		wt := resources.WaitingTask{Type: t.Type, User: t.User, Since: time.Unix(t.StartTime, 0).UTC().Format(time.RFC3339)}
		if t.TokenID != "" {
			wt.User += "!" + t.TokenID
		}
		wt.Own = c.token != "" && wt.User == c.token
		own = own || wt.Own
		b.Foreign = b.Foreign || !wt.Own
		b.Tasks = append(b.Tasks, wt)
	}
	if b.Lock != "" && !own {
		b.Foreign = true
	}
	if b.Lock == "" && len(b.Tasks) == 0 {
		return nil, nil
	}
	return b, nil
}

// BusyError is the in-progress error for a busy VM; the condition details
// carry the busy record as "busy".
func BusyError(b *resources.VMBusy) *reconcile.Error {
	e := reconcile.InProgress("%s", b.Message())
	e.Details = map[string]any{"busy": *b}
	return e
}

// Clone starts a full clone of src into newid with the ownership marker in
// the description and the pool set at creation (01 §6.3).
func (c *Client) Clone(ctx context.Context, src, newid int, name, description, pool, storage string) (string, error) {
	var upid string
	p := Params{"newid": newid, "name": name, "description": description, "storage": storage, "full": 1, "format": "qcow2"}
	if pool != "" {
		// The access point goes into no pool: the parameter is left out,
		// never sent empty (04 §14.3).
		p["pool"] = pool
	}
	err := c.Post(ctx, c.N("/qemu/%d/clone", src), p, &upid)
	return upid, err
}

// CreateVM creates a VM (template build).
func (c *Client) CreateVM(ctx context.Context, p Params) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/qemu"), p, &upid)
	return upid, err
}

// SetConfig writes VM configuration synchronously (PUT). Values are sent as
// given, so explicit zeros are kept.
func (c *Client) SetConfig(ctx context.Context, vmid int, p Params) error {
	return c.Put(ctx, c.N("/qemu/%d/config", vmid), p, nil)
}

// Start powers a VM on.
func (c *Client) Start(ctx context.Context, vmid int) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/qemu/%d/status/start", vmid), Params{}, &upid)
	return upid, err
}

// Shutdown shuts a VM down, forcing a stop after timeout seconds.
func (c *Client) Shutdown(ctx context.Context, vmid int, timeout int) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/qemu/%d/status/shutdown", vmid), Params{"timeout": timeout, "forceStop": 1}, &upid)
	return upid, err
}

// Stop hard-stops a VM.
func (c *Client) Stop(ctx context.Context, vmid int) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/qemu/%d/status/stop", vmid), Params{}, &upid)
	return upid, err
}

// Resize grows a disk to an absolute size like "40G".
func (c *Client) Resize(ctx context.Context, vmid int, disk, size string) (string, error) {
	var upid string
	err := c.Put(ctx, c.N("/qemu/%d/resize", vmid), Params{"disk": disk, "size": size}, &upid)
	return upid, err
}

// ConvertTemplate converts a VM into a template.
func (c *Client) ConvertTemplate(ctx context.Context, vmid int) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/qemu/%d/template", vmid), Params{}, &upid)
	return upid, err
}

// Destroy deletes a VM with purge and unreferenced disks (04 §4.6).
func (c *Client) Destroy(ctx context.Context, vmid int) (string, error) {
	var upid string
	q := url.Values{"purge": {"1"}, "destroy-unreferenced-disks": {"1"}}
	err := c.Delete(ctx, c.N("/qemu/%d", vmid), q, &upid)
	return upid, err
}

// ---------- node ----------

// NodeStatus is the subset of GET /nodes/{node}/status we use.
type NodeStatus struct {
	Threads     int
	MemoryBytes int64
	PVEVersion  string
	Kernel      string
	CPUModel    string
	Sockets     int
	Cores       int
}

// NodeStatus reads node facts.
func (c *Client) NodeStatus(ctx context.Context) (NodeStatus, error) {
	var raw map[string]any
	if err := c.Get(ctx, c.N("/status"), nil, &raw); err != nil {
		return NodeStatus{}, err
	}
	ns := NodeStatus{PVEVersion: Str(raw["pveversion"]), Kernel: Str(raw["kversion"])}
	if ci, ok := raw["cpuinfo"].(map[string]any); ok {
		ns.Threads, ns.CPUModel = int(Int(ci["cpus"])), Str(ci["model"])
		ns.Sockets, ns.Cores = int(Int(ci["sockets"])), int(Int(ci["cores"]))
	}
	if m, ok := raw["memory"].(map[string]any); ok {
		ns.MemoryBytes = Int(m["total"])
	}
	return ns, nil
}

// Version returns the PVE version string.
func (c *Client) Version(ctx context.Context) (string, error) {
	var raw map[string]any
	if err := c.Get(ctx, "/version", nil, &raw); err != nil {
		return "", err
	}
	return Str(raw["version"]), nil
}

// Bridge is a node network interface of bridge type.
type Bridge struct {
	Iface   string
	CIDR    string
	Gateway string
	Active  bool
}

// Bridges lists node bridges (GET /nodes/{node}/network?type=any_bridge).
func (c *Client) Bridges(ctx context.Context) (map[string]Bridge, error) {
	var raw []map[string]any
	if err := c.Get(ctx, c.N("/network"), url.Values{"type": {"any_bridge"}}, &raw); err != nil {
		return nil, err
	}
	out := map[string]Bridge{}
	for _, m := range raw {
		b := Bridge{Iface: Str(m["iface"]), CIDR: Str(m["cidr"]), Gateway: Str(m["gateway"]), Active: Str(m["active"]) == "1"}
		out[b.Iface] = b
	}
	return out, nil
}

// RebootNode asks PVE to reboot the node.
func (c *Client) RebootNode(ctx context.Context) error {
	return c.Post(ctx, c.N("/status"), Params{"command": "reboot"}, nil)
}

// NodeDisk is an entry of GET /nodes/{node}/disks/list.
type NodeDisk struct {
	DevPath string
	ByID    string
	Size    int64
	Used    string
}

// Disks lists node block devices.
func (c *Client) Disks(ctx context.Context) ([]NodeDisk, error) {
	var raw []map[string]any
	if err := c.Get(ctx, c.N("/disks/list"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]NodeDisk, 0, len(raw))
	for _, m := range raw {
		out = append(out, NodeDisk{DevPath: Str(m["devpath"]), ByID: Str(m["by_id_link"]), Size: Int(m["size"]), Used: Str(m["used"])})
	}
	return out, nil
}

// CreateDirectoryStorage formats a disk, mounts it under /mnt/pve/<name>
// and registers it as a directory storage (04 §12.5). Returns the UPID.
func (c *Client) CreateDirectoryStorage(ctx context.Context, device, name, fs string) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/disks/directory"), Params{"device": device, "name": name, "filesystem": fs, "add_storage": 1}, &upid)
	return upid, err
}

// AptRepo is a configured package repository.
type AptRepo struct {
	Path       string
	Enabled    bool
	Components []string
}

// AptRepositories lists repositories.
func (c *Client) AptRepositories(ctx context.Context) ([]AptRepo, error) {
	var raw struct {
		Files []struct {
			Path         string `json:"path"`
			Repositories []struct {
				Enabled    any      `json:"Enabled"`
				Components []string `json:"Components"`
			} `json:"repositories"`
		} `json:"files"`
	}
	if err := c.Get(ctx, c.N("/apt/repositories"), nil, &raw); err != nil {
		return nil, err
	}
	var out []AptRepo
	for _, f := range raw.Files {
		for _, r := range f.Repositories {
			out = append(out, AptRepo{Path: f.Path, Enabled: Str(r.Enabled) == "1", Components: r.Components})
		}
	}
	return out, nil
}

// ---------- storage ----------

// StorageConfig reads /storage/{id}; ok false when missing.
func (c *Client) StorageConfig(ctx context.Context, id string) (map[string]string, bool, error) {
	var raw map[string]any
	if err := c.Get(ctx, "/storage/"+id, nil, &raw); err != nil {
		if IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return StrMap(raw), true, nil
}

// UpdateStorage changes storage configuration.
func (c *Client) UpdateStorage(ctx context.Context, id string, p Params) error {
	return c.Put(ctx, "/storage/"+id, p, nil)
}

// StorageStatus is GET /nodes/{node}/storage/{id}/status.
type StorageStatus struct {
	Total, Used, Avail int64
	Active             bool
	Content            string
}

// StorageStatus reads storage status.
func (c *Client) StorageStatus(ctx context.Context, id string) (StorageStatus, error) {
	var raw map[string]any
	if err := c.Get(ctx, c.N("/storage/%s/status", id), nil, &raw); err != nil {
		if strings.Contains(MessageOf(err), "not online") {
			return StorageStatus{}, reconcile.Wrap(reconcile.ClassGlobal, "StorageOffline", err)
		}
		return StorageStatus{}, err
	}
	return StorageStatus{Total: Int(raw["total"]), Used: Int(raw["used"]), Avail: Int(raw["avail"]),
		Active: Str(raw["active"]) == "1", Content: Str(raw["content"])}, nil
}

// StorageVolume is a storage content entry.
type StorageVolume struct {
	VolID   string
	VMID    int
	Size    int64
	Content string
}

// StorageContent lists volumes, optionally for one VMID and content type.
func (c *Client) StorageContent(ctx context.Context, storage string, vmid int, content string) ([]StorageVolume, error) {
	q := url.Values{}
	if vmid > 0 {
		q.Set("vmid", strconv.Itoa(vmid))
	}
	if content != "" {
		q.Set("content", content)
	}
	var raw []map[string]any
	if err := c.Get(ctx, c.N("/storage/%s/content", storage), q, &raw); err != nil {
		return nil, err
	}
	out := make([]StorageVolume, 0, len(raw))
	for _, m := range raw {
		out = append(out, StorageVolume{VolID: Str(m["volid"]), VMID: int(Int(m["vmid"])), Size: Int(m["size"]), Content: Str(m["content"])})
	}
	return out, nil
}

// DeleteVolume deletes a volume; it returns a task UPID.
func (c *Client) DeleteVolume(ctx context.Context, storage, volid string) (string, error) {
	var upid string
	err := c.Delete(ctx, c.N("/storage/%s/content/%s", storage, url.PathEscape(volid)), nil, &upid)
	return upid, err
}

// DownloadURL starts a download into a storage.
func (c *Client) DownloadURL(ctx context.Context, storage string, p Params) (string, error) {
	var upid string
	err := c.Post(ctx, c.N("/storage/%s/download-url", storage), p, &upid)
	return upid, err
}

// ---------- pools ----------

// Pools lists pool ids.
func (c *Client) Pools(ctx context.Context) (map[string]bool, error) {
	var raw []map[string]any
	if err := c.Get(ctx, "/pools", nil, &raw); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, m := range raw {
		out[Str(m["poolid"])] = true
	}
	return out, nil
}

// CreatePool creates a pool.
func (c *Client) CreatePool(ctx context.Context, id string) error {
	return c.Post(ctx, "/pools", Params{"poolid": id}, nil)
}

// PoolMembers lists the members of a pool: GET /pools?poolid= (07 §2.30).
// Each member has type (qemu, lxc, storage, …), id and, for guests, vmid.
func (c *Client) PoolMembers(ctx context.Context, id string) ([]map[string]string, error) {
	var raw []map[string]any
	if err := c.Get(ctx, "/pools", url.Values{"poolid": {id}}, &raw); err != nil {
		return nil, err
	}
	var out []map[string]string
	for _, p := range raw {
		if Str(p["poolid"]) != id {
			continue
		}
		members, _ := p["members"].([]any)
		for _, m := range members {
			if mm, ok := m.(map[string]any); ok {
				out = append(out, StrMap(mm))
			}
		}
	}
	return out, nil
}

// MoveToPool puts a VM into pool, taking it out of the pool it is in
// (PUT /pools with allow-move, 07 §2.30).
func (c *Client) MoveToPool(ctx context.Context, pool string, vmid int) error {
	return c.Put(ctx, "/pools", Params{"poolid": pool, "vms": strconv.Itoa(vmid), "allow-move": 1}, nil)
}

// DeletePool deletes an empty pool (DELETE /pools?poolid=, 07 §2.30).
func (c *Client) DeletePool(ctx context.Context, id string) error {
	return c.Delete(ctx, "/pools", url.Values{"poolid": {id}}, nil)
}

// ---------- Guest Agent ----------

// GuestPing pings the Guest Agent.
func (c *Client) GuestPing(ctx context.Context, vmid int) error {
	return c.Post(ctx, c.N("/qemu/%d/agent/ping", vmid), Params{}, nil)
}

// GuestExec starts a command; input goes to stdin via input-data.
func (c *Client) GuestExec(ctx context.Context, vmid int, cmd []string, input []byte) (int, error) {
	// PVE decodes input-data as UTF-8 and base64-encodes the characters
	// without encoding them back, so anything past ASCII reaches the guest
	// changed or fails the call (07 §2.1). Callers send ASCII only.
	for i, b := range input {
		if b >= 0x80 {
			return 0, fmt.Errorf("guest exec on VM %d: input-data byte %d is not ASCII", vmid, i)
		}
	}
	p := Params{"command": cmd}
	if input != nil {
		p["input-data"] = string(input)
	}
	var raw map[string]any
	if err := c.Post(ctx, c.N("/qemu/%d/agent/exec", vmid), p, &raw); err != nil {
		return 0, err
	}
	return int(Int(raw["pid"])), nil
}

// ExecStatus is GET agent/exec-status.
type ExecStatus struct {
	Exited   bool
	ExitCode int
	Stdout   string
	Stderr   string
	// Truncated is set by Exec when an output exceeded the limit.
	Truncated bool
}

// GuestExecStatus reads a command's status.
func (c *Client) GuestExecStatus(ctx context.Context, vmid, pid int) (ExecStatus, error) {
	var raw map[string]any
	if err := c.Get(ctx, c.N("/qemu/%d/agent/exec-status", vmid), url.Values{"pid": {strconv.Itoa(pid)}}, &raw); err != nil {
		return ExecStatus{}, err
	}
	return ExecStatus{Exited: Str(raw["exited"]) == "1", ExitCode: int(Int(raw["exitcode"])), Stdout: Str(raw["out-data"]), Stderr: Str(raw["err-data"])}, nil
}

// ---------- SDN ----------

// SDNObjects lists zones or vnets; with pending=true the pending view.
func (c *Client) SDNObjects(ctx context.Context, kind string, pending bool) ([]map[string]string, error) {
	q := url.Values{}
	if pending {
		q.Set("pending", "1")
	}
	var raw []map[string]any
	if err := c.Get(ctx, "/cluster/sdn/"+kind, q, &raw); err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(raw))
	for _, m := range raw {
		out = append(out, StrMap(m))
	}
	return out, nil
}

// Subnets lists subnets of a vnet.
func (c *Client) Subnets(ctx context.Context, vnet string) ([]map[string]string, error) {
	var raw []map[string]any
	if err := c.Get(ctx, "/cluster/sdn/vnets/"+vnet+"/subnets", url.Values{"pending": {"1"}}, &raw); err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(raw))
	for _, m := range raw {
		out = append(out, StrMap(m))
	}
	return out, nil
}

// SDNLock takes the SDN lock without allow-pending (04 §4.2 step 2).
func (c *Client) SDNLock(ctx context.Context) (string, error) {
	var tok string
	err := c.Post(ctx, "/cluster/sdn/lock", Params{}, &tok)
	return tok, err
}

// SDNUnlock releases the lock with the token.
func (c *Client) SDNUnlock(ctx context.Context, token string) error {
	return c.Delete(ctx, "/cluster/sdn/lock", url.Values{"lock-token": {token}}, nil)
}

// SDNRollback discards pending changes and releases the lock.
func (c *Client) SDNRollback(ctx context.Context, token string) error {
	return c.Post(ctx, "/cluster/sdn/rollback", Params{"lock-token": token, "release-lock": 1}, nil)
}

// SDNApply applies pending changes and releases the lock.
func (c *Client) SDNApply(ctx context.Context, token string) (string, error) {
	var upid string
	err := c.Put(ctx, "/cluster/sdn", Params{"lock-token": token, "release-lock": 1}, &upid)
	return upid, err
}

// SDNDryRun returns the interfaces diff of pending changes.
func (c *Client) SDNDryRun(ctx context.Context) (string, error) {
	var raw map[string]any
	if err := c.Get(ctx, "/cluster/sdn/dry-run", url.Values{"node": {c.node}}, &raw); err != nil {
		return "", err
	}
	return Str(raw["interfaces-diff"]), nil
}

// SDNCreate creates a zone, vnet or subnet with the lock token.
func (c *Client) SDNCreate(ctx context.Context, path string, p Params, token string) error {
	p["lock-token"] = token
	return c.Post(ctx, "/cluster/sdn/"+path, p, nil)
}

// SDNUpdate changes an SDN object with the lock token.
func (c *Client) SDNUpdate(ctx context.Context, path string, p Params, token string) error {
	p["lock-token"] = token
	return c.Put(ctx, "/cluster/sdn/"+path, p, nil)
}

// SDNDelete deletes an SDN object with the lock token.
func (c *Client) SDNDelete(ctx context.Context, path, token string) error {
	return c.Delete(ctx, "/cluster/sdn/"+path, url.Values{"lock-token": {token}}, nil)
}

// ---------- firewall ----------

// FirewallOptions reads options of a scope path ("/cluster/firewall",
// "/nodes/n/firewall", "/nodes/n/qemu/id/firewall"). Read directly: the
// library's VM option getter has a nil-pointer bug (07 §2.3).
func (c *Client) FirewallOptions(ctx context.Context, scope string) (map[string]string, error) {
	var raw map[string]any
	if err := c.Get(ctx, scope+"/options", nil, &raw); err != nil {
		return nil, err
	}
	return StrMap(raw), nil
}

// SetFirewallOptions writes options.
func (c *Client) SetFirewallOptions(ctx context.Context, scope string, p Params) error {
	return c.Put(ctx, scope+"/options", p, nil)
}

// FirewallRules lists rules in order.
func (c *Client) FirewallRules(ctx context.Context, scope string) ([]map[string]string, error) {
	var raw []map[string]any
	if err := c.Get(ctx, scope+"/rules", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(raw))
	for _, m := range raw {
		out = append(out, StrMap(m))
	}
	return out, nil
}

// AddFirewallRule creates a rule. PVE always puts a new rule at
// position 0 and ignores a pos parameter (07 §2.9); use MoveFirewallRule
// to place it elsewhere.
func (c *Client) AddFirewallRule(ctx context.Context, scope string, p Params) error {
	delete(p, "pos")
	return c.Post(ctx, scope+"/rules", p, nil)
}

// MoveFirewallRule moves the rule at pos with PVE's moveto: moving down
// lands the rule at moveto-1, moveto >= the rule count puts it last
// (07 §2.9).
func (c *Client) MoveFirewallRule(ctx context.Context, scope string, pos, moveto int) error {
	return c.Put(ctx, scope+"/rules/"+strconv.Itoa(pos), Params{"moveto": moveto}, nil)
}

// DeleteFirewallRule deletes the rule at pos.
func (c *Client) DeleteFirewallRule(ctx context.Context, scope string, pos int) error {
	return c.Delete(ctx, scope+"/rules/"+strconv.Itoa(pos), nil, nil)
}

// Aliases lists firewall aliases (name -> cidr) of a scope.
func (c *Client) Aliases(ctx context.Context, scope string) (map[string]string, error) {
	var raw []map[string]any
	if err := c.Get(ctx, scope+"/aliases", nil, &raw); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range raw {
		out[strings.ToLower(Str(m["name"]))] = Str(m["cidr"])
	}
	return out, nil
}

// CreateAlias adds an alias.
func (c *Client) CreateAlias(ctx context.Context, scope, name, cidr string) error {
	return c.Post(ctx, scope+"/aliases", Params{"name": name, "cidr": cidr}, nil)
}

// UpdateAlias changes an alias' address.
func (c *Client) UpdateAlias(ctx context.Context, scope, name, cidr string) error {
	return c.Put(ctx, scope+"/aliases/"+name, Params{"cidr": cidr}, nil)
}

// IPSets lists ipset names with members.
func (c *Client) IPSets(ctx context.Context, scope string) (map[string][]string, error) {
	var raw []map[string]any
	if err := c.Get(ctx, scope+"/ipset", nil, &raw); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, m := range raw {
		name := Str(m["name"])
		var members []map[string]any
		if err := c.Get(ctx, scope+"/ipset/"+name, nil, &members); err != nil {
			return nil, err
		}
		var cidrs []string
		for _, e := range members {
			cidrs = append(cidrs, Str(e["cidr"]))
		}
		out[name] = cidrs
	}
	return out, nil
}

// CreateIPSet creates an ipset.
func (c *Client) CreateIPSet(ctx context.Context, scope, name string) error {
	return c.Post(ctx, scope+"/ipset", Params{"name": name}, nil)
}

// AddIPSetMember adds a member.
func (c *Client) AddIPSetMember(ctx context.Context, scope, name, cidr string) error {
	return c.Post(ctx, scope+"/ipset/"+name, Params{"cidr": cidr}, nil)
}

// DeleteIPSetMember removes a member.
func (c *Client) DeleteIPSetMember(ctx context.Context, scope, name, cidr string) error {
	return c.Delete(ctx, scope+"/ipset/"+name+"/"+url.PathEscape(cidr), nil, nil)
}

// VMFirewallScope returns the firewall path of a VM.
func (c *Client) VMFirewallScope(vmid int) string { return c.N("/qemu/%d/firewall", vmid) }

// WaitGuest pings the Guest Agent until it answers or timeout elapses on
// the monotonic clock. It does not hold the mutation lock (01 §6.1).
func (c *Client) WaitGuest(ctx context.Context, clock reconcile.Clock, vmid int, timeout time.Duration) error {
	deadline := clock.Mono() + timeout
	for {
		err := c.GuestPing(ctx, vmid)
		if err == nil {
			return nil
		}
		if reconcile.ClassOf(err) == reconcile.ClassGlobal {
			return err
		}
		if clock.Mono() >= deadline {
			return reconcile.Transient("GuestAgentTimeout", "guest agent of VM %d did not answer within %s", vmid, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-clock.After(c.poll(500 * time.Millisecond)):
		}
	}
}

// Exec runs a guest command to completion with a hard timeout and output
// limit (invariant 12). The input is passed on stdin and never logged.
func (c *Client) Exec(ctx context.Context, clock reconcile.Clock, vmid int, cmd []string, input []byte, timeout time.Duration, limit int) (ExecStatus, error) {
	pid, err := c.GuestExec(ctx, vmid, cmd, input)
	if err != nil {
		return ExecStatus{}, err
	}
	deadline := clock.Mono() + timeout
	for {
		st, err := c.GuestExecStatus(ctx, vmid, pid)
		if err != nil {
			return ExecStatus{}, err
		}
		if st.Exited {
			if limit > 0 {
				if len(st.Stdout) > limit {
					st.Stdout, st.Truncated = st.Stdout[:limit], true
				}
				if len(st.Stderr) > limit {
					st.Stderr, st.Truncated = st.Stderr[:limit], true
				}
			}
			return st, nil
		}
		if clock.Mono() >= deadline {
			return ExecStatus{}, reconcile.Transient("GuestTimeout", "guest command %s timed out after %s", cmd[0], timeout)
		}
		select {
		case <-ctx.Done():
			return ExecStatus{}, ctx.Err()
		case <-clock.After(c.poll(200 * time.Millisecond)):
		}
	}
}

// DecodeJSON decodes guest stdout as JSON.
func DecodeJSON(s string, out any) error { return json.Unmarshal([]byte(s), out) }

// ---------- history (RRD) ----------

// RRDData reads GET /nodes/{node}/qemu/{vmid}/rrddata (07 §2.43): one map
// per time bucket, "time" plus whatever fields PVE has for it. Read-only;
// the caller whitelists the fields.
func (c *Client) RRDData(ctx context.Context, vmid int, timeframe, cf string) ([]map[string]any, error) {
	var raw []map[string]any
	q := url.Values{"timeframe": {timeframe}, "cf": {cf}}
	if err := c.Get(ctx, c.N("/qemu/%d/rrddata", vmid), q, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}
