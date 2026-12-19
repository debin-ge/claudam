package fakepve

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// InstallSim answers the install shell (04 §7.3a) the way the shell in a
// work VM does: one lock per VM held while an item runs, a state file per
// name and revision that outlives the agent, start answering done for an
// installed item and running while the lock is held, status reading the
// state file or reporting running or absent. The answers have the bytes
// the real shell prints (python's json.dumps with sorted keys for status,
// the runner's printf line for an installed item). It holds no secrets.
type InstallSim struct {
	mu       sync.Mutex
	outcomes map[string][]InstallOutcome // by name.revision; the last one repeats
	vms      map[int]*installVM
	inputs   []string
}

// InstallOutcome is how one run of an item ends. The zero value is a
// successful run that ends at once.
type InstallOutcome struct {
	// State is done (default), failed or timeout.
	State string
	// Stage defaults to verify for done and script otherwise.
	Stage string
	// Exit defaults to 0 for done, 1 for failed and 124 for timeout.
	Exit int
	// Seconds is the recorded duration.
	Seconds int
	// Tail is the end of the item's log, reported on failed and timeout.
	Tail string
	// Duration is how long the run takes; Hang never ends it (until
	// Reboot).
	Duration time.Duration
	Hang     bool
	// Garbage, when set, is what status answers once the run ended, in
	// place of the state.
	Garbage string
}

type installVM struct {
	run    *installRun
	states map[string]string // name.revision → the state file
	starts map[string]int
}

type installRun struct {
	key     string
	out     InstallOutcome
	started time.Time
}

// NewInstallSim returns a simulator with every item succeeding.
func NewInstallSim() *InstallSim {
	return &InstallSim{outcomes: map[string][]InstallOutcome{}, vms: map[int]*installVM{}}
}

// Set queues the outcomes of the next runs of an item; the last one
// repeats.
func (s *InstallSim) Set(name string, rev int64, out ...InstallOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcomes[installKey(name, rev)] = out
}

// Starts counts the runs of an item started in vmid.
func (s *InstallSim) Starts(vmid int, name string, rev int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.vms[vmid]; v != nil {
		return v.starts[installKey(name, rev)]
	}
	return 0
}

// Running reports whether a run holds the lock in vmid.
func (s *InstallSim) Running(vmid int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.vms[vmid]
	if v == nil {
		return false
	}
	s.settle(v)
	return v.run != nil
}

// Reboot ends the run in vmid without a state file, as a reset of the VM
// does; the state files of finished runs stay.
func (s *InstallSim) Reboot(vmid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.vms[vmid]; v != nil {
		v.run = nil
	}
}

// Release lets a hanging or slow run in vmid end now with its outcome.
func (s *InstallSim) Release(vmid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.vms[vmid]; v != nil && v.run != nil {
		v.run.out.Hang, v.run.out.Duration = false, 0
		s.settle(v)
	}
}

// Forget drops everything in vmid, as a new incarnation of the VM.
func (s *InstallSim) Forget(vmid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.vms, vmid)
}

// Inputs are the shell inputs received, in order.
func (s *InstallSim) Inputs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.inputs...)
}

func installKey(name string, rev int64) string { return name + "." + strconv.FormatInt(rev, 10) }

// Handle answers an install call; ok is false for any other command.
func (s *InstallSim) Handle(vmid int, cmd []string, input []byte) (GuestResult, bool) {
	if len(cmd) != 2 || cmd[0] != "/bin/sh" || cmd[1] != "-s" || !strings.HasPrefix(string(input), "NAME=") {
		return GuestResult{}, false
	}
	var name, rev, timeout string
	for _, l := range strings.SplitN(string(input), "\n", 4)[:3] {
		k, val, _ := strings.Cut(l, "=")
		switch k {
		case "NAME":
			name = val
		case "REV":
			rev = val
		case "TIMEOUT":
			timeout = val
		}
	}
	r, err := strconv.ParseInt(rev, 10, 64)
	if name == "" || err != nil {
		return GuestResult{Exit: 2, Stderr: "bad header"}, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs = append(s.inputs, string(input))
	v := s.vms[vmid]
	if v == nil {
		v = &installVM{states: map[string]string{}, starts: map[string]int{}}
		s.vms[vmid] = v
	}
	s.settle(v)
	key := installKey(name, r)
	if timeout != "" {
		return GuestResult{Stdout: s.start(v, key) + "\n"}, true
	}
	return GuestResult{Stdout: s.status(v, key) + "\n"}, true
}

// settle writes the state file of a run that has ended.
func (s *InstallSim) settle(v *installVM) {
	r := v.run
	if r == nil || r.out.Hang || time.Since(r.started) < r.out.Duration {
		return
	}
	v.run = nil
	o := r.out
	st := o.State
	if st == "" {
		st = "done"
	}
	stage, exit := o.Stage, o.Exit
	if stage == "" {
		stage = "script"
		if st == "done" {
			stage = "verify"
		}
	}
	if exit == 0 {
		switch st {
		case "failed":
			exit = 1
		case "timeout":
			exit = 124
		}
	}
	state := fmt.Sprintf(`{"schema":1,"state":"%s","stage":"%s","exit":%d,"seconds":%d}`, st, stage, exit, o.Seconds)
	if o.Garbage != "" {
		state = "garbage:" + o.Garbage
	}
	v.states[r.key] = state
	if o.Tail != "" {
		v.states[r.key+".tail"] = o.Tail
	}
}

func (s *InstallSim) start(v *installVM, key string) string {
	if st, ok := v.states[key]; ok && strings.Contains(st, `"state":"done"`) {
		return st
	}
	if v.run != nil {
		return `{"schema":1,"state":"running"}`
	}
	delete(v.states, key)
	delete(v.states, key+".tail")
	out := InstallOutcome{}
	if q := s.outcomes[key]; len(q) > 0 {
		out = q[0]
		if len(q) > 1 {
			s.outcomes[key] = q[1:]
		}
	}
	v.run = &installRun{key: key, out: out, started: time.Now()}
	v.starts[key]++
	s.settle(v)
	return `{"schema":1,"state":"started"}`
}

func (s *InstallSim) status(v *installVM, key string) string {
	st, ok := v.states[key]
	if !ok {
		if v.run != nil {
			return fmt.Sprintf(`{"schema": 1, "seconds": %d, "state": "running"}`, int(time.Since(v.run.started).Seconds()))
		}
		return `{"schema": 1, "state": "absent"}`
	}
	if g, ok := strings.CutPrefix(st, "garbage:"); ok {
		return g
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(st), &m)
	if m["state"] == "failed" || m["state"] == "timeout" {
		m["tail"] = v.states[key+".tail"]
	}
	return pyDumps(m)
}

// pyDumps prints a flat object the way python's json.dumps(sort_keys=True)
// does: ", " and ": " separators, non-ASCII escaped.
func pyDumps(m map[string]any) string {
	b, _ := json.Marshal(m) // sorted keys
	var out strings.Builder
	inStr, esc := false, false
	for _, c := range string(b) {
		switch {
		case inStr:
			if c > 0x7e {
				fmt.Fprintf(&out, `\u%04x`, c)
				continue
			}
			out.WriteRune(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
			out.WriteRune(c)
		case c == ',' || c == ':':
			out.WriteRune(c)
			out.WriteByte(' ')
		default:
			out.WriteRune(c)
		}
	}
	return out.String()
}
