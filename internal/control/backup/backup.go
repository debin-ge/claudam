// Package backup writes claudam-control backups (09 §8, 03 §5): a pg_dump of the
// database and the whole key directory in one tar, encrypted to the age
// recipient backup.pub. The dump ends by marking the instance read-only
// ("restored from backup"), so any restore starts read-only until a
// takeover, and by closing the service ports it cannot vouch for (docs/13
// §5).
package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"claudam/internal/agent/vault"
	"claudam/internal/control/keys"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/version"
)

// Defaults of CLAUDAM_BACKUP_SCHEDULE.
const (
	DefaultInterval = 24 * time.Hour
	DefaultKeep     = 14
	CheckEvery      = time.Hour
	// RestoredReason is the read-only reason a restored database starts
	// with (05 §2.1).
	RestoredReason = "restored from backup: POST /api/v1/system/takeover to resume writes"
	filePrefix     = "claudam-backup-"
	// legacyFilePrefix names the backups written before the rename to
	// claudam (08 rule 3.5); they count and are pruned like the others.
	legacyFilePrefix = "cc-backup-"
	fileSuffix       = ".tar.age"
)

// ParseSchedule reads "<interval>,<keep>" (03 §5).
func ParseSchedule(s string) (time.Duration, int, error) {
	if s == "" {
		return DefaultInterval, DefaultKeep, nil
	}
	a, b, ok := strings.Cut(s, ",")
	if !ok {
		return 0, 0, fmt.Errorf("CLAUDAM_BACKUP_SCHEDULE must be <interval>,<keep>, e.g. 24h,14")
	}
	iv, err := time.ParseDuration(strings.TrimSpace(a))
	if strings.TrimSpace(a) == "0" {
		iv, err = 0, nil
	}
	if err != nil || iv < 0 {
		return 0, 0, fmt.Errorf("CLAUDAM_BACKUP_SCHEDULE interval %q: %v", a, err)
	}
	keep, err := strconv.Atoi(strings.TrimSpace(b))
	if err != nil || keep < 1 {
		return 0, 0, fmt.Errorf("CLAUDAM_BACKUP_SCHEDULE keep %q must be at least 1", b)
	}
	return iv, keep, nil
}

// Dumper writes a plain SQL dump of the database.
type Dumper func(ctx context.Context, w io.Writer) error

// PGDump runs pg_dump against databaseURL. The password goes through the
// environment, never the command line.
func PGDump(databaseURL string) Dumper {
	return func(ctx context.Context, w io.Writer) error {
		u, err := url.Parse(databaseURL)
		if err != nil {
			return fmt.Errorf("database URL: %w", err)
		}
		env := os.Environ()
		if u.User != nil {
			if p, ok := u.User.Password(); ok {
				env = append(env, "PGPASSWORD="+p)
			}
			u.User = url.User(u.User.Username())
		}
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, "pg_dump", append(slices.Clone(pg.DumpFlags), "--dbname="+u.String())...)
		cmd.Env, cmd.Stdout, cmd.Stderr = env, w, &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("pg_dump: %v: %s", err, firstLine(stderr.String()))
		}
		return nil
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// Manifest is manifest.json inside a backup.
type Manifest struct {
	Version      string `json:"version"`
	ControllerID string `json:"controllerId"`
	Epoch        int64  `json:"epoch"`
	At           string `json:"at"`
	DBSHA256     string `json:"dbSha256"`
}

// Result describes one backup.
type Result struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"sizeBytes"`
	// Remote is this backup's upload to S3-compatible storage; nil when
	// uploads are off or the instance is read-only (08 §2.16).
	Remote *RemoteResult `json:"remote"`
}

// Backups makes backups on demand and on a schedule.
type Backups struct {
	DB       *pg.DB
	Keys     *keys.Dir
	Dir      string
	Dump     Dumper
	Interval time.Duration
	Keep     int
	Log      *slog.Logger
	Now      func() time.Time
	// Vault opens the upload's secret access key; nil turns uploads off
	// (08 §2.16).
	Vault *vault.Vault
	// Transport carries the uploads; nil is minio-go's default, which
	// honours HTTPS_PROXY. Tests trust their own TLS server through it.
	Transport http.RoundTripper
	// TestTimeout bounds one connection test; zero is 30 seconds
	// (03 §4.2). Tests shorten it.
	TestTimeout time.Duration

	mu sync.Mutex
	// testMu lets one connection test run at a time (each may wait the
	// whole TestTimeout on an outbound connection).
	testMu sync.Mutex
}

func (b *Backups) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Run makes a backup whenever the last good one is older than Interval,
// checking at start and every CheckEvery; each check also uploads the
// newest good backup if it is not uploaded yet (08 §2.16). With Interval
// 0 only the uploads are checked.
func (b *Backups) Run(ctx context.Context) {
	for {
		if b.Interval > 0 && b.due(ctx) {
			_, _ = b.Once(ctx)
		}
		if _, err := b.UploadLatest(ctx, false); err != nil && ctx.Err() == nil && b.Log != nil {
			b.Log.Warn("backup upload check", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(CheckEvery):
		}
	}
}

func (b *Backups) due(ctx context.Context) bool {
	var last *time.Time
	err := b.DB.Pool.QueryRow(ctx, `SELECT max(at) FROM backups WHERE result = 'ok'`).Scan(&last)
	if err != nil {
		return ctx.Err() == nil
	}
	return last == nil || b.now().Sub(*last) >= b.Interval
}

// Once makes one backup now, records it and prunes old files.
func (b *Backups) Once(ctx context.Context) (Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	res, err := b.write(ctx)
	result := "ok"
	if err != nil {
		result = firstLine(err.Error())
	}
	epoch := b.Keys.Inst().Epoch
	var id int64
	if e := b.DB.Pool.QueryRow(ctx, `INSERT INTO backups (path, sha256, size_bytes, result, epoch) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		res.Path, res.SHA256, res.Size, result, epoch).Scan(&id); e != nil && err == nil {
		err = e
	}
	if err != nil {
		_ = b.DB.AddEvent(ctx, nil, resources.LevelCritical, resources.EvCPBackupFailed, "", "", "backup failed: "+result, nil)
		if b.Log != nil {
			b.Log.Error("backup failed", "err", err)
		}
		return res, err
	}
	_ = b.DB.AddEvent(ctx, nil, resources.LevelInfo, resources.EvCPBackupDone, "", "", "backup written",
		map[string]any{"path": res.Path, "sha256": res.SHA256, "sizeBytes": res.Size})
	b.prune()
	// An upload failure does not fail the backup; it is reported on its
	// own (08 §2.16).
	if rr, err := b.uploadLocked(ctx, id, res.Path, res.Size); err != nil {
		if b.Log != nil {
			b.Log.Warn("backup upload", "err", err)
		}
	} else {
		res.Remote = rr
	}
	return res, nil
}

func (b *Backups) write(ctx context.Context) (Result, error) {
	if b.Keys.Backup == nil {
		return Result{}, errors.New("no backup recipient (backup.pub)")
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return Result{}, err
	}
	at := b.now().UTC()
	var db bytes.Buffer
	if err := b.Dump(ctx, &db); err != nil {
		return Result{}, err
	}
	// Any restore of this dump starts read-only (09 §8). pg_dump empties
	// search_path, so the table is qualified.
	fmt.Fprintf(&db, "\n-- claudam-control: a restored database stays read-only until a takeover.\nUPDATE public.instance SET read_only_reason = %s;\n"+
		"-- Its service ports stay closed until the operator has looked at them.\n%s\n",
		quote(RestoredReason), pg.HoldServicePorts+"\n"+pg.HoldCommerce)
	sum := sha256.Sum256(db.Bytes())
	man := Manifest{Version: version.Version, ControllerID: b.Keys.Inst().ControllerID, Epoch: b.Keys.Inst().Epoch,
		At: at.Format(time.RFC3339), DBSHA256: hex.EncodeToString(sum[:])}

	name := fmt.Sprintf("%s%s-e%s%s", filePrefix, at.Format("20060102T150405Z"), keys.EpochLabel(man.Epoch), fileSuffix)
	final := filepath.Join(b.Dir, name)
	tmp, err := os.CreateTemp(b.Dir, ".tmp-"+filePrefix)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	enc, err := age.Encrypt(io.MultiWriter(tmp, h), b.Keys.Backup)
	if err != nil {
		_ = tmp.Close()
		return Result{}, err
	}
	tw := tar.NewWriter(enc)
	mb, _ := json.MarshalIndent(man, "", "  ")
	if err := addFile(tw, "manifest.json", mb, 0o600, at); err != nil {
		return Result{}, err
	}
	if err := addFile(tw, "db.sql", db.Bytes(), 0o600, at); err != nil {
		return Result{}, err
	}
	if err := addDir(tw, b.Keys.Path, "keys", at); err != nil {
		return Result{}, err
	}
	if err := errors.Join(tw.Close(), enc.Close()); err != nil {
		_ = tmp.Close()
		return Result{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return Result{}, err
	}
	st, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return Result{}, err
	}
	if err := tmp.Close(); err != nil {
		return Result{}, err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return Result{}, err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return Result{}, err
	}
	return Result{Path: final, SHA256: hex.EncodeToString(h.Sum(nil)), Size: st.Size()}, nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func addFile(tw *tar.Writer, name string, data []byte, mode int64, at time.Time) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: at, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// addDir adds every regular file under root as prefix/<relative path>.
func addDir(tw *tar.Writer, root, prefix string, at time.Time) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(filepath.Join(prefix, rel))
		if d.IsDir() {
			if rel == "." {
				return tw.WriteHeader(&tar.Header{Name: prefix + "/", Mode: 0o700, ModTime: at, Typeflag: tar.TypeDir})
			}
			return tw.WriteHeader(&tar.Header{Name: name + "/", Mode: 0o700, ModTime: at, Typeflag: tar.TypeDir})
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return addFile(tw, name, data, int64(info.Mode().Perm()), at)
	})
}

// backupTime is the part of a backup file name after its prefix; it
// sorts by time.
func backupTime(name string) string {
	if t, ok := strings.CutPrefix(name, filePrefix); ok {
		return t
	}
	return strings.TrimPrefix(name, legacyFilePrefix)
}

// prune keeps the newest Keep backup files (names sort by time).
func (b *Backups) prune() {
	keep := b.Keep
	if keep < 1 {
		keep = DefaultKeep
	}
	ents, err := os.ReadDir(b.Dir)
	if err != nil {
		return
	}
	var files []string
	for _, e := range ents {
		if n := e.Name(); e.Type().IsRegular() && (strings.HasPrefix(n, filePrefix) || strings.HasPrefix(n, legacyFilePrefix)) && strings.HasSuffix(n, fileSuffix) {
			files = append(files, n)
		}
	}
	// Oldest first by the time in the name, whichever prefix it carries.
	sort.Slice(files, func(i, j int) bool { return backupTime(files[i]) < backupTime(files[j]) })
	for len(files) > keep {
		if err := os.Remove(filepath.Join(b.Dir, files[0])); err != nil && b.Log != nil {
			b.Log.Warn("removing an old backup", "file", files[0], "err", err)
		}
		files = files[1:]
	}
}
