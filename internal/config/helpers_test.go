package config

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type hookFS struct {
	afero.Fs
	onOpen     func(name string) (afero.File, error)
	onOpenFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	onStat     func(name string) (os.FileInfo, error)
	onRemove   func(name string) error
	onRename   func(oldname, newname string) error
	onMkdirAll func(path string, perm os.FileMode) error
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
	onWrite func(p []byte) (int, error)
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

func newCountingFS(base afero.Fs, openFailAfter, renameFailAfter int) (*hookFS, *int) {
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
	}, &renameCount
}

func newCountingOpenRenameFS(base afero.Fs, openFailAfter, renameFailAfter int) afero.Fs {
	fs, _ := newCountingFS(base, openFailAfter, renameFailAfter)
	return fs
}

func newFailFileFS(base afero.Fs, writeErr, syncErr, closeErr error) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: file,
				onWrite: func(p []byte) (int, error) {
					if writeErr != nil {
						return 0, writeErr
					}
					return file.Write(p)
				},
				onSync: func() error {
					if syncErr != nil {
						return syncErr
					}
					return file.Sync()
				},
				onClose: func() error {
					if closeErr != nil {
						return closeErr
					}
					return file.Close()
				},
			}, nil
		},
	}
}

func newStatErrFS(base afero.Fs, err error) afero.Fs {
	return &hookFS{Fs: base, onStat: func(string) (os.FileInfo, error) { return nil, err }}
}

func noopLockFactory(string) (func(), error) { return func() {}, nil }
func errLockFactory(string) (func(), error)  { return nil, errors.New("lock boom") }
func newMemStorage() *ConfigStorage          { return NewConfigStorage(afero.NewMemMapFs(), noopLockFactory) }
func strconvI(v int) string                  { return strconv.Itoa(v) }
func strconvI64(v int64) string              { return strconv.FormatInt(v, 10) }

func withRetryEnabled(t *testing.T) bool {
	t.Helper()
	prev := lockRetryEnabled
	lockRetryEnabled = true
	t.Cleanup(func() { lockRetryEnabled = prev })
	return prev
}

func writeConfigYAML(t *testing.T, cs *ConfigStorage, path, body string) {
	t.Helper()
	require.NoError(t, afero.WriteFile(cs.fs, path, []byte(body), 0o644))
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
	registered map[string]bool
	defaults   map[string]models.ScraperSettings
	priorities map[string]int
}

func (r *staticTestConfigResolver) IsRegistered(name string) bool { return r.registered[name] }
func (r *staticTestConfigResolver) GetAllDefaults() map[string]models.ScraperSettings {
	result := make(map[string]models.ScraperSettings, len(r.defaults))
	for k, v := range r.defaults {
		result[k] = v
	}
	return result
}
func (r *staticTestConfigResolver) GetValidateFn(string) func(*models.ScraperSettings) error {
	return nil
}

func NewTestScraperConfigResolverInterface() models.ScraperConfigResolverInterface {
	return &staticTestConfigResolver{
		registered: map[string]bool{
			"r18dev": true, "dmm": true, "libredmm": true, "mgstage": true,
			"javlibrary": true, "javdb": true, "javbus": true, "jav321": true,
			"tokyohot": true, "aventertainment": true, "dlgetchu": true,
			"caribbeancom": true, "fc2": true, "javstash": true,
		},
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
		priorities: map[string]int{
			"r18dev": 100, "libredmm": 95, "dmm": 90, "javlibrary": 80,
			"javdb": 75, "javbus": 70, "jav321": 65, "mgstage": 55,
			"tokyohot": 50, "aventertainment": 45, "caribbeancom": 40,
			"dlgetchu": 40, "fc2": 35, "javstash": 10,
		},
	}
}

func newEnabledResolver() models.ScraperConfigResolverInterface {
	return &staticTestConfigResolver{
		registered: map[string]bool{"r18dev": true, "dmm": true},
		defaults: map[string]models.ScraperSettings{
			"r18dev": {Enabled: true, Language: "en"},
			"dmm":    {Enabled: false},
		},
	}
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
	migrations = make(map[int]Migration)
	migrationContext = MigrationContext{}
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
		_, ok := profiles[k]
		if ok {
			t.Errorf("profile %q must be absent", k)
		}
	}
}
