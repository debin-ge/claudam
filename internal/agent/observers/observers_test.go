package observers_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/observers"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

const node = fixture.Node

type env struct {
	t   *testing.T
	srv *fakepve.Server
	pc  *pve.Client
	h   *fakehost.Host
	a   *agent.Agent
	o   *observers.Observers
}

func newEnv(t *testing.T) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 2 * time.Millisecond})
	h := fakehost.New(t, srv)
	if err := config.WriteController(config.Paths{Root: h.Root}.ControllerJSON(), config.Controller{ControllerID: "ctl-test", Epoch: 1, Pins: []string{"sha256:" + strings.Repeat("ab", 32)}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	y := &config.AgentYAML{Schema: 1, Node: node, HostNumber: 1, PublicAddress: "203.0.113.10", WANBridge: "vmbr0", CanaryPort: 9444}
	paths := config.Paths{Root: h.Root}
	a, err := agent.New(ctx, agent.Options{Paths: paths, Identity: y, PVE: pc, Host: &host.Host{Paths: paths, Run: h}, TaskPoll: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	e := &env{t: t, srv: srv, pc: pc, h: h, a: a}
	zero := map[string]time.Duration{}
	for _, c := range observers.Conditions {
		zero[c] = 0
	}
	e.o = &observers.Observers{A: a, Run: h, Every: zero}
	// A healthy host: clock synchronized, a disk with low wear, root has
	// a second factor, a certificate valid for a year.
	h.Handle("timedatectl", func(*fakehost.Host, []byte, []string) ([]byte, error) { return []byte("yes\n"), nil })
	e.smart(5, true)
	e.writeFile("/etc/pve/priv/tfa.cfg", tfaOneTOTP)
	e.cert(365 * 24 * time.Hour)
	return e
}

func (e *env) writeFile(p, content string) {
	e.t.Helper()
	abs := e.h.Abs(p)
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) smart(wear int, passed bool) {
	e.h.Handle("smartctl", func(*fakehost.Host, []byte, []string) ([]byte, error) {
		b, _ := json.Marshal(map[string]any{"smart_status": map[string]any{"passed": passed},
			"nvme_smart_health_information_log": map[string]any{"percentage_used": wear}})
		return b, nil
	})
}

func (e *env) cert(valid time.Duration) {
	e.t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: node},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(valid)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		e.t.Fatal(err)
	}
	p := config.Paths{Root: e.h.Root}.TLSCert()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) obs() map[string]observers.Observation {
	e.t.Helper()
	var m map[string]observers.Observation
	if err := e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		var err error
		m, err = observers.Load(tx)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *env) want(typ, status, reason string) observers.Observation {
	e.t.Helper()
	o := e.obs()[typ]
	if o.Status != status || (reason != "" && o.Reason != reason) {
		e.t.Fatalf("%s is %+v, want %s/%s", typ, o, status, reason)
	}
	return o
}

func (e *env) events(code string) []sqlite.EventRow {
	var out []sqlite.EventRow
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code == code {
				out = append(out, ev)
			}
		}
		return err
	})
	return out
}

func TestHealthyHost(t *testing.T) {
	e := newEnv(t)
	e.declareHost()
	e.o.RunOnce(context.Background())
	for _, c := range observers.Conditions {
		e.want(c, resources.CondTrue, resources.ReasonHealthy)
	}
}

// declareHost puts the HostConfig, which turns the orphan check on.
func (e *env) declareHost() {
	e.t.Helper()
	spec := fixture.HostConfigSpec()
	spec.Identity.PublicAddress = e.a.Identity().PublicAddress
	spec.Firewall.LocalNetwork = spec.Identity.PublicAddress + "/32"
	// No data disk: the storage item then checks local only, as before.
	spec.Storage.DataDisks = []resources.DataDiskSpec{}
	spec.Capacity.DiskReserveGiB = map[string]int64{"local": spec.Capacity.DiskReserveGiB["local"]}
	env := fixture.Envelope(resources.KindHostConfig, fixture.Node, 1, spec)
	if _, err := e.a.PutResource(context.Background(), resources.KindHostConfig, fixture.Node, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		e.t.Fatal(err)
	}
}

// Before any HostConfig (a new host, or a new store waiting for the
// control plane to reseed it) nothing is declared yet, so nothing is
// judged an orphan (04 §4.7).
func TestNoOrphanCheckBeforeHostConfig(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddVM(fakepve.VM{VMID: 11050, Name: "claudam-work-x"})
	e.o.RunOnce(ctx)
	if evs := e.events(resources.EvOrphanVMFound); len(evs) != 0 {
		t.Fatalf("orphan events before any HostConfig: %+v", evs)
	}
	if _, ok := e.obs()[resources.CondNoOrphans]; ok {
		t.Fatal("NoOrphans reported before any HostConfig")
	}
	e.declareHost()
	e.o.Every = map[string]time.Duration{resources.CondNoOrphans: 0}
	e.o.RunOnce(ctx)
	if evs := e.events(resources.EvOrphanVMFound); len(evs) != 1 {
		t.Fatalf("%d orphan events once declared", len(evs))
	}
}

// A VM created by hand in the work range is reported once, never touched,
// and its disappearance is one more event (06 M6 「孤儿」).
func TestOrphans(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.declareHost()
	// Declared tenant VMs and a VM outside the platform ranges are not
	// orphans.
	spec := fixture.TenantSpec()
	env := fixture.Envelope(resources.KindTenant, fixture.TenantID, 1, spec)
	if _, err := e.a.PutResource(ctx, resources.KindTenant, fixture.TenantID, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		t.Fatal(err)
	}
	e.srv.AddVM(fakepve.VM{VMID: spec.Gateway.VMID, Name: core.Claudam.GatewayVMName(fixture.TenantID)})
	e.srv.AddVM(fakepve.VM{VMID: 500, Name: "someones-vm"})
	e.srv.AddVM(fakepve.VM{VMID: 11050, Name: "manual"})
	e.o.RunOnce(ctx)
	o := e.want(resources.CondNoOrphans, resources.CondFalse, "OrphansFound")
	if !strings.Contains(string(o.Details), "vm:11050") || strings.Contains(string(o.Details), "vm:500") ||
		strings.Contains(string(o.Details), "vm:12007") {
		t.Fatalf("details %s", o.Details)
	}
	e.o.RunOnce(ctx)
	if evs := e.events(resources.EvOrphanVMFound); len(evs) != 1 {
		t.Fatalf("%d events", len(evs))
	}
	if _, ok := e.srv.GetVM(11050); !ok {
		t.Fatal("orphan touched")
	}
	e.srv.RemoveVM(11050)
	e.o.RunOnce(ctx)
	evs := e.events(resources.EvOrphanVMFound)
	if len(evs) != 2 || !strings.Contains(string(evs[1].Details), `"gone":true`) {
		t.Fatalf("events %+v", evs)
	}
	e.want(resources.CondNoOrphans, resources.CondTrue, "")
}

// Each report-only item turns false with its reason and records its event
// once.
func TestReportOnlyItems(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.h.Handle("timedatectl", func(*fakehost.Host, []byte, []string) ([]byte, error) { return []byte("no\n"), nil })
	e.smart(85, true)
	_ = os.Remove(e.h.Abs("/etc/pve/priv/tfa.cfg"))
	e.cert(10 * 24 * time.Hour)
	e.srv.PVEVer = "9.4.0"
	e.srv.AddVolume("local", fakepve.Volume{VolID: "local:iso/big.iso", Size: 950 << 30, Format: "iso", Content: "iso"})
	e.o.RunOnce(ctx)
	e.o.RunOnce(ctx)
	for typ, want := range map[string][2]string{
		resources.CondTimeSynced:          {"NotSynchronized", resources.EvHostTimeUnsynced},
		resources.CondDisksHealthy:        {"WearHigh", resources.EvHostDiskWearHigh},
		resources.CondStorageSpaceOK:      {"LowSpace", resources.EvHostStorageLow},
		resources.CondCertificateValid:    {"ExpiringSoon", resources.EvHostCertExpiring},
		resources.CondRootLoginProtected:  {"NoSecondFactor", resources.EvHostRootNoSecondFactor},
		resources.CondPVEVersionSupported: {"Untested", resources.EvHostPVEVersionUntested},
	} {
		e.want(typ, resources.CondFalse, want[0])
		if n := len(e.events(want[1])); n != 1 {
			t.Fatalf("%s: %d events", want[1], n)
		}
	}
	e.smart(5, false)
	e.cert(-time.Hour)
	e.o.RunOnce(ctx)
	e.want(resources.CondDisksHealthy, resources.CondFalse, "SmartFailing")
	e.want(resources.CondCertificateValid, resources.CondFalse, "Expired")
}

// tfaOneTOTP is the structure read back on pve01 after the owner
// added a TOTP (07 §2.18), with the secret replaced.
const tfaOneTOTP = `{"users":{"root@pam":{"totp":[{"created":1797227321,"description":"x","entry":"otpauth://totp/test?secret=NOTAREALSECRET","id":"97c88a8f-ae32-4b98-8697-57ceb1f79993"}]}}}`

// RootLoginProtected follows tfa.cfg's structure, not the mere mention of
// root@pam (04 §4.7, 07 §2.18); an unparsable file says why without
// quoting it.
func TestRootLoginProtected(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, c := range []struct {
		name, cfg, reason string
		wantDetail        bool
	}{
		{"one totp", tfaOneTOTP, resources.ReasonHealthy, false},
		{"disabled totp", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"enable":false,"entry":"otpauth://totp/test?secret=NOTAREALSECRET"}]}}}`, "NoSecondFactor", false},
		{"another user", `{"users":{"xroot@pam":{"totp":[{"id":"a","created":1,"entry":"x"}]}}}`, "NoSecondFactor", false},
		{"recovery keys", `{"users":{"root@pam":{"recovery":{"secret":"s","entries":["h"],"created":1}}}}`, resources.ReasonHealthy, false},
		{"not JSON", "user:root@pam:otpauth://totp/test?secret=NOTAREALSECRET\n", "NoSecondFactor", true},
	} {
		e.writeFile("/etc/pve/priv/tfa.cfg", c.cfg)
		e.o.RunOnce(ctx)
		o := e.obs()[resources.CondRootLoginProtected]
		if o.Reason != c.reason {
			t.Fatalf("%s: %+v, want reason %s", c.name, o, c.reason)
		}
		if got := len(o.Details) > 0; got != c.wantDetail {
			t.Fatalf("%s: details %s", c.name, o.Details)
		}
		if strings.Contains(string(o.Details), "NOTAREALSECRET") || strings.Contains(o.Message, "NOTAREALSECRET") {
			t.Fatalf("%s: the observation quotes tfa.cfg: %+v", c.name, o)
		}
	}
}

// Behind a RAID controller the virtual disks show only the controller; the
// SSDs are judged through megaraid,N (04 §4.7, 07 §2.5).
func TestDisksBehindRAID(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	raid := func(wearValue int, behind bool) {
		e.h.Handle("smartctl", func(_ *fakehost.Host, _ []byte, args []string) ([]byte, error) {
			if !slices.Contains(args, "-d") {
				return []byte(`{"model_name":"AVAGO SMC3108"}`), &host.ExitError{Cmd: "smartctl", Code: 4}
			}
			if !behind || args[3] != "megaraid,0" {
				return nil, &host.ExitError{Cmd: "smartctl", Code: 2}
			}
			return []byte(`{"model_name":"INTEL SSDSC2KB480G8","serial_number":"BTYF","smart_status":{"passed":true},` +
				`"ata_smart_attributes":{"table":[{"name":"Media_Wearout_Indicator","value":` + strconv.Itoa(wearValue) + `}]}}`), nil
		})
	}
	raid(100, true)
	e.o.RunOnce(ctx)
	e.want(resources.CondDisksHealthy, resources.CondTrue, "")
	raid(15, true)
	e.o.RunOnce(ctx)
	o := e.want(resources.CondDisksHealthy, resources.CondFalse, "WearHigh")
	if b := o.Details; !strings.Contains(string(b), `"megaraid,0 BTYF"`) || !strings.Contains(string(b), `"wearPercent":85`) {
		t.Fatalf("details %s", b)
	}
	raid(100, false)
	e.o.RunOnce(ctx)
	e.want(resources.CondDisksHealthy, resources.CondFalse, "Unreadable")
}
