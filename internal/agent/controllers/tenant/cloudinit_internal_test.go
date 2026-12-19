package tenant

import (
	"os"
	"strings"
	"testing"

	"claudam/internal/reconcile"
)

// 04 §7.2: which `cloud-init status --wait --long --format json` results
// count as done. The fixture is the clone's real output on pve01
// (R6, 07 §2.11), with the progress dots --wait prints in front.
func TestCloudInitDone(t *testing.T) {
	r6, err := os.ReadFile("testdata/cloud-init-status-r6.json")
	if err != nil {
		t.Fatal(err)
	}
	swap := func(old, new string) []byte { return []byte(strings.Replace(string(r6), old, new, 1)) }
	cases := []struct {
		name string
		exit int
		out  []byte
		ok   bool
		msg  string
	}{
		{"exit 0", 0, []byte("status: done\n"), true, ""},
		{"R6: only DEPRECATED", 2, r6, true, ""},
		{"a WARNING too", 2, swap(`"init-local": {
    "errors": [],
    "finished": 6.55,
    "recoverable_errors": {}`, `"init-local": {
    "errors": [],
    "finished": 6.55,
    "recoverable_errors": {"WARNING": ["Failed to write /root/.ssh/authorized_keys"]}`), false, "recoverable errors WARNING"},
		{"errors in a stage", 2, swap(`"modules-config": {
    "errors": []`, `"modules-config": {
    "errors": ["boom"]`), false, "errors reported"},
		{"top-level errors", 2, swap(`"errors": [],
  "extended_status"`, `"errors": ["boom"],
  "extended_status"`), false, "errors reported"},
		{"not done", 2, swap(`"status": "done"`, `"status": "running"`), false, "status running"},
		{"no JSON", 2, []byte("....status: done\n"), false, "no JSON status"},
		{"broken JSON", 2, []byte("..{\"status\": "), false, "unreadable JSON status"},
		{"exit 1", 1, []byte("status: error\n"), false, "exited 1: status: error"},
	}
	for _, c := range cases {
		err := cloudInitDone(c.exit, c.out)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if err == nil {
			continue
		}
		if reconcile.ReasonOf(err) != "StartFailed" || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v (reason %s)", c.name, err, reconcile.ReasonOf(err))
		}
		if strings.Contains(err.Error(), "authorized_keys") || strings.Contains(err.Error(), "boom") {
			t.Errorf("%s: entries leaked into the message: %v", c.name, err)
		}
	}
}
