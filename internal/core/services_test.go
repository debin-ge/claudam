package core

import (
	"strings"
	"testing"
)

func TestServiceHostRoundTrip(t *testing.T) {
	const domain = "claudam.example"
	for _, id := range []string{"aB3xQ9", "LLLLLL", "iiiiii", "222222", "zZ9yX8"} {
		for _, port := range []int{1024, 3456, 9999, 10000, 65535} {
			host := ServiceHost(id, port, domain)
			for _, h := range []string{host, strings.ToUpper(host), host + ":443", host + ":80"} {
				key, p, ok := ParseServiceHost(h, domain)
				if !ok || key != IDKey(id) || p != port {
					t.Errorf("%s: %q %d %v", h, key, p, ok)
				}
			}
		}
	}
	if got := ServiceHost("aB3xQ9", 3456, domain); got != "ab3xq93456.claudam.example" {
		t.Fatal(got)
	}
	// Every id the platform can issue has a name that parses.
	for _, c := range IDAlphabet {
		id := strings.Repeat(string(c), IDLength)
		if _, _, ok := ParseServiceHost(ServiceHost(id, 3456, domain), domain); !ok {
			t.Errorf("%s has no usable name", id)
		}
	}
}

func TestParseServiceHostRejects(t *testing.T) {
	const domain = "claudam.example"
	for name, host := range map[string]string{
		"empty":            "",
		"the domain":       "claudam.example",
		"no label":         ".claudam.example",
		"no port":          "ab3xq9.claudam.example",
		"short id":         "ab3xq3456.claudam.example",
		"long id":          "ab3xq9z3456.claudam.example",
		"id with 0":        "ab3xq03456.claudam.example",
		"id with 1":        "ab3xq13456.claudam.example",
		"id with o":        "ab3xqo3456.claudam.example",
		"id with a dash":   "ab3-q93456.claudam.example",
		"leading zero":     "ab3xq903456.claudam.example",
		"1023":             "ab3xq91023.claudam.example",
		"three digits":     "ab3xq9999.claudam.example",
		"65536":            "ab3xq965536.claudam.example",
		"six digits":       "ab3xq9123456.claudam.example",
		"one level more":   "x.ab3xq93456.claudam.example",
		"another domain":   "ab3xq93456.claudam.test",
		"longer domain":    "ab3xq93456.claudam.example.test",
		"domain suffix":    "ab3xq93456.xclaudam.example",
		"trailing dot":     "ab3xq93456.claudam.example.",
		"no domain":        "ab3xq93456",
		"bad port number":  "ab3xq93456.claudam.example:x",
		"empty port":       "ab3xq93456.claudam.example:",
		"port 0":           "ab3xq93456.claudam.example:0",
		"port too high":    "ab3xq93456.claudam.example:65536",
		"two ports":        "ab3xq93456.claudam.example:443:80",
		"space":            " ab3xq93456.claudam.example",
		"line break":       "ab3xq93456.claudam.example\n",
		"slash":            "ab3xq93456.claudam.example/x",
		"unicode digit":    "ab3xq9345６.claudam.example",
		"kelvin sign as k": "ab3xq\u212a3456.claudam.example",
	} {
		if key, port, ok := ParseServiceHost(host, domain); ok {
			t.Errorf("%s: %q read as %s %d", name, host, key, port)
		}
	}
	if _, _, ok := ParseServiceHost("ab3xq93456.", ""); ok {
		t.Error("a name parsed with no domain set")
	}
}

func TestCheckServicePorts(t *testing.T) {
	for _, ok := range [][]int{nil, {1024}, {65535}, {8080, 3456}, {7892}, {}, {1024, 1025, 1026, 1027, 1028, 1029, 1030, 1031}} {
		if i, why := CheckServicePorts(ok); why != "" {
			t.Errorf("%v: [%d] %s", ok, i, why)
		}
	}
	for _, c := range []struct {
		ports []int
		at    int
	}{
		{[]int{0}, 0}, {[]int{1023}, 0}, {[]int{3456, 65536}, 1}, {[]int{3456, 8080, 3456}, 2},
		{[]int{1080}, 0}, {[]int{2222}, 0}, {[]int{5353}, 0}, {[]int{7890}, 0}, {[]int{7891}, 0},
		{[]int{1024, 1025, 1026, 1027, 1028, 1029, 1030, 1031, 1032}, 8},
	} {
		if i, why := CheckServicePorts(c.ports); why == "" || i != c.at {
			t.Errorf("%v: [%d] %q, want a reason at %d", c.ports, i, why, c.at)
		}
	}
}
