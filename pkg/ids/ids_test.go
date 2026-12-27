package ids

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNew_PrefixAndLength(t *testing.T) {
	id := New("usr")
	require.Len(t, id, len("usr_")+26)
	require.True(t, strings.HasPrefix(id, "usr_"))
	require.Equal(t, strings.ToLower(id), id)
	require.True(t, Valid(id, "usr"))
	require.NotEqual(t, id, New("usr"))
}

func TestNew_BadPrefixPanics(t *testing.T) {
	require.Panics(t, func() { New("") })
	require.Panics(t, func() { New("a_b") })
}

func TestParse_RefusesWrongPrefix(t *testing.T) {
	id := New("usr")
	require.False(t, Valid(id, "key"))
	require.False(t, Valid(id, ""))
	require.Equal(t, "usr", Prefix(id))
}

func TestParse_RefusesWrongForm(t *testing.T) {
	good := New("usr")
	for _, bad := range []string{"", "usr", "usr_", good + "0", good[:len(good)-1], strings.ToUpper(good),
		good[:len(good)-1] + "u", "_" + good[4:], "usr_8" + good[5:], "usr:" + good[4:]} {
		require.Empty(t, Prefix(bad), bad)
		_, err := Time(bad)
		require.Error(t, err, bad)
	}
}

func TestTime_IsTheMomentInside(t *testing.T) {
	before := time.Now().Add(-time.Millisecond)
	at, err := Time(New("evt"))
	require.NoError(t, err)
	require.WithinRange(t, at, before, time.Now().Add(time.Millisecond))
}

func TestNew_LaterSortsLater(t *testing.T) {
	a := New("evt")
	time.Sleep(2 * time.Millisecond)
	require.Less(t, a, New("evt"))
}
