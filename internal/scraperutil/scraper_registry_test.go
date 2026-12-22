package scraperutil_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/dmm"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockScraper struct {
	name    string
	enabled bool
}

func (m *mockScraper) Name() string                                                  { return m.name }
func (m *mockScraper) IsEnabled() bool                                               { return m.enabled }
func (m *mockScraper) Search(context.Context, string) (*models.ScraperResult, error) { return nil, nil }
func (m *mockScraper) GetURL(context.Context, string) (string, error)                { return "", nil }
func (m *mockScraper) Config() *models.ScraperSettings                               { return &models.ScraperSettings{} }
func (m *mockScraper) Close() error                                                  { return nil }

type queryResolverScraper struct {
	mockScraper
	query string
	match bool
}

func (q *queryResolverScraper) ResolveSearchQuery(string) (string, bool) { return q.query, q.match }

type registryResolverScraper struct{ mockScraper }

func (s *registryResolverScraper) Name() string {
	if s == nil {
		return "nullable"
	}
	return s.mockScraper.Name()
}
func (*registryResolverScraper) ResolveDownloadProxyForHost(string) (*models.ProxyConfig, *models.ProxyConfig, bool) {
	return nil, nil, false
}

type closingScraper struct {
	mockScraper
	closes atomic.Int32
	err    error
}

func (s *closingScraper) Close() error { s.closes.Add(1); return s.err }

func TestRegistry_InstancesAndPriority(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	require.NotNil(t, reg)
	assert.Empty(t, reg.GetAllInstances())
	assert.NotNil(t, reg.GetAll())

	reg.RegisterInstance(&mockScraper{name: "c", enabled: true})
	reg.RegisterInstance(&mockScraper{name: "b", enabled: false})
	reg.RegisterInstance(&mockScraper{name: "a", enabled: true})

	enabled := reg.GetEnabledInstances()
	require.Len(t, enabled, 2)
	assert.Equal(t, "a", enabled[0].Name())
	assert.Equal(t, "c", enabled[1].Name())

	assert.Len(t, reg.GetInstancesByPriority(nil), 2)
	assert.Len(t, reg.GetInstancesByPriority([]string{}), 2)
	ordered := reg.GetInstancesByPriority([]string{"c", "a", "b"})
	require.Len(t, ordered, 2)
	assert.Equal(t, "c", ordered[0].Name())
	assert.Equal(t, "a", ordered[1].Name())

	reg2 := scraperutil.NewScraperRegistry()
	reg2.RegisterInstance(&mockScraper{name: "a", enabled: true})
	reg2.RegisterInstance(&queryResolverScraper{mockScraper: mockScraper{name: "b", enabled: true}, query: "resolved-b", match: true})
	reg2.RegisterInstance(&mockScraper{name: "c", enabled: true})
	assert.Equal(t, "b", reg2.GetInstancesByPriorityForInput([]string{"a", "b", "c"}, "input")[0].Name())
	assert.Equal(t, "a", reg2.GetInstancesByPriorityForInput([]string{"a", "b", "c"}, "")[0].Name())
	assert.Equal(t, "a", reg.GetInstancesByPriorityForInput([]string{"a", "c"}, "input")[0].Name())
}

func TestRegistry_InitInstances(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	require.ErrorContains(t, reg.InitInstances(nil), "depsMap cannot be nil")

	reg.Register(scraperutil.ScraperRegistration{
		Name:     "missing-override",
		Priority: 50,
		Constructor: func(scraperutil.ScraperDeps) (models.Scraper, error) {
			t.Fatal("should not run without override")
			return nil, nil
		},
	})
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "failing",
		Priority: 50,
		Constructor: func(scraperutil.ScraperDeps) (models.Scraper, error) {
			return nil, errors.New("boom")
		},
	})
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "nil-return",
		Priority: 50,
		Constructor: func(scraperutil.ScraperDeps) (models.Scraper, error) {
			return nil, nil
		},
	})
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "good",
		Priority: 50,
		Constructor: func(scraperutil.ScraperDeps) (models.Scraper, error) {
			return &mockScraper{name: "good", enabled: true}, nil
		},
	})

	require.NoError(t, reg.InitInstances(map[string]scraperutil.ScraperDeps{
		"failing":    {},
		"nil-return": {},
		"good":       {},
	}))
	instances := reg.GetAllInstances()
	require.Len(t, instances, 1)
	assert.Equal(t, "good", instances[0].Name())
}

func TestRegistry_ThreadSafety_Race(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	reg.RegisterInstance(&mockScraper{name: "a", enabled: true})
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = reg.GetInstance("a")
			_ = reg.GetAllInstances()
		}()
		go func(idx int) {
			defer wg.Done()
			reg.RegisterInstance(&mockScraper{name: fmt.Sprintf("scraper-%d", idx), enabled: true})
		}(i)
	}
	wg.Wait()
}

func TestMetadataOnlyRegistrationAndResolversAndClose(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	t.Cleanup(func() { require.NoError(t, reg.Close()) })
	reg.Register(scraperutil.ScraperRegistration{
		Name: "metadata-only", Description: "Catalog metadata", Priority: 10,
		Options: []models.ScraperOption{{Key: "note", Label: "Note", Type: "string"}},
	})
	dmm.Register(reg)

	meta, ok := reg.Get("metadata-only")
	require.True(t, ok)
	opts, ok := reg.GetOptions("metadata-only")
	require.True(t, ok)
	assert.Equal(t, meta.Options, opts.Options)
	assert.Contains(t, reg.Names(), "metadata-only")

	ctor, ok := reg.GetScraperConstructor("metadata-only")
	assert.False(t, ok)
	assert.Nil(t, ctor)
	ctor, ok = reg.GetScraperConstructor("dmm")
	assert.True(t, ok)
	assert.NotNil(t, ctor)
	assert.NotContains(t, reg.GetScraperConstructors(), "metadata-only")
	assert.Contains(t, reg.GetScraperConstructors(), "dmm")

	require.NoError(t, reg.InitInstances(map[string]scraperutil.ScraperDeps{
		"metadata-only": {Settings: models.ScraperSettings{Enabled: true}},
		"dmm":           {Settings: models.ScraperSettings{Enabled: true}},
	}))
	require.Len(t, reg.GetAllInstances(), 1)
	assert.Equal(t, "dmm", reg.GetAllInstances()[0].Name())
	assert.True(t, reg.IsRegistered("metadata-only"))

	resReg := scraperutil.NewScraperRegistry()
	priority := &registryResolverScraper{mockScraper{name: "z-priority", enabled: true}}
	first := &registryResolverScraper{mockScraper{name: "a-first", enabled: true}}
	last := &registryResolverScraper{mockScraper{name: "b-last", enabled: false}}
	var typedNil *registryResolverScraper
	for _, s := range []models.Scraper{nil, last, priority, first, &mockScraper{name: "plain", enabled: true}, typedNil} {
		resReg.RegisterInstance(s)
	}
	assert.Equal(t, []models.DownloadProxyResolver{priority, first, last, typedNil},
		resReg.CollectDownloadProxyResolvers([]string{"unknown", "z-priority", "plain", "z-priority"}))
	assert.Equal(t, []models.DownloadProxyResolver{first, last, typedNil, priority},
		resReg.CollectDownloadProxyResolvers(nil))

	closeReg := scraperutil.NewScraperRegistry()
	want := errors.New("cleanup failed")
	a := &closingScraper{mockScraper: mockScraper{name: "a"}, err: want}
	b := &closingScraper{mockScraper: mockScraper{name: "b"}}
	closeReg.RegisterInstance(a)
	closeReg.RegisterInstance(b)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if !errors.Is(closeReg.Close(), want) {
				t.Error("lost cleanup failure")
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, a.closes.Load())
	assert.EqualValues(t, 1, b.closes.Load())
	var nilReg *scraperutil.ScraperRegistry
	assert.NoError(t, nilReg.Close())
}
