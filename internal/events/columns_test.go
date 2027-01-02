package events

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/iRavenIO/odin/pkg/queue"
)

func TestColumns_AreThoseOfTheRowAndTheTable(t *testing.T) {
	row, ok := rowOf(queue.Message{ID: "m", At: "2026-01-02T03:04:05Z", Type: "odin.thing.done"})
	if !ok || len(row) != len(columns) {
		t.Fatalf("row of %d values for %d columns", len(row), len(columns))
	}
	sql, err := os.ReadFile("../../migrations/clickhouse/0001_event.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(sql), "{odin}.event (")
	body, _, end := strings.Cut(body, ") ENGINE")
	if !ok || !end {
		t.Fatal("the table is not in the migration")
	}
	// A column begins the body or follows a comma that is outside of a type's brackets.
	body = regexp.MustCompile(`\([^()]*\)`).ReplaceAllString(body, "")
	var there []string
	for _, c := range strings.Split(body, ",") {
		there = append(there, strings.Fields(c)[0])
	}
	later, err := os.ReadFile("../../migrations/clickhouse/0002_event_about.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`ADD COLUMN IF NOT EXISTS (\w+)`).FindAllStringSubmatch(string(later), -1) {
		there = append(there, m[1])
	}
	if !slices.Equal(there, columns) {
		t.Fatalf("columns %v, the migration has %v", columns, there)
	}
}
