package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The image is not built here. This holds its definition to what an installation relies on.
func TestImage_NoShellNotRootAndPinned(t *testing.T) {
	b, err := os.ReadFile("../../Dockerfile")
	require.NoError(t, err)
	stages := regexp.MustCompile(`(?m)^FROM `).Split(string(b), -1)
	require.Len(t, stages, 3, "one stage builds and one is the image")
	build, image := stages[1], stages[2]

	require.True(t, strings.HasPrefix(image, "scratch\n"), "the image has no system and no shell")
	require.NotContains(t, image, "\nRUN ")
	require.Regexp(t, `(?m)^USER [1-9]\d*:[1-9]\d*$`, image, "a number, so that a cluster can see that it is not root")
	require.Regexp(t, `(?m)^ENTRYPOINT \["/odin"\]$`, image)
	require.Contains(t, image, "/etc/ssl/certs/ca-certificates.crt")

	require.Regexp(t, `golang:[\d.]+-alpine@sha256:[0-9a-f]{64} AS`, build, "the tools are pinned")
	require.Contains(t, build, "CGO_ENABLED=0", "the image has no library to load")
	require.Contains(t, build, "GOARCH=${TARGETARCH}")
	mod, err := os.ReadFile("../../go.mod")
	require.NoError(t, err)
	wanted := regexp.MustCompile(`(?m)^go (\d+\.\d+)`).FindStringSubmatch(string(mod))[1]
	require.Contains(t, build, "golang:"+wanted+".", "the tools are of the release go.mod names")
	require.NotRegexp(t, `(?i)(password|token|secret)=`, string(b))
}
