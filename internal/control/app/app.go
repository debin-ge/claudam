// Package app assembles claudam-control: key directory, database, instance and
// epoch check, artifact registration, the sync and the public API.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/accesspoint"
	"claudam/internal/control/api"
	"claudam/internal/control/artifacts"
	"claudam/internal/control/backup"
	"claudam/internal/control/enroll"
	"claudam/internal/control/fwconfirm"
	"claudam/internal/control/googleid"
	"claudam/internal/control/keys"
	"claudam/internal/control/mailer"
	"claudam/internal/control/meridian"
	"claudam/internal/control/portal"
	"claudam/internal/control/portalcfg"
	"claudam/internal/control/portalenv"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/status"
	"claudam/internal/control/stripepay"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/version"
)

// Config is claudam-control's configuration (03 §5).
type Config struct {
	Listen            string
	OriginSocket      string
	DatabaseURL       string
	KeysDir           string
	BackupDir         string
	ArtifactsDir      string
	RecordingsDir     string
	AgentProxy        string
	DeleteGrace       time.Duration
	ProxyMaxSwaps     int
	ProxyBreaker      int
	ReconcileInterval time.Duration
	// LocalHosts and PublicHosts are the two classes of Host names (03
	// §4.1, §5).
	LocalHosts  []string
	PublicHosts []string
	// ExternalChecksOff is CLAUDAM_EXTERNAL_CHECKS=off: firewall
	// transactions and agent upgrades are confirmed from this host only
	// and the access point probes are skipped (03 §3.2a, §3.3, §3.4; 08
	// rule 1.17). The zero value is on.
	ExternalChecksOff bool
	// BackupInterval and BackupKeep come from CLAUDAM_BACKUP_SCHEDULE.
	BackupInterval time.Duration
	BackupKeep     int
	// TuneSync adjusts the sync configuration (tests: agent URL, intervals).
	TuneSync func(*ccsync.Config)
	// TuneAPI adjusts the API server before it serves (tests: Fetch).
	TuneAPI func(*api.Server)
	// TuneEnroll adjusts the enroller (tests: remote root, ports).
	TuneEnroll func(*enroll.Options)
	// TuneFirewall adjusts the firewall flow (tests: probes, intervals).
	TuneFirewall func(*fwconfirm.Config)
	// JobInterval is the period of the tenant jobs (01 §5.6: a minute).
	JobInterval time.Duration
	// SessionIdle and SessionMax limit the web admin's sessions,
	// ReadSessionIdle and ReadSessionMax the read sessions of the admin
	// token (03 §5).
	SessionIdle, SessionMax         time.Duration
	ReadSessionIdle, ReadSessionMax time.Duration
	// ServiceDomain is CLAUDAM_SERVICE_DOMAIN, the domain under which work
	// VM ports get their names (03 §4.11); empty turns them off.
	ServiceDomain string
	// UserOrigin is CLAUDAM_USER_ORIGIN, the user portal's address (03
	// §4.12); empty turns the portal off. UserSessionIdle and
	// UserSessionMax limit its sessions.
	UserOrigin                      string
	UserSessionIdle, UserSessionMax time.Duration
	// UserContact is CLAUDAM_USER_CONTACT, the address the portal's pages
	// name for help.
	UserContact string
	// UserPilotEmailsFile is CLAUDAM_USER_PILOT_EMAILS_FILE: the only
	// addresses that can make an account during a restricted trial (09
	// §16.3).
	UserPilotEmailsFile string
	// MailSender sends the portal's mails (tests; nil: the default).
	MailSender *mailer.Sender
	// Google is where Google sign-in goes (tests; zero: Google).
	Google googleid.Endpoints
	// StripeAPI is where Stripe is (tests; empty: Stripe).
	StripeAPI string
	// TunePortal adjusts the portal before it is built (tests).
	TunePortal func(*portal.Server)
}

// legacyEnv are the variables read before the rename to claudam (08 rule
// 3.5). Any of them set stops the start: a configuration silently ignored
// would run with defaults.
var legacyEnv = []string{"CC_LISTEN", "CC_DATABASE_URL", "CC_DATABASE_URL_FILE", "CC_KEYS_DIR", "CC_BACKUP_DIR",
	"CC_ARTIFACTS_DIR", "CC_RECORDINGS_DIR", "CC_AGENT_PROXY", "CC_DELETE_GRACE_SECONDS", "CC_RECONCILE_INTERVAL",
	"CC_PROXY_MAX_SWAPS", "CC_PROXY_BREAKER", "CC_BACKUP_SCHEDULE", "CC_ALLOWED_HOSTS", "CC_SESSION_IDLE", "CC_SESSION_MAX"}

// FromEnv reads the configuration from CLAUDAM_* variables.
func FromEnv() (Config, error) {
	for _, k := range legacyEnv {
		if _, ok := os.LookupEnv(k); ok {
			if k == "CC_ALLOWED_HOSTS" {
				return Config{}, fmt.Errorf("%s is no longer read: %s", k, allowedHostsGone)
			}
			return Config{}, fmt.Errorf("%s is no longer read: rename it to CLAUDAM_%s", k, strings.TrimPrefix(k, "CC_"))
		}
	}
	if _, ok := os.LookupEnv("CLAUDAM_ALLOWED_HOSTS"); ok {
		return Config{}, fmt.Errorf("CLAUDAM_ALLOWED_HOSTS is no longer read: %s", allowedHostsGone)
	}
	c := Config{
		OriginSocket:      os.Getenv("CLAUDAM_ORIGIN_SOCKET"),
		Listen:            env("CLAUDAM_LISTEN", "0.0.0.0:7080"),
		DatabaseURL:       os.Getenv("CLAUDAM_DATABASE_URL"),
		KeysDir:           env("CLAUDAM_KEYS_DIR", "/keys"),
		BackupDir:         env("CLAUDAM_BACKUP_DIR", "/backups"),
		ArtifactsDir:      env("CLAUDAM_ARTIFACTS_DIR", "/opt/claudam/agents"),
		RecordingsDir:     os.Getenv("CLAUDAM_RECORDINGS_DIR"),
		AgentProxy:        os.Getenv("CLAUDAM_AGENT_PROXY"),
		DeleteGrace:       86400 * time.Second,
		ProxyMaxSwaps:     3,
		ProxyBreaker:      4,
		ReconcileInterval: 600 * time.Second,
		SessionIdle:       api.DefaultSessionIdle,
		SessionMax:        api.DefaultSessionMax,
		ReadSessionIdle:   api.DefaultReadSessionIdle,
		ReadSessionMax:    api.DefaultReadSessionMax,
		LocalHosts:        api.DefaultLocalHosts,
		UserSessionIdle:   portal.DefaultSessionIdle,
		UserSessionMax:    portal.DefaultSessionMax,
	}
	if c.DatabaseURL == "" {
		if f := os.Getenv("CLAUDAM_DATABASE_URL_FILE"); f != "" {
			b, err := os.ReadFile(f)
			if err != nil {
				return c, fmt.Errorf("CLAUDAM_DATABASE_URL_FILE: %w", err)
			}
			c.DatabaseURL = strings.TrimSpace(string(b))
		}
	}
	if c.DatabaseURL == "" {
		return c, errors.New("CLAUDAM_DATABASE_URL or CLAUDAM_DATABASE_URL_FILE is required")
	}
	var err error
	if c.DeleteGrace, err = seconds("CLAUDAM_DELETE_GRACE_SECONDS", c.DeleteGrace); err != nil {
		return c, err
	}
	if c.ReconcileInterval, err = seconds("CLAUDAM_RECONCILE_INTERVAL", c.ReconcileInterval); err != nil {
		return c, err
	}
	if c.ProxyMaxSwaps, err = integer("CLAUDAM_PROXY_MAX_SWAPS", c.ProxyMaxSwaps); err != nil {
		return c, err
	}
	if c.ProxyBreaker, err = integer("CLAUDAM_PROXY_BREAKER", c.ProxyBreaker); err != nil {
		return c, err
	}
	if c.BackupInterval, c.BackupKeep, err = backup.ParseSchedule(os.Getenv("CLAUDAM_BACKUP_SCHEDULE")); err != nil {
		return c, err
	}
	if v := os.Getenv("CLAUDAM_LOCAL_HOSTS"); v != "" {
		c.LocalHosts = splitList(v)
	}
	c.PublicHosts = splitList(os.Getenv("CLAUDAM_PUBLIC_HOSTS"))
	for _, l := range c.LocalHosts {
		for _, p := range c.PublicHosts {
			if strings.EqualFold(l, p) {
				return c, fmt.Errorf("%s is in both CLAUDAM_LOCAL_HOSTS and CLAUDAM_PUBLIC_HOSTS; a name is one or the other (03 §4.1)", p)
			}
		}
	}
	for k, d := range map[string]*time.Duration{"CLAUDAM_SESSION_IDLE": &c.SessionIdle, "CLAUDAM_SESSION_MAX": &c.SessionMax,
		"CLAUDAM_READ_SESSION_IDLE": &c.ReadSessionIdle, "CLAUDAM_READ_SESSION_MAX": &c.ReadSessionMax,
		"CLAUDAM_USER_SESSION_IDLE": &c.UserSessionIdle, "CLAUDAM_USER_SESSION_MAX": &c.UserSessionMax} {
		if *d, err = duration(k, *d); err != nil {
			return c, err
		}
	}
	if c.ServiceDomain = os.Getenv("CLAUDAM_SERVICE_DOMAIN"); c.ServiceDomain != "" && !serviceDomainRe.MatchString(c.ServiceDomain) {
		return c, fmt.Errorf("CLAUDAM_SERVICE_DOMAIN must be a bare domain in lower case such as claudam.example, not %q", c.ServiceDomain)
	}
	if c.UserOrigin = os.Getenv("CLAUDAM_USER_ORIGIN"); c.UserOrigin != "" {
		host, err := portal.ParseOrigin(c.UserOrigin)
		if err != nil {
			return c, fmt.Errorf("CLAUDAM_USER_ORIGIN %w", err)
		}
		for _, h := range slices.Concat(c.LocalHosts, c.PublicHosts) {
			if strings.EqualFold(h, host) {
				return c, fmt.Errorf("%s is in CLAUDAM_USER_ORIGIN and in CLAUDAM_LOCAL_HOSTS or CLAUDAM_PUBLIC_HOSTS; the user portal needs a name of its own (03 §4.12)", h)
			}
		}
	}
	if v := os.Getenv("CLAUDAM_USER_CONTACT"); v != "" {
		address, ok := mailer.ParseAddress(v)
		if !ok {
			return c, fmt.Errorf("CLAUDAM_USER_CONTACT must be one plain mail address, not %q", v)
		}
		c.UserContact = address
	}
	c.UserPilotEmailsFile = os.Getenv("CLAUDAM_USER_PILOT_EMAILS_FILE")
	switch v := os.Getenv("CLAUDAM_EXTERNAL_CHECKS"); v {
	case "", "on":
	case "off":
		// TODO(owner): back to on once something outside the host confirms
		// (08 rule 1.17, 03 §5).
		c.ExternalChecksOff = true
	default:
		return c, fmt.Errorf("CLAUDAM_EXTERNAL_CHECKS must be on or off, not %q", v)
	}
	return c, nil
}

// serviceDomainRe is a domain name of at least two labels: no wildcard, no
// port, no scheme, no dot at the end.
var serviceDomainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])$`)

// allowedHostsGone is the hint for the Host list read before M12.
const allowedHostsGone = "split it into CLAUDAM_LOCAL_HOSTS (the names the admin token is taken on, default " +
	"127.0.0.1:7080,localhost:7080) and CLAUDAM_PUBLIC_HOSTS (the web admin's address, sessions only; 03 §5)"

// splitList splits a comma-separated list, trimming each item and
// dropping empty ones (03 §5).
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// duration reads a Go duration ("168h"); it must be positive.
func duration(k string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive Go duration such as 168h", k)
	}
	return d, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func seconds(k string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(v, "s"))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a number of seconds", k)
	}
	return time.Duration(n) * time.Second, nil
}

func integer(k string, def int) (int, error) {
	v := os.Getenv(k)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", k)
	}
	return n, nil
}

// App is a running claudam-control.
type App struct {
	Cfg      Config
	Log      *slog.Logger
	Keys     *keys.Dir
	DB       *pg.DB
	Sync     *ccsync.Syncer
	Enroll   *enroll.Enroller
	Firewall *fwconfirm.Confirmer
	API      *api.Server
	Sched    *scheduler.Scheduler
	Tenants  *tenants.Service
	Status   *status.Deriver
	Backups  *backup.Backups
	// Routes answers where a service name leads (03 §4.11).
	Routes *tenants.Routes
	// Access checks the access points' public ports (03 §3.2a).
	Access *accesspoint.Checker
	// PortalSettings are the user portal's, there also while it is off.
	PortalSettings *portalcfg.Settings
	// Portal is the user portal; nil when it is off.
	Portal *portal.Server

	jobs       context.Context
	cancelJobs context.CancelFunc
}

// Open loads keys, connects the database and checks the instance.
func Open(ctx context.Context, cfg Config, log *slog.Logger) (*App, error) {
	k, gen, err := keys.Ensure(cfg.KeysDir, time.Now())
	if err != nil {
		return nil, err
	}
	if gen != nil {
		// Shown exactly once; never written to disk here (03 §5).
		fmt.Fprintf(os.Stderr, "\n=== BACKUP RECOVERY KEY (store it elsewhere; shown only once) ===\n%s\n===\n\n", gen.Recovery)
		log.Warn("key directory generated; the backup recovery key was printed once to stderr")
	}
	db, err := pg.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	a := &App{Cfg: cfg, Log: log, Keys: k, DB: db}
	if err := a.checkInstance(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := a.failInterruptedEnrollments(ctx); err != nil {
		db.Close()
		return nil, err
	}
	res, err := artifacts.Register(ctx, db, k, cfg.ArtifactsDir, log)
	if err != nil {
		db.Close()
		return nil, err
	}
	if len(res.Refused) > 0 {
		log.Error("some agent artifacts were refused", "versions", res.Refused)
	}
	// Sessions from a name the web admin no longer has (11 §2.4).
	if n, err := db.RevokeSessionsOfOtherHosts(ctx, cfg.PublicHosts, time.Now()); err != nil {
		db.Close()
		return nil, fmt.Errorf("web admin sessions: %w", err)
	} else if n > 0 {
		log.Info("ended web admin sessions that began on another name", "sessions", n)
	}
	kick := func(h string) {
		if a.Sync != nil {
			a.Sync.Kick(h)
		}
	}
	if n, err := tenants.BackfillAccessHostPublicKeys(ctx, db, k.Master); err != nil {
		db.Close()
		return nil, fmt.Errorf("access point host public keys: %w", err)
	} else if n > 0 {
		log.Info("filled access point host public keys", "tenants", n)
	}
	a.Access = &accesspoint.Checker{DB: db, Vault: k.Master, Log: log, Off: cfg.ExternalChecksOff}
	a.Routes = &tenants.Routes{DB: db, Vault: k.Master, Log: log}
	a.Status = &status.Deriver{DB: db, Vault: k.Master, Log: log, Kick: kick, MaxSwaps: cfg.ProxyMaxSwaps, Breaker: cfg.ProxyBreaker,
		AccessPointChanged: a.Access.Changed, Routes: a.Routes}
	a.Sched = &scheduler.Scheduler{DB: db, Vault: k.Master, Log: log, Kick: kick, ServiceDomain: cfg.ServiceDomain}
	a.Tenants = &tenants.Service{DB: db, Vault: k.Master, Log: log, Kick: kick, ServiceDomain: cfg.ServiceDomain, Routes: a.Routes}
	sc := ccsync.Config{DB: db, Keys: k, Log: log, Proxy: cfg.AgentProxy, ReconcileInterval: cfg.ReconcileInterval,
		LocalConfirm: cfg.ExternalChecksOff,
		Hooks: ccsync.Hooks{OnStatus: a.Status.OnStatus, AfterStatus: a.Status.AfterStatus, OnDelivered: a.Status.OnDelivered,
			OnRejected: a.Status.OnRejected, OnPurged: a.Status.OnPurged, OnImport: importHook,
			AfterTakeover: a.reloadRoutes}}
	if cfg.TuneSync != nil {
		cfg.TuneSync(&sc)
	}
	a.Sync = ccsync.New(sc)
	eo := enroll.Options{DB: db, Keys: k, Log: log, PreferredVersion: version.Version, Kick: a.Sync.Kick, VerifyAgent: a.Sync.Verify,
		AgentInfo: a.Sync.AgentInfo, RecordDir: cfg.RecordingsDir}
	if cfg.TuneEnroll != nil {
		cfg.TuneEnroll(&eo)
	}
	a.Enroll = enroll.New(eo)
	a.jobs, a.cancelJobs = context.WithCancel(context.Background())
	fo := fwconfirm.Config{Store: fwconfirm.PGStore{DB: db}, Kick: a.Sync.Kick, Log: log, Local: cfg.ExternalChecksOff,
		Probes: &fwconfirm.NetProbes{Client: a.Sync.Client, SSHSigner: k.SSHSigner}}
	if cfg.TuneFirewall != nil {
		cfg.TuneFirewall(&fo)
	}
	a.Firewall = fwconfirm.New(fo)
	a.Backups = &backup.Backups{DB: db, Keys: k, Dir: cfg.BackupDir, Dump: backup.PGDump(cfg.DatabaseURL),
		Interval: cfg.BackupInterval, Keep: cfg.BackupKeep, Log: log, Vault: k.Master}
	pilot := a.readPilot(cfg)
	a.PortalSettings = &portalcfg.Settings{DB: db, Vault: k.Master, Sender: cfg.MailSender, Google: cfg.Google,
		PilotConfigured: cfg.UserPilotEmailsFile != "", PilotEnabled: len(pilot) > 0}
	if a.PortalSettings.Sender == nil {
		a.PortalSettings.Sender = &mailer.Sender{}
	}
	if cfg.UserOrigin != "" {
		a.PortalSettings.RedirectURI = portal.RedirectURI(cfg.UserOrigin)
	}
	stripe := &stripepay.Settings{DB: db, Vault: k.Master, Origin: cfg.UserOrigin, API: cfg.StripeAPI}
	if cfg.UserOrigin != "" {
		stripe.WebhookURL = portal.WebhookURL(cfg.UserOrigin)
	}
	a.API = api.New(&api.Server{PortalSettings: a.PortalSettings, Stripe: stripe, Backups: a.Backups, DB: db, Keys: k, Sync: a.Sync, Enroll: a.Enroll, Firewall: a.Firewall, Jobs: a.jobs, Log: log,
		Version: version.Version, LocalHosts: cfg.LocalHosts, PublicHosts: cfg.PublicHosts, Sched: a.Sched, Tenants: a.Tenants, Status: a.Status,
		DeleteGrace: cfg.DeleteGrace, AccessPoints: &accesspoint.Service{DB: db, Vault: k.Master, Kick: kick},
		SessionIdle: cfg.SessionIdle, SessionMax: cfg.SessionMax, ReadSessionIdle: cfg.ReadSessionIdle, ReadSessionMax: cfg.ReadSessionMax})
	if cfg.UserOrigin != "" {
		if err := a.openPortal(cfg, pilot); err != nil {
			a.cancelJobs()
			db.Close()
			return nil, err
		}
	}
	if cfg.TuneAPI != nil {
		cfg.TuneAPI(a.API)
	}
	return a, nil
}

var configureSimulator func(*portal.Server, *App) error

// openPortal builds the user portal and puts it on its host name. The
// portal gets the database and the functions listed here, nothing that
// reaches a host or a key (12 §2.2).
func (a *App) openPortal(cfg Config, pilot []string) error {
	p := &portal.Server{Store: a.API.Commerce, DB: a.DB, Origin: cfg.UserOrigin, Contact: cfg.UserContact, Log: a.Log, ReadOnly: a.API.ReadOnly,
		SessionIdle: cfg.UserSessionIdle, SessionMax: cfg.UserSessionMax, Mail: a.PortalSettings, Google: portalcfg.GoogleClient{Settings: a.PortalSettings},
		Environments: &portalenv.Service{DB: a.DB, Vault: a.Keys.Master, Tenants: a.Tenants},
		PilotOnly:    cfg.UserPilotEmailsFile != "", PilotEmails: pilot}
	if configureSimulator != nil {
		if err := configureSimulator(p, a); err != nil {
			return err
		}
	}
	if cfg.TunePortal != nil {
		cfg.TunePortal(p)
	}
	p, err := portal.New(p)
	if err != nil {
		return err
	}
	a.Portal = p
	a.API.Portal, a.API.PortalHost, a.API.PortalForget = p, p.Host(), p.Forget
	return nil
}

// readPilot reads the addresses of a restricted trial. A file that cannot
// be used does not stop the control plane: it lets nobody register, and
// accounts that exist still log in (09 §16.3).
func (a *App) readPilot(cfg Config) []string {
	if cfg.UserPilotEmailsFile == "" {
		return nil
	}
	b, err := os.ReadFile(cfg.UserPilotEmailsFile)
	if err == nil {
		var list []string
		if list, err = portal.ParsePilotEmails(b); err == nil {
			a.Log.Info("restricted trial: only listed addresses can make an account", "count", len(list))
			return list
		}
	}
	a.Log.Error("CLAUDAM_USER_PILOT_EMAILS_FILE is not usable: nobody can make an account", "err", err)
	return nil
}

// InterruptedEnrollmentError is the error recorded for a host whose
// enrollment ended with the process that ran it (01 §5.1).
const InterruptedEnrollmentError = "enrollment interrupted: claudam-control stopped while it ran; enroll again"

// failInterruptedEnrollments runs before anything can start an enrollment
// in this process: a host still Enrolling was left by an earlier one and
// becomes EnrollFailed, so it can be enrolled again (01 §5.1).
func (a *App) failInterruptedEnrollments(ctx context.Context) error {
	hosts, err := a.DB.FailInterruptedEnrollments(ctx, InterruptedEnrollmentError)
	if err != nil {
		return fmt.Errorf("interrupted enrollments: %w", err)
	}
	for _, h := range hosts {
		name := h.Host
		_ = a.DB.AddEvent(ctx, &name, resources.LevelWarning, resources.EvCPHostEnrollFailed, resources.KindHostConfig, name,
			"enrollment failed at "+h.Step+": "+InterruptedEnrollmentError,
			map[string]any{"step": h.Step, "error": InterruptedEnrollmentError, "interrupted": true})
		a.Log.Warn("enrollment interrupted by a restart; host is EnrollFailed", "host", name, "step", h.Step)
	}
	return nil
}

// EpochMismatchPrefix marks read-only reasons set by the startup check, so
// they can be cleared when the two sides agree again.
const EpochMismatchPrefix = "epoch mismatch: "

// checkInstance compares instance.json with the database (05 §2.1). A
// mismatch makes the control plane read-only until a takeover.
func (a *App) checkInstance(ctx context.Context) error {
	in, err := a.DB.GetInstance(ctx)
	if errors.Is(err, pg.ErrNotFound) {
		in, err = a.DB.InitInstance(ctx, a.Keys.Inst().ControllerID, a.Keys.Inst().Epoch)
	}
	if err != nil {
		return err
	}
	ki := a.Keys.Inst()
	if in.ControllerID != ki.ControllerID || in.Epoch != ki.Epoch {
		reason := fmt.Sprintf("%skey directory has %s epoch %s, database has %s epoch %s", EpochMismatchPrefix,
			ki.ControllerID, keys.EpochLabel(ki.Epoch), in.ControllerID, keys.EpochLabel(in.Epoch))
		if in.ReadOnlyReason == nil || *in.ReadOnlyReason != reason {
			if err := a.DB.SetReadOnly(ctx, &reason); err != nil {
				return err
			}
			_ = a.DB.AddEvent(ctx, nil, resources.LevelCritical, resources.EvCPEpochMismatch, "", "", reason, nil)
		}
		a.Log.Error("control plane is read-only", "reason", reason)
		return nil
	}
	if in.ReadOnlyReason != nil && strings.HasPrefix(*in.ReadOnlyReason, EpochMismatchPrefix) {
		return a.DB.SetReadOnly(ctx, nil)
	}
	return nil
}

// Run serves until ctx ends.
func (a *App) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", a.Cfg.Listen)
	if err != nil {
		return err
	}
	return a.Serve(ctx, ln)
}

// Serve runs the sync and the API on ln until ctx ends.
func (a *App) Serve(ctx context.Context, ln net.Listener) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	srv := &http.Server{Handler: limitBodies(a.API.Handler(), bodyTime), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	if path := a.Cfg.OriginSocket; path != "" {
		var root []byte
		if err := a.DB.Tx(ctx, func(tx pgx.Tx) error {
			var err error
			root, err = meridian.PublicRoot(ctx, tx, a.Keys.Master)
			return err
		}); err != nil {
			ln.Close()
			return err
		}
		if err := writeOriginRoot(filepath.Join(filepath.Dir(path), "ca.pem"), root); err != nil {
			ln.Close()
			return err
		}
		local, err := listenOrigin(path)
		if err != nil {
			ln.Close()
			return err
		}
		private := &http.Server{Handler: http.HandlerFunc(a.API.OriginAuth), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
		defer private.Close()
		go func() { errc <- private.Serve(local) }()
	}
	go a.Sync.Run(ctx)
	go a.runJobs(ctx)
	go a.API.Commerce.Loop(ctx, a.jobInterval())
	go a.Backups.Run(ctx)
	go a.Access.Run(ctx)
	if a.Portal != nil {
		go a.Portal.Run(ctx)
	}
	defer srv.Close()
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		return nil
	case err := <-errc:
		return err
	}
}

// reloadRoutes reads the service routes again after a takeover brought
// tenants back; if that fails, the next minute's job does it.
func (a *App) reloadRoutes(ctx context.Context, host string) {
	if err := a.Routes.Reload(ctx); err != nil {
		a.Log.Error("service routes: reading them after a takeover failed", "host", host, "err", err)
	}
}

func (a *App) jobInterval() time.Duration {
	if a.Cfg.JobInterval > 0 {
		return a.Cfg.JobInterval
	}
	return time.Minute
}

// runJobs runs the tenant jobs once a minute (01 §5.6): the service routes, rescheduling,
// expired deletion grace, re-evaluation, idempotency key cleanup, event
// retention and dead session cleanup.
func (a *App) runJobs(ctx context.Context) {
	t := time.NewTicker(a.jobInterval())
	defer t.Stop()
	for {
		a.RunJobsOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunJobsOnce runs every tenant job once.
func (a *App) RunJobsOnce(ctx context.Context) {
	for _, j := range []struct {
		name string
		run  func(context.Context) error
	}{
		// First: until it ran once, every service address answers 503.
		{"service-routes", a.Routes.Reload}, {"meridian-key-uses", a.saveKeyUses},
		{"terms", a.API.Commerce.RunTerms}, {"reschedule", a.Sched.Reschedule}, {"expire-deletions", a.Tenants.ExpireDeletions},
		{"reevaluate", a.Status.ReevaluateAll}, {"idempotency-cleanup", a.Sched.CleanupKeys},
		{"event-retention", a.PruneEvents}, {"session-cleanup", a.API.PruneSessions}, {"user-session-cleanup", a.pruneUserSessions},
	} {
		if err := j.run(ctx); err != nil && ctx.Err() == nil {
			a.Log.Error("tenant job failed", "job", j.name, "err", err)
		}
	}
}

// eventPruneBatch bounds one retention pass so a long backlog is worked
// off over several minutes rather than in one long statement.
const eventPruneBatch = 10000

// PruneEvents deletes control-plane events past their retention
// (05 §2.5), at most eventPruneBatch per run; the next run continues.
func (a *App) PruneEvents(ctx context.Context) error {
	n, err := a.DB.PruneEvents(ctx, time.Now().Add(-resources.ControlEventRetention), eventPruneBatch)
	if err == nil && n > 0 {
		a.Log.Info("pruned events past retention", "count", n)
	}
	return err
}

// saveKeyUses writes down when the Meridian keys were last used; while the
// control plane is read-only it keeps them in memory.
func (a *App) saveKeyUses(ctx context.Context) error {
	if ro, err := a.API.ReadOnly(ctx); err != nil || ro {
		return err
	}
	return a.Routes.SaveUses(ctx)
}

// pruneUserSessions deletes the portal's dead sessions; there are none to
// keep in order while the portal is off.
func (a *App) pruneUserSessions(ctx context.Context) error {
	if a.Portal == nil {
		return nil
	}
	return a.Portal.PruneSessions(ctx)
}

// Close releases resources.
func (a *App) Close() {
	if a.cancelJobs != nil {
		a.cancelJobs()
	}
	a.DB.Close()
}

// importHook records the control-plane side of a resource a takeover
// imported (03 §3.7): a Tenant's id, slot and proxy; a Template's VMID; an
// AccessPoint's sequence number and its accounts' keys.
func importHook(ctx context.Context, tx pgx.Tx, host, kind, name string, spec []byte) ([]any, string, error) {
	switch kind {
	case resources.KindAccessPoint:
		n, err := tenants.ImportAccessPoint(ctx, tx, host, name, spec)
		if err != nil {
			return nil, "", err
		}
		if n > 0 {
			return []any{map[string]any{"accessPoint": name, "accountsRestored": n}}, "", nil
		}
		return nil, "", nil
	case resources.KindTenant:
		changes, err := tenants.Import(ctx, tx, host, name, spec)
		if errors.Is(err, tenants.ErrImportConflict) {
			return nil, err.Error(), nil
		}
		notes := make([]any, 0, len(changes))
		for _, c := range changes {
			notes = append(notes, c)
		}
		return notes, "", err
	case resources.KindTemplate:
		var t struct {
			VMID int `json:"vmid"`
		}
		if err := json.Unmarshal(spec, &t); err != nil {
			return nil, "", err
		}
		var holder string
		err := tx.QueryRow(ctx, `SELECT template_name FROM template_vmids WHERE host = $1 AND vmid = $2`, host, t.VMID).Scan(&holder)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			_, err = tx.Exec(ctx, `INSERT INTO template_vmids (host, vmid, template_name) VALUES ($1, $2, $3)`, host, t.VMID, name)
			return nil, "", err
		case err != nil:
			return nil, "", err
		case holder != name:
			return nil, fmt.Sprintf("VMID %d belongs to template %s", t.VMID, holder), nil
		}
	}
	return nil, "", nil
}
