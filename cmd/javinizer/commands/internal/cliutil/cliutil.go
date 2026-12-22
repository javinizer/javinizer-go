package cliutil

import (
	"fmt"
	"io"
	"strings"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/spf13/cobra"
)

// ConfigCmd builds a subcommand that reads the --config flag string and delegates to run.
func ConfigCmd(use, short string, args cobra.PositionalArgs, run func(cmd *cobra.Command, args []string, configFile string) error) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  args,
		RunE: func(cmd *cobra.Command, a []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return run(cmd, a, configFile)
		},
	}
}

// ResolvedConfigCmd builds a subcommand that resolves the config path via commandutil and delegates to run.
func ResolvedConfigCmd(use, short string, args cobra.PositionalArgs, run func(cmd *cobra.Command, args []string, configFile string) error) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  args,
		RunE: func(cmd *cobra.Command, a []string) error {
			return run(cmd, a, commandutil.ResolveConfigPath(cmd))
		},
	}
}

// ChangedBoolPtr returns a pointer to val when flag name was explicitly changed on cmd.
func ChangedBoolPtr(cmd *cobra.Command, name string, val bool) *bool {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	v := val
	return &v
}

// Percentage computes part/total as a 0-100 percentage, returning 0 when total is 0.
func Percentage(part, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(part) / float64(total) * 100
}

// TruncateRunes shortens s to at most maxRunes runes, appending "..." when truncated.
func TruncateRunes(s string, maxRunes int) string {
	if runes := []rune(s); len(runes) > maxRunes {
		return string(runes[:maxRunes-3]) + "..."
	}
	return s
}

// WriteLines writes each line followed by a newline to w, stopping on the first error.
func WriteLines(w io.Writer, lines ...string) error {
	for _, line := range lines {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// RequireSourceOrProfile returns args[0] if present, or an error when both source path and profile key are empty.
func RequireSourceOrProfile(args []string, profileKey string) (string, error) {
	sourcePath := ""
	if len(args) > 0 {
		sourcePath = args[0]
	}
	if strings.TrimSpace(sourcePath) == "" && strings.TrimSpace(profileKey) == "" {
		return "", fmt.Errorf("source path argument is required unless --profile is provided with a source_dir")
	}
	return sourcePath, nil
}
