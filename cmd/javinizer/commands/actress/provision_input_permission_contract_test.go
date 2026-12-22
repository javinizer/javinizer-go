//go:build darwin || linux

package actress_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

func TestProvisionUnreadableRegularDumpDoesNotPublishAndCanRecover(t *testing.T) {
	const dump = "COPY public.derived_actress (id,name_romaji) FROM stdin;\npermission-contract\tPermission Contract\n\\.\n"
	dir, input := t.TempDir(), filepath.Join(t.TempDir(), "evidence.sql")
	require.NoError(t, os.Chmod(dir, 0o700))
	require.NoError(t, os.WriteFile(input, []byte(dump), 0o600))
	require.NoError(t, os.Chmod(input, 0o000))
	t.Cleanup(func() { require.NoError(t, os.Chmod(input, 0o600)) })
	probe, err := os.Open(input)
	if err == nil {
		require.NoError(t, probe.Close())
		t.Skip("runner bypasses file read permissions")
	}
	require.ErrorIs(t, err, os.ErrPermission)
	before, err := os.Lstat(input)
	require.True(t, err == nil && before.Mode().IsRegular())

	execute := func() (string, error) {
		var out bytes.Buffer
		root := &cobra.Command{Use: "test", SilenceErrors: true, SilenceUsage: true, PersistentPreRun: func(*cobra.Command, []string) { t.Fatal("unexpected bootstrap") }}
		root.AddCommand(actress.NewCommand())
		root.SetOut(&out)
		root.SetErr(io.Discard)
		root.SetArgs([]string{"actress", "provision-cache", "--dump", input, "--artifact-dir", dir, "--source-url", "https://fixtures.invalid/permission.sql", "--parser-revision", "permission-contract-v1", "--observed-at", "2024-02-02T19:05:06Z"})
		err := root.ExecuteContext(t.Context())
		return out.String(), err
	}
	out, err := execute()
	require.ErrorIs(t, err, os.ErrPermission)
	require.ErrorContains(t, err, "open uncompressed dump:")
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.True(t, pathErr.Path == input && pathErr.Op == "open" && out == "")
	entries, err := os.ReadDir(dir)
	require.True(t, err == nil && len(entries) == 0)
	after, err := os.Lstat(input)
	require.True(t, err == nil && os.SameFile(before, after) && after.Mode().Perm() == 0)

	require.NoError(t, os.Chmod(input, 0o600))
	out, err = execute()
	require.NoError(t, err)
	var r struct {
		Published       bool   `json:"published"`
		FilesSynced     bool   `json:"files_synced"`
		DirectorySynced bool   `json:"directory_synced"`
		ArtifactSHA256  string `json:"artifact_sha256"`
		SourceSHA256    string `json:"source_sha256"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	require.True(t, r.Published && r.FilesSynced && r.DirectorySynced)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(dump))), r.SourceSHA256)
	store, err := artifactstore.Open(dir, offline.DefaultLimits().Store)
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	view, err := store.Load(t.Context())
	require.NoError(t, err)
	recs := view.Snapshot.Records()
	require.True(t, r.ArtifactSHA256 == view.Snapshot.Digest() && len(recs) == 1 && recs[0].SourceID == "permission-contract" && recs[0].Source == "r18dev")
	src, err := os.ReadFile(input)
	require.True(t, err == nil && string(src) == dump)
}
