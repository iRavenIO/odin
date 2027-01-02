-- The changes of settings, each written with the change and with the message that tells of it. A product reads here what it
-- missed. seq only rises, also when a setting goes back to its default and its version begins again. Rows are kept 90 days.
CREATE TABLE odin_setting_change (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  tenant_id TEXT NOT NULL,
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  message TEXT NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX odin_setting_change_name ON odin_setting_change (name, seq);
CREATE INDEX odin_setting_change_created ON odin_setting_change (created_at);
