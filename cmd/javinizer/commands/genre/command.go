package genre

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/internal/cliutil"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
)

// NewCommand creates the genre command
func NewCommand() *cobra.Command {
	genreCmd := &cobra.Command{
		Use:   "genre",
		Short: "Manage genre replacements",
		Long:  `Manage genre name replacements for customizing genre names from scrapers`,
	}

	genreCmd.AddCommand(
		cliutil.ConfigCmd("add <original> <replacement>", "Add a genre replacement", cobra.ExactArgs(2), runAdd),
		cliutil.ConfigCmd("list", "List all genre replacements", nil, runList),
		cliutil.ConfigCmd("remove <original>", "Remove a genre replacement", cobra.ExactArgs(1), runRemove),
		cliutil.ConfigCmd("export [output.json]", "Export genre replacements", cobra.MaximumNArgs(1), runGenreExport),
		cliutil.ConfigCmd("import <input.json>", "Import genre replacements from JSON", cobra.ExactArgs(1), runGenreImport),
	)
	return genreCmd
}

func runAdd(cmd *cobra.Command, args []string, configFile string) error {
	original := args[0]
	replacement := args[1]

	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewGenreReplacementRepository(db)

		genreReplacement := &models.GenreReplacement{
			Original:    original,
			Replacement: replacement,
		}

		if err := repo.Upsert(context.Background(), genreReplacement); err != nil {
			return fmt.Errorf("failed to add genre replacement: %w", err)
		}

		fmt.Printf("✅ Genre replacement added: '%s' → '%s'\n", original, replacement)

		return nil
	})
}

func runList(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewGenreReplacementRepository(db)

		replacements, err := repo.List(context.Background())
		if err != nil {
			return fmt.Errorf("failed to list genre replacements: %w", err)
		}

		commandutil.PrintReplacementList(
			replacements,
			"No genre replacements configured",
			"=== Genre Replacements ===",
			fmt.Sprintf("%-30s → %s", "Original", "Replacement"),
			func(r models.GenreReplacement) {
				fmt.Printf("%-30s → %s\n", r.Original, r.Replacement)
			},
		)

		return nil
	})
}

func runRemove(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.RunRemoveReplacement(
		cmd, args[0], configFile, "genre replacement", "✅ Genre replacement removed: '%s'\n",
		func(ctx context.Context, db *database.DB, original string) error {
			return database.NewGenreReplacementRepository(db).Delete(ctx, original)
		},
	)
}

func runGenreExport(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.RunExportReplacements(
		cmd, args, configFile, "genre replacements", "genre replacement(s)",
		func(ctx context.Context, db *database.DB) ([]models.GenreReplacement, error) {
			return database.NewGenreReplacementRepository(db).List(ctx)
		},
		func(r models.GenreReplacement) string { return r.Original },
	)
}

func runGenreImport(cmd *cobra.Command, args []string, configFile string) error {
	replacements, err := commandutil.ReadJSONImport[models.GenreReplacement](args[0], "genre replacements")
	if err != nil {
		return err
	}

	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewGenreReplacementRepository(db)

		commandutil.ImportReplacements(
			context.Background(),
			replacements,
			nil,
			func(ctx context.Context, r *models.GenreReplacement) (*models.GenreReplacement, error) {
				return repo.FindByOriginal(ctx, r.Original)
			},
			func(existing, incoming *models.GenreReplacement) bool {
				return existing.Replacement == incoming.Replacement
			},
			repo.Upsert,
		)

		return nil
	})
}
