package api

import (
	"errors"
	"net/http"
	"time"

	"claudam/internal/control/artifacts"
	"claudam/internal/store/pg"
	"claudam/internal/version"
)

// The agent versions the control plane carries and the releases that
// failed on a host (03 §4.9), for the upgrade picker of the third tier.

func init() { extraRoutes = append(extraRoutes, (*Server).routesArtifacts) }

func (s *Server) routesArtifacts() {
	s.handle("GET /api/v1/artifacts", s.listArtifacts)
}

type artifactRow struct {
	Version              string    `json:"version"`
	SHA256               string    `json:"sha256"`
	SizeBytes            int64     `json:"sizeBytes"`
	SchemaRevision       *int      `json:"schemaRevision"`
	MinControllerVersion *string   `json:"minControllerVersion"`
	AddedAt              time.Time `json:"addedAt"`
}

type failedRelease struct {
	Host    string    `json:"host"`
	Version string    `json:"version"`
	SHA256  string    `json:"sha256"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
}

// listArtifacts answers {installVersion, items, failed}: no signature, no
// path. ?host= narrows failed to one host.
func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.URL.Query().Get("host")
	items := []artifactRow{}
	rows, err := s.DB.Pool.Query(ctx, `SELECT version, sha256, size_bytes, schema_revision, min_controller_version, added_at
		FROM artifacts ORDER BY added_at DESC, version DESC`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var a artifactRow
		var rev int
		var minCtl string
		if err := rows.Scan(&a.Version, &a.SHA256, &a.SizeBytes, &rev, &minCtl, &a.AddedAt); err != nil {
			rows.Close()
			return err
		}
		if rev != 0 {
			a.SchemaRevision = &rev
		}
		if minCtl != "" {
			a.MinControllerVersion = &minCtl
		}
		a.AddedAt = a.AddedAt.UTC()
		items = append(items, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	failed := []failedRelease{}
	q := `SELECT host, version, sha256, reason, at FROM failed_releases`
	args := []any{}
	if host != "" {
		q += ` WHERE host = $1`
		args = append(args, host)
	}
	rows, err = s.DB.Pool.Query(ctx, q+` ORDER BY at DESC, host, version`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var f failedRelease
		if err := rows.Scan(&f.Host, &f.Version, &f.SHA256, &f.Reason, &f.At); err != nil {
			rows.Close()
			return err
		}
		f.At = f.At.UTC()
		failed = append(failed, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// The version an enrollment or a bundled reinstall installs (enroll).
	var install *string
	if a, err := artifacts.ForInstall(ctx, s.DB, version.Version); err == nil {
		install = &a.Version
	} else if !errors.Is(err, pg.ErrNotFound) {
		return err
	}
	return OK(w, map[string]any{"installVersion": install, "items": items, "failed": failed})
}
