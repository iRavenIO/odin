package cache

import (
	"bufio"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/stretchr/testify/require"
)

func TestKey_Prefix(t *testing.T) {
	require.Equal(t, "huginn:cell:usr_1:2026-12-11", Key("huginn", "cell", "usr_1", "2026-12-11"))
}

func TestSlot_TagDecidesThePlace(t *testing.T) {
	a, b := Slot("huginn:usr_1", "cell", "x"), Slot("huginn:usr_1", "hold")
	require.Equal(t, "huginn:{usr_1}:cell:x", a)
	require.Equal(t, SlotTag(a), SlotTag(b))
	require.Panics(t, func() { Slot("huginn") })
	require.Panics(t, func() { Slot("huginn:{a}") })
}

func TestScript_KeysInOneSlot(t *testing.T) {
	require.NoError(t, CheckSlots(nil))
	require.NoError(t, CheckSlots([]string{Slot("huginn:a", "x"), Slot("huginn:a", "y")}))
	require.Error(t, CheckSlots([]string{Slot("huginn:a", "x"), Slot("huginn:b", "x")}))
	require.Error(t, CheckSlots([]string{Key("huginn", "a"), Key("huginn", "b")}))
	require.Error(t, CheckSlots([]string{"huginn:a", "{huginn:a}:b"}), "in one slot only without a prefix")
}

// The README gives the rule to whoever makes the user, so it must be the one that is tested.
func TestRights_AreThoseOfTheREADME(t *testing.T) {
	text, err := os.ReadFile("README.md")
	require.NoError(t, err)
	require.Contains(t, string(text), "\n"+strings.Join(Rights, " ")+"\n")
	for _, r := range Rights {
		require.Regexp(t, `^\+[a-z]+(\|[a-z]+)?$`, r, "only single commands are allowed, and none is taken away")
	}
}

func TestOptions_Addresses(t *testing.T) {
	o, err := options("rediss://u:p@one:7000,two,redis://three:7002")
	require.NoError(t, err)
	require.Equal(t, []string{"one:7000", "two:6379", "three:7002"}, o.Addrs)
	require.Equal(t, "u", o.Username)
	require.NotNil(t, o.TLSConfig)
	for _, bad := range []string{"", "http://one", "one:6379"} {
		_, err := options(bad)
		require.Error(t, err, bad)
	}
}

// answering speaks as much of the protocol as Open needs.
func answering(t *testing.T, address, info string) {
	t.Helper()
	l, err := net.Listen("tcp", address)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				in := bufio.NewReader(conn)
				for {
					line, err := in.ReadString('\n')
					if err != nil {
						return
					}
					n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "*")))
					words := make([]string, n)
					for i := range words {
						_, _ = in.ReadString('\n')
						word, _ := in.ReadString('\n')
						words[i] = strings.ToLower(strings.TrimSpace(word))
					}
					switch {
					case n > 0 && words[0] == "info":
						_, _ = conn.Write([]byte(info))
					case n > 0 && words[0] == "exists":
						_, _ = conn.Write([]byte(":0\r\n"))
					default:
						_, _ = conn.Write([]byte("-ERR unknown command\r\n"))
					}
				}
			}()
		}
	}()
}

func free(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func patient(t *testing.T, d time.Duration) {
	t.Helper()
	was := patience
	patience = d
	t.Cleanup(func() { patience = was })
}

func TestOpen_WaitsForAServerThatIsNotThereYet(t *testing.T) {
	patient(t, 20*time.Second)
	name, err := instance.Parse("north")
	require.NoError(t, err)
	address := free(t)
	opened := make(chan error, 1)
	go func() {
		c, err := Open("redis://"+address, name)
		if err == nil {
			err = c.Close()
		}
		opened <- err
	}()
	time.Sleep(300 * time.Millisecond)
	answering(t, address, "$17\r\ncluster_enabled:0\r\n")
	require.NoError(t, <-opened)
}

func TestOpen_GivesUp(t *testing.T) {
	name, err := instance.Parse("north")
	require.NoError(t, err)

	patient(t, 100*time.Millisecond)
	_, err = Open("redis://"+free(t), name)
	require.True(t, errs.Is(err, "cache_unavailable"), "%v", err)

	// A server that answers with a fault, here a wrong password, is not asked again.
	patient(t, time.Hour)
	address := free(t)
	answering(t, address, "-NOAUTH Authentication required.\r\n")
	_, err = Open("redis://"+address, name)
	require.True(t, errs.Is(err, "cache_unavailable"), "%v", err)
}
