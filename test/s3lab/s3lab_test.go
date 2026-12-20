//go:build s3lab

// Package s3lab is the backup upload lab (10 M7-07, 08 §2.16): the real
// upload code against an S3-compatible server (versitygw) with TLS in
// Docker on this Mac. A plain user may only put and get objects; the lab
// uploads a real backup with it, downloads the object with the AWS CLI,
// opens it with the recovery key, and checks that the user can neither
// delete nor list. Run with `make s3lab`; needs Docker, not in ci.
//
// Every key and certificate is made for this run and removed after it.
// Credentials reach the containers through the environment, never
// through command-line arguments.
package s3lab

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"claudam/internal/control/backup"
	"claudam/internal/control/keys"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

const (
	gwImage  = "versity/versitygw:v1.12.0"
	cliImage = "amazon/aws-cli:2.44.1"
	bucket   = "claudam-backups"
	loopback = "127.0.0.1"
)

// root is the container file system root; mount points are built from it.
const root = "/"

// colon builds "127.0.0.1::7070" (any free host port) piece by piece.
const colon = ":"

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// lab is one versitygw container and the directory mounted into it.
type lab struct {
	t        *testing.T
	name     string
	dir      string // on this Mac; mounted at root+"lab"
	s3Port   string
	rootKey  string
	rootSec  string
	userKey  string
	userSec  string
	certPool *x509.CertPool
}

func (l *lab) mount() string { return "type=bind,src=" + l.dir + ",dst=" + root + "lab" }

// docker runs docker with env added to its environment; env values are
// passed to containers as "-e NAME" without the value.
func (l *lab) docker(env map[string]string, args ...string) (string, error) {
	l.t.Helper()
	cmd := exec.Command("docker", args...)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	s := string(out)
	for _, v := range env {
		s = strings.ReplaceAll(s, v, "[redacted]")
	}
	return s, err
}

func (l *lab) aws(key, secret string, args ...string) (string, error) {
	env := map[string]string{"AWS_ACCESS_KEY_ID": key, "AWS_SECRET_ACCESS_KEY": secret}
	a := []string{"run", "--rm", "--network", "container:" + l.name, "--mount", l.mount(),
		"-e", "AWS_ACCESS_KEY_ID", "-e", "AWS_SECRET_ACCESS_KEY", "-e", "AWS_DEFAULT_REGION=us-east-1",
		"-e", "AWS_CA_BUNDLE=" + root + "lab" + root + "cert.pem", cliImage,
		"--endpoint-url", "https://" + loopback + ":7070"}
	return l.docker(env, append(a, args...)...)
}

// writeCert makes a throwaway certificate for 127.0.0.1.
func (l *lab) writeCert() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		l.t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: loopback},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP(loopback)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		l.t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(filepath.Join(l.dir, "cert.pem"), certPEM, 0o644); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o644); err != nil {
		l.t.Fatal(err)
	}
	l.certPool = x509.NewCertPool()
	l.certPool.AppendCertsFromPEM(certPEM)
}

func startLab(t *testing.T) *lab {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// Under the repository's ignored .local: Docker Desktop shares it.
	dir := filepath.Join(repo, ".local", "s3lab-"+randHex(4))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l := &lab{t: t, name: "claudam-s3lab-" + randHex(4), dir: dir,
		rootKey: "R" + randHex(8), rootSec: randHex(20), userKey: "U" + randHex(8), userSec: randHex(20)}
	t.Cleanup(func() {
		_, _ = l.docker(nil, "rm", "-f", "-v", l.name)
		_ = os.RemoveAll(dir)
	})
	l.writeCert()
	data, iam, lb := root+"tmp"+root+"data", root+"tmp"+root+"iam", root+"lab"+root
	start := "mkdir -p " + data + " " + iam + " && exec versitygw --cert " + lb + "cert.pem --key " + lb + "key.pem" +
		" --admin-port :7071 --admin-cert " + lb + "cert.pem --admin-cert-key " + lb + "key.pem --iam-dir " + iam + " posix " + data
	if out, err := l.docker(map[string]string{"ROOT_ACCESS_KEY_ID": l.rootKey, "ROOT_SECRET_ACCESS_KEY": l.rootSec},
		"run", "-d", "--name", l.name, "-p", loopback+colon+colon+"7070", "--mount", l.mount(),
		"-e", "ROOT_ACCESS_KEY_ID", "-e", "ROOT_SECRET_ACCESS_KEY", "--entrypoint", "sh", gwImage, "-c", start); err != nil {
		t.Fatalf("docker run: %v %s", err, out)
	}
	out, err := l.docker(nil, "port", l.name, "7070/tcp")
	if err != nil {
		t.Fatalf("docker port: %v %s", err, out)
	}
	_, l.s3Port, _ = net.SplitHostPort(strings.TrimSpace(strings.Split(out, "\n")[0]))
	deadline := time.Now().Add(60 * time.Second)
	for {
		c, err := tls.Dial("tcp", loopback+":"+l.s3Port, &tls.Config{RootCAs: l.certPool})
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			logs, _ := l.docker(nil, "logs", l.name)
			t.Fatalf("versitygw not up: %v\n%s", err, logs)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if out, err := l.aws(l.rootKey, l.rootSec, "s3api", "create-bucket", "--bucket", bucket); err != nil {
		t.Fatalf("create-bucket: %v %s", err, out)
	}
	admin := "versitygw admin --access \"$ADMIN_ACCESS_KEY_ID\" --secret \"$ADMIN_SECRET_ACCESS_KEY\" --endpoint-url https://" + loopback +
		":7071 --allow-insecure create-user --access \"$UA\" --secret \"$US\" --role user"
	if out, err := l.docker(map[string]string{"ADMIN_ACCESS_KEY_ID": l.rootKey, "ADMIN_SECRET_ACCESS_KEY": l.rootSec, "UA": l.userKey, "US": l.userSec},
		"run", "--rm", "--network", "container:"+l.name, "-e", "ADMIN_ACCESS_KEY_ID", "-e", "ADMIN_SECRET_ACCESS_KEY", "-e", "UA", "-e", "US",
		"--entrypoint", "sh", gwImage, "-c", admin); err != nil {
		t.Fatalf("create-user: %v %s", err, out)
	}
	// 09 §8: the key may only write and read objects of this bucket.
	pol, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
		"Effect": "Allow", "Principal": map[string]any{"AWS": []string{l.userKey}},
		"Action": []string{"s3:PutObject", "s3:GetObject"}, "Resource": []string{"arn:aws:s3:::" + bucket + root + "*"}}}})
	if out, err := l.aws(l.rootKey, l.rootSec, "s3api", "put-bucket-policy", "--bucket", bucket, "--policy", string(pol)); err != nil {
		t.Fatalf("put-bucket-policy: %v %s", err, out)
	}
	return l
}

func TestS3Lab(t *testing.T) {
	ctx := context.Background()
	l := startLab(t)
	url := pgtest.URL(t)
	db, err := pg.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	k, gen, err := keys.Ensure(filepath.Join(t.TempDir(), "keys"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := age.ParseX25519Identity(gen.Recovery)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitInstance(ctx, k.Instance.ControllerID, k.Instance.Epoch); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: l.certPool}
	b := &backup.Backups{DB: db, Keys: k, Dir: t.TempDir(), Dump: pgtest.Dump(url), Keep: 3, Vault: k.Master, Transport: tr,
		Log: slog.New(slog.NewTextHandler(&logs, nil))}

	endpoint := "https://" + loopback + ":" + l.s3Port
	prefix := "lab/"
	pathStyle := true // a bucket name cannot sit in front of an IP address
	if _, err := backup.SaveRemote(ctx, db, k.Master, backup.RemoteInput{Endpoint: endpoint, Bucket: bucket, Prefix: &prefix,
		PathStyle: &pathStyle, AccessKeyID: l.userKey, SecretAccessKey: &l.userSec}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := b.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("backup %s, %d bytes; upload %+v in %v", filepath.Base(res.Path), res.Size, res.Remote, time.Since(start).Round(time.Millisecond))
	if res.Remote == nil || res.Remote.Result != "ok" || res.Remote.Object != prefix+filepath.Base(res.Path) {
		t.Fatalf("upload %+v; log:\n%s", res.Remote, logs.String())
	}

	// Download with the AWS CLI as the restricted user and open it with
	// the recovery key (09 §8).
	obj := res.Remote.Object
	if out, err := l.aws(l.userKey, l.userSec, "s3", "cp", "s3:"+root+root+bucket+root+obj, root+"lab"+root+"dl.age"); err != nil {
		t.Fatalf("download: %v %s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(l.dir, "dl.age"))
	if err != nil {
		t.Fatal(err)
	}
	local, _ := os.ReadFile(res.Path)
	if !bytes.Equal(got, local) {
		t.Fatal("the downloaded object differs from the local backup")
	}
	files := openBackup(t, got, recovery)
	var man backup.Manifest
	if err := json.Unmarshal(files["manifest.json"], &man); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(files["db.sql"])
	if man.DBSHA256 != hex.EncodeToString(sum[:]) || man.ControllerID != k.Instance.ControllerID || man.Epoch != k.Instance.Epoch {
		t.Fatalf("manifest %+v", man)
	}
	t.Logf("downloaded and opened: manifest epoch %d, db.sql %d bytes", man.Epoch, len(files["db.sql"]))

	// The key can neither delete nor list (S3: old backups expire by the
	// bucket's own rules).
	if out, err := l.aws(l.userKey, l.userSec, "s3api", "delete-object", "--bucket", bucket, "--key", obj); err == nil || !strings.Contains(out, "AccessDenied") {
		t.Fatalf("delete allowed: %v %s", err, out)
	}
	if out, err := l.aws(l.userKey, l.userSec, "s3api", "list-objects-v2", "--bucket", bucket); err == nil || !strings.Contains(out, "AccessDenied") {
		t.Fatalf("list allowed: %v %s", err, out)
	}
	if out, err := l.aws(l.rootKey, l.rootSec, "s3api", "head-object", "--bucket", bucket, "--key", obj); err != nil {
		t.Fatalf("object gone after the refused delete: %v %s", err, out)
	}
	t.Log("delete and list refused for the upload key; the object stays")

	// The connection test (03 §4.2): with the stored secret it writes the
	// fixed object and reads it back; a wrong secret is the server's
	// error code. Neither is an event.
	tr2, err := b.TestRemote(ctx, backup.RemoteInput{Endpoint: endpoint, Bucket: bucket, Prefix: &prefix,
		PathStyle: &pathStyle, AccessKeyID: l.userKey})
	if err != nil || tr2.Result != "ok" || tr2.Object != prefix+"claudam-connection-test" {
		t.Fatalf("connection test: %+v %v; log:\n%s", tr2, err, logs.String())
	}
	if out, err := l.aws(l.rootKey, l.rootSec, "s3api", "head-object", "--bucket", bucket, "--key", tr2.Object); err != nil {
		t.Fatalf("test object missing: %v %s", err, out)
	}
	bad := randHex(20)
	tr3, err := b.TestRemote(ctx, backup.RemoteInput{Endpoint: endpoint, Bucket: bucket, Prefix: &prefix,
		PathStyle: &pathStyle, AccessKeyID: l.userKey, SecretAccessKey: &bad})
	if err != nil || tr3.Result == "ok" || strings.Contains(tr3.Result, bad) {
		t.Fatalf("connection test with a wrong secret: %+v %v", tr3, err)
	}
	t.Logf("connection test: %s; with a wrong secret: %s", tr2.Result, tr3.Result)

	// A wrong secret: recorded as the server's error code, one event.
	wrong := randHex(20)
	if _, err := backup.SaveRemote(ctx, db, k.Master, backup.RemoteInput{Endpoint: endpoint, Bucket: bucket, Prefix: &prefix,
		PathStyle: &pathStyle, AccessKeyID: l.userKey, SecretAccessKey: &wrong}); err != nil {
		t.Fatal(err)
	}
	rr, err := b.UploadLatest(ctx, true)
	if err != nil || rr == nil || rr.Result == "ok" {
		t.Fatalf("wrong secret: %+v %v", rr, err)
	}
	t.Logf("wrong secret: %s", rr.Result)
	evs, err := db.ListEvents(ctx, 0, 0, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	var all strings.Builder
	for _, e := range evs {
		n[e.Code]++
		all.WriteString(e.Message)
		all.Write(e.Details)
	}
	if n[resources.EvCPBackupUploaded] != 1 || n[resources.EvCPBackupUploadFailed] != 1 {
		t.Fatalf("events %v", n)
	}
	for _, s := range []string{l.userSec, wrong} {
		if strings.Contains(all.String(), s) || strings.Contains(logs.String(), s) || strings.Contains(rr.Result, s) {
			t.Fatal("a secret reached an event, the log or a result")
		}
	}

	// An http:// endpoint (2026-12-20, 08 §2.16): minio-go then sends the
	// body with the streaming signature (aws-chunked). versitygw here only
	// speaks TLS, so a relay takes plain TCP and passes the bytes on over
	// TLS unchanged: the server checks the very request an http:// upload
	// sends. The upload of the whole backup must land byte for byte.
	plain := "http://" + plainRelay(t, loopback+":"+l.s3Port, l.certPool)
	if _, err := backup.SaveRemote(ctx, db, k.Master, backup.RemoteInput{Endpoint: plain, Bucket: bucket, Prefix: &prefix,
		PathStyle: &pathStyle, AccessKeyID: l.userKey, SecretAccessKey: &l.userSec}); err != nil {
		t.Fatal(err)
	}
	b.Transport = nil // minio-go's own transport, as in claudam-control
	if tr4, err := b.TestRemote(ctx, backup.RemoteInput{Endpoint: plain, Bucket: bucket, Prefix: &prefix,
		PathStyle: &pathStyle, AccessKeyID: l.userKey}); err != nil || tr4.Result != "ok" {
		t.Fatalf("connection test over http: %+v %v; log:\n%s", tr4, err, logs.String())
	}
	up, err := b.UploadLatest(ctx, true)
	if err != nil || up == nil || up.Result != "ok" {
		t.Fatalf("upload over http: %+v %v; log:\n%s", up, err, logs.String())
	}
	if out, err := l.aws(l.userKey, l.userSec, "s3", "cp", "s3:"+root+root+bucket+root+up.Object, root+"lab"+root+"plain.age"); err != nil {
		t.Fatalf("download: %v %s", err, out)
	}
	got2, _ := os.ReadFile(filepath.Join(l.dir, "plain.age"))
	if !bytes.Equal(got2, local) {
		t.Fatalf("the object uploaded over http differs from the backup (%d bytes, want %d)", len(got2), len(local))
	}
	openBackup(t, got2, recovery)
	t.Logf("over http: connection test ok, upload ok, %d bytes downloaded and opened", len(got2))
}

// plainRelay listens on loopback without TLS and passes every connection's
// bytes on to target over TLS, unchanged; it returns its address.
func plainRelay(t *testing.T, target string, roots *x509.CertPool) string {
	t.Helper()
	ln, err := net.Listen("tcp", loopback+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				up, err := tls.Dial("tcp", target, &tls.Config{RootCAs: roots})
				if err != nil {
					return
				}
				defer up.Close()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
				go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return ln.Addr().String()
}

func openBackup(t *testing.T, b []byte, id age.Identity) map[string][]byte {
	t.Helper()
	r, err := age.Decrypt(bytes.NewReader(b), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		out[h.Name] = data
	}
}
