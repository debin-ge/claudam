// Command flock is a test stand-in for util-linux flock(1) on systems that
// lack it (macOS): `flock [-w seconds] FD` takes an exclusive flock(2) lock
// on an inherited descriptor. The lock belongs to the open file
// description, so it stays held by the calling shell after this exits,
// exactly as with the real tool.
package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"
)

func main() {
	args := os.Args[1:]
	wait := -1.0
	if len(args) >= 2 && args[0] == "-w" {
		w, err := strconv.ParseFloat(args[1], 64)
		if err != nil {
			fail("bad -w")
		}
		wait, args = w, args[2:]
	}
	if len(args) != 1 {
		fail("usage: flock [-w seconds] fd")
	}
	fd, err := strconv.Atoi(args[0])
	if err != nil {
		fail("bad fd")
	}
	deadline := time.Now().Add(time.Duration(wait * float64(time.Second)))
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return
		}
		if err != syscall.EWOULDBLOCK {
			fail(err.Error())
		}
		if wait >= 0 && time.Now().After(deadline) {
			os.Exit(1)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "flock:", msg)
	os.Exit(64)
}
