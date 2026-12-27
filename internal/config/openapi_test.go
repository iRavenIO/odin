package config_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/events"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
)

// fields are the JSON names a type is written with.
func fields(v any) []string {
	var out []string
	for f := range reflect.TypeOf(v).Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestOpenAPI_BrandAgrees(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile("../../openapi.yaml")
	require.NoError(t, err)
	var declared, described []string
	for _, d := range odin.Declaration().Settings {
		if name, ok := strings.CutPrefix(d.Name, "odin.brand."); ok && d.Public {
			declared = append(declared, name)
		}
	}
	answer := doc.Paths.Value("/odin/v1/brand").Get.Responses.Status(200).Value
	for name := range answer.Content.Get("application/json").Schema.Value.Properties {
		described = append(described, name)
	}
	require.ElementsMatch(t, declared, described)
}

func TestOpenAPI_RoutesAgree(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile("../../openapi.yaml")
	require.NoError(t, err)
	require.NoError(t, doc.Validate(t.Context()))

	var registered, described []string
	deps := authz.Deps{Verifier: &credential.Verifier{}}
	// The one file describes the routes of every service of the program.
	recorder := events.Routes(deps, &events.Service{})
	(&events.Hooks{}).Routes(recorder)
	(&events.Alerts{}).Routes(recorder)
	for _, r := range append(config.Routes(deps, &config.Service{}).Routes(), recorder.Routes()...) {
		if !r.Rule.Internal {
			registered = append(registered, r.Pattern)
		}
	}
	ids := map[string]bool{}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			pattern := method + " " + path
			described = append(described, pattern)
			require.NotEmpty(t, op.OperationID, pattern)
			require.False(t, ids[op.OperationID], "an operationId is used twice: %s", op.OperationID)
			ids[op.OperationID] = true
			var inPath []string
			for _, p := range op.Parameters {
				if p.Value.In == "path" {
					inPath = append(inPath, "{"+p.Value.Name+"}")
				}
			}
			for _, part := range strings.Split(path, "/") {
				if strings.HasPrefix(part, "{") {
					require.Contains(t, inPath, part, pattern)
				}
			}
		}
	}
	slices.Sort(registered)
	slices.Sort(described)
	require.NotEmpty(t, registered)
	require.Equal(t, registered, described, "openapi.yaml and the registered routes differ")

	for name, v := range map[string]any{"Setting": config.Setting{}, "Document": config.Document{}, "Limits": config.Limits{},
		"Resource": config.Resource{}, "LastTest": config.LastTest{},
		"Installation": config.Installation{}, "Step": config.Step{}, "Event": events.Event{},
		"Actor": events.Actor{}, "EventPage": events.Page{},
		"Webhook": events.Webhook{}, "WebhookDelivery": events.Attempt{},
		"Alert": events.Alert{}, "AlertPage": events.AlertPage{}} {
		var got []string
		for p := range doc.Components.Schemas[name].Value.Properties {
			got = append(got, p)
		}
		slices.Sort(got)
		require.Equal(t, fields(v), got, name)
		_, err := json.Marshal(v)
		require.NoError(t, err)
	}
}
