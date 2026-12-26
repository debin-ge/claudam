package deploy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"claudam/internal/control/backup"
)

// MinFreeBytes is the free space the precheck wants on / (09 §13.6).
const MinFreeBytes = 10 << 30

// Check is the read-only precheck of 09 §13.6 step 1 and 07 §2.29 items 1
// to 3. It changes nothing on the host; any failed item is an error.
func (d *Deployer) Check(ctx context.Context) error {
	d.section("precheck (read-only: nothing on the host changes)")
	f := d.facts
	var failed []string
	item := func(ok bool, name, detail string) {
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			failed = append(failed, name)
		}
		d.printf("  [%s] %s: %s\n", mark, name, detail)
	}
	item(true, "SSH host key", "matches SSH_HOST_KEY "+d.Cfg.SSHHostKey)
	item(f.node == d.Cfg.Node, "node name", fmt.Sprintf("the host is %q, NODE is %q", f.node, d.Cfg.Node))
	item(f.codename == "trixie", "Debian", fmt.Sprintf("codename %q (postgresql-17 is Debian 13's)", f.codename))
	_, archErr := d.pkgArch()
	item(archErr == nil, "architecture", f.arch)
	item(len(f.missing) == 0, "tools", missingText(f.missing))

	ca, caErr := d.agentCA()
	certs, err := d.run(ctx, script{vars: [][2]string{{"host", d.Cfg.Host}}, body: scriptAgentCerts}, runOpts{capture: true})
	if err != nil {
		return fmt.Errorf("handshake with the agent on the host: %w", err)
	}
	for addr, chain := range splitChains(certs) {
		ok, detail := judgeAgentChain(chain, ca, caErr)
		item(ok, "agent on "+addr+":9443 from the host itself", detail)
	}

	ok, detail := d.forwardCheck(ctx, ca, caErr)
	item(ok, "SSH port forward (ssh -L) to 127.0.0.1:9443", detail)

	for _, name := range d.Cfg.names(d.Cfg.AdminDomain) {
		if ok, detail, err = d.resolvesHere(ctx, name); err != nil {
			return err
		}
		item(ok, "domain "+name+" resolves on the host to HOST only", detail)
	}

	busy := busyPorts(f.listen, "7080", "443")
	item(len(busy) == 0, "ports 7080 and 443 free", orNone(strings.Join(busy, " ")))
	item(f.opt == "absent", "/opt/claudam absent", f.opt)
	item(strings.TrimSpace(f.pg) == "" && strings.TrimSpace(f.pgdata) == "", "PostgreSQL not installed",
		orNone(strings.TrimSpace(f.pg+" "+f.pgdata)))
	avail, _ := strconv.ParseInt(f.avail, 10, 64)
	item(avail >= MinFreeBytes, "free space on /", fmt.Sprintf("%.1f GiB (at least %d GiB)", float64(avail)/(1<<30), MinFreeBytes>>30))
	item(f.ntp == "yes", "clock synchronized (NTPSynchronized)", orNone(f.ntp))
	if len(failed) > 0 {
		return fmt.Errorf("precheck failed: %s", strings.Join(failed, "; "))
	}
	d.printf("\nprecheck passed\n")
	return nil
}

func missingText(m []string) string {
	if len(m) == 0 {
		return "all there"
	}
	return "missing " + strings.Join(m, ", ")
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "none"
	}
	return s
}

// agentCA is the agent CA of the local key directory copy: the agents'
// certificates are issued by it.
func (d *Deployer) agentCA() (*x509.CertPool, error) {
	b, err := os.ReadFile(filepath.Join(d.Cfg.Keys, "ca-agents.crt"))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, errors.New("ca-agents.crt holds no certificate")
	}
	return pool, nil
}

// splitChains reads scriptAgentCerts' output: "== <addr>" then PEM.
func splitChains(out string) map[string][]*x509.Certificate {
	m := map[string][]*x509.Certificate{}
	var addr string
	var buf strings.Builder
	flush := func() {
		if addr == "" {
			return
		}
		rest := []byte(buf.String())
		var chain []*x509.Certificate
		for {
			var blk *pem.Block
			blk, rest = pem.Decode(rest)
			if blk == nil {
				break
			}
			if c, err := x509.ParseCertificate(blk.Bytes); err == nil {
				chain = append(chain, c)
			}
		}
		m[addr] = chain
		buf.Reset()
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		if a, ok := strings.CutPrefix(sc.Text(), "== "); ok {
			flush()
			addr = a
			continue
		}
		buf.WriteString(sc.Text() + "\n")
	}
	flush()
	return m
}

// judgeAgentChain passes when a certificate was shown and, with the local
// agent CA at hand, it was issued by that CA.
func judgeAgentChain(chain []*x509.Certificate, ca *x509.CertPool, caErr error) (bool, string) {
	if len(chain) == 0 {
		return false, "no certificate: the connection was refused or blocked"
	}
	leaf := chain[0]
	if caErr != nil {
		return true, fmt.Sprintf("certificate %q shown (not checked against the agent CA: %v)", leaf.Subject.CommonName, caErr)
	}
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return false, fmt.Sprintf("certificate %q is not from this control plane's agent CA: %v", leaf.Subject.CommonName, err)
	}
	return true, fmt.Sprintf("certificate %q from the agent CA", leaf.Subject.CommonName)
}

// forwardCheck opens a port forward through SSH to 127.0.0.1:9443 and does
// a TLS handshake through it (07 §2.29 item 2).
func (d *Deployer) forwardCheck(ctx context.Context, ca *x509.CertPool, caErr error) (bool, string) {
	d.printf("  (this computer: TLS handshake through an SSH port forward to the host's 127.0.0.1:9443)\n")
	fctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c, err := d.Remote.DialContext(fctx, "tcp", "127.0.0.1:9443")
	if err != nil {
		return false, "the host refused the forward: " + err.Error()
	}
	defer c.Close()
	var chain []*x509.Certificate
	tc := tls.Client(c, &tls.Config{InsecureSkipVerify: true, //nolint:gosec // only reads the certificate; checked below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			for _, r := range raw {
				if cert, err := x509.ParseCertificate(r); err == nil {
					chain = append(chain, cert)
				}
			}
			return nil
		}})
	_ = tc.HandshakeContext(fctx)
	_ = tc.Close()
	return judgeAgentChain(chain, ca, caErr)
}

// names are the names that lead to HOST: the main domain and, when it is
// another one, the web admin's.
func (c Config) names(admin string) []string {
	if admin == "" || admin == c.Domain {
		return []string{c.Domain}
	}
	return []string{c.Domain, admin}
}

// resolvesHere has the host resolve name and judges the answer.
func (d *Deployer) resolvesHere(ctx context.Context, name string) (bool, string, error) {
	res, err := d.run(ctx, script{vars: [][2]string{{"domain", name}}, body: scriptResolve}, runOpts{capture: true})
	if err != nil {
		return false, "", fmt.Errorf("resolving %s on the host: %w", name, err)
	}
	ok, detail := judgeResolve(res, d.Cfg.Host)
	return ok, detail, nil
}

// judgeResolve passes when the domain has A records and all of them are
// HOST, and no AAAA record (09 §13.4).
func judgeResolve(out, host string) (bool, string) {
	var a, aaaa []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "error":
			return false, "does not resolve: " + v
		case "A":
			if !contains(a, v) {
				a = append(a, v)
			}
		case "AAAA":
			if !contains(aaaa, v) {
				aaaa = append(aaaa, v)
			}
		}
	}
	detail := fmt.Sprintf("A %s; AAAA %s", orNone(strings.Join(a, " ")), orNone(strings.Join(aaaa, " ")))
	ok := len(a) > 0 && len(aaaa) == 0
	for _, x := range a {
		if x != host {
			ok = false
		}
	}
	return ok, detail
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// busyPorts lists the listening addresses on any of ports.
func busyPorts(listen string, ports ...string) []string {
	var busy []string
	for _, a := range strings.Fields(listen) {
		i := strings.LastIndex(a, ":")
		if i < 0 {
			continue
		}
		if contains(ports, a[i+1:]) {
			busy = append(busy, a)
		}
	}
	return busy
}

// release is the URL base and file name of version v for this host.
func (d *Deployer) release(v string) (base, pkg string, err error) {
	arch, err := d.pkgArch()
	if err != nil {
		return "", "", err
	}
	return "https://github.com/" + d.Cfg.Repo + "/releases/download/" + v, "claudam-" + v + "-linux-" + arch + ".tar.gz", nil
}

func (d *Deployer) step(ctx context.Context, n, total int, title string, s script, o runOpts) (string, error) {
	d.section(fmt.Sprintf("[%d/%d] %s", n, total, title))
	out, err := d.run(ctx, s, o)
	if err != nil {
		return out, fmt.Errorf("%s: %w", title, err)
	}
	return out, nil
}

// prepare are the steps install and restore share before the database:
// PostgreSQL, users and directories, the release, PostgreSQL's settings,
// control.env (09 §13.6 step 4.1 to 4.4, without the keys).
func (d *Deployer) prepare(ctx context.Context, version string, total int) error {
	base, pkg, err := d.release(version)
	if err != nil {
		return err
	}
	v := [][2]string{{"ver", version}}
	if _, err := d.step(ctx, 1, total, "PostgreSQL 17 from Debian", script{body: scriptPackages}, runOpts{}); err != nil {
		return err
	}
	if _, err := d.step(ctx, 2, total, "system users, group claudam-db, directories", script{body: scriptUsers}, runOpts{}); err != nil {
		return err
	}
	if _, err := d.step(ctx, 3, total, "release "+version+": download, check, unpack",
		script{vars: [][2]string{{"ver", version}, {"base", base}, {"pkg", pkg}}, body: scriptRelease}, runOpts{}); err != nil {
		return err
	}
	if _, err := d.step(ctx, 4, total, "PostgreSQL settings, role and database claudam", script{vars: v, body: scriptPostgres}, runOpts{}); err != nil {
		return err
	}
	if _, err := d.step(ctx, 5, total, "/etc/claudam/control.env",
		d.envScript(version), runOpts{}); err != nil {
		return err
	}
	return nil
}

// envScript writes control.env for a release (scriptEnv).
func (d *Deployer) envScript(version string) script {
	return script{vars: [][2]string{{"ver", version}, {"domain", d.Cfg.Domain}, {"admin", d.Cfg.AdminDomain}}, body: scriptEnv}
}

// Install sets the host up from a key directory, without a database to
// restore (tests only, 09 §13.6): step 4 without the import and the
// takeover.
func (d *Deployer) Install(ctx context.Context, version, keysDir string) error {
	if err := ValidVersion(version); err != nil {
		return err
	}
	files, err := readKeyDir(keysDir)
	if err != nil {
		return err
	}
	const total = 7
	if err := d.prepare(ctx, version, total); err != nil {
		return err
	}
	changed, err := d.placeKeys(ctx, 6, total, files)
	if err != nil {
		return err
	}
	if _, err := d.step(ctx, 7, total, "units, current, start", script{vars: [][2]string{{"ver", version}}, body: scriptActivate}, runOpts{}); err != nil {
		return err
	}
	token, err := d.tokenFor(files, changed)
	if err != nil {
		return err
	}
	c, err := d.waitVersion(ctx, d.api(token), version, time.Now())
	if err != nil {
		return err
	}
	d.printf("\ninstalled: claudam-control %s, controller %s, epoch %s\n", c.Version, c.ID, c.EpochLabel)
	d.printf("next: set the web admin's password and authenticator: claudam-deploy credential --save <file> (09 §13.2)\n")
	return nil
}

// Restore is the move and the restore of 09 §13.6 step 4 and §3.1: the
// backup is opened here with the recovery key; the key directory and
// db.sql go to the host on standard input; claudam-control starts
// read-only and is taken over through the SSH forward.
func (d *Deployer) Restore(ctx context.Context, version, backupFile, recoveryKeyFile string) error {
	if err := ValidVersion(version); err != nil {
		return err
	}
	o, err := openBackup(backupFile, recoveryKeyFile)
	if err != nil {
		return err
	}
	d.printf("backup %s: controller %s, epoch %d, written %s by %s; opened with the recovery key (not shown)\n",
		filepath.Base(backupFile), o.Manifest.ControllerID, o.Manifest.Epoch, o.Manifest.At, o.Manifest.Version)
	files := make([]keyFile, 0, len(o.Keys))
	for _, k := range o.Keys {
		files = append(files, keyFile{name: k.Name, mode: k.Mode, data: k.Data})
	}
	const total = 9
	if err := d.prepare(ctx, version, total); err != nil {
		return err
	}
	changed, err := d.placeKeys(ctx, 6, total, files)
	if err != nil {
		return err
	}
	if err := d.importDB(ctx, 7, total, o); err != nil {
		return err
	}
	if _, err := d.step(ctx, 8, total, "units, current, start", script{vars: [][2]string{{"ver", version}}, body: scriptActivate}, runOpts{}); err != nil {
		return err
	}
	token, err := d.tokenFor(files, changed)
	if err != nil {
		return err
	}
	api := d.api(token)
	c, err := d.waitVersion(ctx, api, version, time.Now())
	if err != nil {
		return err
	}
	d.section(fmt.Sprintf("[9/%d] takeover (POST /api/v1/system/takeover through the SSH forward)", total))
	if c.readOnly() == "" {
		d.printf("  = writable (epoch %s): taken over before\n", c.EpochLabel)
	} else {
		d.printf("  read-only: %s\n", c.readOnly())
		var r struct {
			Epoch      int64  `json:"epoch"`
			EpochLabel string `json:"epochLabel"`
			Hosts      []struct {
				Host      string `json:"host"`
				State     string `json:"state"`
				Error     string `json:"error"`
				Held      []any  `json:"held"`
				Conflicts []any  `json:"conflicts"`
			} `json:"hosts"`
		}
		if err := api.do(ctx, "POST", "/api/v1/system/takeover", map[string]string{"confirm": "takeover", "reason": "claudam-deploy restore"}, &r); err != nil {
			return fmt.Errorf("takeover: %w", err)
		}
		d.printf("  + epoch %s -> %s\n", c.EpochLabel, r.EpochLabel)
		for _, h := range r.Hosts {
			d.printf("    host %s: %s, %d held, %d conflicts %s\n", h.Host, h.State, len(h.Held), len(h.Conflicts), h.Error)
		}
		d.printf("  the takeover's full result is in the event CP_TAKEOVER_DONE; held resources in GET /api/v1/status (09 §3.1 steps 4 and 5)\n")
	}
	if c, err = api.brief(ctx); err != nil {
		return err
	}
	d.printf("\nrestored: claudam-control %s, controller %s, epoch %s, read-only: %s\n", c.Version, c.ID, c.EpochLabel, orNone(c.readOnly()))
	d.printf("next: Caddy asks for the certificate on 443 by itself; check 09 §13.6 step 6\n")
	return nil
}

func openBackup(backupFile, recoveryKeyFile string) (*backup.Opened, error) {
	kf, err := os.Open(recoveryKeyFile)
	if err != nil {
		return nil, fmt.Errorf("recovery key: %w", err)
	}
	ids, err := backup.ParseRecoveryKey(kf)
	_ = kf.Close()
	if err != nil {
		return nil, err
	}
	bf, err := os.Open(backupFile)
	if err != nil {
		return nil, err
	}
	defer bf.Close()
	return backup.Open(bf, ids...)
}

// importDB imports db.sql unless the database already holds this backup's
// controller (an earlier run got that far).
func (d *Deployer) importDB(ctx context.Context, n, total int, o *backup.Opened) error {
	d.section(fmt.Sprintf("[%d/%d] database: import db.sql", n, total))
	state, err := d.run(ctx, script{body: scriptDBState}, runOpts{capture: true})
	if err != nil {
		return fmt.Errorf("reading the database: %w", err)
	}
	state = strings.TrimSpace(state)
	switch {
	case state == "empty":
	case state == "instance "+o.Manifest.ControllerID:
		d.printf("  = the database holds controller %s: imported before; not imported again\n", o.Manifest.ControllerID)
		return nil
	default:
		return fmt.Errorf("the database claudam on the host is not empty and is not this backup's (%s): not importing over it", state)
	}
	_, err = d.run(ctx, script{vars: [][2]string{{"sum", o.Manifest.DBSHA256}}, body: scriptImport},
		runOpts{stdin: strings.NewReader(string(o.DB)), stdinNote: fmt.Sprintf("db.sql from the backup, %d bytes, sha256 %s", len(o.DB), o.Manifest.DBSHA256), quiet: true})
	if err != nil {
		return fmt.Errorf("import: %w", err)
	}
	return nil
}

// waitVersion waits until claudam-control answers with version through the
// forward, or its unit gives up.
func (d *Deployer) waitVersion(ctx context.Context, api *apiClient, version string, since time.Time) (controller, error) {
	timeout := d.WaitTimeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	d.printf("\n  (this computer: GET /api/v1/status/brief through the SSH forward until it reports %s)\n", version)
	// NRestarts counts the unit's automatic restarts since it was last
	// started by hand, and a rerun may find the service running from
	// before: only restarts after this point count.
	base := map[string]int{controlUnit: -1, webUnit: -1}
	for u := range base {
		if st, err := d.unitState(ctx, u, since); err == nil {
			base[u] = st.restarts
		}
	}
	deadline := time.Now().Add(timeout)
	var last error
	for {
		c, err := api.brief(ctx)
		if err == nil && c.Version == version {
			d.printf("  = claudam-control %s answers (controller %s, epoch %s)\n", c.Version, c.ID, c.EpochLabel)
			if st, err := d.unitState(ctx, webUnit, since); err != nil || st.active != "active" || st.restartedSince(base[webUnit]) {
				return c, fmt.Errorf("claudam-web does not run: %v %v (journalctl -u claudam-web on the host)", st, err)
			}
			d.printf("  = claudam-web is active\n")
			return c, nil
		}
		if err == nil {
			last = fmt.Errorf("claudam-control reports version %s", c.Version)
		} else {
			last = err
		}
		if st, err := d.unitState(ctx, controlUnit, since); err == nil && st.gaveUp(base[controlUnit]) {
			return controller{}, &startError{state: st}
		}
		if time.Now().After(deadline) {
			st, _ := d.unitState(ctx, controlUnit, since)
			return controller{}, fmt.Errorf("claudam-control %s did not answer within %s (%v); unit %s", version, timeout, last, st)
		}
		select {
		case <-ctx.Done():
			return controller{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// unitStatus is claudam-control's unit as systemd sees it.
type unitStatus struct {
	active, sub, result, lastError string
	restarts                       int
}

func (u unitStatus) String() string {
	s := fmt.Sprintf("%s/%s, %d restarts", u.active, u.sub, u.restarts)
	if u.lastError != "" {
		s += ", last error: " + u.lastError
	}
	return s
}

// gaveUp is a claudam-control that exited since the start: it restarts on
// failure, so a restart after base (restartedSince) or a failed state means
// the version does not run.
func (u unitStatus) gaveUp(base int) bool {
	return u.active == "failed" || u.restartedSince(base) || (u.active == "activating" && u.sub == "auto-restart")
}

// restartedSince reports an automatic restart after the count base; a
// negative base (not read) counts none.
func (u unitStatus) restartedSince(base int) bool {
	return base >= 0 && u.restarts > base
}

// schemaNewer is the refusal of 09 §10: the database was migrated by a
// newer version.
func (u unitStatus) schemaNewer() bool {
	return strings.Contains(u.lastError, "newer than this program")
}

type startError struct{ state unitStatus }

func (e *startError) Error() string { return "claudam-control does not start: " + e.state.String() }

func (d *Deployer) unitState(ctx context.Context, unit string, since time.Time) (unitStatus, error) {
	var out strings.Builder
	s := script{vars: [][2]string{{"unit", unit}, {"since", strconv.FormatInt(since.Unix()-1, 10)}}, body: scriptUnitState}
	err := d.Remote.Run(ctx, s.text(), nil, &out, io.Discard)
	if err != nil {
		return unitStatus{}, err
	}
	u := unitStatus{}
	for _, l := range strings.Split(out.String(), "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "ActiveState":
			u.active = v
		case "SubState":
			u.sub = v
		case "Result":
			u.result = v
		case "NRestarts":
			u.restarts, _ = strconv.Atoi(v)
		case "error":
			u.lastError = strings.TrimPrefix(v, "claudam-control: ")
		}
	}
	return u, nil
}

// Upgrade is 09 §13.7: a backup through the forward, the new release
// downloaded and checked, current switched, both services restarted, the
// version checked, old releases pruned to three.
func (d *Deployer) Upgrade(ctx context.Context, version string) error {
	if err := ValidVersion(version); err != nil {
		return err
	}
	cur := d.currentVersion()
	if cur == "" {
		return errors.New("nothing is installed on the host (/opt/claudam/current): use restore (09 §13.6)")
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	api := d.api(token)
	if cur == version {
		if c, err := api.brief(ctx); err == nil && c.Version == version {
			d.printf("\n= claudam-control %s is installed and answers: nothing to do\n", version)
			return nil
		}
	}
	base, pkg, err := d.release(version)
	if err != nil {
		return err
	}
	const total = 5
	d.section(fmt.Sprintf("[1/%d] backup before the upgrade (POST /api/v1/system/backup through the SSH forward)", total))
	var b struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	}
	if err := api.do(ctx, "POST", "/api/v1/system/backup", nil, &b); err != nil {
		return fmt.Errorf("backup: %w (not upgrading without one)", err)
	}
	d.printf("  + %s (sha256 %s); copy it off the host with claudam-deploy fetch-backup\n", b.Path, b.SHA256)
	if _, err := d.step(ctx, 2, total, "release "+version+": download, check, unpack",
		script{vars: [][2]string{{"ver", version}, {"base", base}, {"pkg", pkg}}, body: scriptRelease}, runOpts{}); err != nil {
		return err
	}
	if _, err := d.step(ctx, 3, total, "/etc/claudam/control.env",
		d.envScript(version), runOpts{}); err != nil {
		return err
	}
	since := time.Now()
	if _, err := d.step(ctx, 4, total, "units, current -> "+version+", restart", script{vars: [][2]string{{"ver", version}}, body: scriptActivate}, runOpts{}); err != nil {
		return err
	}
	c, err := d.waitVersion(ctx, api, version, since)
	if err != nil {
		return fmt.Errorf("%w; the release before was %s: claudam-deploy rollback --version %s (09 §13.7)", err, cur, cur)
	}
	if _, err := d.step(ctx, 5, total, "keep the three newest releases", script{body: scriptPrune}, runOpts{}); err != nil {
		return err
	}
	d.printf("\nupgraded: %s -> %s (controller %s, epoch %s)\n", cur, c.Version, c.ID, c.EpochLabel)
	return nil
}

// Rollback points current at an older release (09 §13.7). A release that
// refuses the database (migrated by the newer one) makes it point back
// at the newer release and stop: then only the backup helps (09 §3.1).
func (d *Deployer) Rollback(ctx context.Context, version string) error {
	if err := ValidVersion(version); err != nil {
		return err
	}
	cur := d.currentVersion()
	if cur == "" {
		return errors.New("nothing is installed on the host (/opt/claudam/current)")
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	api := d.api(token)
	if cur == version {
		if c, err := api.brief(ctx); err == nil && c.Version == version {
			d.printf("\n= claudam-control %s is current and answers: nothing to do\n", version)
			return nil
		}
	}
	base, pkg, err := d.release(version)
	if err != nil {
		return err
	}
	const total = 3
	if _, err := d.step(ctx, 1, total, "release "+version+" (kept, or downloaded again)",
		script{vars: [][2]string{{"ver", version}, {"base", base}, {"pkg", pkg}}, body: scriptRelease}, runOpts{}); err != nil {
		return err
	}
	if _, err := d.step(ctx, 2, total, "/etc/claudam/control.env",
		d.envScript(version), runOpts{}); err != nil {
		return err
	}
	since := time.Now()
	if _, err := d.step(ctx, 3, total, "units, current -> "+version+", restart", script{vars: [][2]string{{"ver", version}}, body: scriptActivate}, runOpts{}); err != nil {
		return err
	}
	c, err := d.waitVersion(ctx, api, version, since)
	if err == nil {
		d.printf("\nrolled back: %s -> %s (controller %s, epoch %s)\n", cur, c.Version, c.ID, c.EpochLabel)
		return nil
	}
	var se *startError
	if !errors.As(err, &se) || cur == "" {
		return err
	}
	d.section("release " + version + " does not start: back to " + cur)
	if _, err2 := d.run(ctx, d.envScript(cur), runOpts{}); err2 != nil {
		return fmt.Errorf("%v; and writing control.env for %s again failed too: %w", err, cur, err2)
	}
	if _, err2 := d.run(ctx, script{vars: [][2]string{{"ver", cur}}, body: scriptActivate}, runOpts{}); err2 != nil {
		return fmt.Errorf("%v; and pointing current back at %s failed too: %w", err, cur, err2)
	}
	since = time.Now()
	if _, err2 := d.waitVersion(ctx, api, cur, since); err2 != nil {
		return fmt.Errorf("%v; current points at %s again but it does not answer: %w", err, cur, err2)
	}
	if se.state.schemaNewer() {
		return fmt.Errorf("rollback refused: %s cannot open the database, which %s migrated (%s); current points at %s again. "+
			"Going back needs the backup made before the upgrade (09 §3.1, §13.7)", version, cur, se.state.lastError, cur)
	}
	return fmt.Errorf("rollback failed: %s does not start (%s); current points at %s again", version, se.state, cur)
}

// Stop stops and disables both services (09 §3.1, moving back): they do
// not start again, not even at boot.
func (d *Deployer) Stop(ctx context.Context) error {
	_, err := d.step(ctx, 1, 1, "stop claudam-control and claudam-web", script{body: scriptStop}, runOpts{})
	return err
}

// Restart restarts both services (09 §13.3: clears the login limits).
func (d *Deployer) Restart(ctx context.Context) error {
	since := time.Now()
	if _, err := d.step(ctx, 1, 1, "restart claudam-control and claudam-web", script{body: scriptRestart}, runOpts{}); err != nil {
		return err
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	_, err = d.waitVersion(ctx, d.api(token), d.currentVersion(), since)
	return err
}
