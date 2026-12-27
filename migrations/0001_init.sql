CREATE TABLE odin_setting_def (
  tenant_id TEXT NOT NULL,
  name TEXT PRIMARY KEY, product TEXT NOT NULL,
  type TEXT NOT NULL CHECK (type IN ('bool','number','text','list','map','secret')),
  default_value TEXT NOT NULL, limits TEXT NOT NULL DEFAULT '{}',
  write_role TEXT NOT NULL CHECK (write_role IN ('admin','owner')),
  public INTEGER NOT NULL DEFAULT 0, declared_at INTEGER NOT NULL
) STRICT;
CREATE INDEX odin_setting_def_product ON odin_setting_def (product);

CREATE TABLE odin_setting (
  tenant_id TEXT NOT NULL,
  name TEXT PRIMARY KEY, value TEXT NOT NULL, version INTEGER NOT NULL,
  updated_by TEXT NOT NULL, updated_at INTEGER NOT NULL, created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE odin_constraint (tenant_id TEXT NOT NULL, product TEXT NOT NULL, kind TEXT NOT NULL, names TEXT NOT NULL, PRIMARY KEY (product, kind, names)) STRICT;

CREATE TABLE odin_product_need (tenant_id TEXT NOT NULL, product TEXT NOT NULL, resource TEXT NOT NULL, PRIMARY KEY (product, resource)) STRICT;

CREATE TABLE odin_install (
  tenant_id TEXT NOT NULL,
  id INTEGER PRIMARY KEY CHECK (id = 1),
  state TEXT NOT NULL CHECK (state IN ('fresh','setup','installed')),
  setup_code_hash TEXT, setup_code_used_at INTEGER,
  steps TEXT NOT NULL DEFAULT '{}',
  version TEXT NOT NULL, upgrading_to TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, installed_at INTEGER
) STRICT;

CREATE TABLE odin_webhook (
  tenant_id TEXT NOT NULL,
  id TEXT PRIMARY KEY, url TEXT NOT NULL, secret_sealed TEXT NOT NULL, types TEXT NOT NULL DEFAULT '[]',
  enabled INTEGER NOT NULL DEFAULT 1, failing_since INTEGER, version INTEGER NOT NULL DEFAULT 1,
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE odin_alert (
  tenant_id TEXT NOT NULL,
  id TEXT PRIMARY KEY, key TEXT NOT NULL UNIQUE, product TEXT NOT NULL,
  severity TEXT NOT NULL CHECK (severity IN ('info','warning','critical')),
  state TEXT NOT NULL CHECK (state IN ('open','acknowledged','closed')),
  first_at INTEGER NOT NULL, last_at INTEGER NOT NULL, last_sent_at INTEGER, count INTEGER NOT NULL DEFAULT 1,
  data TEXT NOT NULL DEFAULT '{}', acknowledged_by TEXT, closed_at INTEGER,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
) STRICT;
CREATE INDEX odin_alert_state ON odin_alert (state, last_at DESC);

CREATE TABLE odin_alert_recipient (tenant_id TEXT NOT NULL, user_id TEXT PRIMARY KEY, role TEXT NOT NULL, updated_at INTEGER NOT NULL) STRICT;
