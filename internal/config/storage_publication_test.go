package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAtomicReplace_FailuresPreserveCommittedConfig(t *testing.T) {
	for _, stage := range []string{"create", "write", "sync", "close", "rename"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			previous := []byte(fmt.Sprintf("config_version: %d\n# committed bytes\n", CurrentConfigVersion))
			require.NoError(t, defaultStorage().atomicReplace(path, previous))
			before := saveProtocolIdentitySnapshot(t, path)
			failure := errors.New("injected " + stage + " failure")
			fs, renamed, removed := newStageFaultFS(afero.NewOsFs(), stage, failure)
			require.ErrorIs(t, NewConfigStorage(fs, nil).atomicReplace(path, []byte("uncommitted")), failure)
			got, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			assert.Equal(t, previous, got)
			assert.True(t, os.SameFile(before, saveProtocolIdentitySnapshot(t, path)))
			for _, r := range *renamed {
				assert.True(t, r[0] != path && r[1] == path)
			}
			for _, rm := range *removed {
				assert.NotEqual(t, path, rm)
			}
			entries, readDirErr := os.ReadDir(dir)
			require.NoError(t, readDirErr)
			require.True(t, len(entries) == 1 && entries[0].Name() == "config.yaml")
		})
	}
}

type pausedPublicationFs struct {
	afero.Fs
	target         string
	pauseAt, calls int
	ready, resume  chan struct{}
	moved          bool
}

func (fs *pausedPublicationFs) Rename(old, new string) error {
	if old == fs.target {
		fs.moved = true
	}
	if fs.calls++; fs.calls == fs.pauseAt {
		close(fs.ready)
		<-fs.resume
	}
	return fs.Fs.Rename(old, new)
}

func TestAtomicReplace_LeavesDestinationVisibleUntilPublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("old"), FilePerm))
	fs := &pausedPublicationFs{Fs: afero.NewOsFs(), target: path, pauseAt: 1, ready: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- NewConfigStorage(fs, nil).atomicReplace(path, []byte("new")) }()
	waitPublicationSignal(t, fs.ready)
	old, readErr := os.ReadFile(path)
	close(fs.resume)
	require.NoError(t, waitPublicationResult(t, done))
	require.NoError(t, readErr)
	assert.True(t, string(old) == "old" && !fs.moved && fs.calls == 1)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
}

type pausedMissingStatFs struct {
	afero.Fs
	target          string
	paused          atomic.Bool
	missing, resume chan struct{}
}

func (fs *pausedMissingStatFs) Stat(name string) (os.FileInfo, error) {
	info, err := fs.Fs.Stat(name)
	if name == fs.target && os.IsNotExist(err) && fs.paused.CompareAndSwap(false, true) {
		close(fs.missing)
		<-fs.resume
	}
	return info, err
}

func TestLoadOrCreate_PreservesSaveAfterMissingStat(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	fs := &pausedMissingStatFs{Fs: afero.NewOsFs(), target: path, missing: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	var loaded *Config
	go func() { var err error; loaded, err = NewConfigStorage(fs, nil).LoadOrCreate(path); done <- err }()
	waitPublicationSignal(t, fs.missing)
	cfg := DefaultConfig(nil, nil)
	cfg.Logging.Level, cfg.Server.Host = "warn", "127.0.0.1"
	_, prepareErr := Prepare(cfg)
	require.NoError(t, prepareErr)
	err := Save(cfg, path)
	saved, readErr := os.ReadFile(path)
	close(fs.resume)
	require.NoError(t, waitPublicationResult(t, done))
	require.NoError(t, err)
	require.NoError(t, readErr)
	require.NotNil(t, loaded)
	assert.True(t, loaded.Logging.Level == "warn" && loaded.Server.Host == "127.0.0.1")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, saved, got)
}

func TestLoadOrCreate_HoldsLockThroughInitDefaults(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	fs := &pausedPublicationFs{Fs: afero.NewOsFs(), target: path, pauseAt: 2, ready: make(chan struct{}), resume: make(chan struct{})}
	factory, contended, locks := newContendedLockFactory()
	created := make(chan error, 1)
	go func() { _, err := NewConfigStorage(fs, factory).LoadOrCreate(path); created <- err }()
	waitPublicationSignal(t, fs.ready)
	cfg := DefaultConfig(nil, nil)
	cfg.Logging.Level, cfg.Server.Host = "warn", "127.0.0.1"
	saved := make(chan error, 1)
	go func() { saved <- NewConfigStorage(afero.NewOsFs(), factory).Save(cfg, path) }()
	waitPublicationSignal(t, contended)
	select {
	case err := <-saved:
		close(fs.resume)
		_ = waitPublicationResult(t, created)
		t.Fatalf("Save completed before initialization released the lock: %v", err)
	default:
	}
	close(fs.resume)
	require.NoError(t, waitPublicationResult(t, created))
	require.NoError(t, waitPublicationResult(t, saved))
	assert.EqualValues(t, 2, locks.Load())
	got, err := Load(path)
	require.NoError(t, err)
	assert.True(t, got.Logging.Level == "warn" && got.Server.Host == "127.0.0.1")
}

func TestLoadOrCreate_ConcurrentInitializersPreserveWinner(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	fs := &pausedPublicationFs{Fs: afero.NewOsFs(), target: path, pauseAt: 1, ready: make(chan struct{}), resume: make(chan struct{})}
	first := make(chan error, 1)
	go func() { _, err := NewConfigStorage(fs, nil).LoadOrCreate(path); first <- err }()
	waitPublicationSignal(t, fs.ready)
	secondFs := &pausedMissingStatFs{Fs: afero.NewOsFs(), target: path, missing: make(chan struct{}), resume: make(chan struct{})}
	second := make(chan error, 1)
	go func() { _, err := NewConfigStorage(secondFs, nil).LoadOrCreate(path); second <- err }()
	waitPublicationSignal(t, secondFs.missing)
	close(fs.resume)
	require.NoError(t, waitPublicationResult(t, first))
	_, err := LoadOrCreate(path)
	require.NoError(t, err)
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "127.0.0.2")
	committed, err := os.ReadFile(path)
	require.NoError(t, err)
	before := saveProtocolIdentitySnapshot(t, path)
	close(secondFs.resume)
	require.NoError(t, waitPublicationResult(t, second))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	after := saveProtocolIdentitySnapshot(t, path)
	assert.True(t, string(got) == string(committed) && os.SameFile(before, after) && before.ModTime().Equal(after.ModTime()) && fs.calls == 3)
}

func TestLoadOrCreate_InitialConfigIsPublishedOnlyWhenComplete(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	fs := &pausedPublicationFs{Fs: afero.NewOsFs(), target: path, pauseAt: 2, ready: make(chan struct{}), resume: make(chan struct{})}
	factory, contended, _ := newContendedLockFactory()
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := NewConfigStorage(fs, factory).LoadOrCreate(path); first <- err }()
	waitPublicationSignal(t, fs.ready)
	_, partialReadErr := os.ReadFile(path)
	go func() { _, err := NewConfigStorage(afero.NewOsFs(), factory).LoadOrCreate(path); second <- err }()
	waitPublicationSignal(t, contended)
	close(fs.resume)
	require.NoError(t, waitPublicationResult(t, first))
	require.NoError(t, waitPublicationResult(t, second))
	assert.ErrorIs(t, partialReadErr, os.ErrNotExist)
	got, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "0.0.0.0", got.Server.Host)
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.True(t, len(entries) == 1 && entries[0].Name() == "config.yaml")
}

func TestCreateFromEmbedded_EdgeCases(t *testing.T) {
	for _, stage := range []string{"create", "close"} {
		t.Run("stage_"+stage, func(t *testing.T) {
			base, failure := afero.NewMemMapFs(), errors.New("injected staging "+stage+" failure")
			fs, _, _ := newStageFaultFS(base, stage, failure)
			_, err := NewConfigStorage(fs, noopLockFactory).LoadOrCreate("/config.yaml")
			require.ErrorIs(t, err, failure)
			assert.Contains(t, err.Error(), "failed to save default config")
			entries, _ := afero.ReadDir(base, "/")
			assert.Empty(t, entries)
		})
	}
	t.Run("publication_failures", func(t *testing.T) {
		t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
		for _, n := range []int{0, 1, 2} {
			base := afero.NewMemMapFs()
			_, err := NewConfigStorage(newCountingOpenRenameFS(base, -1, n), noopLockFactory).LoadOrCreate("/config.yaml")
			require.ErrorContains(t, err, "rename boom")
			entries, _ := afero.ReadDir(base, "/")
			assert.Empty(t, entries)
		}
	})
	t.Run("lock_recheck_existing_and_reuse", func(t *testing.T) {
		base, failure := afero.NewMemMapFs(), errors.New("injected failure")
		_, err := NewConfigStorage(base, func(string) (func(), error) { return nil, failure }).LoadOrCreate("/config.yaml")
		require.ErrorIs(t, err, failure)
		_, statErr := base.Stat("/config.yaml")
		require.ErrorIs(t, statErr, os.ErrNotExist)

		locked := false
		_, err = NewConfigStorage(newStatErrFS(afero.NewMemMapFs(), failure), func(string) (func(), error) {
			locked = true
			return func() { locked = false }, nil
		}).createFromEmbedded("/config.yaml")
		require.ErrorIs(t, err, failure)
		assert.False(t, locked)

		require.NoError(t, afero.WriteFile(base, "/config.yaml", []byte(fmt.Sprintf("config_version: %d\ndatabase:\n  type: ' SQLITE '\n", CurrentConfigVersion)), FilePerm))
		cfg, err := NewConfigStorage(base, func(string) (func(), error) {
			if locked {
				return nil, errors.New("recursive lock")
			}
			locked = true
			return func() { locked = false }, nil
		}).createFromEmbedded("/config.yaml")
		require.NoError(t, err)
		assert.True(t, cfg.Database.Type == "sqlite" && !locked)

		base2 := afero.NewMemMapFs()
		var reused string
		_, err = NewConfigStorage(&hookFS{Fs: base2, onRename: func(o, n string) error {
			if err := base2.Rename(o, n); err != nil {
				return err
			}
			if n == "/config.yaml" {
				reused = o
				return afero.WriteFile(base2, o, []byte("new owner"), FilePerm)
			}
			return nil
		}}, noopLockFactory).LoadOrCreate("/config.yaml")
		require.NoError(t, err)
		got, _ := afero.ReadFile(base2, reused)
		assert.Equal(t, "new owner", string(got))
	})
	t.Run("readonly_and_basepath_filesystems", func(t *testing.T) {
		if runtime.GOOS != "windows" && os.Getuid() != 0 {
			path := filepath.Join(t.TempDir(), "config # 日本語.yaml")
			cfg := DefaultConfig(nil, nil)
			_, err := Prepare(cfg)
			require.NoError(t, err)
			require.NoError(t, Save(cfg, path))
			dir := filepath.Dir(path)
			require.NoError(t, os.Chmod(path, 0o400))
			require.NoError(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700); _ = os.Chmod(path, FilePerm) })
			got, err := LoadOrCreate(path)
			require.NoError(t, err)
			assert.Equal(t, cfg.Server.Host, got.Server.Host)
		}
		t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
		for _, name := range []string{"config # 日本語.yaml", strings.Repeat("c", 210) + ".yaml"} {
			dir := t.TempDir()
			cs := NewConfigStorage(afero.NewBasePathFs(afero.NewOsFs(), dir), noopLockFactory)
			cfg, err := cs.LoadOrCreate(name)
			require.NoError(t, err)
			loaded, err := cs.Load(name)
			require.NoError(t, err)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.True(t, cfg.Server.Host == "0.0.0.0" && loaded.Server.Host == "0.0.0.0" && len(entries) == 1 && entries[0].Name() == name)
		}
	})
}
