package sqlite

// migrations are applied in order; never edit an applied migration, only
// append (05 §1). Each entry runs in its own transaction.
var migrations = []string{
	// 1: initial schema (05 §3).
	`
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE resources (
  kind        TEXT NOT NULL,
  name        TEXT NOT NULL,
  generation  INTEGER NOT NULL,
  spec_bytes  BLOB NOT NULL,
  spec_digest TEXT NOT NULL,
  accepted_at TEXT NOT NULL,
  PRIMARY KEY (kind, name)
);

CREATE TABLE status (
  kind                TEXT NOT NULL,
  name                TEXT NOT NULL,
  observed_generation INTEGER NOT NULL,
  phase               TEXT NOT NULL,
  body                TEXT NOT NULL,
  status_seq          INTEGER NOT NULL,
  PRIMARY KEY (kind, name)
);
CREATE INDEX status_seq_idx ON status (status_seq);

CREATE TABLE step_state (
  kind                 TEXT NOT NULL,
  name                 TEXT NOT NULL,
  step                 TEXT NOT NULL,
  inputs_digest        TEXT NOT NULL DEFAULT '',
  done                 INTEGER NOT NULL DEFAULT 0,
  fail_streak          INTEGER NOT NULL DEFAULT 0,
  next_attempt_at_mono INTEGER NOT NULL DEFAULT 0,
  last_error_class     TEXT NOT NULL DEFAULT '',
  last_error           TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (kind, name, step)
);

CREATE TABLE health_state (
  kind           TEXT NOT NULL,
  name           TEXT NOT NULL,
  item           TEXT NOT NULL,
  ok             INTEGER NOT NULL DEFAULT 1,
  bad_streak     INTEGER NOT NULL DEFAULT 0,
  corrections    TEXT NOT NULL DEFAULT '[]',
  flapping_since TEXT,
  last_drift_at  TEXT,
  PRIMARY KEY (kind, name, item)
);

CREATE TABLE tombstones (
  kind            TEXT NOT NULL,
  name            TEXT NOT NULL,
  last_generation INTEGER NOT NULL,
  purged_at       TEXT NOT NULL,
  PRIMARY KEY (kind, name)
);

CREATE TABLE intents (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  owner_kind  TEXT NOT NULL,
  owner_name  TEXT NOT NULL,
  op          TEXT NOT NULL,
  object_type TEXT NOT NULL,
  object_id   TEXT NOT NULL,
  incarnation INTEGER,
  state       TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  resolved_at TEXT
);
CREATE INDEX intents_object_idx ON intents (object_type, object_id);

CREATE TABLE pve_tasks (
  upid        TEXT PRIMARY KEY,
  intent_id   INTEGER NOT NULL REFERENCES intents (id),
  started_at  TEXT NOT NULL,
  state       TEXT NOT NULL,
  exit_status TEXT NOT NULL DEFAULT ''
);

CREATE TABLE actions (
  id               TEXT PRIMARY KEY,
  kind             TEXT NOT NULL,
  target_kind      TEXT NOT NULL,
  target_name      TEXT NOT NULL,
  body             TEXT NOT NULL,
  state            TEXT NOT NULL,
  checkpoint       TEXT NOT NULL DEFAULT '{}',
  accepted_at_mono INTEGER NOT NULL,
  ttl_seconds      INTEGER NOT NULL,
  reason           TEXT NOT NULL DEFAULT '',
  result           TEXT NOT NULL DEFAULT '',
  accepted_at      TEXT NOT NULL,
  finished_at      TEXT
);

CREATE TABLE delete_guard (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  at_mono INTEGER NOT NULL,
  at      TEXT NOT NULL,
  tenant  TEXT NOT NULL,
  kind    TEXT NOT NULL
);

CREATE TABLE delete_grants (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  granted_at_mono INTEGER NOT NULL,
  granted_at      TEXT NOT NULL,
  valid_seconds   INTEGER NOT NULL,
  remaining       INTEGER NOT NULL
);

CREATE TABLE firewall (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  state            TEXT NOT NULL,
  baseline_digest  TEXT NOT NULL DEFAULT '',
  baseline_rules   TEXT NOT NULL DEFAULT '',
  tx_id            TEXT NOT NULL DEFAULT '',
  tx_nonce         TEXT NOT NULL DEFAULT '',
  tx_rules_digest  TEXT NOT NULL DEFAULT '',
  tx_prev_state    TEXT NOT NULL DEFAULT '',
  last_tx_id       TEXT NOT NULL DEFAULT '',
  last_tx_result   TEXT NOT NULL DEFAULT '',
  last_tx_reason   TEXT NOT NULL DEFAULT ''
);
INSERT INTO firewall (id, state) VALUES (1, 'Disabled');

CREATE TABLE secrets (
  name       TEXT NOT NULL,
  version    INTEGER NOT NULL,
  type       TEXT NOT NULL,
  ciphertext BLOB NOT NULL,
  nonce      BLOB NOT NULL,
  key_id     TEXT NOT NULL,
  stored_at  TEXT NOT NULL,
  PRIMARY KEY (name, version)
);

CREATE TABLE events (
  seq           INTEGER PRIMARY KEY,
  time          TEXT NOT NULL,
  level         TEXT NOT NULL,
  code          TEXT NOT NULL,
  resource_kind TEXT NOT NULL DEFAULT '',
  resource_name TEXT NOT NULL DEFAULT '',
  message       TEXT NOT NULL DEFAULT '',
  details       TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE journal (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  time        TEXT NOT NULL,
  owner_kind  TEXT NOT NULL,
  owner_name  TEXT NOT NULL,
  op          TEXT NOT NULL,
  phase       TEXT NOT NULL,
  ok          INTEGER NOT NULL DEFAULT 1,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  upid        TEXT NOT NULL DEFAULT '',
  summary     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE checks (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  item          TEXT NOT NULL,
  resource_kind TEXT NOT NULL,
  resource_name TEXT NOT NULL,
  time          TEXT NOT NULL,
  ok            INTEGER NOT NULL,
  details       TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX checks_item_idx ON checks (item, resource_kind, resource_name, id);

CREATE TABLE facts (
  id           INTEGER PRIMARY KEY CHECK (id = 1),
  collected_at TEXT NOT NULL,
  body         TEXT NOT NULL
);

CREATE TABLE orphans (
  object_type   TEXT NOT NULL,
  object_id     TEXT NOT NULL,
  first_seen_at TEXT NOT NULL,
  last_seen_at  TEXT NOT NULL,
  reported      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (object_type, object_id)
);

`,
	// 2: a delete grant may be for one tenant only (05 §3.4).
	`ALTER TABLE delete_grants ADD COLUMN tenant TEXT NOT NULL DEFAULT '';`,
	// 3: the monotonic stamps carry the run they belong to (05 §3.4).
	`ALTER TABLE delete_guard ADD COLUMN run TEXT NOT NULL DEFAULT '';
ALTER TABLE delete_grants ADD COLUMN run TEXT NOT NULL DEFAULT '';`,
	// 4: work software progress, and the details of a step's last failure
	// (05 §3.2, M10).
	`CREATE TABLE work_install (
  tenant        TEXT NOT NULL,
  item          TEXT NOT NULL,
  revision      INTEGER NOT NULL,
  incarnation   INTEGER NOT NULL,
  script_sha256 TEXT NOT NULL DEFAULT '',
  state         TEXT NOT NULL,
  seconds       INTEGER,
  fail_streak   INTEGER NOT NULL DEFAULT 0,
  position      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (tenant, item, revision)
);
ALTER TABLE step_state ADD COLUMN last_details TEXT NOT NULL DEFAULT '';`,
}
