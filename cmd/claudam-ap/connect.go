package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"claudam/internal/core"
)

const msgInteractiveOnly = "this access point provides an interactive terminal only"

var (
	sshClientRe = regexp.MustCompile(`^[0-9A-Fa-f.:]{1,45} [0-9]{1,5} [0-9]{1,5}$`)
	termRe      = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
)

// connect is `claudam-ap connect` (04 §14.8): sshd's forced command, run as the
// account that logged in. It never returns on success: the OpenSSH client
// replaces it.
func connect(_ context.Context, e *env) int {
	refuse := func(msg string) int {
		fmt.Fprintln(e.stderr, msg)
		return 1
	}
	// 1. The account name is the tenant id.
	uid := e.getuid()
	var id string
	for n, u := range tenantUsers(e) {
		if u.uid == uid && core.ValidTenantID(n) {
			id = n
		}
	}
	if id == "" || uid == 0 {
		return refuse("claudam-ap connect: not a tenant account")
	}
	// 2. A command, even an empty one (scp, sftp, `ssh host ''`), is refused.
	if _, ok := e.lookupEnv("SSH_ORIGINAL_COMMAND"); ok {
		return refuse(msgInteractiveOnly)
	}
	relay, err := readRelay(e, id)
	if err != nil {
		return refuse("claudam-ap connect: this account is not set up")
	}
	// 3. At most MaxSessions sessions: one ssh client per session.
	n := 0
	for _, p := range procs(e) {
		if p.uid == uid && p.comm == "ssh" {
			n++
		}
	}
	if n >= MaxSessions {
		return refuse(fmt.Sprintf("claudam-ap connect: this account already has %d sessions", n))
	}
	tty := false
	if v, ok := e.lookupEnv("SSH_TTY"); ok && v != "" {
		tty = true
	}
	from := "-"
	if v, ok := e.lookupEnv("SSH_CLIENT"); ok && sshClientRe.MatchString(v) {
		f := strings.Fields(v)
		from = f[0] + " port " + f[1]
	}
	e.syslog(fmt.Sprintf("login tenant=%s from=%s relay=%s tty=%t", id, from, relay, tty))

	// 4. Replace this process with the OpenSSH client.
	home := filesOf(id).home
	argv := []string{"ssh", "-F", "/dev/null", "-e", "none", "-i", filesOf(id).platform,
		"-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + filesOf(id).known, "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "HostKeyAlias=claudam-work", "-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "ClearAllForwardings=yes",
		"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no",
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=30", "-q",
		"-p", strconv.Itoa(int(relay.Port()))}
	if tty {
		argv = append(argv, "-tt")
	} else {
		argv = append(argv, "-T")
	}
	argv = append(argv, "root@"+relay.Addr().String())
	envv := []string{"PATH=/usr/bin:/bin", "HOME=" + home, "USER=" + id, "LOGNAME=" + id}
	if v, ok := e.lookupEnv("TERM"); ok && termRe.MatchString(v) {
		envv = append(envv, "TERM="+v)
	}
	if err = e.exec(SSHBin, argv, envv); err == nil {
		err = errors.New("exec returned")
	}
	return refuse("claudam-ap connect: starting ssh failed: " + err.Error())
}
