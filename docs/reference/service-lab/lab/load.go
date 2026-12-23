package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// limits opens more WebSockets to one port than the gateway allows at once.
func limits(e edge) {
	var mu sync.Mutex
	var conns []*websocket.Conn
	var refused int
	reasons := map[string]int{}
	for range 300 {
		c, r, err := wsDial(e, svc("https", "3456", "/ws"))
		mu.Lock()
		if err != nil {
			refused++
			if r != nil {
				reasons[fmt.Sprintf("%d %s", r.StatusCode, r.Header.Get("X-Claudam-Error"))]++
			} else {
				reasons[short(err)]++
			}
		} else {
			conns = append(conns, c)
		}
		mu.Unlock()
		time.Sleep(25 * time.Millisecond) // under the new-connection rate
	}
	ok(len(conns) == 256, "concurrent connections", "%d of 300 stay open, the rest: %v", len(conns), reasons)
	for _, c := range conns {
		c.CloseNow()
	}
	time.Sleep(time.Second)
	c, _, err := wsDial(e, svc("https", "3456", "/ws"))
	ok(err == nil, "after they close", "a new one works (%v)", err)
	if err == nil {
		c.CloseNow()
	}
}

// load sends small requests, or holds streams, and prints what came back.
func load(args []string) {
	fs := flag.NewFlagSet("load", flag.ExitOnError)
	dir := fs.String("certs", "", "")
	conc := fs.Int("c", 50, "requests in flight")
	rate := fs.Int("rate", 300, "requests per second, 0 for as fast as possible")
	dur := fs.Duration("d", 15*time.Second, "")
	h2 := fs.Bool("h2", false, "")
	path := fs.String("path", "/bytes?n=200", "")
	port := fs.String("port", "3456", "")
	fs.Parse(args)
	cl := edge{from: edgeIP, cert: "origin-pull", h2: *h2, dir: *dir}.client()
	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	tick := make(chan struct{}, *conc)
	go func() {
		defer close(tick)
		if *rate == 0 {
			for ctx.Err() == nil {
				select {
				case tick <- struct{}{}:
				case <-ctx.Done():
				}
			}
			return
		}
		t := time.NewTicker(time.Second / time.Duration(*rate))
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				tick <- struct{}{}
			}
		}
	}()
	var mu sync.Mutex
	var lat []time.Duration
	codes := map[string]int{}
	var bytes atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for range *conc {
		wg.Go(func() {
			for range tick {
				t := time.Now()
				r, _ := http.NewRequest("GET", svc("https", *port, *path), nil)
				r.Header.Set("CF-Connecting-IP", callerIP)
				k := "error"
				if res, err := cl.Do(r); err == nil {
					n, _ := io.Copy(io.Discard, res.Body)
					bytes.Add(n)
					res.Body.Close()
					k = strings.TrimSpace(fmt.Sprintf("%d %s", res.StatusCode, res.Header.Get("X-Claudam-Error")))
				}
				d := time.Since(t)
				mu.Lock()
				codes[k]++
				lat = append(lat, d)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(lat)
	q := func(p float64) time.Duration { return lat[int(p*float64(len(lat)-1))].Round(10 * time.Microsecond) }
	fmt.Printf("%d requests in %.1fs = %.0f/s, %v, p50 %v p95 %v p99 %v max %v\n", len(lat), time.Since(start).Seconds(), float64(len(lat))/time.Since(start).Seconds(), codes, q(.5), q(.95), q(.99), q(1))
}

// hold is V12 and the memory part of V8: n streams of each kind stay open
// for d. "silent" ones carry nothing at all after the first byte.
func hold(args []string) {
	fs := flag.NewFlagSet("hold", flag.ExitOnError)
	dir := fs.String("certs", "", "")
	d := fs.Duration("d", 31*time.Minute, "")
	n := fs.Int("n", 1, "streams of each kind")
	every := fs.String("every", "15s", "interval of the talking SSE streams")
	h2 := fs.Bool("h2", false, "")
	fs.Parse(args)
	e := edge{from: edgeIP, cert: "origin-pull", h2: *h2, dir: *dir}
	cl := e.client()
	cl.Timeout = 0
	start := time.Now()
	var wg sync.WaitGroup
	var bad atomic.Int32
	say := func(good bool, f string, a ...any) {
		if !good {
			bad.Add(1)
		}
		fmt.Printf("%s %v %s\n", time.Now().UTC().Format("15:04:05"), good, fmt.Sprintf(f, a...))
	}
	sse := func(kind, q string, want int) {
		res, err := cl.Get(svc("https", "3456", "/sse?"+q))
		if err != nil {
			say(false, "%s: %v", kind, err)
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		got := strings.Count(string(b), "data:")
		say(err == nil && got == want, "%s: %d of %d events, ended after %v: %v", kind, got, want, time.Since(start).Round(time.Second), err)
	}
	iv, _ := time.ParseDuration(*every)
	for range *n {
		wg.Go(func() {
			k := int(*d / iv)
			sse("SSE, one event every "+*every, fmt.Sprintf("n=%d&every=%s", k, *every), k)
		})
		wg.Go(func() { sse("SSE, silent", fmt.Sprintf("n=2&every=%s", *d/2), 2) })
		wg.Go(func() {
			c, _, err := wsDial(e, svc("https", "3456", "/ws"))
			if err != nil {
				say(false, "WebSocket, silent: %v", err)
				return
			}
			defer c.CloseNow()
			time.Sleep(*d)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err = c.Write(ctx, websocket.MessageText, []byte("still here"))
			var b []byte
			if err == nil {
				_, b, err = c.Read(ctx)
			}
			say(string(b) == "still here", "WebSocket, silent for %v, then one message: %q %v", *d, b, err)
		})
	}
	wg.Wait()
	fmt.Printf("== hold: %d streams of each kind for %v, %d bad\n", *n, *d, bad.Load())
	if bad.Load() > 0 {
		os.Exit(1)
	}
}
