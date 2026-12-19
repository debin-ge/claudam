package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/artifacts"
	"claudam/internal/control/enroll"
	"claudam/internal/control/fwconfirm"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func init() { extraRoutes = append(extraRoutes, (*Server).routesHosts) }

func (s *Server) routesHosts() {
	s.handle("POST /api/v1/hosts", s.postHost)
	s.handle("GET /api/v1/hosts", s.listHosts)
	s.handle("GET /api/v1/hosts/{h}", s.getHost)
	s.handle("POST /api/v1/hosts/{h}/enroll", s.enrollHost)
	s.handle("POST /api/v1/hosts/{h}/actions/reinstall-agent", s.reinstallAgent)
	s.handle("POST /api/v1/hosts/{h}/actions/probe-trial", s.probeTrial)
	s.handle("PUT /api/v1/hosts/{h}/agent-release", s.putAgentRelease)
	s.handle("POST /api/v1/hosts/{h}/actions/cordon", s.cordon(true))
	s.handle("POST /api/v1/hosts/{h}/actions/uncordon", s.cordon(false))
}

// nodeNameRe follows PVE's node name rule (a DNS label).
var (
	nodeNameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	bridgeRe   = regexp.MustCompile(`^vmbr[0-9]{1,4}$`)
)

func invalid(field, format string, args ...any) error {
	e := resources.Errf(resources.CodeSchemaInvalidValue, format, args...).WithDetail("field", field)
	return &HTTPError{Status: http.StatusBadRequest, Err: e}
}

type postHostReq struct {
	Name                   string   `json:"name"`
	Address                string   `json:"address"`
	SSHPort                int      `json:"sshPort" claudam:"optional"`
	HostNumber             int      `json:"hostNumber"`
	SSHHostKeyFingerprints []string `json:"sshHostKeyFingerprints"`
	PVECertFingerprint     string   `json:"pveCertFingerprint"`
	WANBridge              string   `json:"wanBridge" claudam:"optional"`
}

// postHost registers a host after comparing both fingerprints with what
// the host presents (03 §4.3).
func (s *Server) postHost(w http.ResponseWriter, r *http.Request) error {
	var req postHostReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	Target(r, resources.KindHostConfig, req.Name)
	if !nodeNameRe.MatchString(req.Name) {
		return invalid("name", "name must be the PVE node name")
	}
	ip := net.ParseIP(req.Address)
	if ip == nil || ip.To4() == nil {
		return invalid("address", "address must be an IPv4 address")
	}
	if req.SSHPort == 0 {
		req.SSHPort = 22
	}
	if req.SSHPort < 1 || req.SSHPort > 65535 {
		return invalid("sshPort", "sshPort out of range")
	}
	if req.HostNumber < 1 || req.HostNumber > 99 {
		return invalid("hostNumber", "hostNumber must be 1 to 99")
	}
	if req.WANBridge == "" {
		req.WANBridge = "vmbr0"
	}
	if !bridgeRe.MatchString(req.WANBridge) {
		return invalid("wanBridge", "wanBridge must name a Linux bridge (vmbrN)")
	}
	if len(req.SSHHostKeyFingerprints) == 0 {
		return invalid("sshHostKeyFingerprints", "at least one SSH host key fingerprint is required")
	}
	var fps []string
	for _, f := range req.SSHHostKeyFingerprints {
		n, err := enroll.NormalizeSSHFingerprint(f)
		if err != nil {
			return invalid("sshHostKeyFingerprints", "%v", err)
		}
		fps = append(fps, n)
	}
	pveFP, err := enroll.NormalizePVEFingerprint(req.PVECertFingerprint)
	if err != nil {
		return invalid("pveCertFingerprint", "%v", err)
	}
	h := pg.Host{Name: req.Name, HostNumber: req.HostNumber, Address: ip.String(), SSHPort: req.SSHPort, SSHHostKeyFPs: fps,
		PVECertFP: pveFP, WANBridge: req.WANBridge, Phase: enroll.PhaseRegistered}
	if s.Enroll != nil {
		if err := s.Enroll.CheckFingerprints(r.Context(), h); err != nil {
			var fe *enroll.FingerprintError
			if errors.As(err, &fe) {
				e := resources.Errf(resources.CodeConflict, "%s", fe.Error()).WithDetail("which", fe.What).WithDetail("seen", fe.Seen)
				return &HTTPError{Status: http.StatusConflict, Err: e}
			}
			return Errorf(http.StatusBadGateway, resources.CodeUnavailable, "cannot reach the host: %v", err)
		}
	}
	if err := s.DB.AddHost(r.Context(), h, ""); err != nil {
		if errors.Is(err, pg.ErrExists) {
			return Errorf(http.StatusConflict, resources.CodeUniquenessConflict, "a host with this name or host number exists")
		}
		return err
	}
	out, err := s.hostView(r.Context(), req.Name, false)
	if err != nil {
		return err
	}
	return Created(w, out)
}

func (s *Server) listHosts(w http.ResponseWriter, r *http.Request) error {
	hosts, err := s.DB.ListHosts(r.Context())
	if err != nil {
		return err
	}
	out := []any{}
	for _, h := range hosts {
		v, err := s.hostView(r.Context(), h.Name, false)
		if err != nil {
			return err
		}
		out = append(out, v)
	}
	return OK(w, map[string]any{"hosts": out})
}

// getHost is the host detail. facts are fetched from the agent only with
// ?facts=1 (up to 10 s); ETag is the HostConfig generation, for If-Match
// on PATCH config (03 §4.9).
func (s *Server) getHost(w http.ResponseWriter, r *http.Request) error {
	v, err := s.hostView(r.Context(), r.PathValue("h"), r.URL.Query().Get("facts") == "1")
	if err != nil {
		return err
	}
	var gen int64
	if cfg, ok := v["config"].(map[string]any); ok {
		gen, _ = cfg["generation"].(int64)
	}
	w.Header().Set("ETag", etag(gen))
	return OK(w, v)
}

// hostView is the host representation of 03 §4.3; capacity and
// schedulability come from the scheduler.
func (s *Server) hostView(ctx context.Context, name string, withFacts bool) (map[string]any, error) {
	h, err := s.DB.GetHost(ctx, name)
	if errors.Is(err, pg.ErrNotFound) {
		return nil, Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", name)
	}
	if err != nil {
		return nil, err
	}
	a, err := s.DB.GetAgent(ctx, name)
	if err != nil {
		return nil, err
	}
	tooOld, err := tooOldFor(ctx, s.DB, name, a.SchemaRevision)
	if err != nil {
		return nil, err
	}
	enr := map[string]any{"step": h.EnrollStep, "error": nil}
	if h.EnrollError != "" {
		enr["error"] = h.EnrollError
	}
	if s.Enroll != nil {
		enr["running"] = s.Enroll.Busy(name)
	}
	out := map[string]any{
		"name": h.Name, "address": h.Address, "sshPort": h.SSHPort, "hostNumber": h.HostNumber, "wanBridge": h.WANBridge,
		"phase": h.Phase, "connection": s.Connection(a.LastContactAt), "cordoned": h.Cordoned,
		"schedulable": false, "unschedulableReasons": []string{}, "enrollment": enr,
		"sshHostKeyFingerprints": h.SSHHostKeyFPs, "pveCertFingerprint": h.PVECertFP,
		"agent": map[string]any{"version": a.Version, "schemaRevision": a.SchemaRevision, "certPin": a.CertPin, "storeId": a.StoreID,
			"lastContactAt": a.LastContactAt, "bootId": a.BootID, "writeBlockedReason": a.WriteBlockedReason, "tooOldFor": tooOld},
		"config": nil, "facts": nil, "capacity": nil, "writeBlocked": a.WriteBlockedReason,
	}
	var suspended bool
	var streak int
	if err := s.DB.Pool.QueryRow(ctx, `SELECT proxy_swap_suspended, proxy_fail_streak FROM hosts WHERE name = $1`, name).Scan(&suspended, &streak); err != nil {
		return nil, err
	}
	out["proxySwap"] = map[string]any{"suspended": suspended, "failStreak": streak}
	// In this process only: empty after a restart (03 §4.9).
	fc := map[string]any{"running": false, "attempt": 0, "confirmedBy": fwconfirm.ConfirmedExternal}
	if s.Firewall != nil {
		fc["running"], fc["attempt"] = s.Firewall.State(name)
		fc["confirmedBy"] = s.Firewall.ConfirmedBy()
	}
	out["firewallConfirm"] = fc
	up := map[string]any{"running": false, "version": nil}
	if s.Sync != nil {
		if running, v := s.Sync.Upgrading(name); running {
			up["running"], up["version"] = true, v
		}
	}
	out["agentUpgrade"] = up
	if s.Sched != nil {
		if hs, err := s.Sched.Evaluate(ctx, s.DB.Pool, name); err == nil {
			out["schedulable"], out["unschedulableReasons"] = hs.Schedulable, hs.Reasons
			out["capacity"] = map[string]any{"cpu": hs.CPU, "memory": hs.Memory, "storage": hs.Storages,
				"slotsFree": hs.SlotsFree, "tenantsFit": hs.TenantsFit}
		}
	}
	if res, err := s.DB.GetResource(ctx, name, resources.KindHostConfig, name); err == nil {
		cfg := map[string]any{"generation": res.Generation, "spec": json.RawMessage(res.SpecBytes), "status": nil}
		if st, err := s.DB.GetStatus(ctx, name, resources.KindHostConfig, name); err == nil && len(st.Status) > 0 {
			cfg["status"] = st.Status
		}
		out["config"] = cfg
	}
	if withFacts && s.Sync != nil && s.Sync.Connected(name) {
		if c, err := s.Sync.Client(ctx, name); err == nil {
			fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var facts json.RawMessage
			if _, err := c.Do(fctx, http.MethodGet, "/v1/facts", nil, nil, "", &facts); err == nil {
				out["facts"] = facts
			}
			cancel()
			c.Close()
		}
	}
	return out, nil
}

type enrollReq struct {
	RootPassword string `json:"rootPassword" claudam:"optional"`
	Reenroll     bool   `json:"reenroll" claudam:"optional"`
}

// enrollHost starts an enrollment; the password lives only in this
// request's memory and the enrollment goroutine (03 §4.3).
func (s *Server) enrollHost(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req enrollReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	pw := []byte(req.RootPassword)
	req.RootPassword = ""
	if s.Enroll == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "enrollment is not available")
	}
	h, err := s.DB.GetHost(r.Context(), name)
	if errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", name)
	}
	if err != nil {
		return err
	}
	allowed := []string{enroll.PhaseRegistered, enroll.PhaseEnrollFailed}
	if req.Reenroll {
		allowed = append(allowed, enroll.PhaseConverging, "Ready", "Degraded", "Maintenance", "Paused")
		if len(pw) > 0 {
			clear(pw)
			return invalid("rootPassword", "a re-enrollment logs in with the key; no password")
		}
	} else if h.Phase != enroll.PhaseEnrollFailed && len(pw) == 0 {
		return invalid("rootPassword", "rootPassword is required")
	}
	// Take the host before moving it into Enrolling (03 §4.3): nothing can
	// take it between the two, which would leave it Enrolling with no
	// enrollment running.
	release, reserved := s.Enroll.Reserve(name)
	if !reserved {
		clear(pw)
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", enroll.ErrBusy)
	}
	ok, err := s.DB.BeginEnrollment(r.Context(), name, allowed)
	if err != nil {
		release()
		clear(pw)
		return err
	}
	if !ok {
		release()
		clear(pw)
		return Errorf(http.StatusConflict, resources.CodeConflict, "host %s is %s; enrollment is not possible now", name, h.Phase)
	}
	go func() {
		// EnrollReserved clears pw once used and releases the host.
		_ = s.Enroll.EnrollReserved(s.Jobs, name, pw, req.Reenroll, release)
	}()
	return Accepted(w, map[string]any{"name": name, "phase": enroll.PhaseEnrolling})
}

type reinstallReq struct {
	Confirm          string `json:"confirm"`
	RenewCertificate bool   `json:"renewCertificate" claudam:"optional"`
	ResetStore       bool   `json:"resetStore" claudam:"optional"`
	BundledVersion   bool   `json:"bundledVersion" claudam:"optional"`
}

func (s *Server) reinstallAgent(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req reinstallReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, name); err != nil {
		return err
	}
	if err := s.enrolledIdle(r, name, "reinstall"); err != nil {
		return err
	}
	// Checked here so a missing program is refused before the host is
	// touched (03 §4.3); Reinstall picks it again.
	art, err := s.Enroll.ReinstallVersion(r.Context(), name, req.BundledVersion)
	if errors.Is(err, enroll.ErrVersionUnavailable) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", err)
	}
	if err != nil {
		return err
	}
	o := enroll.ReinstallOptions{RenewCertificate: req.RenewCertificate, ResetStore: req.ResetStore, BundledVersion: req.BundledVersion}
	// The lock is taken before answering: a request racing this one gets
	// 409, and the host shows the reinstall running from the 202 on.
	if err := s.Enroll.StartReinstall(s.Jobs, name, o); errors.Is(err, enroll.ErrBusy) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", err)
	} else if err != nil {
		return err
	}
	return Accepted(w, map[string]any{"name": name, "reinstall": "started", "version": art.Version})
}

// enrolledIdle checks that a host is enrolled and that no enrollment,
// reinstall or trial runs for it (the SSH jobs, one at a time per host).
func (s *Server) enrolledIdle(r *http.Request, name, what string) error {
	h, err := s.DB.GetHost(r.Context(), name)
	if errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", name)
	}
	if err != nil {
		return err
	}
	switch h.Phase {
	case enroll.PhaseRegistered, enroll.PhaseEnrolling, enroll.PhaseEnrollFailed, "Removed":
		return Errorf(http.StatusConflict, resources.CodeConflict, "host %s is %s; enroll it first", name, h.Phase)
	}
	if s.Enroll == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "%s is not available", what)
	}
	if s.Enroll.Busy(name) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", enroll.ErrBusy)
	}
	return nil
}

type probeTrialReq struct {
	Confirm string `json:"confirm"`
}

// probeTrial starts the trial-write probe over SSH (03 §4.3). It changes
// PVE (a temporary VNet and VM, SDN applied twice), hence the confirm.
func (s *Server) probeTrial(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req probeTrialReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, name); err != nil {
		return err
	}
	if err := s.enrolledIdle(r, name, "the trial-write probe"); err != nil {
		return err
	}
	if err := s.Enroll.StartProbeTrial(s.Jobs, name); errors.Is(err, enroll.ErrBusy) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", err)
	} else if err != nil {
		return err
	}
	return Accepted(w, map[string]any{"name": name, "probeTrial": "started"})
}

func (s *Server) cordon(on bool) func(w http.ResponseWriter, r *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		name := r.PathValue("h")
		Target(r, resources.KindHostConfig, name)
		tag, err := s.DB.Pool.Exec(r.Context(), `UPDATE hosts SET cordoned = $2, updated_at = now() WHERE name = $1`, name, on)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", name)
		}
		return OK(w, map[string]any{"name": name, "cordoned": on})
	}
}

// putAgentRelease starts an agent upgrade (03 §3.4, §4.3).
func (s *Server) putAgentRelease(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req struct {
		Version string `json:"version"`
		Force   bool   `json:"force" claudam:"optional"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	h, err := s.DB.GetHost(ctx, name)
	if errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", name)
	}
	if err != nil {
		return err
	}
	switch h.Phase {
	case enroll.PhaseRegistered, enroll.PhaseEnrolling, enroll.PhaseEnrollFailed, "Removed":
		return Errorf(http.StatusConflict, resources.CodeConflict, "host %s is %s; enroll it first", name, h.Phase)
	}
	if err := s.CheckHostWritable(ctx, name); err != nil {
		return err
	}
	art, err := artifacts.Get(ctx, s.DB, req.Version)
	if errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "version %s is not in the artifact library", req.Version)
	}
	if err != nil {
		return err
	}
	if !req.Force {
		var reason string
		err := s.DB.Pool.QueryRow(ctx, `SELECT reason FROM failed_releases WHERE host = $1 AND sha256 = $2`, name, art.SHA256).Scan(&reason)
		if err == nil {
			return Errorf(http.StatusConflict, resources.CodeConflict, "version %s failed on %s before (%s); use force to try again",
				req.Version, name, reason)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if s.Sync == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "no syncer")
	}
	if !s.Sync.BeginUpgrade(name, art.Version) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "an upgrade of %s is already running", name)
	}
	// Checked after taking the upgrade: a layout migration takes the host
	// before it checks for upgrades (migrateLayout).
	if s.Enroll != nil && s.Enroll.Busy(name) {
		s.Sync.EndUpgrade(name)
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", enroll.ErrBusy)
	}
	rel := ccsync.Release{Version: art.Version, SHA256: art.SHA256, Signature: art.Signature, Path: art.Path, Force: req.Force}
	go func() {
		defer s.Sync.EndUpgrade(name)
		_ = s.Sync.UpgradeAgent(s.Jobs, name, rel)
	}()
	return Accepted(w, map[string]any{"version": art.Version, "sha256": art.SHA256})
}
