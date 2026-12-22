package batch

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/models"
)

func shouldPreserveReviewCast(view *contracts.MovieView, baseline *models.Movie) bool {
	payload := contracts.MovieViewToModel(view)
	preserve := shouldPreserveCachedActresses(payload, baseline)
	if preserve && payload.Actresses != nil && baseline != nil &&
		strings.TrimSpace(view.CastVersion) != "" && view.CastVersion != models.ActressCastVersion(baseline.Actresses) && !castVersionMatchesEcho(view) {
		return false
	}
	return preserve
}

func castVersionMatchesEcho(view *contracts.MovieView) bool {
	cast := contracts.ActressViewSliceToModels(view.Actresses)
	for i, actress := range view.Actresses {
		cast[i].NameKey = actress.NameKey
		cast[i].Verified = actress.Verified
		cast[i].Origin = actress.Origin
	}
	return view.CastVersion == models.ActressCastVersion(cast)
}
