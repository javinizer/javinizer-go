package token

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/internal/cliutil"
	"github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/spf13/cobra"
)

// NewCommand creates the token CLI command and its create, revoke, and list subcommands.
func NewCommand() *cobra.Command {
	tokenCmd := &cobra.Command{
		Use:   "token",
		Short: "Manage API tokens",
		Long:  `Create, revoke, and list API tokens for programmatic access to the Javinizer API`,
	}

	tokenCmd.PersistentFlags().Bool("json", false, "Output in JSON format")
	tokenCmd.AddCommand(newCreateCommand(), newRevokeCommand(), newListCommand())
	return tokenCmd
}

func newCreateCommand() *cobra.Command {
	cmd := cliutil.ConfigCmd("create", "Create a new API token", nil, func(cmd *cobra.Command, _ []string, configFile string) error {
		return runCreate(cmd, configFile)
	})
	cmd.Long = `Create a new API token and display the full token value. The token value will only be shown once.`
	cmd.Flags().String("name", "", "Optional name for the token")
	return cmd
}

func newRevokeCommand() *cobra.Command {
	cmd := cliutil.ConfigCmd("revoke <id-or-prefix>", "Revoke an API token", cobra.ExactArgs(1), func(cmd *cobra.Command, args []string, configFile string) error {
		return runRevoke(cmd, configFile, args[0])
	})
	cmd.Long = `Revoke an API token by its UUID or prefix (e.g., jv_abc12345). The token will be immediately invalidated.`
	return cmd
}

func newListCommand() *cobra.Command {
	cmd := cliutil.ConfigCmd("list", "List all active API tokens", nil, func(cmd *cobra.Command, _ []string, configFile string) error {
		return runList(cmd, configFile)
	})
	cmd.Long = `List all active (non-revoked) API tokens with their names, creation dates, and last used timestamps.`
	return cmd
}

func withTokenService[T any](ctx context.Context, configFile string, fn func(*database.ApiTokenRepository, *token.TokenService) (T, error)) (T, error) {
	var zero T
	cfg, err := commandutil.LoadCLIConfig(configFile, "invalid configuration", nil)
	if err != nil {
		return zero, err
	}
	db, err := commandutil.OpenDB(ctx, cfg)
	if err != nil {
		return zero, fmt.Errorf("failed to initialize dependencies: %w", err)
	}
	defer func() { _ = db.Close() }()
	repo := database.NewApiTokenRepository(db)
	return fn(repo, token.NewTokenService(repo))
}

func emitTokenResult[T any](cmd *cobra.Command, result T, err error, renderText func(T) error) error {
	if err != nil {
		return err
	}
	if jsonOutput, _ := cmd.Flags().GetBool("json"); jsonOutput {
		return printJSON(cmd, result)
	}
	return renderText(result)
}

// RunCreate creates a new API token and returns the result with the full token value.
func RunCreate(cmd *cobra.Command, args []string, configFile string) (*tokenCreateResult, error) {
	name, _ := cmd.Flags().GetString("name")
	return withTokenService(cmd.Context(), configFile, func(_ *database.ApiTokenRepository, svc *token.TokenService) (*tokenCreateResult, error) {
		apiToken, fullToken, err := svc.Create(context.Background(), name)
		if err != nil {
			return nil, fmt.Errorf("failed to create token: %w", err)
		}
		return &tokenCreateResult{
			ID: apiToken.ID, Name: apiToken.Name, TokenPrefix: apiToken.TokenPrefix,
			Token: fullToken, CreatedAt: apiToken.CreatedAt,
		}, nil
	})
}

func runCreate(cmd *cobra.Command, configFile string) error {
	result, err := RunCreate(cmd, nil, configFile)
	return emitTokenResult(cmd, result, err, func(r *tokenCreateResult) error {
		displayName := r.Name
		if displayName == "" {
			displayName = "(unnamed)"
		}
		return cliutil.WriteLines(cmd.OutOrStdout(),
			"",
			"  Token created successfully!",
			"",
			fmt.Sprintf("  Name:    %s", displayName),
			fmt.Sprintf("  ID:      %s", shortID(r.ID)),
			"",
			fmt.Sprintf("  Token:   %s", r.Token),
			"",
			"⚠️  This token value will NOT be shown again. Store it securely.",
			"",
		)
	})
}

// RunRevoke revokes an API token by its UUID or prefix and returns the result.
func RunRevoke(cmd *cobra.Command, args []string, configFile string) (*tokenRevokeResult, error) {
	idOrPrefix := args[0]
	return withTokenService(cmd.Context(), configFile, func(repo *database.ApiTokenRepository, svc *token.TokenService) (*tokenRevokeResult, error) {
		resolvedID, resolvedPrefix := idOrPrefix, ""
		if strings.HasPrefix(idOrPrefix, "jv_") {
			prefix := strings.TrimPrefix(idOrPrefix, "jv_")
			if len(prefix) < 8 {
				return nil, fmt.Errorf("prefix too short: provide at least 8 characters after jv_")
			}
			prefix = prefix[:8]
			existing, err := repo.FindByPrefix(context.Background(), prefix)
			if err != nil {
				return nil, fmt.Errorf("no active token found with prefix jv_%s: %w", prefix, err)
			}
			resolvedID, resolvedPrefix = existing.ID, existing.TokenPrefix
		}
		if err := svc.Revoke(context.Background(), resolvedID); err != nil {
			return nil, fmt.Errorf("failed to revoke token: %w", err)
		}
		if resolvedPrefix == "" {
			if existing, err := repo.FindByID(context.Background(), resolvedID); err == nil {
				resolvedPrefix = existing.TokenPrefix
			}
		}
		return &tokenRevokeResult{ID: resolvedID, Prefix: resolvedPrefix, Revoked: true}, nil
	})
}

func runRevoke(cmd *cobra.Command, configFile string, idOrPrefix string) error {
	result, err := RunRevoke(cmd, []string{idOrPrefix}, configFile)
	return emitTokenResult(cmd, result, err, func(r *tokenRevokeResult) error {
		return cliutil.WriteLines(cmd.OutOrStdout(),
			"",
			"  Token revoked successfully!",
			"",
			fmt.Sprintf("  ID:      %s", shortID(r.ID)),
			fmt.Sprintf("  Prefix:  jv_%s", r.Prefix),
			"",
		)
	})
}

// RunList returns all active (non-revoked) API tokens as list entries.
func RunList(cmd *cobra.Command, args []string, configFile string) ([]tokenListEntry, error) {
	return withTokenService(cmd.Context(), configFile, func(_ *database.ApiTokenRepository, svc *token.TokenService) ([]tokenListEntry, error) {
		tokens, err := svc.List(context.Background())
		if err != nil {
			return nil, fmt.Errorf("failed to list tokens: %w", err)
		}
		entries := make([]tokenListEntry, len(tokens))
		for i, t := range tokens {
			entries[i] = tokenListEntry{
				ID: t.ID, Name: t.Name, TokenPrefix: t.TokenPrefix,
				CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt,
			}
		}
		return entries, nil
	})
}

func runList(cmd *cobra.Command, configFile string) error {
	result, err := RunList(cmd, nil, configFile)
	return emitTokenResult(cmd, result, err, func(r []tokenListEntry) error {
		if len(r) == 0 {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "No active tokens found.")
			return err
		}
		return writeTokenListTable(cmd.OutOrStdout(), r)
	})
}

func writeTokenListTable(output io.Writer, entries []tokenListEntry) error {
	w := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	for i := 0; i <= len(entries); i++ {
		row := [5]string{"ID", "PREFIX", "NAME", "CREATED", "LAST USED"}
		if i > 0 {
			t := entries[i-1]
			name := t.Name
			if name == "" {
				name = "(unnamed)"
			}
			name = cliutil.TruncateRunes(name, 30)

			lastUsed := "never"
			if t.LastUsedAt != nil {
				lastUsed = t.LastUsedAt.Format("2006-01-02 15:04")
			}
			row = [5]string{shortID(t.ID), "jv_" + t.TokenPrefix, name, t.CreatedAt.Format("2006-01-02 15:04"), lastUsed}
		}

		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", row[0], row[1], row[2], row[3], row[4]); err != nil {
			return err
		}
	}

	return w.Flush()
}

func printJSON(cmd *cobra.Command, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return err
}

func shortID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

type tokenCreateResult struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	TokenPrefix string    `json:"token_prefix"`
	Token       string    `json:"token"`
	CreatedAt   time.Time `json:"created_at"`
}

type tokenRevokeResult struct {
	ID      string `json:"id"`
	Prefix  string `json:"prefix"`
	Revoked bool   `json:"revoked"`
}

type tokenListEntry struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
}
