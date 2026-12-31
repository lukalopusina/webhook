package webhook

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ErrForbiddenDestination is returned for an endpoint URL or a connection
// whose address is not public.
var ErrForbiddenDestination = errors.New("destination address is not allowed")

// Address ranges a merchant URL must not reach (server-side request
// forgery): this host, private networks, link-local addresses such as the
// cloud metadata service at 169.254.169.254, and special-purpose ranges.
var blockedPrefixes = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",       // "this network"
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, including broadcast
		"64:ff9b::/96",    // NAT64, embeds IPv4 addresses
		"64:ff9b:1::/48",  // local-use NAT64
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4, embeds IPv4 addresses
		"100::/64",        // discard-only
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// PublicAddr reports whether a is a public unicast address.
func PublicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Guard restricts webhook destinations to public addresses. Hosts in the
// allowlist (exact host names or IP literals, such as the merchant simulator
// in the test environment) are exempt.
type Guard struct {
	allowed  map[string]bool
	resolver *net.Resolver
}

// NewGuard returns a guard; allowedHosts is a comma-separated list.
func NewGuard(allowedHosts string) *Guard {
	g := &Guard{allowed: map[string]bool{}, resolver: net.DefaultResolver}
	for _, h := range strings.Split(allowedHosts, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			g.allowed[h] = true
		}
	}
	return g
}

func (g *Guard) isAllowed(host string) bool {
	return g.allowed[strings.ToLower(strings.TrimSuffix(host, "."))]
}

// CheckURL validates an endpoint URL at registration: an absolute http(s)
// URL without credentials whose host resolves only to public addresses.
// Connections are checked again when they are made (DialContext), because
// DNS can change after registration.
func (g *Guard) CheckURL(ctx context.Context, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("url must be an absolute http(s) URL")
	}
	if u.User != nil {
		return nil, errors.New("url must not contain credentials")
	}
	host := u.Hostname()
	if g.isAllowed(host) {
		return u, nil
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if !PublicAddr(a) {
			return nil, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
		}
		return u, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := g.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("cannot resolve host %q", host)
	}
	for _, a := range addrs {
		if !PublicAddr(a) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrForbiddenDestination, host, a.Unmap())
		}
	}
	return u, nil
}

// DialContext dials like net.Dialer, but refuses to connect to an address
// that is not public unless the host is allowlisted. The check runs on the
// resolved address of every connection attempt, so a host that resolves to a
// public address at registration and to a private one later is still refused.
func (g *Guard) DialContext(d *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	guarded := *d
	guarded.Control = func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !PublicAddr(ap.Addr()) {
			return fmt.Errorf("%w: %s", ErrForbiddenDestination, address)
		}
		return nil
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil && g.isAllowed(host) {
			return d.DialContext(ctx, network, addr)
		}
		return guarded.DialContext(ctx, network, addr)
	}
}
