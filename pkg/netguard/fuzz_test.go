package netguard

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"testing"
)

// forbidden is the second calculation of what may never be allowed, written with net and not with netip.
func forbidden(ip net.IP, allowPrivate, plain bool) bool {
	in := func(list ...string) bool {
		for _, s := range list {
			_, n, err := net.ParseCIDR(s)
			if err != nil {
				panic(err)
			}
			// An IPv4 network holds an IPv4 address only, and the same for IPv6.
			if (len(n.IP) == net.IPv4len) == (ip.To4() != nil) && n.Contains(ip) {
				return true
			}
		}
		return false
	}
	if in("0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32", "192.0.0.0/24",
		"192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"fd00:ec2::254/128", "fd00:ec2::23/128", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20") {
		return true
	}
	if in("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7") {
		return !allowPrivate
	}
	return plain || (ip.To4() == nil && !in("2000::/3"))
}

// Whatever Check allows, as a written address or as the answer for a name, is in no refused range.
func FuzzNetguard(f *testing.F) {
	for _, s := range []string{"8.8.8.8", "127.0.0.1", "[::1]", "[::ffff:10.0.0.1]", "10.0.0.1:80", "2130706433",
		"0x7f.1", "localhost.", "a@8.8.8.8", "[fd00:ec2::254]", "[64:ff9b::a9fe:a9fe]", "[2606:4700::1]:443/x?y"} {
		f.Add(s, []byte{127, 0, 0, 1}, true, false)
	}
	f.Add("8.8.8.8", []byte(net.ParseIP("2002:7f00:1::")), false, true)

	zone := map[string][]netip.Addr{}
	n := fakeNames(f, zone)
	f.Fuzz(func(t *testing.T, written string, raw []byte, allowPrivate, plain bool) {
		ctx := context.Background()
		scheme := "https://"
		if plain {
			scheme = "http://"
		}
		if Check(ctx, scheme+written, allowPrivate) == nil {
			u, err := url.Parse(scheme + written)
			if err != nil {
				t.Fatalf("allowed what cannot be read: %q", written)
			}
			ip := net.ParseIP(u.Hostname())
			if ip == nil || forbidden(ip, allowPrivate, plain) || u.User != nil {
				t.Fatalf("allowed %q (private %v)", written, allowPrivate)
			}
		}
		a, ok := netip.AddrFromSlice(raw)
		if !ok {
			return
		}
		n.mu.Lock()
		zone["fuzz.example"] = []netip.Addr{a}
		n.mu.Unlock()
		if Check(ctx, scheme+"fuzz.example/", allowPrivate) == nil && forbidden(net.IP(raw), allowPrivate, plain) {
			t.Fatalf("allowed a name that answers %s (private %v, plain %v)", a, allowPrivate, plain)
		}
		if Dialer(allowPrivate).ControlContext(ctx, "tcp", netip.AddrPortFrom(a, 443).String(), nil) == nil &&
			forbidden(net.IP(raw), allowPrivate, false) {
			t.Fatalf("connected to %s (private %v)", a, allowPrivate)
		}
	})
}
