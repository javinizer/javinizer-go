package update

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateCommand_RejectsForceOverwriteWithPreserveNFO(t *testing.T) {
	cmd := NewCommand()
	cmd.SetArgs([]string{"--force-overwrite", "--preserve-nfo", t.TempDir()})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--force-overwrite and --preserve-nfo cannot be used together")
}
