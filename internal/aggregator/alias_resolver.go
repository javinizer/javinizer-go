package aggregator

import (
	"context"
	"strings"
	"sync"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

type aliasResolver struct {
	cfg   *MetadataConfig
	repo  aliasLookup
	cache map[string]string
	mu    sync.RWMutex
}

// NewAliasResolver creates an AliasResolver from config and an optional repository.
func NewAliasResolver(cfg *MetadataConfig, repo aliasLookup) *aliasResolver {
	if cfg == nil {
		return nil
	}
	ar := &aliasResolver{
		cfg:   cfg,
		repo:  repo,
		cache: make(map[string]string),
	}
	if cfg.ActressDatabase.Enabled && repo != nil {
		ar.loadCache(context.Background())
	}
	return ar
}

func (ar *aliasResolver) Resolve(actress *models.Actress) {
	if ar == nil || actress == nil {
		return
	}

	if !ar.cfg.ActressDatabase.Enabled || !ar.cfg.ActressDatabase.ConvertAlias {
		return
	}

	ar.mu.RLock()
	defer ar.mu.RUnlock()

	if actress.JapaneseName != "" {
		if canonical, found := ar.lookupLocked(actress.JapaneseName, "", ""); found {
			actress.JapaneseName = canonical
			return
		}
	}

	if actress.FirstName != "" || actress.LastName != "" {
		canonical, found := ar.lookupLocked("", actress.FirstName, actress.LastName)
		if !found || canonical == "" {
			return
		}
		first, last := models.SplitFullName(canonical)
		if last != "" && !strings.Contains(last, " ") {
			actress.LastName = first
			actress.FirstName = last
		} else {
			actress.JapaneseName = canonical
		}
	}
}

func (ar *aliasResolver) CanonicalName(japaneseName, firstName, lastName string) string {
	if ar == nil || !ar.cfg.ActressDatabase.Enabled {
		return ""
	}

	ar.mu.RLock()
	defer ar.mu.RUnlock()

	if canonical, found := ar.lookupLocked(japaneseName, firstName, lastName); found {
		return canonical
	}
	return ""
}

func (ar *aliasResolver) cacheLookupLocked(name string) (string, bool) {
	if canonical, found := ar.cache[models.NormalizeActressNameKey(name)]; found {
		return canonical, true
	}
	canonical, found := ar.cache[name]
	return canonical, found
}

func (ar *aliasResolver) lookupLocked(japaneseName, firstName, lastName string) (string, bool) {
	if japaneseName != "" {
		if canonical, found := ar.cacheLookupLocked(japaneseName); found {
			return canonical, true
		}
	}

	if firstName != "" && lastName != "" {
		if canonical, found := ar.cacheLookupLocked(firstName + " " + lastName); found {
			return canonical, true
		}
		if canonical, found := ar.cacheLookupLocked(lastName + " " + firstName); found {
			return canonical, true
		}
	} else if single := strings.TrimSpace(firstName + lastName); single != "" {
		if canonical, found := ar.cacheLookupLocked(single); found {
			return canonical, true
		}
	}

	return "", false
}

func (ar *aliasResolver) Reload(ctx context.Context) {
	if ar == nil {
		return
	}
	ar.loadCache(ctx)
}

func (ar *aliasResolver) loadCache(ctx context.Context) {
	if ar.repo == nil {
		return
	}

	aliasMap, err := ar.repo.GetAliasMap(ctx)
	if err == nil {
		normalized := make(map[string]string, len(aliasMap))
		for alias, canonical := range aliasMap {
			key := models.NormalizeActressNameKey(alias)
			if key != "" {
				normalized[key] = canonical
			}
		}
		ar.mu.Lock()
		ar.cache = normalized
		ar.mu.Unlock()
	} else {
		logging.Warnf("aliasResolver: failed to load actress aliases: %v", err)
	}
}
