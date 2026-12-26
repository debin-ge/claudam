// Command claudam-deploy sets up, upgrades and restores the control plane
// on the host from the owner's computer, over SSH (09 §13). Run it from
// the repository's root:
//
//	go run ./cmd/claudam-deploy <command> [flags]
//
// It reads .local/deploy.env (not in git). Every script it runs on the
// host is printed before it runs; secrets go only to the standard input of
// a remote command or through the SSH port forward.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"claudam/internal/deploy"
)

const usage = `usage: claudam-deploy [--config .local/deploy.env] <command> [flags]

  check                                  read-only precheck before the first install (09 §13.6 step 1)
  restore --version V --backup F --recovery-key K
                                         install from a backup and take over: the move (09 §13.6, §3.1)
  install --version V --keys DIR         install with a key directory, no backup (tests only)
  upgrade --version V                    backup, new release, restart (09 §13.7); make host-deploy
  rollback --version V                   back to a kept release (09 §13.7)
  stop                                   stop and disable claudam-control and claudam-web (09 §3.1)
  restart                                restart both (09 §13.3)
  credential --save F                    set the web admin's password and authenticator (09 §13.2)
  credential --otp on|off                turn the login's one-time code on or off (09 §13.2)
  rotate-admin-token                     new admin token on the host and in KEYS (09 §11)
  fetch-backup [--dir D]                 copy the host's backups here (09 §8; default deploy/backups)

  move-admin                             give the web admin the name ADMIN_DOMAIN in deploy.env (09 §16.2)

  The user portal on DOMAIN (09 §16.3, §16.5):
  portal-check [--smtp HOST:PORT]        read-only check: Google and SMTP from the host; once open, the view from outside
  portal-on                              open it; shows USER_CONTACT; registration stays as it is, closed at first
  portal-pilot --emails F                let only the addresses in F register: the restricted trial
  portal-pilot --off                     end the trial
  portal-off                             close it; accounts stay

  Work VM services from outside (09 §15.3, §15.6):
  services-cert                          make the keys and the signing request in KEYS/services (this computer only)
  services-on                            install the certificates and turn the services on
  services-check                         read-only check: DNS, the host's 443 and 80, the way through Cloudflare
  services-off                           turn them off again
`

func main() {
	os.Exit(run())
}

func run() int {
	global := flag.NewFlagSet("claudam-deploy", flag.ContinueOnError)
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	config := global.String("config", ".local/deploy.env", "the deploy.env file")
	if err := global.Parse(os.Args[1:]); err != nil {
		return 2
	}
	if global.NArg() < 1 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cmd, args := global.Arg(0), global.Args()[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	version := fs.String("version", "", "release version (the first 7 characters of the commit)")
	keysDir := fs.String("keys", "", "key directory (install)")
	backupFile := fs.String("backup", "", "backup file (restore)")
	recovery := fs.String("recovery-key", "", "recovery key file (restore); never printed")
	save := fs.String("save", "", "file for the authenticator link (credential)")
	otp := fs.String("otp", "", "on or off: whether the login wants a one-time code (credential)")
	dir := fs.String("dir", "deploy/backups", "where fetch-backup puts the backups")
	emails := fs.String("emails", "", "file with the addresses of the restricted trial, one on each line (portal-pilot); never printed")
	off := fs.Bool("off", false, "end the restricted trial (portal-pilot)")
	smtp := fs.String("smtp", "", "SMTP server to reach from the host, name:port (portal-check)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return 2
	}
	need := func(name, v string) bool {
		if v == "" {
			fmt.Fprintf(os.Stderr, "claudam-deploy %s: --%s is required\n", cmd, name)
			return false
		}
		return true
	}
	var do func(context.Context, *deploy.Deployer) error
	switch cmd {
	case "check":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Check(ctx) }
	case "install":
		if !need("version", *version) || !need("keys", *keysDir) {
			return 2
		}
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Install(ctx, *version, *keysDir) }
	case "restore":
		if !need("version", *version) || !need("backup", *backupFile) || !need("recovery-key", *recovery) {
			return 2
		}
		do = func(ctx context.Context, d *deploy.Deployer) error {
			return d.Restore(ctx, *version, *backupFile, *recovery)
		}
	case "upgrade":
		if !need("version", *version) {
			return 2
		}
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Upgrade(ctx, *version) }
	case "rollback":
		if !need("version", *version) {
			return 2
		}
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Rollback(ctx, *version) }
	case "stop":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Stop(ctx) }
	case "restart":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Restart(ctx) }
	case "credential":
		if *otp != "" {
			if *save != "" || (*otp != "on" && *otp != "off") {
				fmt.Fprintln(os.Stderr, "claudam-deploy credential: --otp takes on or off, and not with --save")
				return 2
			}
			do = func(ctx context.Context, d *deploy.Deployer) error { return d.SetOTP(ctx, *otp == "on") }
			break
		}
		if !need("save", *save) {
			return 2
		}
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.Credential(ctx, *save) }
	case "rotate-admin-token":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.RotateAdminToken(ctx) }
	case "fetch-backup":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.FetchBackup(ctx, *dir) }
	case "move-admin":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.MoveAdmin(ctx) }
	case "portal-check":
		if *smtp != "" {
			if err := deploy.ParseSMTP(*smtp); err != nil {
				fmt.Fprintln(os.Stderr, "claudam-deploy portal-check:", err)
				return 2
			}
		}
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.PortalCheck(ctx, *smtp) }
	case "portal-on":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.PortalOn(ctx) }
	case "portal-off":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.PortalOff(ctx) }
	case "portal-pilot":
		if (*emails == "") == !*off {
			fmt.Fprintln(os.Stderr, "claudam-deploy portal-pilot: either --emails <file> or --off")
			return 2
		}
		if *off {
			do = func(ctx context.Context, d *deploy.Deployer) error { return d.PortalPilotOff(ctx) }
			break
		}
		list, err := os.ReadFile(*emails)
		if err != nil {
			fmt.Fprintln(os.Stderr, "claudam-deploy portal-pilot:", err)
			return 2
		}
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.PortalPilotOn(ctx, list) }
	case "services-cert":
		// Local: no connection to the host.
	case "services-on":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.ServicesOn(ctx) }
	case "services-check":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.ServicesCheck(ctx) }
	case "services-off":
		do = func(ctx context.Context, d *deploy.Deployer) error { return d.ServicesOff(ctx) }
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}

	cfg, err := deploy.LoadConfig(*config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "claudam-deploy:", err)
		return 2
	}
	if cmd == "services-cert" {
		if err := deploy.ServicesCert(cfg, os.Stdout, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "\nclaudam-deploy:", err)
			return 1
		}
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := deploy.Run(ctx, cfg, os.Stdout, &deploy.TerminalPrompter{In: os.Stdin, Out: os.Stdout}, do); err != nil {
		var hk *deploy.HostKeyError
		if errors.As(err, &hk) {
			fmt.Fprintln(os.Stderr, "claudam-deploy:", err, "(SSH_HOST_KEY in deploy.env)")
			return 1
		}
		fmt.Fprintln(os.Stderr, "\nclaudam-deploy:", err)
		return 1
	}
	return 0
}
