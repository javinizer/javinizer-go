package profile

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/internal/cliutil"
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

	showCmd := cliutil.ResolvedConfigCmd("show <id|slug|name>", "Show profile details", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, cfgPath string) error {
		return runShow(cmd, args[0], cfgPath)
	})
	showCmd.Flags().Bool("effective", false, "Print full merged redacted configuration YAML")

	createCmd := cliutil.ResolvedConfigCmd("create <name>", "Create a new profile", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, cfgPath string) error {
		return runCreate(cmd, args[0], cfgPath)
	})
	createCmd.Flags().String("slug", "", "Custom URL-friendly slug (defaults to normalized name)")
	createCmd.Flags().String("description", "", "Profile description")
	createCmd.Flags().String("source-dir", "", "Default source directory for this profile")
	createCmd.Flags().String("dest-dir", "", "Default destination directory for this profile")
	createCmd.Flags().String("clone-from", "", "Clone overrides and defaults from an existing profile (id, slug, or name)")

	exportCmd := cliutil.ResolvedConfigCmd("export <id|slug|name>", "Export a profile as YAML", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, cfgPath string) error {
		return runExport(cmd, args[0], cfgPath)
	})
	exportCmd.Flags().StringP("output", "o", "", "Output file path (default: stdout)")

	profileCmd.AddCommand(
		cliutil.ResolvedConfigCmd("list", "List all profiles", cobra.NoArgs, func(cmd *cobra.Command, _ []string, cfgPath string) error {
			return runList(cmd, cfgPath)
		}),
		showCmd,
		createCmd,
		cliutil.ResolvedConfigCmd("delete <id|slug|name>", "Delete a profile", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, cfgPath string) error {
			return runDelete(cmd, args[0], cfgPath)
		}),
		exportCmd,
		cliutil.ResolvedConfigCmd("import <file>", "Import a profile from YAML (use - for stdin)", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, cfgPath string) error {
			return runImport(cmd, args[0], cfgPath)
		}),
	)

	return profileCmd
}

func withProfileDB(ctx context.Context, configFile string, fn func(*config.Config, *database.DB) error) error {
	baseCfg, db, err := openBaseConfigAndDB(ctx, configFile)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return fn(baseCfg, db)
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

func persistNewProfile(ctx context.Context, baseCfg *config.Config, repo database.ProfileRepositoryInterface, p *profile.Profile) error {
	return profile.Create(ctx, repo, p, func(p *profile.Profile) error {
		_, _, err := commandutil.ResolveEffectiveConfig(baseCfg, p, nil, fmt.Sprintf("invalid merged config for profile %q", p.Slug))
		return err
	})
}

func displayOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

func runList(cmd *cobra.Command, configFile string) error {
	ctx := cmd.Context()
	return withProfileDB(ctx, configFile, func(_ *config.Config, db *database.DB) error {
		rows, err := database.NewProfileRepository(db).List(ctx)
		if err != nil {
			return fmt.Errorf("failed to list profiles: %w", err)
		}

		w := cmd.OutOrStdout()
		if len(rows) == 0 {
			_, err := fmt.Fprintln(w, "No profiles configured.")
			return err
		}

		var buf bytes.Buffer
		tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "SLUG\tNAME\tSOURCE DIR\tDESTINATION DIR\tOVERRIDES\tVERSION")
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
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\tv%d\n",
				p.Slug, p.Name, displayOrDash(p.SourceDir), displayOrDash(p.DestinationDir), overridesText, p.Version)
		}
		_ = tw.Flush()
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "\nTotal: %d profile(s)\n", len(rows))
		return err
	})
}

func runShow(cmd *cobra.Command, key, configFile string) error {
	ctx := cmd.Context()
	return withProfileDB(ctx, configFile, func(baseCfg *config.Config, db *database.DB) error {
		p, err := commandutil.LoadProfileByKeyWithDB(ctx, db, key)
		if err != nil {
			return err
		}

		effective, _ := cmd.Flags().GetBool("effective")
		w := cmd.OutOrStdout()
		if effective {
			mergedCfg, _, err := commandutil.ResolveEffectiveConfig(baseCfg, p, nil, fmt.Sprintf("invalid merged config for profile %q", p.Slug))
			if err != nil {
				return err
			}
			yamlBytes, _ := yaml.Marshal(mergedCfg.WithScraperDefaults().Redact())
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

		lines := []struct{ label, value string }{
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
			yamlBytes, _ := profile.MarshalYAML(p)
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
			if _, err := w.Write(yamlBytes); err != nil {
				return err
			}
		}
		return nil
	})
}

func runCreate(cmd *cobra.Command, rawName, configFile string) error {
	ctx := cmd.Context()
	return withProfileDB(ctx, configFile, func(baseCfg *config.Config, db *database.DB) error {
		repo := database.NewProfileRepository(db)
		p := &profile.Profile{}

		if cloneFrom, _ := cmd.Flags().GetString("clone-from"); strings.TrimSpace(cloneFrom) != "" {
			src, err := commandutil.LoadProfileFromRepo(ctx, repo, cloneFrom)
			if err != nil {
				return fmt.Errorf("source profile lookup failed: %w", err)
			}
			p.CopyDefaultsFrom(src)
		}

		p.Name = rawName
		p.Slug, _ = cmd.Flags().GetString("slug")
		profile.PrepareNew(p)
		for _, field := range []struct {
			flag string
			dst  *string
		}{
			{"description", &p.Description},
			{"source-dir", &p.SourceDir},
			{"dest-dir", &p.DestinationDir},
		} {
			if cmd.Flags().Changed(field.flag) {
				*field.dst, _ = cmd.Flags().GetString(field.flag)
			}
		}

		if err := persistNewProfile(ctx, baseCfg, repo, p); err != nil {
			return err
		}
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "Created profile %q (slug: %s, id: %s)\n", p.Name, p.Slug, p.ID)
		return err
	})
}

func runDelete(cmd *cobra.Command, key, configFile string) error {
	ctx := cmd.Context()
	return withProfileDB(ctx, configFile, func(_ *config.Config, db *database.DB) error {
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
	})
}

func runExport(cmd *cobra.Command, key, configFile string) error {
	ctx := cmd.Context()
	return withProfileDB(ctx, configFile, func(_ *config.Config, db *database.DB) error {
		p, err := commandutil.LoadProfileByKeyWithDB(ctx, db, key)
		if err != nil {
			return err
		}
		yamlBytes, _ := profile.MarshalYAML(p)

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
	})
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
	profile.PrepareNew(p)

	ctx := cmd.Context()
	return withProfileDB(ctx, configFile, func(baseCfg *config.Config, db *database.DB) error {
		if err := persistNewProfile(ctx, baseCfg, database.NewProfileRepository(db), p); err != nil {
			return err
		}
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "Imported profile %q (slug: %s, id: %s)\n", p.Name, p.Slug, p.ID)
		return err
	})
}
