package settings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNetwork_RefusesUntilTheSwitchIsRead(t *testing.T) {
	s := Declare("huginn", nil).Needs("network")
	require.Equal(t, map[string]Def{AllowPrivate: {Name: AllowPrivate, Type: "bool", Default: true, WriteRole: "owner"}}, s.Defs())
	require.False(t, s.Bool(AllowPrivate), "before the entry is read")

	cache := func(values string) {
		c := &fakeCache{value: `{"v":1,"values":{` + values + `}}`}
		s.read(t.Context(), c, false)
	}
	cache("")
	require.False(t, s.Bool(AllowPrivate), "an entry written before the need was declared")
	cache(`"` + AllowPrivate + `":{"value":true,"version":1}`)
	require.True(t, s.Bool(AllowPrivate))
	cache(`"` + AllowPrivate + `":{"value":false,"version":2}`)
	require.False(t, s.Bool(AllowPrivate))
}
