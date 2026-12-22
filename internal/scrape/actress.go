package scrape

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

func enrichActressesFromDB(ctx context.Context, scraped *models.Movie, actressRepo database.ActressRepositoryInterface, cfg *Config) int {
	if cfg == nil || !cfg.ActressDBEnabled {
		return 0
	}
	if actressRepo == nil || scraped == nil {
		return 0
	}

	enriched := 0
	for i := range scraped.Actresses {
		actress := &scraped.Actresses[i]
		dbActress, err := lookupActress(ctx, actressRepo, actress)
		if err != nil || dbActress == nil {
			continue
		}
		if !dbActress.Verified {
			continue
		}
		if enrichActressFields(actress, dbActress) {
			enriched++
		}
	}
	return enriched
}

func tryLookup(find func() (*models.Actress, error), format string, args ...any) (*models.Actress, bool) {
	found, err := find()
	if err == nil {
		return found, true
	}
	if !database.IsNotFound(err) {
		logging.Debugf(format, append(args, err)...)
	}
	return nil, false
}

func lookupActress(ctx context.Context, actressRepo database.ActressRepositoryInterface, actress *models.Actress) (*models.Actress, error) {
	if actress.DMMID > 0 {
		if found, ok := tryLookup(func() (*models.Actress, error) {
			return actressRepo.FindByDMMID(ctx, actress.DMMID)
		}, "Actress DB lookup by DMMID %d failed: %v", actress.DMMID); ok {
			return found, nil
		}
	}
	if actress.JapaneseName != "" {
		if found, ok := tryLookup(func() (*models.Actress, error) {
			return actressRepo.FindByJapaneseName(ctx, actress.JapaneseName)
		}, "Actress DB lookup by JapaneseName %s failed: %v", actress.JapaneseName); ok {
			return found, nil
		}
	}
	if actress.FirstName != "" && actress.LastName != "" {
		if found, ok := tryLookup(func() (*models.Actress, error) {
			return actressRepo.FindByFirstNameLastName(ctx, actress.FirstName, actress.LastName)
		}, "Actress DB lookup by name %s %s failed: %v", actress.LastName, actress.FirstName); ok {
			return found, nil
		}
	}
	return nil, database.ErrNotFound
}

func enrichActressFields(actress *models.Actress, dbActress *models.Actress) bool {
	changed := false
	for _, pair := range []struct {
		dst *string
		src string
	}{
		{&actress.ThumbURL, dbActress.ThumbURL},
		{&actress.FirstName, dbActress.FirstName},
		{&actress.LastName, dbActress.LastName},
		{&actress.JapaneseName, dbActress.JapaneseName},
	} {
		if fillIfBlank(pair.dst, pair.src) {
			changed = true
		}
	}
	if changed {
		logging.Debugf("Enriched actress %s from database (ThumbURL=%s)", actress.FullName(), actress.ThumbURL)
	}
	return changed
}
