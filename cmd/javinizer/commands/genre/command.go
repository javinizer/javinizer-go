package genre

import (
	"context"
	"fmt"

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

	genreAddCmd := &cobra.Command{
		Use:   "add <original> <replacement>",
		Short: "Add a genre replacement",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runAdd(cmd, args, configFile)
		},
	}

	genreListCmd := &cobra.Command{
		Use:   "list",
		Short: "List all genre replacements",
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runList(cmd, args, configFile)
		},
	}

	genreRemoveCmd := &cobra.Command{
		Use:   "remove <original>",
		Short: "Remove a genre replacement",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runRemove(cmd, args, configFile)
		},
	}

	genreExportCmd := &cobra.Command{
		Use:   "export [output.json]",
		Short: "Export genre replacements",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runGenreExport(cmd, args, configFile)
		},
	}

	genreImportCmd := &cobra.Command{
		Use:   "import <input.json>",
		Short: "Import genre replacements from JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runGenreImport(cmd, args, configFile)
		},
	}

	genreCmd.AddCommand(genreAddCmd, genreListCmd, genreRemoveCmd, genreExportCmd, genreImportCmd)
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
	original := args[0]

	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewGenreReplacementRepository(db)

		if err := repo.Delete(context.Background(), original); err != nil {
			return fmt.Errorf("failed to remove genre replacement: %w", err)
		}

		fmt.Printf("✅ Genre replacement removed: '%s'\n", original)

		return nil
	})
}

func runGenreExport(cmd *cobra.Command, args []string, configFile string) error {
	return commandutil.WithCLIDB(cmd.Context(), configFile, func(db *database.DB) error {
		repo := database.NewGenreReplacementRepository(db)

		replacements, err := repo.List(context.Background())
		if err != nil {
			return fmt.Errorf("failed to list genre replacements: %w", err)
		}

		return commandutil.ExportSortedJSON(cmd, args, replacements, func(r models.GenreReplacement) string {
			return r.Original
		}, "genre replacement(s)")
	})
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
