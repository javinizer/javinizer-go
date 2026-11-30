package info

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/update"
	"github.com/javinizer/javinizer-go/internal/version"
)

// NewCommand creates the info command
func NewCommand() *cobra.Command {
	infoCmd := &cobra.Command{
		Use:   "info",
		Short: "Show configuration and scraper information",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Get config file from persistent flag (set by root command)
			configFile, _ := cmd.Flags().GetString("config")
			if envConfig := os.Getenv("JAVINIZER_CONFIG"); envConfig != "" && !cmd.Flags().Changed("config") && (configFile == "" || configFile == "configs/config.yaml") {
				configFile = envConfig
			}
			return run(cmd, configFile)
		},
	}
	infoCmd.Flags().String("profile", "", "Profile name, slug, or ID to inspect")
	return infoCmd
}

func run(cmd *cobra.Command, configFile string) error {
	profileKey, _ := cmd.Flags().GetString("profile")
	cfg, prof, err := commandutil.ResolveCLIConfigWithProfile(cmd.Context(), configFile, "invalid configuration", profileKey, nil)
	if err != nil {
		return err
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "=== Javinizer Configuration ==="); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Config file: %s\n", configFile); err != nil {
		return err
	}
	if prof != nil {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Profile: %s (%s)\n", prof.Name, prof.Slug); err != nil {
			return err
		}
		if prof.SourceDir != "" {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Profile source dir: %s\n", prof.SourceDir); err != nil {
				return err
			}
		}
		if prof.DestinationDir != "" {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Profile destination dir: %s\n", prof.DestinationDir); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Database: %s (%s)\n", cfg.Database.DSN, cfg.Database.Type); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Server: %s:%d\n\n", cfg.Server.Host, cfg.Server.Port); err != nil {
		return err
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "Scrapers:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  Priority: %v\n", cfg.Scrapers.Priority); err != nil {
		return err
	}

	deps, err := commandutil.NewDependencies(cfg)
	if err != nil {
		return fmt.Errorf("failed to initialize dependencies: %w", err)
	}
	defer func() { _ = deps.Close() }()

	for _, name := range cfg.Scrapers.Priority {
		settings := cfg.Scrapers.ResolvedSettings(name)
		displayName := name
		if provider, exists := deps.ScraperRegistry.GetOptions(name); exists {
			displayName = provider.DisplayTitle
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - %s: %v\n", displayName, settings.Enabled); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout()); err != nil {
		return err
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "Output:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Folder format: %s\n", cfg.Output.Template.FolderFormat); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - File format: %s\n", cfg.Output.Template.FileFormat); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Download cover: %v\n", cfg.Output.Download.DownloadCover); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Download extrafanart: %v\n", cfg.Output.Download.DownloadExtrafanart); err != nil {
		return err
	}

	// Show update status
	if err := printUpdateStatus(cmd, cfg); err != nil {
		return err
	}

	return nil
}

func printUpdateStatus(cmd *cobra.Command, cfg *config.Config) error {
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "\nUpdate:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Current version: %s\n", version.Short()); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Update enabled: %v\n", cfg.System.VersionCheckEnabled); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Check interval: %d hours\n", cfg.System.VersionCheckIntervalHours); err != nil {
		return err
	}

	// Use update service to get status
	service := update.NewService(update.UpdateConfig{
		Enabled:                   cfg.System.VersionCheckEnabled,
		VersionCheckIntervalHours: cfg.System.VersionCheckIntervalHours,
		StableOnly:                cfg.System.VersionCheckStableOnly,
	})
	ctx := cmd.Context()
	state, _ := service.GetStatus(ctx)

	if state.Source == update.UpdateSourceDisabled {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "  - Updates are disabled in config")
		return err
	}

	if state.Source == update.UpdateSourceNone || state.CheckedAt == "" {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "  - Last checked: never"); err != nil {
			return err
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "  - Latest version: (unknown)")
		return err
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Last checked: %s\n", state.CheckedAt); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Latest version: %s\n", state.Version); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - Update available: %v\n", state.Available); err != nil {
		return err
	}

	// Show prerelease warning if applicable
	if state.Prerelease && !update.IsPrerelease(version.Short()) {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "  - Warning: Latest version is a prerelease"); err != nil {
			return err
		}
	}

	return nil
}
