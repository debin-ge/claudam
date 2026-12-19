//go:build aplab

// keyscan is the A9 check (07 section 6.5): with golang.org/x/crypto/ssh,
// run only the key exchange against an sshd, accept only ssh-ed25519, and
// read the server's host key without authenticating.
//
// Usage: keyscan host:port [host:port...]
// Prints one line per target: "<target> <SHA256 fingerprint> <error after kex>".
package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
)

var errGotKey = errors.New("got host key")

func scan(target string) (string, error) {
	var fp string
	cfg := &ssh.ClientConfig{
		User:              "keyscan",
		Auth:              nil, // no methods: we never get that far
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp = ssh.FingerprintSHA256(key)
			return errGotKey // abort right after the key exchange
		},
		Timeout: 10 * time.Second,
	}
	conn, err := net.DialTimeout("tcp", target, 10*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _, _, err = ssh.NewClientConn(conn, target, cfg)
	if fp == "" {
		return "", err
	}
	return fp, err
}

func main() {
	rc := 0
	for _, t := range os.Args[1:] {
		fp, err := scan(t)
		if fp == "" {
			fmt.Printf("%s - %v\n", t, err)
			rc = 1
			continue
		}
		fmt.Printf("%s %s %v\n", t, fp, err)
	}
	os.Exit(rc)
}
