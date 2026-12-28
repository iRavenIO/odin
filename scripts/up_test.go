package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// up runs dev/up.sh in a folder of its own, with programs of the test in front in PATH. The stack has the images a, b:latest
// and a once more. Those of here are there already, and the first pulls fail. It gives what the script said, the pulls,
// waits and starts in their order, and the script's fault.
func up(t *testing.T, failing int, here ...string) (said string, calls []string, err error) {
	t.Helper()
	dir := t.TempDir()
	script, err := os.ReadFile("../dev/up.sh")
	require.NoError(t, err)
	log, images := filepath.Join(dir, "calls"), filepath.Join(dir, "images")
	require.NoError(t, os.WriteFile(images, []byte(strings.Join(here, "\n")+"\n"), 0o600))
	for name, text := range map[string]string{
		"up.sh":    string(script),
		"check.sh": "#!/bin/sh\necho checked >> '" + log + "'\n",
		"bin/docker": `#!/bin/sh
case "$*" in
"compose -f compose.yaml config --images") printf 'a\nb:latest\na\n'; exit 0 ;;
"image inspect "*) grep -qxF "$3" '` + images + `'; exit ;;
"pull "*) echo "$*" >> '` + log + `' ;;
*" up "*) echo up >> '` + log + `'; exit 0 ;;
*) echo "an unknown call: $*" >&2; exit 64 ;;
esac
if [ "$(grep -c '^pull ' '` + log + `')" -le ` + strconv.Itoa(failing) + ` ]; then
  echo "unexpected status from HEAD request: 502 Bad Gateway" >&2
  exit 1
fi
echo "$3" >> '` + images + `'
`,
		"bin/sleep": "#!/bin/sh\necho \"sleep $*\" >> '" + log + "'\n",
		"bin/curl":  "#!/bin/sh\necho saga\n",
	} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o700))
	}
	c := exec.Command("/bin/sh", filepath.Join(dir, "up.sh"))
	c.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := c.CombinedOutput()
	b, readErr := os.ReadFile(log)
	require.NoError(t, readErr, string(out))
	return string(out), strings.Split(strings.TrimSpace(string(b)), "\n"), err
}

func TestUp_AFaultOfTheRegistry(t *testing.T) {
	const a, b = "pull --quiet a", "pull --quiet b:latest"
	for name, c := range map[string]struct {
		failing int
		here    []string
		before  []string
	}{
		"no fault":                  {0, nil, []string{a, b}},
		"one fault":                 {1, nil, []string{a, "sleep 5", a, b}},
		"four faults":               {4, nil, []string{a, "sleep 5", a, "sleep 20", a, "sleep 45", a, "sleep 80", a, b}},
		"one is missing":            {1, []string{"a"}, []string{b, "sleep 5", b}},
		"all are here, no registry": {99, []string{"a", "b:latest"}, nil},
	} {
		said, calls, err := up(t, c.failing, c.here...)
		require.NoError(t, err, "%s: %s", name, said)
		require.Equal(t, append(c.before, "up", "up", "checked"), calls, name)
		require.Equal(t, len(c.before)-strings.Count(strings.Join(c.before, "\n"), "pull"), strings.Count(said, "502 Bad Gateway"), "%s: each failure is told", name)
	}
}

func TestUp_AFaultThatStays(t *testing.T) {
	said, calls, err := up(t, 99, "a")
	var status *exec.ExitError
	require.ErrorAs(t, err, &status)
	require.Equal(t, 1, status.ExitCode())
	require.Equal(t, 5, strings.Count(said, "502 Bad Gateway"))
	require.Contains(t, said, "b:latest could not be pulled in 5 tries")
	require.Len(t, calls, 9, "nothing starts: %v", calls)
}
