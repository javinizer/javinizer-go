package commandutil

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveConfigPath(t *testing.T) {
	t.Run("uses JAVINIZER_CONFIG when flag not explicitly set", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		assert.Equal(t, "/env/config.yaml", ResolveConfigPath(cmd))
	})

	t.Run("explicit --config flag wins over JAVINIZER_CONFIG", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		require.NoError(t, cmd.Flags().Set("config", "/flag/config.yaml"))
		assert.Equal(t, "/flag/config.yaml", ResolveConfigPath(cmd))
	})

	t.Run("nil cmd uses JAVINIZER_CONFIG when set", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		assert.Equal(t, "/env/config.yaml", ResolveConfigPath(nil))
	})

	t.Run("explicit non-default fallback wins when env set", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "/env/config.yaml")
		assert.Equal(t, "/custom/config.yaml", ResolveConfigFile(nil, "/custom/config.yaml"))
	})

	t.Run("returns default when JAVINIZER_CONFIG unset", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", "")
		cmd := &cobra.Command{Use: "test"}
		cmd.Flags().String("config", "configs/config.yaml", "")
		assert.Equal(t, "configs/config.yaml", ResolveConfigPath(cmd))
	})
}
