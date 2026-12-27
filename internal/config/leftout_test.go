package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHoldsAddress(t *testing.T) {
	for value, want := range map[string]bool{
		`{"someone@example.org":"name of a field"}`:  true,
		`{"a":[{"b":"mailto:someone@example.org"}]}`: true,
		`"someone\u0040example.org"`:                 true,
		`not JSON`:                                   true,
		``:                                           false,
		`null`:                                       false,
		`12`:                                         false,
		`["a @ b","pkg@1.2.3"]`:                      false,
	} {
		require.Equal(t, want, holdsAddress(json.RawMessage(value)), value)
	}
}
