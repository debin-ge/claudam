package fakepve

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Tests of the fake's own fidelity where the conformance suite cannot reach
// the real PVE because the case writes (07 §2.19).

const testToken = "claudam-agent@pve!agent=s3cret"

type answer struct {
	Data    json.RawMessage   `json:"data"`
	Errors  map[string]string `json:"errors"`
	Message string            `json:"message"`
}

func call(t *testing.T, s *Server, method, path, ctype, body string) (int, answer) {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, "/api2/json"+path, nil)
	} else {
		r = httptest.NewRequest(method, "/api2/json"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", ctype)
	}
	r.Header.Set("Authorization", "PVEAPIToken="+testToken)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var a answer
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, w.Body.String())
		}
	}
	return w.Code, a
}

const jsonType = "application/json"

func newWithTemplate() *Server {
	s := New("pve01", testToken)
	s.AddVM(VM{VMID: 9000, Name: "tpl", Template: true, Config: map[string]string{"memory": "1024"}})
	s.pools["claudam-test"] = &Pool{ID: "claudam-test", members: map[int]bool{}}
	return s
}

// TestClonePool: an explicit empty pool fails parameter verification and
// starts nothing; null and a form "pool=" both mean not given (07 §2.19).
func TestClonePool(t *testing.T) {
	cases := []struct {
		name, ctype, body string
		status            int
		errPool           string
		member            bool
	}{
		{"json empty", jsonType, `{"newid":100,"pool":""}`, 400, "invalid format - pool name '' contains invalid characters", false},
		{"json bad char", jsonType, `{"newid":100,"pool":"a b"}`, 400, "invalid format - pool name 'a b' contains invalid characters", false},
		{"json too deep", jsonType, `{"newid":100,"pool":"a/b/c/d"}`, 400, "invalid format - pool name 'a/b/c/d' nested too deeply (max levels = 3)", false},
		{"json null", jsonType, `{"newid":100,"pool":null}`, 200, "", false},
		{"json absent", jsonType, `{"newid":100}`, 200, "", false},
		{"form empty", "application/x-www-form-urlencoded", "newid=100&pool=", 200, "", false},
		{"json pool", jsonType, `{"newid":100,"pool":"claudam-test"}`, 200, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWithTemplate()
			code, a := call(t, s, http.MethodPost, "/nodes/pve01/qemu/9000/clone", tc.ctype, tc.body)
			if code != tc.status {
				t.Fatalf("status %d (%s %v), want %d", code, a.Message, a.Errors, tc.status)
			}
			if tc.status != 200 {
				if a.Message != "Parameter verification failed." || a.Errors["pool"] != tc.errPool {
					t.Fatalf("error %q %v", a.Message, a.Errors)
				}
				if len(s.vms) != 1 || len(s.tasks) != 0 {
					t.Fatalf("a refused clone left %d VMs, %d tasks", len(s.vms), len(s.tasks))
				}
				return
			}
			if s.vms[100] == nil {
				t.Fatal("no clone")
			}
			if got := s.pools["claudam-test"].members[100]; got != tc.member {
				t.Fatalf("member of claudam-test: %v", got)
			}
		})
	}
}

// TestCreatePoolParam: create_vm's pool has the same format check.
func TestCreatePoolParam(t *testing.T) {
	s := newWithTemplate()
	code, a := call(t, s, http.MethodPost, "/nodes/pve01/qemu", jsonType, `{"vmid":101,"pool":""}`)
	if code != 400 || a.Errors["pool"] != "invalid format - pool name '' contains invalid characters" {
		t.Fatalf("%d %s %v", code, a.Message, a.Errors)
	}
	if s.vms[101] != nil {
		t.Fatal("VM created")
	}
}

// TestPoolMembers: GET /pools lists ids only; members come with poolid,
// as an array even when empty (07 §2.19).
func TestPoolMembers(t *testing.T) {
	s := newWithTemplate()
	s.pools["claudam-empty"] = &Pool{ID: "claudam-empty", members: map[int]bool{}}
	s.AddVM(VM{VMID: 9001, Name: "tpl2", Template: true, Pool: "claudam-test", Config: map[string]string{}})
	code, a := call(t, s, http.MethodGet, "/pools", "", "")
	if code != 200 || string(a.Data) != `[{"poolid":"claudam-empty"},{"poolid":"claudam-test"}]` {
		t.Fatalf("%d %s", code, a.Data)
	}
	type pool struct {
		PoolID  string           `json:"poolid"`
		Members []map[string]any `json:"members"`
	}
	read := func(query string) []pool {
		t.Helper()
		code, a := call(t, s, http.MethodGet, "/pools?"+query, "", "")
		if code != 200 {
			t.Fatalf("%s: %d %s", query, code, a.Message)
		}
		var out []pool
		if err := json.Unmarshal(a.Data, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := read("poolid=claudam-test&type=qemu")
	if len(got) != 1 || got[0].PoolID != "claudam-test" || len(got[0].Members) != 1 {
		t.Fatalf("%+v", got)
	}
	m := got[0].Members[0]
	if m["type"] != "qemu" || m["id"] != "qemu/9001" || m["vmid"] != float64(9001) || m["node"] != "pve01" || m["name"] != "tpl2" {
		t.Fatalf("member %v", m)
	}
	if got := read("poolid=claudam-test&type=storage"); len(got) != 1 || got[0].Members == nil || len(got[0].Members) != 0 {
		t.Fatalf("storage members %+v", got)
	}
	code, a = call(t, s, http.MethodGet, "/pools?poolid=claudam-empty", "", "")
	if code != 200 || string(a.Data) != `[{"members":[],"poolid":"claudam-empty"}]` {
		t.Fatalf("empty pool %d %s", code, a.Data)
	}
	code, a = call(t, s, http.MethodGet, "/pools/claudam-empty", "", "")
	if code != 200 || string(a.Data) != `{"members":[]}` {
		t.Fatalf("deprecated read %d %s", code, a.Data)
	}
	if code, _ := call(t, s, http.MethodGet, "/pools?poolid=nope", "", ""); code != 500 {
		t.Fatalf("missing pool %d", code)
	}
}

// TestRulePorts: dport and sport are checked like pve-firewall's
// parse_port_name_number_or_range; the first error is a parameter error
// and nothing is added (07 §2.19).
func TestRulePorts(t *testing.T) {
	cases := []struct {
		field, value, err string
	}{
		{"dport", "20001:20240", ""},
		{"dport", "22", ""},
		{"dport", "0:65535", ""},
		{"dport", "1,2,3", ""},
		{"sport", "1024:65535", ""},
		{"dport", "1,2,3,4,5,6,7,8,9,10,11,12,13,14,15", ""},
		{"dport", "20001-20240", "invalid port '20001-20240'"},
		{"dport", "ssh", "invalid port 'ssh'"},
		{"dport", "65536", "invalid port '65536'"},
		{"dport", "99999999999999999999999", "invalid port '99999999999999999999999'"},
		{"dport", "1:65536", "invalid port '65536'"},
		{"dport", "70000:1", "invalid port '70000'"},
		{"dport", "20240:20001", "backwards range '20240:20001' not allowed, did you mean '20001:20240'?"},
		{"dport", "1,2,", "extraneous commas in list"},
		{"dport", "1,,2", "invalid port ''"},
		{"dport", "1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16", "too many entries in port list (> 15 numbers)"},
		{"dport", "1:2,3:4,5:6,7:8,9:10,11:12,13:14,15:16", "too many entries in port list (> 15 numbers)"},
		{"sport", "x", "invalid port 'x'"},
	}
	for _, tc := range cases {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			s := New("pve01", testToken)
			body, _ := json.Marshal(map[string]any{"type": "in", "action": "ACCEPT", "proto": "tcp", "enable": 1, tc.field: tc.value})
			code, a := call(t, s, http.MethodPost, "/cluster/firewall/rules", jsonType, string(body))
			n := len(s.scope("cluster").rules)
			if tc.err == "" {
				if code != 200 || n != 1 {
					t.Fatalf("%d %s %v, %d rules", code, a.Message, a.Errors, n)
				}
				return
			}
			if code != 400 || a.Message != "Parameter verification failed." || a.Errors[tc.field] != tc.err || n != 0 {
				t.Fatalf("%d %s %v, %d rules", code, a.Message, a.Errors, n)
			}
		})
	}
}

// TestRuleUpdatePorts: update_rule checks the merged rule; a refused
// update leaves the rule as it was.
func TestRuleUpdatePorts(t *testing.T) {
	s := New("pve01", testToken)
	if code, a := call(t, s, http.MethodPost, "/cluster/firewall/rules", jsonType, `{"type":"in","action":"ACCEPT","proto":"tcp","dport":"22","enable":1}`); code != 200 {
		t.Fatalf("%d %s", code, a.Message)
	}
	code, a := call(t, s, http.MethodPut, "/cluster/firewall/rules/0", jsonType, `{"dport":"20001-20240","comment":"x"}`)
	if code != 400 || a.Errors["dport"] != "invalid port '20001-20240'" {
		t.Fatalf("%d %s %v", code, a.Message, a.Errors)
	}
	if r := s.scope("cluster").rules[0]; r["dport"] != "22" || r["comment"] != "" {
		t.Fatalf("rule changed: %v", r)
	}
	if code, a := call(t, s, http.MethodPut, "/cluster/firewall/rules/0", jsonType, `{"dport":"20001:20240"}`); code != 200 {
		t.Fatalf("%d %s %v", code, a.Message, a.Errors)
	}
	if r := s.scope("cluster").rules[0]; r["dport"] != "20001:20240" {
		t.Fatalf("rule %v", r)
	}
}

// TestRuleEnableDefault: create_rule records enable = 0 when it is not
// given, so the rule reads back with it.
func TestRuleEnableDefault(t *testing.T) {
	s := New("pve01", testToken)
	if code, a := call(t, s, http.MethodPost, "/cluster/firewall/rules", jsonType, `{"type":"in","action":"ACCEPT","proto":"tcp","dport":"22"}`); code != 200 {
		t.Fatalf("%d %s", code, a.Message)
	}
	code, a := call(t, s, http.MethodGet, "/cluster/firewall/rules", "", "")
	var rules []map[string]any
	if err := json.Unmarshal(a.Data, &rules); code != 200 || err != nil || len(rules) != 1 {
		t.Fatalf("%d %s %v", code, a.Data, err)
	}
	if v, ok := rules[0]["enable"]; !ok || v != float64(0) {
		t.Fatalf("enable %v %v", v, ok)
	}
}
