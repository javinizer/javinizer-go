package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type publicationFaultFs struct {
	afero.Fs
	stage   string
	failure error
	renamed [][2]string
	removed []string
}

func (fs *publicationFaultFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if fs.stage == "create" {
		return nil, fs.failure
	}
	f, err := fs.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &publicationFaultFile{File: f, stage: fs.stage, failure: fs.failure}, nil
}
func (fs *publicationFaultFs) Rename(old, new string) error {
	fs.renamed = append(fs.renamed, [2]string{old, new})
	if fs.stage == "rename" {
		return &os.LinkError{Op: "rename", Old: old, New: new, Err: fs.failure}
	}
	return fs.Fs.Rename(old, new)
}
func (fs *publicationFaultFs) Remove(name string) error {
	fs.removed = append(fs.removed, name)
	return fs.Fs.Remove(name)
}

type publicationFaultFile struct {
	afero.File
	stage   string
	failure error
}

func (f *publicationFaultFile) Write(data []byte) (int, error) {
	if f.stage == "write" {
		return 0, f.failure
	}
	return f.File.Write(data)
}
func (f *publicationFaultFile) Sync() error {
	if f.stage == "sync" {
		return f.failure
	}
	return f.File.Sync()
}
func (f *publicationFaultFile) Close() error {
	err := f.File.Close()
	if f.stage == "close" {
		return f.failure
	}
	return err
}

func TestAtomicReplace_FailuresPreserveCommittedConfig(t *testing.T) {
	for _, stage := range []string{"create", "write", "sync", "close", "rename"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			previous := []byte(fmt.Sprintf("config_version: %d\n# committed bytes\n", CurrentConfigVersion))
			require.NoError(t, defaultStorage().atomicReplace(path, previous))
			before, err := publicationFileInfo(path)
			require.NoError(t, err)
			failure := errors.New("injected " + stage + " failure")
			fs := &publicationFaultFs{Fs: afero.NewOsFs(), stage: stage, failure: failure}
			err = NewConfigStorage(fs, nil).atomicReplace(path, []byte("uncommitted"))
			require.ErrorIs(t, err, failure)
			got, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			assert.Equal(t, previous, got)
			after, statErr := publicationFileInfo(path)
			require.NoError(t, statErr)
			assert.True(t, os.SameFile(before, after))
			for _, r := range fs.renamed {
				assert.NotEqual(t, path, r[0])
				assert.Equal(t, path, r[1])
			}
			for _, rm := range fs.removed {
				assert.NotEqual(t, path, rm)
			}
			entries, readDirErr := os.ReadDir(dir)
			require.NoError(t, readDirErr)
			require.Len(t, entries, 1)
			assert.Equal(t, "config.yaml", entries[0].Name())
		})
	}
}

type pausedPublicationFs struct {
	afero.Fs
	target  string
	pauseAt int
	calls   int
	ready   chan struct{}
	resume  chan struct{}
	moved   bool
}

func (fs *pausedPublicationFs) Rename(old, new string) error {
	if old == fs.target {
		fs.moved = true
	}
	fs.calls++
	if fs.calls == fs.pauseAt {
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
	assert.Equal(t, "old", string(old))
	assert.False(t, fs.moved)
	assert.Equal(t, 1, fs.calls)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
}

type pausedMissingStatFs struct {
	afero.Fs
	target  string
	paused  atomic.Bool
	missing chan struct{}
	resume  chan struct{}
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
	go func() {
		var err error
		loaded, err = NewConfigStorage(fs, nil).LoadOrCreate(path)
		done <- err
	}()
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
	assert.Equal(t, "warn", loaded.Logging.Level)
	assert.Equal(t, "127.0.0.1", loaded.Server.Host)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, saved, got)
}

func TestLoadOrCreate_HoldsLockThroughInitDefaults(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	fs := &pausedPublicationFs{Fs: afero.NewOsFs(), target: path, pauseAt: 2, ready: make(chan struct{}), resume: make(chan struct{})}
	var mu sync.Mutex
	var locks atomic.Int32
	contended := make(chan struct{})
	factory := func(string) (func(), error) {
		if locks.Add(1) == 2 {
			close(contended)
		}
		mu.Lock()
		return mu.Unlock, nil
	}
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
	assert.Equal(t, "warn", got.Logging.Level)
	assert.Equal(t, "127.0.0.1", got.Server.Host)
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
	before, err := publicationFileInfo(path)
	require.NoError(t, err)
	close(secondFs.resume)
	require.NoError(t, waitPublicationResult(t, second))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, committed, got)
	after, err := publicationFileInfo(path)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after))
	assert.Equal(t, before.ModTime(), after.ModTime())
	assert.Equal(t, 3, fs.calls)
}

func TestLoadOrCreate_InitialConfigIsPublishedOnlyWhenComplete(t *testing.T) {
	t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
	path := filepath.Join(t.TempDir(), "config.yaml")
	fs := &pausedPublicationFs{Fs: afero.NewOsFs(), target: path, pauseAt: 2, ready: make(chan struct{}), resume: make(chan struct{})}
	var mu sync.Mutex
	var locks atomic.Int32
	contended := make(chan struct{})
	factory := func(string) (func(), error) {
		if locks.Add(1) == 2 {
			close(contended)
		}
		mu.Lock()
		return mu.Unlock, nil
	}
	first := make(chan error, 1)
	go func() { _, err := NewConfigStorage(fs, factory).LoadOrCreate(path); first <- err }()
	waitPublicationSignal(t, fs.ready)
	_, partialReadErr := os.ReadFile(path)
	second := make(chan error, 1)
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
	require.Len(t, entries, 1)
	assert.Equal(t, "config.yaml", entries[0].Name())
}

func TestCreateFromEmbedded_EdgeCases(t *testing.T) {
	for _, stage := range []string{"create", "close"} {
		t.Run("stage_"+stage, func(t *testing.T) {
			base := afero.NewMemMapFs()
			failure := errors.New("injected staging " + stage + " failure")
			_, err := NewConfigStorage(&publicationFaultFs{Fs: base, stage: stage, failure: failure}, noopLockFactory).LoadOrCreate("/config.yaml")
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
		base := afero.NewMemMapFs()
		failure := errors.New("injected failure")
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
		assert.Equal(t, "sqlite", cfg.Database.Type)
		assert.False(t, locked)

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
			assert.Equal(t, "0.0.0.0", cfg.Server.Host)
			loaded, err := cs.Load(name)
			require.NoError(t, err)
			assert.Equal(t, "0.0.0.0", loaded.Server.Host)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, name, entries[0].Name())
		}
	})
}
