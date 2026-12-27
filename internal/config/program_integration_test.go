//go:build integration

package config_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// The test is here, and not beside the program, because the tests that make Odin's tables run one after the other.
func TestProgram_ConfigStartsAnswersAndStopsOnSIGTERM(t *testing.T) {
	r, ctx := setup(t), context.Background()
	r.keepProduct(t, "odin")
	keep(t, r.cache, cache.Key("odin", "lock", "publish"))
	keep(t, r.cache, cache.Key("odin", "install"))
	// The program makes the row of the installation, of which the database holds one.
	keepInstall(t, r)
	installed, err := json.Marshal(map[string]any{"v": 1, "state": "installed", "version": "0.0.0", "upgrading_to": "", "tenant": r.env.Tenant})
	require.NoError(t, err)
	require.NoError(t, r.cache.Set(ctx, cache.Key("odin", "install"), string(installed), 0))
	streams(t, r.env, "odin.muninn.test."+r.env.Tenant)

	program := filepath.Join(t.TempDir(), "odin")
	// With the race detector: a program that touches one thing from two sides at once fails here, and not some day.
	out, err := exec.Command("go", "build", "-race", "-o", program, "../../cmd/odin").CombinedOutput()
	require.NoError(t, err, string(out))
	env(t, r.env, `{}`)
	public, internal := freeAddress(t), freeAddress(t)
	log, err := os.CreateTemp(t.TempDir(), "log")
	require.NoError(t, err)
	defer func() { _ = log.Close() }()
	output := func() string {
		b, err := os.ReadFile(log.Name())
		require.NoError(t, err)
		return string(b)
	}
	cmd := exec.Command(program, "config")
	cmd.Env = append(os.Environ(), "ODIN_HTTP_ADDR="+public, "ODIN_INTERNAL_ADDR="+internal)
	cmd.Stdout, cmd.Stderr = log, log
	require.NoError(t, cmd.Start())
	var ended error
	exited := make(chan struct{})
	go func() {
		ended = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})

	client := &http.Client{Timeout: 10 * time.Second}
	get := func(url, key string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		require.NoError(t, err)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, nil
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return res.StatusCode, b
	}
	require.Eventually(t, func() bool {
		status, _ := get("http://"+internal+"/readyz", "")
		return status == http.StatusOK
	}, time.Minute, 50*time.Millisecond, "not ready:\n%s", output())

	status, _ := get("http://"+internal+"/metrics", "")
	require.Equal(t, http.StatusOK, status)
	status, _ = get("http://"+public+"/metrics", "")
	require.Equal(t, http.StatusNotFound, status, "the public port does not serve /metrics")

	key := testkit.NewIssuer(t, r.cache, clock.System{}).Key(t, "odin.settings.read", "odin.settings.write", "odin.resources.write")
	t.Cleanup(func() { require.NoError(t, r.cache.Del(context.Background(), testkit.KeyEntry(key))) })
	status, body := get("http://"+public+"/odin/v1/settings/odin.brand.name", key)
	require.Equal(t, http.StatusOK, status, "%s\n%s", body, output())
	require.Contains(t, string(body), `"value":"Odin"`)
	// The program's own wiring connects through netguard, which never reaches this machine itself.
	keep(t, r.cache, cache.Key("odin", "resource_test", "object_store"))
	for _, endpoint := range []string{"http://127.0.0.1:9000", "http://localhost:9000"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+public+"/odin/v1/resources/object_store/test",
			strings.NewReader(`{"endpoint":"`+endpoint+`","region":"us-east-1","bucket":"bucket","access_key":"a","secret_key":"program-secret"}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := client.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, "%s", b)
		require.Contains(t, string(b), `"cause":"not_allowed"`)
	}
	testkit.AssertNoSecrets(t, []byte(output()), key, "program-secret")

	// The setup code is one line of the output, and an operator who lost it gets another.
	printed := codeLine.FindAllStringSubmatch(output(), -1)
	require.Len(t, printed, 1, output())
	again := exec.Command(program, "config", "--new-setup-code")
	again.Env = os.Environ()
	second, err := again.Output()
	require.NoError(t, err)
	replaced := codeLine.FindAllStringSubmatch(string(second), -1)
	require.Len(t, replaced, 1, "%s", second)
	require.NotEqual(t, printed[0][1], replaced[0][1])
	reader := install.NewReader(r.cache, clock.System{})
	require.False(t, reader.CheckSetupCode(ctx, printed[0][1]))
	require.True(t, reader.CheckSetupCode(ctx, replaced[0][1]))
	out, err = exec.Command(program, "config", "--new-code").CombinedOutput()
	require.Error(t, err, string(out))

	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	select {
	case <-exited:
	case <-time.After(time.Minute):
		t.Fatalf("the program did not end:\n%s", output())
	}
	require.NoError(t, ended, output())
}
