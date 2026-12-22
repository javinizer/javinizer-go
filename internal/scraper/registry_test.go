package scraper

import (
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testScraper struct{ name string }

func (s *testScraper) Name() string                                                  { return s.name }
func (s *testScraper) Search(context.Context, string) (*models.ScraperResult, error) { return nil, nil }
func (s *testScraper) GetURL(context.Context, string) (string, error)                { return "", nil }
func (s *testScraper) IsEnabled() bool                                               { return true }
func (s *testScraper) Config() *models.ScraperSettings                               { return nil }
func (s *testScraper) Close() error                                                  { return nil }

type registryActressLookup struct{}

func (registryActressLookup) FindByDMMID(context.Context, int) (*models.Actress, error) {
	return nil, nil
}

func clientTimeout(t *testing.T, instance models.Scraper) time.Duration {
	t.Helper()
	elem := reflect.ValueOf(instance).Elem()
	client := elem.FieldByName("client")
	if !client.IsValid() {
		client = elem.FieldByName("Client")
	}
	require.True(t, client.IsValid() && !client.IsNil(), "%s client missing", instance.Name())
	return time.Duration(client.Elem().FieldByName("httpClient").Elem().FieldByName("Timeout").Int())
}

func TestRegistryAndConfigFromApp(t *testing.T) {
	nilReg := scraperutil.NewScraperRegistry()
	nilReg.Register(scraperutil.ScraperRegistration{Name: "nil-constructor-scraper", Defaults: models.ScraperSettings{Enabled: true}})
	ov := &models.ScraperSettings{Enabled: true}
	cfgMap := map[string]models.ScraperSettings{"nil-constructor-scraper": *ov}
	cfgMap["nil-constructor-scraper"] = models.ScraperSettings{Enabled: ov.Enabled, Cookies: maps.Clone(ov.Cookies)}
	registry, err := NewDefaultScraperRegistryFrom(nilReg, ScraperRegistryConfig{Overrides: cfgMap}, nil, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, registry.GetAllInstances())

	reg := scraperutil.NewScraperRegistry()
	var got scraperutil.ScraperDeps
	reg.Register(scraperutil.ScraperRegistration{Name: "r18dev", Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
		got = deps
		return &testScraper{name: "r18dev"}, nil
	}, Defaults: models.ScraperSettings{Enabled: true}})
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.R18DevDump.LookupStrategy, cfg.Metadata.R18DevDump.MaxAgeDays = "legacy", 14
	cfg.Metadata.RequiredFields = []string{"runtime"}
	options := ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults())
	cfg.Metadata.RequiredFields[0] = "title"
	store := &r18devdump.Store{}
	PopulateScraperRegistry(reg, options, nil, store, nil)
	assert.Same(t, store, got.R18DevDump)
	assert.Equal(t, "legacy", got.R18DevDumpStrategy)
	assert.Equal(t, 14, got.R18DevDumpMaxAgeDays)
	assert.Equal(t, []string{"runtime"}, got.RequiredFields)

	pCfg := config.DefaultConfig(nil, nil)
	pCfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://proxy.invalid:8080"}}}
	assert.Nil(t, ScraperRegistryConfigFromApp(pCfg, nil, nil).DownloadProxy)
	pCfg.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: true}
	dp := ScraperRegistryConfigFromApp(pCfg, nil, nil).DownloadProxy
	require.NotNil(t, dp)
	assert.True(t, dp.Enabled)
	pCfg.Scrapers.Proxy.Profiles = nil
	assert.Nil(t, ScraperRegistryConfigFromApp(pCfg, nil, nil).DownloadProxy)

	tCfg := config.DefaultConfig(nil, nil)
	tCfg.Scrapers.TimeoutSeconds = 60
	tCfg.Scrapers.Overrides["javbus"] = &models.ScraperSettings{Timeout: 15}
	all := scraperutil.NewScraperRegistry()
	RegisterAll(all)
	PopulateScraperRegistry(all, ScraperRegistryConfigFromApp(tCfg, all.Names(), all.GetAllDefaults()), nil, nil, nil)
	t.Cleanup(func() { require.NoError(t, all.Close()) })
	instances := all.GetAllInstances()
	require.Len(t, instances, len(all.Names()))
	for _, inst := range instances {
		want := 60 * time.Second
		if inst.Name() == "javbus" {
			want = 15 * time.Second
		}
		assert.Equal(t, want, clientTimeout(t, inst), inst.Name())
	}

	for _, lookup := range []models.ActressDMMIDLookup{nil, registryActressLookup{}} {
		lr := scraperutil.NewScraperRegistry()
		var lGot scraperutil.ScraperDeps
		lr.Register(scraperutil.ScraperRegistration{Name: "probe", Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			lGot = deps
			return &testScraper{name: "probe"}, nil
		}})
		PopulateScraperRegistry(lr, ScraperRegistryConfig{Overrides: map[string]models.ScraperSettings{"probe": {Enabled: true}}}, nil, nil, lookup)
		require.Equal(t, lookup, lGot.ActressLookup)
		require.NoError(t, lr.Close())
	}
}
