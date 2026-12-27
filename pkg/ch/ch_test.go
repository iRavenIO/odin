package ch

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
)

func TestInsert_RefusesWhatIsNotATable(t *testing.T) {
	c, err := Open(Config{Address: "127.0.0.1:1"})
	require.NoError(t, err)
	require.Error(t, c.Insert(context.Background(), "a; DROP TABLE b", [][]any{{1}}))
	require.NoError(t, c.Insert(context.Background(), "a", nil))
}

func TestFault_StoreThatDoesNotAnswer(t *testing.T) {
	c, err := Open(Config{Address: "127.0.0.1:1"})
	require.NoError(t, err)
	require.True(t, errs.Is(c.Ping(context.Background()), "store_unavailable"))
	refused := &clickhouse.Exception{Code: 60}
	require.Equal(t, error(refused), fault(refused))
}

// With a dial function of the caller the library puts no TLS on the connection, so this package does.
func TestOpen_DialFunctionKeepsTLS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	near, far := net.Pipe()
	defer func() { _ = far.Close() }()
	first := make(chan byte, 1)
	go func() {
		b := make([]byte, 4096)
		n, _ := far.Read(b)
		if n > 0 {
			first <- b[0]
		}
		_ = far.Close()
	}()
	c, err := Open(Config{Address: "store.example:9440", Password: "p", TLS: true,
		Dial: func(context.Context, string, string) (net.Conn, error) { return near, nil }})
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	require.Error(t, c.Ping(ctx))
	select {
	case b := <-first:
		require.Equal(t, byte(0x16), b, "the first byte is not that of a TLS handshake")
	case <-ctx.Done():
		t.Fatal("nothing was sent")
	}
}

func TestInsertInto_RefusesBeforeItAsksTheStore(t *testing.T) {
	c := &Conn{}
	ctx := context.Background()
	row := [][]any{{1, "a"}}
	require.Error(t, c.InsertInto(ctx, "a b", []string{"n", "s"}, row))
	for _, bad := range [][]string{nil, {}, {"n", "n"}, {"n; DROP"}, {"N", "s"}, {"", "s"}} {
		require.Error(t, c.InsertInto(ctx, "a.b", bad, row), bad)
	}
	require.Error(t, c.InsertInto(ctx, "a.b", []string{"n", "s"}, [][]any{{1}}))
	require.NoError(t, c.InsertInto(ctx, "a.b", []string{"n", "s"}, nil))
}
