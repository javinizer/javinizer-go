package info

import (
	"bytes"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintUpdateStatus_Disabled(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.VersionCheckEnabled = false

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := printUpdateStatus(cmd, cfg)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "Updates are disabled")
}
