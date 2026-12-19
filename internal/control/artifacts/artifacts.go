// Package artifacts registers the agent binaries shipped in the claudam-control
// image (03 §5): each new version is hashed, signed with the key
// directory's release-signing key and stored in the artifacts table. Known
// versions are not re-signed; a known version with a different digest is
// refused and logged.
package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/keys"
	"claudam/internal/store/pg"
)

// Layout: <dir>/<version>/claudam-agent (linux/amd64).
const binaryName = "claudam-agent"

var versionRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`) // same rule as the agent

// Artifact is an artifacts row.
type Artifact struct {
	Version   string
	SHA256    string
	Size      int64
	Signature string
	Path      string
}

// Result reports what a scan did.
type Result struct {
	Registered []string
	Known      []string
	Refused    []string
}

// Register scans dir.
func Register(ctx context.Context, db *pg.DB, k *keys.Dir, dir string, log *slog.Logger) (Result, error) {
	var res Result
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	for _, e := range ents {
		if !e.IsDir() || !versionRE.MatchString(e.Name()) {
			continue
		}
		p := filepath.Join(dir, e.Name(), binaryName)
		sum, size, err := hashFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, err
		}
		cur, err := Get(ctx, db, e.Name())
		switch {
		case err == nil && cur.SHA256 == sum:
			res.Known = append(res.Known, e.Name())
			continue
		case err == nil:
			log.Error("agent artifact refused: version already registered with another digest",
				"version", e.Name(), "registered", cur.SHA256, "found", sum)
			res.Refused = append(res.Refused, e.Name())
			continue
		case !errors.Is(err, pg.ErrNotFound):
			return res, err
		}
		sig := k.SignRelease(sum)
		if _, err := db.Pool.Exec(ctx, `INSERT INTO artifacts (version, sha256, size_bytes, signature, path) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (version) DO NOTHING`, e.Name(), sum, size, sig, p); err != nil {
			return res, err
		}
		log.Info("agent artifact registered", "version", e.Name(), "sha256", sum)
		res.Registered = append(res.Registered, e.Name())
	}
	return res, nil
}

// Get reads one artifact.
func Get(ctx context.Context, db *pg.DB, version string) (Artifact, error) {
	var a Artifact
	err := db.Pool.QueryRow(ctx, `SELECT version, sha256, size_bytes, signature, path FROM artifacts WHERE version = $1`, version).
		Scan(&a.Version, &a.SHA256, &a.Size, &a.Signature, &a.Path)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, pg.ErrNotFound
	}
	return a, err
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ForInstall picks the version a new or reinstalled host gets: the one
// built with this claudam-control if registered, else the latest added.
func ForInstall(ctx context.Context, db *pg.DB, preferred string) (Artifact, error) {
	if a, err := Get(ctx, db, preferred); err == nil {
		return a, nil
	} else if !errors.Is(err, pg.ErrNotFound) {
		return a, err
	}
	var a Artifact
	err := db.Pool.QueryRow(ctx, `SELECT version, sha256, size_bytes, signature, path FROM artifacts ORDER BY added_at DESC, version DESC LIMIT 1`).
		Scan(&a.Version, &a.SHA256, &a.Size, &a.Signature, &a.Path)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, pg.ErrNotFound
	}
	return a, err
}
