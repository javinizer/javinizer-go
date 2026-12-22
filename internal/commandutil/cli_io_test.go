package commandutil

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeCLIConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+filepath.Join(dir, "test.sqlite")+"\n"), 0o600))
	t.Setenv("JAVINIZER_DB", "")
	return cfgPath
}

func newBufferedCmd() (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	return cmd, &stdout, &stderr
}

func TestWithCLIDB(t *testing.T) {
	var captured *database.DB
	sentinel := errors.New("boom")
	require.ErrorIs(t, WithCLIDB(context.Background(), writeCLIConfig(t), func(db *database.DB) error {
		captured = db
		return sentinel
	}), sentinel)
	require.NotNil(t, captured)
	sqlDB, err := captured.DB.DB()
	require.NoError(t, err)
	require.Error(t, sqlDB.Ping())

	badCfg := filepath.Join(t.TempDir(), "bad.yaml")
	require.NoError(t, os.WriteFile(badCfg, []byte(":\tinvalid"), 0o600))
	called := false
	require.ErrorContains(t, WithCLIDB(context.Background(), badCfg, func(*database.DB) error { called = true; return nil }), "failed to load config:")
	assert.False(t, called)
}

func TestJSONExportAndImport(t *testing.T) {
	type item struct {
		Name string `json:"name"`
	}
	cmd, stdout, stderr := newBufferedCmd()
	require.NoError(t, ExportSortedJSON(cmd, nil, []item{{Name: "b"}, {Name: "a"}}, func(i item) string { return i.Name }, "item(s)"))
	assert.Equal(t, "[\n  {\n    \"name\": \"a\"\n  },\n  {\n    \"name\": \"b\"\n  }\n]\n", stdout.String())
	assert.Equal(t, "Exported 2 item(s) to stdout\n", stderr.String())

	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.json")
	require.NoError(t, WriteJSONExport(&cobra.Command{}, []string{outPath}, []item{{Name: "x"}}, 1, "item(s)"))
	data, err := os.ReadFile(outPath)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"name": "x"`)
	require.ErrorContains(t, WriteJSONExport(&cobra.Command{}, nil, make(chan int), 1, "item(s)"), "failed to marshal JSON:")
	require.ErrorContains(t, WriteJSONExport(&cobra.Command{}, []string{dir}, []item{{Name: "x"}}, 1, "item(s)"), "failed to write file:")

	_, err = ReadJSONImport[string](filepath.Join(dir, "missing.json"), "items")
	require.ErrorContains(t, err, "failed to read file:")
	for _, tc := range []struct{ file, body, want string }{{"invalid.json", "{", "failed to parse JSON:"}, {"empty.json", "[]", "no items found in import file"}} {
		p := filepath.Join(dir, tc.file)
		require.NoError(t, os.WriteFile(p, []byte(tc.body), 0o600))
		_, err = ReadJSONImport[string](p, "items")
		require.ErrorContains(t, err, tc.want)
	}
	okPath := filepath.Join(dir, "ok.json")
	require.NoError(t, os.WriteFile(okPath, []byte(`["a","b"]`), 0o600))
	items, err := ReadJSONImport[string](okPath, "items")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, items)
}

func TestImportPrintAndReplacementHelpers(t *testing.T) {
	type pair struct{ Key, Val string }
	stored := map[string]string{"same": "1"}
	var upserted []string
	ImportReplacements(context.Background(),
		[]pair{{Key: "skip", Val: "0"}, {Key: "same", Val: "1"}, {Key: "fail", Val: "2"}, {Key: "add", Val: "3"}},
		func(p *pair) bool { return p.Key == "skip" },
		func(_ context.Context, p *pair) (*pair, error) {
			if v, ok := stored[p.Key]; ok {
				return &pair{Key: p.Key, Val: v}, nil
			}
			return nil, errors.New("not found")
		},
		func(a, b *pair) bool { return a.Val == b.Val },
		func(_ context.Context, p *pair) error {
			if p.Key == "fail" {
				return errors.New("write error")
			}
			upserted = append(upserted, p.Key)
			return nil
		},
	)
	assert.Equal(t, []string{"add"}, upserted)

	var printed []string
	PrintReplacementList([]string(nil), "empty", "title", "header", func(s string) { printed = append(printed, s) })
	assert.Empty(t, printed)
	PrintReplacementList([]string{"a", "b"}, "empty", "title", "header", func(s string) { printed = append(printed, s) })
	assert.Equal(t, []string{"a", "b"}, printed)

	var nilCtx context.Context
	assert.Equal(t, context.Background(), CommandContext(nilCtx))
	type ctxKey struct{}
	custom := context.WithValue(context.Background(), ctxKey{}, "ok")
	assert.Equal(t, custom, CommandContext(custom))

	cfgPath := writeCLIConfig(t)
	cmd, stdout, stderr := newBufferedCmd()
	var removed string
	require.NoError(t, RunRemoveReplacement(cmd, "orig", cfgPath, "item replacement", "Removed '%s'\n", func(_ context.Context, _ *database.DB, orig string) error {
		removed = orig
		return nil
	}))
	assert.Equal(t, "orig", removed)
	sentinel := errors.New("delete failed")
	err := RunRemoveReplacement(cmd, "orig", cfgPath, "item replacement", "Removed '%s'\n", func(context.Context, *database.DB, string) error { return sentinel })
	require.ErrorIs(t, err, sentinel)
	require.ErrorContains(t, err, "failed to remove item replacement:")

	require.NoError(t, RunExportReplacements(cmd, nil, cfgPath, "item replacements", "item(s)",
		func(context.Context, *database.DB) ([]string, error) { return []string{"b", "a"}, nil }, func(s string) string { return s }))
	assert.Equal(t, "[\n  \"a\",\n  \"b\"\n]\n", stdout.String())
	assert.Equal(t, "Exported 2 item(s) to stdout\n", stderr.String())
	listErr := errors.New("list failed")
	err = RunExportReplacements(cmd, nil, cfgPath, "item replacements", "item(s)",
		func(context.Context, *database.DB) ([]string, error) { return nil, listErr }, func(s string) string { return s })
	require.ErrorIs(t, err, listErr)
	require.ErrorContains(t, err, "failed to list item replacements:")
}
