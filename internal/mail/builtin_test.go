package mail

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/mailcode"
)

func TestDagr_EveryCodeHasItsSentenceAndNoOther(t *testing.T) {
	for lang, sentences := range dagrOutcomes {
		require.ElementsMatch(t, mailcode.DagrOutcomes, slices.Collect(maps.Keys(sentences)), lang)
	}
	for lang, sentences := range dagrReasons {
		require.ElementsMatch(t, mailcode.DagrReasons, slices.Collect(maps.Keys(sentences)), lang)
	}
	require.Len(t, dagrOutcomes, 4)
	require.Len(t, dagrReasons, 4)
}

func TestRules_AreOfAMailThatIsThere(t *testing.T) {
	for name, rule := range builtinRules {
		require.Contains(t, builtins, name)
		require.Len(t, builtins[name].texts, 4, name)
		for variable := range rule.codes {
			require.Contains(t, builtins[name].required, variable, name)
			for lang := range builtins[name].texts {
				require.NotEmpty(t, builtinWordsIn[name][lang][variable], "%s in %s", name, lang)
			}
		}
	}
}
