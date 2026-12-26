package httpclient

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	hostLabel        = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	escapedSeparator = regexp.MustCompile(`(?i)%(2f|3f|23|25)`)
)

func publicName(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	tld := host[strings.LastIndexByte(host, '.')+1:]
	switch tld {
	case "localhost", "localdomain", "local", "internal", "intranet", "lan", "home", "arpa", "onion", "invalid":
		return false
	}
	return tld[0] >= 'a' && tld[0] <= 'z'
}

// ValidateURL performs no DNS lookup and keeps query order and escaping intact.
func ValidateURL(raw string) (*url.URL, error) {
	return validateURL(raw, false)
}

// ValidateBlogURL принимает только адрес публичной страницы, без маски или параметров.
func ValidateBlogURL(raw string) (*url.URL, error) {
	u, err := ValidateURL(raw)
	if err != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(u.Path, "*") {
		return nil, ErrUnsafe
	}
	return u, nil
}

// ValidateFeedURL разрешает персональные параметры только у самого адреса ленты, не у ссылок из XML.
func ValidateFeedURL(raw string) (*url.URL, error) {
	return validateURL(raw, true)
}

func validateURL(raw string, feed bool) (*url.URL, error) {
	if len(raw) > 8192 || strings.Contains(raw, "#") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return nil, ErrUnsafe
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(decoded) || strings.Contains(decoded, `\`) || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
		return nil, ErrUnsafe
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || strings.ContainsFunc(u.Host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return nil, ErrUnsafe
	}
	u.Host = strings.ToLower(u.Host)
	// EscapedPath may collapse an escaped slash when the raw path also contains non-ASCII text.
	beforeQuery, _, _ := strings.Cut(raw, "?")
	if !publicName(u.Host) || escapedSeparator.MatchString(beforeQuery) || strings.Contains(u.Path, "//") || len(u.String()) > 8192 {
		return nil, ErrUnsafe
	}
	for segment := range strings.SplitSeq(u.Path, "/") {
		if segment == "." || segment == ".." {
			return nil, ErrUnsafe
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, ErrUnsafe
	}
	for key := range query {
		switch strings.ToLower(key) {
		case "password":
			return nil, ErrUnsafe
		case "access_token", "private_token", "auth_token", "oauth_token", "token", "auth", "authorization", "bearer",
			"key", "api_key", "apikey", "api-key", "secret", "signature", "sig", "x-amz-signature", "x-goog-signature":
			if !feed {
				return nil, ErrUnsafe
			}
		}
	}
	return u, nil
}

// Restrict IPv6 to allocated global unicast space and exclude special-purpose blocks.
var globalIPv6 = netip.MustParsePrefix("2000::/3")
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	for _, block := range reserved {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

func dialPublic(ctx context.Context, network, address string,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" || !publicName(host) {
		return nil, ErrUnsafe
	}
	ips, err := lookup(ctx, "ip", host+".")
	if err != nil || len(ips) == 0 {
		return nil, ErrTransport
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, ErrUnsafe
		}
	}
	target := netip.AddrPortFrom(ips[0].Unmap(), 443)
	conn, err := dial(ctx, network, target.String())
	if err != nil {
		return nil, ErrTransport
	}
	peer, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || peer.AddrPort().Addr().Unmap() != target.Addr() || peer.Port != 443 {
		_ = conn.Close()
		return nil, ErrUnsafe
	}
	return conn, nil
}

type idleConn struct {
	net.Conn
	idle time.Duration
}

func (c idleConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.idle)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}
func (c idleConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(c.idle)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func newTransport(request context.Context, idle time.Duration) *http.Transport {
	resolver := net.Resolver{PreferGo: true, StrictErrors: true}
	dialer := net.Dialer{KeepAlive: -1}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Protocols: protocols, DisableKeepAlives: true, DisableCompression: true,
		MaxResponseHeaderBytes: 64 << 10, TLSHandshakeTimeout: 10 * time.Second,
		// net/http detaches dials from request cancellation to enable connection reuse.
		DialContext: func(_ context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(request, 10*time.Second)
			defer cancel()
			conn, err := dialPublic(ctx, network, address, resolver.LookupNetIP, dialer.DialContext)
			if err != nil {
				return nil, err
			}
			context.AfterFunc(request, func() { _ = conn.Close() })
			if idle > 0 {
				return idleConn{conn, idle}, nil
			}
			return conn, nil
		},
	}
}
