//go:build gwlab

package gwlab

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"time"
)

// QGA talks the QEMU Guest Agent protocol over the VM's virtio-serial
// socket: the same protocol PVE's agent/exec uses (07 §7).
type QGA struct {
	Path string
}

type qgaResp struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error"`
}

// call sends one command on a fresh connection, after a guest-sync that
// flushes anything a previous, abandoned connection left behind.
func (q *QGA) call(ctx context.Context, cmd string, args any, out any) error {
	d := net.Dialer{}
	c, err := d.DialContext(ctx, "unix", q.Path)
	if err != nil {
		return err
	}
	defer c.Close()
	deadline := time.Now().Add(10 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = c.SetDeadline(deadline)
	r := bufio.NewReader(c)
	id := rand.Int64N(1 << 40)
	if err := writeJSON(c, map[string]any{"execute": "guest-sync", "arguments": map[string]any{"id": id}}); err != nil {
		return err
	}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("guest-sync: %w", err)
		}
		var resp qgaResp
		if json.Unmarshal(line, &resp) != nil {
			continue
		}
		var got int64
		if json.Unmarshal(resp.Return, &got) == nil && got == id {
			break
		}
	}
	m := map[string]any{"execute": cmd}
	if args != nil {
		m["arguments"] = args
	}
	if err := writeJSON(c, m); err != nil {
		return err
	}
	line, err := r.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	var resp qgaResp
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	if resp.Error != nil {
		return fmt.Errorf("%s: %s: %s", cmd, resp.Error.Class, resp.Error.Desc)
	}
	if out != nil {
		return json.Unmarshal(resp.Return, out)
	}
	return nil
}

func writeJSON(c net.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = c.Write(append(b, '\n'))
	return err
}

// Ping succeeds once the agent in the guest answers.
func (q *QGA) Ping(ctx context.Context) error { return q.call(ctx, "guest-ping", nil, nil) }

// WaitUp polls until the agent answers or ctx ends.
func (q *QGA) WaitUp(ctx context.Context) error {
	for {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := q.Ping(pctx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("guest agent not up: %w (last: %v)", ctx.Err(), err)
		case <-time.After(2 * time.Second):
		}
	}
}

// Result of a guest command.
type Result struct {
	Exit   int
	Stdout string
	Stderr string
}

var errNotFinished = errors.New("guest command did not finish in time")

// Exec runs argv with stdin and waits for it, like the agent's Guest
// executor: secrets go on stdin only, never on the command line.
func (q *QGA) Exec(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	args := map[string]any{"path": argv[0], "arg": argv[1:], "capture-output": true}
	if stdin != nil {
		args["input-data"] = base64.StdEncoding.EncodeToString(stdin)
	}
	var started struct {
		PID int `json:"pid"`
	}
	if err := q.call(ctx, "guest-exec", args, &started); err != nil {
		return Result{}, err
	}
	for {
		var st struct {
			Exited   bool   `json:"exited"`
			ExitCode int    `json:"exitcode"`
			Signal   int    `json:"signal"`
			OutData  string `json:"out-data"`
			ErrData  string `json:"err-data"`
		}
		if err := q.call(ctx, "guest-exec-status", map[string]any{"pid": started.PID}, &st); err != nil {
			return Result{}, err
		}
		if st.Exited {
			out, _ := base64.StdEncoding.DecodeString(st.OutData)
			errb, _ := base64.StdEncoding.DecodeString(st.ErrData)
			code := st.ExitCode
			if st.Signal != 0 {
				code = 128 + st.Signal
			}
			return Result{Exit: code, Stdout: string(out), Stderr: string(errb)}, nil
		}
		select {
		case <-ctx.Done():
			return Result{}, errNotFinished
		case <-time.After(time.Second):
		}
	}
}

// Sh runs a script on stdin of /bin/sh -s (guest.Argv).
func (q *QGA) Sh(ctx context.Context, script string) (Result, error) {
	return q.Exec(ctx, []string{"/bin/sh", "-s"}, []byte(script))
}

// Shutdown asks the guest to power off.
func (q *QGA) Shutdown(ctx context.Context) {
	// guest-shutdown has no reply when it works.
	_ = q.call(ctx, "guest-shutdown", map[string]any{"mode": "powerdown"}, nil)
}
