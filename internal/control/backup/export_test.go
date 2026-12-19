package backup

import (
	"context"

	"claudam/internal/agent/vault"
	"claudam/internal/store/pg"
)

// LoadRemoteSecret opens the stored secret access key, for tests only.
func LoadRemoteSecret(ctx context.Context, db *pg.DB, v *vault.Vault) (string, error) {
	cfg, err := loadRemote(ctx, db, v)
	if err != nil || cfg == nil {
		return "", err
	}
	return cfg.secret, nil
}

// UploadResult is uploadResult, for tests only.
var UploadResult = uploadResult
