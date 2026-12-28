package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// noSkips runs the script on a command that prints log and ends with status, and gives what the script said and its own
// status.
func noSkips(t *testing.T, log, status, list string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"log": log, "list": list} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	cmd := exec.CommandContext(t.Context(), "./no-skips.sh", "sh", "-c", `cat "$1"; exit "$2"`, "sh", filepath.Join(dir, "log"), status)
	cmd.Env = append(os.Environ(), "MAY_SKIP="+filepath.Join(dir, "list"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ended *exec.ExitError
		require.ErrorAs(t, err, &ended)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func TestNoSkips(t *testing.T) {
	const passed = "=== RUN   TestA\n--- PASS: TestA (0.00s)\n"
	const skipped = passed + "--- SKIP: TestB (0.00s)\n    b_test.go:1: NOT RUN\n"
	const inside = passed + "--- PASS: TestC (0.00s)\n    --- SKIP: TestC/one (0.00s)\n"
	for _, c := range []struct {
		name, log, ended, list string
		status                 int
		says                   string
	}{
		{"nothing skipped", passed + "ok  	a	1s\n", "0", "", 0, "--- PASS: TestA"},
		{"one skipped", skipped, "0", "# TestB in a comment\n", 1, "no-skips: TestB was skipped"},
		{"a subtest skipped", inside, "0", "TestC the whole is another name\n", 1, "no-skips: TestC/one was skipped"},
		{"after other output on the line", passed + "said--- SKIP: TestB (0.00s)\n", "0", "", 1, "no-skips: TestB was skipped"},
		{"on the list", skipped, "0", "TestB needs a second machine\n", 0, "--- SKIP: TestB"},
		{"on the list without a reason", skipped, "0", "TestB\n", 1, "no-skips: TestB was skipped"},
		{"one of two on the list", skipped + "--- SKIP: TestBB (0.00s)\n", "0", "TestB a reason\n", 1, "no-skips: TestBB was skipped"},
		{"the tests failed", passed, "3", "", 3, "--- PASS: TestA"},
		{"without -v", "ok  	a	1s\n", "0", "", 1, "go test needs -v"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, status := noSkips(t, c.log, c.ended, c.list)
			require.Equal(t, c.status, status, out)
			require.Contains(t, out, c.says)
		})
	}
	require.Error(t, exec.CommandContext(t.Context(), "./no-skips.sh").Run(), "without a command")
}
