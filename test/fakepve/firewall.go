package fakepve

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type fwScope struct {
	options map[string]string
	rules   []map[string]string
	ipsets  map[string][]map[string]string
	aliases map[string]map[string]string
}

func newScope() *fwScope {
	return &fwScope{options: map[string]string{}, ipsets: map[string][]map[string]string{}, aliases: map[string]map[string]string{}}
}

func (s *Server) scope(key string) *fwScope {
	sc := s.fw[key]
	if sc == nil {
		sc = newScope()
		s.fw[key] = sc
	}
	return sc
}

// FirewallScope returns copies of a scope's options and rules
// ("cluster", "node", "vm:<vmid>").
func (s *Server) FirewallScope(key string) (map[string]string, []map[string]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadFW(key)
	sc, ok := s.fw[key]
	if !ok {
		return nil, nil, false
	}
	opts := map[string]string{}
	for k, v := range sc.options {
		opts[k] = v
	}
	var rules []map[string]string
	for _, r := range sc.rules {
		c := map[string]string{}
		for k, v := range r {
			c[k] = v
		}
		rules = append(rules, c)
	}
	return opts, rules, true
}

// DropFirewallScope removes a scope (e.g. deleting a VM's .fw file).
func (s *Server) DropFirewallScope(key string) {
	s.mu.Lock()
	delete(s.fw, key)
	s.mu.Unlock()
}

// SetFirewallOption changes an option directly (external change).
func (s *Server) SetFirewallOption(key, opt, val string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadFW(key)
	s.scope(key).options[opt] = val
	_ = s.saveFW(key)
}

// SetFirewallRule changes a rule field directly (an edit in the web UI).
func (s *Server) SetFirewallRule(key string, pos int, field, val string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadFW(key)
	if sc := s.scope(key); pos < len(sc.rules) {
		sc.rules[pos][field] = val
	}
	_ = s.saveFW(key)
}

var ruleKeys = map[string]bool{"type": true, "action": true, "macro": true, "iface": true, "source": true, "dest": true,
	"proto": true, "sport": true, "dport": true, "comment": true, "enable": true, "log": true, "icmp-type": true}

func (s *Server) routeFirewall(q req, key string, p []string) (out any, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadFW(key)
	if q.method != http.MethodGet {
		defer func() {
			if err == nil {
				err = s.saveFW(key)
			}
		}()
	}
	if len(p) == 0 {
		return []any{map[string]any{"name": "options"}, map[string]any{"name": "rules"}}, nil
	}
	sc := s.scope(key)
	switch p[0] {
	case "options":
		switch q.method {
		case http.MethodGet:
			out := map[string]any{}
			for k, v := range sc.options {
				if n, err := strconv.Atoi(v); err == nil {
					out[k] = n
				} else {
					out[k] = v
				}
			}
			return out, nil
		case http.MethodPut:
			for k := range q.params {
				switch k {
				case "digest":
				case "delete":
					for _, d := range strings.Split(q.get("delete"), ",") {
						delete(sc.options, strings.TrimSpace(d))
					}
				default:
					sc.options[k] = q.get(k)
				}
			}
			return nil, nil
		}
	case "rules":
		if len(p) == 1 {
			switch q.method {
			case http.MethodGet:
				out := []any{}
				for i, r := range sc.rules {
					m := map[string]any{"pos": i}
					for k, v := range r {
						if k == "enable" || k == "log" {
							if n, err := strconv.Atoi(v); err == nil {
								m[k] = n
								continue
							}
						}
						m[k] = v
					}
					out = append(out, m)
				}
				return out, nil
			case http.MethodPost:
				r := map[string]string{}
				for k := range q.params {
					if k == "pos" || k == "digest" {
						continue
					}
					if !ruleKeys[k] {
						return nil, paramErr(k, "property is not defined in schema")
					}
					r[k] = q.get(k)
				}
				if r["type"] == "" || r["action"] == "" {
					return nil, paramErr("type", "property is missing and it is not optional")
				}
				if err := checkRulePorts(r); err != nil {
					return nil, err
				}
				// create_rule records enable = 0 when it is not given, so a
				// rule read back always has it (07 §2.19).
				if _, ok := r["enable"]; !ok {
					r["enable"] = "0"
				}
				// PVE's create_rule always unshifts: pos is accepted and
				// ignored (07 §2.9).
				sc.rules = append([]map[string]string{r}, sc.rules...)
				return nil, nil
			}
		} else {
			pos, err := strconv.Atoi(p[1])
			if err != nil || pos < 0 || pos >= len(sc.rules) {
				return nil, errf(400, "no rule at position %s", p[1])
			}
			switch q.method {
			case http.MethodGet:
				return sc.rules[pos], nil
			case http.MethodDelete:
				sc.rules = append(sc.rules[:pos], sc.rules[pos+1:]...)
				return nil, nil
			case http.MethodPut:
				if mv, ok := q.int("moveto"); ok {
					// update_rule with moveto, as in Rules.pm: drop the
					// rule from pos and insert it before the old moveto-th
					// rule, or last (07 §2.9).
					rule := sc.rules[pos]
					var out []map[string]string
					for i, r := range sc.rules {
						if i == pos {
							continue
						}
						if i == mv {
							out = append(out, rule)
						}
						out = append(out, r)
					}
					if mv >= len(sc.rules) {
						out = append(out, rule)
					}
					sc.rules = out
					return nil, nil
				}
				r := maps.Clone(sc.rules[pos])
				for k := range q.params {
					if k == "digest" || k == "pos" {
						continue
					}
					if !ruleKeys[k] {
						return nil, paramErr(k, "property is not defined in schema")
					}
					r[k] = q.get(k)
				}
				if err := checkRulePorts(r); err != nil {
					return nil, err
				}
				sc.rules[pos] = r
				return nil, nil
			}
		}
	case "ipset":
		if len(p) == 1 {
			switch q.method {
			case http.MethodGet:
				out := []any{}
				var names []string
				for n := range sc.ipsets {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					out = append(out, map[string]any{"name": n})
				}
				return out, nil
			case http.MethodPost:
				n := q.get("name")
				if _, ok := sc.ipsets[n]; ok {
					return nil, errf(500, "IPSet '%s' already exists", n)
				}
				sc.ipsets[n] = []map[string]string{}
				return nil, nil
			}
		}
		name := p[1]
		set, ok := sc.ipsets[name]
		if !ok {
			return nil, errf(500, "no such IPSet '%s'", name)
		}
		if len(p) == 2 {
			switch q.method {
			case http.MethodGet:
				out := []any{}
				for _, e := range set {
					m := map[string]any{}
					for k, v := range e {
						m[k] = v
					}
					m["cidr"] = stripHostPrefix(e["cidr"])
					out = append(out, m)
				}
				return out, nil
			case http.MethodPost:
				cidr := q.get("cidr")
				for _, e := range set {
					if e["cidr"] == cidr {
						return nil, errf(500, "address '%s' already exists", cidr)
					}
				}
				e := map[string]string{"cidr": cidr}
				if c := q.get("comment"); c != "" {
					e["comment"] = c
				}
				sc.ipsets[name] = append(set, e)
				return nil, nil
			case http.MethodDelete:
				if len(set) > 0 && !q.bool("force") {
					return nil, errf(500, "IPSet '%s' is not empty", name)
				}
				delete(sc.ipsets, name)
				return nil, nil
			}
		}
		cidr, _ := url.PathUnescape(p[2])
		if q.method == http.MethodDelete {
			for i, e := range set {
				if e["cidr"] == cidr {
					sc.ipsets[name] = append(set[:i], set[i+1:]...)
					return nil, nil
				}
			}
			return nil, errf(500, "no such address '%s'", cidr)
		}
	case "aliases":
		if len(p) == 2 {
			name := strings.ToLower(p[1])
			a, ok := sc.aliases[name]
			if !ok {
				return nil, errf(500, "no such alias '%s'", name)
			}
			switch q.method {
			case http.MethodGet:
				return map[string]any{"name": name, "cidr": stripHostPrefix(a["cidr"])}, nil
			case http.MethodPut:
				a["cidr"] = q.get("cidr")
				return nil, nil
			case http.MethodDelete:
				delete(sc.aliases, name)
				return nil, nil
			}
		}
		switch q.method {
		case http.MethodGet:
			out := []any{}
			for n, a := range sc.aliases {
				out = append(out, map[string]any{"name": n, "cidr": stripHostPrefix(a["cidr"])})
			}
			return out, nil
		case http.MethodPost:
			name := strings.ToLower(q.get("name"))
			if _, ok := sc.aliases[name]; ok {
				return nil, errf(500, "alias '%s' already exists", name)
			}
			sc.aliases[name] = map[string]string{"cidr": q.get("cidr")}
			return nil, nil
		}
	}
	return nil, errf(501, "not implemented: %s", q.path)
}

// stripHostPrefix is PVE's parse_ip_or_cidr on read: a full-length prefix
// (/32 for IPv4, /128 for IPv6) is dropped from aliases and ipset members
// (07 §2.9). Rule sources and destinations are kept as written.
func stripHostPrefix(v string) string {
	if strings.Contains(v, ":") {
		return strings.TrimSuffix(v, "/128")
	}
	return strings.TrimSuffix(v, "/32")
}

// checkRulePorts checks dport and sport the way verify_rule does with
// parse_port_name_number_or_range; the first error is a parameter error on
// that field (07 §2.19).
func checkRulePorts(r map[string]string) error {
	for _, k := range []string{"dport", "sport"} {
		if v := r[k]; v != "" {
			if msg := portListError(v); msg != "" {
				return paramErr(k, msg)
			}
		}
	}
	return nil
}

var (
	portRange  = regexp.MustCompile(`^([0-9]+):([0-9]+)$`)
	portNumber = regexp.MustCompile(`^[0-9]+$`)
)

// portListError mirrors pve-firewall's parse_port_name_number_or_range and
// returns its message, or "" when the list is valid. Service and ICMP type
// names are not modelled: every name is unknown, as the agent sends numbers
// only.
func portListError(str string) string {
	elems := perlSplit(str, ",")
	if strings.Join(elems, ",") != str {
		return "extraneous commas in list"
	}
	count := 0
	for _, item := range elems {
		if m := portRange.FindStringSubmatch(item); m != nil {
			count += 2
			for _, x := range m[1:] {
				if !validPort(x) {
					return "invalid port '" + x + "'"
				}
			}
			a, _ := strconv.Atoi(m[1])
			b, _ := strconv.Atoi(m[2])
			if a > b {
				return fmt.Sprintf("backwards range '%s:%s' not allowed, did you mean '%s:%s'?", m[1], m[2], m[2], m[1])
			}
			continue
		}
		if portNumber.MatchString(item) {
			count++
			if !validPort(item) {
				return "invalid port '" + item + "'"
			}
			continue
		}
		return "invalid port '" + item + "'"
	}
	if count > 15 {
		return "too many entries in port list (> 15 numbers)"
	}
	return ""
}

// validPort reports whether a string of digits is at most 65535.
func validPort(digits string) bool {
	n, err := strconv.ParseUint(digits, 10, 64)
	return err == nil && n <= 65535
}
