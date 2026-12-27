package domain_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
)

func TestParseDocuments(t *testing.T) {
	got, err := domain.ParseDocuments([]byte(`[{"name":"example.policy","label":"Rules of the app"}]`))
	require.NoError(t, err)
	require.Equal(t, []domain.Document{{Name: "example.policy", Label: "Rules of the app"}}, got)

	one := `{"name":"a.b","label":"x"}`
	for name, file := range map[string]string{
		"no list":      `{}`,
		"no dot":       `[{"name":"policy","label":"x"}]`,
		"a path":       `[{"name":"a.b/c","label":"x"}]`,
		"capitals":     `[{"name":"A.b","label":"x"}]`,
		"no label":     `[{"name":"a.b"}]`,
		"a long one":   `[{"name":"a.b","label":"` + strings.Repeat("x", 101) + `"}]`,
		"twice":        `[` + one + `,` + one + `]`,
		"five of them": `[{"name":"a.b","label":"x"},{"name":"a.c","label":"x"},{"name":"a.d","label":"x"},{"name":"a.e","label":"x"},{"name":"a.f","label":"x"}]`,
	} {
		_, err := domain.ParseDocuments([]byte(file))
		require.Error(t, err, name)
	}
}

func TestMediaType(t *testing.T) {
	for _, good := range []string{"application/json", "text/plain; charset=utf-8", "application/vnd.example.policy+json"} {
		require.True(t, domain.MediaType(good), good)
	}
	for _, bad := range []string{"", "json", "text/html\r\nX: 1", "text/plain; name=x", "Text/Plain", "a/b/c"} {
		require.False(t, domain.MediaType(bad), bad)
	}
}
