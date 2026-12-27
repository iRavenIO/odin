//go:build integration

package config_test

import (
	"context"
	"testing"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/settings"
	"github.com/stretchr/testify/require"
)

func TestPut_AllowPrivateReachesTheProductsThatNeedTheNetwork(t *testing.T) {
	w, ctx := newWeb(t), context.Background()
	needs := w.product(t)
	require.NoError(t, w.svc.Declare(ctx, domain.Declaration{Product: needs, Release: "1.0.0", Resources: []string{"network"},
		Settings: []domain.Def{def(needs+".a", "number", "1")}}))

	held := func() string {
		e, _ := w.entry(t, needs)
		return string(e.Values[settings.AllowPrivate].Value)
	}
	require.Equal(t, "true", held())
	// huginn, as newWeb declares it, needs mail and not the network.
	other, without := w.entry(t, "huginn")
	require.NotContains(t, other.Values, settings.AllowPrivate)

	a := w.put(t, w.owner, settings.AllowPrivate, "false", 0)
	require.Equal(t, 200, a.Status, a.Body)
	require.Equal(t, "false", held())
	_, after := w.entry(t, "huginn")
	require.Equal(t, without, after, "a product without the need keeps its bytes")

	a = w.del(t, w.owner, settings.AllowPrivate, 1)
	require.Equal(t, 200, a.Status, a.Body)
	require.Equal(t, "true", held())
}

func TestResources_NetworkIsNotOne(t *testing.T) {
	o := newOutside(t)
	listed := o.call(t, o.owner, "GET", "/odin/v1/resources", "")
	require.Equal(t, 200, listed.Status, listed.Body)
	require.NotContains(t, listed.Body, "network")
}
