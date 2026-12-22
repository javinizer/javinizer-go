package worker

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/javinizer/javinizer-go/internal/database"

	"github.com/javinizer/javinizer-go/internal/logging"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func mergeLiveReviewEdits(baseline, phaseOut, live *models.Movie) *models.Movie {
	switch {
	case phaseOut == nil && live == nil:
		return baseline.Clone()
	case phaseOut == nil:
		phaseOut = baseline.Clone()
	case live == nil:
		return phaseOut.Clone()
	}
	out := phaseOut.Clone()
	if baseline == nil {
		return out
	}

	if live.ID != baseline.ID {
		out.ID = live.ID
	}

	if !reflect.DeepEqual(live.Poster, baseline.Poster) {
		out.Poster = live.Poster
	}
	if live.Title != baseline.Title {
		out.Title = live.Title
	}
	if live.DisplayTitle != baseline.DisplayTitle {
		out.DisplayTitle = live.DisplayTitle
	}
	if live.OriginalTitle != baseline.OriginalTitle {
		out.OriginalTitle = live.OriginalTitle
	}
	if live.Director != baseline.Director {
		out.Director = live.Director
	}
	if live.Maker != baseline.Maker {
		out.Maker = live.Maker
	}
	if live.Label != baseline.Label {
		out.Label = live.Label
	}
	if live.Series != baseline.Series {
		out.Series = live.Series
	}
	if live.Runtime != baseline.Runtime {
		out.Runtime = live.Runtime
	}
	if live.ReleaseYear != baseline.ReleaseYear {
		out.ReleaseYear = live.ReleaseYear
	}
	if !reflect.DeepEqual(live.ReleaseDate, baseline.ReleaseDate) {
		out.ReleaseDate = live.ReleaseDate
	}
	if live.RatingScore != baseline.RatingScore {
		out.RatingScore = live.RatingScore
	}
	if live.RatingVotes != baseline.RatingVotes {
		out.RatingVotes = live.RatingVotes
	}
	if live.Description != baseline.Description {
		out.Description = live.Description
	}
	if live.TrailerURL != baseline.TrailerURL {
		out.TrailerURL = live.TrailerURL
	}
	if live.ContentID != baseline.ContentID {
		out.ContentID = live.ContentID
	}
	if live.OriginalFileName != baseline.OriginalFileName {
		out.OriginalFileName = live.OriginalFileName
	}
	if live.RatingWarning != baseline.RatingWarning {
		out.RatingWarning = live.RatingWarning
	}
	if live.SourceName != baseline.SourceName {
		out.SourceName = live.SourceName
	}
	if live.SourceURL != baseline.SourceURL {
		out.SourceURL = live.SourceURL
	}
	if !reflect.DeepEqual(live.Translations, baseline.Translations) {
		out.Translations = append([]models.MovieTranslation(nil), live.Translations...)
	}
	if !reflect.DeepEqual(live.Actresses, baseline.Actresses) {
		out.Actresses = append([]models.Actress(nil), live.Actresses...)
	}
	if !reflect.DeepEqual(live.Genres, baseline.Genres) {
		out.Genres = append([]models.Genre(nil), live.Genres...)
	}
	if !reflect.DeepEqual(live.Screenshots, baseline.Screenshots) {
		out.Screenshots = append([]string(nil), live.Screenshots...)
	}
	return out
}

func mergeApplyWritebackMovie(reviewBaseline, authoritativeBaseline, phaseOut, live *models.Movie, snapshot, current *resultstore.MovieResult, authoritative bool) *models.Movie {
	if reviewBaseline == nil {
		reviewBaseline = authoritativeBaseline
	}
	out := mergeLiveReviewEdits(reviewBaseline, phaseOut, live)
	if !authoritative || snapshot == nil || current == nil || snapshot.Revision != current.Revision || authoritativeBaseline == nil {
		return out
	}
	fresh := authoritativeBaseline.Clone()
	out.Actresses = fresh.Actresses
	out.Credits = fresh.Credits
	return out
}

var errApplyPublicationFence = errors.New("apply publication fence failed")

func withApplyPublicationFence(ctx context.Context, inputs applyPhaseInputs, movie *models.Movie, afc *ApplyFileContext, publish func() error) error {
	fencer, ok := inputs.MovieRepo.(database.ApplyPublicationFencer)
	if !ok || movie == nil || strings.TrimSpace(movie.ContentID) == "" {
		return publish()
	}
	generation := movie.RenderGeneration
	if afc != nil {
		generation = afc.PublicationGeneration
	}
	err := fencer.WithApplyPublicationFence(ctx, movie.ContentID, generation, func(_ *models.Movie) error {
		return publish()
	})
	if errors.Is(err, database.ErrApplyPublicationStale) {
		filePath := movie.ID
		if afc != nil && afc.FilePath != "" {
			filePath = afc.FilePath
		}
		logging.Warnf("[Apply] skipping write-back for %s — persisted generation changed during apply", filePath)
		return nil
	}
	if errors.Is(err, database.ErrNotFound) && (afc == nil || !afc.PersistedMovie) {
		return publish()
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errApplyPublicationFence, err)
	}
	return nil
}

func updateApplyFailureWithPublicationFence(ctx context.Context, inputs applyPhaseInputs, movie *models.Movie, afc *ApplyFileContext, filePath string, update func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	fencer, fenced := inputs.MovieRepo.(database.ApplyPublicationFencer)
	if !fenced || movie == nil || strings.TrimSpace(movie.ContentID) == "" {
		return inputs.Updater.AtomicUpdateFileResultWithProvenance(filePath, update)
	}
	generation := movie.RenderGeneration
	if afc != nil {
		generation = afc.PublicationGeneration
	}
	err := inputs.Updater.AtomicUpdateFileResultWithProvenanceAfter(filePath, func(prepare func() error) error {
		err := fencer.WithApplyPublicationFence(ctx, movie.ContentID, generation, func(*models.Movie) error {
			return prepare()
		})
		if errors.Is(err, database.ErrNotFound) && (afc == nil || !afc.PersistedMovie) {
			return prepare()
		}
		return err
	}, update)
	if errors.Is(err, database.ErrApplyPublicationStale) {
		logging.Warnf("[Apply] skipping failure write-back for %s — persisted generation changed during apply", filePath)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errApplyPublicationFence, err)
	}
	return nil
}

type resultMutation = func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)

type fileWriteback struct {
	path       string
	movie      *models.Movie
	inputs     *applyPhaseInputs
	ids        []string
	fallback   *resultstore.MovieResult
	provenance *resultstore.ProvenanceData
}

func (w *fileWriteback) includeID(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	for _, existing := range w.ids {
		if strings.EqualFold(existing, id) {
			return
		}
	}
	w.ids = append(w.ids, id)
}

var errWritebackRekeyed = errors.New("result identity changed during Apply")

func (w fileWriteback) publish(update resultMutation, commit func(resultMutation) error) error {
	var family *movieFamily
	if w.inputs != nil {
		family = w.inputs.family()
	}
	return family.WithWriteback(w.path, w.movie, w.ids, func() error {
		store := w.inputs.Updater
		if writebackPreSkipped(store, w.movie, w.path, "Writeback") {
			return errWritebackRekeyed
		}
		guarded := func(current *resultstore.MovieResult, prov *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			if applyWritebackIdentityMismatch(w.movie, current) {
				return nil, nil, errWritebackRekeyed
			}
			return update(current, prov)
		}
		var err error
		if commit == nil {
			err = store.AtomicUpdateFileResultWithProvenance(w.path, guarded)
		} else {
			err = commit(guarded)
		}
		if err != nil && w.fallback != nil && !errors.Is(err, errApplyPublicationFence) && !errors.Is(err, errWritebackRekeyed) {
			upsertWriteBackResultWithProvenance(store, w.path, w.fallback, w.provenance)
			return nil
		}
		return err
	})
}

func mergeWriteBackProvenance(frozen, live *resultstore.ProvenanceData) *resultstore.ProvenanceData {
	switch {
	case frozen == nil && live == nil:
		return nil
	case live == nil:
		out := frozen.Clone()
		out.OfflineEvidence = nil
		return out
	case frozen == nil:
		return live.Clone()
	}
	out := frozen.Clone()
	out.OfflineEvidence = live.OfflineEvidence.Clone()
	out.FieldSources = mergeSourceMap(frozen.FieldSources, live.FieldSources)
	out.ActressSources = mergeSourceMap(frozen.ActressSources, live.ActressSources)
	if live.ScraperResults != nil && !reflect.DeepEqual(frozen.ScraperResults, live.ScraperResults) {
		out.ScraperResults = live.Clone().ScraperResults
	}
	return out
}

func upsertWriteBackResultWithProvenance(updater resultstore.Store, filePath string, result *resultstore.MovieResult, prov *resultstore.ProvenanceData) {
	prov = mergeWriteBackProvenance(prov, nil)
	updater.UpsertFileResultWithProvenance(filePath, result, prov)
}

func mergeSourceMap(frozen, live map[string]string) map[string]string {
	if len(frozen) == 0 && len(live) == 0 {
		return nil
	}
	merged := make(map[string]string, len(frozen)+len(live))
	for k, v := range frozen {
		merged[k] = v
	}
	for k, v := range live {
		merged[k] = v
	}
	return merged
}

func applyWritebackIdentityMismatch(phaseMovie *models.Movie, current *resultstore.MovieResult) bool {
	if phaseMovie == nil || current == nil {
		return false
	}
	liveID := ""
	if current.Movie != nil {
		liveID = strings.TrimSpace(current.Movie.ID)
	}
	if liveID == "" {
		liveID = strings.TrimSpace(current.FileMatchInfo.MovieID)
	}
	phaseID := strings.TrimSpace(phaseMovie.ID)
	return liveID != "" && phaseID != "" && !strings.EqualFold(liveID, phaseID)
}

func writebackPreSkipped(updater resultstore.Store, movie *models.Movie, filePath, label string) bool {
	cur, err := updater.GetMovieResult(filePath)
	if err != nil || cur == nil {
		return false
	}
	if applyWritebackIdentityMismatch(movie, cur) {
		logging.Warnf("[%s] skipping write-back for %s — result rekeyed to %s mid-phase (pre-checked)", label, filePath, cur.FileMatchInfo.MovieID)
		return true
	}
	return false
}

func applyMatchFollowedByLiveIdentity(fm models.FileMatchInfo, current *resultstore.MovieResult) models.FileMatchInfo {
	if current != nil && current.FileMatchInfo.MovieID != "" && current.FileMatchInfo.MovieID != fm.MovieID {
		fm.MovieID = current.FileMatchInfo.MovieID
	}
	return fm
}
