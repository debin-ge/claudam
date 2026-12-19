package fakepve

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// SDN object maps: id -> properties.
type sdnConfig struct {
	zones   map[string]map[string]string
	vnets   map[string]map[string]string
	subnets map[string]map[string]string // id "zone-cidr" with "vnet" key
}

func newSDNConfig() sdnConfig {
	return sdnConfig{zones: map[string]map[string]string{}, vnets: map[string]map[string]string{}, subnets: map[string]map[string]string{}}
}

func (c sdnConfig) clone() sdnConfig {
	cp := func(m map[string]map[string]string) map[string]map[string]string {
		out := map[string]map[string]string{}
		for k, v := range m {
			in := map[string]string{}
			for a, b := range v {
				in[a] = b
			}
			out[k] = in
		}
		return out
	}
	return sdnConfig{zones: cp(c.zones), vnets: cp(c.vnets), subnets: cp(c.subnets)}
}

func eqObj(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func eqMaps(a, b map[string]map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !eqObj(v, w) {
			return false
		}
	}
	return true
}

type sdnState struct {
	running sdnConfig
	pending sdnConfig
	lock    string
	// interfacesNew simulates a host-level /etc/network/interfaces.new:
	// the node network reload renames it into place (07 §2.1).
	interfacesNew  bool
	uplinkReplaced bool
	reloadFails    bool
	// applied is /etc/network/interfaces.d/sdn as the last apply wrote it
	// (nil: render the running config). A PVE upgrade that changes how
	// the file is rendered shows in the next dry-run (07 §2.20).
	applied []string
}

func newSDN() *sdnState {
	return &sdnState{running: newSDNConfig(), pending: newSDNConfig()}
}

func (st *sdnState) hasPending() bool {
	return !eqMaps(st.running.zones, st.pending.zones) || !eqMaps(st.running.vnets, st.pending.vnets) ||
		!eqMaps(st.running.subnets, st.pending.subnets)
}

// SDNHasPending reports whether SDN has unapplied changes.
func (s *Server) SDNHasPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sdn.hasPending()
}

// SDNLocked reports whether the SDN lock is held.
func (s *Server) SDNLocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sdn.lock != ""
}

// SDNVNets lists applied VNets.
func (s *Server) SDNVNets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.sdn.running.vnets {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// AddForeignPendingVNet writes an unapplied VNet as if someone else had
// edited SDN in the web UI.
func (s *Server) AddForeignPendingVNet(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sdn.pending.vnets[name] = map[string]string{"zone": "other", "type": "vnet"}
}

// SetInterfacesNew simulates a pending host network change.
func (s *Server) SetInterfacesNew(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.InterfacesNew != "" {
		if v {
			_ = os.WriteFile(s.InterfacesNew, []byte("auto lo\niface lo inet loopback\n"), 0o644)
		} else {
			_ = os.Remove(s.InterfacesNew)
		}
		return
	}
	s.sdn.interfacesNew = v
}

// interfacesNewPending reports a pending host network change. Caller holds
// s.mu.
func (s *Server) interfacesNewPending() bool {
	if s.InterfacesNew != "" {
		_, err := os.Stat(s.InterfacesNew)
		return err == nil
	}
	return s.sdn.interfacesNew
}

// UplinkReplaced reports whether a reload put a pending interfaces.new
// into effect (the failure invariant 9 prevents).
func (s *Server) UplinkReplaced() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sdn.uplinkReplaced
}

// SetSDNReloadFails makes the node network reload task fail.
func (s *Server) SetSDNReloadFails(v bool) {
	s.mu.Lock()
	s.sdn.reloadFails = v
	s.mu.Unlock()
}

var vnetNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,7}$`)
var aliasRE = regexp.MustCompile(`^[\(\)\-_.\w\d\s:;=]{0,256}$`)

func (s *Server) checkLock(q req) error {
	tok := q.get("lock-token")
	if s.sdn.lock != "" && tok != s.sdn.lock {
		return errf(500, "sdn config is locked")
	}
	if s.sdn.lock == "" && tok != "" {
		return errf(500, "invalid lock token")
	}
	return nil
}

func (s *Server) routeSDN(q req, p []string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sdn
	if len(p) == 0 {
		switch q.method {
		case http.MethodPut:
			return s.sdnApply(q)
		case http.MethodGet:
			return []any{map[string]any{"id": "vnets"}, map[string]any{"id": "zones"}}, nil
		}
		return nil, errf(501, "not implemented")
	}
	switch p[0] {
	case "lock":
		switch q.method {
		case http.MethodPost:
			if st.lock != "" {
				return nil, errf(500, "sdn config is already locked")
			}
			if st.hasPending() && !q.bool("allow-pending") {
				return nil, errf(500, "there are pending changes, use allow-pending to lock anyway")
			}
			st.lock = uuidV7()
			s.writeLockFile()
			return st.lock, nil
		case http.MethodDelete:
			if q.bool("force") || q.get("lock-token") == st.lock {
				st.lock = ""
				s.writeLockFile()
				return nil, nil
			}
			return nil, errf(500, "invalid lock token")
		}
	case "rollback":
		if q.method != http.MethodPost {
			break
		}
		if err := s.checkLock(q); err != nil {
			return nil, err
		}
		st.pending = st.running.clone()
		if !q.has("release-lock") || q.bool("release-lock") {
			st.lock = ""
			s.writeLockFile()
		}
		return nil, nil
	case "dry-run":
		cur := st.applied
		if cur == nil {
			cur = s.renderSDNInterfaces(st.running)
		}
		diff := unifiedDiff(sdnInterfacesFile, "/proc/1/fd/13", cur, s.renderSDNInterfaces(st.pending))
		if s.InterfacesDiffHook != nil {
			diff = s.InterfacesDiffHook(diff)
		}
		return map[string]any{"frr-diff": "", "interfaces-diff": diff}, nil
	case "zones":
		return s.sdnObjects(q, p[1:], "zone", st.pending.zones, st.running.zones)
	case "vnets":
		if len(p) >= 3 && p[2] == "subnets" {
			return s.sdnSubnets(q, p[1], p[3:])
		}
		return s.sdnObjects(q, p[1:], "vnet", st.pending.vnets, st.running.vnets)
	}
	return nil, errf(501, "not implemented: %s", q.path)
}

func (s *Server) sdnObjects(q req, p []string, key string, pending, running map[string]map[string]string) (any, error) {
	if len(p) == 0 {
		switch q.method {
		case http.MethodGet:
			showPending := q.bool("pending")
			var ids []string
			seen := map[string]bool{}
			for id := range pending {
				ids, seen[id] = append(ids, id), true
			}
			for id := range running {
				if !seen[id] {
					ids = append(ids, id)
				}
			}
			sort.Strings(ids)
			out := []any{}
			for _, id := range ids {
				pv, inP := pending[id]
				rv, inR := running[id]
				if !showPending && !inR {
					continue
				}
				m := map[string]any{key: id}
				src := rv
				if showPending && inP {
					src = pv
				}
				for k, v := range src {
					m[k] = v
				}
				if showPending {
					switch {
					case inP && !inR:
						m["state"] = "new"
					case !inP && inR:
						m["state"] = "deleted"
					case !eqObj(pv, rv):
						m["state"] = "changed"
					}
				}
				out = append(out, m)
			}
			return out, nil
		case http.MethodPost:
			if err := s.checkLock(q); err != nil {
				return nil, err
			}
			id := q.get(key)
			if key == "vnet" && !vnetNameRE.MatchString(id) {
				return nil, paramErr("vnet", "invalid format - vnet ID must be 2-8 characters, start with a letter")
			}
			if key == "zone" && !vnetNameRE.MatchString(id) {
				return nil, paramErr("zone", "invalid format")
			}
			if _, ok := pending[id]; ok {
				return nil, errf(500, "%s ID '%s' already defined", key, id)
			}
			if a := q.get("alias"); a != "" && (!aliasRE.MatchString(a) || len(a) > 256) {
				return nil, paramErr("alias", "invalid format")
			}
			if key == "vnet" {
				if z := q.get("zone"); z == "" || s.sdn.pending.zones[z] == nil {
					return nil, errf(500, "zone '%s' does not exist", q.get("zone"))
				}
			}
			obj := map[string]string{}
			for k := range q.params {
				if k == key || k == "lock-token" {
					continue
				}
				obj[k] = q.get(k)
			}
			pending[id] = obj
			return nil, nil
		}
		return nil, errf(501, "not implemented")
	}
	id, _ := url.PathUnescape(p[0])
	switch q.method {
	case http.MethodGet:
		obj, ok := pending[id]
		if !ok {
			return nil, errf(500, "%s '%s' does not exist", key, id)
		}
		m := map[string]any{key: id}
		for k, v := range obj {
			m[k] = v
		}
		return m, nil
	case http.MethodDelete:
		if err := s.checkLock(q); err != nil {
			return nil, err
		}
		if _, ok := pending[id]; !ok {
			return nil, errf(500, "%s '%s' does not exist", key, id)
		}
		if key == "vnet" {
			for sid, sn := range s.sdn.pending.subnets {
				if sn["vnet"] == id {
					return nil, errf(500, "cannot delete vnet '%s', subnet %s exists", id, sid)
				}
			}
			// PVE does not check for NICs still attached (07 §2.1).
		}
		if key == "zone" {
			// Zones/Plugin.pm on_delete_hook (07 §2.28).
			var users []string
			for vid, vn := range s.sdn.pending.vnets {
				if vn["zone"] == id {
					users = append(users, vid)
				}
			}
			sort.Strings(users)
			if len(users) > 0 {
				return nil, errf(500, "zone %s is used by vnet %s", id, users[0])
			}
		}
		delete(pending, id)
		return nil, nil
	case http.MethodPut:
		if err := s.checkLock(q); err != nil {
			return nil, err
		}
		obj, ok := pending[id]
		if !ok {
			return nil, errf(500, "%s '%s' does not exist", key, id)
		}
		if z := q.get("zone"); key == "vnet" && q.has("zone") && z != obj["zone"] {
			// API2/Network/SDN/Vnets.pm update (07 §2.30): the new zone
			// must exist, and the VNet must have no subnet in the staged
			// configuration.
			if s.sdn.pending.zones[z] == nil {
				return nil, errf(500, "sdn zone '%s' does not exist", z)
			}
			for _, sn := range s.sdn.pending.subnets {
				if sn["vnet"] == id {
					return nil, paramErr("zone", "can't change zone if subnets exist")
				}
			}
		}
		for k := range q.params {
			if k == "lock-token" {
				continue
			}
			obj[k] = q.get(k)
		}
		return nil, nil
	}
	return nil, errf(501, "not implemented")
}

func (s *Server) sdnSubnets(q req, vnet string, p []string) (any, error) {
	st := s.sdn
	if _, ok := st.pending.vnets[vnet]; !ok {
		return nil, errf(500, "vnet '%s' does not exist", vnet)
	}
	if len(p) == 0 {
		switch q.method {
		case http.MethodGet:
			out := []any{}
			var ids []string
			for id, sn := range st.pending.subnets {
				if sn["vnet"] == vnet {
					ids = append(ids, id)
				}
			}
			sort.Strings(ids)
			for _, id := range ids {
				m := map[string]any{"subnet": id, "zone": strings.SplitN(id, "-", 2)[0]}
				for k, v := range st.pending.subnets[id] {
					m[k] = v
				}
				out = append(out, m)
			}
			return out, nil
		case http.MethodPost:
			if err := s.checkLock(q); err != nil {
				return nil, err
			}
			cidr := q.get("subnet")
			zone := st.pending.vnets[vnet]["zone"]
			id := zone + "-" + strings.ReplaceAll(cidr, "/", "-")
			if _, ok := st.pending.subnets[id]; ok {
				return nil, errf(500, "subnet '%s' already defined", id)
			}
			obj := map[string]string{"vnet": vnet, "cidr": cidr}
			for k := range q.params {
				if k == "subnet" || k == "lock-token" {
					continue
				}
				obj[k] = q.get(k)
			}
			st.pending.subnets[id] = obj
			return nil, nil
		}
	}
	if len(p) == 1 && q.method == http.MethodDelete {
		// The full id (<zone>-<net>-<mask>), as pve-network 1.6.16 wants
		// it (07 §2.30).
		if err := s.checkLock(q); err != nil {
			return nil, err
		}
		id, _ := url.PathUnescape(p[0])
		sn, ok := st.pending.subnets[id]
		if !ok || sn["vnet"] != vnet {
			return nil, errf(500, "sdn subnet object ID '%s' does not exist", id)
		}
		delete(st.pending.subnets, id)
		return nil, nil
	}
	return nil, errf(501, "not implemented")
}

// sdnApply: PUT /cluster/sdn. The returned task finishing does not mean the
// node has reloaded; a separate srvreload task does that (07 §2.1).
func (s *Server) sdnApply(q req) (any, error) {
	if err := s.checkLock(q); err != nil {
		return nil, err
	}
	st := s.sdn
	release := !q.has("release-lock") || q.bool("release-lock")
	// Commit and lock release run synchronously before the task is forked;
	// only the node reloads run in the task (07 §2.1, pve-network
	// API2/Network/SDN.pm).
	st.running = st.pending.clone()
	st.applied = s.renderSDNInterfaces(st.running)
	if release && q.get("lock-token") != "" {
		st.lock = ""
		s.writeLockFile()
	}
	t := s.startTask("reloadnetworkall", "", func() string {
		s.startTask("srvreload", "networking", func() string {
			if st.reloadFails {
				return "command 'ifreload -a' failed: exit code 1"
			}
			if s.interfacesNewPending() {
				// The reload renames interfaces.new into place first.
				st.interfacesNew = false
				if s.InterfacesNew != "" {
					_ = os.Remove(s.InterfacesNew)
				}
				st.uplinkReplaced = true
			}
			s.reloadLocked() // task callbacks run under s.mu
			return "OK"
		})
		return "OK"
	})
	return t.UPID, nil
}

// nodeNetwork lists the configured bridges, as PVE reads them from
// /etc/network/interfaces and interfaces.d (07 §2.31): a deleted VNet's
// bridge still in the kernel is not listed.
func (s *Server) nodeNetwork(q req) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []any
	ids := slices.Sorted(maps.Keys(s.configBridgesLocked()))
	for _, b := range ids {
		m := map[string]any{"iface": b, "type": "bridge", "active": 1}
		if b == "vmbr0" {
			m["address"], m["netmask"] = "203.0.113.121", "26"
			m["cidr"] = "203.0.113.121/26"
			m["gateway"] = "203.0.113.126"
			m["bridge_ports"], m["method"] = "enp3s0f0", "static"
		} else if _, ok := s.sdn.running.vnets[b]; ok {
			// As read on pve01 (07 §2.7): an applied VNet is listed
			// with type "vnet", active as a string, and no address at all;
			// its gateway is only visible through ip -j (BridgeAddrs).
			m = map[string]any{"iface": b, "type": "vnet", "active": "1", "comments": nil, "ipam": 0, "vlanaware": 0}
		}
		out = append(out, m)
	}
	return out
}

// BridgeAddrs lists the kernel addresses (address/prefix) of a bridge on
// the node, as fakehost's ip -j answers; ok is false when it does not
// exist. An applied VNet bridge carries its subnet gateway.
func (s *Server) BridgeAddrs(name string) (addrs []string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.bridges[name] {
		return nil, false
	}
	if name == "vmbr0" {
		return []string{"203.0.113.121/26"}, true
	}
	for _, sn := range s.sdn.running.subnets {
		if sn["vnet"] == name && sn["gateway"] != "" {
			addrs = append(addrs, sn["gateway"]+"/"+strings.Split(sn["cidr"], "/")[1])
		}
	}
	sort.Strings(addrs)
	return addrs, true
}

// Bridges lists bridges present on the node.
func (s *Server) Bridges() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for b := range s.bridges {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// uuidV7 renders a version 7 UUID like the SDN lock token (07 §2.1).
func uuidV7() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(time.Now().UnixMilli()))
	copy(b[0:6], ts[2:8])
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// writeLockFile mirrors the lock into <EtcPVE>/sdn/.lock when the fake is
// file-backed. Caller holds s.mu.
func (s *Server) writeLockFile() {
	if s.EtcPVE == "" {
		return
	}
	p := filepath.Join(s.EtcPVE, "sdn", ".lock")
	if s.sdn.lock == "" {
		_ = os.Remove(p)
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(s.sdn.lock), 0o640)
}

// SDNLockToken returns the current lock token ("" when unlocked).
func (s *Server) SDNLockToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sdn.lock
}

// SDNHeldTask reports whether a task of type typ is running (held).
func (s *Server) SDNHeldTask(typ string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.Type == typ && t.Running {
			return true
		}
	}
	return false
}

// RestoreUplink simulates the owner repairing the uplink.
func (s *Server) RestoreUplink() {
	s.mu.Lock()
	s.sdn.uplinkReplaced = false
	s.mu.Unlock()
}

// AddBridge makes a bridge exist on the node, configured and in the
// kernel (test setup; normally an applied VNet creates it).
func (s *Server) AddBridge(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bridges[name] = true
	s.static[name] = true
}

// AddPort puts a device that is not a VM NIC (a container's veth) on a
// kernel bridge.
func (s *Server) AddPort(bridge, port string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extraPorts[bridge] = append(s.extraPorts[bridge], port)
}

// RemovePort takes a device added by AddPort off its bridge.
func (s *Server) RemovePort(bridge, port string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extraPorts[bridge] = slices.DeleteFunc(s.extraPorts[bridge], func(p string) bool { return p == port })
}

// configBridgesLocked are the bridges of the node's network
// configuration: the static ones and the applied VNets.
func (s *Server) configBridgesLocked() map[string]bool {
	out := maps.Clone(s.static)
	for id := range s.sdn.running.vnets {
		out[id] = true
	}
	return out
}

// condoned are the port names ifupdown2 does not detach from a bridge;
// it keeps a removed bridge that still has one (bridge-ports-condone-regex,
// 07 §2.31).
var condoned = regexp.MustCompile(`^(tap|veth|fwpr)`)

// portsLocked lists the devices on a kernel bridge: the NICs of the VMs
// that run (fwpr<vmid>p<n> with the firewall, tap<vmid>i<n> without) and
// the extra ports.
func (s *Server) portsLocked(bridge string) []string {
	var out []string
	for id, vm := range s.vms {
		if vm.Status == "stopped" || vm.Status == "" {
			continue
		}
		for k, v := range vm.Config {
			n, ok := strings.CutPrefix(k, "net")
			if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
				continue
			}
			parts := strings.Split(v, ",")
			if !slices.Contains(parts, "bridge="+bridge) {
				continue
			}
			if slices.Contains(parts, "firewall=1") {
				out = append(out, fmt.Sprintf("fwpr%dp%s", id, n))
			} else {
				out = append(out, fmt.Sprintf("tap%di%s", id, n))
			}
		}
	}
	out = append(out, s.extraPorts[bridge]...)
	sort.Strings(out)
	return out
}

// reloadLocked is ifreload -a with ifreload_down_changed=0 as PVE patches
// it (07 §2.31): a bridge no longer configured goes, unless a condoned
// port is still on it; then it stays with a warning and goes at a later
// reload. The configured bridges are (re)created.
func (s *Server) reloadLocked() {
	cfg := s.configBridgesLocked()
	for b := range s.bridges {
		if cfg[b] {
			continue
		}
		if i := slices.IndexFunc(s.portsLocked(b), condoned.MatchString); i >= 0 {
			s.ifupWarns = append(s.ifupWarns, fmt.Sprintf("cant remove bridge %s, port %s is present", b, s.portsLocked(b)[i]))
			continue
		}
		delete(s.bridges, b)
	}
	for b := range cfg {
		s.bridges[b] = true
	}
}

// IfupWarnings returns the "cant remove bridge" warnings of the reloads.
func (s *Server) IfupWarnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ifupWarns)
}

// Link is one network device in the node's kernel (ip -j link show).
type Link struct {
	Name, Master string
}

// KernelLinks lists the kernel's bridges and the devices on them, as
// fakehost's ip -j link show answers.
func (s *Server) KernelLinks() []Link {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Link{{Name: "enp3s0f0", Master: "vmbr0"}}
	for _, b := range slices.Sorted(maps.Keys(s.bridges)) {
		out = append(out, Link{Name: b})
		for _, p := range s.portsLocked(b) {
			out = append(out, Link{Name: p, Master: b})
		}
	}
	return out
}

// BootNode simulates a node reboot: the kernel has the configured bridges
// only, every VM stops, and the VMs with onboot=1 start again unless a NIC
// is on a bridge that does not exist (07 §2.1).
func (s *Server) BootNode() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bridges = s.configBridgesLocked()
	for _, vm := range s.vms {
		vm.Status = "stopped"
	}
	for _, vm := range s.vms {
		if vm.Config["onboot"] != "1" || vm.Template {
			continue
		}
		ok := true
		for k, v := range vm.Config {
			if !strings.HasPrefix(k, "net") {
				continue
			}
			for _, part := range strings.Split(v, ",") {
				if b, isBridge := strings.CutPrefix(part, "bridge="); isBridge && !s.bridges[b] {
					ok = false
				}
			}
		}
		if ok {
			vm.Status = "running"
			vm.BootCount++
			vm.GuestReadyAt = time.Now().Add(s.GuestReadyDelay)
		}
	}
}

const sdnInterfacesFile = "/etc/network/interfaces.d/sdn"

// renderSDNInterfaces renders /etc/network/interfaces.d/sdn the way the R2
// recording shows it (07 §2.6): a version line, then per VNet in byte
// order (07 §2.12) a blank line and its stanza. Only a VNet without a
// subnet is recorded; for a subnet with a gateway the fake adds one
// address line, which is not calibrated. With SNATHooks set, a subnet
// with snat=1 also gets the two SNAT hook lines as the 2026-12-16
// readback shows them (07 §2.20).
//
// The stanzas come from c's VNets, but the lines a subnet brings (the
// gateway address, the SNAT and conntrack-zone hooks) always come from the
// applied (running) subnets, as in PVE: SimplePlugin's generate_sdn_config
// reads get_subnets($vnetid, 1), so a dry-run does not show a pending
// subnet's lines (07 §2.20).
func (s *Server) renderSDNInterfaces(c sdnConfig) []string {
	subnets := s.sdn.running.subnets
	out := []string{"#version:1"}
	ids := make([]string, 0, len(c.vnets))
	for id := range c.vnets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, "", "auto "+id, "iface "+id)
		var addrs []string
		for _, sn := range subnets {
			if sn["vnet"] == id && sn["gateway"] != "" {
				if _, mask, ok := strings.Cut(sn["cidr"], "/"); ok {
					addrs = append(addrs, "\taddress "+sn["gateway"]+"/"+mask)
				}
			}
		}
		sort.Strings(addrs)
		out = append(out, addrs...)
		out = append(out, s.snatHooks(subnets, id)...)
		out = append(out, "\tbridge_ports none", "\tbridge_stp off", "\tbridge_fd 0")
		if a := c.vnets[id]["alias"]; a != "" {
			// SimplePlugin writes the alias into the stanza (07 §2.30).
			out = append(out, "\talias "+a)
		}
	}
	return out
}

// unifiedDiff renders a GNU-style unified diff with 3 lines of context
// ("" when a and b are equal). Like GNU diff it sets the common head and
// tail aside first, then takes a longest common subsequence of the rest,
// deletions before insertions.
func unifiedDiff(oldName, newName string, a, b []string) string {
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	q := 0
	for q < len(a)-p && q < len(b)-p && a[len(a)-1-q] == b[len(b)-1-q] {
		q++
	}
	ma, mb := a[p:len(a)-q], b[p:len(b)-q]
	if len(ma) == 0 && len(mb) == 0 {
		return ""
	}
	lcs := make([][]int, len(ma)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(mb)+1)
	}
	for i := len(ma) - 1; i >= 0; i-- {
		for j := len(mb) - 1; j >= 0; j-- {
			if ma[i] == mb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type op struct {
		k byte
		s string
	}
	var ops []op
	for _, l := range a[:p] {
		ops = append(ops, op{' ', l})
	}
	for i, j := 0, 0; i < len(ma) || j < len(mb); {
		switch {
		case i < len(ma) && j < len(mb) && ma[i] == mb[j]:
			ops = append(ops, op{' ', ma[i]})
			i, j = i+1, j+1
		case i < len(ma) && (j == len(mb) || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, op{'-', ma[i]})
			i++
		default:
			ops = append(ops, op{'+', mb[j]})
			j++
		}
	}
	for _, l := range a[len(a)-q:] {
		ops = append(ops, op{' ', l})
	}
	rng := func(start, n int) string {
		switch n {
		case 0:
			return fmt.Sprintf("%d,0", start-1)
		case 1:
			return fmt.Sprintf("%d", start)
		}
		return fmt.Sprintf("%d,%d", start, n)
	}
	stamp := "\t2026-12-10 00:00:00.000000000 +0000\n"
	var sb strings.Builder
	sb.WriteString("--- " + oldName + stamp + "+++ " + newName + stamp)
	const ctx = 3
	for idx := 0; idx < len(ops); {
		c := idx
		for c < len(ops) && ops[c].k == ' ' {
			c++
		}
		if c == len(ops) {
			break
		}
		last := c
		for k := c + 1; k < len(ops) && k <= last+2*ctx+1; k++ { // up to 2*ctx unchanged lines between
			if ops[k].k != ' ' {
				last = k
			}
		}
		start, end := max(c-ctx, idx), min(last+ctx, len(ops)-1)
		oldStart, newStart := 1, 1
		for _, o := range ops[:start] {
			if o.k != '+' {
				oldStart++
			}
			if o.k != '-' {
				newStart++
			}
		}
		oldN, newN := 0, 0
		for _, o := range ops[start : end+1] {
			if o.k != '+' {
				oldN++
			}
			if o.k != '-' {
				newN++
			}
		}
		fmt.Fprintf(&sb, "@@ -%s +%s @@\n", rng(oldStart, oldN), rng(newStart, newN))
		for _, o := range ops[start : end+1] {
			sb.WriteString(string(o.k) + o.s + "\n")
		}
		idx = end + 1
	}
	return sb.String()
}

// SNAT hook styles for Server.SNATHooks (07 §2.20).
const (
	SNATHooksQuoted = "quoted" // libpve-network-perl 1.6.15: -s '<cidr>'
	SNATHooksPlain  = "plain"  // 1.6.16 (shell_quote): -s <cidr>
)

// SetSNATHooks changes how the SDN file renders SNAT hooks, as a PVE
// upgrade does; the file the last apply wrote stays as it was.
func (s *Server) SetSNATHooks(style string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.SNATHooks = style
}

// WriteSDNFile makes /etc/network/interfaces.d/sdn what the current
// style renders for the running config, as if the last apply had been
// done with it (a host set up before an upgrade).
func (s *Server) WriteSDNFile() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sdn.applied = s.renderSDNInterfaces(s.sdn.running)
}

// SDNFile is /etc/network/interfaces.d/sdn as the last apply wrote it.
func (s *Server) SDNFile() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sdn.applied == nil {
		return s.renderSDNInterfaces(s.sdn.running)
	}
	return slices.Clone(s.sdn.applied)
}

func (s *Server) snatHooks(subnets map[string]map[string]string, vnet string) []string {
	if s.SNATHooks == "" {
		return nil
	}
	var cidrs []string
	for _, sn := range subnets {
		if sn["vnet"] == vnet && sn["snat"] == "1" {
			cidrs = append(cidrs, sn["cidr"])
		}
	}
	sort.Strings(cidrs)
	var out []string
	for _, cidr := range cidrs {
		src := cidr
		if s.SNATHooks == SNATHooksQuoted {
			src = "'" + cidr + "'"
		}
		rule := "POSTROUTING -s " + src + " -o vmbr0 -j SNAT --to-source " + s.SNATSource
		out = append(out, "\tpost-up iptables -t nat -A "+rule, "\tpost-down iptables -t nat -D "+rule)
	}
	if len(cidrs) > 0 {
		out = append(out, "\tpost-up iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1",
			"\tpost-down iptables -t raw -D PREROUTING -i fwbr+ -j CT --zone 1")
	}
	return out
}
