package fakepve

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VM is a simulated QEMU VM.
type VM struct {
	VMID         int
	Name         string
	Status       string // running, stopped
	Template     bool
	Lock         string
	Pool         string
	Config       map[string]string
	GuestReadyAt time.Time
	BootCount    int
	// Uptime, when positive, is what status/current reports as uptime
	// while running; otherwise a running VM reports an hour (07 §2.13).
	Uptime int64
}

var cloneParams = map[string]bool{"newid": true, "name": true, "description": true, "pool": true, "snapname": true,
	"storage": true, "format": true, "full": true, "target": true, "bwlimit": true}

var deleteParams = map[string]bool{"purge": true, "destroy-unreferenced-disks": true, "skiplock": true}

// AddVM inserts a VM directly (test setup, e.g. "someone else's" VM).
func (s *Server) AddVM(vm VM) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm.Config == nil {
		vm.Config = map[string]string{}
	}
	if vm.Status == "" {
		vm.Status = "stopped"
	}
	if vm.Name != "" {
		vm.Config["name"] = vm.Name
	}
	v := vm
	s.vms[vm.VMID] = &v
	if vm.Pool != "" {
		if p := s.pools[vm.Pool]; p != nil {
			p.members[vm.VMID] = true
		}
	}
}

// GetVM returns a copy of a VM.
func (s *Server) GetVM(vmid int) (VM, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm := s.vms[vmid]
	if vm == nil {
		return VM{}, false
	}
	c := *vm
	c.Config = map[string]string{}
	for k, v := range vm.Config {
		c.Config[k] = v
	}
	return c, true
}

// VMIDs lists existing VMIDs.
func (s *Server) VMIDs() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedVMIDs()
}

// SetVMStatus forces a VM power state (simulates external changes).
func (s *Server) SetVMStatus(vmid int, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm := s.vms[vmid]; vm != nil {
		vm.Status = status
		if status == "running" {
			vm.GuestReadyAt = time.Now().Add(s.GuestReadyDelay)
		}
	}
}

// SetVMUptime sets the uptime status/current reports while the VM runs;
// 0 restores the default (an hour).
func (s *Server) SetVMUptime(vmid int, seconds int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm := s.vms[vmid]; vm != nil {
		vm.Uptime = seconds
	}
}

// SetVMConfig changes a VM config key directly (external drift).
func (s *Server) SetVMConfig(vmid int, key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm := s.vms[vmid]; vm != nil {
		if value == "" {
			delete(vm.Config, key)
		} else {
			vm.Config[key] = value
		}
	}
}

// RemoveVM deletes a VM directly (external removal).
func (s *Server) RemoveVM(vmid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.destroyVMLocked(vmid)
}

func (s *Server) routeQemu(q req, p []string) (any, error) {
	if len(p) == 0 {
		switch q.method {
		case http.MethodGet:
			return s.listVMs(), nil
		case http.MethodPost:
			return s.createVM(q)
		}
		return nil, errf(501, "not implemented")
	}
	vmid, err := strconv.Atoi(p[0])
	if err != nil {
		return nil, paramErr("vmid", "invalid format")
	}
	rest := p[1:]
	if len(rest) == 0 {
		switch q.method {
		case http.MethodDelete:
			return s.deleteVM(q, vmid)
		case http.MethodGet:
			return []any{map[string]any{"subdir": "config"}, map[string]any{"subdir": "status"}}, nil
		}
		return nil, errf(501, "not implemented")
	}
	switch rest[0] {
	case "config":
		switch q.method {
		case http.MethodGet:
			return s.getConfig(vmid)
		case http.MethodPut:
			return s.setConfig(q, vmid, false)
		case http.MethodPost:
			return s.setConfig(q, vmid, true)
		}
	case "status":
		if len(rest) > 1 && rest[1] == "current" {
			return s.statusCurrent(vmid)
		}
		if len(rest) > 1 && q.method == http.MethodPost {
			return s.power(q, vmid, rest[1])
		}
	case "clone":
		return s.cloneVM(q, vmid)
	case "resize":
		return s.resize(q, vmid)
	case "template":
		return s.convertTemplate(vmid)
	case "agent":
		return s.routeAgent(q, vmid, rest[1:])
	case "firewall":
		// PVE does not check that the VM is there: it reads and writes
		// <vmid>.fw either way (07 §2.13).
		return s.routeFirewall(q, "vm:"+strconv.Itoa(vmid), rest[1:])
	case "pending":
		return s.getConfig(vmid)
	case "rrddata":
		if q.method == http.MethodGet {
			return s.rrdData(q, vmid)
		}
	}
	return nil, errf(501, "not implemented: %s", q.path)
}

func (s *Server) listVMs() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []any{}
	for _, id := range s.sortedVMIDs() {
		vm := s.vms[id]
		m := map[string]any{"vmid": id, "name": vm.Name, "status": vm.Status, "template": b2i(vm.Template)}
		if c, err := strconv.Atoi(vm.Config["cores"]); err == nil {
			m["cpus"] = c
		}
		if mem, err := strconv.ParseInt(vm.Config["memory"], 10, 64); err == nil {
			m["maxmem"] = mem << 20
		}
		if vm.Lock != "" {
			m["lock"] = vm.Lock
		}
		out = append(out, m)
	}
	return out
}

func (s *Server) vm(vmid int) (*VM, error) {
	vm := s.vms[vmid]
	if vm == nil {
		return nil, errf(500, "Configuration file 'nodes/%s/qemu-server/%d.conf' does not exist", s.Node, vmid)
	}
	return vm, nil
}

func lockedErr(vm *VM) error {
	return errf(500, "VM is locked (%s)", vm.Lock)
}

func validVMID(id int) bool { return id >= 100 && id <= 999999999 }

var vmNameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

func (s *Server) createVM(q req) (any, error) {
	id, ok := q.int("vmid")
	if !ok || !validVMID(id) {
		return nil, paramErr("vmid", "value must be between 100 and 999999999")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.vms[id]; exists {
		return nil, errf(500, "unable to create VM %d: config file already exists", id)
	}
	if n := q.get("name"); n != "" && !vmNameRE.MatchString(n) {
		return nil, paramErr("name", "value does not look like a valid DNS name")
	}
	if err := checkPoolParam(q); err != nil {
		return nil, err
	}
	pool := q.get("pool")
	if pool != "" && s.pools[pool] == nil {
		return nil, errf(500, "no such pool '%s'", pool)
	}
	cfg := map[string]string{}
	for k := range q.params {
		if k == "vmid" || k == "pool" || k == "start" {
			continue
		}
		cfg[k] = s.netValue(k, q.get(k))
	}
	// Disk import: scsi0=<storage>:0,import-from=<storage>:import/<file>
	var importErr string
	var disks []diskSpec
	for k, v := range cfg {
		if d, ok := parseDiskArg(k, v); ok {
			if d.importFrom != "" {
				if !s.volumeExistsLocked(d.importFrom) {
					importErr = "import source '" + d.importFrom + "' does not exist"
				}
			}
			disks = append(disks, d)
		}
	}
	if importErr != "" {
		return nil, errf(500, "%s", importErr)
	}
	vm := &VM{VMID: id, Name: q.get("name"), Status: "stopped", Lock: "create", Pool: pool, Config: cfg}
	s.vms[id] = vm
	if pool != "" {
		s.pools[pool].members[id] = true
	}
	t := s.startTask("qmcreate", strconv.Itoa(id), func() string {
		v := s.vms[id]
		if v == nil {
			return "VM vanished"
		}
		for _, d := range disks {
			size := int64(1 << 30)
			if d.importFrom != "" {
				if src := s.volumeLocked(d.importFrom); src != nil {
					size = src.Size
				}
			}
			if d.storage == "" || d.importFromCDROM {
				continue
			}
			st := s.storages[d.storage]
			if st == nil {
				return "storage '" + d.storage + "' does not exist"
			}
			volid := fmt.Sprintf("%s:%d/vm-%d-disk-%d.qcow2", d.storage, id, id, d.index)
			st.volumes[volid] = &Volume{VolID: volid, VMID: id, Size: size, Format: "qcow2", Content: "images"}
			v.Config[d.key] = volid + ",size=" + humanSize(size) + d.rest
		}
		v.Lock = ""
		return "OK"
	})
	return t.UPID, nil
}

type diskSpec struct {
	key             string
	index           int
	storage         string
	importFrom      string
	importFromCDROM bool
	rest            string
}

var diskKeyRE = regexp.MustCompile(`^(scsi|virtio|sata|ide)(\d+)$`)

func parseDiskArg(k, v string) (diskSpec, bool) {
	m := diskKeyRE.FindStringSubmatch(k)
	if m == nil {
		return diskSpec{}, false
	}
	if strings.Contains(v, "media=cdrom") || strings.Contains(v, "cloudinit") {
		return diskSpec{}, false
	}
	idx, _ := strconv.Atoi(m[2])
	d := diskSpec{key: k, index: idx}
	parts := strings.Split(v, ",")
	first := parts[0]
	if i := strings.Index(first, ":"); i > 0 {
		d.storage = first[:i]
	}
	var rest []string
	for _, p := range parts[1:] {
		if strings.HasPrefix(p, "import-from=") {
			d.importFrom = strings.TrimPrefix(p, "import-from=")
			continue
		}
		rest = append(rest, p)
	}
	if len(rest) > 0 {
		d.rest = "," + strings.Join(rest, ",")
	}
	return d, true
}

func humanSize(b int64) string {
	if b%(1<<30) == 0 {
		return strconv.FormatInt(b>>30, 10) + "G"
	}
	return strconv.FormatInt(b>>20, 10) + "M"
}

func (s *Server) cloneVM(q req, src int) (any, error) {
	if q.method != http.MethodPost {
		return nil, errf(501, "not implemented")
	}
	for k := range q.params {
		if !cloneParams[k] {
			return nil, paramErr(k, "property is not defined in schema and the schema does not allow additional properties")
		}
	}
	newid, ok := q.int("newid")
	if !ok || !validVMID(newid) {
		return nil, paramErr("newid", "value must be between 100 and 999999999")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	srcVM, err := s.vm(src)
	if err != nil {
		return nil, err
	}
	if srcVM.Lock != "" {
		return nil, lockedErr(srcVM)
	}
	if _, exists := s.vms[newid]; exists {
		return nil, errf(500, "unable to create VM %d: config file already exists", newid)
	}
	full := q.bool("full")
	if !srcVM.Template && !full {
		return nil, errf(500, "Linked clone feature is not supported for running VMs / non-templates")
	}
	if n := q.get("name"); n != "" && !vmNameRE.MatchString(n) {
		return nil, paramErr("name", "value does not look like a valid DNS name")
	}
	if err := checkPoolParam(q); err != nil {
		return nil, err
	}
	pool := q.get("pool")
	if pool != "" && s.pools[pool] == nil {
		return nil, errf(500, "no such pool '%s'", pool)
	}
	storage := q.get("storage")
	if storage != "" && s.storages[storage] == nil {
		return nil, errf(500, "storage '%s' does not exist", storage)
	}
	cfg := map[string]string{}
	for k, v := range srcVM.Config {
		if k == "template" || k == "name" || k == "description" || k == "digest" {
			continue
		}
		cfg[k] = v
	}
	if n := q.get("name"); n != "" {
		cfg["name"] = n
	}
	if d := q.get("description"); d != "" {
		cfg["description"] = d
	}
	name := q.get("name")
	if name == "" {
		name = "Copy-of-VM-" + srcVM.Name
	}
	vm := &VM{VMID: newid, Name: name, Status: "stopped", Lock: "clone", Pool: pool, Config: cfg}
	s.vms[newid] = vm
	if pool != "" {
		s.pools[pool].members[newid] = true
	}
	// The clone task runs under the source VMID (qemu-server API2/Qemu.pm).
	t := s.startTask("qmclone", strconv.Itoa(src), func() string {
		v := s.vms[newid]
		if v == nil {
			return "clone target vanished"
		}
		for k, val := range v.Config {
			d, ok := parseDiskArg(k, val)
			if !ok {
				continue
			}
			st := storage
			if st == "" {
				st = d.storage
			}
			size := int64(1 << 30)
			if src := s.volumeLocked(strings.Split(val, ",")[0]); src != nil {
				size = src.Size
			}
			volid := fmt.Sprintf("%s:%d/vm-%d-disk-%d.qcow2", st, newid, newid, d.index)
			s.storages[st].volumes[volid] = &Volume{VolID: volid, VMID: newid, Size: size, Format: "qcow2", Content: "images"}
			v.Config[k] = volid + ",size=" + humanSize(size) + d.rest
		}
		v.Lock = ""
		return "OK"
	})
	return t.UPID, nil
}

func (s *Server) getConfig(vmid int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for k, v := range vm.Config {
		out[k] = v
	}
	if vm.Lock != "" {
		out["lock"] = vm.Lock
	}
	if vm.Template {
		out["template"] = 1
	}
	out["digest"] = configDigest(vm)
	return out, nil
}

// configDigest stands in for the SHA-1 of the config file. Caller holds
// s.mu.
func configDigest(vm *VM) string {
	h := sha1.New()
	for _, k := range sortedKeys(vm.Config) {
		fmt.Fprintf(h, "%s: %s\n", k, vm.Config[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

var netKeyRE = regexp.MustCompile(`^net\d+$`)

// netValue fills in a MAC address for a network device given without one
// ("virtio,bridge=x"), as qemu-server's parse_net does with the datacenter
// MAC prefix (07 §2.1). Caller holds s.mu.
func (s *Server) netValue(k, v string) string {
	if !netKeyRE.MatchString(k) {
		return v
	}
	first, rest, _ := strings.Cut(v, ",")
	if strings.Contains(first, "=") {
		return v
	}
	s.macSeq++
	mac := fmt.Sprintf("BC:24:11:%02X:%02X:%02X", 0xA0|(s.macSeq>>16)&0x0f, (s.macSeq>>8)&0xff, s.macSeq&0xff)
	if rest != "" {
		return first + "=" + mac + "," + rest
	}
	return first + "=" + mac
}

var hashRE = regexp.MustCompile(`^\$(1|5|6|2a|2y)\$`)

func (s *Server) setConfig(q req, vmid int, async bool) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	if vm.Lock != "" && !q.bool("skiplock") {
		return nil, lockedErr(vm)
	}
	if d := q.get("digest"); d != "" && d != configDigest(vm) {
		// qemu-server's update_vm_api (07 §2.30).
		return nil, errf(500, "checksum mismatch (file change by other user?)")
	}
	if vm.Status != "stopped" && vm.Status != "" {
		// A running VM's NIC moved to another bridge is hot-plugged; the
		// bridge must be in the kernel (07 §2.30). PVE keeps the change
		// pending then; the fake leaves the config as it was.
		for k := range q.params {
			n, ok := strings.CutPrefix(k, "net")
			if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
				continue
			}
			for _, part := range strings.Split(q.get(k), ",") {
				if b, isBridge := strings.CutPrefix(part, "bridge="); isBridge && !s.bridges[b] {
					return nil, paramErr(k, "hotplug problem - bridge '"+b+"' does not exist")
				}
			}
		}
	}
	if q.has("cipassword") {
		pw := q.get("cipassword")
		if !hashRE.MatchString(pw) {
			// PVE hashes plaintext itself; never store the plaintext.
			pw = "$5$fakesalt$hashed-by-pve"
		}
		q.params.Set("cipassword", pw)
	}
	for k := range q.params {
		switch k {
		case "delete":
			for _, d := range strings.Split(q.get("delete"), ",") {
				d = strings.TrimSpace(d)
				if d == "" {
					continue
				}
				if d == "ide2" {
					// detaching media does not delete an ISO volume
				}
				delete(vm.Config, d)
			}
		case "digest", "skiplock":
		case "sshkeys":
			// The API takes the keys URL-encoded (04 §5.2).
			if _, err := url.QueryUnescape(q.get(k)); err != nil || strings.ContainsAny(q.get(k), " \n") {
				return nil, paramErr("sshkeys", "invalid urlencoded string")
			}
			vm.Config[k] = q.get(k)
		default:
			vm.Config[k] = s.netValue(k, q.get(k))
		}
	}
	if n, ok := vm.Config["name"]; ok {
		vm.Name = n
	}
	if async {
		t := s.startTask("qmconfig", strconv.Itoa(vmid), nil)
		return t.UPID, nil
	}
	return nil, nil
}

func (s *Server) statusCurrent(vmid int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	m := map[string]any{"vmid": vmid, "name": vm.Name, "status": vm.Status, "qmpstatus": vm.Status, "uptime": 0}
	if vm.Status == "running" {
		m["uptime"] = int64(3600)
		if vm.Uptime > 0 {
			m["uptime"] = vm.Uptime
		}
	}
	if vm.Lock != "" {
		m["lock"] = vm.Lock
	}
	if vm.Template {
		m["template"] = 1
	}
	if vm.Config["agent"] != "" && !strings.HasPrefix(vm.Config["agent"], "0") {
		m["agent"] = 1
	}
	return m, nil
}

func (s *Server) power(q req, vmid int, cmd string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	if vm.Lock != "" && !q.bool("skiplock") {
		return nil, lockedErr(vm)
	}
	switch cmd {
	case "start":
		if vm.Template {
			return nil, errf(500, "you can't start a vm if it's a template")
		}
		t := s.startTask("qmstart", strconv.Itoa(vmid), func() string {
			v := s.vms[vmid]
			if v == nil {
				return "VM vanished"
			}
			// A NIC on a bridge that does not exist (e.g. an unapplied
			// VNet) makes start fail (07 §2.1).
			for k, val := range v.Config {
				if strings.HasPrefix(k, "net") {
					for _, part := range strings.Split(val, ",") {
						if strings.HasPrefix(part, "bridge=") && !s.bridges[strings.TrimPrefix(part, "bridge=")] {
							return "bridge '" + strings.TrimPrefix(part, "bridge=") + "' does not exist"
						}
					}
				}
			}
			v.Status = "running"
			v.BootCount++
			v.GuestReadyAt = time.Now().Add(s.GuestReadyDelay)
			return "OK"
		})
		return t.UPID, nil
	case "stop", "shutdown":
		for k := range q.params {
			if k != "timeout" && k != "forceStop" && k != "skiplock" && k != "keepActive" && k != "overrule-shutdown" {
				return nil, paramErr(k, "property is not defined in schema")
			}
		}
		typ := "qmstop"
		if cmd == "shutdown" {
			typ = "qmshutdown"
		}
		t := s.startTask(typ, strconv.Itoa(vmid), func() string {
			if v := s.vms[vmid]; v != nil {
				v.Status = "stopped"
			}
			return "OK"
		})
		return t.UPID, nil
	case "reboot":
		t := s.startTask("qmreboot", strconv.Itoa(vmid), func() string {
			if v := s.vms[vmid]; v != nil {
				v.GuestReadyAt = time.Now().Add(s.GuestReadyDelay)
				v.BootCount++
			}
			return "OK"
		})
		return t.UPID, nil
	}
	return nil, errf(501, "not implemented")
}

func (s *Server) resize(q req, vmid int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	if vm.Lock != "" {
		return nil, lockedErr(vm)
	}
	disk := q.get("disk")
	val, ok := vm.Config[disk]
	if !ok {
		return nil, errf(500, "disk '%s' does not exist", disk)
	}
	size := q.get("size")
	newBytes, perr := parseSize(strings.TrimPrefix(size, "+"))
	if perr != nil {
		return nil, paramErr("size", "invalid format")
	}
	volid := strings.Split(val, ",")[0]
	vol := s.volumeLocked(volid)
	cur := int64(0)
	if vol != nil {
		cur = vol.Size
	}
	if strings.HasPrefix(size, "+") {
		newBytes += cur
	}
	if newBytes < cur {
		return nil, errf(500, "shrinking disks is not supported")
	}
	t := s.startTask("resize", strconv.Itoa(vmid), func() string {
		v := s.vms[vmid]
		if v == nil {
			return "VM vanished"
		}
		if vol != nil {
			vol.Size = newBytes
		}
		d, _ := parseDiskArg(disk, v.Config[disk])
		v.Config[disk] = volid + ",size=" + humanSize(newBytes) + stripSize(d.rest)
		return "OK"
	})
	return t.UPID, nil
}

func stripSize(rest string) string {
	var keep []string
	for _, p := range strings.Split(strings.TrimPrefix(rest, ","), ",") {
		if p != "" && !strings.HasPrefix(p, "size=") {
			keep = append(keep, p)
		}
	}
	if len(keep) == 0 {
		return ""
	}
	return "," + strings.Join(keep, ",")
}

func parseSize(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	mult := int64(1)
	switch s[len(s)-1] {
	case 'K':
		mult = 1 << 10
	case 'M':
		mult = 1 << 20
	case 'G':
		mult = 1 << 30
	case 'T':
		mult = 1 << 40
	}
	if mult != 1 {
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n * mult, err
}

func (s *Server) convertTemplate(vmid int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	if vm.Lock != "" {
		return nil, lockedErr(vm)
	}
	if vm.Status == "running" {
		return nil, errf(500, "you can't convert a running VM to a template")
	}
	t := s.startTask("qmtemplate", strconv.Itoa(vmid), func() string {
		if v := s.vms[vmid]; v != nil {
			v.Template = true
			v.Config["template"] = "1"
		}
		return "OK"
	})
	return t.UPID, nil
}

func (s *Server) deleteVM(q req, vmid int) (any, error) {
	for k := range q.params {
		if !deleteParams[k] {
			return nil, paramErr(k, "property is not defined in schema and the schema does not allow additional properties")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, err := s.vm(vmid)
	if err != nil {
		return nil, err
	}
	if vm.Lock != "" && !q.bool("skiplock") {
		return nil, lockedErr(vm)
	}
	if vm.Status == "running" {
		return nil, errf(500, "VM %d is running - destroy failed", vmid)
	}
	vm.Lock = "destroyed"
	t := s.startTask("qmdestroy", strconv.Itoa(vmid), func() string {
		s.destroyVMLocked(vmid)
		return "OK"
	})
	return t.UPID, nil
}

// destroyVMLocked removes a VM and its volumes. The VM firewall file is kept:
// whether PVE removes /etc/pve/firewall/<vmid>.fw on destroy is still to be
// verified (04 §4.6 step 6), so the fake takes the conservative side.
func (s *Server) destroyVMLocked(vmid int) {
	vm := s.vms[vmid]
	if vm == nil {
		return
	}
	for _, st := range s.storages {
		for id, v := range st.volumes {
			if v.VMID == vmid && v.Content == "images" {
				delete(st.volumes, id)
			}
		}
	}
	for _, p := range s.pools {
		delete(p.members, vmid)
	}
	delete(s.vms, vmid)
}

// VMNamesByPrefix lists VMs whose names start with prefix.
func (s *Server) VMNamesByPrefix(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, vm := range s.vms {
		if strings.HasPrefix(vm.Name, prefix) {
			out = append(out, vm.Name)
		}
	}
	sort.Strings(out)
	return out
}
