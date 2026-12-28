package credential

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// What is not a short list of texts gives no right.
func TestRights_Form(t *testing.T) {
	require.Equal(t, []string{"a", "b"}, texts([]any{"a", "b"}, maxRights))
	long := make([]any, maxRights+1)
	for i := range long {
		long[i] = "a"
	}
	for _, claim := range []any{nil, "a", true, map[string]any{"a": true}, []any{"a", 1.0}, []any{"a", nil}, []any{[]any{"a"}}, long} {
		require.Empty(t, texts(claim, maxRights))
	}
}
