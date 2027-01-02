package mailcode

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLists_EachCodeOnce(t *testing.T) {
	for name, list := range map[string][]string{"outcomes": DagrOutcomes, "reasons": DagrReasons} {
		require.NotEmpty(t, list, name)
		require.Len(t, slices.Compact(slices.Sorted(slices.Values(list))), len(list), name)
	}
	require.Len(t, DagrOutcomes, 7)
	require.Len(t, DagrReasons, 15)
}
