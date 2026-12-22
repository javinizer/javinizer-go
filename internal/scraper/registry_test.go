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

func testConfigWithOverrides(overrides map[string]*models.ScraperSettings) ScraperRegistryConfig {
	cfg := ScraperRegistryConfig{Overrides: make(map[string]models.ScraperSettings, len(overrides))}
	for name, ms := range overrides {
		if ms == nil {
			continue
		}
		s := *ms
		s.Cookies = maps.Clone(ms.Cookies)
		if ms.ScrapeActress != nil {
			v := *ms.ScrapeActress
			s.ScrapeActress = &v
		}
		if ms.ExtraPlaceholderHashes != nil {
			s.ExtraPlaceholderHashes = append([]string(nil), ms.ExtraPlaceholderHashes...)
		}
		cfg.Overrides[name] = s
	}
	return cfg
}

type testScraper struct {
	name    string
	enabled bool
}

func (s *testScraper) Name() string                                                  { return s.name }
func (s *testScraper) Search(context.Context, string) (*models.ScraperResult, error) { return nil, nil }
func (s *testScraper) GetURL(context.Context, string) (string, error)                { return "", nil }
func (s *testScraper) IsEnabled() bool                                               { return s.enabled }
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
	require.True(t, client.IsValid(), "%s must expose its client to this contract", instance.Name())
	require.False(t, client.IsNil())
	return time.Duration(client.Elem().FieldByName("httpClient").Elem().FieldByName("Timeout").Int())
}

func TestNewDefaultScraperRegistry_SkipsNilConstructor(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "nil-constructor-scraper",
		Defaults: models.ScraperSettings{Enabled: true},
	})
	registry, err := NewDefaultScraperRegistryFrom(reg, testConfigWithOverrides(map[string]*models.ScraperSettings{
		"nil-constructor-scraper": {Enabled: true},
	}), nil, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, registry)
	assert.Empty(t, registry.GetAllInstances())
}

func TestR18DumpPolicyFromApp(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	var got scraperutil.ScraperDeps
	reg.Register(scraperutil.ScraperRegistration{
		Name: "r18dev",
		Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
			got = deps
			return &testScraper{name: "r18dev", enabled: true}, nil
		},
		Defaults: models.ScraperSettings{Enabled: true},
	})
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.R18DevDump.LookupStrategy = "legacy"
	cfg.Metadata.R18DevDump.MaxAgeDays = 14
	cfg.Metadata.RequiredFields = []string{"runtime"}
	options := ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults())
	cfg.Metadata.RequiredFields[0] = "title"
	store := &r18devdump.Store{}
	PopulateScraperRegistry(reg, options, nil, store, nil)
	require.Same(t, store, got.R18DevDump)
	require.Equal(t, "legacy", got.R18DevDumpStrategy)
	require.Equal(t, 14, got.R18DevDumpMaxAgeDays)
	require.Equal(t, []string{"runtime"}, got.RequiredFields)
}

func TestScraperRegistryConfigFromApp_DownloadProxy(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Proxy = models.ProxyConfig{Enabled: true, DefaultProfile: "main", Profiles: map[string]models.ProxyProfile{"main": {URL: "http://proxy.invalid:8080"}}}
	assert.Nil(t, ScraperRegistryConfigFromApp(cfg, nil, nil).DownloadProxy, "disabled")
	cfg.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: true}
	got := ScraperRegistryConfigFromApp(cfg, nil, nil).DownloadProxy
	require.NotNil(t, got)
	assert.True(t, got.Enabled)
	cfg.Scrapers.Proxy.Profiles = nil
	assert.Nil(t, ScraperRegistryConfigFromApp(cfg, nil, nil).DownloadProxy, "resolves to no proxy")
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

func TestPopulateScraperRegistryPassesActressLookup(t *testing.T) {
	for _, lookup := range []models.ActressDMMIDLookup{nil, registryActressLookup{}} {
		reg := scraperutil.NewScraperRegistry()
		var got scraperutil.ScraperDeps
		reg.Register(scraperutil.ScraperRegistration{
			Name: "probe",
			Constructor: func(deps scraperutil.ScraperDeps) (models.Scraper, error) {
				got = deps
				return &testScraper{name: "probe", enabled: true}, nil
			},
		})
		PopulateScraperRegistry(reg, ScraperRegistryConfig{Overrides: map[string]models.ScraperSettings{"probe": {Enabled: true}}}, nil, nil, lookup)
		require.Equal(t, lookup, got.ActressLookup)
		require.NoError(t, reg.Close())
	}
}
