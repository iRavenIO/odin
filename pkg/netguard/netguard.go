// Package netguard keeps a request that the installation makes to an address a person typed (a webhook, a store,
// a model provider, an identity provider) from reaching what it must not.
//
// Check judges an address when it is saved or used. Dialer and Client judge the address they really connect to,
// so that a name which resolves differently the second time is still refused. An error is ErrNotAllowed or
// ErrNoAddress (or a context error when time ran out).
package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrNotAllowed is the cause not_allowed: the address may not be reached.
	ErrNotAllowed = errors.New("netguard: not_allowed")
	// ErrNoAddress is the cause no_address: the name does not resolve or nothing listens.
	ErrNoAddress = errors.New("netguard: no_address")
)

// timeLimit bounds a resolution, a connection and a whole request.
const timeLimit = 10 * time.Second

// resolver resolves every name of this package. Tests replace it.
var resolver = net.DefaultResolver

// refused holds what is never reached, whatever allowPrivate says.
var refused = prefixes(
	// IPv4
	"0.0.0.0/8",          // unspecified and "this network"
	"127.0.0.0/8",        // loopback
	"169.254.0.0/16",     // link-local, with the metadata address 169.254.169.254
	"100.100.100.200/32", // metadata of one cloud, inside 100.64/10
	"168.63.129.16/32",   // platform address of one cloud
	"192.0.0.0/24",       // protocol assignments
	"192.0.2.0/24",       // documentation
	"192.88.99.0/24",     // 6to4 relays
	"198.18.0.0/15",      // benchmarking
	"198.51.100.0/24",    // documentation
	"203.0.113.0/24",     // documentation
	"224.0.0.0/4",        // multicast
	"240.0.0.0/4",        // reserved, with the broadcast address
	// IPv6: the metadata addresses, then what is refused inside global unicast
	"fd00:ec2::254/128",
	"fd00:ec2::23/128",
	"2001::/23",     // protocol assignments, with Teredo 2001::/32
	"2001:db8::/32", // documentation
	"2002::/16",     // 6to4
	"3fff::/20",     // documentation
)

// private holds what is reached only with allowPrivate.
var private = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7")

// globalUnicast is the only part of IPv6, besides fc00::/7, that is reached. All else is refused: ::, ::1,
// fe80::/10, fec0::/10, ff00::/8, 64:ff9b::/96, 64:ff9b:1::/48, ::/96 and every unassigned block.
var globalUnicast = netip.MustParsePrefix("2000::/3")

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func within(a netip.Addr, list []netip.Prefix) bool {
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// judge tells whether a may be reached. plain means without TLS, which only a private address may be.
func judge(a netip.Addr, allowPrivate, plain bool) error {
	if !a.IsValid() || a.Zone() != "" {
		return ErrNotAllowed
	}
	a = a.Unmap()
	if within(a, refused) {
		return ErrNotAllowed
	}
	if within(a, private) {
		if !allowPrivate {
			return ErrNotAllowed
		}
		return nil
	}
	if plain || (a.Is6() && !globalUnicast.Contains(a)) {
		return ErrNotAllowed
	}
	return nil
}

// Check tells whether rawURL may be called. It requires https, or http when allowPrivate and the host is private,
// resolves the host and refuses if any of its addresses is refused.
func Check(ctx context.Context, rawURL string, allowPrivate bool) error {
	host, plain, err := parse(rawURL)
	if err != nil {
		return err
	}
	if plain && !allowPrivate {
		return ErrNotAllowed
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return judge(a, allowPrivate, plain)
	}
	limited, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()
	addrs, err := resolver.LookupNetIP(limited, "ip", host)
	if err != nil || len(addrs) == 0 {
		if limited.Err() != nil {
			return limited.Err()
		}
		// The resolver's own error names the host and the name server, so it is not wrapped.
		return ErrNoAddress
	}
	for _, a := range addrs {
		if err := judge(a, allowPrivate, plain); err != nil {
			return err
		}
	}
	return nil
}

// parse takes the host out of an address written in the one plain form that is accepted. Every other form is
// refused, so that no two readers of the address can disagree about where it leads.
func parse(rawURL string) (host string, plain bool, err error) {
	switch {
	case strings.HasPrefix(rawURL, "https://"):
	case strings.HasPrefix(rawURL, "http://"):
		plain = true
	default:
		return "", false, ErrNotAllowed
	}
	if strings.ContainsAny(rawURL, "#\\ ") {
		return "", false, ErrNotAllowed
	}
	u, perr := url.Parse(rawURL)
	if perr != nil || u.Opaque != "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return "", false, ErrNotAllowed
	}
	if p := u.Port(); p != "" {
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 || p[0] == '0' {
			return "", false, ErrNotAllowed
		}
	}
	host = u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		a, perr := netip.ParseAddr(host)
		if perr != nil || !a.Is6() || a.Is4In6() || a.Zone() != "" {
			return "", false, ErrNotAllowed
		}
		return host, plain, nil
	}
	// A colon here is an IPv6 address without brackets.
	if !validName(host) {
		return "", false, ErrNotAllowed
	}
	return host, plain, nil
}

// validName accepts an ASCII host name or an IPv4 address in four decimal parts.
func validName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		// An empty label is a leading, doubled or trailing dot.
		if l == "" || len(l) > 63 {
			return false
		}
		for _, c := range []byte(l) {
			letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
			if !letter && (c < '0' || c > '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	last := strings.ToLower(labels[len(labels)-1])
	if last == "localhost" {
		return false
	}
	// A name that ends in a number is read as an address by some resolvers: one number, octal, hex, parts
	// missing. Only the full decimal form passes.
	if strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		a, err := netip.ParseAddr(host)
		return err == nil && a.Is4()
	}
	return true
}

// Dialer returns a dialer that judges every address it is about to connect to, after the name is resolved.
func Dialer(allowPrivate bool) *net.Dialer { return dialer(allowPrivate, false) }

// PlainDialer is the dialer of a connection that stays without TLS: only a private address may be reached that way.
func PlainDialer(allowPrivate bool) *net.Dialer { return dialer(allowPrivate, true) }

func dialer(allowPrivate, plain bool) *net.Dialer {
	return &net.Dialer{
		Timeout:  timeLimit,
		Resolver: resolver,
		ControlContext: func(_ context.Context, network, address string, _ syscall.RawConn) error {
			if !strings.HasPrefix(network, "tcp") {
				return ErrNotAllowed
			}
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return ErrNotAllowed
			}
			return judge(ap.Addr(), allowPrivate, plain)
		},
	}
}
