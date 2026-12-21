package deploy

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"claudam/internal/control/credential"
)

// Prompter asks the owner at the terminal.
type Prompter interface {
	// Secret reads a line without echo.
	Secret(prompt string) (string, error)
	// Line reads a line.
	Line(prompt string) (string, error)
}

// TerminalPrompter asks on the terminal; without one (tests, a pipe) it
// reads lines from In.
type TerminalPrompter struct {
	In  *os.File
	Out io.Writer
	r   *bufio.Reader
}

func (p *TerminalPrompter) line() (string, error) {
	if p.r == nil {
		p.r = bufio.NewReader(p.In)
	}
	s, err := p.r.ReadString('\n')
	if err != nil && (s == "" || !errors.Is(err, io.EOF)) {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}

// Secret implements Prompter.
func (p *TerminalPrompter) Secret(prompt string) (string, error) {
	fmt.Fprint(p.Out, prompt)
	if term.IsTerminal(int(p.In.Fd())) {
		b, err := term.ReadPassword(int(p.In.Fd()))
		fmt.Fprintln(p.Out)
		return string(b), err
	}
	return p.line()
}

// Line implements Prompter.
func (p *TerminalPrompter) Line(prompt string) (string, error) {
	fmt.Fprint(p.Out, prompt)
	return p.line()
}

// Credential sets or replaces the web admin's password and authenticator
// (09 §13.2, 03 §4.9) through the SSH forward with the admin token: the
// password is asked twice without echo; the otpauth:// link goes only to
// save (0600), never to the screen; the code from the authenticator
// confirms it, which ends every session.
func (d *Deployer) Credential(ctx context.Context, save string) error {
	if save == "" {
		return errors.New("--save <file>: where the authenticator link goes (0600; it is a secret)")
	}
	if st, err := os.Stat(filepath.Dir(save)); err != nil || !st.IsDir() {
		return fmt.Errorf("--save: no directory %s", filepath.Dir(save))
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	api := d.api(token)
	d.section("web admin password and authenticator (through the SSH forward, admin token)")
	pw, err := d.Prompt.Secret("new password (at least 12 characters, not shown): ")
	if err != nil {
		return err
	}
	again, err := d.Prompt.Secret("the same again: ")
	if err != nil {
		return err
	}
	if pw != again {
		return errors.New("the two passwords differ: nothing changed")
	}
	if err := credential.CheckPassword(pw); err != nil {
		return fmt.Errorf("%w: nothing changed", err)
	}
	var put struct {
		OtpauthURI string `json:"otpauthUri"`
	}
	if err := api.do(ctx, "PUT", "/api/v1/system/admin-credential", map[string]string{"password": pw}, &put); err != nil {
		return fmt.Errorf("PUT /api/v1/system/admin-credential: %w", err)
	}
	if !strings.HasPrefix(put.OtpauthURI, "otpauth://") {
		return errors.New("claudam-control did not return an otpauth:// link")
	}
	if err := writePrivate(save, []byte(put.OtpauthURI+"\n")); err != nil {
		return fmt.Errorf("--save: %w", err)
	}
	put.OtpauthURI = ""
	d.printf("  + the authenticator link is in %s (0600): import it into your authenticator app (QR code or the secret in the link)\n", save)
	d.printf("    until you confirm, the old password and authenticator keep working\n")
	for attempt := 1; ; attempt++ {
		code, err := d.Prompt.Line("code shown by the authenticator: ")
		if err != nil {
			return err
		}
		err = api.do(ctx, "POST", "/api/v1/system/admin-credential/confirm", map[string]string{"code": strings.TrimSpace(code)}, nil)
		if err == nil {
			break
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == 400 && ae.Field == "code" && attempt < 3 {
			d.printf("  that code is not right (the clock, or the wrong entry?); try again\n")
			continue
		}
		return fmt.Errorf("confirm: %w; the new password is not in force (run credential again)", err)
	}
	d.printf("  + confirmed: the new password and authenticator are in force; every session ended, log in again\n")
	d.printf("  delete %s once the authenticator has it, or keep it as safe as the recovery key\n", save)
	return nil
}

// SetOTP turns the login's one-time code on or off (09 §13.2, 03 §4.9)
// through the SSH forward with the admin token. A change ends every
// session; the authenticator stays.
func (d *Deployer) SetOTP(ctx context.Context, on bool) error {
	token, err := d.localToken()
	if err != nil {
		return err
	}
	d.section("web admin login: one-time code (through the SSH forward, admin token)")
	var out struct {
		OTPRequired     bool `json:"otpRequired"`
		RevokedSessions int  `json:"revokedSessions"`
	}
	if err := d.api(token).do(ctx, "PUT", "/api/v1/system/admin-credential/otp", map[string]any{"required": on, "confirm": "otp"}, &out); err != nil {
		return fmt.Errorf("PUT /api/v1/system/admin-credential/otp: %w", err)
	}
	if out.OTPRequired != on {
		return errors.New("claudam-control answered a different setting")
	}
	if on {
		d.printf("  + in force: the login wants the password and a one-time code\n")
	} else {
		d.printf("  + in force: the login takes the password alone, and nothing asks for a code again (09 §13.2)\n")
	}
	d.printf("    %d sessions ended by this change (none when it was already so)\n", out.RevokedSessions)
	return nil
}

// writePrivate writes a file only the owner can read, through a temporary
// file in the same directory.
func writePrivate(name string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".claudam-deploy-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// newAdminToken is 32 random bytes in base64url, as claudam-control makes
// it on the first start (09 §11).
func newAdminToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// RotateAdminToken replaces the admin token (09 §11): made here, written
// to the local copy first as admin.token.new (a rerun after a failure
// finishes with the same token), then to the host on standard input;
// claudam-control restarts; once the new token works through the forward,
// it becomes the local admin.token.
func (d *Deployer) RotateAdminToken(ctx context.Context) error {
	local := filepath.Join(d.Cfg.Keys, "admin.token")
	pending := local + ".new"
	token := ""
	if b, err := os.ReadFile(pending); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		token = strings.TrimSpace(string(b))
		d.printf("an earlier rotation did not finish: finishing it with the token in %s\n", pending)
	} else {
		token = newAdminToken()
		if err := writePrivate(pending, []byte(token)); err != nil {
			return fmt.Errorf("local copy: %w", err)
		}
		if err := os.Chmod(pending, 0o400); err != nil {
			return err
		}
	}
	since := time.Now()
	if _, err := d.step(ctx, 1, 2, "admin.token on the host, restart claudam-control", script{body: scriptToken},
		runOpts{stdin: strings.NewReader(token), stdinNote: "the new admin token"}); err != nil {
		return err
	}
	d.section("[2/2] the new token works through the SSH forward")
	if _, err := d.waitVersion(ctx, d.api(token), d.currentVersion(), since); err != nil {
		return err
	}
	_ = os.Chmod(local, 0o600)
	if err := os.Rename(pending, local); err != nil {
		return fmt.Errorf("local copy: %w (the new token is in %s)", err, pending)
	}
	d.printf("  + %s holds the new token (not shown); the old one gets 401; read-only sessions made with it ended (09 §11)\n", local)
	return nil
}
