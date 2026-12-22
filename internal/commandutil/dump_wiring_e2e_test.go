package commandutil

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedDumpDB creates a real r18.dev dump sidecar database on disk and returns
// its path. The dump contains a known IPX-535 -> 118ipx00535 mapping.
func seedDumpDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n" +
		"118ipx00535\tIPX-535\n" +
		"h_086mesu00103\tMESU-103\n" +
		"\\.\n"
	res, err := r18devdump.Import(context.Background(), strings.NewReader(dump), path, r18devdump.ImportOptions{
		SourceURL:  "https://example.com/dumps/r18dotdev_dump_2026-04-28.sql.gz",
		SourceDate: "2026-04-28",
	})
	require.NoError(t, err, "Import should succeed")
	require.Equal(t, path, res.Path)
	return path
}

// dumpConfig builds a minimal config with the r18.dev dump sidecar enabled and
// pointed at the given path.
func dumpConfig(t *testing.T, dumpPath string) *config.Config {
	t.Helper()
	cfg := &config.Config{
		Database: config.DatabaseConfig{
			Type: "sqlite",
			DSN:  filepath.Join(t.TempDir(), "test.db"),
		},
	}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = dumpPath
	return cfg
}

// TestOpenR18DevDumpLookup_Branches covers the edge paths of the wiring
// helper: nil config, disabled feature, a non-ENOENT stat error (permission
// denied), and an unreadable dump file (Open failure). nil-cfg/disabled/ENOENT
// return (nil, nil, nil) — the clean HTTP fallback path. Real filesystem/Open
// errors are surfaced as a non-nil error (not downgraded to a clean miss) so a
// broken dump setup is diagnosable.
func TestOpenR18DevDumpLookup_Branches(t *testing.T) {
	t.Run("nil config", func(t *testing.T) {
		lookup, closer, err := OpenR18DevDumpLookup(nil)
		assert.Nil(t, lookup)
		assert.Nil(t, closer)
		assert.NoError(t, err)
	})

	t.Run("disabled", func(t *testing.T) {
		cfg := dumpConfig(t, seedDumpDB(t))
		cfg.Metadata.R18DevDump.Enabled = false
		lookup, closer, err := OpenR18DevDumpLookup(cfg)
		assert.Nil(t, lookup)
		assert.Nil(t, closer)
		assert.NoError(t, err)
	})

	t.Run("absent file is a clean fallback (ENOENT)", func(t *testing.T) {
		cfg := dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db"))
		lookup, closer, err := OpenR18DevDumpLookup(cfg)
		assert.Nil(t, lookup)
		assert.Nil(t, closer)
		assert.NoError(t, err, "ENOENT must be a clean fallback, not an error")
	})

	t.Run("stat error not ENOENT (unreadable parent dir)", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX permission bits don't block os.Stat on Windows")
		}
		if os.Geteuid() == 0 {
			t.Skip("running as root bypasses permission checks")
		}
		// Point the path at a file inside a directory with no read/execute
		// permission: os.Stat fails with a non-ENOENT error (permission denied).
		dir := t.TempDir()
		lockedDir := filepath.Join(dir, "locked")
		require.NoError(t, os.Mkdir(lockedDir, 0o000))
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })

		cfg := dumpConfig(t, filepath.Join(lockedDir, "r18dev_dump.db"))
		lookup, closer, err := OpenR18DevDumpLookup(cfg)
		assert.Nil(t, lookup)
		assert.Nil(t, closer)
		require.Error(t, err, "non-ENOENT stat error must be surfaced, not downgraded")
		assert.Contains(t, err.Error(), "cannot stat")
	})

	t.Run("open failure (corrupt file)", func(t *testing.T) {
		dir := t.TempDir()
		corrupt := filepath.Join(dir, "r18dev_dump.db")
		// A non-empty, non-SQLite file: Open must fail to parse the header.
		require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))
		cfg := dumpConfig(t, corrupt)
		lookup, closer, err := OpenR18DevDumpLookup(cfg)
		assert.Nil(t, lookup)
		assert.Nil(t, closer)
		require.Error(t, err, "a corrupt dump file must surface an error")
		assert.Contains(t, err.Error(), "failed to open")
	})
}

// TestE2E_DumpWiring_BootstrapAbsentDumpIsNil verifies that when the dump file
// does not exist, the bootstrap gracefully leaves the closer nil (HTTP fallback
// path) rather than erroring. This is the default state for users who haven't
// run `javinizer dump download` yet.
func TestE2E_DumpWiring_BootstrapAbsentDumpIsNil(t *testing.T) {
	cfg := dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db"))

	deps, err := NewDependencies(cfg)
	require.NoError(t, err, "absent dump should not fail bootstrap")
	defer func() { _ = deps.Close() }()

	assert.Nil(t, deps.r18DumpCloser, "r18DumpCloser should be nil when dump file is absent")
	assert.NotNil(t, deps.ScraperRegistry, "registry should still initialize")
}

// TestOpenR18DevDumpLookup_DefaultPath covers the branch where rc.Path is
// empty, so the default relative path (data/r18dev/r18dev_dump.db) is used.
// By chdir-ing into a temp dir, the default path resolves to a non-existent
// location → clean ENOENT fallback.
func TestOpenR18DevDumpLookup_DefaultPath(t *testing.T) {
	cfg := &config.Config{
		Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "test.db")},
	}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = "" // exercise the default-path branch

	t.Chdir(t.TempDir()) // default relative path won't exist here
	lookup, closer, err := OpenR18DevDumpLookup(cfg)
	assert.Nil(t, lookup, "default path absent → clean fallback")
	assert.Nil(t, closer)
	assert.NoError(t, err, "ENOENT on default path must be a clean fallback")
}

// TestE2E_NewDependencies_CorruptDumpWarned covers the dumpErr warn branch in
// NewDependenciesWithOptions (line 158-164): a corrupt dump file surfaces a
// warning but bootstrap continues via HTTP fallback.
func TestE2E_NewDependencies_CorruptDumpWarned(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "r18dev_dump.db")
	require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))
	cfg := dumpConfig(t, corrupt)
	// Use a separate DB DSN so we don't collide with other tests.
	cfg.Database.DSN = filepath.Join(dir, "test.db")

	deps, err := NewDependencies(cfg)
	require.NoError(t, err, "corrupt dump should warn but not abort bootstrap")
	defer func() { _ = deps.Close() }()

	// The r18dev scraper must still be registered (HTTP fallback path).
	reg := deps.GetRegistry()
	instance, ok := reg.GetInstance("r18dev")
	require.True(t, ok, "r18dev scraper should be registered despite corrupt dump")
	require.NotNil(t, instance)
}
