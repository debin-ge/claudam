package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"claudam/internal/agent/server"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Work VM monitoring (03 §2.1, 08 rule 5.26): the history PVE keeps itself
// (rrddata, 07 §2.43), read on request. Read-only: no execution queue, no
// Guest Agent, no status, no events.

// metricRange is how one range of the admin UI maps onto PVE's timeframes.
type metricRange struct {
	timeframe string
	step      int           // seconds per bucket for that timeframe (07 §2.43)
	span      time.Duration // keep only points later than last-span; 0 keeps all
}

var metricRanges = map[string]metricRange{
	"30m": {"hour", 60, 30 * time.Minute},
	"1h":  {"hour", 60, 0},
	"24h": {"day", 60, 0},
	"3d":  {"week", 1800, 72 * time.Hour},
	"7d":  {"week", 1800, 0},
}

// metricsReadTimeout bounds each read from PVE (a variable for tests).
var metricsReadTimeout = 10 * time.Second

const (
	metricsCacheTTL = 15 * time.Second
	// metricsMaxPoints bounds what is kept from one PVE answer; the largest
	// timeframe used returns 1440 buckets.
	metricsMaxPoints = 2000
)

// MetricPoint is one time bucket. Missing or unusable values are null.
type MetricPoint struct {
	T         int64    `json:"t"`
	CPU       *float64 `json:"cpu"`
	CPUMax    *float64 `json:"cpuMax"`
	Mem       *float64 `json:"mem"`
	NetIn     *float64 `json:"netIn"`
	NetOut    *float64 `json:"netOut"`
	DiskRead  *float64 `json:"diskRead"`
	DiskWrite *float64 `json:"diskWrite"`
	PSICPU    *float64 `json:"psiCpu"`
	PSIIO     *float64 `json:"psiIo"`
	PSIMem    *float64 `json:"psiMem"`
}

// WorkMetrics is the answer of GET /v1/metrics/tenants/{name}/work.
type WorkMetrics struct {
	VMID        int           `json:"vmid"`
	Range       string        `json:"range"`
	StepSeconds int           `json:"stepSeconds"`
	CollectedAt string        `json:"collectedAt"`
	Points      []MetricPoint `json:"points"`
}

type metricsCacheEntry struct {
	at  time.Duration // monotonic
	run string
	v   WorkMetrics
}

// metricsCache keeps the last answer per tenant and range for
// metricsCacheTTL; the zero value is ready to use.
type metricsCache struct {
	mu sync.Mutex
	m  map[string]metricsCacheEntry
}

func (c *metricsCache) get(key, run string, now time.Duration) (WorkMetrics, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || e.run != run || now-e.at >= metricsCacheTTL || now < e.at {
		return WorkMetrics{}, false
	}
	return e.v, true
}

func (c *metricsCache) put(key, run string, now time.Duration, v WorkMetrics) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]metricsCacheEntry{}
	}
	for k, e := range c.m { // drop stale entries so the map stays small
		if now-e.at >= metricsCacheTTL || e.run != run {
			delete(c.m, k)
		}
	}
	c.m[key] = metricsCacheEntry{at: now, run: run, v: v}
}

func noWorkVM(name string) error {
	return &server.HTTPError{Status: http.StatusNotFound,
		Err: resources.Errf(resources.CodeNotFound, "tenant %s has no work VM", name).WithDetail("reason", "NoWorkVM")}
}

// WorkMetrics implements GET /v1/metrics/tenants/{name}/work (03 §2.1).
func (a *Agent) WorkMetrics(ctx context.Context, name, rng string) (any, error) {
	mr, ok := metricRanges[rng]
	if !ok {
		return nil, resources.Errf(resources.CodeSchemaInvalidValue, "range must be one of 30m, 1h, 24h, 3d, 7d").WithDetail("field", "range")
	}
	r, err := a.DB.GetResource(ctx, resources.KindTenant, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, server.NotFound("Tenant/%s", name)
	}
	if err != nil {
		return nil, err
	}
	var spec resources.TenantSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return nil, err
	}
	if spec.State == resources.StateAbsent {
		return nil, server.NotFound("Tenant/%s", name)
	}
	if st, err := a.DB.GetStatus(ctx, resources.KindTenant, name); err == nil && st.Phase == resources.TenantDeleted {
		return nil, server.NotFound("Tenant/%s", name)
	}
	vmid := spec.Work.VMID
	if vmid <= 0 {
		return nil, noWorkVM(name)
	}
	key := name + "/" + rng
	run := a.clock.Run()
	if v, ok := a.metrics.get(key, run, a.clock.Mono()); ok && v.VMID == vmid {
		return v, nil
	}
	rctx, cancel := context.WithTimeout(ctx, metricsReadTimeout)
	defer cancel()
	vs, err := a.PVE.VMStatus(rctx, vmid)
	if err != nil {
		return nil, err
	}
	if !vs.Exists {
		return nil, noWorkVM(name)
	}
	avg, err := a.PVE.RRDData(rctx, vmid, mr.timeframe, "AVERAGE")
	if err != nil {
		return nil, err
	}
	rctx2, cancel2 := context.WithTimeout(ctx, metricsReadTimeout)
	defer cancel2()
	peak, err := a.PVE.RRDData(rctx2, vmid, mr.timeframe, "MAX")
	if err != nil {
		return nil, err
	}
	v := WorkMetrics{VMID: vmid, Range: rng, StepSeconds: mr.step,
		CollectedAt: a.clock.Now().UTC().Format(time.RFC3339), Points: buildMetricPoints(avg, peak, mr.span)}
	a.metrics.put(key, run, a.clock.Mono(), v)
	return v, nil
}

// buildMetricPoints turns PVE's AVERAGE and MAX buckets into points. Only
// whitelisted fields are taken; a value that is not a finite, non-negative
// number becomes null; buckets without a usable time are dropped.
func buildMetricPoints(avg, peak []map[string]any, span time.Duration) []MetricPoint {
	maxCPU := map[int64]*float64{}
	for _, m := range capBuckets(peak) {
		if t, ok := bucketTime(m); ok {
			maxCPU[t] = metricNum(m["cpu"])
		}
	}
	seen := map[int64]bool{}
	out := []MetricPoint{}
	for _, m := range capBuckets(avg) {
		t, ok := bucketTime(m)
		if !ok || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, MetricPoint{T: t, CPU: metricNum(m["cpu"]), CPUMax: maxCPU[t], Mem: metricNum(m["mem"]),
			NetIn: metricNum(m["netin"]), NetOut: metricNum(m["netout"]),
			DiskRead: metricNum(m["diskread"]), DiskWrite: metricNum(m["diskwrite"]),
			PSICPU: metricNum(m["pressurecpusome"]), PSIIO: metricNum(m["pressureiosome"]), PSIMem: metricNum(m["pressurememorysome"])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	if span > 0 && len(out) > 0 {
		from := out[len(out)-1].T - int64(span/time.Second)
		i := sort.Search(len(out), func(i int) bool { return out[i].T > from })
		out = out[i:]
	}
	return out
}

func capBuckets(b []map[string]any) []map[string]any {
	if len(b) > metricsMaxPoints {
		return b[len(b)-metricsMaxPoints:]
	}
	return b
}

func bucketTime(m map[string]any) (int64, bool) {
	f := metricNum(m["time"])
	if f == nil || *f <= 0 || *f != math.Trunc(*f) || *f > 1<<40 {
		return 0, false
	}
	return int64(*f), true
}

func metricNum(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case json.Number:
		g, err := x.Float64()
		if err != nil {
			return nil
		}
		f = g
	case string:
		g, err := strconv.ParseFloat(x, 64)
		if err != nil {
			return nil
		}
		f = g
	default:
		return nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return nil
	}
	return &f
}
