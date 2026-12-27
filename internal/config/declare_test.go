package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/queue"
)

func declaration(t *testing.T, product, name string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(domain.Declaration{Product: product, Release: "1.0.0",
		Settings: []domain.Def{{Name: name, Type: "bool", Default: json.RawMessage("true"), WriteRole: "admin"}}})
	require.NoError(t, err)
	return b
}

// The service has no store and no cache: a declaration that got through would stop the test with a panic.
func TestDeclare_RefusesWhatIsNotTheSenders(t *testing.T) {
	s := &Service{}
	for name, m := range map[string]struct{ typ, product, setting string }{
		"another product in the body":  {"saga.settings.declared", "huginn", "huginn.a"},
		"another product's setting":    {"saga.settings.declared", "saga", "huginn.a"},
		"a resource of Odin":           {"saga.settings.declared", "saga", "odin.resource.mail.password"},
		"Odin from the queue":          {"odin.settings.declared", "odin", "odin.net.allow_private"},
		"a subject of another meaning": {"saga.thing.done", "saga", "saga.a"},
	} {
		require.NoError(t, s.Handle(context.Background(), queue.Message{Type: m.typ, Data: declaration(t, m.product, m.setting)}), name)
	}
}

func TestDeclaration_OdinsOwnIsWhole(t *testing.T) {
	require.NoError(t, check(odin.Declaration()))
}

// LogoAddresses are values of a logo's address, each with the rule it breaks; empty for one that is accepted.
var LogoAddresses = map[string]string{
	`""`: "", `"https://a.example/logo.png"`: "", `"http://10.0.0.1:9000"`: "",
	`"ftp://a.example"`: "format", `"javascript:alert(1)"`: "format", `"data:image/png;base64,AA=="`: "format",
	`"https://u:p@a.example"`: "format", `"a.example"`: "format", `"//a.example/l.png"`: "format",
	`"/l.png"`: "format", `"https://"`: "format", `7`: "type", `null`: "type",
	`"https://a.example/` + strings.Repeat("a", domain.MaxText) + `"`: "length",
}

func TestDeclaration_Brand(t *testing.T) {
	brand := map[string]domain.Def{}
	for _, d := range odin.Declaration().Settings {
		if name, ok := strings.CutPrefix(d.Name, "odin.brand."); ok {
			brand[name] = d
		}
	}
	require.Len(t, brand, 4)
	require.Equal(t, `"#FF8A5C"`, string(brand["color"].Default))

	light, dark := brand["logo_url"], brand["logo_dark_url"]
	require.Equal(t, `""`, string(dark.Default))
	for name, d := range map[string]domain.Def{"light": light, "dark": dark} {
		for value, rule := range LogoAddresses {
			err := domain.Validate(d, json.RawMessage(value))
			if rule == "" {
				require.NoError(t, err, "%s %.60s", name, value)
				continue
			}
			require.Equal(t, domain.Invalid(d.Name, rule), err, "%s %.60s", name, value)
		}
	}
	// The same type, limits, form, right and visibility.
	dark.Name = light.Name
	require.Equal(t, light, dark)
}

// A deployment that locked the name, the logo and the colour keeps its brand step done after an upgrade.
func TestBrandStep_DoesNotAskForTheLogoForDark(t *testing.T) {
	locked := publish.Locked{}
	for _, name := range []string{"name", "logo_url", "color"} {
		locked["odin.brand."+name] = json.RawMessage(`"x"`)
	}
	s := &Service{Publisher: &publish.Publisher{Locked: locked}}
	steps, missing, _, err := s.steps(store.Installation{Steps: "{}"}, nil)
	require.NoError(t, err)
	require.Equal(t, Step{Done: true, Locked: true}, steps[stepBrand])
	require.NotContains(t, missing, stepBrand)
}

func TestLockedFile_FaultsSayNothingOfTheContents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locked.json")
	for _, text := range []string{`{"odin.a": hunter2}`, `["hunter2"]`, `null`, `{"hunter2": 1}`} {
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		_, err := LoadLocked(path)
		require.Error(t, err, text)
		require.NotContains(t, err.Error(), "hunter2")
	}
}
