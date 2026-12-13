package commandutil

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/javinizer/javinizer-go/internal/config"
)

// ScrapersFlag returns nil when --scrapers is omitted and an empty slice
// when --scrapers= explicitly clears the profile selection.
func ScrapersFlag(cmd *cobra.Command) []string {
	if !cmd.Flags().Changed("scrapers") {
		return nil
	}
	scrapers, _ := cmd.Flags().GetStringSlice("scrapers")
	return scrapers
}

// ResolveConfigPath reads --config from cmd and applies JAVINIZER_CONFIG when the flag was not explicitly set.
func ResolveConfigPath(cmd *cobra.Command) string {
	var configFile string
	if cmd != nil {
		configFile, _ = cmd.Flags().GetString("config")
	}
	return ResolveConfigFile(cmd, configFile)
}

// ResolveConfigFile applies JAVINIZER_CONFIG when --config was not explicitly changed and configFile is empty or default.
func ResolveConfigFile(cmd *cobra.Command, configFile string) string {
	if envConfig := os.Getenv("JAVINIZER_CONFIG"); envConfig != "" && (cmd == nil || !cmd.Flags().Changed("config")) && (configFile == "" || configFile == "configs/config.yaml") {
		return envConfig
	}
	return configFile
}

// LoadCLIConfig loads or creates the persisted config, reapplies runtime
// environment overrides, and prepares the result after command flags.
func LoadCLIConfig(path, prepareContext string, applyFlags func(*config.Config)) (*config.Config, error) {
	cfg, err := config.LoadOrCreate(path)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	config.ApplyEnvironmentOverrides(cfg)
	if applyFlags != nil {
		applyFlags(cfg)
	}
	if _, err := config.Prepare(cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", prepareContext, err)
	}
	return cfg, nil
}
