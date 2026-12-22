package word

import (
	"context"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/internal/cliutil"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
)

// NewCommand creates the word command
func NewCommand() *cobra.Command {
	wordCmd := &cobra.Command{
		Use:   "word",
		Short: "Manage word replacements",
		Long:  `Manage word replacements for uncensoring metadata strings`,
	}

	wordAddCmd := cliutil.ConfigCmd("add <original> <replacement>", "Add a word replacement", cobra.ExactArgs(2), runWordAdd)
	wordAddCmd.Flags().String("mode", models.MatchModeLiteral, "Match mode: literal or wildcard (#228)")

	wordImportCmd := cliutil.ConfigCmd("import <input.json>", "Import word replacements from JSON", cobra.ExactArgs(1), runWordImport)
	wordImportCmd.Flags().Bool("include-defaults", false, "Include seeded default replacements in import")

	wordCmd.AddCommand(
		cliutil.ConfigCmd("list", "List all word replacements", nil, runWordList),
		wordAddCmd,
		cliutil.ConfigCmd("remove <original>", "Remove a word replacement", cobra.ExactArgs(1), runWordRemove),
		cliutil.ConfigCmd("export [output.json]", "Export word replacements", cobra.MaximumNArgs(1), runWordExport),
		wordImportCmd,
	)
	return wordCmd
}

func runWordList(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewWordReplacementRepository(db)

		replacements, err := repo.List(context.Background())
		if err != nil {
			return fmt.Errorf("failed to list word replacements: %w", err)
		}

		commandutil.PrintReplacementList(
			replacements,
			"No word replacements configured",
			"=== Word Replacements ===",
			fmt.Sprintf("%-30s -> %-30s [%s]", "Original", "Replacement", "Mode"),
			func(r models.WordReplacement) {
				fmt.Printf("%-30s -> %-30s [%s]\n", r.Original, r.Replacement, r.MatchMode)
			},
		)

		return nil
	})
}

func runWordAdd(cmd *cobra.Command, args []string, configFile string) error {
	original := args[0]
	replacement := args[1]
	if strings.TrimSpace(original) == "" {
		return fmt.Errorf("original must not be empty")
	}

	mode, flagErr := cmd.Flags().GetString("mode")
	if flagErr != nil || mode == "" {
		mode = models.MatchModeLiteral
	}
	if !models.IsValidMatchMode(mode) {
		return fmt.Errorf("invalid --mode %q (valid: %s, %s)", mode, models.MatchModeLiteral, models.MatchModeWildcard)
	}

	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewWordReplacementRepository(db)

		wordReplacement := &models.WordReplacement{
			Original:    original,
			Replacement: replacement,
			MatchMode:   mode,
		}

		if err := repo.Upsert(context.Background(), wordReplacement); err != nil {
			return fmt.Errorf("failed to add word replacement: %w", err)
		}

		fmt.Printf("Word replacement added: '%s' -> '%s'\n", original, replacement)

		return nil
	})
}

func runWordRemove(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.RunRemoveReplacement(
		cmd, args[0], configFile, "word replacement", "Word replacement removed: '%s'\n",
		func(ctx context.Context, db *database.DB, original string) error {
			return database.NewWordReplacementRepository(db).Delete(ctx, original)
		},
	)
}

func runWordExport(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.RunExportReplacements(
		cmd, args, configFile, "word replacements", "word replacement(s)",
		func(ctx context.Context, db *database.DB) ([]models.WordReplacement, error) {
			return database.NewWordReplacementRepository(db).List(ctx)
		},
		func(r models.WordReplacement) string { return r.Original },
	)
}

func runWordImport(cmd *cobra.Command, args []string, configFile string) error {
	includeDefaults, _ := cmd.Flags().GetBool("include-defaults")

	replacements, err := commandutil.ReadJSONImport[models.WordReplacement](args[0], "word replacements")
	if err != nil {
		return err
	}

	for i := range replacements {
		if strings.TrimSpace(replacements[i].Original) == "" {
			return fmt.Errorf("empty original at index %d in import file", i)
		}
		if replacements[i].MatchMode == "" {
			continue
		}
		if !models.IsValidMatchMode(replacements[i].MatchMode) {
			return fmt.Errorf("invalid match_mode %q for %q (valid: %s, %s)", replacements[i].MatchMode, replacements[i].Original, models.MatchModeLiteral, models.MatchModeWildcard)
		}
	}

	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewWordReplacementRepository(db)

		commandutil.ImportReplacements(
			context.Background(),
			replacements,
			func(r *models.WordReplacement) bool {
				return !includeDefaults && database.IsDefaultWordReplacement(r.Original)
			},
			func(ctx context.Context, r *models.WordReplacement) (*models.WordReplacement, error) {
				return repo.FindByOriginal(ctx, r.Original)
			},
			func(existing, incoming *models.WordReplacement) bool {
				newMode := incoming.MatchMode
				if newMode == "" {
					newMode = models.MatchModeLiteral
				}
				return existing.Replacement == incoming.Replacement && existing.MatchMode == newMode
			},
			repo.Upsert,
		)

		return nil
	})
}
