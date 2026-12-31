package vmconf

import (
	"testing"
)

func TestReconfigurationPreservesFirstRecognizedMAC(t *testing.T) {
	const mac = "02:00:00:AA:BB:CC"
	for _, input := range []string{
		"virtio=02:00:00:aa:bb:cc,bridge=old",
		"bridge=old, e1000=02:00:00:aa:bb:cc,macaddr=02:00:00:00:00:01",
		"virtio=bad, macaddr=02:00:00:aa:bb:cc",
	} {
		if got := NetMAC(input); got != mac {
			t.Errorf("NetMAC(%q) = %q", input, got)
		}
		if got := NetValue(input, "vmbr1", true); got != "virtio="+mac+",bridge=vmbr1,firewall=1" {
			t.Errorf("rebuilt NIC = %q", got)
		}
	}
	for _, input := range []string{"", "virtio=bad", "bridge=" + mac, "virtio=" + mac + ":00"} {
		if NetMAC(input) != "" || NetValue(input, "vmbr1", false) != "virtio,bridge=vmbr1,firewall=0" {
			t.Errorf("unexpected MAC from %q", input)
		}
	}
}
