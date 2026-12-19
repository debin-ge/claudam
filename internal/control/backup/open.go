package backup

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"filippo.io/age"

	"claudam/internal/control/keys"
)

// Opened is a decrypted backup (09 §8): what claudam-deploy restore sends
// to the host (09 §13.6).
type Opened struct {
	Manifest Manifest
	// DB is db.sql: the plain SQL dump, ending with the read-only mark.
	DB []byte
	// Keys are the key directory's files, by their path inside keys/.
	Keys []KeyFile
}

// KeyFile is one file of the key directory.
type KeyFile struct {
	Name string // slash-separated, relative to keys/
	Mode fs.FileMode
	Data []byte
}

// Limits on what a backup may hold; a database dump of this control plane
// is a few MiB.
const (
	maxDBBytes  = 1 << 30
	maxKeyBytes = 1 << 20
)

// ParseRecoveryKey reads the recovery key: an age identity file as
// age-keygen writes it. Errors never quote the file's content.
func ParseRecoveryKey(r io.Reader) ([]age.Identity, error) {
	ids, err := age.ParseIdentities(r)
	if err != nil {
		return nil, errors.New("the recovery key file is not an age identity file")
	}
	return ids, nil
}

// Open decrypts a backup with the recovery key and reads it whole. The
// dump must match the manifest's checksum and the key directory must be
// complete; names are checked so nothing can land outside keys/.
func Open(r io.Reader, ids ...age.Identity) (*Opened, error) {
	dr, err := age.Decrypt(r, ids...)
	if err != nil {
		var nm *age.NoIdentityMatchError
		if errors.As(err, &nm) {
			return nil, errors.New("this recovery key does not open this backup")
		}
		return nil, fmt.Errorf("decrypting the backup: %w", err)
	}
	o := &Opened{}
	var manifest []byte
	var haveDB bool
	seen := map[string]bool{}
	tr := tar.NewReader(dr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading the backup: %w", err)
		}
		name := h.Name
		switch {
		case name == "manifest.json" && h.Typeflag == tar.TypeReg:
			if manifest, err = readLimited(tr, maxKeyBytes); err != nil {
				return nil, fmt.Errorf("manifest.json: %w", err)
			}
		case name == "db.sql" && h.Typeflag == tar.TypeReg:
			if o.DB, err = readLimited(tr, maxDBBytes); err != nil {
				return nil, fmt.Errorf("db.sql: %w", err)
			}
			haveDB = true
		case name == "keys/" || strings.HasPrefix(name, "keys/"):
			rel := strings.TrimSuffix(strings.TrimPrefix(name, "keys/"), "/")
			if h.Typeflag == tar.TypeDir {
				if rel != "" && !validKeyName(rel) {
					return nil, fmt.Errorf("backup holds an unexpected directory %q", name)
				}
				continue
			}
			if h.Typeflag != tar.TypeReg || !validKeyName(rel) || seen[rel] {
				return nil, fmt.Errorf("backup holds an unexpected entry %q", name)
			}
			data, err := readLimited(tr, maxKeyBytes)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			seen[rel] = true
			o.Keys = append(o.Keys, KeyFile{Name: rel, Mode: fs.FileMode(h.Mode).Perm(), Data: data})
		default:
			return nil, fmt.Errorf("backup holds an unexpected entry %q", name)
		}
	}
	if manifest == nil || !haveDB {
		return nil, errors.New("backup lacks manifest.json or db.sql")
	}
	if err := json.Unmarshal(manifest, &o.Manifest); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	sum := sha256.Sum256(o.DB)
	if hex.EncodeToString(sum[:]) != o.Manifest.DBSHA256 {
		return nil, errors.New("db.sql does not match the checksum in manifest.json")
	}
	var missing []string
	for _, f := range keys.All {
		if !seen[f] {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the backup's key directory lacks %s", strings.Join(missing, ", "))
	}
	slices.SortFunc(o.Keys, func(a, b KeyFile) int { return strings.Compare(a.Name, b.Name) })
	return o, nil
}

// validKeyName is a clean relative path without "..".
func validKeyName(rel string) bool {
	return rel != "" && rel == path.Clean(rel) && !path.IsAbs(rel) && rel != "." &&
		!slices.Contains(strings.Split(rel, "/"), "..")
}

func readLimited(r io.Reader, n int64) ([]byte, error) {
	var b bytes.Buffer
	if _, err := io.Copy(&b, io.LimitReader(r, n+1)); err != nil {
		return nil, err
	}
	if int64(b.Len()) > n {
		return nil, fmt.Errorf("larger than %d bytes", n)
	}
	return b.Bytes(), nil
}
