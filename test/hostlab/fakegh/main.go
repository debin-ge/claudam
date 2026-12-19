//go:build hostlab

// Command fakegh is test/hostlab's download point: github.com and
// objects.githubusercontent.com on 443 with a lab CA, serving the release
// packages built on this computer the way GitHub serves release assets (a
// redirect from github.com to the asset host). Faults come from files in
// -ctl: "truncate" makes the next package download stop halfway.
package main

import (
	"flag"
	"fmt"
	"log"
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
	fmt.Println("fakegh listening on :443")
	log.Fatal(http.ListenAndServeTLS(":443", *cert, *key, h))
}
