package app

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/desktop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewCommand_RunE_CLIBuildReturnsDesktopStubError(t *testing.T) {
	orig := desktop.BuildDesktop
	desktop.BuildDesktop = "0"
	defer func() { desktop.BuildDesktop = orig }()
	cmd := NewCommand()
	require.NotNil(t, cmd.RunE)
	err := cmd.RunE(cmd, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "desktop mode is not built")
}
