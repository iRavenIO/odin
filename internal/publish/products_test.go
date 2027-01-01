package publish

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
)

func TestReadProducts_OnlyAWholeEntry(t *testing.T) {
	for entry, want := range map[string]bool{`{"forseti":{"enabled":true},"brokkr":{"enabled":false},"bifrost":{"enabled":false},"dagr":{"enabled":false},"mimir":{"enabled":false}}`: true,
		`{"forseti":{"enabled":false},"brokkr":{"enabled":true},"bifrost":{"enabled":true},"dagr":{"enabled":true},"mimir":{"enabled":true},"later":{"enabled":true}}`: false} {
		got, ok := ReadProducts(entry)
		require.True(t, ok, entry)
		require.Len(t, got, 5, entry)
		require.Equal(t, want, *got["forseti"].Enabled, entry)
		require.Equal(t, !want, *got["brokkr"].Enabled, entry)
		require.Equal(t, !want, *got["bifrost"].Enabled, entry)
		require.Equal(t, !want, *got["dagr"].Enabled, entry)
		require.Equal(t, !want, *got["mimir"].Enabled, entry)
	}
	for _, entry := range []string{"", "null", "{}", "[]", "false", `{"later":{"enabled":true}}`, `{"forseti":{"enabled":true}}`,
		`{"forseti":{"enabled":true},"brokkr":{"enabled":false}}`, `{"forseti":{"enabled":true},"brokkr":{"enabled":false},"bifrost":{}}`,
		`{"forseti":{"enabled":true},"brokkr":{"enabled":false},"bifrost":{"enabled":false}}`,
		`{"forseti":{"enabled":true},"brokkr":{"enabled":false},"bifrost":{"enabled":false},"dagr":{"enabled":false}}`,
		`{"forseti":{"enabled":true},"brokkr":null}`, `{"forseti":{"enabled":true},"brokkr":{}}`, `{"forseti":{"enabled":null},"brokkr":{"enabled":true}}`,
		`{"forseti":{"enabled":"false"},"brokkr":{"enabled":true}}`, `{"forseti":{"enabled":0},"brokkr":{"enabled":true}}`,
		`{"forseti":{"enabled":false},"brokkr":{"enabled":false}`} {
		_, ok := ReadProducts(entry)
		require.False(t, ok, entry)
	}
}

func TestProducts_NothingBeforeTheSettingIsDeclared(t *testing.T) {
	got, err := products([]Effective{{Def: domain.Def{Name: "odin.brand.name"}, Value: json.RawMessage(`"Odin"`)}})
	require.NoError(t, err)
	require.Nil(t, got)
}
