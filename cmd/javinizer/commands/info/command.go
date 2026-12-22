package info

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/internal/cliutil"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/update"
	"github.com/javinizer/javinizer-go/internal/version"
)

// NewCommand creates the info command
func NewCommand() *cobra.Command {
	infoCmd := cliutil.ResolvedConfigCmd("info", "Show configuration and scraper information", nil, func(cmd *cobra.Command, _ []string, configFile string) error {
		return run(cmd, configFile)
	})
	infoCmd.Flags().String("profile", "", "Profile name, slug, or ID to inspect")
	return infoCmd
}

func run(cmd *cobra.Command, configFile string) error {
	profileKey, _ := cmd.Flags().GetString("profile")
	cfg, prof, err := commandutil.ResolveCLIConfigWithProfile(cmd.Context(), configFile, "invalid configuration", profileKey, nil)
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	headerLines := []string{
		"=== Javinizer Configuration ===",
		fmt.Sprintf("Config file: %s", configFile),
	}
	if prof != nil {
		headerLines = append(headerLines, fmt.Sprintf("Profile: %s (%s)", prof.Name, prof.Slug))
		if prof.SourceDir != "" {
			headerLines = append(headerLines, fmt.Sprintf("Profile source dir: %s", prof.SourceDir))
		}
		if prof.DestinationDir != "" {
			headerLines = append(headerLines, fmt.Sprintf("Profile destination dir: %s", prof.DestinationDir))
		}
	}
	headerLines = append(headerLines,
		fmt.Sprintf("Database: %s (%s)", cfg.Database.DSN, cfg.Database.Type),
		fmt.Sprintf("Server: %s:%d\n", cfg.Server.Host, cfg.Server.Port),
		"Scrapers:",
		fmt.Sprintf("  Priority: %v", cfg.Scrapers.Priority),
	)
	if err := cliutil.WriteLines(w, headerLines...); err != nil {
		return err
	}

	deps, err := commandutil.NewDependencies(cfg)
	if err != nil {
		return fmt.Errorf("failed to initialize dependencies: %w", err)
	}
	defer func() { _ = deps.Close() }()

	lines := make([]string, 0, len(cfg.Scrapers.Priority)+6)
	for _, name := range cfg.Scrapers.Priority {
		settings := cfg.Scrapers.ResolvedSettings(name)
		displayName := name
		if provider, exists := deps.ScraperRegistry.GetOptions(name); exists {
			displayName = provider.DisplayTitle
		}
		lines = append(lines, fmt.Sprintf("  - %s: %v", displayName, settings.Enabled))
	}
	lines = append(lines,
		"",
		"Output:",
		fmt.Sprintf("  - Folder format: %s", cfg.Output.Template.FolderFormat),
		fmt.Sprintf("  - File format: %s", cfg.Output.Template.FileFormat),
		fmt.Sprintf("  - Download cover: %v", cfg.Output.Download.DownloadCover),
		fmt.Sprintf("  - Download extrafanart: %v", cfg.Output.Download.DownloadExtrafanart),
	)
	if err := cliutil.WriteLines(w, lines...); err != nil {
		return err
	}

	return printUpdateStatus(cmd, cfg)
}

func printUpdateStatus(cmd *cobra.Command, cfg *config.Config) error {
	w := cmd.OutOrStdout()
	if err := cliutil.WriteLines(w,
		"\nUpdate:",
		fmt.Sprintf("  - Current version: %s", version.Short()),
		fmt.Sprintf("  - Update enabled: %v", cfg.System.VersionCheckEnabled),
		fmt.Sprintf("  - Check interval: %d hours", cfg.System.VersionCheckIntervalHours),
	); err != nil {
		return err
	}

	service := update.NewService(update.UpdateConfig{
		Enabled:                   cfg.System.VersionCheckEnabled,
		VersionCheckIntervalHours: cfg.System.VersionCheckIntervalHours,
		StableOnly:                cfg.System.VersionCheckStableOnly,
	})
	state, _ := service.GetStatus(cmd.Context())

	if state.Source == update.UpdateSourceDisabled {
		return cliutil.WriteLines(w, "  - Updates are disabled in config")
	}
	if state.Source == update.UpdateSourceNone || state.CheckedAt == "" {
		return cliutil.WriteLines(w, "  - Last checked: never", "  - Latest version: (unknown)")
	}

	lines := []string{
		fmt.Sprintf("  - Last checked: %s", state.CheckedAt),
		fmt.Sprintf("  - Latest version: %s", state.Version),
		fmt.Sprintf("  - Update available: %v", state.Available),
	}
	if state.Prerelease && !update.IsPrerelease(version.Short()) {
		lines = append(lines, "  - Warning: Latest version is a prerelease")
	}
	return cliutil.WriteLines(w, lines...)
}
