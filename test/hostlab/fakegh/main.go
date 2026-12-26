//go:build hostlab

// Command fakegh is test/hostlab's download point: github.com and
// objects.githubusercontent.com on 443 with a lab CA, serving the release
// packages built on this computer the way GitHub serves release assets (a
// redirect from github.com to the asset host). Faults come from files in
// -ctl: "truncate" makes the next package download stop halfway. For
// portal-check it is also oauth2.googleapis.com, which answers 404, and an
// SMTP server that only greets: TLS on 465, STARTTLS on 587.
package main

import (
	"bufio"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	dir := flag.String("dir", "/srv", "release files: <dir>/<version>/<file>")
	ctl := flag.String("ctl", "/ctl", "fault flags")
	repo := flag.String("repo", "", "the only repository served, <account>/<repository>")
	cert := flag.String("cert", "", "TLS certificate")
	key := flag.String("key", "", "TLS key")
	flag.Parse()

	prefix := "/" + *repo + "/releases/download/"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		switch host {
		case "github.com":
			rest, ok := strings.CutPrefix(r.URL.Path, prefix)
			if !ok {
				log.Printf("%s %s%s 404 (not %s)", r.Method, host, r.URL.Path, *repo)
				http.NotFound(w, r)
				return
			}
			log.Printf("%s %s%s 302", r.Method, host, r.URL.Path)
			http.Redirect(w, r, "https://objects.githubusercontent.com/hostlab/"+rest, http.StatusFound)
		case "objects.githubusercontent.com":
			rest, ok := strings.CutPrefix(r.URL.Path, "/hostlab/")
			ver, file := path.Split(rest)
			if !ok || strings.Contains(rest, "..") || strings.Count(rest, "/") != 1 {
				http.NotFound(w, r)
				return
			}
			p := filepath.Join(*dir, filepath.Clean(ver), file)
			b, err := os.ReadFile(p)
			if err != nil {
				log.Printf("%s %s%s 404", r.Method, host, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			if strings.HasSuffix(file, ".tar.gz") && os.Remove(filepath.Join(*ctl, "truncate")) == nil {
				// Promise the whole file, send half, and drop the
				// connection.
				log.Printf("%s %s%s 200 truncated", r.Method, host, r.URL.Path)
				w.Header().Set("Content-Length", strconv.Itoa(len(b)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(b[:len(b)/2])
				panic(http.ErrAbortHandler)
			}
			log.Printf("%s %s%s 200 %d", r.Method, host, r.URL.Path, len(b))
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	})
	pair, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		log.Fatal(err)
	}
	conf := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	go smtp(":465", conf, true)
	go smtp(":587", conf, false)
	fmt.Println("fakegh listening on :443, :465 and :587")
	log.Fatal(http.ListenAndServeTLS(":443", *cert, *key, h))
}

// smtp greets and offers STARTTLS, and does the handshake; it takes no mail.
func smtp(addr string, conf *tls.Config, fromTheStart bool) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			defer c.Close()
			if fromTheStart {
				c = tls.Server(c, conf)
			}
			fmt.Fprint(c, "220 hostlab ESMTP\r\n")
			in := bufio.NewScanner(c)
			for in.Scan() {
				word, _, _ := strings.Cut(strings.ToUpper(in.Text()), " ")
				log.Printf("smtp%s %s", addr, word)
				switch word {
				case "EHLO":
					fmt.Fprint(c, "250-hostlab\r\n250 STARTTLS\r\n")
				case "STARTTLS":
					fmt.Fprint(c, "220 go ahead\r\n")
					// As a real server: wait for the client to go, then
					// close the TLS connection properly.
					s := tls.Server(c, conf)
					_, _ = io.Copy(io.Discard, s)
					_ = s.Close()
					return
				case "QUIT":
					fmt.Fprint(c, "221 bye\r\n")
					return
				default:
					fmt.Fprint(c, "502 no\r\n")
				}
			}
		}()
	}
}
