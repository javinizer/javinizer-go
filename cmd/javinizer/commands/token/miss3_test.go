package token

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMiss3_RunCreate_Success(t *testing.T) {
	configPath := setupMissTestDB(t)

	cmd := newCreateCommand()
	require.NoError(t, cmd.Flags().Set("name", "miss3-test"))

	result, err := RunCreate(cmd, nil, configPath)
	require.NoError(t, err)
	assert.Equal(t, "miss3-test", result.Name)
	assert.NotEmpty(t, result.Token)
	assert.NotEmpty(t, result.ID)
}

func TestMiss3_RunRevoke_ByID(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "revoke-miss3"))
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	result, err := RunRevoke(&cobra.Command{}, []string{createResult.ID}, configPath)
	require.NoError(t, err)
	assert.True(t, result.Revoked)
}

func TestMiss3_RunRevoke_ByPrefix(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "revoke-prefix-miss3"))
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	result, err := RunRevoke(&cobra.Command{}, []string{"jv_" + createResult.TokenPrefix}, configPath)
	require.NoError(t, err)
	assert.True(t, result.Revoked)
}

func TestMiss3_RunList_Empty(t *testing.T) {
	configPath := setupMissTestDB(t)

	entries, err := RunList(&cobra.Command{}, nil, configPath)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestMiss3_RunList_WithTokens(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "list-miss3"))
	_, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	entries, err := RunList(&cobra.Command{}, nil, configPath)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	assert.Equal(t, "list-miss3", entries[0].Name)
}

func TestMiss3_RunCreate_TextNamed(t *testing.T) {
	configPath := setupMissTestDB(t)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"token", "create", "--name", "miss3-named-text"})

	err := rootCmd.Execute()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Token created successfully!")
	assert.Contains(t, output, "miss3-named-text")
}

func TestMiss3_RunCreate_TextUnnamed(t *testing.T) {
	configPath := setupMissTestDB(t)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"token", "create"})

	err := rootCmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, buf.String(), "(unnamed)")
}

func TestMiss3_RunCreate_JSON(t *testing.T) {
	configPath := setupMissTestDB(t)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"token", "create", "--name", "miss3-json", "--json"})

	err := rootCmd.Execute()
	require.NoError(t, err)

	var result map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(buf.String()), &result))
	assert.Equal(t, "miss3-json", result["name"])
}

func TestMiss3_RunRevoke_TextByID(t *testing.T) {
	configPath := setupMissTestDB(t)

	// Create a token first
	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "revoke-text-miss3"))
	createResult, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"token", "revoke", createResult.ID})

	err = rootCmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, buf.String(), "Token revoked successfully!")
}

func TestMiss3_RunList_EmptyText(t *testing.T) {
	configPath := setupMissTestDB(t)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"token", "list"})

	err := rootCmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, buf.String(), "No active tokens found.")
}

func TestMiss3_RunList_WithTokensText(t *testing.T) {
	configPath := setupMissTestDB(t)

	createCmd := newCreateCommand()
	require.NoError(t, createCmd.Flags().Set("name", "list-text-miss3"))
	_, err := RunCreate(createCmd, nil, configPath)
	require.NoError(t, err)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"token", "list"})

	err = rootCmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, buf.String(), "list-text-miss3")
	assert.Contains(t, buf.String(), "never")
}

// Suppress unused imports
var _ = context.Background
var _ = os.ReadFile
