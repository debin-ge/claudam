package deploy

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var backupNameRE = regexp.MustCompile(`^(claudam|cc)-backup-[0-9A-Za-z.-]+\.tar\.age$`)

// FetchBackup copies the backups on the host that dir does not have yet
// (09 §8: until uploads are set up they are only on the host). They are
// encrypted to the recovery key; each copy is checked against the host's
// sha256 before it gets its name.
func (d *Deployer) FetchBackup(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	d.section("backups in /var/lib/claudam/backups")
	list, err := d.run(ctx, script{body: scriptBackups}, runOpts{capture: true})
	if err != nil {
		return err
	}
	var copied, kept int
	sc := bufio.NewScanner(strings.NewReader(list))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 || !backupNameRE.MatchString(f[2]) {
			continue
		}
		size, _ := strconv.ParseInt(f[0], 10, 64)
		sum, name := f[1], f[2]
		dst := filepath.Join(dir, name)
		if got, err := fileSHA256(dst); err == nil && got == sum {
			kept++
			continue
		}
		if err := d.fetchOne(ctx, name, size, sum, dst); err != nil {
			return err
		}
		copied++
	}
	d.printf("\n%d copied to %s, %d were there already\n", copied, dir, kept)
	return nil
}

func (d *Deployer) fetchOne(ctx context.Context, name string, size int64, sum, dst string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".fetch-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	d.section("copy " + name)
	d.show(script{vars: [][2]string{{"name", name}}, body: scriptCat})
	s := script{vars: [][2]string{{"name", name}}, body: scriptCat}
	if err := d.Remote.Run(ctx, s.text(), nil, io.MultiWriter(tmp, h), &prefixWriter{w: d.Out, prefix: "  ! "}); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("copying %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("%s arrived damaged (sha256 %s, the host has %s)", name, got, sum)
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	d.printf("  + %s (%d bytes, sha256 checked)\n", dst, size)
	return nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
