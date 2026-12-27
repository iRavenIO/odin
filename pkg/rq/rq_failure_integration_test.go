//go:build failure

package rq_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// It stops two of three nodes, which every other test needs, so it has a tag of its own (make ftest).
func TestNoLeader_StoreUnavailable(t *testing.T) {
	e := testkit.Stack(t)
	db := e.DB()
	e.Stop("rqlite2")
	e.Stop("rqlite3")
	_, err := db.Exec(context.Background(), rq.Stmt{SQL: "CREATE TABLE IF NOT EXISTS it_never (id TEXT)"})
	require.True(t, errs.Is(err, "store_unavailable"), "%v", err)
}
