package apapi

import "fmt"

// Paths and names fixed by the access point template (04 §14.8, §14.9).
const (
	// Bin is where the template installs claudam-ap; LegacyBin is where
	// recipe 1 installed it, as ccap.
	Bin       = "/usr/local/sbin/claudam-ap"
	LegacyBin = "/usr/local/sbin/ccap"
	// TenantGroup is the primary group of every tenant system account.
	TenantGroup = "claudamtenant"
)

// SSHDCommonConf is common.conf, the part every group's sshd includes
// (04 §14.8). It holds no host key and no listen address: those are per
// group. PerSourcePenalties stays at its default (on since OpenSSH 9.8).
// UnusedConnectionTimeout closes connections that authenticate but open
// no channel (ssh -N): MaxStartups and the session limit do not count
// them (07 §6.5).
// The template recipe checks this exact text with sshd -t (04 §14.9).
func SSHDCommonConf() []byte {
	return []byte(`# Written by claudam-ap apply. Do not edit.
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
AuthorizedKeysFile /etc/claudam-ap/keys/%u
AllowGroups ` + TenantGroup + `
ForceCommand ` + Bin + ` connect
DisableForwarding yes
PermitTunnel no
PermitUserRC no
PermitUserEnvironment no
X11Forwarding no
MaxAuthTries 3
LoginGraceTime 20
ClientAliveInterval 30
ClientAliveCountMax 4
UnusedConnectionTimeout 60
PrintMotd no
`)
}

// SSHDGroupConf is one group's sshd configuration: common.conf plus what
// is the group's own.
func SSHDGroupConf(include, listen, hostKey, user, pidFile string) []byte {
	return fmt.Appendf(nil, "# Written by claudam-ap. Do not edit.\nInclude %s\nListenAddress %s\nHostKey %s\nAllowUsers %s\nPidFile %s\nMaxStartups 4:50:10\n",
		include, listen, hostKey, user, pidFile)
}
