// Package observers runs the agent's read-only patrols of the host (01
// §9.4; 04 §4.7): orphans every 30 seconds, time sync, storage space, SSD
// wear, the agent certificate, root's second factor and the PVE version.
// Each item is only reported: the result is stored locally, an event is
// recorded when it turns bad, and the HostConfig controller turns the
// stored results into its health conditions.
package observers

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/executors/host"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Thresholds (02 §9).
const (
	// TODO(owner): thresholds proposed in 04 §4.7 (TODO-owner.md M6).
	WearHighPercent   = 80
	LowSpaceFreeRatio = 0.15
	CertExpiringSoon  = 14 * 24 * time.Hour
	TestedPVEPrefix   = "9.3."
	Tick              = 30 * time.Second
)

// Observation is the last result of one item.
type Observation struct {
	// Status is True, False or Unknown (not readable yet).
	Status  string          `json:"status"`
	Reason  string          `json:"reason,omitempty"`
	Message string          `json:"message,omitempty"`
	Details json.RawMessage `json:"details,omitempty"`
	At      string          `json:"at"`
}

// MetaKey holds the observations as a map condition type → Observation.
const MetaKey = "host_observations"

// Load reads the stored observations.
func Load(tx *sqlite.Tx) (map[string]Observation, error) {
	out := map[string]Observation{}
	raw, err := tx.Meta(MetaKey)
	if err != nil || raw == "" {
		return out, err
	}
	return out, json.Unmarshal([]byte(raw), &out)
}

// Conditions is the order the HostConfig status lists them in.
var Conditions = []string{resources.CondTimeSynced, resources.CondDisksHealthy, resources.CondStorageSpaceOK,
	resources.CondCertificateValid, resources.CondRootLoginProtected, resources.CondNoOrphans, resources.CondPVEVersionSupported}

// events is the event recorded when an item turns bad.
var events = map[string]string{
	resources.CondTimeSynced:          resources.EvHostTimeUnsynced,
	resources.CondDisksHealthy:        resources.EvHostDiskWearHigh,
	resources.CondStorageSpaceOK:      resources.EvHostStorageLow,
	resources.CondCertificateValid:    resources.EvHostCertExpiring,
	resources.CondRootLoginProtected:  resources.EvHostRootNoSecondFactor,
	resources.CondPVEVersionSupported: resources.EvHostPVEVersionUntested,
}

// Observers runs the items when they are due.
type Observers struct {
	A   *agent.Agent
	Run host.Runner
	// Every overrides the interval of an item (tests); keys are the
	// condition types.
	Every map[string]time.Duration

	mu  sync.Mutex
	due map[string]time.Duration
}

// every is 01 §9.4.
var every = map[string]time.Duration{
	resources.CondNoOrphans:           30 * time.Second,
	resources.CondTimeSynced:          30 * time.Minute,
	resources.CondStorageSpaceOK:      10 * time.Minute,
	resources.CondDisksHealthy:        6 * time.Hour,
	resources.CondCertificateValid:    24 * time.Hour,
	resources.CondRootLoginProtected:  24 * time.Hour,
	resources.CondPVEVersionSupported: 24 * time.Hour,
}

// Register starts the observers with the agent.
func Register(a *agent.Agent, run host.Runner) *Observers {
	o := &Observers{A: a, Run: run}
	a.OnRun(o.loop)
	return o
}

func (o *Observers) loop(ctx context.Context) {
	for {
		o.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-o.A.Clock().After(Tick):
		}
	}
}

// RunOnce runs every item that is due, then lets HostConfig re-read.
func (o *Observers) RunOnce(ctx context.Context) {
	o.mu.Lock()
	if o.due == nil {
		o.due = map[string]time.Duration{}
	}
	o.mu.Unlock()
	ran := false
	for _, typ := range Conditions {
		now := o.A.Clock().Mono()
		o.mu.Lock()
		due, seen := o.due[typ]
		o.mu.Unlock()
		if seen && now < due {
			continue
		}
		obs := o.observe(ctx, typ)
		d := every[typ]
		if v, ok := o.Every[typ]; ok {
			d = v
		}
		o.mu.Lock()
		o.due[typ] = o.A.Clock().Mono() + d
		o.mu.Unlock()
		if obs == nil {
			continue
		}
		if err := o.save(ctx, typ, *obs); err != nil {
			o.A.Log().Warn("observer: save", "item", typ, "err", err)
			continue
		}
		ran = true
	}
	if ran {
		o.A.Enqueue(resources.KindHostConfig, o.A.Identity().Node)
	}
}

func (o *Observers) observe(ctx context.Context, typ string) *Observation {
	var obs Observation
	var err error
	switch typ {
	case resources.CondNoOrphans:
		// Nothing is declared before the HostConfig (a new host, or a new
		// store awaiting the reseed): everything would look orphaned.
		if declared, derr := o.hostDeclared(ctx); derr != nil || !declared {
			if derr != nil {
				o.A.Log().Warn("observer failed", "item", typ, "err", derr)
			}
			return nil
		}
		obs, err = o.orphans(ctx)
	case resources.CondTimeSynced:
		obs = o.timeSynced(ctx)
	case resources.CondStorageSpaceOK:
		obs, err = o.storage(ctx)
	case resources.CondDisksHealthy:
		obs = o.disks(ctx)
	case resources.CondCertificateValid:
		obs = o.certificate()
	case resources.CondRootLoginProtected:
		obs = o.rootTFA()
	case resources.CondPVEVersionSupported:
		obs, err = o.pveVersion(ctx)
	}
	if err != nil {
		// A read failure (PVE unreachable) keeps the last result.
		o.A.Log().Warn("observer failed", "item", typ, "err", err)
		return nil
	}
	return &obs
}

// save stores obs and records the event when the item turns bad.
func (o *Observers) save(ctx context.Context, typ string, obs Observation) error {
	obs.At = o.A.Clock().Now().UTC().Format(time.RFC3339)
	return o.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		all, err := Load(tx)
		if err != nil {
			return err
		}
		prev, had := all[typ]
		all[typ] = obs
		b, err := json.Marshal(all)
		if err != nil {
			return err
		}
		if err := tx.SetMeta(MetaKey, string(b)); err != nil {
			return err
		}
		code := events[typ]
		if code == "" || obs.Status != resources.CondFalse || (had && prev.Status == resources.CondFalse && prev.Reason == obs.Reason) {
			return nil
		}
		var details map[string]any
		_ = json.Unmarshal(obs.Details, &details)
		if details == nil {
			details = map[string]any{}
		}
		details["reason"] = obs.Reason
		return reconcile.AppendEvent(tx, code, resources.KindHostConfig, o.A.Identity().Node, obs.Message, details)
	})
}

func ok() Observation {
	return Observation{Status: resources.CondTrue, Reason: resources.ReasonHealthy}
}

func bad(reason, msg string, details any) Observation {
	o := Observation{Status: resources.CondFalse, Reason: reason, Message: msg}
	if details != nil {
		o.Details, _ = json.Marshal(details)
	}
	return o
}

func unknown(msg string) Observation {
	return Observation{Status: resources.CondUnknown, Reason: resources.ReasonNotEvaluated, Message: msg}
}

// ---------- items ----------

func (o *Observers) timeSynced(ctx context.Context) Observation {
	out, err := o.Run.Run(ctx, nil, "timedatectl", "show", "-p", "NTPSynchronized", "--value")
	if err != nil {
		return unknown("timedatectl: " + err.Error())
	}
	if strings.TrimSpace(string(out)) != "yes" {
		return bad("NotSynchronized", "the system clock is not synchronized", nil)
	}
	return ok()
}

// storages are the storages the platform uses: local and the data disks.
func (o *Observers) storages(ctx context.Context) []string {
	ids := []string{"local"}
	r, err := o.A.DB.GetResource(ctx, resources.KindHostConfig, o.A.Identity().Node)
	if err != nil {
		return ids
	}
	var spec resources.HostConfigSpec
	if json.Unmarshal(r.SpecBytes, &spec) == nil {
		for _, d := range spec.Storage.DataDisks {
			ids = append(ids, d.Name)
		}
	}
	return ids
}

func (o *Observers) storage(ctx context.Context) (Observation, error) {
	var low []map[string]any
	for _, id := range o.storages(ctx) {
		st, err := o.A.PVE.StorageStatus(ctx, id)
		if err != nil {
			return Observation{}, err
		}
		if !st.Active || st.Total <= 0 {
			continue
		}
		free := float64(st.Total-st.Used) / float64(st.Total)
		if free < LowSpaceFreeRatio {
			low = append(low, map[string]any{"storage": id, "totalBytes": st.Total, "usedBytes": st.Used})
		}
	}
	if len(low) > 0 {
		return bad("LowSpace", fmt.Sprintf("%d storage(s) have less than %.0f%% free", len(low), LowSpaceFreeRatio*100),
			map[string]any{"storages": low}), nil
	}
	return ok(), nil
}

func (o *Observers) disks(ctx context.Context) Observation {
	list, err := host.ListDisks(ctx, o.Run, o.A.Paths())
	if err != nil {
		return bad("Unreadable", "cannot list disks: "+err.Error(), nil)
	}
	// Direct disks and the disks behind a RAID controller are judged
	// alike; a virtual disk counts as unreadable only when nothing could
	// be read behind it either (04 §4.7).
	direct, physical, unreadableDevs := host.ReadHealth(ctx, o.Run, list)
	var wear, failing, unreadable []map[string]any
	judge := func(name string, raw map[string]any) {
		state, w := host.HealthSummary(raw)
		entry := map[string]any{"disk": name}
		if w != nil {
			entry["wearPercent"] = *w
		}
		switch {
		case state == "failing":
			failing = append(failing, entry)
		case state == "unknown" && w == nil:
			unreadable = append(unreadable, entry)
		case w != nil && *w >= WearHighPercent:
			wear = append(wear, entry)
		}
	}
	diskName := func(d host.BlockDisk) string {
		if id := host.PreferredByID(d.ByID); id != "" {
			return id
		}
		return d.Name
	}
	for _, d := range list {
		if h, ok := direct[d.Name]; ok {
			judge(diskName(d), h.Raw)
		}
	}
	for _, pd := range physical {
		judge(pd.Device+" "+pd.Serial, pd.Raw)
	}
	for _, d := range list {
		if slices.Contains(unreadableDevs, d.Name) {
			unreadable = append(unreadable, map[string]any{"disk": diskName(d)})
		}
	}
	switch {
	case len(failing) > 0:
		return bad("SmartFailing", "SMART reports a failing disk", map[string]any{"disks": failing})
	case len(wear) > 0:
		return bad("WearHigh", fmt.Sprintf("SSD wear at or above %d%%", WearHighPercent), map[string]any{"disks": wear})
	case len(unreadable) > 0:
		return bad("Unreadable", "SMART data cannot be read", map[string]any{"disks": unreadable})
	}
	return ok()
}

func (o *Observers) certificate() Observation {
	b, err := os.ReadFile(o.A.Paths().TLSCert())
	if err != nil {
		return unknown("no agent certificate: " + err.Error())
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return unknown("agent certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return unknown("agent certificate: " + err.Error())
	}
	now := o.A.Clock().Now()
	details := map[string]any{"notAfter": cert.NotAfter.UTC().Format(time.RFC3339)}
	switch {
	case !now.Before(cert.NotAfter):
		return bad("Expired", "the agent certificate has expired", details)
	case cert.NotAfter.Sub(now) < CertExpiringSoon:
		return bad("ExpiringSoon", "the agent certificate expires within 14 days", details)
	}
	return ok()
}

// rootTFA asks whether PVE wants a second factor from root@pam at login
// (04 §4.7, 07 §2.18). A tfa.cfg that cannot be read or parsed counts as
// none, with the reason in the details.
func (o *Observers) rootTFA() Observation {
	has, err := host.ReadRootSecondFactor(o.A.Paths().Abs(host.TFAConfigPath))
	if has {
		return ok()
	}
	if err != nil {
		return bad("NoSecondFactor", "root@pam has no second factor configured", map[string]any{"error": err.Error()})
	}
	return bad("NoSecondFactor", "root@pam has no second factor configured", nil)
}

func (o *Observers) pveVersion(ctx context.Context) (Observation, error) {
	v, err := o.A.PVE.Version(ctx)
	if err != nil {
		return Observation{}, err
	}
	if !strings.HasPrefix(v, TestedPVEPrefix) {
		return bad("Untested", "PVE "+v+" is outside the tested "+TestedPVEPrefix+"x series", map[string]any{"version": v}), nil
	}
	return ok(), nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
