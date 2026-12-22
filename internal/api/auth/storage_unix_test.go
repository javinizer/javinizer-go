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

var errStorageFault = errors.New("injected storage failure")

type (
	storageFaultFS struct {
		afero.Fs
		fault, finalPath string
	}
	storageFaultFile struct {
		afero.File
		fault string
	}
	permissionFaultFS struct {
		afero.Fs
		fault   string
		changed bool
	}
	permissionFileInfo struct{ os.FileInfo }
)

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
func (permissionFileInfo) Mode() os.FileMode { return os.ModeSymlink | 0o600 }

func testCreds() *storedCredentials {
	return &storedCredentials{Username: "admin", Salt: []byte("salt123456789012"), Hash: []byte("hash12345678901234567890123456789"), Params: argon2Params{Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}}
}

func newRODir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "ro")
	require.NoError(t, os.Mkdir(d, 0o555))
	t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
	return d
}

func TestWriteCredentialsAndSessions_DiskPaths(t *testing.T) {
	t.Parallel()
	cfg := filepath.Join(t.TempDir(), "sub", "deep", "config.yaml")
	m := newMgr(t, cfg, time.Hour)
	require.ErrorContains(t, m.writeCredentialsToDisk(nil), "credentials are required")
	require.NoError(t, m.writeCredentialsToDisk(testCreds()))
	cp := credentialPathForConfig(cfg)
	info, err := os.Stat(cp)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(cp)
	require.NoError(t, err)
	var payload credentialFile
	require.NoError(t, json.Unmarshal(data, &payload))
	assert.Equal(t, "admin", payload.Username)
	assert.Equal(t, uint32(65536), payload.Memory)
	assert.NotEmpty(t, payload.CreatedAt)

	dirCfg := filepath.Join(t.TempDir(), "config.yaml")
	dm := newMgr(t, dirCfg, time.Hour)
	require.NoError(t, os.Mkdir(credentialPathForConfig(dirCfg), 0o755))
	require.Error(t, dm.writeCredentialsToDisk(testCreds()))
	ro := newRODir(t)
	for _, c := range []string{filepath.Join(ro, "config.yaml"), filepath.Join(ro, "sub", "config.yaml")} {
		require.Error(t, newMgr(t, c, time.Hour).writeCredentialsToDisk(testCreds()))
	}

	scfg := filepath.Join(t.TempDir(), "config.yaml")
	sm := newMgr(t, scfg, time.Hour)
	require.NoError(t, sm.Setup("admin", "password123"))
	sm.mu.Lock()
	require.NoError(t, sm.writePersistentSessionsLocked())
	sm.mu.Unlock()
	_, err = sm.Login("admin", "password123", false)
	require.NoError(t, err)
	sid1, err := sm.Login("admin", "password123", true)
	require.NoError(t, err)
	sid2, err := sm.Login("admin", "password123", true)
	require.NoError(t, err)
	sp := sessionPathForConfig(scfg)
	info, err = os.Stat(sp)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err = os.ReadFile(sp)
	require.NoError(t, err)
	var sf sessionFile
	require.NoError(t, json.Unmarshal(data, &sf))
	require.Len(t, sf.Sessions, 2)
	assert.LessOrEqual(t, sf.Sessions[0].ID, sf.Sessions[1].ID)
	sm.Logout(sid1)
	_, err = sm.AuthenticateSession(sid1)
	assert.ErrorIs(t, err, ErrInvalidSession)
	sm.Logout(sid2)
	_, err = os.Stat(sp)
	assert.True(t, os.IsNotExist(err))

	subDir := filepath.Join(t.TempDir(), "sub")
	require.NoError(t, os.Mkdir(subDir, 0o755))
	rm := newMgr(t, filepath.Join(subDir, "config.yaml"), time.Hour)
	rm.mu.Lock()
	rm.credentials = testCreds()
	rm.sessions["s1"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(time.Hour), Persistent: true}
	require.NoError(t, rm.writePersistentSessionsLocked())
	require.NoError(t, os.Chmod(subDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(subDir, 0o755) })
	delete(rm.sessions, "s1")
	require.ErrorContains(t, rm.writePersistentSessionsLocked(), "failed to remove auth session file")
	rm.mu.Unlock()

	for _, tc := range []struct {
		cfg   string
		mkdir bool
	}{{filepath.Join(t.TempDir(), "config.yaml"), true}, {filepath.Join(newRODir(t), "config.yaml"), false}} {
		xm := newMgr(t, tc.cfg, time.Hour)
		xm.mu.Lock()
		xm.credentials = testCreds()
		xm.sessions["s1"] = sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(time.Hour), Persistent: true}
		if tc.mkdir {
			require.NoError(t, os.MkdirAll(sessionPathForConfig(tc.cfg), 0o755))
		}
		require.ErrorContains(t, xm.writePersistentSessionsLocked(), "failed to")
		xm.mu.Unlock()
	}
	err = writeAuthFileWithMarshal(afero.NewMemMapFs(), "/tmp/auth_sessions.json", sessionFilename, "session", sessionFile{Version: 1}, func(any, string, string) ([]byte, error) {
		return nil, errors.New("synthetic marshal error")
	})
	require.ErrorContains(t, err, "failed to marshal auth session file")
}

func TestLoadCredentialsAndSessions_ValidationAndErrors(t *testing.T) {
	t.Parallel()
	b64Salt, b64Hash := base64.RawStdEncoding.EncodeToString([]byte("salt123456789012")), base64.RawStdEncoding.EncodeToString([]byte("hash12345678901234567890123456789"))
	for _, tc := range []struct {
		name, want, raw string
		file            credentialFile
	}{
		{"invalid json", "parse auth credential file", "not json", credentialFile{}},
		{"empty object", "username is required", "{}", credentialFile{}},
		{"missing username", "username is required", "", credentialFile{Version: 1, Salt: b64Salt, Hash: b64Hash, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"missing argon2", "argon2 parameters are required", "", credentialFile{Version: 1, Username: "admin", Salt: b64Salt, Hash: b64Hash}},
		{"invalid salt", "invalid salt", "", credentialFile{Version: 1, Username: "admin", Salt: "!!!bad!!!", Hash: b64Hash, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"empty salt", "invalid salt", "", credentialFile{Version: 1, Username: "admin", Hash: b64Hash, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"invalid hash", "invalid hash", "", credentialFile{Version: 1, Username: "admin", Salt: b64Salt, Hash: "!!!bad!!!", Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
		{"empty hash", "invalid hash", "", credentialFile{Version: 1, Username: "admin", Salt: b64Salt, Memory: 65536, Time: 1, Threads: 4, KeyLen: 32}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, raw := filepath.Join(t.TempDir(), "config.yaml"), tc.raw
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
	for _, tc := range []struct {
		name, want string
		setup      func(*testing.T, string)
	}{
		{"dir", "is a directory", func(t *testing.T, cp string) { require.NoError(t, os.Mkdir(cp, 0o755)) }},
		{"fifo", "is not a regular file", func(t *testing.T, cp string) { require.NoError(t, syscall.Mkfifo(cp, 0o600)) }},
		{"symlink", "must not be a symlink", func(t *testing.T, cp string) {
			tgt := filepath.Join(filepath.Dir(cp), "target")
			require.NoError(t, os.WriteFile(tgt, []byte("{}"), 0o600))
			require.NoError(t, os.Symlink(tgt, cp))
		}},
		{"chmod 000", "", func(t *testing.T, cp string) {
			require.NoError(t, newMgr(t, filepath.Join(filepath.Dir(cp), "config.yaml"), time.Hour).Setup("admin", "password123"))
			require.NoError(t, os.Chmod(filepath.Dir(cp), 0o000))
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(cp), 0o755) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			tc.setup(t, credentialPathForConfig(cfg))
			_, err := NewAuthManager(cfg, time.Hour)
			require.Error(t, err)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}

	sCfg := filepath.Join(t.TempDir(), "config.yaml")
	uninit, sp := newMgr(t, sCfg, time.Hour), sessionPathForConfig(sCfg)
	fut, past := time.Now().Add(time.Hour).Format(time.RFC3339), time.Now().Add(-time.Hour).Format(time.RFC3339)
	b, _ := json.Marshal(sessionFile{Version: 1, Sessions: []sessionFileItem{{ID: "s", Username: "admin", ExpiresAt: fut}}})
	require.NoError(t, os.WriteFile(sp, b, 0o600))
	uninit.loadSessionsFromDisk()
	assert.Empty(t, uninit.sessions)
	require.NoError(t, uninit.Setup("admin", "password123"))
	for _, item := range []sessionFileItem{
		{ID: "", Username: "admin", ExpiresAt: fut}, {ID: "s1", Username: "", ExpiresAt: fut},
		{ID: "s2", Username: "other", ExpiresAt: fut}, {ID: "s3", Username: "admin", ExpiresAt: past}, {ID: "s4", Username: "admin", ExpiresAt: "not-a-time"},
	} {
		data, _ := json.Marshal(sessionFile{Version: 1, Sessions: []sessionFileItem{item}})
		require.NoError(t, os.WriteFile(sp, data, 0o600))
		uninit.loadSessionsFromDisk()
		uninit.mu.RLock()
		_, ok := uninit.sessions[item.ID]
		uninit.mu.RUnlock()
		assert.False(t, ok, item.ID)
	}
	require.NoError(t, os.WriteFile(sp, []byte("{invalid json"), 0o600))
	uninit.loadSessionsFromDisk()
	_, err := os.Stat(sp)
	assert.True(t, os.IsNotExist(err))
	require.NoError(t, os.Mkdir(sp, 0o755))
	uninit.loadSessionsFromDisk()
	require.NoError(t, os.Remove(sp))
	sid, err := uninit.Login("admin", "password123", true)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(sp, 0o644))
	reloaded := newMgr(t, sCfg, time.Hour)
	info, err := os.Stat(sp)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	u, err := reloaded.AuthenticateSession(sid)
	require.NoError(t, err)
	assert.Equal(t, "admin", u)
}

func TestAuthStorageFaultInjection(t *testing.T) {
	now, names := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), map[string]string{"credential": credentialFilename, "session": sessionFilename}
	for _, kind := range []string{"credential", "session"} {
		writeFn := func(m *AuthManager) error {
			if kind == "credential" {
				return m.writeCredentialsToDisk(&storedCredentials{Username: "new", Salt: []byte("salt"), Hash: []byte("hash"), Params: argon2Params{Memory: 8, Time: 1, Threads: 1, KeyLen: 4}})
			}
			return m.writePersistentSessionsLocked()
		}
		for _, fault := range []string{"write", "close", "temp permissions", "final permissions"} {
			for _, preserve := range []bool{false, true} {
				if preserve && fault == "final permissions" {
					continue
				}
				base, path, orig := afero.NewMemMapFs(), filepath.Join("/auth", names[kind]), []byte(`{"existing":"persisted state"}`)
				if preserve {
					require.NoError(t, base.MkdirAll("/auth", 0o700))
					require.NoError(t, afero.WriteFile(base, path, orig, 0o600))
				}
				m := &AuthManager{fs: &storageFaultFS{Fs: base, fault: fault, finalPath: path}, credentialPath: path, sessionPath: path, nowFn: func() time.Time { return now }, sessions: map[string]sessionRecord{"s1": {Username: "admin", Persistent: true, ExpiresAt: now.Add(time.Hour)}}}
				require.ErrorIs(t, writeFn(m), errStorageFault)
				entries, err := afero.ReadDir(base, "/auth")
				require.NoError(t, err)
				for _, e := range entries {
					require.NotContains(t, e.Name(), ".tmp-")
				}
				if preserve {
					got, err := afero.ReadFile(base, path)
					require.NoError(t, err)
					require.Equal(t, orig, got)
					require.Len(t, entries, 1)
				} else {
					exists, err := afero.Exists(base, path)
					require.NoError(t, err)
					require.Equal(t, fault == "final permissions", exists)
				}
			}
		}
		base, creds := afero.NewMemMapFs(), &storedCredentials{Username: "existing"}
		require.NoError(t, afero.WriteFile(base, "/auth.json", []byte(`{}`), 0o600))
		m := &AuthManager{fs: &storageFaultFS{Fs: base, fault: "read", finalPath: "/auth.json"}, credentialPath: "/auth.json", sessionPath: "/auth.json", credentials: creds, sessions: map[string]sessionRecord{"existing": {Username: "existing"}}}
		if kind == "credential" {
			require.ErrorIs(t, m.loadCredentialsFromDisk(), errStorageFault)
		} else {
			m.loadSessionsFromDisk()
		}
		require.Same(t, creds, m.credentials)
		require.Contains(t, m.sessions, "existing")
	}
}

func TestCredentialPermissionsAndErrors(t *testing.T) {
	for _, tc := range []struct{ fault, want string }{
		{"unsupported", "filesystem does not support chmod"}, {"denied", "permission denied"},
		{"unchanged", "expected 600"}, {"stat", "injected storage failure"}, {"symlink", "must not be a symlink"},
	} {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/credentials", []byte("private"), 0o644))
		fs := &permissionFaultFS{Fs: base, fault: tc.fault}
		require.ErrorContains(t, enforceCredentialFilePermissions(fs, "/credentials"), tc.want)
		require.True(t, fs.changed)
	}
	tmp, osfs := t.TempDir(), afero.NewOsFs()
	okFile, badFile, pipe, lnk := filepath.Join(tmp, "ok"), filepath.Join(tmp, "bad"), filepath.Join(tmp, "pipe"), filepath.Join(tmp, "lnk")
	require.NoError(t, os.WriteFile(okFile, []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(badFile, []byte("x"), 0o644))
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	require.NoError(t, os.Symlink(okFile, lnk))
	require.NoError(t, enforceCredentialFilePermissions(osfs, okFile))
	require.NoError(t, enforceCredentialFilePermissions(osfs, badFile))
	require.ErrorContains(t, enforceCredentialFilePermissions(osfs, pipe), "is not a regular file")
	require.ErrorContains(t, enforceCredentialFilePermissions(osfs, lnk), "must not be a symlink")
	require.ErrorContains(t, enforceCredentialFilePermissions(osfs, tmp), "is a directory")
	require.True(t, os.IsNotExist(enforceCredentialFilePermissions(osfs, "/nonexistent/path/file")))
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{syscall.EOPNOTSUPP, true}, {syscall.ENOTSUP, true}, {syscall.EROFS, true},
		{errors.Join(errors.New("ctx"), syscall.EOPNOTSUPP), true}, {errors.Join(errors.New("ctx"), syscall.ENOTSUP), true}, {errors.Join(errors.New("ctx"), syscall.EROFS), true},
		{syscall.EPERM, false}, {syscall.EACCES, false}, {errors.New("generic"), false}, {nil, false},
	} {
		assert.Equal(t, tc.want, isUnsupportedPermissionMutation(tc.err))
	}
}

func TestAuthManager_MiscUnixAccessors(t *testing.T) {
	assert.Equal(t, [2]string{"/home/user/.config/javinizer/auth.credentials.json", "/home/user/.config/javinizer/auth.sessions.json"}, [2]string{credentialPathForConfig("/home/user/.config/javinizer/config.yaml"), sessionPathForConfig("/home/user/.config/javinizer/config.yaml")})
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	assert.Equal(t, DefaultSessionTTL, newMgr(t, cfg, 0).SessionTTL())
	m := newMgr(t, cfg, 2*time.Hour)
	assert.Equal(t, 2*time.Hour, m.SessionTTL())
	assert.False(t, m.IsInitialized())
	_, ok := m.Username()
	assert.False(t, ok)
	for _, v := range []bool{true, false} {
		m.SetDisableRateLimit(v)
		assert.Equal(t, v, m.disableRateLimit)
	}
	m.SetApiTokenRepo(nil)
	m.Logout("")
	m.Logout("nonexistent")
	_, err := m.AuthenticateSession("")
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
	m.sessions["bad-user"], m.sessions["expired-pers"] = sessionRecord{Username: "otheruser", ExpiresAt: time.Now().Add(time.Hour)}, sessionRecord{Username: "admin", ExpiresAt: time.Now().Add(-time.Hour), Persistent: true}
	m.mu.Unlock()
	for _, sid := range []string{"bad-user", "expired-pers"} {
		_, err = m.AuthenticateSession(sid)
		assert.ErrorIs(t, err, ErrInvalidSession)
	}
}
