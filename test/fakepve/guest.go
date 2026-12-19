package fakepve

import (
	"encoding/json"
	"strings"
	"time"
)

// GuestAgentCalls counts the Guest Agent requests made to vmid (ping, exec,
// exec-status, file writes), whether or not the agent answered.
func (s *Server) GuestAgentCalls(vmid int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentCalls[vmid]
}

// GuestResult is the outcome of a guest command.
type GuestResult struct {
	Exit   int
	Stdout string
	Stderr string
	// Delay before the command finishes.
	Delay time.Duration
	// Hang keeps the command running forever.
	Hang bool
}

// GuestHandler runs a command inside a VM.
type GuestHandler func(vmid int, cmd []string, input []byte) GuestResult

type execState struct {
	done   bool
	result GuestResult
}

// Guest Agent limits (07 §2.1).
const (
	MaxExecInput = 64 * 1024
	MaxFileWrite = 60 * 1024
)

func (s *Server) guestReady(vm *VM) bool {
	if vm.Status != "running" {
		return false
	}
	a := vm.Config["agent"]
	if a == "" || strings.HasPrefix(a, "0") || strings.HasPrefix(a, "enabled=0") {
		return false
	}
	return !time.Now().Before(vm.GuestReadyAt)
}

func (s *Server) routeAgent(q req, vmid int, p []string) (any, error) {
	if len(p) == 0 {
		return nil, errf(501, "not implemented")
	}
	s.mu.Lock()
	if s.agentCalls == nil {
		s.agentCalls = map[int]int{}
	}
	s.agentCalls[vmid]++
	vm, err := s.vm(vmid)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if !s.guestReady(vm) {
		s.mu.Unlock()
		return nil, errf(500, "QEMU guest agent is not running")
	}
	switch p[0] {
	case "ping":
		s.mu.Unlock()
		return map[string]any{}, nil
	case "exec":
		raw := q.get("command")
		var cmd []string
		if strings.HasPrefix(raw, "[") {
			if err := json.Unmarshal([]byte(raw), &cmd); err != nil {
				s.mu.Unlock()
				return nil, paramErr("command", "invalid format")
			}
		} else {
			cmd = q.params["command"]
		}
		raw = q.get("input-data")
		if len([]rune(raw)) > MaxExecInput {
			s.mu.Unlock()
			return nil, paramErr("input-data", "value may only be 65536 characters long")
		}
		input, ok := execInput(raw)
		if !ok {
			s.mu.Unlock()
			return nil, errf(500, "Wide character in subroutine entry at /usr/share/perl5/PVE/QemuServer/Agent.pm")
		}
		s.execSeq++
		pid := s.execSeq
		if s.execs[vmid] == nil {
			s.execs[vmid] = map[int]*execState{}
		}
		st := &execState{}
		s.execs[vmid][pid] = st
		h := s.Guest
		s.mu.Unlock()
		go func() {
			res := GuestResult{}
			if h != nil {
				res = h(vmid, cmd, input)
			}
			if res.Hang {
				return
			}
			if res.Delay > 0 {
				time.Sleep(res.Delay)
			}
			s.mu.Lock()
			st.done, st.result = true, res
			s.mu.Unlock()
		}()
		return map[string]any{"pid": pid}, nil
	case "exec-status":
		defer s.mu.Unlock()
		pid, _ := q.int("pid")
		st := s.execs[vmid][pid]
		if st == nil {
			// qemu-ga's text (07 §2.25, with its format bug) as PVE's
			// check_agent_error wraps it (07 §2.21, from the source).
			return nil, errf(500, "Agent error: PID ld does not exist")
		}
		if !st.done {
			return map[string]any{"exited": 0}, nil
		}
		// A finished command's record is dropped as it is read (07 §2.21).
		delete(s.execs[vmid], pid)
		return map[string]any{"exited": 1, "exitcode": st.result.Exit, "out-data": st.result.Stdout, "err-data": st.result.Stderr}, nil
	case "file-write":
		defer s.mu.Unlock()
		if len(q.get("content")) > MaxFileWrite {
			return nil, paramErr("content", "value may only be 61440 characters long")
		}
		return nil, nil
	}
	s.mu.Unlock()
	return nil, errf(501, "not implemented")
}

// execInput is what qemu_exec hands the guest: pveproxy decodes the value
// as UTF-8 and encode_base64 takes each character as one byte, so
// U+0080..U+00FF arrive as single (Latin-1) bytes and anything larger,
// including the replacement for invalid UTF-8, fails the call (07 §2.1).
func execInput(s string) ([]byte, bool) {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xFF {
			return nil, false
		}
		b = append(b, byte(r))
	}
	return b, true
}
