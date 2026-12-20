package backup_test

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/control/backup"
	"claudam/internal/resources"
)

// The AWS documentation's example key pair, never a real one.
const (
	testKeyID  = "AKIAIOSFODNN7EXAMPLE"
	testSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

// fakeS3 is a TLS S3 endpoint that stores PUT bodies and answers HEAD.
type fakeS3 struct {
	srv *httptest.Server

	mu      sync.Mutex
	objects map[string][]byte // "<host> <path>" -> body
	reqs    []string          // "<method> <host> <path>"
	// fail answers every PUT with this S3 error (status, code).
	failStatus int
	failCode   string
	// shortHead reports one byte less on HEAD.
	shortHead bool
	auth      []string
	// hang holds every request until it is closed or the client gives
	// up; set before the first request.
	hang chan struct{}
	// arrived counts requests as they come in, before hang holds them.
	arrived atomic.Int32
	// streamed counts PUTs that came with the streaming signature
	// (aws-chunked): what minio-go sends over plain http.
	streamed int
}

func newFakeS3(t *testing.T) *fakeS3 {
	f := &fakeS3{objects: map[string][]byte{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// newPlainFakeS3 is newFakeS3 without TLS, for http:// endpoints.
func newPlainFakeS3(t *testing.T) *fakeS3 {
	f := &fakeS3{objects: map[string][]byte{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// unchunk decodes an aws-chunked body ("<hex size>;chunk-signature=<sig>
// CRLF data CRLF ... 0;chunk-signature=<sig> CRLF CRLF"); nil when it is
// not one. Every chunk must carry a signature.
func unchunk(b []byte) []byte {
	out := []byte{}
	for {
		line, rest, ok := strings.Cut(string(b), "\r\n")
		if !ok {
			return nil
		}
		size, sig, ok := strings.Cut(line, ";chunk-signature=")
		if !ok || len(sig) != 64 {
			return nil
		}
		var n int
		if _, err := fmt.Sscanf(size, "%x", &n); err != nil || n < 0 || n+2 > len(rest) {
			return nil
		}
		if n == 0 {
			return out
		}
		out = append(out, rest[:n]...)
		b = []byte(rest[n+2:])
	}
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	f.arrived.Add(1)
	if f.hang != nil {
		select {
		case <-f.hang:
		case <-r.Context().Done():
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Host + " " + r.URL.Path
	f.reqs = append(f.reqs, r.Method+" "+key)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Amz-Content-Sha256") == "STREAMING-AWS4-HMAC-SHA256-PAYLOAD" {
			f.streamed++
			if body = unchunk(body); body == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		if f.failStatus != 0 {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(f.failStatus)
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>no</Message></Error>`, f.failCode)
			return
		}
		sum := md5.Sum(body)
		if r.Header.Get("Content-Md5") != base64.StdEncoding.EncodeToString(sum[:]) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>BadDigest</Code><Message>md5</Message></Error>`)
			return
		}
		f.objects[key] = body
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sum))
		w.WriteHeader(http.StatusOK)
	case http.MethodHead:
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := len(b)
		if f.shortHead {
			n--
		}
		sum := md5.Sum(b)
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sum))
		w.Header().Set("Content-Length", fmt.Sprint(n))
		w.Header().Set("Last-Modified", "Wed, 16 Dec 2026 04:00:00 GMT")
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3) host() string {
	return strings.TrimPrefix(strings.TrimPrefix(f.srv.URL, "https://"), "http://")
}

func (f *fakeS3) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		m, _, _ := strings.Cut(r, " ")
		out = append(out, m)
	}
	return out
}

// newRemoteEnv is newEnv with uploads wired to f.
func newRemoteEnv(t *testing.T, f *fakeS3) *env {
	if f.srv.TLS == nil {
		e := newEnv(t)
		e.b.Vault = e.keys.Master
		addr := f.host()
		e.b.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}}
		return e
	}
	e := newEnv(t)
	e.b.Vault = e.keys.Master
	// Virtual-hosted requests go to <bucket>.127.0.0.1:<port>; dial the
	// fake server whatever the host name.
	tr := f.srv.Client().Transport.(*http.Transport).Clone()
	addr := f.host()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	tr.TLSClientConfig.InsecureSkipVerify = true // the test certificate names only 127.0.0.1
	e.b.Transport = tr
	return e
}

func str(s string) *string { return &s }
func boolp(b bool) *bool   { return &b }

func (e *env) configure(f *fakeS3, pathStyle bool) backup.Remote {
	e.t.Helper()
	r, err := backup.SaveRemote(context.Background(), e.db, e.keys.Master, backup.RemoteInput{
		Endpoint: "https://" + f.host(), Bucket: "claudam-backups", Prefix: str("site-a/"), PathStyle: boolp(pathStyle),
		AccessKeyID: testKeyID, SecretAccessKey: str(testSecret),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// noSecret fails when the secret access key shows up anywhere the
// operator or a log reader can see (CLAUDE.md: secrets never land).
func (e *env) noSecret(logs string) {
	e.t.Helper()
	ctx := context.Background()
	var n int
	for _, q := range []string{
		`SELECT count(*) FROM events WHERE message LIKE '%' || $1 || '%' OR details::text LIKE '%' || $1 || '%'`,
		`SELECT count(*) FROM backups WHERE coalesce(remote_result, '') LIKE '%' || $1 || '%' OR result LIKE '%' || $1 || '%'`,
		`SELECT count(*) FROM backup_remote WHERE coalesce(last_result, '') LIKE '%' || $1 || '%' OR access_key_id LIKE '%' || $1 || '%'`,
	} {
		if err := e.db.Pool.QueryRow(ctx, q, testSecret).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		if n != 0 {
			e.t.Fatalf("secret found by %s", q)
		}
	}
	if strings.Contains(logs, testSecret) {
		e.t.Fatal("secret in the log")
	}
	r, err := backup.GetRemote(ctx, e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	if b, _ := json.Marshal(r); strings.Contains(string(b), testSecret) {
		e.t.Fatal("secret in GET")
	}
}

// Each backup is uploaded once with Content-MD5, its size read back, and
// the result recorded (08 §2.16). Both bucket addressings reach the right
// URL.
func TestBackupUpload(t *testing.T) {
	for _, pathStyle := range []bool{false, true} {
		t.Run(fmt.Sprintf("pathStyle=%v", pathStyle), func(t *testing.T) {
			f := newFakeS3(t)
			e := newRemoteEnv(t, f)
			ctx := context.Background()
			e.configure(f, pathStyle)
			res, err := e.b.Once(ctx)
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Base(res.Path)
			if res.Remote == nil || res.Remote.Result != "ok" || res.Remote.Object != "site-a/"+name {
				t.Fatalf("remote %+v", res.Remote)
			}
			if got := f.methods(); strings.Join(got, ",") != "PUT,HEAD" {
				t.Fatalf("requests %v", got)
			}
			want := "claudam-backups." + f.host() + " /site-a/" + name
			if pathStyle {
				want = f.host() + " /claudam-backups/site-a/" + name
			}
			local, _ := os.ReadFile(res.Path)
			if b, ok := f.objects[want]; !ok || string(b) != string(local) {
				t.Fatalf("object %q not stored as the file (have %v)", want, f.reqs)
			}
			if !strings.Contains(f.auth[0], "Credential="+testKeyID+"/") {
				t.Fatalf("not signed with the key id: %q", f.auth[0])
			}
			var rr *string
			_ = e.db.Pool.QueryRow(ctx, `SELECT remote_result FROM backups ORDER BY id DESC LIMIT 1`).Scan(&rr)
			if rr == nil || *rr != "ok" {
				t.Fatalf("remote_result %v", rr)
			}
			if e.events(resources.EvCPBackupUploaded) != 1 || e.events(resources.EvCPBackupUploadFailed) != 0 {
				t.Fatal("events")
			}
			r, _ := backup.GetRemote(ctx, e.db)
			if r.LastResult == nil || *r.LastResult != "ok" || *r.LastObject != "site-a/"+name {
				t.Fatalf("last %+v", r)
			}
			// Already uploaded: the hourly check sends nothing.
			if rr, err := e.b.UploadLatest(ctx, false); err != nil || rr != nil {
				t.Fatalf("re-upload %v %v", rr, err)
			}
			e.noSecret("")
		})
	}
}

// Failures are recorded without failing the backup; only the first of
// consecutive failures is an event; the hourly check uploads only the
// newest backup; a success after failures is an event again.
func TestBackupUploadFailures(t *testing.T) {
	f := newFakeS3(t)
	e := newRemoteEnv(t, f)
	ctx := context.Background()
	e.configure(f, true)
	f.failStatus, f.failCode = http.StatusForbidden, "AccessDenied"
	first, err := e.b.Once(ctx)
	if err != nil {
		t.Fatalf("an upload failure failed the backup: %v", err)
	}
	if first.Remote == nil || first.Remote.Result != "403 AccessDenied" {
		t.Fatalf("remote %+v", first.Remote)
	}
	e.now = e.now.Add(1e9 * 3600)
	second, err := e.b.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e.events(resources.EvCPBackupUploadFailed) != 1 {
		t.Fatalf("failure events %d", e.events(resources.EvCPBackupUploadFailed))
	}
	// A server error and a short read-back are failures too.
	f.failStatus, f.failCode = http.StatusInternalServerError, "InternalError"
	if rr, _ := e.b.UploadLatest(ctx, false); rr == nil || !strings.HasPrefix(rr.Result, "500 ") {
		t.Fatalf("5xx %+v", rr)
	}
	f.failStatus, f.shortHead = 0, true
	if rr, _ := e.b.UploadLatest(ctx, false); rr == nil || !strings.Contains(rr.Result, "stored object has") {
		t.Fatalf("short head %+v", rr)
	}
	if e.events(resources.EvCPBackupUploadFailed) != 1 {
		t.Fatal("repeated failures made more events")
	}
	f.shortHead = false
	f.mu.Lock()
	f.reqs = nil
	f.mu.Unlock()
	rr, err := e.b.UploadLatest(ctx, false)
	if err != nil || rr == nil || rr.Result != "ok" || !strings.HasSuffix(rr.Object, filepath.Base(second.Path)) {
		t.Fatalf("retry %+v %v", rr, err)
	}
	for k := range f.objects {
		if strings.HasSuffix(k, filepath.Base(first.Path)) {
			t.Fatal("an older backup was uploaded")
		}
	}
	if e.events(resources.EvCPBackupUploaded) != 1 {
		t.Fatal("no success event")
	}
	// Fail again after a success: a new failure event.
	f.failStatus, f.failCode = http.StatusForbidden, "AccessDenied"
	if _, err := e.b.UploadLatest(ctx, true); err != nil {
		t.Fatal(err)
	}
	if e.events(resources.EvCPBackupUploadFailed) != 2 {
		t.Fatal("failure after success not reported")
	}
	e.noSecret("")
}

// A read-only instance (a restored copy) uploads nothing; uploads off
// upload nothing.
func TestBackupUploadSkipped(t *testing.T) {
	f := newFakeS3(t)
	e := newRemoteEnv(t, f)
	ctx := context.Background()
	// Not configured.
	res, err := e.b.Once(ctx)
	if err != nil || res.Remote != nil || len(f.methods()) != 0 {
		t.Fatalf("unconfigured: %+v %v %v", res.Remote, err, f.methods())
	}
	e.configure(f, true)
	reason := "restored from backup"
	if err := e.db.SetReadOnly(ctx, &reason); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(1e9 * 3600)
	res, err = e.b.Once(ctx)
	if err != nil || res.Remote != nil || len(f.methods()) != 0 {
		t.Fatalf("read-only: %+v %v %v", res.Remote, err, f.methods())
	}
	if rr, err := e.b.UploadLatest(ctx, true); err != nil || rr != nil {
		t.Fatalf("read-only forced: %v %v", rr, err)
	}
	if err := e.db.SetReadOnly(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if rr, err := e.b.UploadLatest(ctx, false); err != nil || rr == nil || rr.Result != "ok" {
		t.Fatalf("after takeover: %+v %v", rr, err)
	}
	if ok, err := backup.DeleteRemote(ctx, e.db); !ok || err != nil {
		t.Fatal("delete")
	}
	if r, _ := backup.GetRemote(ctx, e.db); r != nil {
		t.Fatal("still configured")
	}
}

// The stored secret opens only on its own row version; a later save
// without the secret keeps it; validation names the field, never the
// value.
func TestBackupRemoteConfig(t *testing.T) {
	f := newFakeS3(t)
	e := newRemoteEnv(t, f)
	ctx := context.Background()
	if _, err := backup.SaveRemote(ctx, e.db, e.keys.Master, backup.RemoteInput{
		Endpoint: "https://" + f.host(), Bucket: "claudam-backups", AccessKeyID: testKeyID,
	}); !isCode(err, resources.CodeSchemaMissingField, "secretAccessKey") {
		t.Fatalf("first save without a secret: %v", err)
	}
	r := e.configure(f, false)
	if r.Version != 1 || !r.SecretSet || r.Region != "us-east-1" || r.Prefix != "site-a/" {
		t.Fatalf("saved %+v", r)
	}
	r2, err := backup.SaveRemote(ctx, e.db, e.keys.Master, backup.RemoteInput{
		Endpoint: "https://" + f.host() + "/", Bucket: "claudam-backups-2", AccessKeyID: testKeyID,
	})
	if err != nil || r2.Version != 2 || r2.Bucket != "claudam-backups-2" || r2.Prefix != backup.DefaultPrefix || r2.PathStyle {
		t.Fatalf("second save %+v %v", r2, err)
	}
	if s, err := backup.LoadRemoteSecret(ctx, e.db, e.keys.Master); err != nil || s != testSecret {
		t.Fatalf("secret not kept: %v", err)
	}
	// A ciphertext moved to another version does not open.
	if _, err := e.db.Pool.Exec(ctx, `UPDATE backup_remote SET version = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.LoadRemoteSecret(ctx, e.db, e.keys.Master); err == nil {
		t.Fatal("secret opened on another version")
	}
	if _, err := e.db.Pool.Exec(ctx, `UPDATE backup_remote SET version = 2`); err != nil {
		t.Fatal(err)
	}
	bad := "has space"
	for _, c := range []struct {
		in    backup.RemoteInput
		field string
	}{
		{backup.RemoteInput{Endpoint: "ftp://" + f.host(), Bucket: "b-1x", AccessKeyID: "k"}, "endpoint"},
		{backup.RemoteInput{Endpoint: "https://" + f.host() + "/x", Bucket: "b-1x", AccessKeyID: "k"}, "endpoint"},
		{backup.RemoteInput{Endpoint: "https://u:p@" + f.host(), Bucket: "b-1x", AccessKeyID: "k"}, "endpoint"},
		{backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "B_x", AccessKeyID: "k"}, "bucket"},
		{backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "b-1x", Prefix: str("a"), AccessKeyID: "k"}, "prefix"},
		{backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "b-1x", Prefix: str("../"), AccessKeyID: "k"}, "prefix"},
		{backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "b-1x", Region: str("US EAST"), AccessKeyID: "k"}, "region"},
		{backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "b-1x", AccessKeyID: ""}, "accessKeyId"},
		{backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "b-1x", AccessKeyID: "k", SecretAccessKey: &bad}, "secretAccessKey"},
	} {
		_, err := backup.SaveRemote(ctx, e.db, e.keys.Master, c.in)
		if !isCode(err, resources.CodeSchemaInvalidValue, c.field) {
			t.Errorf("%s: %v", c.field, err)
		}
		if err != nil && strings.Contains(err.Error(), bad) {
			t.Errorf("%s: error echoes the value", c.field)
		}
	}
	if r, _ := backup.GetRemote(ctx, e.db); r.Version != 2 {
		t.Fatalf("a rejected save changed the row: %+v", r)
	}
	// An error text never carries the secret.
	if got := backup.UploadResult(errors.New("dial: "+testSecret+"\nmore"), testSecret); strings.Contains(got, testSecret) || strings.Contains(got, "more") {
		t.Fatalf("result %q", got)
	}
	e.noSecret("")
}

func isCode(err error, code, field string) bool {
	var re *resources.Error
	return errors.As(err, &re) && re.Code == code && re.Details["field"] == field
}

// remoteRow is the stored configuration's version and last result, to
// show that a connection test leaves them alone.
func (e *env) remoteRow() string {
	e.t.Helper()
	var v int64
	var last *string
	err := e.db.Pool.QueryRow(context.Background(), `SELECT version, last_result FROM backup_remote`).Scan(&v, &last)
	if err != nil {
		return "none"
	}
	if last == nil {
		return fmt.Sprintf("%d <nil>", v)
	}
	return fmt.Sprintf("%d %s", v, *last)
}

// A connection test writes the fixed object under the given prefix and
// reads it back through the upload code; it stores nothing and records
// no event (03 §4.2). An absent secret is the stored one.
func TestBackupRemoteTest(t *testing.T) {
	ctx := context.Background()
	for _, pathStyle := range []bool{false, true} {
		f := newFakeS3(t)
		e := newRemoteEnv(t, f)
		in := backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "claudam-backups", Prefix: str("site-b/"),
			PathStyle: boolp(pathStyle), AccessKeyID: testKeyID, SecretAccessKey: str(testSecret)}
		res, err := e.b.TestRemote(ctx, in)
		if err != nil || res.Result != "ok" || res.Object != "site-b/claudam-connection-test" {
			t.Fatalf("pathStyle %v: %+v %v", pathStyle, res, err)
		}
		want := f.host() + " /claudam-backups/site-b/claudam-connection-test"
		if !pathStyle {
			want = "claudam-backups." + f.host() + " /site-b/claudam-connection-test"
		}
		if got := string(f.objects[want]); got != "claudam connection test\n" {
			t.Fatalf("pathStyle %v: object %q in %v", pathStyle, got, f.reqs)
		}
		if m := strings.Join(f.methods(), " "); m != "PUT HEAD" {
			t.Fatalf("requests %s", m)
		}
		if e.remoteRow() != "none" {
			t.Fatal("a test saved the configuration")
		}
		// No secret and nothing stored: the field is missing.
		in.SecretAccessKey = nil
		if _, err := e.b.TestRemote(ctx, in); !isCode(err, resources.CodeSchemaMissingField, "secretAccessKey") {
			t.Fatalf("no secret, none stored: %v", err)
		}
	}

	f := newFakeS3(t)
	e := newRemoteEnv(t, f)
	e.configure(f, true)
	before := e.remoteRow()
	// The stored secret signs a test that leaves it out.
	in := backup.RemoteInput{Endpoint: "https://" + f.host(), Bucket: "other-bucket", PathStyle: boolp(true), AccessKeyID: testKeyID}
	res, err := e.b.TestRemote(ctx, in)
	if err != nil || res.Result != "ok" || res.Object != "claudam/claudam-connection-test" {
		t.Fatalf("stored secret: %+v %v", res, err)
	}
	if _, ok := f.objects[f.host()+" /other-bucket/claudam/claudam-connection-test"]; !ok {
		t.Fatalf("not written to the tested bucket: %v", f.reqs)
	}
	// A refusal is a result, without the secret.
	f.failStatus, f.failCode = http.StatusForbidden, "AccessDenied"
	in.SecretAccessKey = str(testSecret)
	if res, err := e.b.TestRemote(ctx, in); err != nil || res.Result != "403 AccessDenied" {
		t.Fatalf("refused: %+v %v", res, err)
	}
	// Invalid input is an error, as for PUT.
	if _, err := e.b.TestRemote(ctx, backup.RemoteInput{Endpoint: "https://" + f.host() + "/path", Bucket: "claudam-backups",
		AccessKeyID: testKeyID, SecretAccessKey: str(testSecret)}); !isCode(err, resources.CodeSchemaInvalidValue, "endpoint") {
		t.Fatalf("endpoint with a path: %v", err)
	}
	if e.remoteRow() != before {
		t.Fatalf("a test changed the stored row: %s, was %s", e.remoteRow(), before)
	}
	if e.events(resources.EvCPBackupUploaded)+e.events(resources.EvCPBackupUploadFailed) != 0 {
		t.Fatal("a test recorded an event")
	}
	e.noSecret("")

	// A storage that never answers ends at the timeout.
	h := newFakeS3(t)
	h.hang = make(chan struct{})
	t.Cleanup(func() { close(h.hang) })
	he := newRemoteEnv(t, h)
	// One test at a time: a second while the first waits is a Conflict.
	he.b.TestTimeout = 3 * time.Second
	held := make(chan struct{})
	go func() {
		defer close(held)
		_, _ = he.b.TestRemote(ctx, backup.RemoteInput{Endpoint: "https://" + h.host(), Bucket: "claudam-backups",
			PathStyle: boolp(true), AccessKeyID: testKeyID, SecretAccessKey: str(testSecret)})
	}()
	for deadline := time.Now().Add(2 * time.Second); h.arrived.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	_, err = he.b.TestRemote(ctx, backup.RemoteInput{Endpoint: "https://" + h.host(), Bucket: "claudam-backups",
		PathStyle: boolp(true), AccessKeyID: testKeyID, SecretAccessKey: str(testSecret)})
	var re *resources.Error
	if !errors.As(err, &re) || re.Code != resources.CodeConflict || re.Details["reason"] != "TestRunning" {
		t.Fatalf("second test while one runs: %v", err)
	}
	<-held
	he.b.TestTimeout = 300 * time.Millisecond
	start := time.Now()
	res, err = he.b.TestRemote(ctx, backup.RemoteInput{Endpoint: "https://" + h.host(), Bucket: "claudam-backups",
		PathStyle: boolp(true), AccessKeyID: testKeyID, SecretAccessKey: str(testSecret)})
	if err != nil || res.Result != "no answer within 300ms" {
		t.Fatalf("hang: %+v %v", res, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("hang took %s", d)
	}
}

// An http:// endpoint (2026-12-20, 08 §2.16): no TLS, the body goes with
// the streaming signature and still matches its Content-MD5; uploads and
// the connection test both succeed. The scheme is kept as saved.
func TestBackupUploadPlainHTTP(t *testing.T) {
	ctx := context.Background()
	f := newPlainFakeS3(t)
	e := newRemoteEnv(t, f)
	r, err := backup.SaveRemote(ctx, e.db, e.keys.Master, backup.RemoteInput{
		Endpoint: "HTTP://" + f.host() + "/", Bucket: "claudam-backups", PathStyle: boolp(true),
		AccessKeyID: testKeyID, SecretAccessKey: str(testSecret),
	})
	if err != nil || r.Endpoint != "http://"+f.host() {
		t.Fatalf("saved %+v %v", r, err)
	}
	res, err := e.b.Once(ctx)
	if err != nil || res.Remote == nil || res.Remote.Result != "ok" {
		t.Fatalf("upload %+v %v", res, err)
	}
	local, _ := os.ReadFile(res.Path)
	if got := f.objects[f.host()+" /claudam-backups/"+res.Remote.Object]; string(got) != string(local) {
		t.Fatalf("stored %d bytes, the backup has %d", len(got), len(local))
	}
	tr, err := e.b.TestRemote(ctx, backup.RemoteInput{Endpoint: "http://" + f.host(), Bucket: "claudam-backups",
		PathStyle: boolp(true), AccessKeyID: testKeyID})
	if err != nil || tr.Result != "ok" {
		t.Fatalf("test %+v %v", tr, err)
	}
	if f.streamed != 2 {
		t.Fatalf("%d of the PUTs had the streaming signature, want 2", f.streamed)
	}
	for _, a := range f.auth {
		if strings.Contains(a, testSecret) {
			t.Fatal("the secret on the wire")
		}
	}
	// Other schemes stay refused.
	for _, ep := range []string{"ftp://" + f.host(), "s3://claudam-backups", f.host()} {
		if _, err := e.b.TestRemote(ctx, backup.RemoteInput{Endpoint: ep, Bucket: "claudam-backups",
			AccessKeyID: testKeyID, SecretAccessKey: str(testSecret)}); !isCode(err, resources.CodeSchemaInvalidValue, "endpoint") {
			t.Fatalf("%s: %v", ep, err)
		}
	}
	e.noSecret("")
}
