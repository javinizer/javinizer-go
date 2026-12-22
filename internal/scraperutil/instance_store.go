package scraperutil

import (
	"sort"
	"strings"
	"sync"

	"github.com/javinizer/javinizer-go/internal/models"
)

type instanceStore struct {
	mu        sync.RWMutex
	instances map[string]models.Scraper
}

func newInstanceStore() *instanceStore {
	return &instanceStore{
		instances: make(map[string]models.Scraper),
	}
}

func (s *instanceStore) RegisterInstance(scraper models.Scraper) {
	if scraper == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.instances[scraper.Name()] = scraper
}

func (s *instanceStore) GetInstance(name string) (models.Scraper, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	scraper, exists := s.instances[name]
	return scraper, exists
}

func (s *instanceStore) GetAllInstances() []models.Scraper {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, len(s.instances))
	for k := range s.instances {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	scrapers := make([]models.Scraper, 0, len(s.instances))
	for _, k := range keys {
		if s.instances[k] != nil {
			scrapers = append(scrapers, s.instances[k])
		}
	}
	return scrapers
}

func (s *instanceStore) GetEnabledInstances() []models.Scraper {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, len(s.instances))
	for k := range s.instances {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	scrapers := make([]models.Scraper, 0, len(s.instances))
	for _, k := range keys {
		scraper := s.instances[k]
		if scraper != nil && scraper.IsEnabled() {
			scrapers = append(scrapers, scraper)
		}
	}
	return scrapers
}

func (s *instanceStore) GetInstancesByPriority(priority []string) []models.Scraper {
	if len(priority) == 0 {
		return s.GetEnabledInstances()
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	scrapers := make([]models.Scraper, 0, len(s.instances))

	for _, name := range priority {
		if scraper, exists := s.instances[name]; exists {
			if scraper != nil && scraper.IsEnabled() {
				scrapers = append(scrapers, scraper)
			}
		}
	}

	return scrapers
}

func (s *instanceStore) GetInstancesByPriorityForInput(priority []string, input string) []models.Scraper {
	scrapers := s.GetInstancesByPriority(priority)
	input = strings.TrimSpace(input)
	if input == "" || len(scrapers) == 0 {
		return scrapers
	}

	matching := make([]models.Scraper, 0, len(scrapers))
	nonMatching := make([]models.Scraper, 0, len(scrapers))

	for _, scraper := range scrapers {
		if _, ok := models.ResolveSearchQueryForScraper(scraper, input); ok {
			matching = append(matching, scraper)
			continue
		}
		nonMatching = append(nonMatching, scraper)
	}

	if len(matching) == 0 {
		return scrapers
	}

	return append(matching, nonMatching...)
}
