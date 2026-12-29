package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"claudam/internal/agent/server"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// secretBody is the PUT /v1/secrets body (03 §2.4).
type secretBody struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// secretPlain is what gets encrypted: type and canonical data.
func secretPlain(name string, body []byte) (typ string, plain []byte, err error) {
	var b secretBody
	if err := resources.DecodeStrict(body, &b); err != nil {
		return "", nil, err
	}
	_, id, _ := strings.Cut(name, "-")
	if !core.ValidTenantID(id) {
		return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "secret name must be proxy-, workpw-, meridian-, platkey- or aphost-<id>").WithDetail("field", "name")
	}
	switch {
	case strings.HasPrefix(name, "proxy-"):
		if b.Type != resources.SecretProxyCredentials {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "secret %s must have type %s", name, resources.SecretProxyCredentials).WithDetail("field", "type")
		}
		var d resources.ProxyCredentialsData
		if err := resources.DecodeStrict(b.Data, &d); err != nil {
			return "", nil, err
		}
		if d.Username == "" || d.Password == "" || len(d.Username) > 255 || len(d.Password) > 255 {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "username and password must be 1 to 255 bytes").WithDetail("field", "data")
		}
	case strings.HasPrefix(name, "meridian-"):
		var d resources.MeridianKeyData
		if b.Type != resources.SecretMeridianKey || resources.DecodeStrict(b.Data, &d) != nil || !d.ValidDelivery() {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "invalid MeridianKey secret").WithDetail("field", "data")
		}
	case strings.HasPrefix(name, "workpw-"):
		if b.Type != resources.SecretPasswordHash {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "secret %s must have type %s", name, resources.SecretPasswordHash).WithDetail("field", "type")
		}
		var d resources.PasswordHashData
		if err := resources.DecodeStrict(b.Data, &d); err != nil {
			return "", nil, err
		}
		if !strings.HasPrefix(d.Hash, "$6$") || strings.Count(d.Hash, "$") < 3 {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "hash must be a SHA-512 crypt hash ($6$…)").WithDetail("field", "data.hash")
		}
	case strings.HasPrefix(name, "platkey-"), strings.HasPrefix(name, "aphost-"):
		if b.Type != resources.SecretSSHPrivateKey {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "secret %s must have type %s", name, resources.SecretSSHPrivateKey).WithDetail("field", "type")
		}
		var d resources.SSHPrivateKeyData
		if err := resources.DecodeStrict(b.Data, &d); err != nil {
			return "", nil, err
		}
		// The check's error never describes the key (02 §6.1).
		if err := resources.CheckSSHPrivateKey(d.PrivateKey); err != nil {
			return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "privateKey %v", err).WithDetail("field", "data.privateKey")
		}
	default:
		return "", nil, resources.Errf(resources.CodeSchemaInvalidValue, "unknown secret name %q", name).WithDetail("field", "name")
	}
	data, err := resources.Canonicalize(json.RawMessage(b.Data))
	if err != nil {
		return "", nil, err
	}
	plain, err = resources.Canonicalize(map[string]any{"type": b.Type, "data": json.RawMessage(data)})
	return b.Type, plain, err
}

// PutSecret implements PUT /v1/secrets/{name}/{version}. Secret content
// never reaches logs, events or errors.
func (a *Agent) PutSecret(ctx context.Context, name string, version int64, body []byte) (bool, error) {
	typ, plain, err := secretPlain(name, body)
	if err != nil {
		return false, err
	}
	a.acceptMu.Lock()
	defer a.acceptMu.Unlock()
	stored := false
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		old, err := tx.GetSecret(name, version)
		if err == nil {
			prev, err := a.Vault.Open(name, version, old.Ciphertext, old.Nonce, old.KeyID)
			if err != nil {
				return err
			}
			if bytes.Equal(prev, plain) {
				return nil
			}
			return resources.Errf(resources.CodeSecretVersionConflict, "secret %s/%d already holds different content", name, version)
		}
		if !errors.Is(err, sqlite.ErrNotFound) {
			return err
		}
		ct, nonce, keyID, err := a.Vault.Seal(name, version, plain)
		if err != nil {
			return err
		}
		if err := tx.PutSecret(sqlite.SecretRow{Name: name, Version: version, Type: typ, Ciphertext: ct, Nonce: nonce, KeyID: keyID, StoredAt: tx.Now()}); err != nil {
			return err
		}
		faults.Point("secret:pre-commit")
		stored = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if stored {
		// Tenants and access points waiting for this secret can continue.
		for _, n := range a.secretUsers(ctx, name, version) {
			if ap, ok := strings.CutPrefix(n, accessPointUser); ok {
				a.Enqueue(resources.KindAccessPoint, ap)
			} else {
				a.Enqueue(resources.KindTenant, n)
			}
		}
	}
	return stored, nil
}

// SecretData decrypts a secret for a controller. Callers must not log it.
func (a *Agent) SecretData(ctx context.Context, ref resources.SecretRef, out any) error {
	var row sqlite.SecretRow
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		row, e = tx.GetSecret(ref.Name, ref.Version)
		return e
	})
	if err != nil {
		return err
	}
	plain, err := a.Vault.Open(ref.Name, ref.Version, row.Ciphertext, row.Nonce, row.KeyID)
	if err != nil {
		return err
	}
	var b secretBody
	if err := json.Unmarshal(plain, &b); err != nil {
		return errors.New("secret is unreadable")
	}
	if err := json.Unmarshal(b.Data, out); err != nil {
		return errors.New("secret is unreadable")
	}
	return nil
}

// HasSecret reports whether a secret is stored locally.
func (a *Agent) HasSecret(ctx context.Context, ref resources.SecretRef) bool {
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		_, e := tx.GetSecret(ref.Name, ref.Version)
		return e
	})
	return err == nil
}

// accessPointUser marks an access point among the users of a secret.
const accessPointUser = resources.KindAccessPoint + "/"

// referencedSecrets returns the secret refs used by the specs not yet
// purged (02 §6.1): a tenant's by its id, an access point's accounts' by
// "AccessPoint/<name>".
func referencedSecrets(tx *sqlite.Tx) (map[string]map[int64][]string, error) {
	out := map[string]map[int64][]string{}
	l, err := tx.ListResources(resources.KindTenant)
	if err != nil {
		return nil, err
	}
	add := func(ref resources.SecretRef, user string) {
		if ref.Name == "" {
			return
		}
		if out[ref.Name] == nil {
			out[ref.Name] = map[int64][]string{}
		}
		if us := out[ref.Name][ref.Version]; len(us) > 0 && us[len(us)-1] == user {
			return
		}
		out[ref.Name][ref.Version] = append(out[ref.Name][ref.Version], user)
	}
	for _, r := range l {
		var s resources.TenantSpec
		if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
			return nil, err
		}
		add(s.Gateway.Proxy.Credentials, r.Name)
		add(s.Work.RootPasswordHash, r.Name)
		if m := s.Work.Meridian; m != nil {
			add(m.Key, r.Name)
		}
	}
	aps, err := tx.ListResources(resources.KindAccessPoint)
	if err != nil {
		return nil, err
	}
	for _, r := range aps {
		var s resources.AccessPointSpec
		if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
			return nil, err
		}
		for _, acc := range s.Accounts {
			add(acc.PlatformKey, accessPointUser+r.Name)
			add(acc.HostKey, accessPointUser+r.Name)
		}
	}
	return out, nil
}

func (a *Agent) secretUsers(ctx context.Context, name string, version int64) []string {
	var users []string
	_ = a.DB.View(ctx, func(tx *sqlite.Tx) error {
		refs, err := referencedSecrets(tx)
		users = refs[name][version]
		return err
	})
	return users
}

func secretInfos(tx *sqlite.Tx) ([]resources.SecretInfo, error) {
	refs, err := referencedSecrets(tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.ListSecrets()
	if err != nil {
		return nil, err
	}
	out := make([]resources.SecretInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, resources.SecretInfo{Name: r.Name, Version: r.Version, Type: r.Type, Referenced: len(refs[r.Name][r.Version]) > 0})
	}
	return out, nil
}

// ListSecrets implements GET /v1/secrets.
func (a *Agent) ListSecrets(ctx context.Context) (any, error) {
	var out []resources.SecretInfo
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		out, e = secretInfos(tx)
		return e
	})
	return out, err
}

// DeleteSecret implements DELETE /v1/secrets/{name}/{version}.
func (a *Agent) DeleteSecret(ctx context.Context, name string, version int64) error {
	a.acceptMu.Lock()
	defer a.acceptMu.Unlock()
	return a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if _, err := tx.GetSecret(name, version); err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return server.NotFound("secret %s/%d", name, version)
			}
			return err
		}
		refs, err := referencedSecrets(tx)
		if err != nil {
			return err
		}
		if users := refs[name][version]; len(users) > 0 {
			tenants, aps := []string{}, []string{}
			for _, u := range users {
				if ap, ok := strings.CutPrefix(u, accessPointUser); ok {
					aps = append(aps, ap)
				} else {
					tenants = append(tenants, u)
				}
			}
			e := resources.Errf(resources.CodeSecretInUse, "secret %s/%d is referenced", name, version).WithDetail("tenants", tenants)
			if len(aps) > 0 {
				e = e.WithDetail("accessPoints", aps)
			}
			return e
		}
		return tx.DeleteSecret(name, version)
	})
}
