package version

import (
	"fmt"
	"path/filepath"
	"testing"
)

// The files of odin itself are here, so a new one cannot come without its number. The job of 0.6.0 refused every upgrade,
// because nobody had written the line of 0.5.
func TestReleased_NewestLineHoldsTheFilesOfOdin(t *testing.T) {
	newest, last := "", V{}
	for release := range Released {
		v, err := Parse(release + ".0")
		if err != nil {
			t.Fatal(err)
		}
		if newest == "" || Newer(v, last) {
			newest, last = release, v
		}
	}
	count := func(pattern string) int {
		files, err := filepath.Glob(filepath.Join("..", "..", "migrations", pattern))
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	if have, want := Released[newest]["odin"], (Files{count("*.sql"), count("clickhouse/*.sql")}); have != want {
		t.Errorf("the line of %s says %+v for odin, the folder migrations holds %+v", newest, have, want)
	}
}

// No minor release between the first and the newest may be missing: the upgrade from it would be refused.
func TestReleased_NoMinorReleaseIsMissing(t *testing.T) {
	for release := range Released {
		v, err := Parse(release + ".0")
		if err != nil {
			t.Fatal(err)
		}
		if release == "0.3" || v.Minor == 0 {
			continue
		}
		if before := fmt.Sprintf("%d.%d", v.Major, v.Minor-1); Released[before] == nil {
			t.Errorf("%s has a line, and %s before it has none", release, before)
		}
	}
}
