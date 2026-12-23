package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"strings"
	"sync"
	"time"

	testgrpc "google.golang.org/grpc/interop/grpc_testing"
)

// Longer than Caddy's idle timeouts, 60 s. SILENCE sets another length.
var silence = 65 * time.Second

// idle checks what a silence longer than Caddy's own idle timeouts does.
func idle(e1, e2 edge) {
	if s := os.Getenv("SILENCE"); s != "" {
		d, err := time.ParseDuration(s)
		must(err)
		silence = d
	}
	var wg sync.WaitGroup
	for _, e := range []edge{e1, e2} {
		wg.Go(func() {
			name := map[bool]string{false: "HTTP/1.1", true: "HTTP/2"}[e.h2]
			cl := e.client()
			cl.Timeout = 0
			res, err := cl.Get(svc("https", "3456", "/sse?n=1&every="+silence.String()))
			if err != nil {
				ok(false, "SSE that ends after a silence, "+name, "%v", err)
				return
			}
			b, err := io.ReadAll(res.Body)
			res.Body.Close()
			ok(err == nil, "SSE that ends after a silence, "+name, "%d events, %v", strings.Count(string(b), "data:"), err)
			reused := false
			req, _ := http.NewRequest("GET", svc("https", "3456", "/echo"), nil)
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }}))
			res, err = cl.Do(req)
			ok(err == nil && res.StatusCode == 200 && reused, "the next request, "+name, "same connection: %v, %v", reused, err)
			if err == nil {
				res.Body.Close()
			}
		})
		wg.Go(func() {
			name := map[bool]string{false: "HTTP/1.1", true: "HTTP/2"}[e.h2]
			cl := e.client()
			cl.Timeout = 0
			pr, pw := io.Pipe()
			go func() {
				pw.Write([]byte("first"))
				time.Sleep(silence)
				pw.Write([]byte("second"))
				pw.Close()
			}()
			res, err := cl.Post(svc("https", "3456", "/upload"), "application/octet-stream", pr)
			var b []byte
			if err == nil {
				b, _ = io.ReadAll(res.Body)
				res.Body.Close()
			}
			ok(err == nil && strings.HasPrefix(string(b), "11 "), "upload with a silence in it, "+name, "%.40q %v", b, err)
		})
	}
	wg.Go(func() {
		cc := grpcConn(e2, "3457")
		defer cc.Close()
		ctx, cancel := context.WithTimeout(context.Background(), silence+10*time.Second)
		defer cancel()
		st, err := testgrpc.NewTestServiceClient(cc).FullDuplexCall(ctx)
		say := func() error {
			if err := st.Send(&testgrpc.StreamingOutputCallRequest{ResponseParameters: []*testgrpc.ResponseParameters{{Size: 8}}}); err != nil {
				return err
			}
			_, err := st.Recv()
			return err
		}
		if err == nil {
			err = say()
		}
		if err == nil {
			time.Sleep(silence)
			err = say()
		}
		if err == nil {
			st.CloseSend()
			if _, err = st.Recv(); err == io.EOF {
				err = nil
			}
		}
		ok(err == nil, "gRPC, both sides silent in between", "%v", err)
	})
	wg.Wait()
}
