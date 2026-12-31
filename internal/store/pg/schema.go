package pg

import "claudam/internal/resources"

// migrations are forward-only (05 §1). Incompatible changes take two
// versions: add first, drop later.
var migrations = []string{
	// 1: every table of 05 §2.
	`
CREATE TABLE instance (
  singleton        boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  controller_id    text NOT NULL,
  epoch            bigint NOT NULL,
  read_only_reason text,
  schema_version   int NOT NULL
);

CREATE TABLE hosts (
  name                     text PRIMARY KEY,
  host_number              int NOT NULL UNIQUE CHECK (host_number BETWEEN 1 AND 99),
  address                  inet NOT NULL,
  ssh_port                 int NOT NULL DEFAULT 22,
  ssh_host_key_fps         text[] NOT NULL DEFAULT '{}',
  pve_cert_fp              text NOT NULL DEFAULT '',
  phase                    text NOT NULL,
  cordoned                 boolean NOT NULL DEFAULT false,
  enroll_step              text NOT NULL DEFAULT '',
  enroll_error             text NOT NULL DEFAULT '',
  default_gateway_template text,
  default_work_template    text,
  proxy_swap_suspended     boolean NOT NULL DEFAULT false,
  proxy_fail_streak        int NOT NULL DEFAULT 0,
  created_at               timestamptz NOT NULL DEFAULT now(),
  updated_at               timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agents (
  host                  text PRIMARY KEY REFERENCES hosts (name),
  cert_spki_fp          text NOT NULL DEFAULT '',
  cert_not_after        timestamptz,
  version               text NOT NULL DEFAULT '',
  schema_revision       int NOT NULL DEFAULT 0,
  store_id              text NOT NULL DEFAULT '',
  status_seq            bigint NOT NULL DEFAULT 0,
  event_seq             bigint NOT NULL DEFAULT 0,
  last_contact_at       timestamptz,
  last_reconcile_at     timestamptz,
  last_reconcile_result text NOT NULL DEFAULT '',
  boot_id               text NOT NULL DEFAULT '',
  write_blocked_reason  text
);

CREATE TABLE resources (
  host                 text NOT NULL REFERENCES hosts (name),
  kind                 text NOT NULL,
  name                 text NOT NULL,
  generation           bigint NOT NULL CHECK (generation >= 1),
  spec                 jsonb NOT NULL,
  spec_bytes           bytea NOT NULL,
  spec_digest          text NOT NULL,
  min_schema_revision  int NOT NULL DEFAULT 1,
  delivered_generation bigint NOT NULL DEFAULT 0,
  deleted_at           timestamptz,
  updated_at           timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, kind, name)
);
CREATE INDEX resources_undelivered_idx ON resources (host) WHERE delivered_generation < generation AND deleted_at IS NULL;

CREATE TABLE resource_status (
  host                text NOT NULL,
  kind                text NOT NULL,
  name                text NOT NULL,
  observed_generation bigint NOT NULL,
  phase               text NOT NULL,
  status              jsonb NOT NULL,
  status_seq          bigint NOT NULL,
  received_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, kind, name)
);

CREATE TABLE resource_history (
  id                 bigserial PRIMARY KEY,
  host               text NOT NULL,
  kind               text NOT NULL,
  name               text NOT NULL,
  generation         bigint NOT NULL,
  spec_bytes         bytea NOT NULL,
  spec_digest        text NOT NULL,
  changed_at         timestamptz NOT NULL DEFAULT now(),
  changed_by_request bigint
);
CREATE INDEX resource_history_idx ON resource_history (host, kind, name, generation);

CREATE TABLE secrets (
  host       text NOT NULL REFERENCES hosts (name),
  name       text NOT NULL,
  version    int NOT NULL CHECK (version >= 1),
  type       text NOT NULL,
  ciphertext bytea NOT NULL,
  nonce      bytea NOT NULL,
  key_id     text NOT NULL,
  delivered  boolean NOT NULL DEFAULT false,
  purged_at  timestamptz,
  PRIMARY KEY (host, name, version)
);

CREATE TABLE actions (
  id          text PRIMARY KEY,
  host        text NOT NULL REFERENCES hosts (name),
  kind        text NOT NULL,
  target_kind text NOT NULL,
  target_name text NOT NULL,
  body        jsonb NOT NULL,
  state       text NOT NULL,
  reason      text NOT NULL DEFAULT '',
  result      jsonb,
  issued_at   timestamptz NOT NULL DEFAULT now(),
  expires_at  timestamptz NOT NULL,
  finished_at timestamptz,
  request_id  bigint
);
CREATE INDEX actions_pending_idx ON actions (host) WHERE state = 'Pending';

CREATE TABLE tenants (
  id                  text PRIMARY KEY,
  host                text NOT NULL REFERENCES hosts (name),
  slot                int NOT NULL CHECK (slot BETWEEN 1 AND 240),
  phase               text NOT NULL,
  phase_reason        text NOT NULL DEFAULT '',
  proxy_id            bigint,
  proxy_swaps         int NOT NULL DEFAULT 0,
  ever_ready          boolean NOT NULL DEFAULT false,
  delivered_at        timestamptz,
  delete_after        timestamptz,
  power_before_delete text,
  phase_before_delete text,
  work_password_ct    bytea,
  work_password_nonce bytea,
  key_id              text,
  platform_key_ct     bytea,
  platform_key_nonce  bytea,
  idempotency_key     text,
  note                text NOT NULL DEFAULT '',
  purged_at           timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tenants_slot_idx ON tenants (host, slot) WHERE purged_at IS NULL;

CREATE TABLE tenant_history (
  id         bigserial PRIMARY KEY,
  tenant_id  text NOT NULL,
  at         timestamptz NOT NULL DEFAULT now(),
  from_phase text NOT NULL,
  to_phase   text NOT NULL,
  reason     text NOT NULL DEFAULT '',
  generation bigint
);

CREATE TABLE id_registry (
  id_lower  text PRIMARY KEY,
  id        text NOT NULL,
  issued_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE slots (
  host        text NOT NULL REFERENCES hosts (name),
  slot        int NOT NULL CHECK (slot BETWEEN 1 AND 240),
  tenant_id   text,
  released_at timestamptz,
  PRIMARY KEY (host, slot)
);

CREATE TABLE template_vmids (
  host          text NOT NULL REFERENCES hosts (name),
  vmid          int NOT NULL,
  template_name text NOT NULL,
  assigned_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, vmid)
);

CREATE TABLE idempotency_keys (
  key          text PRIMARY KEY,
  request_hash text NOT NULL,
  response     jsonb NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE proxies (
  id              bigserial PRIMARY KEY,
  address         inet NOT NULL,
  port            int NOT NULL CHECK (port BETWEEN 1 AND 65535),
  username        text NOT NULL,
  password_ct     bytea NOT NULL,
  password_nonce  bytea NOT NULL,
  key_id          text NOT NULL,
  original_host   text,
  state           text NOT NULL,
  state_reason    text NOT NULL DEFAULT '',
  egress_ip       inet,
  tenant_id       text,
  last_checked_at timestamptz,
  note            text NOT NULL DEFAULT '',
  UNIQUE (address, port)
);
CREATE UNIQUE INDEX proxies_assigned_egress_idx ON proxies (egress_ip) WHERE state = 'Assigned';

CREATE TABLE proxy_history (
  id         bigserial PRIMARY KEY,
  proxy_id   bigint NOT NULL REFERENCES proxies (id),
  at         timestamptz NOT NULL DEFAULT now(),
  from_state text NOT NULL,
  to_state   text NOT NULL,
  tenant_id  text,
  reason     text NOT NULL DEFAULT '',
  details    jsonb
);

CREATE TABLE artifacts (
  version               text PRIMARY KEY,
  sha256                text NOT NULL,
  size_bytes            bigint NOT NULL,
  signature             text NOT NULL,
  min_controller_version text NOT NULL DEFAULT '',
  schema_revision       int NOT NULL DEFAULT 0,
  path                  text NOT NULL,
  added_at              timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE failed_releases (
  host    text NOT NULL,
  sha256  text NOT NULL,
  version text NOT NULL,
  reason  text NOT NULL DEFAULT '',
  at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, sha256)
);

CREATE TABLE events (
  id              bigserial PRIMARY KEY,
  host            text,
  agent_seq       bigint,
  store_id        text,
  time            timestamptz NOT NULL,
  level           text NOT NULL,
  code            text NOT NULL,
  resource_kind   text NOT NULL DEFAULT '',
  resource_name   text NOT NULL DEFAULT '',
  message         text NOT NULL DEFAULT '',
  details         jsonb,
  acknowledged_at timestamptz
);
CREATE UNIQUE INDEX events_agent_idx ON events (host, store_id, agent_seq) WHERE agent_seq IS NOT NULL;
CREATE INDEX events_time_idx ON events (time);

CREATE TABLE audit_log (
  id              bigserial PRIMARY KEY,
  at              timestamptz NOT NULL DEFAULT now(),
  method          text NOT NULL,
  path            text NOT NULL,
  target_kind     text NOT NULL DEFAULT '',
  target_name     text NOT NULL DEFAULT '',
  request_digest  text NOT NULL DEFAULT '',
  request_summary jsonb,
  result_status   int NOT NULL,
  error_code      text
);

CREATE TABLE backups (
  id         bigserial PRIMARY KEY,
  at         timestamptz NOT NULL DEFAULT now(),
  path       text NOT NULL,
  sha256     text NOT NULL DEFAULT '',
  size_bytes bigint NOT NULL DEFAULT 0,
  result     text NOT NULL,
  epoch      bigint NOT NULL
);
`,
	// 2: M2 enrollment (05 §2.1): the WAN bridge written into agent.yaml.
	`ALTER TABLE hosts ADD COLUMN wan_bridge text NOT NULL DEFAULT 'vmbr0';`,
	// 3: M5 (05 §2.3): an Unschedulable tenant has an id but no host or
	// slot yet; idempotent requests find their tenants by key.
	`
ALTER TABLE tenants ALTER COLUMN host DROP NOT NULL;
ALTER TABLE tenants ALTER COLUMN slot DROP NOT NULL;
CREATE INDEX tenants_idempotency_idx ON tenants (idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX proxy_history_proxy_idx ON proxy_history (proxy_id, at);
`,
	// 4: M7 takeover (05 §2.2): resources held back until the operator
	// decides.
	`ALTER TABLE resources ADD COLUMN held_reason text;`,
	// 5: M7 certificate renewal (05 §2.2, 03 §3.6).
	`
ALTER TABLE agents ADD COLUMN next_cert_spki_fp text NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN controller_pins text[] NOT NULL DEFAULT '{}';
`,
	// 6: the largest epoch an agent refused this controller with (05 §2.1,
	// 03 §3.7); the next takeover starts above it.
	`ALTER TABLE instance ADD COLUMN agent_epoch bigint NOT NULL DEFAULT 0;`,
	// 7: the agent store a status came from (05 §2, 03 §3.5): a new store
	// numbers its statuses from 0 again and must replace the old rows.
	`ALTER TABLE resource_status ADD COLUMN store_id text NOT NULL DEFAULT '';`,
	// 8: M8-06 platform access point (05 §2.1, §2.3, 03 §3.2a): the
	// external check results and the next ap-<n>, the tenants' access
	// point host key, registered public key and stored work VM host key.
	// Declarations written while the control plane required revision 2
	// for everything go back to the revision they need.
	`
ALTER TABLE hosts ADD COLUMN ap_external_check jsonb;
ALTER TABLE hosts ADD COLUMN ap_next_seq int NOT NULL DEFAULT 1;
ALTER TABLE tenants ADD COLUMN ap_host_key_ct bytea;
ALTER TABLE tenants ADD COLUMN ap_host_key_nonce bytea;
ALTER TABLE tenants ADD COLUMN access_key text;
ALTER TABLE tenants ADD COLUMN access_key_comment text;
ALTER TABLE tenants ADD COLUMN access_key_set_at timestamptz;
ALTER TABLE tenants ADD COLUMN work_host_key text;
ALTER TABLE tenants ADD COLUMN work_host_key_inc bigint;
UPDATE resources SET min_schema_revision = CASE
  WHEN kind = 'AccessPoint' OR (kind = 'Template' AND spec->>'role' = 'Access') THEN 2 ELSE 1 END;
`,
	// 9: backups uploaded to S3-compatible storage (05 §2.5, 08 §2.16):
	// the upload result per backup, and the one upload configuration with
	// its secret access key sealed by the master key.
	`
ALTER TABLE backups ADD COLUMN remote_at timestamptz;
ALTER TABLE backups ADD COLUMN remote_result text;
CREATE TABLE backup_remote (
  singleton     boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  endpoint      text NOT NULL,
  region        text NOT NULL,
  bucket        text NOT NULL,
  prefix        text NOT NULL,
  path_style    boolean NOT NULL,
  access_key_id text NOT NULL,
  secret_ct     bytea NOT NULL,
  secret_nonce  bytea NOT NULL,
  key_id        text NOT NULL,
  version       bigint NOT NULL CHECK (version >= 1),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  last_at       timestamptz,
  last_result   text,
  last_object   text
);
`,
	// 10: M9 web admin (05 §2.3, §2.5): login sessions, who made an
	// audited request, the access point host public key kept next to its
	// sealed private key, and an index for paging a tenant's history.
	// Rows that already have a private key get the public key at startup
	// (it takes the master key; see tenants.BackfillAccessHostPublicKeys).
	`
CREATE TABLE sessions (
  id             text PRIMARY KEY,
  token_sha256   bytea NOT NULL UNIQUE,
  admin_token_fp bytea NOT NULL,
  scope          text NOT NULL CHECK (scope IN ('operate', 'read')),
  label          text NOT NULL DEFAULT '',
  actor          text NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  last_used_at   timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  revoked_at     timestamptz,
  user_agent     text NOT NULL DEFAULT ''
);
ALTER TABLE audit_log ADD COLUMN actor text NOT NULL DEFAULT '';
ALTER TABLE tenants ADD COLUMN ap_host_pub text;
CREATE INDEX tenant_history_tenant_idx ON tenant_history (tenant_id, id);
`,
	// 11: M10 install items (05 §2.3, 03 §4.10): the items, the highest
	// revision each name has used (it survives a delete), each tenant's
	// chosen names, and the two items shipped with the repository. Later
	// migrations never change what those two rows install; migration 18
	// says what meridian requires.
	`
CREATE TABLE software_items (
  name            text PRIMARY KEY,
  revision        int NOT NULL CHECK (revision >= 1),
  description     text NOT NULL DEFAULT '',
  script          text NOT NULL,
  verify          text NOT NULL,
  timeout_seconds int NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE software_revisions (
  name          text PRIMARY KEY,
  last_revision int NOT NULL CHECK (last_revision >= 1)
);
ALTER TABLE tenants ADD COLUMN software jsonb NOT NULL DEFAULT '[]';
INSERT INTO software_items (name, revision, description, script, verify, timeout_seconds) VALUES
  ('nodejs', 1, '` + seedNodeJSDescription + `', $script$` + seedNodeJSScript + `$script$, 'node --version && npm --version', 600),
  ('meridian', 1, '` + seedMeridianDescription + `', $script$` + seedMeridianScript + `$script$, 'command -v meridian && command -v claude', 900);
INSERT INTO software_revisions (name, last_revision) VALUES ('nodejs', 1), ('meridian', 1);
`,
	// 12: M10-10 login keys the platform generates for tenants (08 rule
	// 5.18, 05 §2.3): where the registered key came from, and the sealed
	// private key of a generated one. Old rows stay NULL (registered).
	`
ALTER TABLE tenants ADD COLUMN access_key_source text CHECK (access_key_source IN ('generated', 'registered'));
ALTER TABLE tenants ADD COLUMN access_key_priv_ct bytea;
ALTER TABLE tenants ADD COLUMN access_key_priv_nonce bytea;
ALTER TABLE tenants ADD CONSTRAINT tenants_access_key_priv_generated
  CHECK (access_key_priv_ct IS NULL OR (access_key_source = 'generated' AND access_key IS NOT NULL));
`,
	// 13: M12 web admin on the public internet (08 rule 8.11, 05 §2.5): the
	// one login credential (password hash, sealed authenticator secret,
	// last used time step, a pending pair until confirmed), how a session
	// was obtained and when it last entered a one-time code, and the
	// source address of audited requests. Existing sessions all came from
	// the admin token; the operate ones among them no longer authenticate.
	`
CREATE TABLE admin_credential (
  singleton                 boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  password_hash             text,
  totp_secret_ct            bytea,
  totp_secret_nonce         bytea,
  key_id                    text,
  totp_last_step            bigint NOT NULL DEFAULT 0,
  pending_password_hash     text,
  pending_totp_secret_ct    bytea,
  pending_totp_secret_nonce bytea,
  pending_key_id            text,
  pending_at                timestamptz,
  updated_at                timestamptz
);
ALTER TABLE sessions ADD COLUMN auth text NOT NULL DEFAULT 'token' CHECK (auth IN ('password', 'token'));
ALTER TABLE sessions ADD COLUMN reauth_at timestamptz;
ALTER TABLE audit_log ADD COLUMN source text NOT NULL DEFAULT '';
`,
	// 14: whether the login wants a one-time code (08 rule 8.11, 05 §2.5);
	// on, as before, until changed.
	`ALTER TABLE admin_credential ADD COLUMN otp_required boolean NOT NULL DEFAULT true;`,
	// 15: the work VM ports a tenant has open to the outside (08 rule 5.20,
	// 05 §2.3): [{"port", "protocol", "plainHttp", "note"}], by port.
	`ALTER TABLE tenants ADD COLUMN service_ports jsonb NOT NULL DEFAULT '[]';`,
	// 16: M14 user portal (05 §2.7, §2.8): accounts, their login methods
	// and sessions, environment requests, the record of user resets,
	// announcements, the portal's settings, notifications waiting to be
	// sent, and who owns a tenant. Links, codes and Google logins under way
	// are kept in memory only.
	`
CREATE TABLE users (
  id            text PRIMARY KEY,
  email         text NOT NULL,
  email_key     text NOT NULL UNIQUE,
  password_hash text,
  disabled_at   timestamptz,
  tenant_limit  int NOT NULL DEFAULT 1 CHECK (tenant_limit BETWEEN 0 AND 20),
  terms_version text NOT NULL,
  terms_at      timestamptz NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_login_at timestamptz
);
CREATE TABLE user_identities (
  provider   text NOT NULL CHECK (provider IN ('google')),
  subject    text NOT NULL,
  user_id    text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (provider, subject),
  UNIQUE (user_id, provider)
);
CREATE TABLE user_sessions (
  id           text PRIMARY KEY,
  token_sha256 bytea NOT NULL UNIQUE,
  user_id      text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  created_at   timestamptz NOT NULL,
  last_used_at timestamptz NOT NULL,
  expires_at   timestamptz NOT NULL,
  verified_at  timestamptz NOT NULL,
  revoked_at   timestamptz,
  user_agent   text NOT NULL DEFAULT '',
  source       text NOT NULL DEFAULT ''
);
CREATE INDEX user_sessions_user_idx ON user_sessions (user_id);
CREATE TABLE environment_requests (
  id         text PRIMARY KEY,
  user_id    text REFERENCES users (id) ON DELETE SET NULL,
  purpose    text NOT NULL,
  software   jsonb NOT NULL DEFAULT '[]',
  state      text NOT NULL CHECK (state IN ('Pending', 'Approved', 'Rejected', 'Withdrawn')),
  reason     text NOT NULL DEFAULT '',
  tenant_id  text REFERENCES tenants (id),
  created_at timestamptz NOT NULL,
  decided_at timestamptz,
  decided_by text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX environment_requests_pending_idx ON environment_requests (user_id) WHERE state = 'Pending';
CREATE INDEX environment_requests_created_idx ON environment_requests (created_at, id);
CREATE TABLE tenant_resets (
  id        bigserial PRIMARY KEY,
  tenant_id text NOT NULL REFERENCES tenants (id),
  host      text NOT NULL,
  user_id   text REFERENCES users (id) ON DELETE SET NULL,
  at        timestamptz NOT NULL
);
CREATE INDEX tenant_resets_at_idx ON tenant_resets (at);
CREATE TABLE announcements (
  id         text PRIMARY KEY,
  title      text NOT NULL,
  body       text NOT NULL,
  starts_at  timestamptz NOT NULL,
  ends_at    timestamptz,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL
);
CREATE TABLE portal_settings (
  singleton           boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  registration_open   boolean NOT NULL DEFAULT false,
  smtp_host           text,
  smtp_port           int,
  smtp_security       text CHECK (smtp_security IN ('tls', 'starttls')),
  smtp_username       text,
  smtp_password_ct    bytea,
  smtp_password_nonce bytea,
  smtp_from           text,
  smtp_from_name      text,
  smtp_key_id         text,
  google_client_id    text,
  google_secret_ct    bytea,
  google_secret_nonce bytea,
  google_key_id       text,
  version             bigint NOT NULL DEFAULT 1,
  updated_at          timestamptz
);
INSERT INTO portal_settings (singleton) VALUES (true);
CREATE TABLE mail_outbox (
  id         bigserial PRIMARY KEY,
  user_id    text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  kind       text NOT NULL,
  data       jsonb NOT NULL DEFAULT '{}',
  attempts   int NOT NULL DEFAULT 0,
  next_at    timestamptz NOT NULL,
  created_at timestamptz NOT NULL
);
CREATE INDEX mail_outbox_next_idx ON mail_outbox (next_at);
ALTER TABLE tenants ADD COLUMN owner_user_id text REFERENCES users (id) ON DELETE SET NULL;
-- The name a web admin session began on (11 §2.4).
ALTER TABLE sessions ADD COLUMN host text NOT NULL DEFAULT '';
ALTER TABLE tenants ADD COLUMN power_release boolean NOT NULL DEFAULT false;
ALTER TABLE tenants ADD COLUMN owner_version bigint NOT NULL DEFAULT 0;
ALTER TABLE tenants ADD COLUMN ownership_state text NOT NULL DEFAULT 'Unassigned'
  CHECK (ownership_state IN ('Unassigned', 'Assigned', 'Transferring'));
ALTER TABLE tenants ADD COLUMN next_owner_user_id text REFERENCES users (id) ON DELETE SET NULL;
ALTER TABLE tenants ADD COLUMN transfer_started_at timestamptz;
ALTER TABLE tenants ADD COLUMN transfer_work_incarnation int;
CREATE INDEX tenants_owner_idx ON tenants (owner_user_id);
CREATE INDEX audit_log_actor_idx ON audit_log (actor, id);
`,

	// 17: keys for the Meridian in a tenant's work VM (docs/13, 05 §2.8).
	// A database restored from a backup of an older version does not know
	// which of its open ports have become a Meridian since.
	`
CREATE TABLE meridian_keys (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
  name         text NOT NULL,
  suffix       text NOT NULL,
  digest       bytea NOT NULL UNIQUE,
  key_ct       bytea NOT NULL,
  key_nonce    bytea NOT NULL,
  key_id       text NOT NULL,
  created_at   timestamptz NOT NULL,
  rotated_at   timestamptz,
  last_used_at timestamptz
);
CREATE INDEX meridian_keys_tenant_idx ON meridian_keys (tenant_id);
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM instance WHERE read_only_reason LIKE 'restored from backup%') THEN
    ` + HoldServicePorts + `
  END IF;
END $$;
`,

	// 18: the items an install item requires in front of it (05 §2.3, 03
	// §4.10). The meridian shipped with the repository installs with the npm
	// that nodejs brings; it says so where the operator still has both.
	`
ALTER TABLE software_items ADD COLUMN requires jsonb NOT NULL DEFAULT '[]';
UPDATE software_items SET requires = '["nodejs"]' WHERE name = 'meridian'
  AND EXISTS (SELECT 1 FROM software_items WHERE name = 'nodejs');
`,

	// 19: the order all install items install in on every tenant (08 rule
	// 5.24, 05 §2.3). The items there are go by how many others have to be
	// installed before them in a row, then by name. The default is for a
	// control plane rolled back to before the column. A tenant that waits no
	// longer has a list of its own.
	`
ALTER TABLE software_items ADD COLUMN position int NOT NULL DEFAULT 0;
WITH RECURSIVE depths (name, depth) AS (
  SELECT name, 0 FROM software_items
  UNION
  SELECT s.name, d.depth + 1 FROM software_items s JOIN depths d ON s.requires ? d.name
    WHERE d.depth < (SELECT count(*) FROM software_items)
), ordered AS (
  SELECT name, row_number() OVER (ORDER BY max(depth), name) AS n FROM depths GROUP BY name
)
UPDATE software_items s SET position = o.n FROM ordered o WHERE o.name = s.name;
UPDATE tenants SET software = '[]' WHERE phase = 'Unschedulable';
`,

	// 20: meridian becomes a service on the port the control plane picks for
	// the tenant (08 rule 5.25): a new revision of the item, only where its
	// script and verify command are still the ones migration 11 put there.
	`
UPDATE software_revisions SET last_revision = last_revision + 1 WHERE name = 'meridian' AND EXISTS (
  SELECT 1 FROM software_items WHERE name = 'meridian' AND script = $script$` + seedMeridianScript + `$script$
    AND verify = 'command -v meridian && command -v claude');
UPDATE software_items s SET script = $script$` + meridianServiceScript + `$script$, verify = '` + meridianServiceVerify + `',
  description = CASE WHEN description = '` + seedMeridianDescription + `' THEN '` + meridianServiceDescription + `' ELSE description END,
  revision = r.last_revision, updated_at = now()
  FROM software_revisions r WHERE r.name = s.name AND s.name = 'meridian' AND s.script = $script$` + seedMeridianScript + `$script$
    AND s.verify = 'command -v meridian && command -v claude';
`,
	// 21: only newly provisioned work VMs opt into port protection.
	// Leave existing declarations, service ports and credentials untouched.
	`ALTER TABLE tenants ADD COLUMN meridian_ready_inc bigint;
 CREATE TABLE meridian_ca (
   singleton boolean PRIMARY KEY CHECK (singleton),
   cert bytea NOT NULL, ciphertext bytea NOT NULL, nonce bytea NOT NULL, key_id text NOT NULL
 );
 CREATE TABLE meridian_ports (
   tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
   port int NOT NULL CHECK (port BETWEEN 1024 AND 65535),
   incarnation bigint NOT NULL, PRIMARY KEY(tenant_id,port)
 );
 WITH bumped AS (
 UPDATE software_revisions r SET last_revision=last_revision+1 FROM software_items s
 WHERE r.name='meridian' AND s.name=r.name AND s.script=$script$` + meridianServiceScript + `$script$
 AND s.verify='` + meridianServiceVerify + `' RETURNING r.name, r.last_revision)
 UPDATE software_items s SET revision=b.last_revision,updated_at=now(),script=$script$` + resources.MeridianInstaller(0) + `$script$
 FROM bumped b WHERE s.name=b.name;
 `,
	commerceSchema,
	commerceReasons,
	commerceStripe,
}

// HoldServicePorts closes every service port that is not marked as a
// Meridian until the operator has looked at it (docs/13 §5). The mark is
// nowhere but in this database: in one that was restored, or that takes the
// hosts over, a port marked later looks like any other, and behind it is a
// Meridian without a key of its own. A backup ends with this statement, run
// with an empty search_path.
const HoldServicePorts = `UPDATE public.tenants SET service_ports = (
  SELECT jsonb_agg(CASE WHEN e.p ? 'meridian' THEN e.p ELSE e.p || '{"held": true}'::jsonb END ORDER BY e.n)
  FROM jsonb_array_elements(service_ports) WITH ORDINALITY AS e (p, n)) WHERE service_ports <> '[]'::jsonb;`

// The two install items migration 11 inserts (03 §4.10, 09 §12). The
// scripts are byte for byte docs/reference/install-lab/items/nodejs.sh and
// meridian.sh, which ran clean in a fresh VM (proposal §14.3); a test
// keeps them equal. They are part of migration 11: never edit them.
const (
	seedNodeJSDescription   = "Node.js 和 npm：官方压缩包解到 /usr/local，npm 升到最新，都取当时的最新版"
	seedMeridianDescription = "Meridian 和 Claude Code：npm 全局安装，起一次确认端口后停掉；排在 nodejs 后面"
	seedNodeJSScript        = `set -eu
case $(uname -m) in
x86_64) arch=x64 ;;
aarch64) arch=arm64 ;;
*) echo "unsupported machine $(uname -m)"; exit 1 ;;
esac
# The official binary links libatomic.so.1, which the cloud image lacks.
if ! dpkg -s libatomic1 >/dev/null 2>&1; then
	apt-get -o DPkg::Lock::Timeout=300 update
	apt-get -o DPkg::Lock::Timeout=300 install -y --no-install-recommends libatomic1
fi
cd /tmp
base=https://nodejs.org/dist/latest
curl -fsSLO "$base/SHASUMS256.txt"
f=$(grep -o "node-v[0-9.]*-linux-$arch\.tar\.gz" SHASUMS256.txt | head -n 1)
curl -fsSLO "$base/$f"
grep " $f\$" SHASUMS256.txt | sha256sum -c -
tar -xzf "$f" -C /usr/local --strip-components=1 --no-same-owner
rm -f "$f" SHASUMS256.txt
node --version
npm --version
npm install -g npm@latest
node --version
npm --version
`
	seedMeridianScript = `set -eu
npm install -g @rynfar/meridian @anthropic-ai/claude-code \
  --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code
meridian --version
claude --version
# Start it once with a throwaway home, so nothing is left in /root.
h=$(mktemp -d)
HOME=$h meridian >"$h/run.log" 2>&1 &
pid=$!
i=0
until HOME=$h meridian status >/dev/null 2>&1 &&
	[ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:3456/livez)" = 200 ]; do
	i=$((i + 1))
	if [ "$i" -ge 30 ]; then
		kill "$pid" 2>/dev/null || true
		cat "$h/run.log"
		echo "meridian did not come up"
		exit 1
	fi
	sleep 1
done
echo "meridian came up after ${i}s"
kill "$pid"
wait "$pid" 2>/dev/null || true
rm -rf "$h"
# The download cache is not needed once both packages are in place.
npm cache clean --force
`
)

// What migration 20 makes of meridian. Part of it: never edit.
const (
	meridianServiceDescription = "Meridian 和 Claude Code：npm 全局安装，做成开机自启的服务，端口开组时随机挑；排在 nodejs 后面"
	meridianServiceVerify      = "command -v meridian && command -v claude && systemctl is-active --quiet meridian.service"
	meridianServiceScript      = `set -eu
port=@SERVICE_PORT@
npm install -g @rynfar/meridian @anthropic-ai/claude-code \
  --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code
meridian --version
claude --version
# A service of the work VM: it starts at boot and again when it exits. It
# runs as root, so it uses the account logged in to in root's terminal. It
# has no key of its own: the platform checks the keys in front of it.
cat >/etc/systemd/system/meridian.service <<EOF
[Unit]
Description=Meridian
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=0

[Service]
Environment=HOME=/root
Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
Environment=MERIDIAN_HOST=0.0.0.0
Environment=MERIDIAN_PORT=$port
WorkingDirectory=/root
ExecStart=/usr/local/bin/meridian
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
# The meridian command asks the same port in a login shell.
echo "export MERIDIAN_PORT=$port" >/etc/profile.d/meridian.sh
systemctl daemon-reload
systemctl enable meridian.service
systemctl restart meridian.service
i=0
until [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/livez")" = 200 ]; do
	i=$((i + 1))
	if [ "$i" -ge 30 ]; then
		journalctl -u meridian.service -n 20 --no-pager
		echo "meridian did not come up"
		exit 1
	fi
	sleep 1
done
echo "meridian came up on port $port after ${i}s"
# The download cache is not needed once both packages are in place.
npm cache clean --force
`
)
