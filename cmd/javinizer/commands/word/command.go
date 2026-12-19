package word

import (
	"context"
	"fmt"
	"strings"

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

	wordListCmd := &cobra.Command{
		Use:   "list",
		Short: "List all word replacements",
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runWordList(cmd, args, configFile)
		},
	}

	wordAddCmd := &cobra.Command{
		Use:   "add <original> <replacement>",
		Short: "Add a word replacement",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runWordAdd(cmd, args, configFile)
		},
	}

	wordRemoveCmd := &cobra.Command{
		Use:   "remove <original>",
		Short: "Remove a word replacement",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runWordRemove(cmd, args, configFile)
		},
	}

	wordExportCmd := &cobra.Command{
		Use:   "export [output.json]",
		Short: "Export word replacements",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runWordExport(cmd, args, configFile)
		},
	}

	wordImportCmd := &cobra.Command{
		Use:   "import <input.json>",
		Short: "Import word replacements from JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runWordImport(cmd, args, configFile)
		},
	}
	wordImportCmd.Flags().Bool("include-defaults", false, "Include seeded default replacements in import")

	wordAddCmd.Flags().String("mode", models.MatchModeLiteral, "Match mode: literal or wildcard (#228)")
	wordCmd.AddCommand(wordListCmd, wordAddCmd, wordRemoveCmd, wordExportCmd, wordImportCmd)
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
		// Direct (non-cobra) callers have no flag registered; default literal.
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
	original := args[0]

	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewWordReplacementRepository(db)

		if err := repo.Delete(context.Background(), original); err != nil {
			return fmt.Errorf("failed to remove word replacement: %w", err)
		}

		fmt.Printf("Word replacement removed: '%s'\n", original)

		return nil
	})
}

func runWordExport(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewWordReplacementRepository(db)

		replacements, err := repo.List(context.Background())
		if err != nil {
			return fmt.Errorf("failed to list word replacements: %w", err)
		}

		return commandutil.ExportSortedJSON(cmd, args, replacements, func(r models.WordReplacement) string {
			return r.Original
		}, "word replacement(s)")
	})
}

func runWordImport(cmd *cobra.Command, args []string, configFile string) error {
	includeDefaults, _ := cmd.Flags().GetBool("include-defaults")

	replacements, err := commandutil.ReadJSONImport[models.WordReplacement](args[0], "word replacements")
	if err != nil {
		return err
	}

	// Hard-fail up front: an unknown match_mode aborts the import with
	// nothing stored; a missing mode normalizes to literal. (#228)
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
