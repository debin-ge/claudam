package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/guest/gwapi"
)

func withServices(ports ...int) func(m map[string]any) {
	return func(m map[string]any) {
		if len(ports) > 0 {
			m["services"] = map[string]any{"allowFrom": "10.200.1.1", "ports": ports}
		}
	}
}

// servicesInput is input with the service ports and the digest an agent
// would send for them.
func servicesInput(t *testing.T, ports ...int) []byte {
	t.Helper()
	var in gwapi.ApplyInput
	if err := json.Unmarshal(input(t, withServices(ports...)), &in); err != nil {
		t.Fatal(err)
	}
	d, err := gwapi.ConfigDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	in.ConfigDigest = d
	b, _ := json.Marshal(in)
	return b
}

// claudam-gw checks the ports and the source on its own, whatever the agent
// has checked (invariant 15).
func TestServicesInputRefused(t *testing.T) {
	e, f, out := newEnv(t)
	set := func(services any) []byte {
		return input(t, func(m map[string]any) { m["services"] = services })
	}
	ports := func(p ...int) any { return map[string]any{"allowFrom": "10.200.1.1", "ports": p} }
	for name, c := range map[string]struct {
		in    []byte
		field string
	}{
		"empty list":     {set(map[string]any{"allowFrom": "10.200.1.1", "ports": []int{}}), "services.ports"},
		"no list":        {set(map[string]any{"allowFrom": "10.200.1.1"}), "services.ports"},
		"not sorted":     {set(ports(8080, 3456)), "services.ports"},
		"twice":          {set(ports(3456, 3456)), "services.ports[1]"},
		"nine":           {set(ports(3001, 3002, 3003, 3004, 3005, 3006, 3007, 3008, 3009)), "services.ports[8]"},
		"1023":           {set(ports(1023)), "services.ports[0]"},
		"65536":          {set(ports(65536)), "services.ports[0]"},
		"1080":           {set(ports(1080)), "services.ports[0]"},
		"2222":           {set(ports(2222)), "services.ports[0]"},
		"5353":           {set(ports(5353)), "services.ports[0]"},
		"7890":           {set(ports(7890)), "services.ports[0]"},
		"7891":           {set(ports(7891)), "services.ports[0]"},
		"another source": {set(map[string]any{"allowFrom": "10.200.1.18", "ports": []int{3456}}), "services.allowFrom"},
		"any source":     {set(map[string]any{"allowFrom": "0.0.0.0", "ports": []int{3456}}), "services.allowFrom"},
		"no source":      {set(map[string]any{"ports": []int{3456}}), "services.allowFrom"},
		"a target":       {set(map[string]any{"allowFrom": "10.200.1.1", "ports": []int{3456}, "target": "10.200.1.18"}), "target"},
		"relay port": {input(t, func(m map[string]any) {
			withServices(3456)(m)
			m["relay"].(map[string]any)["port"] = 3456
		}), "services.ports"},
	} {
		o, code := doApply(t, e, out, c.in)
		if code != gwapi.ExitInvalid || o.Stage != gwapi.StageValidate || !strings.Contains(o.Error, c.field) {
			t.Errorf("%s: %d %+v", name, code, o)
		}
	}
	if len(snapshot(t, e)) != 0 || f.count("rc-service") != 0 {
		t.Fatal("a refused input changed something")
	}
}

// What the rendered files say (04 §6.1). The golden files hold the whole
// text; this states what must be true of it.
func TestRenderServices(t *testing.T) {
	r, err := render(goldenInput(true, 3456, 8080), "eth0", "eth1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := render(goldenInput(true, 9000), "eth0", "eth1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.singBox, other.singBox) {
		t.Fatal("the sing-box configuration depends on which ports are open")
	}
	if bytes.Equal(r.nftables, other.nftables) {
		t.Fatal("the rules do not depend on which ports are open")
	}
	nft := string(r.nftables)
	redirect := strings.Index(nft, "$SERVICE_PORTS redirect to :7892")
	lanOnly := strings.Index(nft[strings.Index(nft, "chain pre_nat"):], "iifname != $LAN_IF return") + strings.Index(nft, "chain pre_nat")
	if redirect < 0 || redirect > lanOnly {
		t.Fatalf("the redirect must come before the return for the egress side:\n%s", nft)
	}
	for _, l := range strings.Split(nft, "\n") {
		if strings.Contains(l, "7892") && !strings.Contains(l, "iifname $EG_IF ip saddr $SERVICE_FROM") {
			t.Fatalf("a rule reaches the service inbound from elsewhere: %s", l)
		}
	}
	var c struct {
		Inbounds []map[string]any `json:"inbounds"`
		Route    struct {
			Rules []map[string]any `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(r.singBox, &c); err != nil {
		t.Fatal(err)
	}
	in := c.Inbounds[len(c.Inbounds)-1]
	if in["tag"] != "svc-in" || in["type"] != "redirect" || in["listen"] != "10.200.1.17" || in["listen_port"] != float64(7892) {
		t.Fatalf("service inbound %v", in)
	}
	at := func(match func(map[string]any) bool) int { return slices.IndexFunc(c.Route.Rules, match) }
	target := at(func(m map[string]any) bool { return m["inbound"] == "svc-in" && m["action"] == "route-options" })
	route := at(func(m map[string]any) bool { return m["inbound"] == "svc-in" && m["action"] == "route" })
	sniff := at(func(m map[string]any) bool { return m["action"] == "sniff" })
	private := at(func(m map[string]any) bool { return m["ip_is_private"] == true })
	if target < 0 || route != target+1 || sniff < route || private < route {
		t.Fatalf("rule order: target %d, route %d, sniff %d, private %d", target, route, sniff, private)
	}
	if tr := c.Route.Rules[target]; tr["override_address"] != "10.210.0.2" || tr["override_port"] != nil {
		t.Fatalf("target rule %v", tr)
	}
}

// When sing-box is restarted and when it is left alone (04 §6.2): it
// carries the connections of the whole group.
func TestServicesRestarts(t *testing.T) {
	e, f, out := newEnv(t)
	step := func(name string, wantChanged []string, nft, singBox int, ports ...int) {
		t.Helper()
		f.reset()
		o, code := doApply(t, e, out, servicesInput(t, ports...))
		if code != 0 || !o.OK || !slices.Equal(o.Changed, wantChanged) {
			t.Fatalf("%s: %d %+v", name, code, o)
		}
		if n := f.count("rc-service", "nftables", "restart"); n != nft {
			t.Fatalf("%s: nftables restarted %d times, want %d", name, n, nft)
		}
		if n := f.count("rc-service", "sing-box", "restart"); n != singBox {
			t.Fatalf("%s: sing-box restarted %d times, want %d", name, n, singBox)
		}
		if n := f.count("rc-service", "networking", "restart"); n != 0 && name != "no ports yet" {
			t.Fatalf("%s: networking restarted", name)
		}
		rec, ok := readApplied(e)
		if !ok || !slices.Equal(rec.ServicePorts, ports) {
			t.Fatalf("%s: recorded ports %v", name, rec.ServicePorts)
		}
		_, listens := listeners(e)["7892"]
		if listens != (len(ports) > 0) {
			t.Fatalf("%s: 7892 among the listeners: %v", name, listens)
		}
	}
	both, rules := []string{"nftables", "sing-box"}, []string{"nftables"}
	step("no ports yet", []string{"network", "nftables", "sing-box"}, 1, 1)
	step("first port", both, 1, 1, 3456)
	step("same again", nil, 0, 0, 3456)
	step("one more", rules, 1, 0, 3456, 8080)
	step("two more", rules, 1, 0, 3456, 8080, 9000, 40000)
	step("one closed", rules, 1, 1, 3456, 8080, 40000)
	step("one swapped", rules, 1, 1, 3456, 8080, 40001)
	step("all closed", both, 1, 1)

	// Limits touch the rules only, with or without ports.
	f.reset()
	if o, code := doApply(t, e, out, input(t, func(m map[string]any) {
		m["limits"].(map[string]any)["maxConnections"] = 1024
	})); code != 0 || !slices.Equal(o.Changed, rules) || f.count("rc-service", "sing-box", "restart") != 0 {
		t.Fatalf("limits: %d %+v", code, o)
	}
}

// sing-box is restarted for an added port when it does not run, or runs
// without all its ports.
func TestServicesRestartsDeadSingBox(t *testing.T) {
	for name, stop := range map[string]func(e *env, f *fakeSys){
		"stopped":     func(e *env, f *fakeSys) { _, _, _ = f.run(context.Background(), "rc-service", "sing-box", "stop") },
		"not holding": func(e *env, f *fakeSys) { writeSockets(e.root, 2222, 7892, true, 7892) },
	} {
		e, f, out := newEnv(t)
		if _, code := doApply(t, e, out, servicesInput(t, 3456)); code != 0 {
			t.Fatal("setup apply failed")
		}
		stop(e, f)
		f.reset()
		if o, code := doApply(t, e, out, servicesInput(t, 3456, 8080)); code != 0 || !o.OK || f.count("rc-service", "sing-box", "restart") != 1 {
			t.Fatalf("%s: %d %+v, restarts %d", name, code, o, f.count("rc-service", "sing-box", "restart"))
		}
	}
}

// An apply cut short after it replaced the files leaves services running
// with the old ones. The next apply cannot tell from the files, so it
// restarts both, also when there is nothing left to write.
func TestApplyAfterInterruptedApply(t *testing.T) {
	for name, next := range map[string][]int{"same input": {8080}, "another port on top": {8080, 9000}} {
		e, f, out := newEnv(t)
		if _, code := doApply(t, e, out, servicesInput(t, 3456)); code != 0 {
			t.Fatal("setup apply failed")
		}
		old := snapshot(t, e)[FileApplied]
		if _, code := doApply(t, e, out, servicesInput(t, 8080)); code != 0 {
			t.Fatal("second apply failed")
		}
		if err := os.WriteFile(e.abs(FileApplied), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		f.reset()
		o, code := doApply(t, e, out, servicesInput(t, next...))
		if code != 0 || !o.OK || f.count("rc-service", "nftables", "restart") != 1 || f.count("rc-service", "sing-box", "restart") != 1 {
			t.Fatalf("%s: %d %+v %v", name, code, o, f.calls)
		}
		if rec, _ := readApplied(e); !slices.Equal(rec.ServicePorts, next) {
			t.Fatalf("%s: recorded %v", name, rec.ServicePorts)
		}
	}
}

// Another program holds 7892: apply fails, the previous files come back and
// the ports stay as they were.
func TestServicePortTaken(t *testing.T) {
	e, f, out := newEnv(t)
	e.upWait, e.upPoll = 200*time.Millisecond, 20*time.Millisecond
	if _, code := doApply(t, e, out, servicesInput(t)); code != 0 {
		t.Fatal("setup apply failed")
	}
	before := snapshot(t, e)
	f.serviceTaken = true
	o, code := doApply(t, e, out, servicesInput(t, 3456))
	if code != gwapi.ExitSingBox || o.Stage != gwapi.StageSingBox || !strings.Contains(o.Error, "not listening on 7892") {
		t.Fatalf("port taken: %d %+v", code, o)
	}
	if !mapsEqual(before, snapshot(t, e)) {
		t.Fatal("files not restored")
	}
	f.serviceTaken = false
	if o, code := doApply(t, e, out, servicesInput(t, 3456)); code != 0 || !o.OK {
		t.Fatalf("after the port is free: %d %+v", code, o)
	}
}

// status lists 7892 once an input with services has been applied, and says
// so when nothing of sing-box listens there.
func TestStatusServices(t *testing.T) {
	e, _, out := newEnv(t)
	writeProc(t, e, 2222, 0)
	if _, code := doApply(t, e, out, servicesInput(t, 3456)); code != 0 {
		t.Fatal("apply failed")
	}
	get := func() gwapi.StatusOutput {
		out.Reset()
		if code := run(context.Background(), e, []string{"status"}, nil); code != 0 {
			t.Fatal(code)
		}
		var st gwapi.StatusOutput
		if err := json.Unmarshal(out.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := get()
	if !st.Listeners["7892"] || len(st.Listeners) != 6 || !st.FilesIntact {
		t.Fatalf("status %+v", st)
	}
	if _, ok := st.Listeners["3456"]; ok {
		t.Fatal("nothing listens on the service port itself")
	}
	writeSockets(e.root, 2222, 7892, true, 7892)
	if st := get(); st.Listeners["7892"] {
		t.Fatalf("7892 reported although sing-box does not hold it: %+v", st.Listeners)
	}
}
