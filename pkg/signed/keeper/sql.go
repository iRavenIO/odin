package keeper

import (
	"errors"
	"regexp"
	"strings"
)

var prefixForm = regexp.MustCompile(`^[a-z][a-z0-9_]*_$`)

const tables = `CREATE TABLE {p}signing_key (
  id TEXT PRIMARY KEY, epoch INTEGER NOT NULL UNIQUE CHECK (epoch > 0), kid TEXT NOT NULL UNIQUE,
  public_jwk TEXT NOT NULL, sealed_private TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('live','kept','ended')),
  made_at INTEGER NOT NULL, ended_at INTEGER
) STRICT;
CREATE UNIQUE INDEX {p}signing_key_live ON {p}signing_key (state) WHERE state = 'live';

CREATE TABLE {p}epoch (
  epoch INTEGER PRIMARY KEY, reason TEXT NOT NULL CHECK (reason IN ('first','changed','stolen','lost','restored')),
  statement TEXT NOT NULL, at INTEGER NOT NULL, actor TEXT NOT NULL, request TEXT UNIQUE
) STRICT;

CREATE TABLE {p}state (
  name TEXT PRIMARY KEY, epoch INTEGER NOT NULL, seq INTEGER NOT NULL CHECK (seq >= 0)
) STRICT;
`

// Tables is the SQL of the tables for a product's prefix, such as "forseti_". The product puts it into a migration of
// its own.
func Tables(prefix string) (string, error) {
	if !prefixForm.MatchString(prefix) {
		return "", errors.New("keeper: a prefix of tables is lower-case letters, digits and underscores, with an underscore at its end")
	}
	return strings.ReplaceAll(tables, "{p}", prefix), nil
}
