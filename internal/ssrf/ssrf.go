package ssrf

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// ProxyTrustedCIDRsEnv is the environment variable listing comma-separated CIDRs/IPs allowed for private proxy hosts.
	ProxyTrustedCIDRsEnv = "JAVINIZER_PROXY_TRUSTED_CIDRS"
	// TrustedMediaCIDRsEnv is the environment variable listing comma-separated CIDRs/IPs allowed for private IPs returned by DNS for claimed scraper media hosts (e.g. TUN/fake-IP VPN pools).
	TrustedMediaCIDRsEnv = "JAVINIZER_TRUSTED_MEDIA_CIDRS"
	schemeHTTP           = "http"
	schemeHTTPS          = "https"
)

// ProxyTrustedCIDRsFromEnv parses ProxyTrustedCIDRsEnv into allowed IP networks and any invalid entries.
func ProxyTrustedCIDRsFromEnv() ([]*net.IPNet, []string) {
	return ParseCIDRs(os.Getenv(ProxyTrustedCIDRsEnv))
}

// TrustedMediaCIDRsFromEnv parses TrustedMediaCIDRsEnv into allowed IP networks and any invalid entries.
func TrustedMediaCIDRsFromEnv() ([]*net.IPNet, []string) {
	return ParseCIDRs(os.Getenv(TrustedMediaCIDRsEnv))
}

var forbiddenConfigMediaCIDRs = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("::ffff:0.0.0.0/104"),
	netip.MustParsePrefix("::ffff:127.0.0.0/104"),
	netip.MustParsePrefix("::ffff:169.254.0.0/112"),
}

// ValidateConfigTrustedMediaCIDRs validates user-configured trusted media CIDRs/IPs,
// rejecting invalid entries and any range overlapping loopback, link-local, or unspecified networks.
func ValidateConfigTrustedMediaCIDRs(entries []string) error {
	for _, raw := range entries {
		token := strings.TrimSpace(raw)
		if token == "" || strings.Contains(token, ",") {
			return fmt.Errorf("invalid CIDR or IP %q", raw)
		}
		cidrs, invalid := ParseCIDRs(token)
		if len(invalid) > 0 || len(cidrs) != 1 {
			return fmt.Errorf("invalid CIDR or IP %q", raw)
		}
		ones, _ := cidrs[0].Mask.Size()
		addr, _ := netip.AddrFromSlice(cidrs[0].IP)
		prefix := netip.PrefixFrom(addr, ones).Masked()
		for _, forbidden := range forbiddenConfigMediaCIDRs {
			if prefix.Addr().Is4() == forbidden.Addr().Is4() && prefix.Overlaps(forbidden) {
				return fmt.Errorf("CIDR or IP %q overlaps forbidden range %s (set %s env var to override)", raw, forbidden, TrustedMediaCIDRsEnv)
			}
		}
	}
	return nil
}

var (
	lookupIPMu sync.RWMutex
	lookupIP   func(context.Context, string) ([]net.IP, error)
)

// setLookupIPForTest overrides the DNS resolver for testing. Returns a cleanup
// function that restores the original resolver.
func setLookupIPForTest(fn func(string) ([]net.IP, error)) func() {
	if fn == nil {
		return setLookupIPContextForTest(nil)
	}
	return setLookupIPContextForTest(func(_ context.Context, host string) ([]net.IP, error) {
		return fn(host)
	})
}

func setLookupIPContextForTest(fn func(context.Context, string) ([]net.IP, error)) func() {
	lookupIPMu.Lock()
	defer lookupIPMu.Unlock()
	original := lookupIP
	lookupIP = fn
	return func() {
		lookupIPMu.Lock()
		defer lookupIPMu.Unlock()
		lookupIP = original
	}
}

func resolvePublicIPs(ctx context.Context, host string) ([]net.IP, error) {
	return resolveAllowedIPs(ctx, host, nil)
}

func resolveAllowedIPs(ctx context.Context, host string, allowedCIDRs []*net.IPNet) ([]net.IP, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lookupIPMu.RLock()
	lookup := lookupIP
	lookupIPMu.RUnlock()
	var ips []net.IP
	var err error
	if lookup != nil {
		ips, err = lookup(ctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	if err != nil {
		return nil, fmt.Errorf("SSRF blocked: failed to resolve hostname %q: %w", host, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("SSRF blocked: empty DNS answer for %q", host)
	}
	for _, ip := range ips {
		if ip.To16() == nil {
			return nil, fmt.Errorf("SSRF blocked: invalid IP for %q", host)
		}
		if isPrivateIP(ip) && !ipInCIDRs(ip, allowedCIDRs) {
			return nil, fmt.Errorf("SSRF blocked: %s resolves to private/internal IP %s", host, ip)
		}
	}
	return ips, nil
}

func ipInCIDRs(ip net.IP, cidrs []*net.IPNet) bool {
	for _, cidr := range cidrs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseCIDRs parses a comma-separated list of CIDR ranges or bare IP addresses.
// Valid entries are returned as IPNet values; invalid entries are returned separately.
func ParseCIDRs(raw string) ([]*net.IPNet, []string) {
	var cidrs []*net.IPNet
	var invalid []string
	for _, entry := range strings.Split(raw, ",") {
		token := strings.TrimSpace(entry)
		if token == "" {
			continue
		}
		if strings.Contains(token, "/") {
			_, network, err := net.ParseCIDR(token)
			if err != nil {
				invalid = append(invalid, token)
				continue
			}
			cidrs = append(cidrs, network)
			continue
		}
		ip := net.ParseIP(token)
		if ip == nil {
			invalid = append(invalid, token)
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			cidrs = append(cidrs, &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)})
		} else {
			cidrs = append(cidrs, &net.IPNet{IP: ip.To16(), Mask: net.CIDRMask(128, 128)})
		}
	}
	return cidrs, invalid
}

func isPrivateIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if ip.IsPrivate() {
		return true
	}
	if ip.IsLinkLocalUnicast() {
		return true
	}
	if ip.IsLinkLocalMulticast() {
		return true
	}
	if ip.IsUnspecified() {
		return true
	}
	return false
}

// CheckURL validates that rawURL uses an http(s) scheme and does not resolve to a private or internal IP address.
func CheckURL(rawURL string) error {
	return checkURLWithAllowedCIDRs(context.Background(), rawURL, nil)
}

// CheckURLWithAllowedCIDRs validates that rawURL uses an http(s) scheme and that any resolved
// private or internal IP addresses fall within allowedCIDRs.
func CheckURLWithAllowedCIDRs(rawURL string, allowedCIDRs []*net.IPNet) error {
	return checkURLWithAllowedCIDRs(context.Background(), rawURL, allowedCIDRs)
}

// CheckProxiedURL validates rawURL statically without local DNS resolution for
// requests forwarded through an explicit proxy that performs remote DNS.
func CheckProxiedURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS {
		return fmt.Errorf("SSRF blocked: non-http(s) scheme %q", parsed.Scheme)
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(parsed.Hostname())), ".")
	if host == "" {
		return fmt.Errorf("SSRF blocked: empty hostname")
	}
	ipHost := host
	if idx := strings.IndexByte(ipHost, '%'); idx >= 0 {
		ipHost = ipHost[:idx]
	}
	if ip := net.ParseIP(ipHost); ip != nil {
		if isPrivateIP(ip) {
			return fmt.Errorf("SSRF blocked: %s is a private/internal IP", host)
		}
		return nil
	}
	if IsLocalHostname(host) {
		return fmt.Errorf("SSRF blocked: local/internal hostname %q", host)
	}
	return nil
}

// IsLocalHostname reports whether host refers to a local or internal domain name.
func IsLocalHostname(host string) bool {
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return clean == "localhost" ||
		strings.HasSuffix(clean, ".localhost") ||
		strings.HasSuffix(clean, ".local") ||
		strings.HasSuffix(clean, ".internal")
}

func checkURL(ctx context.Context, rawURL string) error {
	return checkURLWithAllowedCIDRs(ctx, rawURL, nil)
}

func checkURLWithAllowedCIDRs(ctx context.Context, rawURL string, allowedCIDRs []*net.IPNet) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if parsed.Scheme != schemeHTTP && parsed.Scheme != schemeHTTPS {
		return fmt.Errorf("SSRF blocked: non-http(s) scheme %q", parsed.Scheme)
	}
	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("SSRF blocked: empty hostname")
	}
	if len(allowedCIDRs) == 0 {
		_, err = resolvePublicIPs(ctx, host)
		return err
	}
	_, err = resolveAllowedIPs(ctx, host, allowedCIDRs)
	return err
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if err := checkURL(req.Context(), req.URL.String()); err != nil {
		return fmt.Errorf("SSRF blocked: redirect to private/internal IP: %w", err)
	}
	if len(via) >= 10 {
		return fmt.Errorf("SSRF blocked: too many redirects (>10)")
	}
	return nil
}

// NewSSRFSafeClient returns an HTTP client that blocks requests to private or internal IP addresses.
func NewSSRFSafeClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	wrapTransportWithSSRFCheck(transport, nil, 30*time.Second)

	return NewSSRFSafeClientWithTransport(transport, timeout)
}

// NewSSRFSafeClientWithTransport wraps an already-SSRF-hardened transport with redirect protection
// and pins target IP addresses when forwarding through HTTP(S) proxies.
func NewSSRFSafeClientWithTransport(transport *http.Transport, timeout time.Duration) *http.Client {
	return NewSSRFSafeClientWithRoundTripper(NewPinnedProxyRoundTripper(transport, nil), timeout)
}

// NewSSRFSafeClientWithRoundTripper wraps an SSRF-hardened RoundTripper with redirect protection.
func NewSSRFSafeClientWithRoundTripper(rt http.RoundTripper, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     rt,
		Timeout:       timeout,
		CheckRedirect: checkRedirect,
	}
}

type idleClosingBody struct {
	io.ReadCloser
	closeIdle func()
}

func (b *idleClosingBody) Close() error {
	err := b.ReadCloser.Close()
	b.closeIdle()
	return err
}

type connFirstClosingBody struct {
	io.ReadCloser
	closeConn func()
}

func (b *connFirstClosingBody) Close() error {
	b.closeConn()
	return b.ReadCloser.Close()
}

type pinnedProxyRoundTripper struct {
	transport          *http.Transport
	allowedTargetCIDRs []*net.IPNet
	roundTrip          func(*http.Transport, *http.Request) (*http.Response, error)
}

// NewPinnedProxyRoundTripper wraps transport so HTTP(S) proxy requests validate
// and pin destination IP addresses instead of delegating DNS resolution to the proxy.
func NewPinnedProxyRoundTripper(transport *http.Transport, allowedTargetCIDRs []*net.IPNet) http.RoundTripper {
	if transport == nil || transport.Proxy == nil {
		return transport
	}
	return &pinnedProxyRoundTripper{
		transport:          transport,
		allowedTargetCIDRs: copyCIDRs(allowedTargetCIDRs),
		roundTrip: func(tr *http.Transport, req *http.Request) (*http.Response, error) {
			return tr.RoundTrip(req)
		},
	}
}

func (p *pinnedProxyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyURL, err := p.transport.Proxy(req)
	if err != nil {
		return nil, err
	}
	if proxyURL == nil {
		return p.roundTrip(p.transport, req)
	}
	if !strings.EqualFold(proxyURL.Scheme, schemeHTTP) && !strings.EqualFold(proxyURL.Scheme, schemeHTTPS) {
		return nil, fmt.Errorf("SSRF blocked: unsupported proxy scheme %q", proxyURL.Scheme)
	}
	if req.URL.Scheme != schemeHTTP && req.URL.Scheme != schemeHTTPS {
		return nil, fmt.Errorf("SSRF blocked: non-http(s) scheme %q", req.URL.Scheme)
	}
	host := req.URL.Hostname()
	if host == "" {
		return nil, fmt.Errorf("SSRF blocked: empty hostname")
	}
	ips, err := resolveAllowedIPs(req.Context(), host, p.allowedTargetCIDRs)
	if err != nil {
		return nil, err
	}
	port := req.URL.Port()
	if port == "" {
		if req.URL.Scheme == schemeHTTPS {
			port = "443"
		} else {
			port = "80"
		}
	}
	orderedIPs := interleaveAddressFamilies(ips)
	if req.URL.Scheme == schemeHTTPS {
		tr := p.transport.Clone()
		tr.Proxy = nil
		tr.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialHTTPSViaProxyAddrs(ctx, p.transport, proxyURL, orderedIPs, port, host)
		}
		resp, err := p.roundTrip(tr, req)
		if err != nil {
			tr.CloseIdleConnections()
			return nil, err
		}
		resp.Body = &idleClosingBody{ReadCloser: resp.Body, closeIdle: tr.CloseIdleConnections}
		return resp, nil
	}
	return roundTripHTTPViaProxy(req, p.transport, proxyURL, net.JoinHostPort(orderedIPs[0].String(), port))
}

func interleaveAddressFamilies(ips []net.IP) []net.IP {
	if len(ips) <= 2 {
		return ips
	}
	firstIsV4 := ips[0].To4() != nil
	var primary, secondary []net.IP
	for _, ip := range ips {
		if (ip.To4() != nil) == firstIsV4 {
			primary = append(primary, ip)
		} else {
			secondary = append(secondary, ip)
		}
	}
	if len(secondary) == 0 {
		return ips
	}
	ordered := make([]net.IP, 0, len(ips))
	for i := 0; i < len(primary) || i < len(secondary); i++ {
		if i < len(primary) {
			ordered = append(ordered, primary[i])
		}
		if i < len(secondary) {
			ordered = append(ordered, secondary[i])
		}
	}
	return ordered
}

func dialHTTPSViaProxyAddrs(ctx context.Context, base *http.Transport, proxyURL *url.URL, ips []net.IP, port, targetHost string) (net.Conn, error) {
	var failures []error
	for i, ip := range ips {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attemptCtx := ctx
		cancelAttempt := func() {}
		remaining := len(ips) - i
		if deadline, ok := ctx.Deadline(); ok && remaining > 1 {
			attemptCtx, cancelAttempt = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(remaining))
		}
		conn, err := dialHTTPSViaProxy(attemptCtx, base, proxyURL, net.JoinHostPort(ip.String(), port), targetHost)
		cancelAttempt()
		if err == nil {
			return conn, nil
		}
		failures = append(failures, err)
	}
	return nil, errors.Join(failures...)
}

func cloneTLSConfigForHost(base *tls.Config, serverName string) *tls.Config {
	var cfg *tls.Config
	if base != nil {
		cfg = base.Clone()
	} else {
		cfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	cfg.ServerName = serverName
	return cfg
}

func dialProxyConn(ctx context.Context, base *http.Transport, proxyURL *url.URL) (net.Conn, net.Conn, error) {
	proxyHost := proxyURL.Hostname()
	proxyPort := proxyURL.Port()
	if proxyPort == "" {
		if strings.EqualFold(proxyURL.Scheme, schemeHTTPS) {
			proxyPort = "443"
		} else {
			proxyPort = "80"
		}
	}
	dialFn := base.DialContext
	if dialFn == nil {
		dialFn = (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	}
	rawConn, err := dialFn(ctx, "tcp", net.JoinHostPort(proxyHost, proxyPort))
	if err != nil {
		return nil, nil, err
	}
	conn := rawConn
	if strings.EqualFold(proxyURL.Scheme, schemeHTTPS) {
		handshakeTimeout := base.TLSHandshakeTimeout
		if handshakeTimeout <= 0 {
			handshakeTimeout = 10 * time.Second
		}
		ioCtx, cancelIO := context.WithTimeout(ctx, handshakeTimeout)
		stopClose := context.AfterFunc(ioCtx, func() {
			_ = rawConn.SetDeadline(time.Now())
			_ = rawConn.Close()
		})
		outerConn := tls.Client(rawConn, cloneTLSConfigForHost(base.TLSClientConfig, proxyHost))
		err = outerConn.HandshakeContext(ioCtx)
		stopClose()
		cancelIO()
		if err != nil {
			_ = rawConn.Close()
			return nil, nil, err
		}
		conn = outerConn
	}
	return conn, rawConn, nil
}

func roundTripHTTPViaProxy(req *http.Request, base *http.Transport, proxyURL *url.URL, pinnedAddr string) (*http.Response, error) {
	conn, rawConn, err := dialProxyConn(req.Context(), base, proxyURL)
	if err != nil {
		return nil, err
	}
	stopClose := context.AfterFunc(req.Context(), func() {
		_ = rawConn.SetDeadline(time.Now())
		_ = rawConn.Close()
	})
	proxyReq := req.Clone(req.Context())
	if proxyReq.Host == "" {
		proxyReq.Host = req.URL.Host
	}
	proxyReq.URL.Host = pinnedAddr
	proxyReq.URL.Opaque = proxyReq.URL.Scheme + "://" + pinnedAddr + req.URL.RequestURI()
	proxyReq.URL.RawQuery = ""
	proxyReq.URL.ForceQuery = false
	proxyReq.Close = true
	if proxyURL.User != nil {
		pw, _ := proxyURL.User.Password()
		creds := base64.StdEncoding.EncodeToString([]byte(proxyURL.User.Username() + ":" + pw))
		proxyReq.Header.Set("Proxy-Authorization", "Basic "+creds)
	}
	if err := proxyReq.WriteProxy(conn); err != nil {
		stopClose()
		_ = conn.Close()
		return nil, err
	}
	maxHeaderBytes := base.MaxResponseHeaderBytes
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = 10 << 20
	}
	lr := &io.LimitedReader{R: conn, N: maxHeaderBytes}
	br := bufio.NewReader(lr)
	var resp *http.Response
	for {
		resp, err = http.ReadResponse(br, proxyReq)
		if err != nil {
			stopClose()
			_ = conn.Close()
			if lr.N <= 0 {
				return nil, fmt.Errorf("http: response header exceeded %d bytes", maxHeaderBytes)
			}
			return nil, err
		}
		if resp.StatusCode >= 100 && resp.StatusCode <= 199 && resp.StatusCode != http.StatusSwitchingProtocols {
			_ = resp.Body.Close()
			continue
		}
		break
	}
	lr.N = math.MaxInt64
	resp.Body = &connFirstClosingBody{
		ReadCloser: resp.Body,
		closeConn: func() {
			stopClose()
			_ = conn.Close()
		},
	}
	return resp, nil
}

func dialHTTPSViaProxy(ctx context.Context, base *http.Transport, proxyURL *url.URL, pinnedTargetAddr, targetHost string) (net.Conn, error) {
	conn, rawConn, err := dialProxyConn(ctx, base, proxyURL)
	if err != nil {
		return nil, err
	}
	handshakeTimeout := base.TLSHandshakeTimeout
	if handshakeTimeout <= 0 {
		handshakeTimeout = 10 * time.Second
	}
	ioCtx, cancelIO := context.WithTimeout(ctx, handshakeTimeout)
	defer cancelIO()
	stopClose := context.AfterFunc(ioCtx, func() {
		_ = rawConn.SetDeadline(time.Now())
		_ = rawConn.Close()
	})
	defer stopClose()

	connectReq := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: pinnedTargetAddr},
		Host:   pinnedTargetAddr,
		Header: make(http.Header),
	}
	if proxyURL.User != nil {
		pw, _ := proxyURL.User.Password()
		creds := base64.StdEncoding.EncodeToString([]byte(proxyURL.User.Username() + ":" + pw))
		connectReq.Header.Set("Proxy-Authorization", "Basic "+creds)
	}
	if err := connectReq.Write(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), connectReq)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT %s failed: %s", pinnedTargetAddr, resp.Status)
	}
	innerConn := tls.Client(conn, cloneTLSConfigForHost(base.TLSClientConfig, targetHost))
	if err := innerConn.HandshakeContext(ioCtx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return innerConn, nil
}

// PinnedDialer dials resolved, SSRF-validated IP addresses and implements proxy.Dialer and proxy.ContextDialer.
type PinnedDialer struct {
	dialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewPinnedDialer creates a dialer that validates resolved IPs against public ranges and allowedCIDRs.
func NewPinnedDialer(allowedCIDRs []*net.IPNet, dialTimeout time.Duration) *PinnedDialer {
	if dialTimeout <= 0 {
		dialTimeout = 30 * time.Second
	}
	base := (&net.Dialer{Timeout: dialTimeout}).DialContext
	return &PinnedDialer{
		dialContext: pinnedDialerWithTimeout(base, copyCIDRs(allowedCIDRs), dialTimeout),
	}
}

// DialContext validates and dials addr using ctx.
func (d *PinnedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return d.dialContext(ctx, network, addr)
}

// Dial validates and dials addr using a background context.
func (d *PinnedDialer) Dial(network, addr string) (net.Conn, error) {
	return d.dialContext(context.Background(), network, addr)
}

func copyCIDRs(allowedCIDRs []*net.IPNet) []*net.IPNet {
	var copied []*net.IPNet
	for _, cidr := range allowedCIDRs {
		if cidr != nil {
			copied = append(copied, cidr)
		}
	}
	return copied
}

// WrapTransportWithSSRFCheck wraps the given transport's dialer to block connections to private or internal IP addresses.
func WrapTransportWithSSRFCheck(transport *http.Transport, dialBudget ...time.Duration) *http.Transport {
	return WrapTransportWithAllowedCIDRs(transport, nil, dialBudget...)
}

// WrapTransportWithAllowedCIDRs wraps the given transport's dialer with SSRF protection
// while allowing private or internal IPs that fall within allowedCIDRs.
func WrapTransportWithAllowedCIDRs(transport *http.Transport, allowedCIDRs []*net.IPNet, dialBudget ...time.Duration) *http.Transport {
	var budget time.Duration
	if len(dialBudget) > 0 {
		budget = dialBudget[0]
	}
	return wrapTransportWithSSRFCheck(transport, copyCIDRs(allowedCIDRs), budget)
}

func wrapTransportWithSSRFCheck(transport *http.Transport, allowedCIDRs []*net.IPNet, dialTimeout time.Duration) *http.Transport {
	originalDialContext := transport.DialContext
	if originalDialContext == nil {
		originalDialContext = (&net.Dialer{Timeout: 30 * time.Second}).DialContext
		if dialTimeout <= 0 {
			dialTimeout = 30 * time.Second
		}
	}
	transport.DialContext = pinnedDialerWithTimeout(originalDialContext, allowedCIDRs, dialTimeout)
	//nolint:staticcheck // Inspect the legacy TLS callback to close its HTTPS bypass.
	if transport.DialTLSContext != nil || transport.DialTLS != nil {
		transport.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
			return nil, fmt.Errorf("SSRF blocked: custom TLS dialers cannot preserve validated endpoint and hostname verification")
		}
		transport.DialTLS = nil //nolint:staticcheck // Disable the legacy TLS bypass.
	}
	return transport
}

func pinnedDialerWithTimeout(dial func(context.Context, string, string) (net.Conn, error), allowedCIDRs []*net.IPNet, timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("SSRF blocked: invalid address %q: %w", addr, err)
		}
		n, err := strconv.Atoi(port)
		if host == "" || err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("SSRF blocked: invalid address %q", addr)
		}
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, fmt.Errorf("SSRF blocked: unsupported network %q", network)
		}
		ips, err := resolveAllowedIPs(ctx, host, allowedCIDRs)
		if err != nil {
			return nil, err
		}
		if network == "tcp" {
			ips = interleaveAddressFamilies(ips)
		}
		var failures []error
		for i, ip := range ips {
			if network == "tcp4" && ip.To4() == nil || network == "tcp6" && ip.To4() != nil {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			attemptCtx := ctx
			cancelAttempt := func() {}
			if timeout > 0 {
				remaining := 0
				for _, candidate := range ips[i:] {
					if network == "tcp4" && candidate.To4() == nil || network == "tcp6" && candidate.To4() != nil {
						continue
					}
					remaining++
				}
				if deadline, ok := ctx.Deadline(); ok && remaining > 1 {
					attemptCtx, cancelAttempt = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(remaining))
				}
			}
			conn, err := dial(attemptCtx, network, net.JoinHostPort(ip.String(), port))
			cancelAttempt()
			if err == nil {
				return conn, nil
			}
			failures = append(failures, err)
			if timeout == 0 {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(failures) == 0 {
			return nil, fmt.Errorf("SSRF blocked: no validated addresses for network %q", network)
		}
		return nil, errors.Join(failures...)
	}
}
