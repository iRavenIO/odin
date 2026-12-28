package publish

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
)

func TestReadProducts_OnlyAWholeEntry(t *testing.T) {
	for entry, want := range map[string]bool{`{"forseti":{"enabled":true}}`: true, `{"forseti":{"enabled":false},"later":{"enabled":true}}`: false} {
		got, ok := ReadProducts(entry)
		require.True(t, ok, entry)
		require.Len(t, got, 1, entry)
		require.Equal(t, want, *got["forseti"].Enabled, entry)
	}
	for _, entry := range []string{"", "null", "{}", "[]", "false", `{"forseti":null}`, `{"forseti":{}}`, `{"forseti":{"enabled":null}}`,
		`{"forseti":{"enabled":"false"}}`, `{"forseti":{"enabled":0}}`, `{"forseti":{"enabled":false}`, `{"later":{"enabled":true}}`} {
		_, ok := ReadProducts(entry)
		require.False(t, ok, entry)
	}
}

func TestProducts_NothingBeforeTheSettingIsDeclared(t *testing.T) {
	got, err := products([]Effective{{Def: domain.Def{Name: "odin.brand.name"}, Value: json.RawMessage(`"Odin"`)}})
	require.NoError(t, err)
	require.Nil(t, got)
}
