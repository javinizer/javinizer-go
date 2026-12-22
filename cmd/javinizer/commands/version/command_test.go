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
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("config_version: 3\nsystem:\n  version_check_enabled: false\n  version_check_interval_hours: 24\n"), 0o644))
	t.Setenv("JAVINIZER_CONFIG", cfgPath)
	cmd := versioncmd.NewCommand()
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"--check"})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, strings.TrimSpace(out.String()), "Update checks are disabled in configuration")
	assert.Empty(t, strings.TrimSpace(errBuf.String()))
}

func TestNewCommand_ShortFlagOutput2(t *testing.T) {
	cmd := versioncmd.NewCommand()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"-s"})
	require.NoError(t, cmd.Execute())
	assert.Equal(t, version.Short()+"\n", stdout.String())
}
