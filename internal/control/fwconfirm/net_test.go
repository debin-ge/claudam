package fwconfirm

import (
	"context"
	"net"
	"testing"
	"time"
)

// canary serves one greeting line to every connection.
func canary(t *testing.T, greeting string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(greeting))
			c.Close()
		}
	}()
	return ln.Addr().String()
}

// The canary greets with the new name, or with the old one from an agent
// of schema revision 3 and below (03 §2.6); anything else is not the canary.
func TestDialCanaryGreeting(t *testing.T) {
	for _, tc := range []struct {
		greeting string
		want     bool
	}{
		{"claudam-canary metal-a\n", true},
		{"cc-canary metal-a\n", true},
		{"claudam-canary metal-b\n", false},
		{"cc-canary metal-b\n", false},
		{"other-canary metal-a\n", false},
		{"claudam-canary metal-a", false},
	} {
		ok, err := DialCanary(context.Background(), canary(t, tc.greeting), "metal-a", 2*time.Second)
		if err != nil || ok != tc.want {
			t.Errorf("greeting %q: got %v %v, want %v", tc.greeting, ok, err, tc.want)
		}
	}
}
