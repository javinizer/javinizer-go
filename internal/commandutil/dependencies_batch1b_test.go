package commandutil

import (
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoreDeps_GetRegistryOptional(t *testing.T) {
	var nilDeps *CoreDeps
	assert.Nil(t, nilDeps.GetRegistryOptional())

	empty := &CoreDeps{}
	assert.Nil(t, empty.GetRegistryOptional())

	cfg := config.DefaultConfig(nil, nil)
	reg1 := scraperutil.NewScraperRegistry()
	empty.ReplaceReloadable(cfg, reg1)
	assert.Same(t, reg1, empty.GetRegistryOptional())

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				empty.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				got := empty.GetRegistryOptional()
				require.NotNil(t, got)
			}
		}()
	}
	wg.Wait()
	require.NoError(t, empty.Close())
}
