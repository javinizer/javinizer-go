package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type hookFS struct {
	afero.Fs
	onOpen     func(string) (afero.File, error)
	onOpenFile func(string, int, os.FileMode) (afero.File, error)
	onStat     func(string) (os.FileInfo, error)
	onRemove   func(string) error
	onRename   func(string, string) error
	onMkdirAll func(string, os.FileMode) error
}

func (f *hookFS) Open(n string) (afero.File, error) {
	if f.onOpen != nil {
		return f.onOpen(n)
	}
	return f.Fs.Open(n)
}
func (f *hookFS) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	if f.onOpenFile != nil {
		return f.onOpenFile(n, flag, perm)
	}
	return f.Fs.OpenFile(n, flag, perm)
}
func (f *hookFS) Stat(n string) (os.FileInfo, error) {
	if f.onStat != nil {
		return f.onStat(n)
	}
	return f.Fs.Stat(n)
}
func (f *hookFS) Remove(n string) error {
	if f.onRemove != nil {
		return f.onRemove(n)
	}
	return f.Fs.Remove(n)
}
func (f *hookFS) Rename(o, n string) error {
	if f.onRename != nil {
		return f.onRename(o, n)
	}
	return f.Fs.Rename(o, n)
}
func (f *hookFS) MkdirAll(p string, perm os.FileMode) error {
	if f.onMkdirAll != nil {
		return f.onMkdirAll(p, perm)
	}
	return f.Fs.MkdirAll(p, perm)
}

type hookFile struct {
	afero.File
	onWrite func([]byte) (int, error)
	onSync  func() error
	onClose func() error
}

func (f *hookFile) Write(p []byte) (int, error) {
	if f.onWrite != nil {
		return f.onWrite(p)
	}
	return f.File.Write(p)
}
func (f *hookFile) Sync() error {
	if f.onSync != nil {
		return f.onSync()
	}
	return f.File.Sync()
}
func (f *hookFile) Close() error {
	if f.onClose != nil {
		return f.onClose()
	}
	return f.File.Close()
}

type testYAMLEncoder struct {
	writer              io.Writer
	payload             string
	encodeErr, closeErr error
	calls               []string
	doc                 *yaml.Node
}

func (e *testYAMLEncoder) Encode(v any) error {
	e.calls = append(e.calls, "encode")
	if n, ok := v.(*yaml.Node); ok {
		e.doc = n
	}
	if e.writer != nil && e.payload != "" {
		if _, err := io.WriteString(e.writer, e.payload); err != nil {
			return err
		}
	}
	return e.encodeErr
}
func (e *testYAMLEncoder) Close() error { e.calls = append(e.calls, "close"); return e.closeErr }

func newCountingOpenRenameFS(base afero.Fs, openFailAfter, renameFailAfter int) afero.Fs {
	openCount, renameCount := 0, 0
	return &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			openCount++
			if openFailAfter >= 0 && openCount > openFailAfter {
				return nil, errors.New("open boom")
			}
			return base.Open(name)
		},
		onRename: func(o, n string) error {
			renameCount++
			if renameFailAfter >= 0 && renameCount > renameFailAfter {
				return errors.New("rename boom")
			}
			return base.Rename(o, n)
		},
	}
}

func newStageFaultFS(base afero.Fs, stage string, failure error) (*hookFS, *[][2]string, *[]string) {
	var renamed [][2]string
	var removed []string
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if stage == "create" {
				return nil, failure
			}
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: file,
				onWrite: func(p []byte) (int, error) {
					if stage == "write" {
						return 0, failure
					}
					return file.Write(p)
				},
				onSync: func() error {
					if stage == "sync" {
						return failure
					}
					return file.Sync()
				},
				onClose: func() error {
					err := file.Close()
					if stage == "close" {
						return failure
					}
					return err
				},
			}, nil
		},
		onRename: func(o, n string) error {
			renamed = append(renamed, [2]string{o, n})
			if stage == "rename" {
				return &os.LinkError{Op: "rename", Old: o, New: n, Err: failure}
			}
			return base.Rename(o, n)
		},
		onRemove: func(name string) error {
			removed = append(removed, name)
			return base.Remove(name)
		},
	}, &renamed, &removed
}

func newFailFileFS(base afero.Fs, writeErr, syncErr, closeErr error) afero.Fs {
	var stage string
	var err error
	switch {
	case writeErr != nil:
		stage, err = "write", writeErr
	case syncErr != nil:
		stage, err = "sync", syncErr
	case closeErr != nil:
		stage, err = "close", closeErr
	}
	fs, _, _ := newStageFaultFS(base, stage, err)
	return fs
}

func newStatErrFS(base afero.Fs, err error) afero.Fs {
	return &hookFS{Fs: base, onStat: func(string) (os.FileInfo, error) { return nil, err }}
}

func newContendedLockFactory() (func(string) (func(), error), <-chan struct{}, *atomic.Int32) {
	var mu sync.Mutex
	var locks atomic.Int32
	contended := make(chan struct{})
	return func(string) (func(), error) {
		if locks.Add(1) == 2 {
			close(contended)
		}
		mu.Lock()
		return mu.Unlock, nil
	}, contended, &locks
}

func swapVar[T any](t *testing.T, dst *T, val T) T {
	t.Helper()
	prev := *dst
	*dst = val
	t.Cleanup(func() { *dst = prev })
	return prev
}

func noopLockFactory(string) (func(), error) { return func() {}, nil }
func errLockFactory(string) (func(), error)  { return nil, errors.New("lock boom") }
func newMemStorage() *ConfigStorage          { return NewConfigStorage(afero.NewMemMapFs(), noopLockFactory) }
func strconvI(v int) string                  { return strconv.Itoa(v) }
func strconvI64(v int64) string              { return strconv.FormatInt(v, 10) }

func withRetryEnabled(t *testing.T) {
	t.Helper()
	swapVar(t, &lockRetryEnabled, true)
}

func writeConfigYAML(t *testing.T, cs *ConfigStorage, path, body string) {
	t.Helper()
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(body), 0o644))
}

func sparseSaveTest(t *testing.T, initial string, names []string, defs map[string]models.ScraperSettings, edit func(*Config)) (string, *Config) {
	t.Helper()
	cs := newMemStorage()
	path := "/cfg/config.yaml"
	writeConfigYAML(t, cs, path, initial)
	cfg := DefaultConfig(nil, nil)
	edit(cfg)
	ctx, err := BuildSparseSaveContextWithScrapers(names, defs)
	require.NoError(t, err)
	require.NoError(t, cs.SaveSparse(cfg, path, ctx))
	raw, err := afero.ReadFile(cs.fs, path)
	require.NoError(t, err)
	loaded, err := cs.Load(path)
	require.NoError(t, err)
	return string(raw), loaded
}

func mustParseYAML(t *testing.T, data string) *yaml.Node {
	t.Helper()
	doc, err := parseYAMLDocument([]byte(data))
	require.NoError(t, err)
	return doc
}

func unreachableConfigPath(t *testing.T) string {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "blocked")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
	return filepath.Join(blocker, "config.yaml")
}

func publicationFileInfo(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return nil, statErr
	}
	return info, closeErr
}

func saveProtocolIdentitySnapshot(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := publicationFileInfo(path)
	require.NoError(t, err)
	return info
}

func waitPublicationSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the scheduled filesystem operation")
	}
}

func waitPublicationResult(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for config publication (possible recursive lock)")
		return nil
	}
}

type staticTestConfigResolver struct {
	registered  map[string]bool
	defaults    map[string]models.ScraperSettings
	validateFns map[string]func(*models.ScraperSettings) error
}

func (r *staticTestConfigResolver) IsRegistered(name string) bool {
	if r.registered != nil {
		return r.registered[name]
	}
	_, ok := r.defaults[name]
	return ok
}
func (r *staticTestConfigResolver) GetAllDefaults() map[string]models.ScraperSettings {
	result := make(map[string]models.ScraperSettings, len(r.defaults))
	for k, v := range r.defaults {
		result[k] = v
	}
	return result
}
func (r *staticTestConfigResolver) GetValidateFn(name string) func(*models.ScraperSettings) error {
	return r.validateFns[name]
}

func NewTestScraperConfigResolverInterface() models.ScraperConfigResolverInterface {
	return &staticTestConfigResolver{
		defaults: map[string]models.ScraperSettings{
			"r18dev":          {Enabled: true, Language: "en", UserAgent: DefaultUserAgent, RespectRetryAfter: boolPtr(true)},
			"dmm":             {Enabled: false},
			"libredmm":        {Enabled: false, RateLimit: 1000, BaseURL: "https://www.libredmm.com"},
			"mgstage":         {Enabled: false, RateLimit: 1000},
			"javlibrary":      {Enabled: false, Language: "en", RateLimit: 1000, BaseURL: "http://www.javlibrary.com"},
			"javdb":           {Enabled: false, RateLimit: 1000, BaseURL: "https://javdb.com"},
			"javbus":          {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://www.javbus.com"},
			"jav321":          {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://jp.jav321.com"},
			"tokyohot":        {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://www.tokyo-hot.com"},
			"aventertainment": {Enabled: false, Language: "en", RateLimit: 1000, BaseURL: "https://www.aventertainments.com"},
			"dlgetchu":        {Enabled: false, RateLimit: 1000, BaseURL: "http://dl.getchu.com"},
			"caribbeancom":    {Enabled: false, Language: "ja", RateLimit: 1000, BaseURL: "https://www.caribbeancom.com"},
			"fc2":             {Enabled: false, RateLimit: 1000, BaseURL: "https://adult.contents.fc2.com"},
			"javstash":        {Enabled: false, Language: "en", RateLimit: 1000, BaseURL: "https://javstash.org/graphql"},
		},
	}
}

func newEnabledResolver() models.ScraperConfigResolverInterface {
	return &staticTestConfigResolver{defaults: map[string]models.ScraperSettings{"r18dev": {Enabled: true, Language: "en"}, "dmm": {Enabled: false}}}
}

func scraperDefaultsForTest() map[string]models.ScraperSettings {
	return map[string]models.ScraperSettings{
		"r18dev":   {Enabled: true, Language: "en", UserAgent: DefaultUserAgent, RespectRetryAfter: boolPtr(true)},
		"dmm":      {Enabled: false},
		"javdb":    {Enabled: false, RateLimit: 1000, BaseURL: "https://javdb.com"},
		"libredmm": {Enabled: false, RateLimit: 1000, BaseURL: "https://www.libredmm.com"},
	}
}

func scraperNamesForTest() []string { return []string{"r18dev", "dmm", "javdb", "libredmm"} }

func resetMigrations() {
	migrationMu.Lock()
	migrations, migrationContext = make(map[int]Migration), MigrationContext{}
	migrationMu.Unlock()
}
func restoreRealMigrations() { RegisterMigration(NewLegacyMigration()) }

type mockMigration struct {
	fromVersions []int
	toVersion    int
	description  string
	migrateFn    func(*Config) error
}

func (m *mockMigration) FromVersions() []int { return m.fromVersions }
func (m *mockMigration) ToVersion() int      { return m.toVersion }
func (m *mockMigration) Description() string { return m.description }
func (m *mockMigration) Migrate(cfg *Config) error {
	if m.migrateFn != nil {
		return m.migrateFn(cfg)
	}
	return nil
}

func assertProfileKeys(t *testing.T, profiles map[string]models.ProxyProfile, wantKeys, notKeys []string) {
	t.Helper()
	for _, k := range wantKeys {
		_, ok := profiles[k]
		if !ok {
			t.Errorf("expected profile %q", k)
		}
	}
	for _, k := range notKeys {
		if _, ok := profiles[k]; ok {
			t.Errorf("profile %q must be absent", k)
		}
	}
}
