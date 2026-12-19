package scraper

import (
	"reflect"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clientTimeout reads the HTTP timeout of a scraper's Resty client.
func clientTimeout(t *testing.T, instance models.Scraper) time.Duration {
	t.Helper()
	elem := reflect.ValueOf(instance).Elem()
	client := elem.FieldByName("client")
	if !client.IsValid() {
		client = elem.FieldByName("Client")
	}
	require.True(t, client.IsValid(), "%s must expose its client to this contract", instance.Name())
	require.False(t, client.IsNil())
	return time.Duration(client.Elem().FieldByName("httpClient").Elem().FieldByName("Timeout").Int())
}

func TestGlobalTimeoutAppliesToEveryScraper(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.TimeoutSeconds = 60
	cfg.Scrapers.Overrides["javbus"] = &models.ScraperSettings{Timeout: 15}

	reg := scraperutil.NewScraperRegistry()
	RegisterAll(reg)
	PopulateScraperRegistry(reg, ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()), nil, nil, nil)
	t.Cleanup(func() { require.NoError(t, reg.Close()) })

	instances := reg.GetAllInstances()
	require.Len(t, instances, len(reg.Names()))
	for _, instance := range instances {
		want := 60 * time.Second
		if instance.Name() == "javbus" {
			want = 15 * time.Second
		}
		assert.Equal(t, want, clientTimeout(t, instance), instance.Name())
	}
}
