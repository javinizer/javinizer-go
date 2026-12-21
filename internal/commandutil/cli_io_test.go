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

func TestWithCLIDB(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dbPath := filepath.Join(dir, "test.sqlite")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+dbPath+"\n"), 0o600))
	t.Setenv("JAVINIZER_DB", "")

	var captured *database.DB
	sentinel := errors.New("boom")
	err := WithCLIDB(context.Background(), cfgPath, func(db *database.DB) error {
		captured = db
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	require.NotNil(t, captured)
	sqlDB, dbErr := captured.DB.DB()
	require.NoError(t, dbErr)
	require.Error(t, sqlDB.Ping())

	badCfg := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(badCfg, []byte(":\tinvalid"), 0o600))
	called := false
	err = WithCLIDB(context.Background(), badCfg, func(db *database.DB) error {
		called = true
		return nil
	})
	require.ErrorContains(t, err, "failed to load config:")
	assert.False(t, called)
}

func TestWriteJSONExportAndExportSortedJSON(t *testing.T) {
	type item struct {
		Name string `json:"name"`
	}

	t.Run("stdout and stderr", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)

		err := ExportSortedJSON(cmd, nil, []item{{Name: "b"}, {Name: "a"}}, func(i item) string {
			return i.Name
		}, "item(s)")
		require.NoError(t, err)
		assert.Equal(t, "[\n  {\n    \"name\": \"a\"\n  },\n  {\n    \"name\": \"b\"\n  }\n]\n", stdout.String())
		assert.Equal(t, "Exported 2 item(s) to stdout\n", stderr.String())
	})

	t.Run("file output", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "out.json")
		err := WriteJSONExport(&cobra.Command{}, []string{outPath}, []item{{Name: "x"}}, 1, "item(s)")
		require.NoError(t, err)
		data, readErr := os.ReadFile(outPath)
		require.NoError(t, readErr)
		assert.Contains(t, string(data), `"name": "x"`)
	})

	t.Run("marshal and write errors", func(t *testing.T) {
		err := WriteJSONExport(&cobra.Command{}, nil, make(chan int), 1, "item(s)")
		require.ErrorContains(t, err, "failed to marshal JSON:")

		err = WriteJSONExport(&cobra.Command{}, []string{t.TempDir()}, []item{{Name: "x"}}, 1, "item(s)")
		require.ErrorContains(t, err, "failed to write file:")
	})
}

func TestReadJSONImport(t *testing.T) {
	dir := t.TempDir()

	_, err := ReadJSONImport[string](filepath.Join(dir, "missing.json"), "items")
	require.ErrorContains(t, err, "failed to read file:")

	invalidPath := filepath.Join(dir, "invalid.json")
	require.NoError(t, os.WriteFile(invalidPath, []byte("{"), 0o600))
	_, err = ReadJSONImport[string](invalidPath, "items")
	require.ErrorContains(t, err, "failed to parse JSON:")

	emptyPath := filepath.Join(dir, "empty.json")
	require.NoError(t, os.WriteFile(emptyPath, []byte("[]"), 0o600))
	_, err = ReadJSONImport[string](emptyPath, "items")
	require.ErrorContains(t, err, "no items found in import file")

	okPath := filepath.Join(dir, "ok.json")
	require.NoError(t, os.WriteFile(okPath, []byte(`["a","b"]`), 0o600))
	items, err := ReadJSONImport[string](okPath, "items")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, items)
}

func TestImportReplacements(t *testing.T) {
	type pair struct {
		Key string
		Val string
	}
	stored := map[string]string{"same": "1"}
	var upserted []string
	items := []pair{
		{Key: "skip", Val: "0"},
		{Key: "same", Val: "1"},
		{Key: "fail", Val: "2"},
		{Key: "add", Val: "3"},
	}

	ImportReplacements(
		context.Background(),
		items,
		func(p *pair) bool { return p.Key == "skip" },
		func(ctx context.Context, p *pair) (*pair, error) {
			v, ok := stored[p.Key]
			if !ok {
				return nil, errors.New("not found")
			}
			return &pair{Key: p.Key, Val: v}, nil
		},
		func(existing, incoming *pair) bool { return existing.Val == incoming.Val },
		func(ctx context.Context, p *pair) error {
			if p.Key == "fail" {
				return errors.New("write error")
			}
			upserted = append(upserted, p.Key)
			return nil
		},
	)
	assert.Equal(t, []string{"add"}, upserted)
}

func TestPrintReplacementList(t *testing.T) {
	var printed []string
	PrintReplacementList([]string(nil), "empty", "title", "header", func(s string) {
		printed = append(printed, s)
	})
	assert.Empty(t, printed)

	PrintReplacementList([]string{"a", "b"}, "empty", "title", "header", func(s string) {
		printed = append(printed, s)
	})
	assert.Equal(t, []string{"a", "b"}, printed)
}

func TestCommandContextAndReplacementHelpers(t *testing.T) {
	var nilCtx context.Context
	assert.Equal(t, context.Background(), CommandContext(nilCtx))

	type ctxKey struct{}
	custom := context.WithValue(context.Background(), ctxKey{}, "ok")
	assert.Equal(t, custom, CommandContext(custom))

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dbPath := filepath.Join(dir, "test.sqlite")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\ndatabase:\n  type: sqlite\n  dsn: "+dbPath+"\n"), 0o600))
	t.Setenv("JAVINIZER_DB", "")

	cmd := &cobra.Command{}
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	var removed string
	err := RunRemoveReplacement(cmd, "orig", cfgPath, "item replacement", "Removed '%s'\n", func(_ context.Context, _ *database.DB, orig string) error {
		removed = orig
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "orig", removed)

	sentinel := errors.New("delete failed")
	err = RunRemoveReplacement(cmd, "orig", cfgPath, "item replacement", "Removed '%s'\n", func(_ context.Context, _ *database.DB, _ string) error {
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	require.ErrorContains(t, err, "failed to remove item replacement:")

	err = RunExportReplacements(cmd, nil, cfgPath, "item replacements", "item(s)",
		func(_ context.Context, _ *database.DB) ([]string, error) {
			return []string{"b", "a"}, nil
		},
		func(s string) string { return s },
	)
	require.NoError(t, err)
	assert.Equal(t, "[\n  \"a\",\n  \"b\"\n]\n", stdout.String())
	assert.Equal(t, "Exported 2 item(s) to stdout\n", stderr.String())

	listErr := errors.New("list failed")
	err = RunExportReplacements(cmd, nil, cfgPath, "item replacements", "item(s)",
		func(_ context.Context, _ *database.DB) ([]string, error) {
			return nil, listErr
		},
		func(s string) string { return s },
	)
	require.ErrorIs(t, err, listErr)
	require.ErrorContains(t, err, "failed to list item replacements:")
}
