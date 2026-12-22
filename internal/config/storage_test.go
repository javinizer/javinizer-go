package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestAtomicReplaceFile_ConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.yaml")
	const writers = 5
	var wg sync.WaitGroup
	var mu sync.Mutex
	errs := make([]error, 0, writers)
	succeeded := make(map[string]bool, writers)
	for i := range writers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := fmt.Sprintf("writer-%d", idx)
			err := defaultStorage().atomicReplace(path, []byte(payload))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("writer %d: %w", idx, err))
			} else {
				succeeded[payload] = true
			}
		}(i)
		if i < writers-1 {
			time.Sleep(time.Millisecond)
		}
	}
	wg.Wait()
	if len(errs) == writers {
		t.Fatalf("all writers failed: %v", errs)
	}
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotEmpty(t, data)
	assert.True(t, succeeded[string(data)], "final config must belong to a successful writer, got %q", data)
}

func TestShouldReapConfigLock_WindowsOwnPID_Partial(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific path")
	}
	now := time.Now()
	staleTime := now.Add(-3 * time.Minute).UnixNano()
	content := []byte("pid=" + strconvI(os.Getpid()) + ",time=" + strconvI64(staleTime))
	assert.False(t, shouldReapConfigLock(content, now.Add(-3*time.Minute), now))
}

func TestShouldReapConfigLock_WindowsOtherPID_Partial(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific path")
	}
	now := time.Now()
	staleTime := now.Add(-3 * time.Minute).UnixNano()
	content := []byte("pid=999999999,time=" + strconvI64(staleTime))
	assert.True(t, shouldReapConfigLock(content, now.Add(-3*time.Minute), now))
}

func TestLoadOrCreate_CoreFlows(t *testing.T) {
	t.Run("creates from embedded and is idempotent", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		cfg1, err := LoadOrCreate(p)
		require.NoError(t, err)
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Contains(t, string(raw), "#")
		assert.Equal(t, CurrentConfigVersion, cfg1.ConfigVersion)
		assert.NotEmpty(t, cfg1.Server.Host)
		assert.Greater(t, cfg1.Server.Port, 0)
		cfg2, err := LoadOrCreate(p)
		require.NoError(t, err)
		assert.Equal(t, cfg1.Server.Port, cfg2.Server.Port)
		assert.Equal(t, cfg1.Scrapers.UserAgent, cfg2.Scrapers.UserAgent)
	})

	t.Run("preserves existing and saves changes", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(p, []byte("config_version: 3\nserver:\n    host: custom-host\n    port: 9999\nscrapers:\n    user_agent: CustomAgent\nmetadata:\n    nfo:\n        enabled: false\n"), 0o644))
		cfg, err := LoadOrCreate(p)
		require.NoError(t, err)
		assert.Equal(t, "custom-host", cfg.Server.Host)
		assert.Equal(t, 9999, cfg.Server.Port)
		assert.Equal(t, "CustomAgent", cfg.Scrapers.UserAgent)
		assert.False(t, cfg.Metadata.NFO.Feature.Enabled)
		cfg.Server.Port = 5555
		require.NoError(t, Save(cfg, p))
		loaded, err := Load(p)
		require.NoError(t, err)
		assert.Equal(t, 5555, loaded.Server.Port)
	})

	t.Run("init defaults env only on first create", func(t *testing.T) {
		t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
		t.Setenv("JAVINIZER_INIT_ALLOWED_DIRECTORIES", "/media")
		t.Setenv("JAVINIZER_INIT_ALLOWED_ORIGINS", "http://example.com,https://app.example.com")
		p := filepath.Join(t.TempDir(), "config.yaml")
		cfg, err := LoadOrCreate(p)
		require.NoError(t, err)
		assert.Equal(t, "0.0.0.0", cfg.Server.Host)
		assert.Equal(t, []string{"/media"}, cfg.API.Security.AllowedDirectories)
		assert.Equal(t, []string{"http://example.com", "https://app.example.com"}, cfg.API.Security.AllowedOrigins)

		p2 := filepath.Join(t.TempDir(), "existing.yaml")
		existing := DefaultConfig(nil, nil)
		existing.Server.Host, existing.API.Security.AllowedDirectories = "127.0.0.1", []string{"/existing"}
		require.NoError(t, Save(existing, p2))
		cfg2, err := LoadOrCreate(p2)
		require.NoError(t, err)
		assert.Equal(t, "127.0.0.1", cfg2.Server.Host)
		assert.Equal(t, []string{"/existing"}, cfg2.API.Security.AllowedDirectories)

		assert.False(t, applyInitDefaultsFromEnv(nil))
		vals := map[string]string{"JAVINIZER_INIT_SERVER_HOST": "  fixture-host  ", "JAVINIZER_INIT_ALLOWED_DIRECTORIES": " /first, ,/second ", "JAVINIZER_INIT_ALLOWED_ORIGINS": " https://example.test, ,https://other.test "}
		c3 := DefaultConfig(nil, nil)
		require.True(t, applyInitDefaultsFromEnv(c3, func(k string) string { return vals[k] }))
		assert.Equal(t, "fixture-host", c3.Server.Host)
		assert.Equal(t, []string{"/first", "/second"}, c3.API.Security.AllowedDirectories)
		assert.Equal(t, []string{"https://example.test", "https://other.test"}, c3.API.Security.AllowedOrigins)
	})

	t.Run("migration and error paths", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "legacy.yaml")
		require.NoError(t, os.WriteFile(p, []byte("config_version: 1\nserver:\n  port: 8088\n"), 0o644))
		cfg, err := LoadOrCreate(p)
		require.NoError(t, err)
		assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)

		pMal := filepath.Join(dir, "mal.yaml")
		require.NoError(t, os.WriteFile(pMal, []byte("server: ["), 0o644))
		c := DefaultConfig(nil, nil)
		c.Server.Port = 18080
		require.NoError(t, Save(c, pMal))
		l, err := Load(pMal)
		require.NoError(t, err)
		assert.Equal(t, 18080, l.Server.Port)
		_, err = Load(filepath.Join(dir, "missing.yaml"))
		require.NoError(t, err)
		badYAML := filepath.Join(dir, "bad.yaml")
		require.NoError(t, os.WriteFile(badYAML, []byte(":\n  [\n"), 0o644))
		_, err = Load(badYAML)
		require.Error(t, err)

		cs := NewConfigStorage(newStatErrFS(afero.NewMemMapFs(), errors.New("stat boom")), noopLockFactory)
		_, err = cs.LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to stat config file")

		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("server:\n  port: 8088\n"), 0o644))
		_, err = NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory).LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to save migrated config")
		_, err = NewConfigStorage(newCountingOpenRenameFS(base, 3, -1), noopLockFactory).LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "failed to re-load migrated config")

		base2 := afero.NewMemMapFs()
		seedCfg := DefaultConfig(nil, nil)
		seedCfg.Logging.Output = ""
		doc, err := configToYAMLDocument(seedCfg)
		require.NoError(t, err)
		seed, err := encodeYAMLDocument(doc)
		require.NoError(t, err)
		require.NoError(t, base2.MkdirAll("/cfg", DirPerm))
		require.NoError(t, afero.WriteFile(base2, "/cfg/c.yaml", seed, 0o644))
		_, err = NewConfigStorage(base2, errLockFactory).LoadOrCreate("/cfg/c.yaml")
		require.ErrorContains(t, err, "lock boom")

		if runtime.GOOS != "windows" {
			ro := filepath.Join(t.TempDir(), "ro")
			require.NoError(t, os.MkdirAll(ro, 0o755))
			require.NoError(t, os.Chmod(ro, 0o500))
			t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
			_, err = LoadOrCreate(filepath.Join(ro, "c.yaml"))
			require.ErrorContains(t, err, "failed to save default config")

			ro2 := filepath.Join(t.TempDir(), "ro2")
			require.NoError(t, os.MkdirAll(ro2, 0o755))
			lp := filepath.Join(ro2, "c.yaml")
			require.NoError(t, os.WriteFile(lp, []byte("server:\n  port: 8088\n"), 0o644))
			require.NoError(t, os.Chmod(ro2, 0o500))
			t.Cleanup(func() { _ = os.Chmod(ro2, 0o755) })
			_, err = LoadOrCreate(lp)
			require.ErrorContains(t, err, "migration failed")
			require.Error(t, Update(filepath.Join(ro, "u.yaml"), func(c *Config) { c.Server.Port = 1 }))

			unrd := filepath.Join(t.TempDir(), "unrd.yaml")
			require.NoError(t, os.WriteFile(unrd, []byte("x"), 0o000))
			t.Cleanup(func() { _ = os.Chmod(unrd, 0o644) })
			require.ErrorContains(t, Update(unrd, func(c *Config) { c.Server.Port = 1 }), "failed to read config file")

			noperm := filepath.Join(t.TempDir(), "np")
			require.NoError(t, os.MkdirAll(noperm, 0o000))
			t.Cleanup(func() { _ = os.Chmod(noperm, 0o755) })
			_, err = LoadOrCreate(filepath.Join(noperm, "c.yaml"))
			require.ErrorContains(t, err, "failed to stat config file")
			_, err = LoadOrCreate(unreachableConfigPath(t))
			require.ErrorContains(t, err, "failed to stat config file")
			_, err = NewConfigStorage(&hookFS{Fs: afero.NewMemMapFs(), onMkdirAll: func(string, os.FileMode) error { return errors.New("mkdir boom") }}, noopLockFactory).createFromEmbedded("/cfg/c.yaml")
			require.ErrorContains(t, err, "failed to create config directory")
		}
	})
}

func runConcurrentConfigUpdates(t *testing.T, writers, updatesPerWriter int) (successful, timeoutErrors, otherErrors, persisted int) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := DefaultConfig(nil, nil)
	cfg.Output.MediaFormat.MaxPosterHeight = 0
	require.NoError(t, Save(cfg, configPath))
	results := make(chan error, writers*updatesPerWriter)
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range updatesPerWriter {
				results <- Update(configPath, func(c *Config) { c.Output.MediaFormat.MaxPosterHeight++ })
			}
		}()
	}
	wg.Wait()
	close(results)
	for updateErr := range results {
		if updateErr == nil {
			successful++
		} else if strings.HasPrefix(updateErr.Error(), "timed out waiting for config lock:") {
			timeoutErrors++
		} else {
			otherErrors++
		}
	}
	reloaded, err := LoadOrCreate(configPath)
	require.NoError(t, err)
	return successful, timeoutErrors, otherErrors, reloaded.Output.MediaFormat.MaxPosterHeight
}

func TestUpdateAndSave_ConcurrencyAndErrors(t *testing.T) {
	if !testing.Short() {
		s, to, other, p := runConcurrentConfigUpdates(t, 4, 25)
		assert.Zero(t, to+other)
		assert.Equal(t, 100, s)
		assert.Equal(t, 100, p)

		s2, to2, other2, p2 := runConcurrentConfigUpdates(t, 100, 1)
		assert.Greater(t, s2, 0)
		assert.Zero(t, other2)
		assert.Equal(t, 100, s2+to2)
		assert.Equal(t, s2, p2)
	}

	p := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, Update(p, func(c *Config) { c.Output.Operation.MoveFiles = true }))
	r, err := LoadOrCreate(p)
	require.NoError(t, err)
	assert.True(t, r.Output.Operation.MoveFiles)
	assert.ErrorContains(t, Update(p, nil), "mutate")

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, []byte("preserved"), 0o600))
	called := false
	err = Update(filepath.Join(blocker, "config.yaml"), func(*Config) { called = true })
	require.False(t, called)
	require.ErrorContains(t, err, "failed to create config directory")
	require.ErrorContains(t, Save(DefaultConfig(nil, nil), filepath.Join(blocker, "config.yaml")), "failed to create config directory")

	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	assert.ErrorContains(t, NewConfigStorage(base, errLockFactory).Save(DefaultConfig(nil, nil), "/cfg/c.yaml"), "lock boom")
	assert.ErrorContains(t, NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory).Save(DefaultConfig(nil, nil), "/cfg/c.yaml"), "failed to write config file")
	assert.ErrorContains(t, NewConfigStorage(&hookFS{Fs: base, onOpenFile: func(string, int, os.FileMode) (afero.File, error) { return nil, errors.New("openfile") }}, noopLockFactory).atomicReplace("/cfg/c.yaml", []byte("x")), "failed to create temp config file")
	assert.ErrorContains(t, NewConfigStorage(newFailFileFS(base, errors.New("w"), nil, nil), noopLockFactory).atomicReplace("/cfg/c.yaml", []byte("x")), "failed to write temp config file")
	assert.ErrorContains(t, NewConfigStorage(newFailFileFS(base, nil, errors.New("s"), nil), noopLockFactory).atomicReplace("/cfg/c.yaml", []byte("x")), "failed to sync temp config file")
	assert.ErrorContains(t, NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory).atomicReplace("/cfg/c.yaml", []byte("x")), "failed to atomically replace config file")
	assert.ErrorContains(t, writeLocked(filepath.Join(t.TempDir(), "nodir", "c.yaml"), DefaultConfig(nil, nil)), "failed to write config file")

	errCh := make(chan error, 3)
	sp := filepath.Join(t.TempDir(), "conc.yaml")
	for i := range 3 {
		go func(port int) {
			cfg := DefaultConfig(nil, nil)
			cfg.Server.Port = port
			errCh <- Save(cfg, sp)
		}(8080 + i)
	}
	for range 3 {
		require.NoError(t, <-errCh)
	}
	_, err = Load(sp)
	require.NoError(t, err)
}

func TestAtomicReplaceAndYAMLHelpers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.yaml")
	require.NoError(t, defaultStorage().atomicReplace(path, []byte("old")))
	require.NoError(t, defaultStorage().atomicReplace(path, []byte("new")))
	got, _ := os.ReadFile(path)
	assert.Equal(t, "new", string(got))

	large := bytesRepeat(64 * 1024)
	require.NoError(t, defaultStorage().atomicReplace(filepath.Join(dir, "large.yaml"), large))
	lg, _ := os.ReadFile(filepath.Join(dir, "large.yaml"))
	assert.Len(t, lg, len(large))

	require.NoError(t, defaultStorage().atomicReplace(filepath.Join(dir, "empty.yaml"), nil))
	em, _ := os.ReadFile(filepath.Join(dir, "empty.yaml"))
	assert.Empty(t, em)

	require.ErrorContains(t, defaultStorage().atomicReplace(unreachableConfigPath(t), []byte("d")), "failed to create temp config file")
	tmpPath := filepath.Join(dir, "tmp.yaml")
	require.NoError(t, os.WriteFile(tmpPath, []byte("via-replace"), 0o644))
	require.NoError(t, defaultStorage().replaceFile(filepath.Join(dir, "dest.yaml"), tmpPath))
	rd, _ := os.ReadFile(filepath.Join(dir, "dest.yaml"))
	assert.Equal(t, "via-replace", string(rd))

	require.NoError(t, syncDir(dir))
	assert.ErrorContains(t, syncDir(filepath.Join(dir, "missing")), "failed to open directory for sync")
	if runtime.GOOS != "windows" {
		if _, err := os.Stat("/dev/null"); err == nil {
			assert.ErrorContains(t, syncDir("/dev/null"), "failed to sync directory")
		}
	}

	orig := defaultScraperPriority
	defaultScraperPriority = nil
	assert.Equal(t, "", getFirstScraperPriorityStatic())
	defaultScraperPriority = orig

	assert.Equal(t, -1, findMappingValueIndex(nil, "k"))
	assert.Nil(t, cloneYAMLNode(nil))
	mergeYAMLNode(nil, nil)
	dst := &yaml.Node{Kind: yaml.DocumentNode}
	mergeYAMLNode(dst, &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "k"}, {Kind: yaml.ScalarNode, Value: "v"}}}}})
	require.Len(t, dst.Content, 1)
	dst2 := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "existing"}}}
	mergeYAMLNode(dst2, &yaml.Node{Kind: yaml.DocumentNode})
	assert.Equal(t, "existing", dst2.Content[0].Value)
	_, err := encodeYAMLDocument(&yaml.Node{Kind: yaml.DocumentNode})
	assert.ErrorContains(t, err, "failed to encode YAML document")
	_, err = parseYAMLDocument(nil)
	assert.ErrorContains(t, err, "invalid YAML document")
}

func bytesRepeat(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'A' + byte(i%26)
	}
	return b
}

func TestConfigLocksAndRetries(t *testing.T) {
	now := time.Now()
	pid, ts, ok := parseConfigLockMetadata("pid=123,time=456")
	require.True(t, ok)
	assert.Equal(t, 123, pid)
	assert.Equal(t, int64(456), ts)
	for _, bad := range []string{"pid=oops,time=456", "pid=123,time=oops", "pid=123"} {
		_, _, ok = parseConfigLockMetadata(bad)
		assert.False(t, ok)
	}
	assert.False(t, isProcessAlive(0))
	assert.False(t, isProcessAlive(-10))
	staleMod := now.Add(-configLockStaleAge - time.Second)
	freshMod := now.Add(-configLockStaleAge / 2)
	assert.True(t, shouldReapConfigLock([]byte("bad"), staleMod, now))
	assert.False(t, shouldReapConfigLock([]byte("bad"), freshMod, now))
	assert.False(t, shouldReapConfigLock([]byte("pid=1,time="+strconvI64(now.UnixNano())), staleMod, now))
	assert.False(t, shouldReapConfigLock([]byte("pid="+strconvI(os.Getpid())+",time="+strconvI64(staleMod.UnixNano())), staleMod, now))
	assert.True(t, shouldReapConfigLock([]byte("pid=999999,time="+strconvI64(staleMod.UnixNano())), staleMod, now))

	t.Run("contention, timeout, and release", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		u1, err := acquireConfigFileLock(p)
		require.NoError(t, err)
		got := make(chan error, 1)
		go func() {
			u2, err := acquireConfigFileLock(p)
			if err == nil {
				u2()
				u2()
			}
			got <- err
		}()
		time.Sleep(2 * configLockWaitInterval)
		select {
		case err := <-got:
			t.Fatalf("acquired while held: %v", err)
		default:
		}
		u1()
		require.NoError(t, <-got)
		releaseConfigFileLock(filepath.Join(t.TempDir(), "config.yaml.lock"), "any")

		lp := filepath.Join(t.TempDir(), "t.yaml")
		require.NoError(t, os.WriteFile(lp+".lock", []byte("transient"), 0o600))
		go func() { time.Sleep(10 * time.Millisecond); _ = os.Remove(lp + ".lock") }()
		u, err := acquireConfigFileLock(lp)
		require.NoError(t, err)
		u()
		require.NoError(t, os.WriteFile(lp+".lock", []byte("pid=1,time="+strconvI64(time.Now().UnixNano())), 0o600))
		prevOpenRace := osOpenFileFunc
		var removedOnce atomic.Bool
		osOpenFileFunc = func(name string, flag int, perm os.FileMode) (*os.File, error) {
			f, e := prevOpenRace(name, flag, perm)
			if os.IsExist(e) && removedOnce.CompareAndSwap(false, true) {
				_ = os.Remove(name)
			}
			return f, e
		}
		uRace, err := acquireConfigFileLock(lp)
		osOpenFileFunc = prevOpenRace
		require.NoError(t, err)
		uRace()

		origTO := configLockTimeout
		configLockTimeout = 150 * time.Millisecond
		t.Cleanup(func() { configLockTimeout = origTO })
		tp := filepath.Join(t.TempDir(), "to.yaml")
		require.NoError(t, os.WriteFile(tp+".lock", []byte(makeConfigLockToken()), 0o600))
		_, err = acquireConfigFileLock(tp)
		require.ErrorContains(t, err, "timed out waiting for config lock")

		if runtime.GOOS != "windows" {
			rp := filepath.Join(t.TempDir(), "ro.yaml")
			require.NoError(t, os.WriteFile(rp+".lock", []byte("pid=99999,time=1000"), 0o000))
			t.Cleanup(func() { _ = os.Chmod(rp+".lock", 0o600) })
			_, err = acquireConfigFileLock(rp)
			require.Error(t, err)
		}
	})

	t.Run("lock write failure cleans up", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		orig := []byte("config_version: 3\n")
		require.NoError(t, os.WriteFile(p, orig, 0o600))
		prevOpen := osOpenFileFunc
		t.Cleanup(func() { osOpenFileFunc = prevOpen })
		osOpenFileFunc = func(name string, flag int, perm os.FileMode) (*os.File, error) {
			f, err := prevOpen(name, flag, perm)
			if err != nil {
				return nil, err
			}
			_ = f.Close()
			return f, nil
		}
		unlock, err := acquireConfigFileLock(p)
		osOpenFileFunc = prevOpen
		require.Nil(t, unlock)
		require.ErrorIs(t, err, os.ErrClosed)
		require.NoFileExists(t, p+".lock")
		u2, err := acquireConfigFileLock(p)
		require.NoError(t, err)
		u2()
	})

	t.Run("retry seams", func(t *testing.T) {
		withRetryEnabled(t)
		dir := t.TempDir()
		f := filepath.Join(dir, "r")
		require.NoError(t, os.WriteFile(f, []byte("pid=1,time=2"), 0o600))

		var calls int32
		prevRm := osRemoveFunc
		t.Cleanup(func() { osRemoveFunc = prevRm })
		osRemoveFunc = func(p string) error {
			if atomic.AddInt32(&calls, 1) < int32(lockRetryAttempts) {
				return errors.New("sharing violation")
			}
			return prevRm(p)
		}
		require.NoError(t, removeWithRetry(f))
		assert.Equal(t, int32(lockRetryAttempts), calls)
		calls = 0
		perm := errors.New("permission denied")
		osRemoveFunc = func(string) error { atomic.AddInt32(&calls, 1); return perm }
		assert.ErrorIs(t, removeWithRetry(f), perm)
		assert.Equal(t, int32(lockRetryAttempts), calls)
		osRemoveFunc = prevRm

		require.NoError(t, os.WriteFile(f, []byte("pid=1,time=2"), 0o600))
		calls = 0
		prevRead := osReadFileFunc
		t.Cleanup(func() { osReadFileFunc = prevRead })
		osReadFileFunc = func(p string) ([]byte, error) {
			if atomic.AddInt32(&calls, 1) < int32(lockRetryAttempts) {
				return nil, errors.New("locked")
			}
			return prevRead(p)
		}
		data, err := readFileWithRetry(f)
		require.NoError(t, err)
		assert.Equal(t, "pid=1,time=2", string(data))
		calls = 0
		osReadFileFunc = prevRead
		_, err = readFileWithRetry(filepath.Join(dir, "absent"))
		assert.True(t, os.IsNotExist(err))
		assert.Zero(t, calls)
		calls = 0
		osReadFileFunc = func(string) ([]byte, error) { atomic.AddInt32(&calls, 1); return nil, perm }
		_, err = readFileWithRetry(f)
		assert.ErrorIs(t, err, perm)
		osReadFileFunc = prevRead

		lp := filepath.Join(dir, "rel.lock")
		require.NoError(t, os.WriteFile(lp, []byte("pid=42,time=99"), 0o600))
		calls = 0
		osRemoveFunc = func(p string) error {
			if atomic.AddInt32(&calls, 1) < int32(lockRetryAttempts) {
				return errors.New("sharing violation")
			}
			return prevRm(p)
		}
		releaseConfigFileLock(lp, "pid=42,time=99")
		assert.NoFileExists(t, lp)
		require.NoError(t, os.WriteFile(lp, []byte("other"), 0o600))
		calls = 0
		releaseConfigFileLock(lp, "mine")
		assert.Zero(t, calls)
		osRemoveFunc = prevRm

		cp := filepath.Join(dir, "c.yaml")
		u, err := acquireConfigFileLock(cp)
		require.NoError(t, err)
		calls = 0
		prevOpen := osOpenFileFunc
		t.Cleanup(func() { osOpenFileFunc = prevOpen })
		osOpenFileFunc = func(name string, flag int, perm os.FileMode) (*os.File, error) {
			switch atomic.AddInt32(&calls, 1) {
			case 1:
				u()
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrExist}
			case 2:
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
			default:
				return prevOpen(name, flag, perm)
			}
		}
		u2, err := acquireConfigFileLock(cp)
		require.NoError(t, err)
		u2()
		assert.Equal(t, int32(3), calls)

		calls = 0
		osOpenFileFunc = func(name string, _ int, _ os.FileMode) (*os.File, error) {
			atomic.AddInt32(&calls, 1)
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
		}
		_, err = acquireConfigFileLock(filepath.Join(dir, "init.yaml"))
		require.ErrorIs(t, err, os.ErrPermission)
		assert.Equal(t, int32(1), calls)
		osOpenFileFunc = prevOpen

		u, err = acquireConfigFileLock(cp)
		require.NoError(t, err)
		calls = 0
		osOpenFileFunc = func(name string, flag int, perm os.FileMode) (*os.File, error) {
			if atomic.AddInt32(&calls, 1) == 1 {
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
			}
			u()
			return prevOpen(name, flag, perm)
		}
		u2, err = acquireConfigFileLock(cp)
		require.NoError(t, err)
		u2()
		osOpenFileFunc = prevOpen

		u, err = acquireConfigFileLock(cp)
		require.NoError(t, err)
		defer u()
		calls = 0
		osOpenFileFunc = func(name string, _ int, _ os.FileMode) (*os.File, error) {
			if atomic.AddInt32(&calls, 1) == 1 {
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrExist}
			}
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
		}
		_, err = acquireConfigFileLock(cp)
		require.ErrorIs(t, err, os.ErrPermission)
		assert.Equal(t, int32(1+lockOpenRetryAttempts), calls)
		osOpenFileFunc = prevOpen

		rf := filepath.Join(dir, "rm.lock")
		require.NoError(t, os.WriteFile(rf, []byte("pid=1,time=1"), 0o600))
		var removed string
		osRemoveFunc = func(p string) error { removed = p; return errors.New("delete pending") }
		require.Error(t, removeLockFile(rf))
		assert.Contains(t, removed, ".releasing.")
		_ = prevRm(removed)
		osRemoveFunc = prevRm

		require.NoError(t, os.WriteFile(rf, []byte("pid=1,time=1"), 0o600))
		prevRen := osRenameFunc
		t.Cleanup(func() { osRenameFunc = prevRen })
		osRenameFunc = func(string, string) error { return errors.New("rename failed") }
		require.NoError(t, removeLockFile(rf))
	})
}

type saveProtocolFs struct {
	afero.Fs
	target, phase   string
	failure         error
	trace           []string
	stages, removed []string
	renames         [][2]string
}

func (fs *saveProtocolFs) OpenFile(name string, flags int, mode os.FileMode) (afero.File, error) {
	f, err := fs.Fs.OpenFile(name, flags, mode)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(name) == filepath.Dir(fs.target) && strings.HasPrefix(filepath.Base(name), "."+filepath.Base(fs.target)+".tmp-") && flags&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL {
		fs.stages = append(fs.stages, name)
		return &saveProtocolFile{File: f, owner: fs}, nil
	}
	return f, nil
}
func (fs *saveProtocolFs) Remove(n string) error {
	fs.removed = append(fs.removed, n)
	return fs.Fs.Remove(n)
}
func (fs *saveProtocolFs) Rename(o, n string) error {
	fs.renames = append(fs.renames, [2]string{o, n})
	return fs.Fs.Rename(o, n)
}

type saveProtocolFile struct {
	afero.File
	owner *saveProtocolFs
}

func (f *saveProtocolFile) Write(p []byte) (int, error) {
	f.owner.trace = append(f.owner.trace, "write")
	if f.owner.phase == "write" {
		n, err := f.File.Write(p[:len(p)/2])
		if err != nil {
			return n, err
		}
		return n, f.owner.failure
	}
	return f.File.Write(p)
}
func (f *saveProtocolFile) Sync() error {
	f.owner.trace = append(f.owner.trace, "sync")
	if f.owner.phase == "sync" {
		return f.owner.failure
	}
	return f.File.Sync()
}
func (f *saveProtocolFile) Close() error {
	f.owner.trace = append(f.owner.trace, "close")
	if err := f.File.Close(); err != nil {
		return err
	}
	if f.owner.phase == "close" {
		return f.owner.failure
	}
	return nil
}

type writeCoreTraceFS struct {
	afero.Fs
	mutations []string
}

func (fs *writeCoreTraceFS) OpenFile(n string, fl int, m os.FileMode) (afero.File, error) {
	fs.mutations = append(fs.mutations, "open-file")
	return fs.Fs.OpenFile(n, fl, m)
}
func (fs *writeCoreTraceFS) MkdirAll(p string, m os.FileMode) error {
	fs.mutations = append(fs.mutations, "mkdir-all")
	return fs.Fs.MkdirAll(p, m)
}
func (fs *writeCoreTraceFS) Remove(p string) error {
	fs.mutations = append(fs.mutations, "remove")
	return fs.Fs.Remove(p)
}
func (fs *writeCoreTraceFS) Rename(o, n string) error {
	fs.mutations = append(fs.mutations, "rename")
	return fs.Fs.Rename(o, n)
}

type writeCoreEncoder struct {
	writer              io.Writer
	encodeErr, closeErr error
	calls               []string
	doc                 *yaml.Node
}

func (e *writeCoreEncoder) Encode(value any) error {
	e.calls = append(e.calls, "encode")
	e.doc = value.(*yaml.Node)
	if _, err := io.WriteString(e.writer, "partial YAML"); err != nil {
		return err
	}
	return e.encodeErr
}
func (e *writeCoreEncoder) Close() error { e.calls = append(e.calls, "close"); return e.closeErr }

func TestSaveProtocolAndWriteCoreContracts(t *testing.T) {
	for _, phase := range []string{"write", "sync", "close"} {
		t.Run("handle_"+phase, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			healthy := NewConfigStorage(afero.NewOsFs(), nil)
			cfg := DefaultConfig(nil, nil)
			require.NoError(t, healthy.Save(cfg, path))
			orig, _ := os.ReadFile(path)
			before := saveProtocolIdentitySnapshot(t, path)
			cfg.Server.Port++
			cause := errors.New("storage handle unavailable")
			fs := &saveProtocolFs{Fs: afero.NewOsFs(), target: path, phase: phase, failure: cause}
			err := NewConfigStorage(fs, nil).Save(cfg, path)
			require.ErrorIs(t, err, cause)
			require.EqualError(t, err, "failed to write config file: failed to "+phase+" temp config file: "+cause.Error())
			assert.Equal(t, fs.stages, fs.removed)
			assert.Empty(t, fs.renames)
			got, _ := os.ReadFile(path)
			assert.Equal(t, orig, got)
			assert.True(t, os.SameFile(before, saveProtocolIdentitySnapshot(t, path)))
			require.NoError(t, healthy.Save(cfg, path))
		})
	}

	for _, target := range []string{"mapping", "malformed", "missing", "directory"} {
		for _, phase := range []string{"encode", "close", "both"} {
			t.Run(target+"/"+phase, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "config.yaml")
				var orig []byte
				switch target {
				case "mapping":
					orig = []byte("# retained comment\nunknown: retained\nserver:\n    port: 1\n")
				case "malformed":
					orig = []byte("server: [")
				case "directory":
					require.NoError(t, os.Mkdir(path, 0o700))
				}
				if orig != nil {
					require.NoError(t, os.WriteFile(path, orig, 0o600))
				}
				cfg := DefaultConfig(nil, nil)
				cfg.Server.Port = 19234
				cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Enabled: false, Cookies: map[string]string{"session": "preserved"}}}
				encodeCause, closeCause := errors.New("encode unavailable"), errors.New("close unavailable")
				enc := &writeCoreEncoder{}
				if phase != "close" {
					enc.encodeErr = encodeCause
				}
				if phase != "encode" {
					enc.closeErr = closeCause
				}
				fs := &writeCoreTraceFS{Fs: afero.NewOsFs()}
				cs := NewConfigStorage(fs, nil)
				unlock, err := cs.acquireLock(path)
				require.NoError(t, err)
				func() {
					defer unlock()
					err = cs.writeConfigLocked(cfg, path, os.ReadFile, configToYAMLDocument, func(w io.Writer) yamlEncoder { enc.writer = w; return enc })
				}()
				if phase == "close" {
					require.ErrorIs(t, err, closeCause)
				} else {
					require.ErrorIs(t, err, encodeCause)
					require.NotErrorIs(t, err, closeCause)
				}
				require.Empty(t, fs.mutations)
				assert.Equal(t, []string{"encode", "close"}, enc.calls)
				if target == "mapping" {
					assert.Equal(t, "retained", navigateToMapping(enc.doc, "unknown").Value)
				}
			})
		}
	}

	p := filepath.Join(t.TempDir(), "id.yaml")
	fs := &writeCoreTraceFS{Fs: afero.NewOsFs()}
	cs := NewConfigStorage(fs, nil)
	cfg := DefaultConfig(nil, nil)
	require.NoError(t, cs.Save(cfg, p))
	before := saveProtocolIdentitySnapshot(t, p)
	fs.mutations = nil
	require.NoError(t, cs.Save(cfg, p))
	assert.Equal(t, []string{"mkdir-all"}, fs.mutations)
	assert.True(t, os.SameFile(before, saveProtocolIdentitySnapshot(t, p)))
	err := cs.writeConfigLocked(cfg, p, func(string) ([]byte, error) { t.Fatal("unexpected read"); return nil, nil }, func(*Config) (*yaml.Node, error) { return nil, errors.New("marshal err") }, defaultYAMLEncoderFactory)
	assert.ErrorContains(t, err, "marshal err")
}
