// Command servicelab is the test program of the M13 sandbox checks
// (docs/proposals/work-service-access.md section 12, V1 to V16): a stand-in
// for claudam-control's route interface, the services inside the work VM,
// and a client that plays Cloudflare's edge. See ../NOTES.md.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: servicelab certs|route|services|check|hold|load ...")
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "certs":
		certs(args)
	case "route":
		route(args)
	case "services":
		services(args)
	case "check":
		check(args)
	case "hold":
		hold(args)
	case "load":
		load(args)
	default:
		fmt.Fprintln(os.Stderr, "unknown command", cmd)
		os.Exit(2)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "servicelab:", err)
		os.Exit(1)
	}
}
