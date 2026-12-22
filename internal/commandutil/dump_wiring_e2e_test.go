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

func seedDumpDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\nh_086mesu00103\tMESU-103\n\\.\n"
	res, err := r18devdump.Import(context.Background(), strings.NewReader(dump), path, r18devdump.ImportOptions{
		SourceURL: "https://example.com/dumps/r18dotdev_dump_2026-04-28.sql.gz", SourceDate: "2026-04-28",
	})
	require.NoError(t, err)
	require.Equal(t, path, res.Path)
	return path
}

func dumpConfig(t *testing.T, dumpPath string) *config.Config {
	t.Helper()
	cfg := &config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "test.db")}}
	cfg.Metadata.R18DevDump.Enabled = true
	cfg.Metadata.R18DevDump.Path = dumpPath
	return cfg
}

func TestOpenR18DevDumpLookup_Branches(t *testing.T) {
	corrupt := filepath.Join(t.TempDir(), "r18dev_dump.db")
	require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))

	disabledCfg := dumpConfig(t, seedDumpDB(t))
	disabledCfg.Metadata.R18DevDump.Enabled = false

	for _, tc := range []struct {
		name    string
		cfg     *config.Config
		chdir   bool
		wantErr string
	}{
		{"nil config", nil, false, ""},
		{"disabled", disabledCfg, false, ""},
		{"absent file ENOENT", dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db")), false, ""},
		{"default path absent", dumpConfig(t, ""), true, ""},
		{"corrupt file", dumpConfig(t, corrupt), false, "failed to open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.chdir {
				t.Chdir(t.TempDir())
			}
			lookup, closer, err := OpenR18DevDumpLookup(tc.cfg)
			assert.Nil(t, lookup)
			assert.Nil(t, closer)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}

	t.Run("stat error not ENOENT", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX non-root permission check required")
		}
		lockedDir := filepath.Join(t.TempDir(), "locked")
		require.NoError(t, os.Mkdir(lockedDir, 0o000))
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })

		lookup, closer, err := OpenR18DevDumpLookup(dumpConfig(t, filepath.Join(lockedDir, "r18dev_dump.db")))
		assert.Nil(t, lookup)
		assert.Nil(t, closer)
		require.ErrorContains(t, err, "cannot stat")
	})
}

func TestE2E_DumpWiring_Dependencies(t *testing.T) {
	t.Run("absent dump leaves closer nil", func(t *testing.T) {
		deps, err := NewDependencies(dumpConfig(t, filepath.Join(t.TempDir(), "does-not-exist.db")))
		require.NoError(t, err)
		defer func() { _ = deps.Close() }()
		assert.Nil(t, deps.r18DumpCloser)
		assert.NotNil(t, deps.ScraperRegistry)
	})

	t.Run("corrupt dump warns without aborting", func(t *testing.T) {
		dir := t.TempDir()
		corrupt := filepath.Join(dir, "r18dev_dump.db")
		require.NoError(t, os.WriteFile(corrupt, []byte("not a sqlite database"), 0o600))
		cfg := dumpConfig(t, corrupt)
		cfg.Database.DSN = filepath.Join(dir, "test.db")
		deps, err := NewDependencies(cfg)
		require.NoError(t, err)
		defer func() { _ = deps.Close() }()
		instance, ok := deps.GetRegistry().GetInstance("r18dev")
		require.True(t, ok)
		require.NotNil(t, instance)
	})
}
