package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// TFAConfigPath is where PVE keeps every user's second factors.
const TFAConfigPath = "/etc/pve/priv/tfa.cfg"

// rootUser is the account RootLoginProtected is about.
const rootUser = "root@pam"

// The parts of tfa.cfg that decide whether PVE asks for a second factor
// (07 §2.18, proxmox-tfa). Entries carry their TfaInfo flattened next to
// the secret; only enable is read, the secrets never are.
type tfaEntry struct {
	// Enable defaults to true; PVE writes it only when it is false.
	Enable *bool `json:"enable"`
}

type tfaUser struct {
	TOTP     []tfaEntry      `json:"totp"`
	U2F      []tfaEntry      `json:"u2f"`
	WebAuthn []tfaEntry      `json:"webauthn"`
	Yubico   []tfaEntry      `json:"yubico"`
	Recovery json.RawMessage `json:"recovery"`
}

type tfaConfig struct {
	Users map[string]tfaUser `json:"users"`
}

// RootSecondFactor reports whether tfa.cfg makes PVE ask root@pam for a
// second factor at login: an enabled totp, u2f, webauthn or yubico entry,
// or a set of recovery keys (04 §4.7, 07 §2.18). Errors never quote the
// file, which holds the secrets.
func RootSecondFactor(b []byte) (bool, error) {
	var c tfaConfig
	if err := json.Unmarshal(b, &c); err != nil {
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &se):
			return false, fmt.Errorf("tfa.cfg is not JSON (offset %d)", se.Offset)
		case errors.As(err, &te):
			return false, fmt.Errorf("tfa.cfg has an unexpected type at %q", te.Field)
		default:
			return false, errors.New("tfa.cfg is not JSON")
		}
	}
	u, ok := c.Users[rootUser]
	if !ok {
		return false, nil
	}
	if len(u.Recovery) > 0 && string(u.Recovery) != "null" {
		return true, nil
	}
	for _, list := range [][]tfaEntry{u.TOTP, u.U2F, u.WebAuthn, u.Yubico} {
		for _, e := range list {
			if e.Enable == nil || *e.Enable {
				return true, nil
			}
		}
	}
	return false, nil
}

// ReadRootSecondFactor reads tfa.cfg at path. A missing file means no
// second factor: PVE has no tfa.cfg until someone adds one (07 §2.5).
func ReadRootSecondFactor(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read tfa.cfg: %w", err)
	}
	return RootSecondFactor(b)
}
