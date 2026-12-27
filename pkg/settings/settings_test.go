package settings

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDefaults_Answered(t *testing.T) {
	s := Declare("huginn", []Def{{Name: "huginn.a", Type: "bool", Default: true}, {Name: "huginn.b", Type: "number", Default: 5},
		{Name: "huginn.c", Type: "list", Default: []string{"x"}}}, AtLeastOneTrue("huginn.a"))
	require.True(t, s.Bool("huginn.a"))
	require.EqualValues(t, 5, s.Int("huginn.b"))
	s.List("huginn.c")[0] = "changed"
	require.Equal(t, []string{"x"}, s.List("huginn.c"))
}

func TestUndeclaredName_PanicsInTests(t *testing.T) {
	require.Panics(t, func() { Declare("huginn", nil).Bool("huginn.a") })
}

func TestDeclare_RefusesFaults(t *testing.T) {
	top := 3.0
	a := Def{Name: "huginn.a", Type: "bool", Default: true}
	for _, bad := range [][]Def{{a, a}, {{Name: "saga.a", Type: "bool", Default: true}}, {{Name: "huginn.a", Type: "bool"}},
		{{Name: "huginn.a", Type: "number", Default: 4, Max: &top}}} {
		require.Panics(t, func() { Declare("huginn", bad) })
	}
}

// The names of the resources. Other products read them, so they do not change unseen.
func TestResource_FieldsOfSpecification(t *testing.T) {
	for name, want := range map[string]string{
		"object_store": "endpoint:text region:text bucket:text access_key:text secret_key:secret path_style:bool conditional_writes:bool",
		"trace_store":  "endpoint:text user:text password:secret secure:bool",
		"mail":         "host:text port:number user:text password:secret encryption:text from_address:text from_name:text",
	} {
		var got []string
		for _, d := range Resource(name) {
			require.Equal(t, "owner", d.WriteRole)
			got = append(got, strings.TrimPrefix(d.Name, "odin.resource."+name+".")+":"+d.Type)
		}
		require.Equal(t, want, strings.Join(got, " "))
	}
	require.Panics(t, func() { Resource("another") })
}
