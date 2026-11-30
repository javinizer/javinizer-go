package profile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
)

// NewCommand creates the profile subcommand group.
func NewCommand() *cobra.Command {
	profileCmd := &cobra.Command{
		Use:   "profile",
		Short: "Manage configuration profiles",
		Long:  `Create, inspect, export, import, list, and delete configuration profiles`,
	}

	profileCmd.AddCommand(
		newListCommand(),
		newShowCommand(),
		newCreateCommand(),
		newDeleteCommand(),
		newExportCommand(),
		newImportCommand(),
	)

	return profileCmd
}

func newListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all profiles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runList(cmd, resolveConfigPath(cmd))
		},
	}
}

func newShowCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <id|slug|name>",
		Short: "Show profile details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runShow(cmd, args[0], resolveConfigPath(cmd))
		},
	}
	cmd.Flags().Bool("effective", false, "Print full merged redacted configuration YAML")
	return cmd
}

func newCreateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCreate(cmd, args[0], resolveConfigPath(cmd))
		},
	}
	cmd.Flags().String("slug", "", "Custom URL-friendly slug (defaults to normalized name)")
	cmd.Flags().String("description", "", "Profile description")
	cmd.Flags().String("source-dir", "", "Default source directory for this profile")
	cmd.Flags().String("dest-dir", "", "Default destination directory for this profile")
	cmd.Flags().String("clone-from", "", "Clone overrides and defaults from an existing profile (id, slug, or name)")
	return cmd
}

func newDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id|slug|name>",
		Short: "Delete a profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDelete(cmd, args[0], resolveConfigPath(cmd))
		},
	}
}

func newExportCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export <id|slug|name>",
		Short: "Export a profile as YAML",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runExport(cmd, args[0], resolveConfigPath(cmd))
		},
	}
	cmd.Flags().StringP("output", "o", "", "Output file path (default: stdout)")
	return cmd
}

func newImportCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "import <file>",
		Short: "Import a profile from YAML (use - for stdin)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runImport(cmd, args[0], resolveConfigPath(cmd))
		},
	}
}

func resolveConfigPath(cmd *cobra.Command) string {
	var configFile string
	if cmd != nil {
		configFile, _ = cmd.Flags().GetString("config")
	}
	if envConfig := os.Getenv("JAVINIZER_CONFIG"); envConfig != "" && (cmd == nil || !cmd.Flags().Changed("config")) {
		return envConfig
	}
	return configFile
}

func commandContext(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

func openBaseConfigAndDB(ctx context.Context, configFile string) (*config.Config, *database.DB, error) {
	cfg, err := config.LoadOrCreate(configFile)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load config: %w", err)
	}
	config.ApplyEnvironmentOverrides(cfg)
	db, err := commandutil.OpenProfileDB(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return cfg, db, nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, database.ErrDuplicateKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "duplicate")
}

func persistNewProfile(ctx context.Context, baseCfg *config.Config, repo database.ProfileRepositoryInterface, p *profile.Profile) error {
	if err := profile.Validate(p); err != nil {
		return err
	}
	merged, err := profile.ApplyProfile(baseCfg, p)
	if err != nil {
		return err
	}
	if _, err := config.PrepareForPersistence(merged); err != nil {
		return fmt.Errorf("invalid merged config for profile %q: %w", p.Slug, err)
	}
	model, err := profile.EncodeModel(p)
	if err != nil {
		return err
	}
	dup, dupErr := repo.FindBySlug(ctx, p.Slug)
	if dupErr != nil && !database.IsNotFound(dupErr) {
		return fmt.Errorf("failed to check existing profile slug: %w", dupErr)
	}
	if dup != nil {
		return fmt.Errorf("profile slug %q already exists", p.Slug)
	}
	if err := repo.Create(ctx, model); err != nil {
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("profile slug %q already exists", p.Slug)
		}
		return fmt.Errorf("failed to save profile: %w", err)
	}
	if decoded, decErr := profile.DecodeModel(model); decErr == nil {
		*p = *decoded
	}
	return nil
}

func displayOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

func runList(cmd *cobra.Command, configFile string) error {
	ctx := commandContext(cmd)
	_, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	repo := database.NewProfileRepository(db)
	rows, err := repo.List(ctx)
	if err != nil {
		return fmt.Errorf("failed to list profiles: %w", err)
	}

	w := cmd.OutOrStdout()
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "No profiles configured.")
		return err
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "SLUG\tNAME\tSOURCE DIR\tDESTINATION DIR\tOVERRIDES\tVERSION"); err != nil {
		return err
	}
	for i := range rows {
		p, decErr := profile.DecodeModel(&rows[i])
		if decErr != nil {
			return fmt.Errorf("failed to decode profile %q: %w", rows[i].Slug, decErr)
		}
		sections := profile.OverriddenSections(p.Overrides)
		overridesText := "none"
		if len(sections) > 0 {
			overridesText = strings.Join(sections, ",")
		}
		if _, err := fmt.Fprintf(
			tw,
			"%s\t%s\t%s\t%s\t%s\tv%d\n",
			p.Slug,
			p.Name,
			displayOrDash(p.SourceDir),
			displayOrDash(p.DestinationDir),
			overridesText,
			p.Version,
		); err != nil {
			return err
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "\nTotal: %d profile(s)\n", len(rows))
	return err
}

func runShow(cmd *cobra.Command, key, configFile string) error {
	ctx := commandContext(cmd)
	baseCfg, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	p, err := commandutil.LoadProfileByKeyWithDB(ctx, db, key)
	if err != nil {
		return err
	}

	effective, _ := cmd.Flags().GetBool("effective")
	w := cmd.OutOrStdout()
	if effective {
		mergedCfg, err := profile.ApplyProfile(baseCfg, p)
		if err != nil {
			return err
		}
		yamlBytes, err := yaml.Marshal(mergedCfg.Redact())
		if err != nil {
			return fmt.Errorf("failed to marshal effective config: %w", err)
		}
		_, err = w.Write(yamlBytes)
		return err
	}

	sections := profile.OverriddenSections(p.Overrides)
	overridesText := "none"
	if len(sections) > 0 {
		overridesText = strings.Join(sections, ", ")
	}
	scrapersText := "-"
	if len(p.SelectedScrapers) > 0 {
		scrapersText = strings.Join(p.SelectedScrapers, ", ")
	}

	lines := []struct {
		label string
		value string
	}{
		{"ID", p.ID},
		{"Slug", p.Slug},
		{"Name", p.Name},
		{"Version", fmt.Sprintf("%d", p.Version)},
		{"Description", displayOrDash(p.Description)},
		{"Source Dir", displayOrDash(p.SourceDir)},
		{"Destination Dir", displayOrDash(p.DestinationDir)},
		{"Selected Scrapers", scrapersText},
		{"Overridden Sections", overridesText},
	}
	for _, line := range lines {
		if _, err := fmt.Fprintf(w, "%-21s %s\n", line.label+":", line.value); err != nil {
			return err
		}
	}

	if len(sections) > 0 || p.DefaultApplyPlan != nil {
		yamlBytes, err := profile.MarshalYAML(p)
		if err != nil {
			return fmt.Errorf("failed to marshal profile details: %w", err)
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		if _, err := w.Write(yamlBytes); err != nil {
			return err
		}
	}
	return nil
}

func runCreate(cmd *cobra.Command, rawName, configFile string) error {
	ctx := commandContext(cmd)
	baseCfg, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	repo := database.NewProfileRepository(db)
	p := &profile.Profile{
		ID:      uuid.New().String(),
		Version: 1,
	}

	cloneFrom, _ := cmd.Flags().GetString("clone-from")
	if strings.TrimSpace(cloneFrom) != "" {
		src, err := commandutil.LoadProfileFromRepo(ctx, repo, cloneFrom)
		if err != nil {
			return fmt.Errorf("source profile lookup failed: %w", err)
		}
		p.Description = src.Description
		p.SourceDir = src.SourceDir
		p.DestinationDir = src.DestinationDir
		p.DefaultApplyPlan = applyplan.Clone(src.DefaultApplyPlan)
		if len(src.SelectedScrapers) > 0 {
			p.SelectedScrapers = append([]string(nil), src.SelectedScrapers...)
		}
		p.Overrides = src.Overrides
	}

	p.Name = strings.TrimSpace(rawName)
	slugFlag, _ := cmd.Flags().GetString("slug")
	p.Slug = strings.TrimSpace(slugFlag)
	if p.Slug == "" && p.Name != "" {
		p.Slug = profile.NormalizeSlug(p.Name)
	}
	if cmd.Flags().Changed("description") {
		p.Description, _ = cmd.Flags().GetString("description")
	}
	if cmd.Flags().Changed("source-dir") {
		p.SourceDir, _ = cmd.Flags().GetString("source-dir")
	}
	if cmd.Flags().Changed("dest-dir") {
		p.DestinationDir, _ = cmd.Flags().GetString("dest-dir")
	}

	if err := persistNewProfile(ctx, baseCfg, repo, p); err != nil {
		return err
	}

	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created profile %q (slug: %s, id: %s)\n", p.Name, p.Slug, p.ID)
	return err
}

func runDelete(cmd *cobra.Command, key, configFile string) error {
	ctx := commandContext(cmd)
	_, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	repo := database.NewProfileRepository(db)
	existing, err := commandutil.LoadProfileFromRepo(ctx, repo, key)
	if err != nil {
		return err
	}
	if err := repo.Delete(ctx, existing.ID); err != nil {
		return fmt.Errorf("failed to delete profile %q: %w", key, err)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted profile %q (slug: %s, id: %s)\n", existing.Name, existing.Slug, existing.ID)
	return err
}

func runExport(cmd *cobra.Command, key, configFile string) error {
	ctx := commandContext(cmd)
	_, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	p, err := commandutil.LoadProfileByKeyWithDB(ctx, db, key)
	if err != nil {
		return err
	}
	yamlBytes, err := profile.MarshalYAML(p)
	if err != nil {
		return fmt.Errorf("failed to marshal profile YAML: %w", err)
	}

	outputPath, _ := cmd.Flags().GetString("output")
	trimmedOut := strings.TrimSpace(outputPath)
	if trimmedOut == "" || trimmedOut == "-" {
		_, err := cmd.OutOrStdout().Write(yamlBytes)
		return err
	}

	if err := os.WriteFile(trimmedOut, yamlBytes, 0o644); err != nil {
		return fmt.Errorf("failed to write profile YAML to %s: %w", trimmedOut, err)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Exported profile %q to %s\n", p.Slug, trimmedOut)
	return err
}

func runImport(cmd *cobra.Command, inputPath, configFile string) error {
	var data []byte
	var err error
	if inputPath == "-" {
		data, err = io.ReadAll(cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(inputPath)
	}
	if err != nil {
		return fmt.Errorf("failed to read profile YAML: %w", err)
	}

	p, err := profile.UnmarshalYAML(data)
	if err != nil {
		return err
	}
	p.Name = strings.TrimSpace(p.Name)
	p.Slug = strings.TrimSpace(p.Slug)
	if p.Slug == "" && p.Name != "" {
		p.Slug = profile.NormalizeSlug(p.Name)
	}
	p.ID = uuid.New().String()
	p.Version = 1

	ctx := commandContext(cmd)
	baseCfg, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	repo := database.NewProfileRepository(db)
	if err := persistNewProfile(ctx, baseCfg, repo, p); err != nil {
		return err
	}

	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Imported profile %q (slug: %s, id: %s)\n", p.Name, p.Slug, p.ID)
	return err
}
