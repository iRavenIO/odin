-- The documents of the installation, one row for each version. The newest version is the document; content NULL is an
-- emptied one. A row of the newest version is never removed, so that a version never comes back.
CREATE TABLE odin_document (
  tenant_id TEXT NOT NULL,
  name TEXT NOT NULL, version INTEGER NOT NULL,
  media_type TEXT NOT NULL, size INTEGER NOT NULL, content BLOB,
  updated_by TEXT NOT NULL, updated_at INTEGER NOT NULL,
  PRIMARY KEY (name, version)
) STRICT;
