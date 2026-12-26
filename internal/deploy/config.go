// Package deploy is claudam-deploy (09 §13): it installs, upgrades and
// restores the control plane on the host from the owner's computer, over
// SSH as root with the control plane's own key and the host key pinned.
// Every change on the host is a short shell script run over SSH; each one
// looks at the state first and skips what is already done, so a rerun
// after any failure picks up where the last run stopped. Secrets (the key
// directory, the database dump, the admin token, the password) travel
// only on the standard input of a remote command or inside the SSH port
// forward, never in a command line or in the output; the output shows each
// script as it runs on the host.
package deploy

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"claudam/internal/control/mailer"
	"claudam/internal/core"
)

// Config is .local/deploy.env (09 §13).
type Config struct {
	Host       string // HOST: the host's public IPv4 address
	SSHPort    int    // SSH_PORT, default 22
	SSHKey     string // SSH_KEY, default deploy/keys/ssh/id_ed25519
	SSHHostKey string // SSH_HOST_KEY: SHA256:… of the host key
	Domain     string // DOMAIN: the main domain; the services' names end in it
	// AdminDomain is ADMIN_DOMAIN, the web admin's name, default DOMAIN. On
	// a host that is set up already only move-admin follows it (09 §16.2).
	AdminDomain string
	// UserContact is USER_CONTACT, the mail address the user portal's pages
	// show; portal-on wants one (09 §16.3).
	UserContact string
	Repo        string // REPO: <account>/<repository> on GitHub
	Node        string // NODE: the PVE node name, to check the right machine
	// Keys is the local copy of the key directory (KEYS, default
	// deploy/keys): the admin token and the agent CA certificate are read
	// from it, and rotate-admin-token writes the new token into it.
	Keys string
}

var (
	domainRE  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	repoRE    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	nodeRE    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	hostKeyRE = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	// contactRE keeps to what needs no quoting in control.env.
	contactRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*@[A-Za-z0-9.-]+$`)
	// versionRE is the version name rule of 03 §5 (artifacts, the agent).
	versionRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
)

var configKeys = []string{"HOST", "SSH_PORT", "SSH_KEY", "SSH_HOST_KEY", "DOMAIN", "ADMIN_DOMAIN", "USER_CONTACT", "REPO", "NODE", "KEYS"}

// LoadConfig reads a deploy.env file: KEY=VALUE lines, # comments, an
// optional "export " and optional quotes around the value. Unknown keys
// are refused, so a misspelt one is not silently ignored.
func LoadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	return ParseConfig(f)
}

// ParseConfig is LoadConfig on an open file.
func ParseConfig(r io.Reader) (Config, error) {
	vals := map[string]string{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return Config{}, fmt.Errorf("deploy.env line %d: not KEY=VALUE", n)
		}
		if !slices.Contains(configKeys, k) {
			return Config{}, fmt.Errorf("deploy.env line %d: unknown key %s (known: %s)", n, k, strings.Join(configKeys, ", "))
		}
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		vals[k] = v
	}
	if err := sc.Err(); err != nil {
		return Config{}, err
	}
	c := Config{Host: vals["HOST"], SSHPort: 22, SSHKey: vals["SSH_KEY"], SSHHostKey: vals["SSH_HOST_KEY"],
		Domain: strings.ToLower(vals["DOMAIN"]), AdminDomain: strings.ToLower(vals["ADMIN_DOMAIN"]), UserContact: vals["USER_CONTACT"], Repo: vals["REPO"], Node: vals["NODE"], Keys: vals["KEYS"]}
	if c.AdminDomain == "" {
		c.AdminDomain = c.Domain
	}
	if c.SSHKey == "" {
		c.SSHKey = filepath.FromSlash("deploy/keys/ssh/id_ed25519")
	}
	if c.Keys == "" {
		c.Keys = filepath.FromSlash("deploy/keys")
	}
	if p := vals["SSH_PORT"]; p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return Config{}, fmt.Errorf("deploy.env: SSH_PORT %q is not a port", p)
		}
		c.SSHPort = n
	}
	return c, c.Validate()
}

// Validate checks every field; the values end up in scripts run on the
// host, so they are held to strict patterns (and quoted as well).
func (c Config) Validate() error {
	var errs []error
	if ip := net.ParseIP(c.Host); ip == nil || ip.To4() == nil {
		errs = append(errs, fmt.Errorf("HOST %q must be the host's IPv4 address (no name: nothing here relies on this computer's DNS)", c.Host))
	}
	if !hostKeyRE.MatchString(c.SSHHostKey) {
		errs = append(errs, errors.New("SSH_HOST_KEY must be SHA256:… (43 base64 characters)"))
	}
	if !domainRE.MatchString(c.Domain) {
		errs = append(errs, fmt.Errorf("DOMAIN %q is not a domain name", c.Domain))
	}
	if c.AdminDomain != c.Domain {
		if !domainRE.MatchString(c.AdminDomain) {
			errs = append(errs, fmt.Errorf("ADMIN_DOMAIN %q is not a domain name", c.AdminDomain))
		} else if _, _, ok := core.ParseServiceHost(c.AdminDomain, c.Domain); ok {
			errs = append(errs, fmt.Errorf("ADMIN_DOMAIN %q is the name of a tenant's service (03 §4.11)", c.AdminDomain))
		}
	}
	if c.UserContact != "" {
		if _, ok := mailer.ParseAddress(c.UserContact); !ok || !contactRE.MatchString(c.UserContact) {
			errs = append(errs, errors.New("USER_CONTACT must be one plain mail address"))
		}
	}
	if !repoRE.MatchString(c.Repo) {
		errs = append(errs, fmt.Errorf("REPO %q must be <account>/<repository>", c.Repo))
	}
	if !nodeRE.MatchString(c.Node) {
		errs = append(errs, fmt.Errorf("NODE %q is not a node name", c.Node))
	}
	return errors.Join(errs...)
}

// ValidVersion reports a version name the host may be given.
func ValidVersion(v string) error {
	if !versionRE.MatchString(v) {
		return fmt.Errorf("%q is not a version name (03 §5)", v)
	}
	return nil
}
