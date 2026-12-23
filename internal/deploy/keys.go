package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"claudam/internal/control/keys"
)

// keyFile is one file of a key directory.
type keyFile struct {
	name string // slash-separated, relative
	mode fs.FileMode
	data []byte
}

// readKeyDir reads a complete key directory (03 §5).
func readKeyDir(dir string) ([]keyFile, error) {
	var files []keyFile
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, keyFile{name: filepath.ToSlash(rel), mode: info.Mode().Perm(), data: data})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("key directory: %w", err)
	}
	var missing []string
	for _, f := range keys.All {
		if !slices.ContainsFunc(files, func(k keyFile) bool { return k.name == f }) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("key directory %s lacks %s", dir, strings.Join(missing, ", "))
	}
	slices.SortFunc(files, func(a, b keyFile) int { return strings.Compare(a.name, b.name) })
	return files, nil
}

func tokenOf(files []keyFile) (string, error) {
	for _, f := range files {
		if f.name == keys.AdminToken {
			if t := strings.TrimSpace(string(f.data)); len(t) >= 32 {
				return t, nil
			}
		}
	}
	return "", errors.New("the key directory has no admin token")
}

// listing is what scriptKeysState and scriptKeysPut print for a directory:
// "mode <octal> <name>" lines, then "<sha256>  <name>" lines, each group
// sorted as whole lines in byte order (sort with LC_ALL=C there). No
// content.
func listing(files []keyFile) string {
	var modes, sums []string
	for _, f := range files {
		sum := sha256.Sum256(f.data)
		modes = append(modes, fmt.Sprintf("mode %o %s", f.mode, f.name))
		sums = append(sums, hex.EncodeToString(sum[:])+"  "+f.name)
	}
	slices.Sort(modes)
	slices.Sort(sums)
	return strings.Join(append(modes, sums...), "\n")
}

// stableKeys are the files of a key directory that claudam-control never
// changes: together they identify the directory. The others change on the
// host once it runs: instance.json at a takeover (the epoch), admin.token
// with rotate-admin-token (09 §11), client.* and client-prev.* when the
// client certificate is renewed (03 §3.6).
var stableKeys = map[string]bool{keys.MasterKey: true, keys.AgentCAKey: true, keys.AgentCACert: true,
	keys.ControlCAKey: true, keys.ControlCACert: true, keys.SSHKey: true, keys.ReleaseSignKey: true, keys.BackupPub: true}

// splitListing splits listing lines into those of stable files and the
// names of the others.
func splitListing(l string) (stable []string, others map[string]string) {
	others = map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(l), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		name := f[len(f)-1]
		if stableKeys[name] {
			stable = append(stable, line)
		} else {
			others[line] = name
		}
	}
	return stable, others
}

// changedKeys compares the listing on the host with the one to put: the
// same directory when the stable files are the same, and then the names
// of the files claudam-control has changed since.
func changedKeys(host, want string) (same bool, changed []string) {
	hs, ho := splitListing(host)
	ws, wo := splitListing(want)
	if len(ws) == 0 || !slices.Equal(hs, ws) {
		return false, nil
	}
	seen := map[string]bool{}
	add := func(a, b map[string]string) {
		for line, name := range a {
			if _, ok := b[line]; !ok && !seen[name] {
				seen[name] = true
				changed = append(changed, name)
			}
		}
	}
	add(ho, wo)
	add(wo, ho)
	slices.Sort(changed)
	return true, changed
}

// tarKeys is the key directory as a tar stream: directories 0700, files
// with their own modes, owner left to the host.
func tarKeys(files []keyFile) ([]byte, error) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	dirs := map[string]bool{}
	for _, f := range files {
		for d := path.Dir(f.name); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	ds := make([]string, 0, len(dirs))
	for d := range dirs {
		ds = append(ds, d)
	}
	slices.Sort(ds)
	for _, d := range ds {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + d + "/", Mode: 0o700, Typeflag: tar.TypeDir}); err != nil {
			return nil, err
		}
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + f.name, Mode: int64(f.mode), Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// placeKeys puts the key directory on the host (09 §13.6 step 4.4) unless
// it is there. Another key directory already on the host is never
// overwritten (09 §8). It returns the files claudam-control has changed on
// the host since an earlier run put them there (see stableKeys); they are
// kept.
func (d *Deployer) placeKeys(ctx context.Context, n, total int, files []keyFile) ([]string, error) {
	d.section(fmt.Sprintf("[%d/%d] key directory /var/lib/claudam/keys", n, total))
	// The certificates of the work VM services are claudam-web's; only
	// services-on takes them to the host (09 §15.3).
	files = slices.DeleteFunc(slices.Clone(files), func(f keyFile) bool { return strings.HasPrefix(f.name, servicesDir+"/") })
	want := listing(files)
	state, err := d.run(ctx, script{body: scriptKeysState}, runOpts{capture: true})
	if err != nil {
		return nil, fmt.Errorf("reading the key directory on the host: %w", err)
	}
	state = strings.TrimSpace(state)
	if state != "absent" {
		owner, rest, _ := strings.Cut(state, "\n")
		same, changed := changedKeys(rest, want)
		if !same {
			return nil, errors.New("the host already has another key directory in /var/lib/claudam/keys: not overwriting it (09 §8)")
		}
		if owner != "owner claudam-control:claudam-control 700 0" {
			return nil, fmt.Errorf("the key directory on the host has the right files but the wrong owner or mode (%s)", owner)
		}
		if len(changed) == 0 {
			d.printf("  = the same key directory is in place (%d files)\n", len(files))
		} else {
			d.printf("  = this key directory is in place; claudam-control has changed %s since: kept\n", strings.Join(changed, ", "))
		}
		return changed, nil
	}
	tarball, err := tarKeys(files)
	if err != nil {
		return nil, err
	}
	got, err := d.run(ctx, script{body: scriptKeysPut}, runOpts{stdin: bytes.NewReader(tarball), capture: true,
		stdinNote: fmt.Sprintf("the key directory as a tar stream, %d files", len(files))})
	if err != nil {
		return nil, fmt.Errorf("sending the key directory: %w", err)
	}
	if strings.TrimSpace(got) != want {
		return nil, errors.New("the key directory did not arrive intact (the files' sha256 differ): not put in place")
	}
	if _, err := d.run(ctx, script{body: scriptKeysCommit}, runOpts{}); err != nil {
		return nil, fmt.Errorf("putting the key directory in place: %w", err)
	}
	return nil, nil
}

// tokenFor is the admin token after placeKeys: the directory's, or the
// local copy's when the host's was rotated since.
func (d *Deployer) tokenFor(files []keyFile, changed []string) (string, error) {
	if slices.Contains(changed, keys.AdminToken) {
		return d.localToken()
	}
	return tokenOf(files)
}
