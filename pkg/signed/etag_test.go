package signed_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
)

func TestNotModified_SameStateInTheFirstHalfOfItsLife(t *testing.T) {
	const life = 72 * time.Hour
	groups := []string{"grp_a", "grp_b"}
	tag := signed.ETag("kid", 3, 41, groups, start)
	require.Regexp(t, `^"[0-9a-f]{64}\.1798400000"$`, tag)
	at := func(d time.Duration) time.Time { return time.Unix(start, 0).Add(d) }
	same := func(header string, now time.Time) bool {
		return signed.NotModified(header, now, life, "kid", 3, 41, groups)
	}
	require.True(t, same(tag, at(0)))
	require.True(t, same(tag, at(life/2-time.Second)))
	require.True(t, same(`"x", W/`+tag, at(0)))
	require.False(t, same(tag, at(life/2)))
	require.False(t, same(tag, at(-61*time.Second)), "an iat in the future")

	for _, header := range []string{"", "*", `""`, `"`, tag[1 : len(tag)-1], strings.Replace(tag, ".1798400000", "", 1),
		strings.Replace(tag, ".1798400000", ".", 1), strings.Replace(tag, ".1798400000", ".-1", 1),
		strings.Replace(tag, ".1798400000", ".1", 1), strings.Replace(tag, ".1798400000", ".99999999999999999999", 1)} {
		require.False(t, same(header, at(0)), header)
	}
	for name, got := range map[string]bool{
		"key":     signed.NotModified(tag, at(0), life, "kie", 3, 41, groups),
		"epoch":   signed.NotModified(tag, at(0), life, "kid", 4, 41, groups),
		"seq":     signed.NotModified(tag, at(0), life, "kid", 3, 42, groups),
		"strings": signed.NotModified(tag, at(0), life, "kid", 3, 41, []string{"grp_a"}),
		"joined":  signed.NotModified(tag, at(0), life, "kid", 3, 41, []string{"grp_agrp_b"}),
		"order":   signed.NotModified(tag, at(0), life, "kid", 3, 41, []string{"grp_b", "grp_a"}),
		"no life": signed.NotModified(tag, at(0), 0, "kid", 3, 41, groups),
	} {
		require.False(t, got, name)
	}
}
