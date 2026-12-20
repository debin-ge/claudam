package backup

// Uploading backups to S3-compatible storage (08 §2.16, 09 §8). The
// configuration is one database row (backup_remote, 05 §2.5) changed
// through the API (03 §4.2); its secret access key is sealed with the
// master key and never read back out. claudam-control writes and reads objects
// but never deletes them: old backups expire by the bucket's own rules.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Defaults of the upload configuration (03 §4.2).
const (
	DefaultRegion = "us-east-1"
	DefaultPrefix = "claudam/"
	// uploadRetries bounds minio-go's own retries of one request; the
	// hourly check retries the rest.
	uploadRetries = 3
	resultOK      = "ok"
	secretTable   = "backup_remote"
	secretColumn  = "secret_access_key"
	// testObject is the name, under the prefix, of the connection test's
	// object; each test overwrites it (03 §4.2).
	testObject = "claudam-connection-test"
	// testRetries bounds minio-go's retries in a connection test: the
	// page waits on it.
	testRetries        = 1
	defaultTestTimeout = 30 * time.Second
)

// testContent is the connection test's object: fixed, with nothing about
// the host or the configuration in it.
var testContent = []byte("claudam connection test\n")

// RemoteInput is a PUT of the upload configuration. Absent optional fields
// take their defaults; an absent secret keeps the stored one.
type RemoteInput struct {
	Endpoint        string  `json:"endpoint"`
	Region          *string `json:"region" claudam:"optional"`
	Bucket          string  `json:"bucket"`
	Prefix          *string `json:"prefix" claudam:"optional"`
	PathStyle       *bool   `json:"pathStyle" claudam:"optional"`
	AccessKeyID     string  `json:"accessKeyId"`
	SecretAccessKey *string `json:"secretAccessKey" claudam:"optional"`
}

// Remote is the stored configuration as shown to the operator: never the
// secret, only whether one is set.
type Remote struct {
	Endpoint    string     `json:"endpoint"`
	Region      string     `json:"region"`
	Bucket      string     `json:"bucket"`
	Prefix      string     `json:"prefix"`
	PathStyle   bool       `json:"pathStyle"`
	AccessKeyID string     `json:"accessKeyId"`
	SecretSet   bool       `json:"secretSet"`
	Version     int64      `json:"version"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	LastAt      *time.Time `json:"lastAt"`
	LastResult  *string    `json:"lastResult"`
	LastObject  *string    `json:"lastObject"`
}

// RemoteResult is one backup's upload outcome.
type RemoteResult struct {
	Object string `json:"object"`
	Result string `json:"result"`
}

var (
	regionRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	prefixRe = regexp.MustCompile(`^([A-Za-z0-9!_.*'()-]+/)*$`)
	keyIDRe  = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)
	secretRe = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
)

func invalidField(field, format string, args ...any) error {
	return resources.Errf(resources.CodeSchemaInvalidValue, format, args...).WithDetail("field", field)
}

// normalize fills defaults and checks every field; it never echoes the
// secret.
func (in *RemoteInput) normalize() error {
	// http is taken too (2026-12-20, 08 §2.16): the secret never goes on
	// the wire and the body is signed chunk by chunk, but a man in the
	// middle sees the object names and can fake a success.
	u, err := url.Parse(in.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return invalidField("endpoint", "endpoint must be https://<host>[:port] or http://<host>[:port] without a path")
	}
	in.Endpoint = u.Scheme + "://" + u.Host
	if in.Region == nil {
		r := DefaultRegion
		in.Region = &r
	}
	if !regionRe.MatchString(*in.Region) {
		return invalidField("region", "region must be 1 to 32 of a-z, 0-9 and -")
	}
	if err := s3utils.CheckValidBucketNameStrict(in.Bucket); err != nil {
		return invalidField("bucket", "bucket: %v", err)
	}
	if in.Prefix == nil {
		p := DefaultPrefix
		in.Prefix = &p
	}
	if len(*in.Prefix) > 200 || !prefixRe.MatchString(*in.Prefix) || strings.Contains(*in.Prefix, "..") {
		return invalidField("prefix", "prefix must be empty or path segments ending in /")
	}
	if in.PathStyle == nil {
		f := false
		in.PathStyle = &f
	}
	if !keyIDRe.MatchString(in.AccessKeyID) {
		return invalidField("accessKeyId", "accessKeyId must be 1 to 128 printable characters without spaces")
	}
	if in.SecretAccessKey != nil && !secretRe.MatchString(*in.SecretAccessKey) {
		return invalidField("secretAccessKey", "secretAccessKey must be 1 to 256 printable characters without spaces")
	}
	return nil
}

func secretRow(version int64) string { return strconv.FormatInt(version, 10) }

// SaveRemote stores the configuration as the next version. The secret is
// sealed again under the new version, so a ciphertext only opens on the
// row version it was written for. The last upload result is cleared: the
// first failure under the new settings is reported.
func SaveRemote(ctx context.Context, db *pg.DB, v *vault.Vault, in RemoteInput) (Remote, error) {
	if err := in.normalize(); err != nil {
		return Remote{}, err
	}
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		var oldVersion int64
		var ct, nonce []byte
		var kid string
		err := tx.QueryRow(ctx, `SELECT version, secret_ct, secret_nonce, key_id FROM backup_remote FOR UPDATE`).
			Scan(&oldVersion, &ct, &nonce, &kid)
		exists := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var secret []byte
		switch {
		case in.SecretAccessKey != nil:
			secret = []byte(*in.SecretAccessKey)
		case exists:
			if secret, err = secrets.OpenField(v, secretTable, secretRow(oldVersion), secretColumn, ct, nonce, kid); err != nil {
				return fmt.Errorf("opening the stored secret access key: %w", err)
			}
		default:
			return resources.Errf(resources.CodeSchemaMissingField, "secretAccessKey: missing field").WithDetail("field", "secretAccessKey")
		}
		version := oldVersion + 1
		nct, nnonce, nkid, err := secrets.SealField(v, secretTable, secretRow(version), secretColumn, secret)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO backup_remote (singleton, endpoint, region, bucket, prefix, path_style, access_key_id,
			secret_ct, secret_nonce, key_id, version, updated_at)
			VALUES (true, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now())
			ON CONFLICT (singleton) DO UPDATE SET endpoint = EXCLUDED.endpoint, region = EXCLUDED.region, bucket = EXCLUDED.bucket,
			  prefix = EXCLUDED.prefix, path_style = EXCLUDED.path_style, access_key_id = EXCLUDED.access_key_id,
			  secret_ct = EXCLUDED.secret_ct, secret_nonce = EXCLUDED.secret_nonce, key_id = EXCLUDED.key_id,
			  version = EXCLUDED.version, updated_at = now(), last_at = NULL, last_result = NULL, last_object = NULL`,
			in.Endpoint, *in.Region, in.Bucket, *in.Prefix, *in.PathStyle, in.AccessKeyID, nct, nnonce, nkid, version)
		return err
	})
	if err != nil {
		return Remote{}, err
	}
	r, err := GetRemote(ctx, db)
	if err != nil {
		return Remote{}, err
	}
	return *r, nil
}

// GetRemote reads the configuration without the secret; nil when none.
func GetRemote(ctx context.Context, db *pg.DB) (*Remote, error) {
	var r Remote
	err := db.Pool.QueryRow(ctx, `SELECT endpoint, region, bucket, prefix, path_style, access_key_id, version, updated_at,
		last_at, last_result, last_object FROM backup_remote`).
		Scan(&r.Endpoint, &r.Region, &r.Bucket, &r.Prefix, &r.PathStyle, &r.AccessKeyID, &r.Version, &r.UpdatedAt,
			&r.LastAt, &r.LastResult, &r.LastObject)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.SecretSet = true
	r.UpdatedAt = r.UpdatedAt.UTC()
	return &r, nil
}

// DeleteRemote turns uploads off; it reports whether there was a
// configuration. Objects already in the bucket stay.
func DeleteRemote(ctx context.Context, db *pg.DB) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM backup_remote`)
	return tag.RowsAffected() > 0, err
}

// remoteConfig is the configuration with its opened secret, used only
// for one upload.
type remoteConfig struct {
	Remote
	secret string
}

func loadRemote(ctx context.Context, db *pg.DB, v *vault.Vault) (*remoteConfig, error) {
	r, err := GetRemote(ctx, db)
	if err != nil || r == nil {
		return nil, err
	}
	var ct, nonce []byte
	var kid string
	if err := db.Pool.QueryRow(ctx, `SELECT secret_ct, secret_nonce, key_id FROM backup_remote WHERE version = $1`, r.Version).
		Scan(&ct, &nonce, &kid); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil // deleted or replaced in between; the next check uploads
		}
		return nil, err
	}
	sec, err := secrets.OpenField(v, secretTable, secretRow(r.Version), secretColumn, ct, nonce, kid)
	if err != nil {
		return nil, fmt.Errorf("opening the secret access key: %w", err)
	}
	return &remoteConfig{Remote: *r, secret: string(sec)}, nil
}

// put uploads one file in a single PUT with Content-MD5 and checks the
// stored size with a HEAD (08 §2.16).
func (b *Backups) put(ctx context.Context, cfg *remoteConfig, object, path string, size int64) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("local backup file: %w", err)
	}
	defer f.Close()
	return b.putObject(ctx, cfg, object, f, size, uploadRetries)
}

// putObject is put for any reader; the connection test shares it.
func (b *Backups) putObject(ctx context.Context, cfg *remoteConfig, object string, body io.Reader, size int64, retries int) error {
	u, _ := url.Parse(cfg.Endpoint) // normalized when saved
	lookup := minio.BucketLookupDNS
	if cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}
	tr := b.Transport
	if tr == nil {
		t, err := minio.DefaultTransport(u.Scheme == "https")
		if err != nil {
			return err
		}
		tr = t
	}
	cl, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKeyID, cfg.secret, ""),
		Secure:       u.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: lookup,
		Transport:    tr,
		MaxRetries:   retries,
	})
	if err != nil {
		return err
	}
	if _, err := cl.PutObject(ctx, cfg.Bucket, object, body, size, minio.PutObjectOptions{
		ContentType: "application/octet-stream", SendContentMd5: true, DisableMultipart: true,
	}); err != nil {
		return err
	}
	st, err := cl.StatObject(ctx, cfg.Bucket, object, minio.StatObjectOptions{})
	if err != nil {
		return err
	}
	if st.Size != size {
		return fmt.Errorf("stored object has %d bytes, the backup %d", st.Size, size)
	}
	return nil
}

// TestRemote checks a configuration without saving it (03 §4.2): it
// writes the fixed test object under the given prefix and reads its size
// back, through the same code as an upload. An absent secret is the
// stored one. Invalid input is an error; a failure on the storage side is
// a result, written like an upload's. Nothing is stored and no event is
// recorded. One test runs at a time; another meanwhile is a Conflict.
func (b *Backups) TestRemote(ctx context.Context, in RemoteInput) (RemoteResult, error) {
	if err := in.normalize(); err != nil {
		return RemoteResult{}, err
	}
	if !b.testMu.TryLock() {
		return RemoteResult{}, resources.Errf(resources.CodeConflict, "a connection test is already running").WithDetail("reason", "TestRunning")
	}
	defer b.testMu.Unlock()
	var secret string
	if in.SecretAccessKey != nil {
		secret = *in.SecretAccessKey
	} else {
		if b.Vault == nil {
			return RemoteResult{}, errors.New("uploads are off in this process")
		}
		stored, err := loadRemote(ctx, b.DB, b.Vault)
		if err != nil {
			return RemoteResult{}, err
		}
		if stored == nil {
			return RemoteResult{}, resources.Errf(resources.CodeSchemaMissingField, "secretAccessKey: missing field").WithDetail("field", "secretAccessKey")
		}
		secret = stored.secret
	}
	cfg := &remoteConfig{Remote: Remote{Endpoint: in.Endpoint, Region: *in.Region, Bucket: in.Bucket, Prefix: *in.Prefix,
		PathStyle: *in.PathStyle, AccessKeyID: in.AccessKeyID}, secret: secret}
	timeout := b.TestTimeout
	if timeout <= 0 {
		timeout = defaultTestTimeout
	}
	// context.WithTimeout runs on the monotonic clock (CLAUDE.md).
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	object := cfg.Prefix + testObject
	err := b.putObject(tctx, cfg, object, bytes.NewReader(testContent), int64(len(testContent)), testRetries)
	if err != nil && tctx.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("no answer within %s", timeout)
	}
	return RemoteResult{Object: object, Result: uploadResult(err, secret)}, nil
}

// uploadResult turns an upload error into the text stored and shown: the
// HTTP status and S3 error code when there is one, otherwise the first
// line of the error, never with the secret in it.
func uploadResult(err error, secret string) string {
	if err == nil {
		return resultOK
	}
	if er := minio.ToErrorResponse(err); er.Code != "" {
		if er.StatusCode != 0 {
			return fmt.Sprintf("%d %s", er.StatusCode, er.Code)
		}
		return er.Code
	}
	s := firstLine(err.Error())
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	if len(s) > 300 {
		s = s[:300]
	}
	if s == resultOK || s == "" {
		s = "upload failed"
	}
	return s
}

// readOnly reports whether this instance is read-only: a restored copy
// must not write into the same bucket (08 §2.16).
func (b *Backups) readOnly(ctx context.Context) (bool, error) {
	in, err := b.DB.GetInstance(ctx)
	if err != nil {
		return false, err
	}
	return in.ReadOnlyReason != nil, nil
}

// uploadLocked uploads one backup row's file; b.mu is held. It returns
// nil when uploads are off or the instance is read-only.
func (b *Backups) uploadLocked(ctx context.Context, id int64, path string, size int64) (*RemoteResult, error) {
	if b.Vault == nil {
		return nil, nil
	}
	if ro, err := b.readOnly(ctx); err != nil || ro {
		return nil, err
	}
	cfg, err := loadRemote(ctx, b.DB, b.Vault)
	if err != nil || cfg == nil {
		return nil, err
	}
	object := cfg.Prefix + filepath.Base(path)
	uerr := b.put(ctx, cfg, object, path, size)
	res := uploadResult(uerr, cfg.secret)
	var prev *string
	if err := b.DB.Pool.QueryRow(ctx, `SELECT last_result FROM backup_remote WHERE version = $1`, cfg.Version).Scan(&prev); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if _, err := b.DB.Pool.Exec(ctx, `UPDATE backups SET remote_at = now(), remote_result = $2 WHERE id = $1`, id, res); err != nil {
		return nil, err
	}
	if _, err := b.DB.Pool.Exec(ctx, `UPDATE backup_remote SET last_at = now(), last_result = $2, last_object = $3 WHERE version = $1`,
		cfg.Version, res, object); err != nil {
		return nil, err
	}
	out := &RemoteResult{Object: object, Result: res}
	if uerr == nil {
		_ = b.DB.AddEvent(ctx, nil, resources.LevelInfo, resources.EvCPBackupUploaded, "", "", "backup uploaded",
			map[string]any{"object": object, "sizeBytes": size})
		return out, nil
	}
	if b.Log != nil {
		b.Log.Warn("backup upload failed", "object", object, "result", res)
	}
	// Only the first of consecutive failures is an event (02 §8).
	if prev == nil || *prev == resultOK {
		_ = b.DB.AddEvent(ctx, nil, resources.LevelCritical, resources.EvCPBackupUploadFailed, "", "", "backup upload failed: "+res,
			map[string]any{"object": object, "error": res})
	}
	return out, nil
}

// UploadLatest uploads the newest good backup when it has not been
// uploaded yet, or always with force (a changed configuration, 08 §2.16).
// Older backups are never uploaded afterwards.
func (b *Backups) UploadLatest(ctx context.Context, force bool) (*RemoteResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var id, size int64
	var path string
	var remote *string
	err := b.DB.Pool.QueryRow(ctx, `SELECT id, path, size_bytes, remote_result FROM backups WHERE result = 'ok' ORDER BY id DESC LIMIT 1`).
		Scan(&id, &path, &size, &remote)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !force && remote != nil && *remote == resultOK {
		return nil, nil
	}
	return b.uploadLocked(ctx, id, path, size)
}
