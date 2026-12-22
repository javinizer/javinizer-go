package version_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	versioncmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/version"
	"github.com/javinizer/javinizer-go/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersionCommand_CheckHonorsJAVINIZER_CONFIG(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	configText := `config_version: 3
system:
  version_check_enabled: false
  version_check_interval_hours: 24
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(configText), 0644))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)

	cmd := versioncmd.NewCommand()
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"--check"})

	err := cmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, strings.TrimSpace(out.String()), "Update checks are disabled in configuration")
	assert.Equal(t, "", strings.TrimSpace(errBuf.String()))
}

// TestNewCommand_ShortFlagOutput2 tests the -s flag path that prints version.Short().
func TestNewCommand_ShortFlagOutput2(t *testing.T) {
	cmd := versioncmd.NewCommand()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"-s"})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.Equal(t, version.Short()+"\n", stdout.String())
}
