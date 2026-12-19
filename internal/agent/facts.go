package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// DiskFact describes one physical disk.
type DiskFact struct {
	ByID        string `json:"byId"`
	SizeBytes   int64  `json:"sizeBytes"`
	Model       string `json:"model"`
	WearPercent *int   `json:"wearPercent"`
	Health      string `json:"health"`
}

// PhysicalDiskFact describes one disk behind a RAID controller, read via
// its pass-through address (04 §4.7).
type PhysicalDiskFact struct {
	Device      string `json:"device"`
	Model       string `json:"model"`
	Serial      string `json:"serial"`
	WearPercent *int   `json:"wearPercent"`
	Health      string `json:"health"`
}

// HostFacts are the facts only the host executor can read.
type HostFacts struct {
	Packages         map[string]string
	Disks            []DiskFact
	PhysicalDisks    []PhysicalDiskFact
	RootSecondFactor bool
	TimeSynchronized bool
	FirewallBackend  string
	SMT              bool
	// PendingNetworkChanges: /etc/network/interfaces.new exists.
	PendingNetworkChanges bool
}

// FactsHost is implemented by host executors that can report facts.
type FactsHost interface {
	Facts(ctx context.Context) (HostFacts, error)
}

// CollectFacts reads facts from PVE and the host and stores them (03 §2.1).
func (a *Agent) CollectFacts(ctx context.Context) (map[string]any, error) {
	ns, err := a.PVE.NodeStatus(ctx)
	if err != nil {
		return nil, err
	}
	ver, err := a.PVE.Version(ctx)
	if err != nil {
		return nil, err
	}
	threads, err := a.Threads(ns.Threads)
	if err != nil {
		return nil, err
	}
	var hf HostFacts
	if fh, ok := a.Host.(FactsHost); ok {
		if hf, err = fh.Facts(ctx); err != nil {
			return nil, err
		}
	}
	if hf.Packages == nil {
		hf.Packages = map[string]string{}
	}
	if hf.Disks == nil {
		hf.Disks = []DiskFact{}
	}
	if hf.PhysicalDisks == nil {
		hf.PhysicalDisks = []PhysicalDiskFact{}
	}
	storage := []map[string]any{}
	for _, id := range a.factStorages(ctx) {
		cfg, ok, err := a.PVE.StorageConfig(ctx, id)
		if err != nil || !ok {
			continue
		}
		st, err := a.PVE.StorageStatus(ctx, id)
		if err != nil {
			storage = append(storage, map[string]any{"name": id, "type": cfg["type"], "totalBytes": 0, "usedBytes": 0, "content": cfg["content"], "active": false})
			continue
		}
		storage = append(storage, map[string]any{"name": id, "type": cfg["type"], "totalBytes": st.Total, "usedBytes": st.Used, "content": cfg["content"], "active": st.Active})
	}
	br, err := a.PVE.Bridges(ctx)
	if err != nil {
		return nil, err
	}
	wan := br[a.opt.Identity.WANBridge]
	fw, err := a.PVE.FirewallOptions(ctx, "/cluster/firewall")
	if err != nil {
		return nil, err
	}
	if hf.FirewallBackend == "" {
		nodeFW, err := a.PVE.FirewallOptions(ctx, a.PVE.N("/firewall"))
		if err != nil {
			return nil, err
		}
		hf.FirewallBackend = "iptables"
		if nodeFW["nftables"] == "1" {
			hf.FirewallBackend = "nftables"
		}
	}
	facts := map[string]any{
		"collectedAt": a.clock.Now().UTC().Format(time.RFC3339),
		"pve":         map[string]any{"version": ver, "kernel": ns.Kernel, "packages": hf.Packages},
		"cpu": map[string]any{"model": ns.CPUModel, "sockets": ns.Sockets, "cores": ns.Cores, "threads": threads,
			"smt": hf.SMT || threads > ns.Cores},
		"memory":           map[string]any{"totalMiB": ns.MemoryBytes >> 20},
		"storage":          storage,
		"disks":            hf.Disks,
		"physicalDisks":    hf.PhysicalDisks,
		"network":          map[string]any{"wanBridge": a.opt.Identity.WANBridge, "address": wan.CIDR, "gateway": wan.Gateway, "pendingChanges": hf.PendingNetworkChanges},
		"firewall":         map[string]any{"enabled": fw["enable"] == "1", "backend": hf.FirewallBackend},
		"rootSecondFactor": hf.RootSecondFactor,
		"time":             map[string]any{"synchronized": hf.TimeSynchronized},
	}
	b, err := json.Marshal(facts)
	if err != nil {
		return nil, err
	}
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.PutFacts(b) })
	return facts, err
}

// Facts implements GET /v1/facts: the stored facts, collected now if none
// were collected in the last minute.
func (a *Agent) Facts(ctx context.Context) (any, error) {
	var (
		at   string
		body []byte
	)
	_ = a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		at, body, e = tx.GetFacts()
		return e
	})
	if len(body) > 0 {
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil && a.clock.Now().Sub(t) < time.Minute {
			return json.RawMessage(body), nil
		}
	}
	if a.PVE == nil {
		if len(body) > 0 {
			return json.RawMessage(body), nil
		}
		return map[string]any{}, nil
	}
	return a.CollectFacts(ctx)
}

// InventoryVM is one platform VM on PVE.
type InventoryVM struct {
	VMID   int    `json:"vmid"`
	Name   string `json:"name"`
	Node   string `json:"node"`
	Status string `json:"status"`
	Lock   string `json:"lock"`
	Marker string `json:"marker"`
	Owner  string `json:"owner"`
	Orphan bool   `json:"orphan"`
}

// InventoryVNet is one platform VNet on PVE.
type InventoryVNet struct {
	Name   string `json:"name"`
	Alias  string `json:"alias"`
	Owner  string `json:"owner"`
	Orphan bool   `json:"orphan"`
}

// Inventory implements GET /v1/inventory: objects in the platform VMID
// ranges or naming rules, with their owner as recorded locally.
func (a *Agent) Inventory(ctx context.Context) (any, error) {
	host := a.opt.Identity.HostNumber
	vms, err := a.PVE.ListVMs(ctx)
	if err != nil {
		return nil, err
	}
	owners, orphans, err := a.localOwners(ctx)
	if err != nil {
		return nil, err
	}
	outVMs := []InventoryVM{}
	for _, v := range vms {
		role, _ := core.ClassifyVMID(host, v.VMID)
		_, platformName := core.VMNameFamily(v.Name)
		if role == core.VMIDOutside && !platformName {
			continue
		}
		cfg, _, err := a.PVE.VMConfig(ctx, v.VMID)
		if err != nil {
			return nil, err
		}
		key := "vm:" + strconv.Itoa(v.VMID)
		outVMs = append(outVMs, InventoryVM{VMID: v.VMID, Name: v.Name, Node: a.PVE.Node(), Status: v.Status, Lock: v.Lock,
			Marker: cfg["description"], Owner: owners[key], Orphan: orphans[key]})
	}
	outVNets := []InventoryVNet{}
	vnets, err := a.PVE.SDNObjects(ctx, "vnets", false)
	if err != nil {
		return nil, err
	}
	for _, v := range vnets {
		name := v["vnet"]
		if !core.PlatformVNetName(name) {
			if _, ok := core.ParseMarker(v["alias"]); !ok {
				continue
			}
		}
		key := "vnet:" + name
		outVNets = append(outVNets, InventoryVNet{Name: name, Alias: v["alias"], Owner: owners[key], Orphan: orphans[key]})
	}
	return map[string]any{"vms": outVMs, "vnets": outVNets}, nil
}

// localOwners maps object keys ("vm:<id>", "vnet:<name>") to the owning
// resource ("Tenant/<id>") from committed intents, plus recorded orphans.
func (a *Agent) localOwners(ctx context.Context) (map[string]string, map[string]bool, error) {
	owners := map[string]string{}
	orphans := map[string]bool{}
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		rows, err := tx.Query(`SELECT object_type, object_id, owner_kind, owner_name FROM intents WHERE state = ? ORDER BY id`, sqlite.IntentCommitted)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ot, oid, ok, on string
			if err := rows.Scan(&ot, &oid, &ok, &on); err != nil {
				return err
			}
			if ot != "" && oid != "" {
				owners[ot+":"+oid] = ok + "/" + on
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		l, err := tx.ListOrphans()
		for _, o := range l {
			orphans[o.ObjectType+":"+o.ObjectID] = true
		}
		return err
	})
	return owners, orphans, err
}

// LocalOwners maps object keys ("vm:<id>", "vnet:<name>") to the owning
// resource ("Tenant/<id>") from committed intents.
func (a *Agent) LocalOwners(ctx context.Context) (map[string]string, error) {
	owners, _, err := a.localOwners(ctx)
	return owners, err
}

// factStorages lists the storages facts report: local, local-lvm and the
// data disks the current HostConfig declares (03 §2.1).
func (a *Agent) factStorages(ctx context.Context) []string {
	ids := []string{"local", "local-lvm"}
	r, err := a.DB.GetResource(ctx, resources.KindHostConfig, a.opt.Identity.Node)
	if err != nil {
		return ids
	}
	var spec resources.HostConfigSpec
	if json.Unmarshal(r.SpecBytes, &spec) != nil {
		return ids
	}
	for _, d := range spec.Storage.DataDisks {
		ids = append(ids, d.Name)
	}
	return ids
}

// HostSpec reads this node's accepted HostConfig spec.
func (a *Agent) HostSpec(ctx context.Context) (*resources.HostConfigSpec, error) {
	r, err := a.DB.GetResource(ctx, resources.KindHostConfig, a.opt.Identity.Node)
	if err != nil {
		return nil, fmt.Errorf("host config: %w", err)
	}
	var s resources.HostConfigSpec
	if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Names is this host's naming family (08 rule 3.5), read off the accepted
// HostConfig. There is no default: before a HostConfig is accepted nothing
// is named, and a guess could write the wrong family on a host not yet
// migrated.
func (a *Agent) Names(ctx context.Context) (core.Names, error) {
	s, err := a.HostSpec(ctx)
	if err != nil {
		return core.Names{}, err
	}
	return s.Names(), nil
}

// hostPolicies is the accepted HostConfig's spec.policies for the engine
// (retry budget, backoff ceiling, flap limit); zero before one is accepted.
func (a *Agent) hostPolicies(ctx context.Context) resources.PoliciesSpec {
	r, err := a.DB.GetResource(ctx, resources.KindHostConfig, a.opt.Identity.Node)
	if err != nil {
		return resources.PoliciesSpec{}
	}
	var spec resources.HostConfigSpec
	if json.Unmarshal(r.SpecBytes, &spec) != nil {
		return resources.PoliciesSpec{}
	}
	return spec.Policies
}

// ThreadsHost is implemented by host executors that count online CPUs.
type ThreadsHost interface {
	OnlineThreads() (int, error)
}

// Threads returns the logical CPUs online on the host. pveThreads (PVE's
// cpuinfo.cpus, cached per PVE process and stale after SMT changes,
// 07 §2.7) is used only when the host executor cannot count them.
func (a *Agent) Threads(pveThreads int) (int, error) {
	th, ok := a.Host.(ThreadsHost)
	if !ok {
		return pveThreads, nil
	}
	n, err := th.OnlineThreads()
	if err != nil {
		return 0, fmt.Errorf("online CPUs: %w", err)
	}
	return n, nil
}
