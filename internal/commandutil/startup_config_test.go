package commandutil

import (
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadCLIConfig(t *testing.T) {
	t.Run("loads config and applies flags", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		cfg, err := LoadCLIConfig(cfgPath, "invalid cli config", func(c *config.Config) {
			c.Server.Port = 9876
		})
		require.NoError(t, err)
		require.NotNil(t, cfg)
		assert.Equal(t, 9876, cfg.Server.Port)
	})

	t.Run("wraps load error", func(t *testing.T) {
		dirPath := t.TempDir()
		cfg, err := LoadCLIConfig(dirPath, "invalid cli config", nil)
		require.Error(t, err)
		assert.Nil(t, cfg)
		assert.Contains(t, err.Error(), "failed to load config:")
	})

	t.Run("wraps prepare error with context", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		cfg, err := LoadCLIConfig(cfgPath, "invalid cli config", func(c *config.Config) {
			c.Scrapers.Override("r18dev").Enabled = true
			c.Scrapers.Override("r18dev").SetRateLimit(-1)
		})
		require.Error(t, err)
		assert.Nil(t, cfg)
		assert.Contains(t, err.Error(), "invalid cli config:")
	})
}
