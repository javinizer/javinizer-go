//go:build !windows

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCreds() *storedCredentials {
	return &storedCredentials{
		Username: "admin",
		Salt:     []byte("salt123456789012"),
		Hash:     []byte("hash12345678901234567890123456789"),
		Params:   argon2Params{Memory: 65536, Time: 1, Threads: 4, KeyLen: 32},
	}
}

func TestWriteCredentialsAndSessions_DiskPaths(t *testing.T) {
	t.Parallel()

	t.Run("credentials write validation and roundtrip", func(t *testing.T) {
		tmp := t.TempDir()
		cfg := filepath.Join(tmp, "sub", "deep", "config.yaml")
		m, err := NewAuthManager(cfg, time.Hour)
		require.NoError(t, err)
		require.ErrorContains(t, m.writeCredentialsToDisk(nil), "credentials are required")
		require.NoError(t, m.writeCredentialsToDisk(testCreds()))

		credPath := credentialPathForConfig(cfg)
		info, err := os.Stat(credPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		data, err := os.ReadFile(credPath)
		require.NoError(t, err)
		var payload credentialFile
		require.NoError(t, json.Unmarshal(data, &payload))
		assert.Equal(t, "admin", payload.Username)
		assert.Equal(t, uint32(65536), payload.Memory)
		assert.NotEmpty(t, payload.CreatedAt)

		dirCfg := filepath.Join(t.TempDir(), "config.yaml")
		dm, err := NewAuthManager(dirCfg, time.Hour)
		require.NoError(t, err)
		require.NoError(t, os.Mkdir(credentialPathForConfig(dirCfg), 0o755))
		require.Error(t, dm.writeCredentialsToDisk(testCreds()))

		roDir := filepath.Join(t.TempDir(), "ro")
		require.NoError(t, os.Mkdir(roDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		rm, err := NewAuthManager(filepath.Join(roDir, "config.yaml"), time.Hour)
		require.NoError(t, err)
		require.Error(t, rm.writeCredentialsToDisk(testCreds()))
		rmDeep, err := NewAuthManager(filepath.Join(roDir, "sub", "config.yaml"), time.Hour)
		require.NoError(t, err)
		require.Error(t, rmDeep.writeCredentialsToDisk(testCreds()))
	})

	t.Run("sessions persistence filter sort and errors", func(t *testing.T) {
		cfg := filepath.Join(t.TempDir(), "config.yaml")
		m, err := NewAuthManager(cfg, time.Hour)
		require.NoError(t, err)
		require.NoError(t, m.Setup("admin", "password123"))

		m.mu.Lock()
		require.NoError(t, m.writePersistentSessionsLocked())
		m.mu.Unlock()

		_, err = m.Login("admin", "password123", false)
		require.NoError(t, err)
		sid1, err := m.Login("admin", "password123", true)
		require.NoError(t, err)
		sid2, err := m.Login("admin", "password123", true)
		require.NoError(t, err)

		sp := sessionPathForConfig(cfg)
		info, err := os.Stat(sp)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		data, err := os.ReadFile(sp)
		require.NoError(t, err)
		var sf sessionFile
		require.NoError(t, json.Unmarshal(data, &sf))
		require.Len(t, sf.Sessions, 2)
		assert.LessOrEqual(t, sf.Sessions[0].ID, sf.Sessions[1].ID)

		m.Logout(sid1)
		_, err = m.AuthenticateSession(sid1)
		assert.ErrorIs(t, err, ErrInvalidSession)
		m.Logout(sid2)
		_, err = os.Stat(sp)
		assert.True(t, os.IsNotExist(err))

		subDir := filepath.Join(t.TempDir(), "sub")
		require.NoError(t, os.Mkdir(subDir, 0o755))
		subCfg := filepath.Join(subDir, "config.yaml")
		sm, err := NewAuthManager(subCfg, time.Hour)
		require.NoError(t, err)
		sm.mu.Lock()
		sm.credentials = testCreds()
		sm.sessions["s1"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(time.Hour), Persistent: true}
		require.NoError(t, sm.writePersistentSessionsLocked())
		sm.mu.Unlock()
		require.NoError(t, os.Chmod(subDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(subDir, 0o755) })
		sm.mu.Lock()
		delete(sm.sessions, "s1")
		err = sm.writePersistentSessionsLocked()
		sm.mu.Unlock()
		require.ErrorContains(t, err, "failed to remove auth session file")

		dirCfg := filepath.Join(t.TempDir(), "config.yaml")
		dm, err := NewAuthManager(dirCfg, time.Hour)
		require.NoError(t, err)
		dm.mu.Lock()
		dm.credentials = testCreds()
		dm.sessions["s1"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(time.Hour), Persistent: true}
		require.NoError(t, os.MkdirAll(sessionPathForConfig(dirCfg), 0o755))
		require.Error(t, dm.writePersistentSessionsLocked())
		dm.mu.Unlock()

		roDir := filepath.Join(t.TempDir(), "ro")
		require.NoError(t, os.Mkdir(roDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		rm, err := NewAuthManager(filepath.Join(roDir, "config.yaml"), time.Hour)
		require.NoError(t, err)
		rm.mu.Lock()
		rm.credentials = testCreds()
		rm.sessions["s1"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(time.Hour), Persistent: true}
		require.ErrorContains(t, rm.writePersistentSessionsLocked(), "failed to")
		rm.mu.Unlock()
	})

	err := writeAuthFileWithMarshal(afero.NewMemMapFs(), "/tmp/auth_sessions.json", sessionFilename, "session", sessionFile{Version: 1}, func(any, string, string) ([]byte, error) {
		return nil, errors.New("synthetic marshal error")
	})
	require.ErrorContains(t, err, "failed to marshal auth session file")
}

func TestLoadCredentialsAndSessions_ValidationAndErrors(t *testing.T) {
	t.Parallel()
	b64Salt := base64.RawStdEncoding.EncodeToString([]byte("salt123456789012"))
	b64Hash := base64.RawStdEncoding.EncodeToString([]byte("hash12345678901234567890123456789"))

	for _, tc := range []struct {
		name, want string
		raw        string
		file       credentialFile
	}{
		{"invalid json", "parse auth credential file", "not json", credentialFile{}},
		{"empty object", "username is required", "{}", credentialFile{}},
		{"missing username", "username is required", "", credentialFile{Version: 1, Salt: b64Salt, Hash: b64Hash, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"missing argon2", "argon2 parameters are required", "", credentialFile{Version: 1, Username: "admin", Salt: b64Salt, Hash: b64Hash}},
		{"invalid salt", "invalid salt", "", credentialFile{Version: 1, Username: "admin", Salt: "!!!bad!!!", Hash: b64Hash, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"empty salt", "invalid salt", "", credentialFile{Version: 1, Username: "admin", Salt: "", Hash: b64Hash, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"invalid hash", "invalid hash", "", credentialFile{Version: 1, Username: "admin", Salt: b64Salt, Hash: "!!!bad!!!", Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"empty hash", "invalid hash", "", credentialFile{Version: 1, Username: "admin", Salt: b64Salt, Hash: "", Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			raw := tc.raw
			if raw == "" {
				b, err := json.Marshal(tc.file)
				require.NoError(t, err)
				raw = string(b)
			}
			require.NoError(t, os.WriteFile(credentialPathForConfig(cfg), []byte(raw), 0o600))
			_, err := NewAuthManager(cfg, time.Hour)
			require.ErrorContains(t, err, tc.want)
		})
	}

	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "config.yaml")
	require.NoError(t, os.Mkdir(credentialPathForConfig(cfg), 0o755))
	_, err := NewAuthManager(cfg, time.Hour)
	require.ErrorContains(t, err, "is a directory")

	pipeTmp := t.TempDir()
	pipeCfg := filepath.Join(pipeTmp, "config.yaml")
	require.NoError(t, syscall.Mkfifo(credentialPathForConfig(pipeCfg), 0o600))
	_, err = NewAuthManager(pipeCfg, time.Hour)
	require.ErrorContains(t, err, "is not a regular file")

	symTmp := t.TempDir()
	symCfg := filepath.Join(symTmp, "config.yaml")
	target := filepath.Join(symTmp, "target")
	require.NoError(t, os.WriteFile(target, []byte("{}"), 0o600))
	require.NoError(t, os.Symlink(target, credentialPathForConfig(symCfg)))
	_, err = NewAuthManager(symCfg, time.Hour)
	require.ErrorContains(t, err, "must not be a symlink")

	statTmp := t.TempDir()
	statCfg := filepath.Join(statTmp, "config.yaml")
	sm, err := NewAuthManager(statCfg, time.Hour)
	require.NoError(t, err)
	require.NoError(t, sm.Setup("admin", "password123"))
	require.NoError(t, os.Chmod(statTmp, 0o000))
	t.Cleanup(func() { _ = os.Chmod(statTmp, 0o755) })
	_, err = NewAuthManager(statCfg, time.Hour)
	require.Error(t, err)

	sCfg := filepath.Join(t.TempDir(), "config.yaml")
	uninit, err := NewAuthManager(sCfg, time.Hour)
	require.NoError(t, err)
	sp := sessionPathForConfig(sCfg)
	validItem := sessionFileItem{ID: "s", Username: "admin", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}
	b, _ := json.Marshal(sessionFile{Version: 1, Sessions: []sessionFileItem{validItem}})
	require.NoError(t, os.WriteFile(sp, b, 0o600))
	uninit.loadSessionsFromDisk()
	assert.Empty(t, uninit.sessions)

	require.NoError(t, uninit.Setup("admin", "password123"))
	for _, tc := range []struct {
		name string
		item sessionFileItem
	}{
		{"empty id", sessionFileItem{ID: "", Username: "admin", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}},
		{"empty username", sessionFileItem{ID: "s1", Username: "", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}},
		{"wrong username", sessionFileItem{ID: "s2", Username: "other", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}},
		{"expired", sessionFileItem{ID: "s3", Username: "admin", ExpiresAt: time.Now().Add(-time.Hour).Format(time.RFC3339)}},
		{"bad expiry", sessionFileItem{ID: "s4", Username: "admin", ExpiresAt: "not-a-time"}},
	} {
		t.Run("session/"+tc.name, func(t *testing.T) {
			data, _ := json.Marshal(sessionFile{Version: 1, Sessions: []sessionFileItem{tc.item}})
			require.NoError(t, os.WriteFile(sp, data, 0o600))
			uninit.loadSessionsFromDisk()
			uninit.mu.RLock()
			_, ok := uninit.sessions[tc.item.ID]
			uninit.mu.RUnlock()
			assert.False(t, ok)
		})
	}

	require.NoError(t, os.WriteFile(sp, []byte("{invalid json"), 0o600))
	uninit.loadSessionsFromDisk()
	_, err = os.Stat(sp)
	assert.True(t, os.IsNotExist(err))

	require.NoError(t, os.Mkdir(sp, 0o755))
	uninit.loadSessionsFromDisk()
	require.NoError(t, os.Remove(sp))

	sid, err := uninit.Login("admin", "password123", true)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(sp, 0o644))
	reloaded, err := NewAuthManager(sCfg, time.Hour)
	require.NoError(t, err)
	info, err := os.Stat(sp)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	u, err := reloaded.AuthenticateSession(sid)
	require.NoError(t, err)
	assert.Equal(t, "admin", u)
}

var errStorageFault = errors.New("injected storage failure")

type storageFaultFS struct {
	afero.Fs
	fault     string
	finalPath string
}

func (f *storageFaultFS) Open(name string) (afero.File, error) {
	if f.fault == "read" && name == f.finalPath {
		return nil, errStorageFault
	}
	return f.Fs.Open(name)
}
func (f *storageFaultFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	file, err := f.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	if strings.Contains(name, ".tmp-") {
		return &storageFaultFile{File: file, fault: f.fault}, nil
	}
	return file, nil
}
func (f *storageFaultFS) Stat(name string) (os.FileInfo, error) {
	if (f.fault == "temp permissions" && strings.Contains(name, ".tmp-")) || (f.fault == "final permissions" && name == f.finalPath) {
		return nil, errStorageFault
	}
	return f.Fs.Stat(name)
}

type storageFaultFile struct {
	afero.File
	fault string
}

func (f *storageFaultFile) Write(b []byte) (int, error) {
	if f.fault == "write" {
		return 0, errStorageFault
	}
	return f.File.Write(b)
}
func (f *storageFaultFile) Close() error {
	err := f.File.Close()
	if f.fault == "close" {
		return errStorageFault
	}
	return err
}

func TestAuthStorageFaultInjection(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, kind := range []string{"credential", "session"} {
		for _, fault := range []string{"write", "close", "temp permissions", "final permissions"} {
			t.Run(kind+"/"+fault, func(t *testing.T) {
				base := afero.NewMemMapFs()
				path := filepath.Join("/auth", map[string]string{"credential": credentialFilename, "session": sessionFilename}[kind])
				m := &AuthManager{fs: &storageFaultFS{Fs: base, fault: fault, finalPath: path}, credentialPath: path, sessionPath: path, nowFn: func() time.Time { return now }, sessions: map[string]sessionRecord{"s1": {Username: "admin", Persistent: true, ExpiresAt: now.Add(time.Hour)}}}
				var err error
				if kind == "credential" {
					err = m.writeCredentialsToDisk(&storedCredentials{Username: "admin", Salt: []byte("salt"), Hash: []byte("hash"), Params: argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 4}})
				} else {
					err = m.writePersistentSessionsLocked()
				}
				require.ErrorIs(t, err, errStorageFault)
				entries, err := afero.ReadDir(base, "/auth")
				require.NoError(t, err)
				for _, e := range entries {
					require.NotContains(t, e.Name(), ".tmp-")
				}
				exists, err := afero.Exists(base, path)
				require.NoError(t, err)
				require.Equal(t, fault == "final permissions", exists)
			})
		}

		t.Run(kind+"/read preserves state", func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/auth.json", []byte(`{}`), 0o600))
			creds := &storedCredentials{Username: "existing"}
			m := &AuthManager{fs: &storageFaultFS{Fs: base, fault: "read", finalPath: "/auth.json"}, credentialPath: "/auth.json", sessionPath: "/auth.json", credentials: creds, sessions: map[string]sessionRecord{"existing": {Username: "existing"}}}
			if kind == "credential" {
				require.ErrorIs(t, m.loadCredentialsFromDisk(), errStorageFault)
			} else {
				m.loadSessionsFromDisk()
			}
			require.Same(t, creds, m.credentials)
			require.Contains(t, m.sessions, "existing")
		})

		for _, fault := range []string{"write", "close", "temp permissions"} {
			t.Run(kind+"/preserve/"+fault, func(t *testing.T) {
				base := afero.NewMemMapFs()
				path := filepath.Join("/auth", map[string]string{"credential": credentialFilename, "session": sessionFilename}[kind])
				orig := []byte(`{"existing":"persisted state"}`)
				require.NoError(t, base.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, afero.WriteFile(base, path, orig, 0o600))
				creds := &storedCredentials{Username: "existing-user", Salt: []byte("old salt"), Hash: []byte("old hash")}
				m := &AuthManager{fs: &storageFaultFS{Fs: base, fault: fault, finalPath: path}, credentialPath: path, sessionPath: path, nowFn: func() time.Time { return now }, credentials: creds, sessions: map[string]sessionRecord{"existing-session": {Username: "existing-user", ExpiresAt: now.Add(time.Hour), Persistent: true}}}
				var err error
				if kind == "credential" {
					err = m.writeCredentialsToDisk(&storedCredentials{Username: "new", Salt: []byte("s"), Hash: []byte("h"), Params: argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 8}})
				} else {
					err = m.writePersistentSessionsLocked()
				}
				require.ErrorIs(t, err, errStorageFault)
				got, err := afero.ReadFile(base, path)
				require.NoError(t, err)
				require.Equal(t, orig, got)
				entries, err := afero.ReadDir(base, filepath.Dir(path))
				require.NoError(t, err)
				require.Len(t, entries, 1)
				require.Equal(t, filepath.Base(path), entries[0].Name())
			})
		}
	}
}

type permissionFaultFS struct {
	afero.Fs
	fault   string
	changed bool
}

func (f *permissionFaultFS) Chmod(name string, mode os.FileMode) error {
	f.changed = true
	switch f.fault {
	case "unsupported":
		return syscall.EOPNOTSUPP
	case "denied":
		return os.ErrPermission
	case "unchanged":
		return nil
	}
	return f.Fs.Chmod(name, mode)
}
func (f *permissionFaultFS) Stat(name string) (os.FileInfo, error) {
	if f.changed && f.fault == "stat" {
		return nil, errStorageFault
	}
	info, err := f.Fs.Stat(name)
	if err == nil && f.changed && f.fault == "symlink" {
		return permissionFileInfo{FileInfo: info}, nil
	}
	return info, err
}

type permissionFileInfo struct{ os.FileInfo }

func (permissionFileInfo) Mode() os.FileMode { return os.ModeSymlink | 0o600 }

func TestCredentialPermissionsAndErrors(t *testing.T) {
	for _, tc := range []struct{ fault, want string }{
		{"unsupported", "filesystem does not support chmod"},
		{"denied", "permission denied"},
		{"unchanged", "expected 600"},
		{"stat", "injected storage failure"},
		{"symlink", "must not be a symlink"},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			base := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(base, "/credentials", []byte("private"), 0o644))
			fs := &permissionFaultFS{Fs: base, fault: tc.fault}
			require.ErrorContains(t, enforceCredentialFilePermissions(fs, "/credentials"), tc.want)
			require.True(t, fs.changed)
		})
	}

	tmp := t.TempDir()
	okFile := filepath.Join(tmp, "ok")
	require.NoError(t, os.WriteFile(okFile, []byte("x"), 0o600))
	require.NoError(t, enforceCredentialFilePermissions(afero.NewOsFs(), okFile))
	badFile := filepath.Join(tmp, "bad")
	require.NoError(t, os.WriteFile(badFile, []byte("x"), 0o644))
	require.NoError(t, enforceCredentialFilePermissions(afero.NewOsFs(), badFile))
	pipe := filepath.Join(tmp, "pipe")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	require.ErrorContains(t, enforceCredentialFilePermissions(afero.NewOsFs(), pipe), "is not a regular file")
	lnk := filepath.Join(tmp, "lnk")
	require.NoError(t, os.Symlink(okFile, lnk))
	require.ErrorContains(t, enforceCredentialFilePermissions(afero.NewOsFs(), lnk), "must not be a symlink")
	require.ErrorContains(t, enforceCredentialFilePermissions(afero.NewOsFs(), tmp), "is a directory")
	require.True(t, os.IsNotExist(enforceCredentialFilePermissions(afero.NewOsFs(), "/nonexistent/path/file")))

	for _, tc := range []struct {
		err  error
		want bool
	}{
		{syscall.EOPNOTSUPP, true},
		{syscall.ENOTSUP, true},
		{syscall.EROFS, true},
		{errors.Join(errors.New("ctx"), syscall.EOPNOTSUPP), true},
		{errors.Join(errors.New("ctx"), syscall.ENOTSUP), true},
		{errors.Join(errors.New("ctx"), syscall.EROFS), true},
		{syscall.EPERM, false},
		{syscall.EACCES, false},
		{errors.New("generic"), false},
		{nil, false},
	} {
		assert.Equal(t, tc.want, isUnsupportedPermissionMutation(tc.err))
	}
}

func TestAuthManager_MiscUnixAccessors(t *testing.T) {
	assert.Equal(t, "/home/user/.config/javinizer/auth.credentials.json", credentialPathForConfig("/home/user/.config/javinizer/config.yaml"))
	assert.Equal(t, "/home/user/.config/javinizer/auth.sessions.json", sessionPathForConfig("/home/user/.config/javinizer/config.yaml"))

	cfg := filepath.Join(t.TempDir(), "config.yaml")
	m0, err := NewAuthManager(cfg, 0)
	require.NoError(t, err)
	assert.Equal(t, DefaultSessionTTL, m0.SessionTTL())
	m, err := NewAuthManager(cfg, 2*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 2*time.Hour, m.SessionTTL())
	assert.False(t, m.IsInitialized())
	_, ok := m.Username()
	assert.False(t, ok)

	m.SetDisableRateLimit(true)
	assert.True(t, m.disableRateLimit)
	m.SetDisableRateLimit(false)
	assert.False(t, m.disableRateLimit)
	m.SetApiTokenRepo(nil)
	m.Logout("")
	m.Logout("nonexistent")

	_, err = m.AuthenticateSession("")
	assert.ErrorIs(t, err, ErrInvalidSession)
	_, err = m.AuthenticateSession("some-session")
	assert.ErrorIs(t, err, ErrAuthNotInitialized)
	_, err = m.Login("admin", "password123", false)
	assert.ErrorIs(t, err, ErrAuthNotInitialized)
	_, err = m.ValidateToken(context.Background(), "somehash")
	require.ErrorContains(t, err, "api token repository not configured")
	require.ErrorContains(t, m.UpdateTokenLastUsed(context.Background(), "id"), "api token repository not configured")

	require.NoError(t, m.Setup("admin", "password123"))
	m.mu.Lock()
	m.sessions["bad-user"] = sessionRecord{Username: "otheruser", ExpiresAt: time.Now().Add(time.Hour)}
	m.sessions["expired-pers"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(-time.Hour), Persistent: true}
	m.mu.Unlock()
	_, err = m.AuthenticateSession("bad-user")
	assert.ErrorIs(t, err, ErrInvalidSession)
	_, err = m.AuthenticateSession("expired-pers")
	assert.ErrorIs(t, err, ErrInvalidSession)
}
