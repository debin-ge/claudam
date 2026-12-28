package fakepve

import (
	"time"
)

// RRD history of VMs (07 §2.43): GET /nodes/{node}/qemu/{vmid}/rrddata.
// Buckets follow pve-cluster PVE/RRD.pm for the pve-vm-9.0 format: the
// resolution and count per timeframe, the start aligned to the resolution,
// and a last bucket that holds only "time" dropped.

// RRDFunc returns the fields of one bucket (without "time"); nil or an
// empty map means the bucket has no data (the VM was stopped).
type RRDFunc func(t int64, cf string, step int) map[string]any

var rrdSetup = map[string][2]int64{
	"hour":   {60, 60},
	"day":    {60, 1440},
	"week":   {1800, 336},
	"month":  {1800, 1440},
	"year":   {21600, 1440},
	"decade": {604800, 570},
}

// SetRRD sets the history generator of a VM; nil restores the default.
// The data outlives the VM, as the RRD file does on PVE.
func (s *Server) SetRRD(vmid int, f RRDFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rrd == nil {
		s.rrd = map[int]RRDFunc{}
	}
	if f == nil {
		delete(s.rrd, vmid)
		return
	}
	s.rrd[vmid] = f
}

// SetRRDNow fixes the time the history is read at (zero: the real time).
func (s *Server) SetRRDNow(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rrdNow = t
}

// defaultRRD is a flat, plausible series for VMs without a generator.
func defaultRRD(_ int64, cf string, _ int) map[string]any {
	cpu := 0.05
	if cf == "MAX" {
		cpu = 0.2
	}
	return map[string]any{"maxcpu": 4, "cpu": cpu, "maxmem": 4294967296, "mem": 1073741824, "memhost": 1073741824,
		"maxdisk": 42949672960, "disk": 0, "netin": 1200.5, "netout": 800.25, "diskread": 0, "diskwrite": 4096,
		"pressurecpusome": 0.1, "pressurecpufull": 0, "pressureiosome": 0.2, "pressureiofull": 0.1,
		"pressurememorysome": 0, "pressurememoryfull": 0}
}

func (s *Server) rrdData(q req, vmid int) (any, error) {
	tf := q.get("timeframe")
	setup, ok := rrdSetup[tf]
	if !ok {
		return nil, paramErr("timeframe", "value '"+tf+"' does not have a value in the enumeration 'hour, day, week, month, year, decade'")
	}
	cf := q.get("cf")
	if cf == "" {
		cf = "AVERAGE"
	}
	if cf != "AVERAGE" && cf != "MAX" {
		return nil, paramErr("cf", "value '"+cf+"' does not have a value in the enumeration 'AVERAGE, MAX'")
	}
	s.mu.Lock()
	if rec, ok := s.rrdReplay[vmid][tf+"/"+cf]; ok {
		s.mu.Unlock()
		out := make([]any, len(rec))
		for i, m := range rec {
			out[i] = m
		}
		return out, nil
	}
	f := s.rrd[vmid]
	_, exists := s.vms[vmid]
	now := s.rrdNow
	s.mu.Unlock()
	if f == nil {
		if !exists {
			return nil, errf(500, "RRD error: opening '/var/lib/rrdcached/db/pve-vm-9.0/%d': No such file or directory", vmid)
		}
		f = defaultRRD
	}
	if now.IsZero() {
		now = time.Now()
	}
	reso, count := setup[0], setup[1]
	ctime := reso * (now.Unix() / reso)
	start := ctime - reso*count
	out := []any{}
	for t := start; t < ctime; t += reso {
		e := map[string]any{"time": t}
		for k, v := range f(t, cf, int(reso)) {
			e[k] = v
		}
		out = append(out, e)
	}
	if n := len(out); n > 0 && len(out[n-1].(map[string]any)) == 1 {
		out = out[:n-1]
	}
	return out, nil
}

// SetRRDReplay answers rrddata for a VM with recorded PVE answers, keyed
// "<timeframe>/<cf>" (e.g. "day/AVERAGE"), returned as they are. A
// timeframe/cf without a recording falls back to the generator.
func (s *Server) SetRRDReplay(vmid int, rec map[string][]map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rrdReplay == nil {
		s.rrdReplay = map[int]map[string][]map[string]any{}
	}
	s.rrdReplay[vmid] = rec
}
