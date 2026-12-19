package app

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The two Host lists are trimmed; the session limits are Go durations with
// the defaults of 03 §5; external checks default to on.
func TestConfigFromEnv(t *testing.T) {
	t.Setenv("CLAUDAM_DATABASE_URL", "postgres://claudam@db/claudam")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.LocalHosts, []string{"127.0.0.1:7080", "localhost:7080"}) || len(c.PublicHosts) != 0 {
		t.Fatalf("default hosts %q %q", c.LocalHosts, c.PublicHosts)
	}
	if c.SessionIdle != 30*time.Minute || c.SessionMax != 12*time.Hour || c.ReadSessionIdle != 168*time.Hour || c.ReadSessionMax != 720*time.Hour {
		t.Fatalf("defaults %v %v %v %v", c.SessionIdle, c.SessionMax, c.ReadSessionIdle, c.ReadSessionMax)
	}
	if c.ExternalChecksOff {
		t.Fatal("external checks off by default")
	}

	t.Setenv("CLAUDAM_LOCAL_HOSTS", " 127.0.0.1:7080 , localhost:7080,, ")
	t.Setenv("CLAUDAM_PUBLIC_HOSTS", " claudam.localhost:7088 ,")
	t.Setenv("CLAUDAM_SESSION_IDLE", "12h")
	t.Setenv("CLAUDAM_SESSION_MAX", "48h")
	t.Setenv("CLAUDAM_READ_SESSION_IDLE", "1h")
	t.Setenv("CLAUDAM_READ_SESSION_MAX", "2h")
	t.Setenv("CLAUDAM_EXTERNAL_CHECKS", "off")
	if c, err = FromEnv(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.LocalHosts, []string{"127.0.0.1:7080", "localhost:7080"}) || !slices.Equal(c.PublicHosts, []string{"claudam.localhost:7088"}) {
		t.Fatalf("hosts %q %q", c.LocalHosts, c.PublicHosts)
	}
	if c.SessionIdle != 12*time.Hour || c.SessionMax != 48*time.Hour || c.ReadSessionIdle != time.Hour || c.ReadSessionMax != 2*time.Hour {
		t.Fatalf("%v %v %v %v", c.SessionIdle, c.SessionMax, c.ReadSessionIdle, c.ReadSessionMax)
	}
	if !c.ExternalChecksOff {
		t.Fatal("CLAUDAM_EXTERNAL_CHECKS=off ignored")
	}
	t.Setenv("CLAUDAM_EXTERNAL_CHECKS", "on")
	if c, err = FromEnv(); err != nil || c.ExternalChecksOff {
		t.Fatalf("on: %v %v", c.ExternalChecksOff, err)
	}
	for _, bad := range []string{"OFF", "no", "0", "false"} {
		t.Setenv("CLAUDAM_EXTERNAL_CHECKS", bad)
		if _, err := FromEnv(); err == nil {
			t.Fatalf("CLAUDAM_EXTERNAL_CHECKS=%s accepted", bad)
		}
	}
	t.Setenv("CLAUDAM_EXTERNAL_CHECKS", "")
	for _, k := range []string{"CLAUDAM_SESSION_IDLE", "CLAUDAM_READ_SESSION_MAX"} {
		for _, bad := range []string{"7", "0s", "-1h", "a week"} {
			t.Setenv(k, bad)
			if _, err := FromEnv(); err == nil {
				t.Fatalf("%s=%s accepted", k, bad)
			}
		}
		t.Setenv(k, "")
	}

	// A name in both classes stops the start (03 §4.1), case aside.
	t.Setenv("CLAUDAM_PUBLIC_HOSTS", "claudam.localhost:7088,LOCALHOST:7080")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("a name in both lists: %v", err)
	}
}

// CLAUDAM_ALLOWED_HOSTS is no longer read: set at all, even empty, it
// stops the start and names the two lists that replace it (03 §5).
func TestConfigRefusesAllowedHosts(t *testing.T) {
	t.Setenv("CLAUDAM_DATABASE_URL", "postgres://claudam@db/claudam")
	for _, v := range []string{"127.0.0.1:7080,claudam.localhost:7088", ""} {
		t.Setenv("CLAUDAM_ALLOWED_HOSTS", v)
		_, err := FromEnv()
		if err == nil || !strings.Contains(err.Error(), "CLAUDAM_LOCAL_HOSTS") || !strings.Contains(err.Error(), "CLAUDAM_PUBLIC_HOSTS") {
			t.Fatalf("%q: %v", v, err)
		}
	}
}

// A variable from before the rename to claudam stops the start and names
// the new one (08 rule 3.5).
func TestConfigRefusesLegacyEnv(t *testing.T) {
	t.Setenv("CLAUDAM_DATABASE_URL", "postgres://claudam@db/claudam")
	t.Setenv("CC_SESSION_IDLE", "1h")
	_, err := FromEnv()
	if err == nil || !strings.Contains(err.Error(), "CC_SESSION_IDLE") || !strings.Contains(err.Error(), "CLAUDAM_SESSION_IDLE") {
		t.Fatalf("got %v", err)
	}
	t.Setenv("CC_SESSION_IDLE", "")
	t.Setenv("CC_ALLOWED_HOSTS", "127.0.0.1:7080")
	_, err = FromEnv()
	if err == nil || !strings.Contains(err.Error(), "CC_ALLOWED_HOSTS") || !strings.Contains(err.Error(), "CLAUDAM_LOCAL_HOSTS") {
		t.Fatalf("got %v", err)
	}
}
