package fakepve

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// File backing of the firewall scopes. With EtcPVE set, the scopes
// "cluster", "node" and "vm:<id>" live in <EtcPVE>/firewall/cluster.fw,
// <EtcPVE>/nodes/<node>/host.fw and <EtcPVE>/firewall/<id>.fw, so the real rollback script restoring
// those files changes what the API returns, as on a real host.
//
// The text format imitates PVE's .fw files. The agent never parses these
// files: it copies them byte for byte (04 §9.2) and reads rules through the
// API, so only self-consistency matters here.

// FirewallFile returns the path backing a scope, or "".
func (s *Server) FirewallFile(key string) string {
	if s.EtcPVE == "" {
		return ""
	}
	switch key {
	case "cluster":
		return filepath.Join(s.EtcPVE, "firewall", "cluster.fw")
	case "node":
		return filepath.Join(s.EtcPVE, "nodes", s.Node, "host.fw")
	}
	if id, ok := strings.CutPrefix(key, "vm:"); ok {
		return filepath.Join(s.EtcPVE, "firewall", id+".fw")
	}
	return ""
}

// loadFW refreshes a file-backed scope from disk. Caller holds s.mu.
func (s *Server) loadFW(key string) {
	path := s.FirewallFile(key)
	if path == "" {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		s.fw[key] = newScope()
		return
	}
	s.fw[key] = parseFW(string(b))
}

// saveFW writes a file-backed scope. Caller holds s.mu.
func (s *Server) saveFW(key string) error {
	path := s.FirewallFile(key)
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp.fake"
	if err := os.WriteFile(tmp, []byte(formatFW(s.scope(key))), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func formatFW(sc *fwScope) string {
	var b strings.Builder
	if len(sc.options) > 0 {
		b.WriteString("[OPTIONS]\n\n")
		for _, k := range sortedKeys(sc.options) {
			fmt.Fprintf(&b, "%s: %s\n", k, sc.options[k])
		}
		b.WriteString("\n")
	}
	if len(sc.aliases) > 0 {
		b.WriteString("[ALIASES]\n\n")
		var names []string
		for n := range sc.aliases {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(&b, "%s %s\n", n, sc.aliases[n]["cidr"])
		}
		b.WriteString("\n")
	}
	var sets []string
	for n := range sc.ipsets {
		sets = append(sets, n)
	}
	sort.Strings(sets)
	for _, n := range sets {
		fmt.Fprintf(&b, "[IPSET %s]\n\n", n)
		for _, m := range sc.ipsets[n] {
			b.WriteString(m["cidr"] + "\n")
		}
		b.WriteString("\n")
	}
	if len(sc.rules) > 0 {
		b.WriteString("[RULES]\n\n")
		for _, r := range sc.rules {
			b.WriteString(formatRule(r) + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

var ruleFlags = []struct{ key, flag string }{
	{"iface", "-i"}, {"source", "-source"}, {"dest", "-dest"}, {"proto", "-p"},
	{"sport", "-sport"}, {"dport", "-dport"}, {"icmp-type", "-icmp-type"}, {"log", "-log"},
}

func formatRule(r map[string]string) string {
	var parts []string
	if r["enable"] == "0" {
		parts = append(parts, "|"+strings.ToUpper(r["type"]))
	} else {
		parts = append(parts, strings.ToUpper(r["type"]))
	}
	parts = append(parts, r["action"])
	for _, f := range ruleFlags {
		if v := r[f.key]; v != "" {
			parts = append(parts, f.flag, v)
		}
	}
	line := strings.Join(parts, " ")
	if c := r["comment"]; c != "" {
		line += " # " + c
	}
	return line
}

func parseFW(text string) *fwScope {
	sc := newScope()
	section, setName := "", ""
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(line, "[]")
			if n, ok := strings.CutPrefix(section, "IPSET "); ok {
				section = "IPSET"
				setName = strings.TrimSpace(n)
				sc.ipsets[setName] = []map[string]string{}
			}
			continue
		}
		switch section {
		case "IPSET":
			sc.ipsets[setName] = append(sc.ipsets[setName], map[string]string{"cidr": strings.Fields(line)[0]})
		case "OPTIONS":
			k, v, ok := strings.Cut(line, ":")
			if ok {
				sc.options[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		case "ALIASES":
			f := strings.Fields(line)
			if len(f) >= 2 {
				sc.aliases[f[0]] = map[string]string{"cidr": f[1]}
			}
		case "RULES":
			sc.rules = append(sc.rules, parseRule(line))
		}
	}
	return sc
}

func parseRule(line string) map[string]string {
	r := map[string]string{}
	if i := strings.Index(line, " # "); i >= 0 {
		r["comment"] = line[i+3:]
		line = line[:i]
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return r
	}
	typ := f[0]
	if strings.HasPrefix(typ, "|") {
		r["enable"] = "0"
		typ = typ[1:]
	} else {
		r["enable"] = "1"
	}
	r["type"] = strings.ToLower(typ)
	r["action"] = f[1]
	for i := 2; i+1 < len(f); i += 2 {
		for _, rf := range ruleFlags {
			if rf.flag == f[i] {
				r[rf.key] = f[i+1]
			}
		}
	}
	return r
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------- the pve-firewall daemon ----------

// SetFirewallService starts or stops the simulated pve-firewall service.
// Stopping removes every generated chain (07 §2.1).
func (s *Server) SetFirewallService(running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fwStopped = !running
	s.compiled = nil
	s.compiledAt = time.Time{}
}

// SetFirewallLag changes FirewallLag while the server runs. The daemon's
// clock restarts now: what the kernel holds stays as it is for d.
func (s *Server) SetFirewallLag(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.FirewallLag = d
	s.effective()
	s.compiledAt = time.Now()
}

// FirewallServiceRunning reports the simulated service state.
func (s *Server) FirewallServiceRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.fwStopped
}

type compiledFW struct {
	enabled bool
	policy  string
	wan     []map[string]string // enabled inbound host rules
}

// effective returns the rule set the kernel currently enforces. The daemon
// re-reads the files every FirewallLag (10 s on PVE); zero means at once.
// Caller holds s.mu.
func (s *Server) effective() *compiledFW {
	if s.fwStopped {
		return nil
	}
	if s.compiled == nil || s.FirewallLag == 0 || time.Since(s.compiledAt) >= s.FirewallLag {
		s.compiled = s.compileNow()
		s.compiledAt = time.Now()
	}
	return s.compiled
}

func (s *Server) compileNow() *compiledFW {
	s.loadFW("cluster")
	s.loadFW("node")
	c := s.scope("cluster")
	n := s.scope("node")
	out := &compiledFW{enabled: c.options["enable"] == "1", policy: c.options["policy_in"]}
	if out.policy == "" {
		out.policy = "DROP"
	}
	if n.options["enable"] == "0" {
		out.enabled = false
	}
	for _, r := range n.rules {
		if r["enable"] != "0" && r["type"] == "in" {
			out.wan = append(out.wan, r)
		}
	}
	return out
}

// FirewallStatus imitates `pve-firewall status`.
func (s *Server) FirewallStatus() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fwStopped {
		return "Status: stopped"
	}
	eff := s.effective()
	st := "Status: disabled/running"
	if eff.enabled {
		st = "Status: enabled/running"
	}
	if cur := s.compileNow(); fmt.Sprint(*cur) != fmt.Sprint(*eff) {
		st += " (pending changes)"
	}
	return st
}

// IPTables imitates `iptables -S` for the host input chain. The exact text
// on a real host is still to be verified (04 §13 #7); the agent only looks
// for the chain name and the --dport values.
func (s *Server) IPTables() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	eff := s.effective()
	var b strings.Builder
	b.WriteString("-P INPUT ACCEPT\n-P FORWARD ACCEPT\n-P OUTPUT ACCEPT\n")
	if eff == nil || !eff.enabled {
		return b.String()
	}
	b.WriteString("-N PVEFW-HOST-IN\n-A INPUT -j PVEFW-INPUT\n")
	for _, r := range eff.wan {
		line := "-A PVEFW-HOST-IN"
		if r["iface"] != "" {
			line += " -i " + r["iface"]
		}
		if r["source"] != "" {
			line += " -s " + r["source"]
		}
		if p := r["proto"]; p != "" {
			line += " -p " + p
			if p == "tcp" || p == "udp" {
				line += " -m " + p
			}
		}
		if r["sport"] != "" {
			line += " --sport " + r["sport"]
		}
		if r["dport"] != "" {
			line += " --dport " + r["dport"]
		}
		if r["action"] == "ACCEPT" {
			line += " -j RETURN"
		} else {
			line += " -j " + r["action"]
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("-A PVEFW-HOST-IN -j PVEFW-Drop\n")
	return b.String()
}

// Reachable reports whether a new inbound TCP connection from outside to
// port on the WAN bridge would pass the enforced rules.
func (s *Server) Reachable(wan string, port int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	eff := s.effective()
	if eff == nil || !eff.enabled {
		return true
	}
	for _, r := range eff.wan {
		if r["proto"] == "tcp" && r["dport"] == strconv.Itoa(port) && (r["iface"] == "" || r["iface"] == wan) && r["source"] == "" {
			return r["action"] == "ACCEPT"
		}
	}
	return eff.policy == "ACCEPT"
}
