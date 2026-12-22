//go:build linux

package testkit

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/javinizer/javinizer-go/internal/config"
)

func runFixtureChild(t *testing.T, testName, marker, tmpDir string) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	args := []string{"-test.run=^" + testName + "$"}
	if coverDir := flag.Lookup("test.gocoverdir"); coverDir != nil && coverDir.Value.String() != "" {
		args = append(args, "-test.gocoverdir="+coverDir.Value.String())
	}
	child := exec.CommandContext(ctx, exe, args...)
	child.Env = append(os.Environ(), marker+"=1", "TMPDIR="+tmpDir)
	out, err := child.CombinedOutput()
	require.NoError(t, ctx.Err(), "%s", out)
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "%s", out)
	require.Equal(t, 1, exitErr.ExitCode(), "%s", out)
	return string(out)
}

func TestCreateTestDepsReportsUnusableDatabaseTempPath(t *testing.T) {
	const marker = "JAVINIZER_TESTKIT_LONG_TMPDIR_CHILD"
	if os.Getenv(marker) == "1" {
		CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
		return
	}
	longDir := t.TempDir()
	for range 4 {
		longDir = filepath.Join(longDir, strings.Repeat("nested-build-output-", 8))
	}
	require.Greater(t, len(longDir), 512)
	require.NoError(t, os.MkdirAll(longDir, 0o700))
	out := runFixtureChild(t, "TestCreateTestDepsReportsUnusableDatabaseTempPath", marker, longDir)
	require.Contains(t, out, "Failed to create test database: failed to connect to database: unable to open database file")
}

func TestCreateTestDepsReportsMigrationWriteLimit(t *testing.T) {
	const marker = "JAVINIZER_TESTKIT_MIGRATION_WRITE_LIMIT_CHILD"
	if os.Getenv(marker) == "1" {
		var prev unix.Rlimit
		require.NoError(t, unix.Getrlimit(unix.RLIMIT_FSIZE, &prev))
		const migrationLimit = 16 * 1024
		require.Greater(t, prev.Cur, uint64(migrationLimit))
		bounded := prev
		bounded.Cur = migrationLimit
		signal.Ignore(unix.SIGXFSZ)
		defer signal.Reset(unix.SIGXFSZ)
		require.NoError(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &bounded))
		defer func() { require.NoError(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &prev)) }()
		CreateTestDeps(t, config.DefaultConfig(nil, nil), "")
		return
	}
	tmp := t.TempDir()
	out := runFixtureChild(t, "TestCreateTestDepsReportsMigrationWriteLimit", marker, tmp)
	require.Contains(t, out, "Failed to migrate test database:")
	require.Contains(t, out, "disk I/O error")
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	require.Empty(t, entries)
}
