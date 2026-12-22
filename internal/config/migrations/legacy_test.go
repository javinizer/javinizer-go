package migrations

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/stretchr/testify/assert"
)

func TestLegacyMigration_Info(t *testing.T) {
	m := config.NewLegacyMigration()

	assert.Equal(t, []int{0, 1, 2}, m.FromVersions())
	assert.Equal(t, 3, m.ToVersion())
	assert.Contains(t, m.Description(), "Backup")
}
