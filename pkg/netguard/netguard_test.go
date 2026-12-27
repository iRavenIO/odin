package netguard

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// names is a name server inside the test: no question leaves the process.
type names struct {
	mu    sync.Mutex
	zone  map[string][]netip.Addr
	later map[string][]netip.Addr // the answer from the second question of a type on
	asked map[string]int
}

func fakeNames(t testing.TB, zone map[string][]netip.Addr) *names {
	n := &names{zone: zone, later: map[string][]netip.Addr{}, asked: map[string]int{}}
	old := resolver
	resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go n.serve(server)
		return client, nil
	}}
	t.Cleanup(func() { resolver = old })
	return n
}

// serve answers questions in the TCP form of the protocol.
func (n *names) serve(c net.Conn) {
	defer c.Close()
	for {
		var size [2]byte
		if _, err := io.ReadFull(c, size[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		i, labels := 12, []string{}
		for q[i] != 0 {
			labels = append(labels, string(q[i+1:i+1+int(q[i])]))
			i += 1 + int(q[i])
		}
		qtype := binary.BigEndian.Uint16(q[i+1:])
		name := strings.ToLower(strings.Join(labels, "."))

		n.mu.Lock()
		addrs, known := n.zone[name]
		key := name + "/" + string(rune(qtype))
		if l, ok := n.later[name]; ok && n.asked[key] > 0 {
			addrs = l
		}
		n.asked[key]++
		n.mu.Unlock()

		out := []byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}
		if !known {
			out[3] = 0x83 // no such name
		}
		out = append(out, q[12:i+5]...)
		for _, a := range addrs {
			if (qtype == 1 && a.Is4()) || (qtype == 28 && a.Is6()) {
				raw := a.AsSlice()
				out = append(out, 0xc0, 0x0c, 0, byte(qtype), 0, 1, 0, 0, 0, 0, 0, byte(len(raw)))
				out = append(out, raw...)
				out[7]++
			}
		}
		binary.BigEndian.PutUint16(size[:], uint16(len(out)))
		if _, err := c.Write(append(size[:], out...)); err != nil {
			return
		}
	}
}

func addrs(list ...string) (out []netip.Addr) {
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func literal(scheme string, a netip.Addr) string {
	h := a.String()
	if a.Is6() {
		h = "[" + h + "]"
	}
	return scheme + "://" + h + "/hook"
}

// connect asks the dialer's hook about an address, without connecting.
func connect(d *net.Dialer, a string) error {
	network := "tcp4"
	if netip.MustParseAddr(a).Is6() {
		network = "tcp6"
	}
	return d.ControlContext(context.Background(), network, net.JoinHostPort(a, "443"), syscall.RawConn(nil))
}

// never asserts that both ends of a range are refused, at the check and at the connection, whatever
// allowPrivate says, and that the neighbours outside are allowed.
func never(t *testing.T, ends, neighbours []string) {
	t.Helper()
	fakeNames(t, nil)
	for _, allow := range []bool{false, true} {
		for _, s := range ends {
			a := netip.MustParseAddr(s)
			require.ErrorIs(t, Check(context.Background(), literal("https", a), allow), ErrNotAllowed, "%s %v", s, allow)
			require.ErrorIs(t, connect(Dialer(allow), s), ErrNotAllowed, "%s %v", s, allow)
		}
		for _, s := range neighbours {
			a := netip.MustParseAddr(s)
			// A neighbour may itself be private; then it is allowed with allowPrivate only.
			if within(a, private) && !allow {
				continue
			}
			require.NoError(t, Check(context.Background(), literal("https", a), allow), "%s %v", s, allow)
			require.NoError(t, connect(Dialer(allow), s), "%s %v", s, allow)
		}
	}
}

type list = []string

func TestNetguard_Unspecified4(t *testing.T) {
	never(t, list{"0.0.0.0", "0.255.255.255"}, list{"1.0.0.0"})
}
func TestNetguard_Loopback4(t *testing.T) {
	never(t, list{"127.0.0.0", "127.255.255.255"}, list{"126.255.255.255", "128.0.0.0"})
}
func TestNetguard_LinkLocal4(t *testing.T) {
	never(t, list{"169.254.0.0", "169.254.255.255"}, list{"169.253.255.255", "169.255.0.0"})
}
func TestNetguard_Metadata(t *testing.T) {
	never(t, list{"169.254.169.254", "fd00:ec2::254", "fd00:ec2::23", "100.100.100.200", "168.63.129.16"},
		list{"fd00:ec2::253", "fd00:ec2::255", "fd00:ec2::22", "fd00:ec2::24", "100.100.100.199", "100.100.100.201", "168.63.129.15", "168.63.129.17"})
}
func TestNetguard_ProtocolAssignments4(t *testing.T) {
	never(t, list{"192.0.0.0", "192.0.0.255"}, list{"191.255.255.255", "192.0.1.0"})
}
func TestNetguard_Documentation4(t *testing.T) {
	never(t, list{"192.0.2.0", "192.0.2.255", "198.51.100.0", "198.51.100.255", "203.0.113.0", "203.0.113.255"},
		list{"192.0.1.255", "192.0.3.0", "198.51.99.255", "198.51.101.0", "203.0.112.255", "203.0.114.0"})
}
func TestNetguard_Relay6to4(t *testing.T) {
	never(t, list{"192.88.99.0", "192.88.99.255"}, list{"192.88.98.255", "192.88.100.0"})
}
func TestNetguard_Benchmarking4(t *testing.T) {
	never(t, list{"198.18.0.0", "198.19.255.255"}, list{"198.17.255.255", "198.20.0.0"})
}
func TestNetguard_Multicast4(t *testing.T) {
	never(t, list{"224.0.0.0", "239.255.255.255"}, list{"223.255.255.255"})
}
func TestNetguard_ReservedAndBroadcast4(t *testing.T) {
	never(t, list{"240.0.0.0", "255.255.255.254", "255.255.255.255"}, list{"223.255.255.255"})
}

// Below global unicast lie ::, ::1, the IPv4 forms and NAT64; above it link-local, site-local and multicast.
func TestNetguard_OutsideGlobalUnicast6(t *testing.T) {
	never(t, list{"::", "::1", "::7f00:1", "100::", "1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "4000::",
		"fbff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fe00::"}, list{"2000::", "3ffe::1", "fc00::", "fdff::1"})
}
func TestNetguard_LinkLocal6(t *testing.T) {
	never(t, list{"fe80::", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fec0::"}, nil)
}
func TestNetguard_Multicast6(t *testing.T) {
	never(t, list{"ff00::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"}, nil)
}
func TestNetguard_NAT64(t *testing.T) {
	never(t, list{"64:ff9b::", "64:ff9b::7f00:1", "64:ff9b::ffff:ffff", "64:ff9b:1::", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff"}, nil)
}
func TestNetguard_ProtocolAssignments6AndTeredo(t *testing.T) {
	never(t, list{"2001::", "2001::ffff:ffff", "2001:1ff:ffff:ffff:ffff:ffff:ffff:ffff"},
		list{"2000:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "2001:200::"})
}
func TestNetguard_Documentation6(t *testing.T) {
	never(t, list{"2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", "3fff::", "3fff:fff:ffff:ffff:ffff:ffff:ffff:ffff"},
		list{"2001:db7:ffff:ffff:ffff:ffff:ffff:ffff", "2001:db9::", "3ffe:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "3fff:1000::"})
}
func TestNetguard_6to4(t *testing.T) {
	never(t, list{"2002::", "2002:7f00:1::", "2002:ffff:ffff:ffff:ffff:ffff:ffff:ffff"},
		list{"2001:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "2003::"})
}

func TestNetguard_PrivateRanges(t *testing.T) {
	fakeNames(t, nil)
	ends := list{"10.0.0.0", "10.255.255.255", "172.16.0.0", "172.31.255.255", "192.168.0.0", "192.168.255.255",
		"100.64.0.0", "100.127.255.255", "fc00::", "fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"}
	neighbours := list{"9.255.255.255", "11.0.0.0", "172.15.255.255", "172.32.0.0", "192.167.255.255", "192.169.0.0",
		"100.63.255.255", "100.128.0.0"}
	ctx := context.Background()
	for _, s := range ends {
		u := literal("https", netip.MustParseAddr(s))
		require.ErrorIs(t, Check(ctx, u, false), ErrNotAllowed, s)
		require.ErrorIs(t, connect(Dialer(false), s), ErrNotAllowed, s)
		require.NoError(t, Check(ctx, u, true), s)
		require.NoError(t, connect(Dialer(true), s), s)
	}
	for _, s := range neighbours {
		require.NoError(t, Check(ctx, literal("https", netip.MustParseAddr(s)), false), s)
		require.NoError(t, connect(Dialer(false), s), s)
	}
}

func TestNetguard_HTTPOnlyToPrivate(t *testing.T) {
	fakeNames(t, map[string][]netip.Addr{
		"public.example":  addrs("8.8.8.8"),
		"private.example": addrs("10.1.2.3", "fd12::1"),
		"mixed.example":   addrs("10.1.2.3", "8.8.8.8"),
	})
	ctx := context.Background()
	require.NoError(t, Check(ctx, "http://private.example/x", true))
	require.ErrorIs(t, Check(ctx, "http://private.example/x", false), ErrNotAllowed)
	require.ErrorIs(t, Check(ctx, "http://public.example/x", true), ErrNotAllowed)
	require.ErrorIs(t, Check(ctx, "http://public.example/x", false), ErrNotAllowed)
	require.ErrorIs(t, Check(ctx, "http://mixed.example/x", true), ErrNotAllowed)
	require.NoError(t, Check(ctx, "https://mixed.example/x", true))

	// The client holds to the same rule at the connection; neither request leaves the process.
	_, err := Client(true).Get("http://public.example/x")
	require.ErrorIs(t, err, ErrNotAllowed)
	_, err = Client(false).Get("http://private.example/x")
	require.ErrorIs(t, err, ErrNotAllowed)
}

func TestNetguard_SeveralAddressesOneRefused(t *testing.T) {
	fakeNames(t, map[string][]netip.Addr{
		"four.example": addrs("8.8.8.8", "127.0.0.1"),
		"six.example":  addrs("8.8.8.8", "::1"),
		"good.example": addrs("8.8.8.8", "2606:4700::1111"),
		"priv.example": addrs("8.8.8.8", "10.0.0.1"),
		"meta.example": addrs("fd00:ec2::254"),
		"map.example":  addrs("::ffff:127.0.0.1"),
	})
	ctx := context.Background()
	for _, h := range (list{"four", "six", "meta", "map"}) {
		require.ErrorIs(t, Check(ctx, "https://"+h+".example/", true), ErrNotAllowed, h)
	}
	require.NoError(t, Check(ctx, "https://good.example/", false))
	require.ErrorIs(t, Check(ctx, "https://priv.example/", false), ErrNotAllowed)
	require.NoError(t, Check(ctx, "https://priv.example/", true))
}

func TestNetguard_EveryAddressTriedIsJudged(t *testing.T) {
	fakeNames(t, map[string][]netip.Addr{"both.example": addrs("127.0.0.1", "::1")})
	d := Dialer(true)
	hook := d.ControlContext
	var mu sync.Mutex
	tried := map[string]error{}
	d.ControlContext = func(ctx context.Context, network, address string, c syscall.RawConn) error {
		err := hook(ctx, network, address, c)
		mu.Lock()
		defer mu.Unlock()
		tried[address] = err
		return err
	}
	_, err := d.DialContext(context.Background(), "tcp", "both.example:9")
	require.ErrorIs(t, err, ErrNotAllowed)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, map[string]error{"127.0.0.1:9": ErrNotAllowed, "[::1]:9": ErrNotAllowed}, tried)
}

func TestNetguard_OnlyTCP(t *testing.T) {
	d := Dialer(true)
	require.ErrorIs(t, d.ControlContext(context.Background(), "udp4", "8.8.8.8:53", nil), ErrNotAllowed)
	require.ErrorIs(t, d.ControlContext(context.Background(), "unix", "/var/run/x.sock", nil), ErrNotAllowed)
	require.ErrorIs(t, d.ControlContext(context.Background(), "tcp6", "[2606:4700::1%en0]:443", nil), ErrNotAllowed)
}

// listen opens a loopback port and counts who reaches it.
func listen(t *testing.T) (port string, reached func() bool) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	got := make(chan struct{}, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			got <- struct{}{}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	_, port, err = net.SplitHostPort(l.Addr().String())
	require.NoError(t, err)
	return port, func() bool {
		select {
		case <-got:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
}

func TestNetguard_RebindRefusedAtDial(t *testing.T) {
	port, reached := listen(t)
	n := fakeNames(t, map[string][]netip.Addr{"rebind.example": addrs("8.8.8.8")})
	n.later["rebind.example"] = addrs("127.0.0.1")
	u := "https://rebind.example:" + port + "/hook?token=s3cret"

	require.NoError(t, Check(context.Background(), u, true), "the check sees a public address")
	_, err := Client(true).Get(u)
	require.ErrorIs(t, err, ErrNotAllowed)
	require.False(t, reached(), "a connection reached the loopback address")

	inner := errors.Unwrap(err).Error()
	require.NotContains(t, inner, "127.0.0.1")
	require.NotContains(t, inner, "s3cret")
}

func TestNetguard_ErrorsTellTheCauseOnly(t *testing.T) {
	fakeNames(t, map[string][]netip.Addr{"in.example": addrs("127.0.0.1"), "empty.example": nil})
	ctx := context.Background()
	for u, want := range map[string]error{
		"https://in.example/?token=s3cret":      ErrNotAllowed,
		"https://nowhere.example/?token=s3cret": ErrNoAddress,
		"https://empty.example/?token=s3cret":   ErrNoAddress,
		"https://u:s3cret@in.example/":          ErrNotAllowed,
		"https://in.example/%zz?token=s3cret":   ErrNotAllowed,
	} {
		err := Check(ctx, u, true)
		require.ErrorIs(t, err, want, u)
		require.Equal(t, want.Error(), err.Error(), u)
	}
	_, err := Client(true).Get("https://nowhere.example/")
	require.ErrorIs(t, err, ErrNoAddress)
	require.Equal(t, ErrNoAddress, errors.Unwrap(err))

	done, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, Check(done, "https://in.example/", true), context.Canceled)
}

func TestNetguard_CleanedErrors(t *testing.T) {
	at := &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 1}
	for in, want := range map[error]error{
		&net.OpError{Op: "dial", Addr: at, Err: syscall.ECONNREFUSED}:  ErrNoAddress,
		&net.OpError{Op: "dial", Addr: at, Err: ErrNotAllowed}:         ErrNotAllowed,
		&net.OpError{Op: "read", Addr: at, Err: syscall.ECONNRESET}:    errFailed,
		&net.OpError{Op: "read", Addr: at, Err: &timeout{}}:            context.DeadlineExceeded,
		&url.Error{Op: "Get", URL: "x", Err: context.Canceled}:         context.Canceled,
		&net.DNSError{Name: "a", Server: "10.9.8.7", IsNotFound: true}: ErrNoAddress,
	} {
		require.Equal(t, want, clean(in), in.Error())
	}
}

type timeout struct{}

func (*timeout) Error() string   { return "late" }
func (*timeout) Timeout() bool   { return true }
func (*timeout) Temporary() bool { return true }

// to returns a dial function that reaches the test server, whatever was asked, and notes what was asked.
func to(s *httptest.Server, asked *[]string) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		*asked = append(*asked, address)
		var d net.Dialer
		return d.DialContext(ctx, network, s.Listener.Addr().String())
	}
}

func TestNetguard_NoRedirects(t *testing.T) {
	var paths []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		http.Redirect(w, r, "http://127.0.0.1/next", http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	var asked []string
	res, err := newClient(to(s, &asked), to(s, &asked)).Post("http://hook.example/first", "text/plain", strings.NewReader("x"))
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusTemporaryRedirect, res.StatusCode)
	require.Equal(t, []string{"/first"}, paths)
	require.Equal(t, []string{"hook.example:80"}, asked)
}

func TestNetguard_ProxyIgnored(t *testing.T) {
	for _, k := range (list{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY"}) {
		t.Setenv(k, "http://proxy.example:3128")
	}
	t.Setenv("NO_PROXY", "")
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer s.Close()
	var asked []string
	c := newClient(to(s, &asked), to(s, &asked))
	res, err := c.Get("http://hook.example/")
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	_, err = c.Get("https://hook.example/") // the test server speaks no TLS
	require.Error(t, err)
	require.Equal(t, []string{"hook.example:80", "hook.example:443"}, asked)
	g := Client(true).Transport.(*guarded)
	require.Nil(t, g.secure.Proxy)
	require.Nil(t, g.plain.Proxy)
}

func TestNetguard_ClientLimits(t *testing.T) {
	c := Client(false)
	require.Equal(t, 10*time.Second, c.Timeout)
	g := c.Transport.(*guarded)
	for _, tr := range []*http.Transport{g.secure, g.plain} {
		require.True(t, tr.DisableKeepAlives)
		require.Equal(t, 10*time.Second, tr.ResponseHeaderTimeout)
		require.EqualValues(t, 64<<10, tr.MaxResponseHeaderBytes)
	}
	require.Equal(t, 10*time.Second, Dialer(false).Timeout)
}

// refusedForms asserts that the check refuses each form, though the fake name server would answer a public
// address for the name in it.
func refusedForms(t *testing.T, forms ...string) {
	t.Helper()
	public := addrs("8.8.8.8")
	zone := map[string][]netip.Addr{}
	for _, f := range forms {
		if u, err := url.Parse(f); err == nil && u.Hostname() != "" {
			zone[strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))] = public
		}
	}
	fakeNames(t, zone)
	for _, f := range forms {
		require.ErrorIs(t, Check(context.Background(), f, true), ErrNotAllowed, "%q", f)
		_, plain, err := parse(f)
		require.Error(t, err, "%q %v", f, plain)
	}
}

func TestNetguard_MappedIPv4(t *testing.T) {
	refusedForms(t, "https://[::ffff:127.0.0.1]/", "https://[::ffff:7f00:1]/", "https://[::ffff:8.8.8.8]/", "https://[0:0:0:0:0:ffff:a00:1]/")
	require.ErrorIs(t, connect(Dialer(true), "::ffff:127.0.0.1"), ErrNotAllowed)
	require.ErrorIs(t, connect(Dialer(false), "::ffff:10.0.0.1"), ErrNotAllowed)
}

func TestNetguard_Zone(t *testing.T) {
	refusedForms(t, "https://[fe80::1%25en0]/", "https://[2606:4700::1%25en0]/", "https://[fd00::1%25lo0]/")
	require.ErrorIs(t, judge(netip.MustParseAddr("fd00::1%en0"), true, false), ErrNotAllowed)
}

func TestNetguard_NumberForms(t *testing.T) {
	refusedForms(t, "https://2130706433/", "https://0x7f000001/", "https://0X7F.0.0.1/", "https://0177.0.0.1/",
		"https://127.1/", "https://127.0.1/", "https://0/", "https://8.8.8.08/", "https://1.2.3.4.5/",
		"https://8.8.8.0x8/", "https://134744072/", "https://name.123/")
}

func TestNetguard_DotsAndLocalhost(t *testing.T) {
	refusedForms(t, "https://hook.example./", "https://.hook.example/", "https://hook..example/", "https://127.0.0.1./",
		"https://localhost/", "https://LocalHost/", "https://localhost./", "https://a.localhost/", "https://a.b.LOCALHOST:8/")
}

func TestNetguard_WrittenForm(t *testing.T) {
	refusedForms(t, "", "https://", "https:///x", "https://:443/", "https:/hook.example", "https:hook.example",
		"//hook.example/", "hook.example", "ftp://hook.example/", "file:///etc/hosts", "gopher://hook.example/",
		"HTTPS://hook.example/", "Http://hook.example/", " https://hook.example/", "https://hook.example/ x",
		"https://user@hook.example/", "https://user:pw@hook.example/", "https://@hook.example/",
		"https://8.8.8.8@hook.example/", "https://hook.example\\@10.0.0.1/", "https://hook.example#@10.0.0.1/",
		"https://hook.example:0/", "https://hook.example:65536/", "https://hook.example:/", "https://hook.example:0443/",
		"https://hook.example:-1/", "https://hook.example:a/", "https://::1/", "https://[8.8.8.8]/", "https://[hook.example]/",
		"https://[::1", "https://ho%6fk.example/", "https://hook%2eexample/", "https://ｌocalhost/",
		"https://bücher.example/", "https://пример.example/", "https://①②⑦.0.0.1/", "https://127。0。0。1/",
		"https://hook.example\n/", "https://*.example/", "https://"+strings.Repeat("a", 64)+".example/",
		"https://"+strings.Repeat("a.", 127)+"example/")
}

func TestNetguard_AcceptedForms(t *testing.T) {
	fakeNames(t, map[string][]netip.Addr{
		"hook.example": addrs("8.8.8.8"), "xn--bcher-kva.example": addrs("8.8.8.8"), "my_store": addrs("10.0.0.5"),
	})
	for _, u := range (list{"https://hook.example", "https://HOOK.example:65535/a?b=c", "https://hook.example:1/",
		"https://xn--bcher-kva.example/", "https://my_store:9000/", "https://[2606:4700::1111]:8443/"}) {
		require.NoError(t, Check(context.Background(), u, true), u)
	}
}

// A connection that stays without TLS goes to a private address only. Nothing is sent: the dialer refuses first.
func TestNetguard_PlainDialerRefusesPublic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := PlainDialer(true).DialContext(ctx, "tcp", "8.8.8.8:9")
	require.ErrorIs(t, err, ErrNotAllowed)
}
