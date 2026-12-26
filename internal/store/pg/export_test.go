package pg

import "context"

// OpenAt opens a database at an older schema version, as the release that
// had it would have left it. Not for parallel tests.
func OpenAt(ctx context.Context, url string, version int) (*DB, error) {
	all := migrations
	migrations = migrations[:version]
	defer func() { migrations = all }()
	return Open(ctx, url)
}
