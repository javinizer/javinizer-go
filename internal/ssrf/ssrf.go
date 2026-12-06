package ssrf

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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
	schemeHTTP           = "http"
	schemeHTTPS          = "https"
)

// ProxyTrustedCIDRsFromEnv parses ProxyTrustedCIDRsEnv into allowed IP networks and any invalid entries.
func ProxyTrustedCIDRsFromEnv() ([]*net.IPNet, []string) {
	return ParseCIDRs(os.Getenv(ProxyTrustedCIDRsEnv))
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
	return checkURL(context.Background(), rawURL)
}

func checkURL(ctx context.Context, rawURL string) error {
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
	_, err = resolvePublicIPs(ctx, host)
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
	return &http.Client{
		Transport:     NewPinnedProxyRoundTripper(transport, nil),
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
	pinnedAddr := net.JoinHostPort(ips[0].String(), port)
	if req.URL.Scheme == schemeHTTPS {
		tr := p.transport.Clone()
		tr.Proxy = nil
		tr.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialHTTPSViaProxy(ctx, p.transport, proxyURL, pinnedAddr, host)
		}
		resp, err := p.roundTrip(tr, req)
		if err != nil {
			tr.CloseIdleConnections()
			return nil, err
		}
		resp.Body = &idleClosingBody{ReadCloser: resp.Body, closeIdle: tr.CloseIdleConnections}
		return resp, nil
	}
	cloned := req.Clone(req.Context())
	if cloned.Host == "" {
		cloned.Host = req.URL.Host
	}
	cloned.URL.Host = pinnedAddr
	return p.roundTrip(p.transport, cloned)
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

func dialHTTPSViaProxy(ctx context.Context, base *http.Transport, proxyURL *url.URL, pinnedTargetAddr, targetHost string) (net.Conn, error) {
	proxyHost := proxyURL.Hostname()
	proxyPort := proxyURL.Port()
	if proxyPort == "" {
		if proxyURL.Scheme == schemeHTTPS {
			proxyPort = "443"
		} else {
			proxyPort = "80"
		}
	}
	dialFn := base.DialContext
	if dialFn == nil {
		dialFn = (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	}
	conn, err := dialFn(ctx, "tcp", net.JoinHostPort(proxyHost, proxyPort))
	if err != nil {
		return nil, err
	}
	handshakeTimeout := base.TLSHandshakeTimeout
	if handshakeTimeout <= 0 {
		handshakeTimeout = 10 * time.Second
	}
	ioCtx, cancelIO := context.WithTimeout(ctx, handshakeTimeout)
	defer cancelIO()
	rawConn := conn
	stopClose := context.AfterFunc(ioCtx, func() {
		_ = rawConn.SetDeadline(time.Now())
		_ = rawConn.Close()
	})
	defer stopClose()

	if proxyURL.Scheme == schemeHTTPS {
		outerConn := tls.Client(conn, cloneTLSConfigForHost(base.TLSClientConfig, proxyHost))
		if err := outerConn.HandshakeContext(ioCtx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = outerConn
	}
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
