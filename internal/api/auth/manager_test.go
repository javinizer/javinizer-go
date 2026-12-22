package auth

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	defaultSetupArgon2Params = argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 32}
	os.Exit(m.Run())
}

func TestAuthManager_CoreFlows(t *testing.T) {
	t.Parallel()
	assert.Equal(t, uint32(64*1024), defaultArgon2Memory)
	assert.Equal(t, uint32(1), defaultArgon2Time)
	assert.Equal(t, uint8(4), defaultArgon2Threads)
	assert.Equal(t, uint32(32), defaultArgon2KeyLen)

	cfg := filepath.Join(t.TempDir(), "config.yaml")
	m, err := NewAuthManager(cfg, time.Hour)
	require.NoError(t, err)
	assert.False(t, m.IsInitialized())
	assert.ErrorIs(t, m.Setup("", "password123"), ErrInvalidUsername)
	assert.ErrorIs(t, m.Setup("admin", "short"), ErrWeakPassword)
	require.NoError(t, m.Setup("admin", "password123"))
	assert.True(t, m.IsInitialized())
	assert.ErrorIs(t, m.Setup("another", "password123"), ErrAuthAlreadySet)
	u, ok := m.Username()
	require.True(t, ok)
	assert.Equal(t, "admin", u)

	credPath := credentialPathForConfig(cfg)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(credPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	_, err = m.Login("admin", "wrong-password", false)
	assert.ErrorIs(t, err, ErrInvalidCredentials)
	sid, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	su, err := m.AuthenticateSession(sid)
	require.NoError(t, err)
	assert.Equal(t, "admin", su)
	m.Logout(sid)
	_, err = m.AuthenticateSession(sid)
	assert.ErrorIs(t, err, ErrInvalidSession)

	reloaded, err := NewAuthManager(cfg, time.Hour)
	require.NoError(t, err)
	assert.True(t, reloaded.IsInitialized())
	sid, err = reloaded.Login("admin", "password123", false)
	require.NoError(t, err)
	assert.NotEmpty(t, sid)
}

func TestAuthManager_ProductionArgon2AndLoadErrors(t *testing.T) {
	t.Parallel()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	m, err := NewAuthManager(cfg, time.Hour)
	require.NoError(t, err)
	m.argon2Params = argon2Params{Memory: defaultArgon2Memory, Time: defaultArgon2Time, Threads: defaultArgon2Threads, KeyLen: defaultArgon2KeyLen}
	require.NoError(t, m.Setup("admin", "password123"))
	sid, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	u, err := m.AuthenticateSession(sid)
	require.NoError(t, err)
	assert.Equal(t, "admin", u)

	badCfg := filepath.Join(t.TempDir(), "config.yaml")
	badCred := credentialPathForConfig(badCfg)
	require.NoError(t, os.WriteFile(badCred, []byte("{not-json"), 0o600))
	_, err = NewAuthManager(badCfg, time.Hour)
	require.ErrorContains(t, err, "failed to parse auth credential file")

	require.NoError(t, os.WriteFile(badCred, []byte(`{"version":1,"username":"admin"}`), 0o600))
	_, err = NewAuthManager(badCfg, time.Hour)
	require.ErrorContains(t, err, "argon2 parameters are required")

	if runtime.GOOS != "windows" {
		require.NoError(t, os.Chmod(credentialPathForConfig(cfg), 0o644))
		_, err = NewAuthManager(cfg, time.Hour)
		require.NoError(t, err)
		info, err := os.Stat(credentialPathForConfig(cfg))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		symDir := t.TempDir()
		symCfg := filepath.Join(symDir, "config.yaml")
		sm, err := NewAuthManager(symCfg, time.Hour)
		require.NoError(t, err)
		legacyTmp := credentialPathForConfig(symCfg) + ".tmp"
		tmpTarget := filepath.Join(symDir, "symlink-target.txt")
		require.NoError(t, os.WriteFile(tmpTarget, []byte("original"), 0o600))
		require.NoError(t, os.Symlink(tmpTarget, legacyTmp))
		require.NoError(t, sm.Setup("admin", "password123"))
		tb, err := os.ReadFile(tmpTarget)
		require.NoError(t, err)
		assert.Equal(t, "original", string(tb))

		target := filepath.Join(symDir, "target.credentials.json")
		require.NoError(t, os.Rename(credentialPathForConfig(symCfg), target))
		require.NoError(t, os.Symlink(target, credentialPathForConfig(symCfg)))
		_, err = NewAuthManager(symCfg, time.Hour)
		require.ErrorContains(t, err, "must not be a symlink")
	}
}

func TestAuthManager_SessionLifetimeBoundsAndRateLimit(t *testing.T) {
	t.Parallel()
	expCfg := filepath.Join(t.TempDir(), "config.yaml")
	em, err := NewAuthManager(expCfg, 20*time.Millisecond)
	require.NoError(t, err)
	require.NoError(t, em.Setup("admin", "password123"))
	esid, err := em.Login("admin", "password123", false)
	require.NoError(t, err)
	time.Sleep(40 * time.Millisecond)
	_, err = em.AuthenticateSession(esid)
	assert.ErrorIs(t, err, ErrInvalidSession)

	cfg := filepath.Join(t.TempDir(), "config.yaml")
	m, err := NewAuthManager(cfg, time.Hour)
	require.NoError(t, err)
	require.NoError(t, m.Setup("admin", "password123"))
	base := time.Now()
	m.nowFn = func() time.Time { return base }
	eph, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	rem, err := m.Login("admin", "password123", true)
	require.NoError(t, err)

	base = base.Add(2 * time.Hour)
	_, err = m.AuthenticateSession(eph)
	assert.ErrorIs(t, err, ErrInvalidSession)
	_, err = m.AuthenticateSession(rem)
	assert.NoError(t, err)

	reloaded, err := NewAuthManager(cfg, time.Hour)
	require.NoError(t, err)
	reloaded.nowFn = func() time.Time { return base }
	_, err = reloaded.AuthenticateSession(eph)
	assert.ErrorIs(t, err, ErrInvalidSession)
	u, err := reloaded.AuthenticateSession(rem)
	require.NoError(t, err)
	assert.Equal(t, "admin", u)

	now := time.Now()
	m.nowFn = func() time.Time { now = now.Add(time.Millisecond); return now }
	first, err := m.Login("admin", "password123", false)
	require.NoError(t, err)
	for i := 0; i < maxActiveSessions+32; i++ {
		_, err = m.Login("admin", "password123", false)
		require.NoError(t, err)
	}
	m.mu.RLock()
	n := len(m.sessions)
	m.mu.RUnlock()
	assert.LessOrEqual(t, n, maxActiveSessions)
	_, err = m.AuthenticateSession(first)
	assert.ErrorIs(t, err, ErrInvalidSession)

	rlCfg := filepath.Join(t.TempDir(), "config.yaml")
	rl, err := NewAuthManager(rlCfg, time.Hour)
	require.NoError(t, err)
	require.NoError(t, rl.Setup("admin", "password123"))
	rnow := time.Now()
	rl.nowFn = func() time.Time { return rnow }
	for i := 0; i < maxFailedLoginAttempts; i++ {
		_, err = rl.Login("admin", "wrong", false)
		assert.ErrorIs(t, err, ErrInvalidCredentials)
	}
	_, err = rl.Login("admin", "password123", false)
	assert.ErrorIs(t, err, ErrLoginRateLimited)
	rnow = rnow.Add(loginLockoutDuration + time.Second)
	sid, err := rl.Login("admin", "password123", false)
	require.NoError(t, err)
	assert.NotEmpty(t, sid)
}
