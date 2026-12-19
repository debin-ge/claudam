// Command shellgen prints what the agent sends for work-install-start and
// work-install-status (internal/guest, 04 §7.3a), for the install lab to
// pipe into the VM's Guest Agent, and parses an answer as the agent does.
// It replaces the prototype wrap.py for M10-04 「用沙箱跑一遍」.
//
//	go run ./docs/reference/install-lab/shellgen start NAME REV TIMEOUT VERIFY <script
//	go run ./docs/reference/install-lab/shellgen status NAME REV
//	go run ./docs/reference/install-lab/shellgen parse start|status <output
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"

	"claudam/internal/guest"
	"claudam/internal/resources"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "shellgen:", err)
		os.Exit(1)
	}
}

func run(a []string) error {
	usage := fmt.Errorf("usage: start NAME REV TIMEOUT VERIFY <script | status NAME REV | parse start|status <output")
	if len(a) == 0 {
		return usage
	}
	var b []byte
	var err error
	switch {
	case a[0] == "start" && len(a) == 5:
		rev, e1 := strconv.ParseInt(a[2], 10, 64)
		timeout, e2 := strconv.Atoi(a[3])
		script, e3 := io.ReadAll(os.Stdin)
		if e1 != nil || e2 != nil || e3 != nil {
			return usage
		}
		b, err = guest.InstallStart(resources.SoftwareItem{Name: a[1], Revision: rev,
			Script: string(script), Verify: a[4], TimeoutSeconds: timeout})
	case a[0] == "status" && len(a) == 3:
		rev, e := strconv.ParseInt(a[2], 10, 64)
		if e != nil {
			return usage
		}
		b, err = guest.InstallStatus(a[1], rev)
	case a[0] == "parse" && len(a) == 2 && (a[1] == "start" || a[1] == "status"):
		out, e := io.ReadAll(os.Stdin)
		if e != nil {
			return e
		}
		call := guest.CallInstallStart
		if a[1] == "status" {
			call = guest.CallInstallStatus
		}
		st, e := guest.ParseInstall(call, out)
		if e != nil {
			return e
		}
		b, err = json.Marshal(st)
		b = append(b, '\n')
	default:
		return usage
	}
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(b)
	return err
}
