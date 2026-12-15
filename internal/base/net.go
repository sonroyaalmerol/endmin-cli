package base

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var ErrBlocked = errors.New("netguard: the address is not allowed")

var (
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	ipv6ToIPv4  = netip.MustParsePrefix("2002::/16")
	blocked     = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("fec0::/10"),
	}
)

type NetPolicy struct {
	Allow []netip.Prefix
}

func ParsePrefix(s string) (netip.Prefix, error) {
	value := strings.TrimSpace(s)
	if value == "" {
		return netip.Prefix{}, fmt.Errorf("netguard: the prefix is empty")
	}
	if a, err := netip.ParseAddr(value); err == nil {
		return netip.PrefixFrom(a, a.BitLen()).Masked(), nil
	}
	p, err := netip.ParsePrefix(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	return p.Masked(), nil
}

func (p NetPolicy) Permit(a netip.Addr) error {
	a = a.Unmap().WithZone("")
	if !a.IsValid() {
		return blockedError(a)
	}
	for _, prefix := range p.Allow {
		if prefix.Contains(a) {
			return nil
		}
	}
	if nat64Prefix.Contains(a) {
		b := a.As16()
		return p.Permit(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	}
	if ipv6ToIPv4.Contains(a) {
		b := a.As16()
		return p.Permit(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return blockedError(a)
	}
	for _, prefix := range blocked {
		if prefix.Contains(a) {
			return blockedError(a)
		}
	}
	return nil
}

func (p NetPolicy) Control(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrBlocked, address)
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrBlocked, host)
	}
	return p.Permit(a)
}

func (p NetPolicy) Client() *http.Client {
	transport, ok := http.DefaultTransport.(*http.Transport)
	var rt *http.Transport
	if ok {
		rt = transport.Clone()
	} else {
		rt = &http.Transport{
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConns:          100,
			ExpectContinueTimeout: time.Second,
		}
	}
	rt.Proxy = nil
	rt.DialContext = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   p.Control,
	}).DialContext
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("%w: redirects are not allowed", ErrBlocked)
		},
	}
}

func (p NetPolicy) CheckURL(ctx context.Context, raw string, r *net.Resolver) error {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		if p.Permit(netip.MustParseAddr("127.0.0.1")) == nil || p.Permit(netip.MustParseAddr("::1")) == nil {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrBlocked, host)
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return p.Permit(a)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resolver := r
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addrs, err := resolver.LookupNetIP(lookupCtx, "ip", host)
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if err := p.Permit(a); err != nil {
			return err
		}
	}
	return nil
}

func blockedError(a netip.Addr) error {
	return fmt.Errorf("%w: %s", ErrBlocked, a)
}

// BridgeNetwork reports the network to dial for a bridge endpoint. Windows uses
// loopback TCP with a host:port endpoint; Unix hosts use a filesystem socket
// unless the endpoint already looks like a host:port pair.
func BridgeNetwork(addr string) string {
	if runtime.GOOS == "windows" {
		return "tcp"
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return "tcp"
	}
	return "unix"
}
