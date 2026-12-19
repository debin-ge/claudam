// Package vmconf compares and builds PVE VM configuration values for the
// platform's own VMs (04 §5.1, §5.2, §14.1): property strings, NICs that
// keep their MAC, disks that keep their volume and size.
package vmconf

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"claudam/internal/agent/executors/pve"
)

// SplitOpts splits a PVE property string "a,b=c,d=e".
func SplitOpts(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

var macRE = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)

// NetMAC returns the MAC of a netX value "virtio=<MAC>,bridge=...".
func NetMAC(v string) string {
	for _, p := range SplitOpts(v) {
		if k, val, ok := strings.Cut(p, "="); ok && (k == "virtio" || k == "e1000" || k == "macaddr") && macRE.MatchString(val) {
			return strings.ToUpper(val)
		}
	}
	return ""
}

// NetValue is a NIC value keeping an existing MAC; without one PVE
// generates it (qemu-server parse_net, 07 §2.1).
func NetValue(old, bridge string, firewall bool) string {
	model := "virtio"
	if mac := NetMAC(old); mac != "" {
		model = "virtio=" + mac
	}
	fw := "0"
	if firewall {
		fw = "1"
	}
	return model + ",bridge=" + bridge + ",firewall=" + fw
}

// DiskValue rebuilds a disk value from the existing one: same volume and
// size, the baseline options and extra (disk limits).
func DiskValue(old string, extra map[string]string) string {
	parts := SplitOpts(old)
	if len(parts) == 0 {
		return ""
	}
	opts := map[string]string{"discard": "on", "ssd": "1", "iothread": "1"}
	for _, p := range parts[1:] {
		if k, v, ok := strings.Cut(p, "="); ok && k == "size" {
			opts["size"] = v
		}
	}
	for k, v := range extra {
		opts[k] = v
	}
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := parts[0]
	for _, k := range keys {
		out += "," + k + "=" + opts[k]
	}
	return out
}

// NormValue makes two config values comparable: options as a sorted set,
// a NIC's MAC dropped (PVE generates it; 04 §5.1).
func NormValue(key, v string) string {
	parts := SplitOpts(v)
	if strings.HasPrefix(key, "net") && len(parts) > 0 {
		if k, _, ok := strings.Cut(parts[0], "="); ok {
			parts[0] = k
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// BaselineDiff lists the keys whose value differs from want. Keys listed
// in skip (write-only values such as cipassword) are not compared.
func BaselineDiff(cfg map[string]string, want pve.Params, skip ...string) []string {
	var out []string
	for k, v := range want {
		if slices.Contains(skip, k) {
			continue
		}
		if NormValue(k, cfg[k]) != NormValue(k, fmt.Sprint(v)) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
