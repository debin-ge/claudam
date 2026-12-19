package fakepve

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// Task is an asynchronous PVE task.
type Task struct {
	UPID    string
	Type    string
	ID      string // vmid or object id
	Start   time.Time
	Running bool
	Exit    string
	// User started the task; "" is the agent's API token (07 §2.15: PVE
	// reports it as user claudam-agent@pve, tokenid agent).
	User      string
	onDone    func() string // runs at completion; returns exit status
	completed chan struct{}
}

// startTask creates a running task completing after TaskDuration. done runs
// under the server lock and returns the exit status ("OK" or an error text).
// Caller holds s.mu.
func (s *Server) startTask(typ, id string, done func() string) *Task {
	s.taskSeq++
	now := time.Now()
	upid := fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%s:%s:claudam-agent@pve!agent:", s.Node, 1000+s.taskSeq, s.taskSeq, now.Unix(), typ, id)
	t := &Task{UPID: upid, Type: typ, ID: id, Start: now, Running: true, onDone: done, completed: make(chan struct{})}
	s.tasks[upid] = t
	held := false
	for pat := range s.heldTasks {
		if regexp.MustCompile(pat).MatchString(typ + ":" + id) {
			held = true
		}
	}
	if !held {
		time.AfterFunc(s.TaskDuration, func() { s.finishTask(upid) })
	}
	return t
}

func (s *Server) finishTask(upid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[upid]
	if t == nil || !t.Running {
		return
	}
	exit := "OK"
	if t.onDone != nil {
		exit = t.onDone()
	}
	t.Running, t.Exit = false, exit
	close(t.completed)
}

// StartNodeTask starts a node-level task without an id (startall,
// stopall) and returns its UPID; HoldTasks("startall:") keeps it running.
func (s *Server) StartNodeTask(typ string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startTask(typ, "", nil).UPID
}

// HoldTasks keeps tasks whose "type:id" matches pattern running until
// ReleaseTasks is called.
func (s *Server) HoldTasks(pattern string) {
	s.mu.Lock()
	s.heldTasks[pattern] = true
	s.mu.Unlock()
}

// ReleaseTasks finishes held tasks matching pattern.
func (s *Server) ReleaseTasks(pattern string) {
	s.mu.Lock()
	delete(s.heldTasks, pattern)
	re := regexp.MustCompile(pattern)
	var ups []string
	for u, t := range s.tasks {
		if t.Running && re.MatchString(t.Type+":"+t.ID) {
			ups = append(ups, u)
		}
	}
	s.mu.Unlock()
	for _, u := range ups {
		s.finishTask(u)
	}
}

// OpenConsole starts what PVE runs while someone has a VM's web console
// open: a vncproxy task by root@pam on that VMID, running until
// CloseConsole (07 §2.15).
func (s *Server) OpenConsole(vmid int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taskSeq++
	now := time.Now()
	id := strconv.Itoa(vmid)
	upid := fmt.Sprintf("UPID:%s:%08X:%08X:%08X:vncproxy:%s:root@pam:", s.Node, 1000+s.taskSeq, s.taskSeq, now.Unix(), id)
	s.tasks[upid] = &Task{UPID: upid, Type: "vncproxy", ID: id, Start: now, Running: true, User: "root@pam", completed: make(chan struct{})}
	return upid
}

// CloseConsole ends a console task.
func (s *Server) CloseConsole(upid string) { s.finishTask(upid) }

// ForgetTask deletes a task record (PVE task logs can be rotated away).
func (s *Server) ForgetTask(upid string) {
	s.mu.Lock()
	delete(s.tasks, upid)
	s.mu.Unlock()
}

// ActiveTasks returns the number of running tasks.
func (s *Server) ActiveTasks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.tasks {
		if t.Running {
			n++
		}
	}
	return n
}

// RequestCount is the number of requests served so far.
func (s *Server) RequestCount() int64 { return s.reqCount.Load() }

// WaitIdle blocks until no task is running or the timeout elapses.
func (s *Server) WaitIdle(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s.ActiveTasks() == 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func (s *Server) routeTasks(q req, p []string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(p) == 0 {
		// GET /nodes/{node}/tasks?vmid=&source=active&typefilter=&since=
		var out []map[string]any
		vmid := q.get("vmid")
		active := q.get("source") == "active"
		typ := q.get("typefilter")
		since, _ := strconv.ParseInt(q.get("since"), 10, 64)
		for _, t := range s.tasks {
			if vmid != "" && t.ID != vmid {
				continue
			}
			if active && !t.Running {
				continue
			}
			if typ != "" && t.Type != typ {
				continue
			}
			if since > 0 && t.Start.Unix() < since {
				continue
			}
			m := map[string]any{"upid": t.UPID, "type": t.Type, "id": t.ID, "starttime": t.Start.Unix(), "node": s.Node, "user": t.User}
			if t.User == "" {
				m["user"], m["tokenid"] = "claudam-agent@pve", "agent"
			}
			if t.Running {
				m["status"] = "RUNNING" // as PVE fills it in the active list (07 §2.15)
			} else {
				m["status"] = t.Exit
				m["endtime"] = t.Start.Unix() + 1
			}
			out = append(out, m)
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["upid"].(string) < out[j]["upid"].(string) })
		if out == nil {
			out = []map[string]any{}
		}
		return out, nil
	}
	upid, err := url.PathUnescape(p[0])
	if err != nil {
		return nil, errf(400, "bad upid")
	}
	t := s.tasks[upid]
	if t == nil {
		return nil, errf(500, "unable to open file - No such file or directory")
	}
	if len(p) > 1 && p[1] == "status" && q.method == http.MethodGet {
		m := map[string]any{"upid": t.UPID, "type": t.Type, "id": t.ID, "node": s.Node, "starttime": t.Start.Unix(), "pid": 1}
		if t.Running {
			m["status"] = "running"
		} else {
			m["status"] = "stopped"
			m["exitstatus"] = t.Exit
		}
		return m, nil
	}
	if q.method == http.MethodDelete {
		// stop task
		if t.Running {
			t.Running, t.Exit = false, "interrupted by signal"
			close(t.completed)
		}
		return nil, nil
	}
	return nil, errf(501, "not implemented")
}

// TaskCount returns how many tasks of one type were started.
func (s *Server) TaskCount(typ string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.tasks {
		if t.Type == typ {
			n++
		}
	}
	return n
}
