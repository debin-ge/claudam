package core

import "testing"

func TestAccessPortRange(t *testing.T) {
	lo, hi := AccessPortRange(AccessBasePortDefault)
	if lo != 20001 || hi != 20240 {
		t.Fatalf("default range %d:%d", lo, hi)
	}
	if s := AccessPortSpan(AccessBasePortDefault); s != "20001:20240" {
		t.Fatalf("span %q", s)
	}
	if p := AccessPort(20000, 7); p != 20007 {
		t.Fatalf("slot 7 port %d", p)
	}
	for _, slot := range []int{MinSlot, 100, MaxSlot} {
		p := AccessPort(30000, slot)
		if s, ok := AccessSlotOf(30000, p); !ok || s != slot {
			t.Fatalf("slot %d -> port %d -> %d %v", slot, p, s, ok)
		}
	}
	for _, p := range []int{30000, 30241, 0, 20007} {
		if _, ok := AccessSlotOf(30000, p); ok {
			t.Fatalf("port %d mapped to a slot", p)
		}
	}
}

func TestAccessPortPanicsOutOfRange(t *testing.T) {
	for _, slot := range []int{0, 241, -1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("slot %d did not panic", slot)
				}
			}()
			AccessPort(20000, slot)
		}()
	}
}

func TestCheckAccessBasePort(t *testing.T) {
	ok := []int{
		AccessBasePortDefault,
		1023,        // 1024:1263, lowest allowed
		32767 - 240, // 32528:32767, highest allowed
		2222,        // 2223:2462, starts right after the relay port
		2222 - 241,  // 1982:2221, ends right before it
		9443,        // 9444:9683
		8006 - 241,  // 7766:8005
	}
	for _, b := range ok {
		if err := CheckAccessBasePort(b); err != nil {
			t.Errorf("basePort %d rejected: %v", b, err)
		}
	}
	bad := []int{
		1022,        // starts at 1023
		0,           // 1:240, contains 22 and 111
		32767 - 239, // ends at 32768
		65000,
		-300,
	}
	for _, p := range AccessReservedPorts {
		bad = append(bad, p-MinSlot, p-MaxSlot, p-120) // reserved port first, last, middle
	}
	for _, b := range bad {
		if err := CheckAccessBasePort(b); err == nil {
			t.Errorf("basePort %d (range %s) accepted", b, AccessPortSpan(b))
		}
	}
}

func TestAccessNames(t *testing.T) {
	if PlatformKeySecretName("aB3xQ9") != "platkey-aB3xQ9" || AccessHostKeySecretName("aB3xQ9") != "aphost-aB3xQ9" {
		t.Fatal("secret names")
	}
	if AccessPointName(1) != "ap-1" || AccessPointName(42) != "ap-42" {
		t.Fatal("resource names")
	}
	for _, n := range []string{"ap-1", "ap-42", "ap-123456789"} {
		if !ValidAccessPointName(n) {
			t.Errorf("%q rejected", n)
		}
	}
	for _, n := range []string{"ap-0", "ap-01", "ap-", "ap-1x", "AP-1", "ap-1234567890", "ap-2026.12.1", "pve01"} {
		if ValidAccessPointName(n) {
			t.Errorf("%q accepted", n)
		}
	}
	if AccessPointAddress(1) != "10.221.1.2/24" || AccessPointAddress(42) != "10.221.42.2/24" {
		t.Fatal("address")
	}
}
