package resources_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"claudam/internal/resources"
)

// status.failed.message (02 §4.2): first line, secrets replaced, at most
// 300 bytes cut on a UTF-8 boundary.
func TestFailedMessage(t *testing.T) {
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\nQyNTUxOQAAACBfixturefixture\n-----END OPENSSH PRIVATE KEY-----\n"
	for _, c := range []struct {
		name, in string
		secrets  []string
		want     string
	}{
		{"first line", "  SDN apply: refused\nsecond line", nil, "SDN apply: refused"},
		{"password", "auth u1:p4ss-word failed", []string{"u1", "p4ss-word"}, "auth ***:*** failed"},
		{"longer first", "pw=abcdef", []string{"abc", "abcdef"}, "pw=***"},
		{"empty secret ignored", "nothing here", []string{""}, "nothing here"},
		{"whole key", "refused: " + key, []string{key}, "refused: ***"},
		{"trimmed key", "refused: " + strings.TrimSpace(key) + " end", []string{key}, "refused: *** end"},
		{"escaped key", "refused: " + strings.ReplaceAll(key, "\n", `\n`), []string{key}, `refused: -----BEGIN OPENSSH PRIVATE KEY-----\n***\n***\n-----END OPENSSH PRIVATE KEY-----\n`},
		{"key line on line one", "bad line QyNTUxOQAAACBfixturefixture", []string{key}, "bad line ***"},
		{"secret across the cut", strings.Repeat("a", 295) + "SECRET9", []string{"SECRET9"}, strings.Repeat("a", 295) + "***"},
	} {
		if got := resources.FailedMessage(c.in, c.secrets...); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	long := strings.Repeat("é", 200) // 400 bytes
	got := resources.FailedMessage(long)
	if len(got) > resources.FailedMessageMax || !utf8.ValidString(got) || len(got) != 300 {
		t.Fatalf("len %d valid %v", len(got), utf8.ValidString(got))
	}
	odd := "x" + long
	got = resources.FailedMessage(odd)
	if len(got) != 299 || !utf8.ValidString(got) {
		t.Fatalf("odd: len %d valid %v", len(got), utf8.ValidString(got))
	}
	s := []string{"b", "aaa"}
	resources.FailedMessage("x", s...)
	if s[0] != "b" {
		t.Fatal("caller's slice reordered")
	}
}
