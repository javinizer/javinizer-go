package auth

import (
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Setup initializes single-user credentials.
func (m *AuthManager) Setup(username, password string) error {
	normalizedUsername := strings.TrimSpace(username)
	if normalizedUsername == "" {
		return fmt.Errorf("%w: username is required", ErrInvalidUsername)
	}
	if len(password) < minPasswordLength {
		return fmt.Errorf("%w: password must be at least %d characters", ErrWeakPassword, minPasswordLength)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.credentials != nil {
		return ErrAuthAlreadySet
	}

	params := m.argon2Params
	if params.Memory == 0 {
		params = defaultSetupArgon2Params
	}

	salt, err := m.randomBytes(saltLength)
	if err != nil {
		return fmt.Errorf("failed to generate password salt: %w", err)
	}

	hash := argon2.IDKey([]byte(password), salt, params.Time, params.Memory, params.Threads, params.KeyLen)
	credentials := &storedCredentials{
		Username: normalizedUsername,
		Salt:     salt,
		Hash:     hash,
		Params:   params,
	}

	if err := m.writeCredentialsToDisk(credentials); err != nil {
		return err
	}

	m.credentials = credentials
	m.sessions = make(map[string]sessionRecord)
	if err := m.writePersistentSessionsLocked(); err != nil {
		return err
	}
	m.resetFailedLoginStateLocked()

	return nil
}

// Login validates credentials and returns a new session ID.
func (m *AuthManager) Login(username, password string, rememberMe bool) (string, error) {
	normalizedUsername := strings.TrimSpace(username)

	m.loginMu.Lock()
	defer m.loginMu.Unlock()

	m.mu.Lock()
	if m.credentials == nil {
		m.mu.Unlock()
		return "", ErrAuthNotInitialized
	}

	now := m.nowFn()
	m.pruneExpiredSessionsLocked(now)
	if !m.disableRateLimit && now.Before(m.loginBlockedUntil) {
		m.mu.Unlock()
		return "", ErrLoginRateLimited
	}

	creds := storedCredentials{
		Username: m.credentials.Username,
		Salt:     append([]byte(nil), m.credentials.Salt...),
		Hash:     append([]byte(nil), m.credentials.Hash...),
		Params:   m.credentials.Params,
	}
	verifyFn := m.verifyCredentialsFn
	m.mu.Unlock()

	var valid bool
	if verifyFn != nil {
		valid = verifyFn(&creds, normalizedUsername, password)
	} else {
		valid = verifyCredentials(&creds, normalizedUsername, password)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now = m.nowFn()
	if !m.disableRateLimit && now.Before(m.loginBlockedUntil) {
		return "", ErrLoginRateLimited
	}

	if !valid {
		m.recordFailedLoginLocked(now)
		return "", ErrInvalidCredentials
	}
	m.resetFailedLoginStateLocked()

	sessionID, err := m.newSessionID()
	if err != nil {
		return "", fmt.Errorf("failed to create session: %w", err)
	}

	m.enforceSessionLimitLocked()

	ttl := m.sessionTTL
	if rememberMe {
		ttl = m.persistentSessionTTL
	}

	m.sessions[sessionID] = sessionRecord{
		Username:   creds.Username,
		ExpiresAt:  now.Add(ttl),
		Persistent: rememberMe,
	}

	if rememberMe {
		if err := m.writePersistentSessionsLocked(); err != nil {
			delete(m.sessions, sessionID)
			return "", err
		}
	}

	return sessionID, nil
}

// AuthenticateSession validates a session and returns its username.
func (m *AuthManager) AuthenticateSession(sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", ErrInvalidSession
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.credentials == nil {
		return "", ErrAuthNotInitialized
	}

	session, ok := m.sessions[sessionID]
	if !ok {
		return "", ErrInvalidSession
	}

	now := m.nowFn()
	if now.After(session.ExpiresAt) {
		delete(m.sessions, sessionID)
		if session.Persistent {
			_ = m.writePersistentSessionsLocked()
		}
		return "", ErrInvalidSession
	}

	if session.Username != m.credentials.Username {
		delete(m.sessions, sessionID)
		if session.Persistent {
			_ = m.writePersistentSessionsLocked()
		}
		return "", ErrInvalidSession
	}

	return session.Username, nil
}

// Logout invalidates a session.
func (m *AuthManager) Logout(sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	delete(m.sessions, sessionID)
	if ok && session.Persistent {
		_ = m.writePersistentSessionsLocked()
	}
}

func (m *AuthManager) recordFailedLoginLocked(now time.Time) {
	if m.failedLoginWindowStart.IsZero() || now.Sub(m.failedLoginWindowStart) > failedLoginWindow {
		m.failedLoginWindowStart = now
		m.failedLoginCount = 0
	}

	m.failedLoginCount++
	if m.failedLoginCount >= maxFailedLoginAttempts {
		m.loginBlockedUntil = now.Add(loginLockoutDuration)
		m.failedLoginCount = 0
		m.failedLoginWindowStart = time.Time{}
	}
}

func (m *AuthManager) resetFailedLoginStateLocked() {
	m.failedLoginCount = 0
	m.failedLoginWindowStart = time.Time{}
	m.loginBlockedUntil = time.Time{}
}

func verifyCredentials(creds *storedCredentials, username, password string) bool {
	if creds == nil {
		return false
	}

	passwordHash := argon2.IDKey(
		[]byte(password),
		creds.Salt,
		creds.Params.Time,
		creds.Params.Memory,
		creds.Params.Threads,
		creds.Params.KeyLen,
	)

	usernameMatch := subtle.ConstantTimeCompare([]byte(username), []byte(creds.Username)) == 1
	passwordMatch := subtle.ConstantTimeCompare(passwordHash, creds.Hash) == 1

	return usernameMatch && passwordMatch
}

func (m *AuthManager) pruneExpiredSessionsLocked(now time.Time) {
	for sessionID, session := range m.sessions {
		if now.After(session.ExpiresAt) {
			delete(m.sessions, sessionID)
		}
	}
}

func (m *AuthManager) enforceSessionLimitLocked() {
	for len(m.sessions) >= maxActiveSessions {
		var (
			oldestSessionID string
			oldestExpiry    time.Time
			hasOldest       bool
		)

		for sessionID, session := range m.sessions {
			if !hasOldest || session.ExpiresAt.Before(oldestExpiry) {
				oldestSessionID = sessionID
				oldestExpiry = session.ExpiresAt
				hasOldest = true
			}
		}

		delete(m.sessions, oldestSessionID)
	}
}

func (m *AuthManager) newSessionID() (string, error) {
	raw, err := m.randomBytes(sessionIDBytes)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (m *AuthManager) randomBytes(size int) ([]byte, error) {
	buf := make([]byte, size)
	if _, err := io.ReadFull(m.randReader, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
