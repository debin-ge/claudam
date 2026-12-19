package pve_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/reconcile"
	"claudam/test/fakepve"
)

func setup(t *testing.T) (*fakepve.Server, *pve.Client) {
	t.Helper()
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	c := pve.New(pve.Config{Endpoint: url, Node: "pve01", TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 10 * time.Millisecond})
	return srv, c
}

func wait(t *testing.T, c *pve.Client, upid string) string {
	t.Helper()
	for i := 0; i < 500; i++ {
		st, err := c.TaskStatus(context.Background(), upid)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Running {
			return st.ExitStatus
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("task did not finish")
	return ""
}

func TestFingerprintPinning(t *testing.T) {
	_, c := setup(t)
	if _, err := c.Version(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := fakepve.New("pve01", "")
	url, _ := srv.Start()
	defer srv.Close()
	bad := pve.New(pve.Config{Endpoint: url, Node: "pve01", CertFingerprint: "00:11"})
	_, err := bad.Version(context.Background())
	if err == nil || reconcile.ClassOf(err) != reconcile.ClassGlobal {
		t.Fatalf("expected global error for wrong fingerprint, got %v", err)
	}
}

func TestTokenInvalidIsGlobal(t *testing.T) {
	srv, _ := setup(t)
	c := pve.New(pve.Config{Endpoint: srv.URL(), Node: "pve01", TokenID: "x@pve!y", TokenSecret: "wrong", CertFingerprint: fingerprint(t, srv)})
	_, err := c.Version(context.Background())
	if reconcile.ReasonOf(err) != "TokenInvalid" {
		t.Fatalf("got %v", err)
	}
}

func fingerprint(t *testing.T, srv *fakepve.Server) string {
	t.Helper()
	return fpOf(srv.Certificate().Certificate[0])
}

// Fact: clone takes the clone lock; the clone task runs under the source
// VMID, so the new VMID is recognised as in progress by its lock (04 §4.1).
func TestCloneLockAndTaskID(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	srv.AddVM(fakepve.VM{VMID: 990, Name: "tpl", Template: true, Config: map[string]string{"scsi0": "local:990/base-990-disk-0.qcow2,size=2G"}})
	if err := c.CreatePool(ctx, "claudam-gw"); err != nil {
		t.Fatal(err)
	}
	srv.HoldTasks("qmclone:.*")
	upid, err := c.Clone(ctx, 990, 1107, "claudam-gw-aB3xQ9", "claudam:tenant=aB3xQ9;role=gw;inc=1", "claudam-gw", "local")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(upid, ":qmclone:990:") {
		t.Fatalf("clone task id: %s", upid)
	}
	cfg, ok, err := c.VMConfig(ctx, 1107)
	if err != nil || !ok || cfg["lock"] != "clone" || cfg["description"] == "" {
		t.Fatalf("cfg %v %v %v", cfg, ok, err)
	}
	busy, _ := c.InProgress(ctx, 1107, cfg)
	if !busy {
		t.Fatal("locked VM not in progress")
	}
	// writes to a locked VM are InProgress, not failures
	err = c.SetConfig(ctx, 1107, pve.Params{"memory": 1024})
	if reconcile.ClassOf(err) != reconcile.ClassInProgress {
		t.Fatalf("locked write: %v", err)
	}
	srv.ReleaseTasks("qmclone:.*")
	if st := wait(t, c, upid); st != "OK" {
		t.Fatal(st)
	}
	cfg, _, _ = c.VMConfig(ctx, 1107)
	if cfg["lock"] != "" || !strings.HasPrefix(cfg["scsi0"], "local:1107/vm-1107-disk-0") {
		t.Fatalf("after clone: %v", cfg)
	}
	// clone parameters outside the schema are rejected
	if err := c.Post(ctx, c.N("/qemu/990/clone"), pve.Params{"newid": 1108, "bogus": 1}, nil); pve.StatusOf(err) != 400 {
		t.Fatalf("unknown clone param: %v", err)
	}
}

// Fact: explicit zeros reach PVE (balloon=0, onboot=0, allow-ksm=0, ciupgrade=0).
func TestExplicitZeros(t *testing.T) {
	srv, c := setup(t)
	srv.AddVM(fakepve.VM{VMID: 1207})
	if err := c.SetConfig(context.Background(), 1207, pve.Params{"balloon": 0, "onboot": 0, "allow-ksm": 0, "ciupgrade": 0}); err != nil {
		t.Fatal(err)
	}
	vm, _ := srv.GetVM(1207)
	for _, k := range []string{"balloon", "onboot", "allow-ksm", "ciupgrade"} {
		if vm.Config[k] != "0" {
			t.Fatalf("%s = %q", k, vm.Config[k])
		}
	}
}

// Fact: a $6$ hash given as cipassword is stored unchanged.
func TestCipasswordHashKept(t *testing.T) {
	srv, c := setup(t)
	srv.AddVM(fakepve.VM{VMID: 1207})
	h := "$6$abc$def"
	_ = c.SetConfig(context.Background(), 1207, pve.Params{"cipassword": h})
	vm, _ := srv.GetVM(1207)
	if vm.Config["cipassword"] != h {
		t.Fatal(vm.Config["cipassword"])
	}
}

// Facts: SDN lock fails with foreign pending changes; apply's task finishing
// does not mean the node reloaded; a VM on an unapplied VNet cannot start;
// deleting a VNet does not check attached NICs.
func TestSDNFacts(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	tok, err := c.SDNLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SDNCreate(ctx, "zones", pve.Params{"zone": "claudam", "type": "simple"}, tok); err != nil {
		t.Fatal(err)
	}
	if err := c.SDNCreate(ctx, "vnets", pve.Params{"vnet": "tnaB3xQ9", "zone": "claudam", "alias": "claudam:tenant=aB3xQ9"}, tok); err != nil {
		t.Fatal(err)
	}
	if err := c.SDNCreate(ctx, "vnets", pve.Params{"vnet": "toolongname", "zone": "claudam"}, tok); pve.StatusOf(err) != 400 {
		t.Fatalf("long vnet name: %v", err)
	}
	// VM on the not yet applied VNet cannot start
	srv.AddVM(fakepve.VM{VMID: 1107, Config: map[string]string{"net0": "virtio,bridge=tnaB3xQ9"}})
	up, _ := c.Start(ctx, 1107)
	if st := wait(t, c, up); !strings.Contains(st, "bridge") {
		t.Fatalf("start on unapplied vnet: %s", st)
	}
	since := time.Now().Unix() - 1
	upid, err := c.SDNApply(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if st := wait(t, c, upid); st != "OK" {
		t.Fatal(st)
	}
	reloads, _ := c.Tasks(ctx, "", "", "srvreload", since)
	if len(reloads) != 1 {
		t.Fatalf("node reload tasks: %+v", reloads)
	}
	wait(t, c, reloads[0].UPID)
	br, _ := c.Bridges(ctx)
	if _, ok := br["tnaB3xQ9"]; !ok {
		t.Fatalf("bridge missing: %v", br)
	}
	// foreign pending change blocks the lock
	srv.AddForeignPendingVNet("other1")
	if _, err := c.SDNLock(ctx); err == nil || !strings.Contains(pve.MessageOf(err), "pending") {
		t.Fatalf("lock with foreign pending: %v", err)
	}
	// delete without NIC check
	tok, err = c.SDNLock(ctx)
	_ = tok
	if err == nil {
		t.Fatal("lock should still fail")
	}
}

func TestInterfacesNewApplied(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	srv.SetInterfacesNew(true)
	tok, _ := c.SDNLock(ctx)
	_ = c.SDNCreate(ctx, "zones", pve.Params{"zone": "claudam", "type": "simple"}, tok)
	upid, _ := c.SDNApply(ctx, tok)
	wait(t, c, upid)
	srv.WaitIdle(time.Second)
	if !srv.UplinkReplaced() {
		t.Fatal("pending interfaces.new should have been put into effect by the reload")
	}
}

// Fact: upload and download only accept iso, vztmpl, import; import file
// names need a disk image suffix.
func TestStorageContentRules(t *testing.T) {
	_, c := setup(t)
	ctx := context.Background()
	if _, err := c.DownloadURL(ctx, "local", pve.Params{"url": "https://x/y", "content": "images", "filename": "a.qcow2"}); pve.StatusOf(err) != 400 {
		t.Fatalf("images content: %v", err)
	}
	if _, err := c.DownloadURL(ctx, "local", pve.Params{"url": "https://x/y", "content": "import", "filename": "a.img2"}); pve.StatusOf(err) != 400 {
		t.Fatalf("bad import name: %v", err)
	}
	upid, err := c.DownloadURL(ctx, "local", pve.Params{"url": "https://x/y", "content": "import", "filename": "a.qcow2", "checksum": "abc", "checksum-algorithm": "sha256"})
	if err != nil {
		t.Fatal(err)
	}
	if st := wait(t, c, upid); st != "OK" {
		t.Fatal(st)
	}
}

// Fact: exec input-data is limited to 64 KiB; the Guest Agent answers only
// after boot.
func TestGuestAgent(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	srv.GuestReadyDelay = 100 * time.Millisecond
	srv.Guest = func(vmid int, cmd []string, in []byte) fakepve.GuestResult {
		return fakepve.GuestResult{Exit: 0, Stdout: strings.Join(cmd, " ") + ":" + string(in)}
	}
	srv.AddVM(fakepve.VM{VMID: 1107, Config: map[string]string{"agent": "1"}})
	up, _ := c.Start(ctx, 1107)
	wait(t, c, up)
	if err := c.GuestPing(ctx, 1107); err == nil {
		t.Fatal("agent answered before ready")
	}
	clk := reconcile.NewRealClock()
	if err := c.WaitGuest(ctx, clk, 1107, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	st, err := c.Exec(ctx, clk, 1107, []string{"/usr/local/sbin/claudam-gw", "status"}, []byte("in"), time.Second, 1024)
	if err != nil || st.Stdout != "/usr/local/sbin/claudam-gw status:in" {
		t.Fatalf("%+v %v", st, err)
	}
	big := make([]byte, 64*1024+1)
	if _, err := c.GuestExec(ctx, 1107, []string{"x"}, big); pve.StatusOf(err) != 400 {
		t.Fatalf("oversized input: %v", err)
	}
	// Fact: past ASCII, input-data reaches the guest changed or fails the
	// call (07 §2.1). The fake does the same; the client refuses such input
	// before sending anything.
	got := make(chan []byte, 4)
	srv.Guest = func(_ int, _ []string, in []byte) fakepve.GuestResult { got <- in; return fakepve.GuestResult{} }
	var out map[string]any
	if err := c.Post(ctx, c.N("/qemu/%d/agent/exec", 1107), pve.Params{"command": []string{"x"}, "input-data": "a§b"}, &out); err != nil {
		t.Fatal(err)
	}
	if in := <-got; !bytes.Equal(in, []byte{'a', 0xa7, 'b'}) {
		t.Fatalf("Latin-1 range reached the guest as %q", in)
	}
	if err := c.Post(ctx, c.N("/qemu/%d/agent/exec", 1107), pve.Params{"command": []string{"x"}, "input-data": "中"}, &out); pve.StatusOf(err) != 500 {
		t.Fatalf("wide character: %v", err)
	}
	for _, in := range []string{"# 04 §7.3\n", "{\"p\":\"中\"}"} {
		if _, err := c.GuestExec(ctx, 1107, []string{"x"}, []byte(in)); err == nil || pve.StatusOf(err) != 0 {
			t.Fatalf("non-ASCII input %q: %v", in, err)
		}
	}
	select {
	case in := <-got:
		t.Fatalf("refused input reached the guest: %q", in)
	default:
	}
	srv.Guest = func(int, []string, []byte) fakepve.GuestResult { return fakepve.GuestResult{Hang: true} }
	if _, err := c.Exec(ctx, clk, 1107, []string{"x"}, nil, 100*time.Millisecond, 0); reconcile.ReasonOf(err) != "GuestTimeout" {
		t.Fatalf("hard timeout: %v", err)
	}
}

func TestUnreachableIsGlobal(t *testing.T) {
	srv, c := setup(t)
	srv.SetUnreachable(true)
	_, err := c.ListVMs(context.Background())
	if reconcile.ClassOf(err) != reconcile.ClassGlobal {
		t.Fatalf("got %v", err)
	}
	srv.SetUnreachable(false)
	srv.SetReadOnlyFS(true)
	srv.AddVM(fakepve.VM{VMID: 1207})
	err = c.SetConfig(context.Background(), 1207, pve.Params{"memory": 1})
	if reconcile.ReasonOf(err) != "ConfigFSReadOnly" {
		t.Fatalf("got %v", err)
	}
}

func TestDestroyKeepsUnrelated(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	srv.AddVM(fakepve.VM{VMID: 1207, Config: map[string]string{"scsi0": "local:1207/vm-1207-disk-0.qcow2,size=40G"}})
	srv.AddVolume("local", fakepve.Volume{VolID: "local:1207/vm-1207-disk-0.qcow2", VMID: 1207, Size: 40 << 30, Content: "images"})
	srv.AddVolume("local", fakepve.Volume{VolID: "local:500/vm-500-disk-0.qcow2", VMID: 500, Size: 1 << 30, Content: "images"})
	upid, err := c.Destroy(ctx, 1207)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, c, upid)
	vols, _ := c.StorageContent(ctx, "local", 1207, "")
	if len(vols) != 0 {
		t.Fatalf("leftover volumes %v", vols)
	}
	if v := srv.Volumes("local"); len(v) != 1 {
		t.Fatalf("unrelated volume touched: %v", v)
	}
	// unknown delete parameters are rejected
	srv.AddVM(fakepve.VM{VMID: 1208})
	if err := c.Delete(ctx, c.N("/qemu/1208"), map[string][]string{"bogus": {"1"}}, nil); pve.StatusOf(err) != 400 {
		t.Fatalf("bogus delete param: %v", err)
	}
}

// Fact (07 §2.1, §2.10): pveproxy reads only content and the checksum
// pair ahead of the file part; the name goes in the file part alone. A
// "filename" form field, as go-proxmox's UploadWithName sends, gets a bare
// 400 with an empty body.
func TestUploadAsPveproxyReadsIt(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	upid, err := c.Upload(ctx, "local", "iso", "claudam-tpl-19000.iso", []byte("ISO"))
	if err != nil {
		t.Fatal(err)
	}
	if st := wait(t, c, upid); st != "OK" {
		t.Fatal(st)
	}
	if b, ok := srv.VolumeData("local:iso/claudam-tpl-19000.iso"); !ok || string(b) != "ISO" {
		t.Fatalf("volume: %q %v", b, ok)
	}

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("content", "iso")
	_ = w.WriteField("filename", "x.iso")
	fw, _ := w.CreateFormFile("filename", "x.iso")
	_, _ = fw.Write([]byte("ISO"))
	_ = w.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL()+"/api2/json/nodes/pve01/storage/local/upload", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "PVEAPIToken=claudam-agent@pve!agent=s3cret")
	hc := http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // test server
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 400 || len(got) != 0 {
		t.Fatalf("filename field: %s %q", resp.Status, got)
	}
}
