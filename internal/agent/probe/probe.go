// Package probe implements `claudam-agent probe` (04 §10.3): read-only checks of
// the host before enrollment continues, with a JSON report. Required checks
// that fail stop the enrollment; warnings are shown only. Nothing here
// changes the host or PVE.
package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/setup"
	"claudam/internal/core"
)

// Result of one check.
const (
	Pass = "Pass"
	Fail = "Fail"
	Warn = "Warn"
	Info = "Info"
)

// Check is one line of the report.
type Check struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Required bool   `json:"required"`
	Result   string `json:"result"`
	Message  string `json:"message,omitempty"`
	Value    any    `json:"value,omitempty"`
}

// Disk is a disk as the report lists it (the data disk declaration is
// written from byId and sizeBytes).
type Disk struct {
	Name       string   `json:"name"`
	ByID       []string `json:"byId"`
	SizeBytes  int64    `json:"sizeBytes"`
	Model      string   `json:"model"`
	Serial     string   `json:"serial"`
	System     bool     `json:"system"`
	Partitions []string `json:"partitions"`
	FSTypes    []string `json:"fsTypes"`
	Health     any      `json:"health,omitempty"`
}

// PhysicalDisk is a disk behind a RAID controller (04 §4.7).
type PhysicalDisk struct {
	Device string `json:"device"`
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Health any    `json:"health,omitempty"`
}

// Report is the probe output.
type Report struct {
	Node        string  `json:"node"`
	GeneratedAt string  `json:"generatedAt"`
	Pass        bool    `json:"pass"`
	Checks      []Check `json:"checks"`
	Disks       []Disk  `json:"disks"`
	// PhysicalDisks are the disks behind a RAID controller, when the
	// block devices are its virtual disks.
	PhysicalDisks []PhysicalDisk `json:"physicalDisks,omitempty"`
}

// Env is what the probe reads from.
type Env struct {
	Paths  config.Paths
	Y      *config.AgentYAML
	PVE    *pve.Client
	Run    host.Runner
	HTTP   *http.Client // egress checks; nil skips them
	IsRoot func() bool
	Now    func() time.Time
	// TestedPVE is the tested version prefix (04 §10.3).
	TestedPVE string
}

type prober struct {
	env Env
	ctx context.Context
	r   *Report
}

func (p *prober) add(c Check) {
	p.r.Checks = append(p.r.Checks, c)
}

func (p *prober) req(id, cat string, ok bool, msg string, v any) {
	res := Pass
	if !ok {
		res = Fail
	}
	p.add(Check{ID: id, Category: cat, Required: true, Result: res, Message: msg, Value: v})
}

func (p *prober) warn(id, cat string, ok bool, msg string, v any) {
	res := Pass
	if !ok {
		res = Warn
	}
	p.add(Check{ID: id, Category: cat, Result: res, Message: msg, Value: v})
}

func (p *prober) info(id, cat string, v any) {
	p.add(Check{ID: id, Category: cat, Result: Info, Value: v})
}

func (p *prober) run(name string, args ...string) (string, error) {
	b, err := p.env.Run.Run(p.ctx, nil, name, args...)
	return string(b), err
}

func (p *prober) file(path string) (string, error) {
	b, err := os.ReadFile(p.env.Paths.Abs(path))
	return string(b), err
}

// Run performs every check.
func Run(ctx context.Context, env Env) *Report {
	if env.Now == nil {
		env.Now = time.Now
	}
	if env.IsRoot == nil {
		env.IsRoot = func() bool { return os.Geteuid() == 0 }
	}
	if env.TestedPVE == "" {
		env.TestedPVE = "9.3."
	}
	p := &prober{env: env, ctx: ctx, r: &Report{Node: env.Y.Node, GeneratedAt: env.Now().UTC().Format(time.RFC3339)}}
	p.identity()
	p.version()
	p.token()
	p.ssh()
	p.network()
	p.firewall()
	p.storage()
	p.disks()
	p.cpuMemory()
	p.services()
	p.existing()
	p.apt()
	p.ports()
	p.rootTFA()
	p.egress()
	p.r.Pass = true
	for _, c := range p.r.Checks {
		if c.Required && c.Result == Fail {
			p.r.Pass = false
		}
	}
	return p.r
}

// ---------- identity ----------

func (p *prober) identity() {
	p.req("identity.root", "identity", p.env.IsRoot(), "must run as root", nil)
	var nodes []map[string]any
	err := p.env.PVE.Get(p.ctx, "/nodes", nil, &nodes)
	names := []string{}
	for _, n := range nodes {
		names = append(names, pve.Str(n["node"]))
	}
	p.req("identity.node", "identity", err == nil && len(names) == 1 && names[0] == p.env.Y.Node,
		fmt.Sprintf("PVE must report exactly one node named %s", p.env.Y.Node), map[string]any{"nodes": names, "error": errStr(err)})
	_, cerr := os.Stat(p.env.Paths.Abs("/etc/pve/corosync.conf"))
	p.req("identity.singleNode", "identity", errors.Is(cerr, os.ErrNotExist), "the node must not be part of a cluster", nil)

	addrs, err := p.bridgeAddrs(p.env.Y.WANBridge)
	p.req("identity.publicAddress", "identity", err == nil && slices.Contains(addrs, p.env.Y.PublicAddress),
		fmt.Sprintf("%s must carry %s", p.env.Y.WANBridge, p.env.Y.PublicAddress), map[string]any{"addresses": addrs, "error": errStr(err)})
}

func (p *prober) bridgeAddrs(dev string) ([]string, error) {
	out, err := p.run("ip", "-j", "addr", "show", "dev", dev)
	if err != nil {
		return nil, err
	}
	var v []struct {
		AddrInfo []struct {
			Family    string `json:"family"`
			Local     string `json:"local"`
			PrefixLen int    `json:"prefixlen"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, err
	}
	var addrs []string
	for _, i := range v {
		for _, a := range i.AddrInfo {
			addrs = append(addrs, a.Local)
		}
	}
	return addrs, nil
}

// ---------- versions ----------

func (p *prober) version() {
	var v map[string]any
	err := p.env.PVE.Get(p.ctx, "/version", nil, &v)
	ver := pve.Str(v["version"])
	p.warn("version.pve", "version", err == nil && strings.HasPrefix(ver, p.env.TestedPVE),
		"tested range is "+p.env.TestedPVE+"x", map[string]any{"version": ver, "error": errStr(err)})
	out, err := p.run("pveversion", "-v")
	pk := host.ParsePackages(out)
	p.info("version.packages", "version", map[string]any{"packages": pk, "error": errStr(err)})
}

// ---------- token ----------

func (p *prober) token() {
	var perms map[string]map[string]any
	err := p.env.PVE.Get(p.ctx, "/access/permissions", nil, &perms)
	if err != nil {
		p.req("token.permissions", "token", false, "cannot read the token's permissions: "+err.Error(), nil)
		return
	}
	root := perms["/"]
	var missing []string
	for _, priv := range setup.Privileges {
		if _, ok := root[priv]; !ok {
			missing = append(missing, priv)
		}
	}
	optional := slices.DeleteFunc(slices.Clone(missing), func(s string) bool { return s != setup.AccessNetwork })
	missing = slices.DeleteFunc(missing, func(s string) bool { return s == setup.AccessNetwork })
	p.req("token.permissions", "token", len(missing) == 0, "the agent role must be complete on / (04 §3.2)",
		map[string]any{"missing": missing})
	if len(optional) > 0 {
		p.warn("token.accessNetwork", "token", false, setup.AccessNetwork+" is missing; download needs Sys.Audit+Sys.Modify on / instead", nil)
	}
}

// ---------- SSH ----------

func (p *prober) ssh() {
	out, err := p.run("sshd", "-T")
	eff := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			switch k {
			case "port", "permitrootlogin", "passwordauthentication", "kbdinteractiveauthentication", "maxauthtries",
				"pubkeyauthentication", "authorizedkeysfile", "listenaddress", "usepam":
				eff[k] = v
			}
		}
	}
	p.info("ssh.effective", "ssh", map[string]any{"values": eff, "error": errStr(err)})

	main, err := p.file("/etc/ssh/sshd_config")
	first := ""
	for _, line := range strings.Split(main, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		first = l
		break
	}
	f := strings.Fields(first)
	ok := err == nil && len(f) == 2 && strings.EqualFold(f[0], "Include") && f[1] == "/etc/ssh/sshd_config.d/*.conf"
	p.req("ssh.includeFirst", "ssh", ok, "sshd_config must include /etc/ssh/sshd_config.d/*.conf before any other directive", first)

	ents, _ := os.ReadDir(p.env.Paths.Abs("/etc/ssh/sshd_config.d"))
	var before []string
	ours := filepath.Base(p.env.Paths.SSHDropIn())
	for _, e := range ents {
		n := e.Name()
		if strings.HasSuffix(n, ".conf") && n < ours {
			before = append(before, n)
		}
	}
	p.req("ssh.noEarlierDropins", "ssh", len(before) == 0, "no drop-in may sort before "+ours, before)

	target, err := os.Readlink(p.env.Paths.Abs("/root/.ssh/authorized_keys"))
	p.req("ssh.authorizedKeysLink", "ssh", err == nil && target == "/etc/pve/priv/authorized_keys",
		"/root/.ssh/authorized_keys must link to /etc/pve/priv/authorized_keys", target)
}

// ---------- network ----------

func (p *prober) network() {
	out, err := p.run("ip", "-j", "route", "show", "default")
	var routes []struct {
		Dst     string `json:"dst"`
		Gateway string `json:"gateway"`
		Dev     string `json:"dev"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &routes)
	}
	ok := err == nil && len(routes) == 1 && routes[0].Dev == p.env.Y.WANBridge
	p.req("network.defaultRoute", "network", ok, "exactly one default route, via "+p.env.Y.WANBridge,
		map[string]any{"routes": routes, "error": errStr(err)})

	_, nerr := os.Stat(p.env.Paths.Abs("/etc/network/interfaces.new"))
	p.req("network.noPendingChanges", "network", errors.Is(nerr, os.ErrNotExist), "/etc/network/interfaces.new must not exist", nil)

	pending := 0
	for _, kind := range []string{"zones", "vnets"} {
		objs, err := p.env.PVE.SDNObjects(p.ctx, kind, true)
		if err != nil {
			p.req("network.sdnClean", "network", false, "cannot read SDN: "+err.Error(), nil)
			return
		}
		for _, o := range objs {
			if o["state"] != "" {
				pending++
			}
		}
	}
	p.req("network.sdnClean", "network", pending == 0, "SDN must have no pending changes", pending)

	st, err := p.run("dpkg-query", "-W", "-f=${Status}", "ifupdown2")
	p.req("network.ifupdown2", "network", err == nil && strings.TrimSpace(st) == "install ok installed", "ifupdown2 must be installed", strings.TrimSpace(st))
}

// ---------- firewall ----------

func (p *prober) firewall() {
	cl, err := p.env.PVE.FirewallOptions(p.ctx, "/cluster/firewall")
	p.info("firewall.cluster", "firewall", map[string]any{"options": cl, "error": errStr(err)})
	node, err := p.env.PVE.FirewallOptions(p.ctx, p.env.PVE.N("/firewall"))
	nft := node["nftables"] == "1"
	p.req("firewall.backend", "firewall", err == nil && !nft, "the firewall backend must be iptables (nftables off)", map[string]any{"options": node, "error": errStr(err)})
	st, _ := p.run("systemctl", "is-active", "pve-firewall")
	p.warn("firewall.service", "firewall", strings.TrimSpace(st) == "active", "pve-firewall should be running", strings.TrimSpace(st))
	rules, err := p.env.PVE.FirewallRules(p.ctx, p.env.PVE.N("/firewall"))
	var aliases []map[string]any
	aerr := p.env.PVE.Get(p.ctx, "/cluster/firewall/aliases", nil, &aliases)
	p.info("firewall.existing", "firewall", map[string]any{"hostRules": rules, "aliases": aliases, "error": errStr(errors.Join(err, aerr))})
}

// ---------- storage ----------

func (p *prober) storage() {
	var list []map[string]any
	err := p.env.PVE.Get(p.ctx, "/storage", nil, &list)
	ids := []string{}
	for _, s := range list {
		ids = append(ids, pve.Str(s["storage"]))
	}
	p.info("storage.list", "storage", map[string]any{"storages": ids, "error": errStr(err)})
	conf, found, err := p.env.PVE.StorageConfig(p.ctx, "local")
	st, serr := p.env.PVE.StorageStatus(p.ctx, "local")
	p.req("storage.local", "storage", err == nil && serr == nil && found && conf["type"] == "dir",
		"storage local must exist and be a directory", map[string]any{"config": conf, "status": st, "error": errStr(errors.Join(err, serr))})
}

// ---------- disks ----------

func (p *prober) disks() {
	list, err := host.ListDisks(p.ctx, p.env.Run, p.env.Paths)
	if err != nil {
		p.req("disks.list", "disks", false, "cannot list block devices: "+err.Error(), nil)
		return
	}
	direct, physical, unreadable := host.ReadHealth(p.ctx, p.env.Run, list)
	systemFound := false
	for _, d := range list {
		disk := Disk{Name: d.Name, ByID: d.ByID, SizeBytes: d.SizeBytes, Model: d.Model, Serial: d.Serial, System: d.System,
			Partitions: d.Partitions, FSTypes: d.FSTypes}
		if h, ok := direct[d.Name]; ok {
			disk.Health = h.Raw
		}
		systemFound = systemFound || d.System
		if len(d.ByID) == 0 {
			p.warn("disks.byId."+d.Name, "disks", false, "no stable /dev/disk/by-id name", nil)
		}
		p.r.Disks = append(p.r.Disks, disk)
	}
	p.req("disks.system", "disks", systemFound, "the system disk must be identifiable", nil)
	for _, pd := range physical {
		p.r.PhysicalDisks = append(p.r.PhysicalDisks, PhysicalDisk{Device: pd.Device, Model: pd.Model, Serial: pd.Serial, Health: pd.Raw})
	}
	p.warn("disks.health", "disks", len(unreadable) == 0, "health data should be readable for every disk (behind the RAID controller too)",
		map[string]any{"unreadable": unreadable, "physicalDisks": len(physical)})
}

// ---------- CPU, memory ----------

func (p *prober) cpuMemory() {
	ci, err := p.file("/proc/cpuinfo")
	threads := strings.Count(ci, "\nprocessor\t") + boolInt(strings.HasPrefix(ci, "processor\t"))
	p.req("cpu.threads", "cpu", err == nil && threads > 0, "CPU threads must be readable", threads)
	smt, err := p.file("/sys/devices/system/cpu/smt/control")
	smt = strings.TrimSpace(smt)
	writable := false
	if err == nil {
		if f, werr := os.OpenFile(p.env.Paths.Abs("/sys/devices/system/cpu/smt/control"), os.O_WRONLY, 0); werr == nil {
			// Opened for writing to test access; nothing is written.
			_ = f.Close()
			writable = smt == "on" || smt == "off"
		}
	}
	p.req("cpu.smtControl", "cpu", err == nil && smt != "", "the SMT control must be readable", map[string]any{"value": smt, "writable": writable})
	mi, err := p.file("/proc/meminfo")
	var kb int64
	for _, line := range strings.Split(mi, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
			kb, _ = strconv.ParseInt(f[1], 10, 64)
		}
	}
	p.req("memory.total", "memory", err == nil && kb > 0, "physical memory must be readable", map[string]any{"MiB": kb / 1024})
	_, kerr := os.Stat(p.env.Paths.Abs("/dev/kvm"))
	p.req("cpu.kvm", "cpu", kerr == nil, "/dev/kvm must exist", nil)
}

// ---------- services ----------

func (p *prober) services() {
	for _, svc := range []string{"rpcbind", "ksmtuned"} {
		st, _ := p.run("systemctl", "is-active", svc)
		p.info("services."+svc, "services", strings.TrimSpace(st))
	}
	ts, err := p.run("timedatectl", "show", "-p", "NTPSynchronized", "--value")
	p.warn("services.timeSync", "services", err == nil && strings.TrimSpace(ts) == "yes", "time should be synchronized", strings.TrimSpace(ts))
}

// ---------- existing objects ----------

func (p *prober) existing() {
	vms, err := p.env.PVE.ListVMs(p.ctx)
	var inRange []int
	for _, vm := range vms {
		if role, _ := core.ClassifyVMID(p.env.Y.HostNumber, vm.VMID); role != core.VMIDOutside {
			inRange = append(inRange, vm.VMID)
		}
	}
	p.warn("existing.vms", "existing", err == nil && len(inRange) == 0, "VMs already inside the platform VMID ranges", inRange)
	pools, perr := p.env.PVE.Pools(p.ctx)
	var clash []string
	// Names of either naming family (08 rule 3.5).
	fams := core.Claudam.Families()
	for _, f := range fams {
		for _, n := range f.Pools() {
			if pools[n] {
				clash = append(clash, "pool "+n)
			}
		}
	}
	zones, zerr := p.env.PVE.SDNObjects(p.ctx, "zones", false)
	for _, z := range zones {
		for _, f := range fams {
			if z["zone"] == f.Zone() {
				clash = append(clash, "zone "+f.Zone())
			}
		}
	}
	vnets, verr := p.env.PVE.SDNObjects(p.ctx, "vnets", false)
	for _, v := range vnets {
		if n := v["vnet"]; n == core.VNetGwout || n == core.VNetPlat || n == core.LegacyVNetPlat || strings.HasPrefix(n, "tn") {
			clash = append(clash, "vnet "+n)
		}
	}
	p.warn("existing.names", "existing", errors.Join(perr, zerr, verr) == nil && len(clash) == 0, "pools, zones or VNets with platform names exist", clash)
}

// ---------- apt ----------

func (p *prober) apt() {
	repos, err := p.env.PVE.AptRepositories(p.ctx)
	enterprise, noSub := false, false
	for _, r := range repos {
		if slices.Contains(r.Components, "pve-enterprise") && r.Enabled {
			enterprise = true
		}
		if slices.Contains(r.Components, "pve-no-subscription") && r.Enabled {
			noSub = true
		}
	}
	p.warn("apt.enterpriseDisabled", "apt", err == nil && !enterprise, "the enterprise repository is enabled", nil)
	p.warn("apt.noSubscription", "apt", err == nil && noSub, "the no-subscription repository is missing", nil)
}

// ---------- ports ----------

func (p *prober) ports() {
	out, err := p.run("ss", "-Hltnu")
	var public []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		local := f[4]
		h, port, err := net.SplitHostPort(local)
		if err != nil {
			continue
		}
		h = strings.Trim(h, "[]")
		if h == p.env.Y.PublicAddress || h == "0.0.0.0" || h == "*" || h == "::" {
			public = append(public, f[0]+"/"+port)
		}
	}
	slices.Sort(public)
	p.info("ports.public", "ports", map[string]any{"listening": slices.Compact(public), "error": errStr(err)})
}

// ---------- root second factor ----------

func (p *prober) rootTFA() {
	// Same reading as RootLoginProtected (04 §4.7, 07 §2.18); a warning only.
	b, err := p.file(host.TFAConfigPath)
	details := map[string]any{"fileExists": err == nil}
	has := false
	if err == nil {
		var perr error
		if has, perr = host.RootSecondFactor([]byte(b)); perr != nil {
			details["error"] = perr.Error()
		}
	}
	p.warn("root.secondFactor", "root", has, "root@pam has no second factor configured", details)
}

// ---------- egress ----------

// EgressTargets are the download sites the templates use.
var EgressTargets = []string{
	"https://dl-cdn.alpinelinux.org/",
	"https://cloud-images.ubuntu.com/",
	"https://github.com/SagerNet/sing-box/releases",
}

func (p *prober) egress() {
	if p.env.HTTP == nil {
		return
	}
	for _, t := range EgressTargets {
		u, _ := url.Parse(t)
		ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodHead, t, nil)
		resp, err := p.env.HTTP.Do(req)
		cancel()
		status := 0
		if err == nil {
			status = resp.StatusCode
			_ = resp.Body.Close()
		}
		p.warn("egress."+u.Host, "egress", err == nil && status < 500, "the host should reach "+u.Host, map[string]any{"status": status, "error": errStr(err)})
	}
}

// ---------- helpers ----------

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
