package commandutil

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/spf13/cobra"
)

// CommandContext returns ctx if non-nil, otherwise context.Background().
func CommandContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// RunRemoveReplacement deletes a replacement entry via deleteFn inside a CLI DB session and prints confirmation.
func RunRemoveReplacement(
	cmd *cobra.Command,
	original, configFile, errLabel, successFmt string,
	deleteFn func(context.Context, *database.DB, string) error,
) error {
	return WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		if err := deleteFn(context.Background(), db, original); err != nil {
			return fmt.Errorf("failed to remove %s: %w", errLabel, err)
		}
		fmt.Printf(successFmt, original)
		return nil
	})
}

// RunExportReplacements lists replacement entries inside a CLI DB session and exports them as sorted JSON.
func RunExportReplacements[T any](
	cmd *cobra.Command,
	args []string,
	configFile, errLabel, exportLabel string,
	listFn func(context.Context, *database.DB) ([]T, error),
	key func(T) string,
) error {
	return WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		replacements, err := listFn(context.Background(), db)
		if err != nil {
			return fmt.Errorf("failed to list %s: %w", errLabel, err)
		}
		return ExportSortedJSON(cmd, args, replacements, key, exportLabel)
	})
}

// WriteJSONExport marshals value as indented JSON and writes it to stdout or args[0].
func WriteJSONExport(cmd *cobra.Command, args []string, value any, count int, label string) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}

	if len(args) == 0 {
		_, _ = cmd.OutOrStdout().Write(data)
		_, _ = cmd.OutOrStdout().Write([]byte("\n"))
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Exported %d %s to stdout\n", count, label)
		return nil
	}
	if err := os.WriteFile(args[0], data, 0644); err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}
	fmt.Printf("Exported %d %s to %s\n", count, label, args[0])
	return nil
}

// ExportSortedJSON sorts items by key and writes them using WriteJSONExport.
func ExportSortedJSON[T any](cmd *cobra.Command, args []string, items []T, key func(T) string, label string) error {
	sort.Slice(items, func(i, j int) bool {
		return key(items[i]) < key(items[j])
	})
	return WriteJSONExport(cmd, args, items, len(items), label)
}

// ReadJSONImport reads and unmarshals a non-empty JSON slice from path.
func ReadJSONImport[T any](path, emptyLabel string) ([]T, error) {
	fileData, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	var items []T
	if err := json.Unmarshal(fileData, &items); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	if len(items) == 0 {
		return nil, fmt.Errorf("no %s found in import file", emptyLabel)
	}
	return items, nil
}

// ImportReplacements imports items with optional skip and equality checks and prints a tally.
func ImportReplacements[T any](
	ctx context.Context,
	items []T,
	skip func(*T) bool,
	find func(context.Context, *T) (*T, error),
	equal func(existing, incoming *T) bool,
	upsert func(context.Context, *T) error,
) {
	imported := 0
	skipped := 0
	errorsCount := 0

	for i := range items {
		r := &items[i]
		if skip != nil && skip(r) {
			skipped++
			continue
		}
		existing, err := find(ctx, r)
		if err == nil && equal(existing, r) {
			skipped++
			continue
		}
		if err := upsert(ctx, r); err != nil {
			errorsCount++
			continue
		}
		imported++
	}

	fmt.Printf("Imported: %d, Skipped: %d, Errors: %d\n", imported, skipped, errorsCount)
}

// PrintReplacementList prints a formatted replacement list or emptyMsg when items is empty.
func PrintReplacementList[T any](items []T, emptyMsg, title, header string, printRow func(T)) {
	if len(items) == 0 {
		fmt.Println(emptyMsg)
		return
	}

	fmt.Println(title)
	fmt.Println(header)
	fmt.Println(strings.Repeat("-", 65))

	for _, item := range items {
		printRow(item)
	}

	fmt.Printf("\nTotal: %d replacements\n", len(items))
}
