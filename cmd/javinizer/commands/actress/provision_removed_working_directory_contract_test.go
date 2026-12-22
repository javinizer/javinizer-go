//go:build linux

package actress_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/actress"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestProvisionRemovedWorkingDirectoryRejectsRelativeButAllowsAbsoluteStore(t *testing.T) {
	orig, err := os.Getwd()
	require.NoError(t, err)
	parent := t.TempDir()
	cwd, artifactDir := filepath.Join(parent, "empty-cwd"), filepath.Join(parent, "artifacts")
	require.NoError(t, os.Mkdir(cwd, 0o700))
	require.NoError(t, os.Mkdir(artifactDir, 0o700))
	input := filepath.Join(parent, "evidence.sql")
	const dump = "COPY public.derived_actress (id,name_romaji) FROM stdin;\nremoved-cwd-contract\tRemoved Cwd Contract\n\\.\n"
	require.NoError(t, os.WriteFile(input, []byte(dump), 0o600))
	exec := func(t *testing.T, store string) (string, error) {
		var out bytes.Buffer
		root := &cobra.Command{Use: "test", SilenceErrors: true, SilenceUsage: true, PersistentPreRun: func(*cobra.Command, []string) { t.Fatal("unexpected bootstrap") }}
		root.AddCommand(actress.NewCommand())
		root.SetOut(&out)
		root.SetErr(io.Discard)
		root.SetArgs([]string{"actress", "provision-cache", "--dump", input, "--artifact-dir", store, "--source-url", "https://fixtures.invalid/removed-cwd.sql", "--parser-revision", "removed-cwd-contract-v1", "--observed-at", "2024-02-02T19:05:06Z"})
		err := root.ExecuteContext(t.Context())
		return out.String(), err
	}
	t.Run("missing cwd", func(t *testing.T) {
		t.Chdir(cwd)
		require.NoError(t, os.Remove(cwd))
		_, err := os.Getwd()
		require.ErrorIs(t, err, os.ErrNotExist)
		out, err := exec(t, "artifacts")
		require.ErrorIs(t, err, os.ErrNotExist)
		var se *os.SyscallError
		require.ErrorAs(t, err, &se)
		require.Equal(t, "getwd", se.Syscall)
		require.Empty(t, out)
		entries, err := os.ReadDir(artifactDir)
		require.NoError(t, err)
		require.Empty(t, entries)
		src, err := os.ReadFile(input)
		require.NoError(t, err)
		require.Equal(t, dump, string(src))

		out, err = exec(t, artifactDir)
		require.NoError(t, err)
		var report struct {
			Published      bool   `json:"published"`
			ArtifactSHA256 string `json:"artifact_sha256"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &report))
		require.True(t, report.Published)
		store, err := artifactstore.Open(artifactDir, offline.DefaultLimits().Store)
		require.NoError(t, err)
		defer func() { require.NoError(t, store.Close()) }()
		view, err := store.Load(t.Context())
		require.NoError(t, err)
		require.Equal(t, report.ArtifactSHA256, view.Snapshot.Digest())
		require.Len(t, view.Snapshot.Records(), 1)
		require.Equal(t, "removed-cwd-contract", view.Snapshot.Records()[0].SourceID)
	})
	restored, err := os.Getwd()
	require.NoError(t, err)
	require.Equal(t, orig, restored)
}
