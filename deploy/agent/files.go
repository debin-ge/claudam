// Package agentfiles embeds the systemd units and the two rollback scripts
// that the enroller installs on each host (04 §1, §2). They are replaced
// over SSH, never through the agent upgrade channel.
package agentfiles

import "embed"

// FS holds the files of this directory that go to the host.
//
//go:embed fw-rollback.sh agent-rollback.sh claudam-agent.service claudam-agent-rollback.service claudam-fw-guard.service
var FS embed.FS

// File is one file to install.
type File struct {
	Name string // in FS
	Path string // on the host
	Mode string // octal, for chmod
}

// Files is the install list.
var Files = []File{
	{"fw-rollback.sh", "/usr/local/lib/claudam-agent/fw-rollback.sh", "0755"},
	{"agent-rollback.sh", "/usr/local/lib/claudam-agent/agent-rollback.sh", "0755"},
	{"claudam-agent.service", "/etc/systemd/system/claudam-agent.service", "0644"},
	{"claudam-agent-rollback.service", "/etc/systemd/system/claudam-agent-rollback.service", "0644"},
	{"claudam-fw-guard.service", "/etc/systemd/system/claudam-fw-guard.service", "0644"},
}
