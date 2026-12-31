package pg

// Migration 22. Only paid purchases get a term. Never infer one from a
// pre-existing owner, delivered_at or historical approval.
const commerceSchema = `
ALTER TABLE environment_requests DROP CONSTRAINT environment_requests_state_check;
ALTER TABLE environment_requests ADD CHECK (state IN ('Pending','Approved','Rejected','Withdrawn','ClosedByMigration'));
DELETE FROM mail_outbox WHERE kind IN ('RequestApproved','RequestRejected');
WITH closed AS (
 UPDATE environment_requests SET state='ClosedByMigration',decided_at=now(),decided_by='system'
 WHERE state='Pending' RETURNING user_id
)
INSERT INTO mail_outbox(user_id,kind,data,next_at,created_at)
SELECT user_id,'RequestsClosed','{}',now(),now() FROM closed WHERE user_id IS NOT NULL;

CREATE TABLE commerce_settings (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 sales boolean NOT NULL DEFAULT false, payments boolean NOT NULL DEFAULT false,
 cleanup boolean NOT NULL DEFAULT false, recovery boolean NOT NULL DEFAULT false,
 outage_since timestamptz, last_scan timestamptz, last_check timestamptz
);
INSERT INTO commerce_settings DEFAULT VALUES;
CREATE TABLE products (
 id text PRIMARY KEY, version integer NOT NULL DEFAULT 1, name text NOT NULL,
 description text NOT NULL, months integer NOT NULL CHECK(months BETWEEN 1 AND 120),
 amount bigint NOT NULL CHECK(amount > 0), currency text NOT NULL,
 published boolean NOT NULL, allow_new boolean NOT NULL, allow_renew boolean NOT NULL,
 position integer NOT NULL, updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE orders (
 id text PRIMARY KEY, user_id text REFERENCES users ON DELETE SET NULL,
 kind text NOT NULL CHECK(kind IN ('New','Renew')), product_id text NOT NULL REFERENCES products,
 snapshot jsonb NOT NULL, terms_version text NOT NULL, request_key text NOT NULL,
 tenant_id text REFERENCES tenants, owner_version bigint,
 state text NOT NULL CHECK(state IN ('PendingPayment','Processing','Paid','Closed')),
 created_at timestamptz NOT NULL, expires_at timestamptz NOT NULL, paid_at timestamptz,
 held boolean NOT NULL DEFAULT false, issue text NOT NULL DEFAULT '',
 cancelled boolean NOT NULL DEFAULT false, next_check timestamptz NOT NULL,
 attempts integer NOT NULL DEFAULT 0, UNIQUE(user_id,request_key),
 CHECK(kind='New' OR tenant_id IS NOT NULL)
);
CREATE INDEX orders_history ON orders(user_id,created_at,id);
CREATE INDEX orders_work ON orders(next_check) WHERE state<>'Closed';
CREATE UNIQUE INDEX one_purchase_per_tenant ON orders(tenant_id) WHERE kind='New';
CREATE TABLE payments (
 order_id text PRIMARY KEY REFERENCES orders, provider text NOT NULL, session_id text,
 intent_id text, amount bigint, currency text, checked_at timestamptz,
 UNIQUE(provider,session_id), UNIQUE(provider,intent_id)
);
CREATE TABLE payment_events (
 provider text NOT NULL, event_id text NOT NULL, session_id text NOT NULL, kind text NOT NULL,
 received_at timestamptz NOT NULL, processed_at timestamptz,
 PRIMARY KEY(provider,event_id)
);
CREATE INDEX payment_events_due ON payment_events(provider,session_id) WHERE processed_at IS NULL;
CREATE TABLE payment_adjustments (
 provider text NOT NULL, adjustment_id text NOT NULL, order_id text NOT NULL REFERENCES orders,
 state text NOT NULL, amount bigint NOT NULL, updated_at timestamptz NOT NULL,
 PRIMARY KEY(provider,adjustment_id)
);
CREATE TABLE tenant_terms (
 tenant_id text PRIMARY KEY REFERENCES tenants, purchase_id text NOT NULL UNIQUE REFERENCES orders,
 owner_version bigint NOT NULL, state text NOT NULL CHECK(state IN ('PendingDelivery','Active','Suspended','Restoring','Ending','Ended')),
 anchor timestamptz, months integer NOT NULL DEFAULT 0, expires_at timestamptz, retain_until timestamptz,
 version bigint NOT NULL DEFAULT 1, renewal_id text UNIQUE REFERENCES orders,
 previous_power text, resume_power boolean NOT NULL DEFAULT false,
 automatic boolean NOT NULL DEFAULT false,
 CHECK(state NOT IN ('Active','Suspended','Restoring','Ending') OR (anchor IS NOT NULL AND expires_at IS NOT NULL AND retain_until IS NOT NULL))
);
CREATE INDEX terms_due ON tenant_terms(state,expires_at);
CREATE TABLE term_grants (
 order_id text PRIMARY KEY REFERENCES orders, tenant_id text NOT NULL REFERENCES tenants,
 starts_at timestamptz NOT NULL, ends_at timestamptz NOT NULL, previous_end timestamptz,
 created_at timestamptz NOT NULL, CHECK(ends_at>starts_at)
);
CREATE INDEX grants_by_tenant ON term_grants(tenant_id, created_at);
CREATE TABLE term_reminders (
 tenant_id text REFERENCES tenant_terms, version bigint, kind text,
 PRIMARY KEY(tenant_id,version,kind)
);
`

// Migration 23: why an order did not get further, and why the automatic
// deletion turned itself off. Both are codes the operator reads.
const commerceReasons = `
ALTER TABLE orders ADD COLUMN reason text NOT NULL DEFAULT '';
ALTER TABLE commerce_settings ADD COLUMN cleanup_off text NOT NULL DEFAULT '';
`

// Migration 24: the keys for Stripe, a test and a live set, and which
// provider new orders go to. A dispute names a payment, not a checkout: its
// events have an empty session_id.
const commerceStripe = `
CREATE TABLE stripe_keys (
 mode text PRIMARY KEY CHECK(mode IN ('test','live')),
 api_ct bytea NOT NULL, api_nonce bytea NOT NULL, restricted boolean NOT NULL,
 hook_ct bytea, hook_nonce bytea,
 old_hook_ct bytea, old_hook_nonce bytea, old_hook_until timestamptz,
 key_id text NOT NULL, updated_at timestamptz NOT NULL,
 CHECK((old_hook_ct IS NULL)=(old_hook_until IS NULL))
);
ALTER TABLE commerce_settings ADD COLUMN provider text NOT NULL DEFAULT 'stripe_test' CHECK(provider IN ('stripe_test','stripe_live')),
 ADD COLUMN failure text NOT NULL DEFAULT '', ADD COLUMN failure_code text NOT NULL DEFAULT '', ADD COLUMN failed_at timestamptz;
ALTER TABLE payment_events ADD COLUMN intent_id text NOT NULL DEFAULT '';
`

// A backup cannot authorize sales, provisioning or the destruction of a
// tenant until the operator has reconciled it with the payment provider.
const HoldCommerce = `UPDATE public.commerce_settings SET recovery=true, sales=false, payments=false, cleanup=false;`
