package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// FlareSolverr represents the FlareSolverr client
type FlareSolverr struct {
	client       *resty.Client
	baseURL      string
	timeout      time.Duration
	maxRetries   int
	sessionTTL   int
	sessions     sync.Map
	requestProxy *flareSolverrProxy

	persistentSessionMu sync.Mutex
	sessionCreateMu     sync.Mutex
	inFlight            sync.WaitGroup
	persistentSessionID string
	closed              bool
	closeDone           chan struct{}
	closeErr            error
	ownedSessions       map[string]struct{}
}

const maxSessionTrackedURLs = 16

type flareSolverrSession struct {
	mu      sync.RWMutex
	Token   string
	Created time.Time
	URLs    []string
	Cookies []http.Cookie
}

func (s *flareSolverrSession) addURL(targetURL string) {
	s.mu.Lock()
	if len(s.URLs) >= maxSessionTrackedURLs {
		copy(s.URLs, s.URLs[1:])
		s.URLs[len(s.URLs)-1] = targetURL
	} else {
		s.URLs = append(s.URLs, targetURL)
	}
	s.mu.Unlock()
}

func (s *flareSolverrSession) setCookies(cookies []http.Cookie) {
	cp := make([]http.Cookie, len(cookies))
	copy(cp, cookies)
	s.mu.Lock()
	s.Cookies = cp
	s.mu.Unlock()
}

func (s *flareSolverrSession) getCookies() []http.Cookie {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.Cookies) == 0 {
		return nil
	}
	cp := make([]http.Cookie, len(s.Cookies))
	copy(cp, s.Cookies)
	return cp
}

type flareSolverrProxy struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

type flareSolverrRequest struct {
	Cmd               string             `json:"cmd"`
	URL               string             `json:"url"`
	MaxTimeout        int                `json:"maxTimeout"`
	Session           string             `json:"session,omitempty"`
	SessionTTLMinutes int                `json:"session_ttl_minutes,omitempty"`
	Proxy             *flareSolverrProxy `json:"proxy,omitempty"`
}

type flareSolverrResponse struct {
	Status   string `json:"status"`
	Message  string `json:"message"`
	Solution struct {
		Response string `json:"response"`
		Cookies  []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"cookies"`
		UserAgent string `json:"userAgent"`
	} `json:"solution"`
	Session string `json:"session"`
}

type flareSolverrHTTPError struct {
	StatusCode int
}

func (e *flareSolverrHTTPError) Error() string {
	return fmt.Sprintf("FlareSolverr returned status %d", e.StatusCode)
}

const flareSolverrHTTPTimeoutBuffer = 15 * time.Second

func newFlareSolverr(cfg *models.FlareSolverrConfig) (*FlareSolverr, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("FlareSolverr URL is required")
	}

	timeout := time.Duration(cfg.Timeout) * time.Second
	httpTimeout := timeout
	if httpTimeout > 0 {
		httpTimeout += flareSolverrHTTPTimeoutBuffer
	}
	client := NewRestyClientNoProxy(httpTimeout, cfg.MaxRetries)

	return &FlareSolverr{
		client:     client,
		baseURL:    cfg.URL,
		timeout:    timeout,
		maxRetries: cfg.MaxRetries,
		sessionTTL: secondsToMinutes(cfg.SessionTTL),
	}, nil
}

func (fs *FlareSolverr) beginOperation() bool {
	fs.persistentSessionMu.Lock()
	defer fs.persistentSessionMu.Unlock()
	if fs.closed {
		return false
	}
	fs.inFlight.Add(1)
	return true
}

func (fs *FlareSolverr) endOperation() {
	fs.inFlight.Done()
}

// SetTransport replaces the underlying HTTP transport used to talk to FlareSolverr.
func (fs *FlareSolverr) SetTransport(rt http.RoundTripper) {
	fs.persistentSessionMu.Lock()
	defer fs.persistentSessionMu.Unlock()
	if fs.client != nil {
		fs.client.SetTransport(rt)
	}
}

// ResolveURLCtx resolves a URL through FlareSolverr using ctx for cancellation.
func (fs *FlareSolverr) ResolveURLCtx(ctx context.Context, targetURL string) (string, []http.Cookie, error) {
	if !fs.beginOperation() {
		return "", nil, errFlareSolverrClosed
	}
	defer fs.endOperation()

	if err := ctx.Err(); err != nil {
		return "", nil, err
	}

	sessionID, err := fs.getOrCreatePersistentSession(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		logging.Warnf("FlareSolverr: failed to create persistent session, using one-off request: %v", err)
		return fs.resolveURLRequest(ctx, targetURL, "")
	}

	html, cookies, err := fs.resolveURLWithSession(ctx, targetURL, sessionID)
	if err == nil {
		return html, cookies, nil
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	logging.Warnf("FlareSolverr: request with session %s failed, discarding the session: %v", sessionID, err)
	fs.resetPersistentSession(sessionID)
	return "", nil, err
}

func (fs *FlareSolverr) getOrCreatePersistentSession(ctx context.Context) (string, error) {
	fs.persistentSessionMu.Lock()
	if fs.persistentSessionID != "" {
		sessionID := fs.persistentSessionID
		fs.persistentSessionMu.Unlock()
		return sessionID, nil
	}
	fs.persistentSessionMu.Unlock()

	fs.sessionCreateMu.Lock()
	defer fs.sessionCreateMu.Unlock()

	fs.persistentSessionMu.Lock()
	if fs.persistentSessionID != "" {
		sessionID := fs.persistentSessionID
		fs.persistentSessionMu.Unlock()
		return sessionID, nil
	}
	fs.persistentSessionMu.Unlock()

	sessionID, err := fs.createSession(ctx)
	if err != nil {
		return "", err
	}

	fs.persistentSessionMu.Lock()
	fs.persistentSessionID = sessionID
	fs.persistentSessionMu.Unlock()
	return sessionID, nil
}

func (fs *FlareSolverr) resetPersistentSession(sessionID string) {
	if sessionID == "" {
		return
	}

	fs.persistentSessionMu.Lock()
	shouldDestroy := fs.persistentSessionID == sessionID
	if shouldDestroy {
		fs.persistentSessionID = ""
	}
	fs.persistentSessionMu.Unlock()

	if !shouldDestroy {
		return
	}

	if err := fs.destroySession(context.Background(), sessionID); err != nil {
		logging.Debugf("FlareSolverr: session destroy during reset failed for %s: %v", sessionID, err)
	}
}

func (fs *FlareSolverr) resolveURLRequest(ctx context.Context, targetURL, sessionID string) (string, []http.Cookie, error) {
	req := flareSolverrRequest{
		Cmd:        "request.get",
		URL:        targetURL,
		MaxTimeout: int(fs.timeout.Milliseconds()),
	}
	if sessionID != "" {
		req.Session = sessionID
		if fs.sessionTTL > 0 {
			req.SessionTTLMinutes = fs.sessionTTL
		}
	}
	if fs.requestProxy != nil {
		req.Proxy = fs.requestProxy
	}

	var resp flareSolverrResponse
	result, err := fs.client.R().
		SetContext(ctx).
		SetBody(req).
		SetResult(&resp).
		Post(fs.baseURL)

	if result != nil && result.StatusCode() != 0 && result.StatusCode() != http.StatusOK {
		return "", nil, &flareSolverrHTTPError{StatusCode: result.StatusCode()}
	}
	if err != nil {
		return "", nil, fmt.Errorf("FlareSolverr request failed: %w", err)
	}

	if resp.Status != "ok" {
		return "", nil, fmt.Errorf("FlareSolverr error: %s", resp.Message)
	}

	cookies := convertFlareSolverrCookies(resp)

	if sessionID != "" && len(cookies) > 0 {
		if s, ok := fs.sessions.Load(sessionID); ok {
			if session, ok := s.(*flareSolverrSession); ok {
				session.setCookies(cookies)
			}
		}
	}

	return resp.Solution.Response, cookies, nil
}

func (fs *FlareSolverr) createSession(ctx context.Context) (string, error) {
	req := flareSolverrRequest{
		Cmd: "sessions.create",
	}
	if fs.requestProxy != nil {
		req.Proxy = fs.requestProxy
	}

	var resp flareSolverrResponse
	result, err := fs.client.R().
		SetContext(ctx).
		SetBody(req).
		SetResult(&resp).
		Post(fs.baseURL)

	if result != nil && result.StatusCode() != 0 && result.StatusCode() != http.StatusOK {
		return "", fmt.Errorf("failed to create FlareSolverr session: %w", &flareSolverrHTTPError{StatusCode: result.StatusCode()})
	}
	if err != nil {
		return "", fmt.Errorf("failed to create FlareSolverr session: %w", err)
	}

	if resp.Status != "ok" {
		if resp.Message == "" {
			return "", fmt.Errorf("failed to create FlareSolverr session: response did not confirm success")
		}
		return "", fmt.Errorf("failed to create FlareSolverr session: %s", resp.Message)
	}
	if resp.Session == "" {
		return "", fmt.Errorf("failed to create FlareSolverr session: successful response is missing a session ID")
	}

	session := &flareSolverrSession{
		Token:   resp.Session,
		Created: time.Now(),
	}
	fs.sessions.Store(resp.Session, session)
	fs.persistentSessionMu.Lock()
	if fs.ownedSessions == nil {
		fs.ownedSessions = make(map[string]struct{})
	}
	fs.ownedSessions[resp.Session] = struct{}{}
	fs.persistentSessionMu.Unlock()

	return resp.Session, nil
}

func (fs *FlareSolverr) destroySession(ctx context.Context, sessionID string) error {
	req := flareSolverrRequest{
		Cmd:     "sessions.destroy",
		Session: sessionID,
	}

	var resp flareSolverrResponse
	result, err := fs.client.R().
		SetContext(ctx).
		SetBody(req).
		SetResult(&resp).
		Post(fs.baseURL)

	fs.sessions.Delete(sessionID)
	fs.persistentSessionMu.Lock()
	if fs.persistentSessionID == sessionID {
		fs.persistentSessionID = ""
	}
	fs.persistentSessionMu.Unlock()

	if result != nil && result.StatusCode() != 0 && result.StatusCode() != http.StatusOK {
		return fmt.Errorf("failed to destroy FlareSolverr session: %w", &flareSolverrHTTPError{StatusCode: result.StatusCode()})
	}
	if err != nil {
		return fmt.Errorf("failed to destroy FlareSolverr session: %w", err)
	}
	if resp.Status != "ok" {
		return fmt.Errorf("failed to destroy FlareSolverr session: response did not confirm success")
	}

	fs.persistentSessionMu.Lock()
	delete(fs.ownedSessions, sessionID)
	fs.persistentSessionMu.Unlock()
	return nil
}

func (fs *FlareSolverr) resolveURLWithSession(ctx context.Context, targetURL, sessionID string) (string, []http.Cookie, error) {
	html, cookies, err := fs.resolveURLRequest(ctx, targetURL, sessionID)
	if err != nil {
		return "", nil, fmt.Errorf("FlareSolverr request with session failed: %w", err)
	}

	if s, ok := fs.sessions.Load(sessionID); ok {
		if session, ok := s.(*flareSolverrSession); ok {
			session.addURL(targetURL)
			if len(cookies) == 0 && sessionID != "" {
				cookies = session.getCookies()
			}
		}
	}

	return html, cookies, nil
}

var errFlareSolverrClosed = errors.New("FlareSolverr client is closed")

const flareSolverrCleanupTimeout = 5 * time.Second

// Close waits for admitted requests, then destroys only sessions created by this client.
func (fs *FlareSolverr) Close() error {
	fs.persistentSessionMu.Lock()
	if fs.closed {
		done := fs.closeDone
		fs.persistentSessionMu.Unlock()
		<-done
		fs.persistentSessionMu.Lock()
		err := fs.closeErr
		fs.persistentSessionMu.Unlock()
		return err
	}
	fs.closed = true
	done := make(chan struct{})
	fs.closeDone = done
	fs.persistentSessionMu.Unlock()

	defer close(done)

	fs.inFlight.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), flareSolverrCleanupTimeout)
	defer cancel()

	fs.persistentSessionMu.Lock()
	ids := make([]string, 0, len(fs.ownedSessions))
	for id := range fs.ownedSessions {
		ids = append(ids, id)
	}
	fs.persistentSessionMu.Unlock()
	sort.Strings(ids)

	var closeErr error
	for _, id := range ids {
		if err := fs.destroySession(ctx, id); err != nil {
			closeErr = errors.Join(closeErr, err)
		}
	}

	fs.persistentSessionMu.Lock()
	fs.persistentSessionID = ""
	fs.sessions.Clear()
	fs.ownedSessions = nil
	fs.closeErr = closeErr
	client := fs.client
	fs.persistentSessionMu.Unlock()

	if client != nil {
		client.GetClient().CloseIdleConnections()
	}
	return closeErr
}

func buildFlareSolverrRequestProxy(proxyProfile *models.ProxyProfile) *flareSolverrProxy {
	if proxyProfile == nil || proxyProfile.URL == "" {
		return nil
	}

	proxyURL := normalizeProxyURL(proxyProfile.URL)
	username := proxyProfile.Username
	password := proxyProfile.Password

	parsed, err := url.Parse(proxyURL)
	if err == nil {
		if parsed.User != nil {
			if username == "" {
				username = parsed.User.Username()
			}
			if password == "" {
				if p, ok := parsed.User.Password(); ok {
					password = p
				}
			}
			parsed.User = nil
			proxyURL = parsed.String()
		}
	}

	return &flareSolverrProxy{
		URL:      proxyURL,
		Username: username,
		Password: password,
	}
}

func secondsToMinutes(seconds int) int {
	if seconds <= 0 {
		return 0
	}
	return (seconds + 59) / 60
}

func convertFlareSolverrCookies(resp flareSolverrResponse) []http.Cookie {
	cookies := make([]http.Cookie, len(resp.Solution.Cookies))
	for i, c := range resp.Solution.Cookies {
		cookies[i] = http.Cookie{
			Name:  c.Name,
			Value: c.Value,
		}
	}
	return cookies
}
