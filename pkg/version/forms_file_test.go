package version_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

// This test stands outside the package: what writes the forms imports it.
func TestFormsFile_MatchesCode(t *testing.T) {
	f, err := os.Open("../../forms.txt")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	got, err := version.ReadForms(f)
	require.NoError(t, err)
	require.Equal(t, map[string]int{"cache.odin.install": install.Form, "queue.envelope": queue.Form, "cache.odin.settings": publish.Form}, got)
	for _, bad := range []string{"a", "a 0", "a 1\na 1", "A 1"} {
		_, err := version.ReadForms(strings.NewReader(bad))
		require.Error(t, err, bad)
	}
}
