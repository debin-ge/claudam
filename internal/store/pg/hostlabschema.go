//go:build hostlabschema

package pg

// test/hostlab builds one release package with this tag: a claudam-control
// that knows one migration more than the others, so that a rollback from
// it meets a database "newer than this program" (09 §13.7, 06 M12
// 「升级与退回」). No release built by `make release-package` without
// GOTAGS, and so no binary on a real host, contains it.
func init() {
	migrations = append(migrations, `CREATE TABLE hostlab_schema_marker (id int PRIMARY KEY)`)
}
