package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

type verificationToken struct {
	Token      string    `json:"token"`
	Scope      string    `json:"scope"`
	ConfigHash string    `json:"config_hash"`
	ExpiresAt  time.Time `json:"expires_at"`
	CreatedAt  time.Time `json:"created_at"`
}

const tokenValidityDuration = 5 * time.Minute

// TokenStoreInterface exposes the methods external packages need from the token store.
type TokenStoreInterface interface {
	Create(scope string, configHash string) (string, time.Time, error)
	Validate(token string, scope string, configHash string) bool
	CleanupExpired()
}

type tokenStore struct {
	mu       sync.RWMutex
	tokens   map[string]verificationToken
	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// NewTokenStore creates a new token store with background cleanup.
func NewTokenStore() TokenStoreInterface {
	ts := &tokenStore{
		tokens: make(map[string]verificationToken),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}

	go ts.backgroundCleanup()
	return ts
}

// CloseTokenStore stops and joins the worker of a store created by NewTokenStore.
func CloseTokenStore(store TokenStoreInterface) {
	if s, ok := store.(*tokenStore); ok && s != nil {
		s.stopOnce.Do(func() { close(s.stop) })
		<-s.done
	}
}

func (s *tokenStore) backgroundCleanup() {
	defer close(s.done)
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.CleanupExpired()
		}
	}
}

func (s *tokenStore) Create(scope string, configHash string) (string, time.Time, error) {
	token := generateToken()
	vt := verificationToken{
		Token:      token,
		Scope:      scope,
		ConfigHash: configHash,
		ExpiresAt:  time.Now().Add(tokenValidityDuration),
		CreatedAt:  time.Now(),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[token] = vt
	return token, vt.ExpiresAt, nil
}

func (s *tokenStore) Validate(token string, scope string, configHash string) bool {
	s.mu.RLock()
	vt, ok := s.tokens[token]
	if !ok {
		s.mu.RUnlock()
		return false
	}

	if vt.ExpiresAt.Before(time.Now()) {
		s.mu.RUnlock()
		return false
	}

	if vt.Scope != scope {
		s.mu.RUnlock()
		return false
	}

	if vt.ConfigHash != configHash {
		s.mu.RUnlock()
		return false
	}

	s.mu.RUnlock()
	return true
}

func (s *tokenStore) CleanupExpired() {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	for token, vt := range s.tokens {
		if vt.ExpiresAt.Before(now) {
			delete(s.tokens, token)
		}
	}
}

func generateToken() string {
	bytes := make([]byte, 16)
	rand.Read(bytes)
	return hex.EncodeToString(bytes)
}

// HashProxyConfig creates a hash of proxy config for comparison using SHA-256
func HashProxyConfig(proxyConfig any) (string, error) {
	data, err := json.Marshal(proxyConfig)
	if err != nil {
		return "", fmt.Errorf("hash proxy config: %w", err)
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:8]), nil
}
