package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/publish"
)

// The file of odin setup cannot say what only the deployment says, whatever it says. The service has no store: a file
// that got through would stop the test with a panic.
func TestSetupFile_CannotSwitchAnOptionalProduct(t *testing.T) {
	password := filepath.Join(t.TempDir(), "password")
	require.NoError(t, os.WriteFile(password, []byte("a long enough password"), 0o600))
	resource := map[string]any{}
	for name, value := range map[string]string{"odin.forseti.enabled": "true", "odin.brokkr.enabled": "false"} {
		var p Plan
		b, err := json.Marshal(map[string]any{"owner": map[string]any{"email": "a@example.com", "display_name": "A",
			"password": map[string]string{"file": password}}, "key_service_warning_read": true,
			"resources": map[string]any{"object_store": resource, "trace_store": resource},
			"settings":  map[string]any{name: json.RawMessage(value)}})
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(b, &p))
		s := &Service{Publisher: &publish.Publisher{}}
		require.ErrorContains(t, s.checkPlan(context.Background(), &p), "the deployment sets "+name)
	}
}
