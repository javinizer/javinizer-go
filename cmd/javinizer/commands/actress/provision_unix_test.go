//go:build darwin || linux

package actress

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const provisionFixture = "COPY public.derived_actress (id,name_romaji) FROM stdin;\nsynthetic-001\tSynthetic Name\n\\.\n"

func provisionFixtureOptions(t *testing.T) provisionOptions {
	t.Helper()
	opts := validProvisionOptions()
	opts.artifactDir = t.TempDir()
	opts.dumpPath = filepath.Join(t.TempDir(), "synthetic.sql")
	require.NoError(t, os.WriteFile(opts.dumpPath, []byte(provisionFixture), 0o600))
	return opts
}

func TestProvisionCommandConvertsAndPublishesWithoutBootstrap(t *testing.T) {
	opts := provisionFixtureOptions(t)
	var out bytes.Buffer
	root := &cobra.Command{Use: "test", PersistentPreRun: func(*cobra.Command, []string) { t.Fatal("unexpected bootstrap") }}
	root.AddCommand(NewCommand())
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"actress", "provision-cache", "--dump", opts.dumpPath, "--artifact-dir", opts.artifactDir, "--source-url", opts.sourceURL, "--parser-revision", opts.parserRevision, "--observed-at", opts.observedAt})
	require.NoError(t, root.ExecuteContext(t.Context()))
	store, err := artifactstore.Open(opts.artifactDir, offline.DefaultLimits().Store)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	view, err := store.Load(t.Context())
	require.NoError(t, err)
	recs := view.Snapshot.Records()
	require.Len(t, recs, 1)
	require.Equal(t, "r18dev", recs[0].Source)
	require.Equal(t, "synthetic-001", recs[0].SourceID)
	require.Equal(t, "Synthetic Name", recs[0].Metadata.Aliases[0])
	require.Equal(t, "2024-02-02T19:05:06Z", recs[0].Provenance.ObservedAt.Format("2006-01-02T15:04:05Z07:00"))
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(provisionFixture))), view.Manifest.Source.SHA256)
	require.Equal(t, int64(len(provisionFixture)), view.Manifest.Source.Bytes)
	var report map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Equal(t, true, report["published"])
	require.Equal(t, true, report["directory_synced"])
	require.Equal(t, view.Snapshot.Digest(), report["artifact_sha256"])
	entries, err := os.ReadDir(filepath.Dir(opts.dumpPath))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "synthetic.sql", entries[0].Name())
}

func TestProvisionRejectsInvalidInputWithoutPublishing(t *testing.T) {
	for _, kind := range []string{"missing-dir", "writable-dir", "missing-dump", "symlink-dump", "directory-dump", "fifo-dump", "compressed", "malformed", "oversized", "secret-url", "empty"} {
		t.Run(kind, func(t *testing.T) {
			opts := provisionFixtureOptions(t)
			switch kind {
			case "missing-dir":
				opts.artifactDir = filepath.Join(opts.artifactDir, "not-created")
			case "writable-dir":
				require.NoError(t, os.Chmod(opts.artifactDir, 0o777))
			case "missing-dump":
				opts.dumpPath += ".missing"
			case "symlink-dump":
				require.NoError(t, os.Symlink(opts.dumpPath, opts.dumpPath+".link"))
				opts.dumpPath += ".link"
			case "directory-dump":
				opts.dumpPath = filepath.Dir(opts.dumpPath)
			case "fifo-dump":
				opts.dumpPath += ".fifo"
				require.NoError(t, unix.Mkfifo(opts.dumpPath, 0o600))
			case "compressed":
				var gz bytes.Buffer
				w := gzip.NewWriter(&gz)
				_, _ = w.Write([]byte(provisionFixture))
				require.NoError(t, w.Close())
				require.NoError(t, os.WriteFile(opts.dumpPath, gz.Bytes(), 0o600))
			case "malformed":
				require.NoError(t, os.WriteFile(opts.dumpPath, []byte("COPY public.derived_actress (id,name_romaji) FROM stdin;\nbroken-row\n\\.\n"), 0o600))
			case "oversized":
				require.NoError(t, os.Truncate(opts.dumpPath, offline.DefaultLimits().Source.MaxInputBytes+1))
			case "secret-url":
				opts.sourceURL += "?token=do-not-persist"
			case "empty":
				require.NoError(t, os.WriteFile(opts.dumpPath, nil, 0o600))
			}
			var out bytes.Buffer
			require.Error(t, runProvisionCache(t.Context(), &out, opts))
			require.Zero(t, out.Len())
			_, err := os.Stat(filepath.Join(opts.artifactDir, "current.json"))
			require.True(t, os.IsNotExist(err))
			_, err = os.Stat(filepath.Join(opts.artifactDir, ".writer.lock"))
			require.True(t, os.IsNotExist(err))
			if kind == "missing-dir" {
				_, err := os.Stat(opts.artifactDir)
				require.True(t, os.IsNotExist(err))
			}
			if kind == "writable-dir" {
				info, err := os.Stat(opts.artifactDir)
				require.NoError(t, err)
				require.Equal(t, os.FileMode(0o777), info.Mode().Perm())
			}
		})
	}
}

func TestProvisionRefusesForeignStoreEntryWithoutRetry(t *testing.T) {
	opts := provisionFixtureOptions(t)
	require.NoError(t, os.WriteFile(filepath.Join(opts.artifactDir, "foreign.txt"), []byte("retained"), 0o600))
	var out bytes.Buffer
	require.ErrorContains(t, runProvisionCache(t.Context(), &out, opts), "did not replace current")
	var report map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Equal(t, false, report["published"])
	require.Equal(t, false, report["commit_attempted"])
	data, err := os.ReadFile(filepath.Join(opts.artifactDir, "foreign.txt"))
	require.NoError(t, err)
	require.Equal(t, "retained", string(data))
}

func TestOpenProvisionInputFilesystemInterleavings(t *testing.T) {
	const source, changed = "source", "target"
	const identityError = "dump identity, type or size changed while opening"
	remove := func(t *testing.T, p string) { require.NoError(t, os.Remove(p)) }
	grow := func(t *testing.T, p string) {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
		require.NoError(t, err)
		t.Cleanup(func() { _ = f.Close() })
		n, err := f.WriteString("!")
		require.NoError(t, err)
		require.Equal(t, 1, n)
		require.NoError(t, f.Close())
	}
	replace := func(kind string) func(*testing.T, string) {
		return func(t *testing.T, p string) {
			require.NoError(t, os.Rename(p, p+".original"))
			switch kind {
			case "regular":
				require.NoError(t, os.WriteFile(p, []byte(changed), 0o600))
			case "symlink":
				require.NoError(t, os.Symlink(p+".target", p))
			case "symlink-original":
				require.NoError(t, os.Symlink(p+".original", p))
			case "directory":
				require.NoError(t, os.Mkdir(p, 0o700))
			case "fifo":
				require.NoError(t, unix.Mkfifo(p, 0o600))
			}
		}
	}
	for _, tc := range []struct {
		name                  string
		beforeOpen, afterOpen func(*testing.T, string)
		wantErr               error
		wantOp                string
		wantChange            bool
	}{
		{name: "unchanged"},
		{name: "disappears_before", beforeOpen: remove, wantErr: os.ErrNotExist, wantOp: "open"},
		{name: "symlink_before", beforeOpen: replace("symlink"), wantErr: unix.ELOOP, wantOp: "open"},
		{name: "regular_before", beforeOpen: replace("regular"), wantChange: true},
		{name: "directory_before", beforeOpen: replace("directory"), wantChange: true},
		{name: "fifo_before", beforeOpen: replace("fifo"), wantChange: true},
		{name: "grows_before", beforeOpen: grow, wantChange: true},
		{name: "disappears_after", afterOpen: remove, wantErr: os.ErrNotExist, wantOp: "lstat"},
		{name: "regular_after", afterOpen: replace("regular"), wantChange: true},
		{name: "symlink_after", afterOpen: replace("symlink"), wantChange: true},
		{name: "symlink_original_after", afterOpen: replace("symlink-original"), wantChange: true},
		{name: "directory_after", afterOpen: replace("directory"), wantChange: true},
		{name: "fifo_after", afterOpen: replace("fifo"), wantChange: true},
		{name: "grows_after", afterOpen: grow, wantChange: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "dump.sql")
			require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
			require.NoError(t, os.WriteFile(path+".target", []byte(changed), 0o600))
			initial, err := os.Lstat(path)
			require.NoError(t, err)
			var opened *os.File
			var openErr error
			calls := 0
			input, err := openProvisionInputWithOpenFile(path, int64(len(source)), func(name string, flag int, perm os.FileMode) (*os.File, error) {
				calls++
				require.Equal(t, 1, calls)
				require.Equal(t, path, name)
				require.Equal(t, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, flag)
				require.Zero(t, perm)
				if tc.beforeOpen != nil {
					tc.beforeOpen(t, path)
				}
				opened, openErr = os.OpenFile(name, flag, perm)
				if opened != nil {
					t.Cleanup(func() { _ = opened.Close() })
				}
				if openErr != nil {
					return opened, openErr
				}
				if tc.afterOpen != nil {
					tc.afterOpen(t, path)
				}
				return opened, nil
			})
			require.Equal(t, 1, calls)
			if tc.wantErr != nil || tc.wantChange {
				require.Nil(t, input)
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
					var pathErr *os.PathError
					require.ErrorAs(t, err, &pathErr)
					require.Equal(t, path, pathErr.Path)
					require.Equal(t, tc.wantOp, pathErr.Op)
				} else {
					require.EqualError(t, err, identityError)
				}
				if opened != nil {
					_, statErr := opened.Stat()
					require.ErrorIs(t, statErr, os.ErrClosed)
				} else {
					require.ErrorIs(t, err, openErr)
				}
			} else {
				require.NoError(t, err)
				require.Same(t, opened, input)
				info, err := input.Stat()
				require.NoError(t, err)
				require.True(t, os.SameFile(initial, info))
				data, err := io.ReadAll(input)
				require.NoError(t, err)
				require.Equal(t, source, string(data))
				require.NoError(t, input.Close())
			}
			data, err := os.ReadFile(path + ".target")
			require.NoError(t, err)
			require.Equal(t, changed, string(data))
		})
	}
}

func TestOpenProvisionInputPreflightDoesNotOpenRejectedLeaf(t *testing.T) {
	for _, kind := range []string{"missing", "symlink", "directory", "fifo", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "dump.sql")
			switch kind {
			case "symlink":
				require.NoError(t, os.WriteFile(path+".target", []byte("data"), 0o600))
				require.NoError(t, os.Symlink(path+".target", path))
			case "directory":
				require.NoError(t, os.Mkdir(path, 0o700))
			case "fifo":
				require.NoError(t, unix.Mkfifo(path, 0o600))
			case "oversized":
				require.NoError(t, os.WriteFile(path, []byte("too large"), 0o600))
			}
			input, err := openProvisionInputWithOpenFile(path, 4, func(string, int, os.FileMode) (*os.File, error) {
				t.Fatal("unexpected open")
				return nil, errors.New("unexpected open")
			})
			require.Nil(t, input)
			if kind == "missing" {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.EqualError(t, err, "dump must be a bounded regular file, not a symlink or special file")
			}
		})
	}
}
