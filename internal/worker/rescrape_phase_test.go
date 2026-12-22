package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// stubRescrapeWorkflow implements workflow.WorkflowInterface for RescrapePhase tests.
type stubRescrapeWorkflow struct {
	scrapeResult *scrape.ScrapeResult
	scrapeErr    error
	mu           sync.Mutex
	scrapeCalled int
}

func (s *stubRescrapeWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	s.mu.Lock()
	s.scrapeCalled++
	s.mu.Unlock()
	return s.scrapeResult, nil, s.scrapeErr
}

func (s *stubRescrapeWorkflow) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}

func (s *stubRescrapeWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (s *stubRescrapeWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (s *stubRescrapeWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

type stubResultMap struct {
	resultstore.Store
	results   map[string]*resultstore.MovieResult
	matchInfo map[string]models.FileMatchInfo
	gone      bool
	commitErr error
	mu        sync.Mutex
	committed []string
}

var _ resultstore.Store = (*stubResultMap)(nil)

func newStubResultMap() *stubResultMap {
	return &stubResultMap{
		Store:     resultstore.New(0, nil),
		results:   make(map[string]*resultstore.MovieResult),
		matchInfo: make(map[string]models.FileMatchInfo),
	}
}

func (s *stubResultMap) IsGone() bool { return s.gone }

func (s *stubResultMap) GetFileMatchInfo(filePath string) (models.FileMatchInfo, bool) {
	info, ok := s.matchInfo[filePath]
	return info, ok
}

func (s *stubResultMap) GetCurrentMovieID(filePath string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[filePath]; r != nil {
		if r.Movie != nil && r.Movie.ID != "" {
			return r.Movie.ID
		}
		return r.FileMatchInfo.MovieID
	}
	return ""
}

func (s *stubResultMap) GetRevision(filePath string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[filePath]; r != nil {
		return r.Revision
	}
	return 0
}

func (s *stubResultMap) CommitResult(filePath string, result *resultstore.MovieResult, expectedRevision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commitErr != nil {
		return s.commitErr
	}
	current := s.results[filePath]
	currentRev := uint64(0)
	if current != nil {
		currentRev = current.Revision
	}
	if currentRev != expectedRevision {
		return fmt.Errorf("conflict: expected revision %d, got %d", expectedRevision, currentRev)
	}
	if info, ok := s.matchInfo[filePath]; ok {
		result.FileMatchInfo = info
	}
	result.Revision = expectedRevision + 1
	s.results[filePath] = result
	s.committed = append(s.committed, filePath)
	return nil
}

func (s *stubResultMap) CommitResultAndProvenance(filePath string, result *resultstore.MovieResult, expectedRevision uint64, _ *resultstore.ProvenanceData) error {
	return s.CommitResult(filePath, result, expectedRevision)
}

func (s *stubResultMap) OtherResultUsesMovieID(excludePath string, movieID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for fp, r := range s.results {
		if fp == excludePath {
			continue
		}
		if r != nil && r.FileMatchInfo.MovieID == movieID {
			return true
		}
	}
	return false
}

func (s *stubResultMap) getCommitted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.committed...)
}

func (s *stubResultMap) GetMovieResult(filePath string) (*resultstore.MovieResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.results[filePath]
	if !ok || r == nil {
		return nil, fmt.Errorf("not found: %s", filePath)
	}
	return r, nil
}

func (s *stubResultMap) CloneFileMatchInfo() map[string]models.FileMatchInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := make(map[string]models.FileMatchInfo, len(s.matchInfo))
	for k, v := range s.matchInfo {
		clone[k] = v
	}
	return clone
}

func (s *stubResultMap) SnapshotData() resultstore.ResultSnapshot {
	return resultstore.ResultSnapshot{}
}

func (s *stubResultMap) IsAllExcluded() bool { return false }

func makeRescrapeInputs(wf workflow.WorkflowInterface) rescrapePhaseInputs {
	return rescrapePhaseInputs{
		JobID:       "test-rescrape-001",
		Concurrency: concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 0},
		WF:          wf,
		ResultMap:   newStubResultMap(),
		Lifecycle:   &stubLifecycle{},
		persister:   nil,
	}
}

func TestRescrapePhase_Rescrape_FailedStatusPropagatesVerboseError(t *testing.T) {
	// The scrape package populates ScrapeResult.Message with a verbose,
	// per-scraper failure summary via buildNoResultsError (e.g.
	// "No results from any scraper: fc2: movie PPV-2856053 not found on FC2").
	// RescrapePhase.Rescrape must surface that verbatim on the failed
	// RescrapeResult rather than the generic "scrape failed for <id>" —
	// otherwise rescrape callers (single + bulk) lose all per-scraper context.
	// Mirrors the ScrapePhase fix from commit 42d89e65.
	verboseMsg := "No results from any scraper: fc2: movie PPV-2856053 not found on FC2"
	wf := &stubRescrapeWorkflow{
		scrapeResult: &scrape.ScrapeResult{
			Movie:   nil,
			Status:  scrape.StatusFailed,
			Message: verboseMsg,
		},
	}
	rt := resultstore.New(1, []string{"f1.mp4"})
	inputs := rescrapePhaseInputs{
		WF:        wf,
		ResultMap: rt,
		JobID:     models.NewJobID(),
	}

	phase := NewRescrapePhase()
	cmd := RescrapeCmd{MovieID: "PPV-2856053", FilePath: "f1.mp4"}
	result, err := phase.Rescrape(context.Background(), inputs, cmd)
	require.NoError(t, err, "StatusFailed is not returned as a Go error")
	require.NotNil(t, result)
	assert.Equal(t, models.RescrapeStatusFailed, result.Status)
	assert.Equal(t, verboseMsg, result.Error,
		"rescrape failure must surface the scrape package's verbose per-scraper message")
	assert.Contains(t, result.Error, "fc2")
	assert.Contains(t, result.Error, "not found on FC2")
}

func TestRescrapePhase_CompleteRescrape_JobGone(t *testing.T) {
	rm := newStubResultMap()
	rm.gone = true // Job is gone

	inputs := makeRescrapeInputs(nil)
	inputs.ResultMap = rm

	newResult := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/source/IPX-777.mp4", MovieID: "IPX-778"},
		Status:        models.JobStatusCompleted,
	}

	phase := NewRescrapePhase()
	outcome, err := phase.CompleteRescrape(inputs, "/source/IPX-777.mp4", newResult, 0, "IPX-778", "IPX-777", nil)
	require.NoError(t, err)
	require.NotNil(t, outcome)
	assert.Equal(t, models.RescrapeStatusGone, outcome.Status, "Should report job is gone")
}

func TestCompleteRescrapeOrphansUseCommittedPredecessor(t *testing.T) {
	for _, tc := range []struct {
		name, current, callerOld, next, sibling string
		want                                    []string
	}{
		{name: "duplicate caller ID", current: "OLD-1", callerOld: "OLD-1", next: "NEW-1", want: []string{"OLD-1"}},
		{name: "stale caller ID", current: "CURRENT-1", callerOld: "STALE-1", next: "NEW-1", want: []string{"CURRENT-1"}},
		{name: "missing caller ID", current: "OLD-1", next: "NEW-1", want: []string{"OLD-1"}},
		{name: "missing predecessor", callerOld: "STALE-1", next: "NEW-1"},
		{name: "unchanged ID", current: "SAME-1", callerOld: "STALE-1", next: "SAME-1"},
		{name: "sibling retains predecessor", current: "OLD-1", callerOld: "OLD-1", next: "NEW-1", sibling: "OLD-1"},
		{name: "empty replacement ID", current: "OLD-1", callerOld: "OLD-1", want: []string{"OLD-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/source/movie.mp4"
			rm := resultstore.New(2, []string{path, "/source/sibling.mp4"})
			require.NoError(t, rm.CommitResult(path, &resultstore.MovieResult{Movie: &models.Movie{ID: tc.current}, Status: models.JobStatusCompleted}, 0))
			if tc.sibling != "" {
				require.NoError(t, rm.CommitResult("/source/sibling.mp4", &resultstore.MovieResult{Movie: &models.Movie{ID: tc.sibling}, Status: models.JobStatusCompleted}, 0))
			}
			inputs := makeRescrapeInputs(nil)
			inputs.ResultMap = rm
			replacement := &resultstore.MovieResult{Movie: &models.Movie{ID: tc.next}, Status: models.JobStatusCompleted}
			got, err := NewRescrapePhase().CompleteRescrape(inputs, path, replacement, 1, tc.next, tc.callerOld, nil)
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, got.Status)
			require.Equal(t, tc.want, got.OrphanedMovieIDs)
			require.Equal(t, tc.next, rm.GetCurrentMovieID(path))
			require.Equal(t, uint64(2), rm.GetRevision(path))
		})
	}
}

func TestMergeRescrapeCorrectedIDKeepsExplicitEmptyCreditPresentation(t *testing.T) {
	identity := models.Actress{ID: 1, FirstName: "Hidden", Verified: true}
	scraped := &models.Movie{ID: "NEW-001", ContentID: "same-content", Credits: []models.MovieCredit{{ID: 1, MovieContentID: "same-content", ActressID: 1, Actress: &identity, Suppressed: true}}}
	existing := &models.Movie{ID: "OLD-001", Actresses: []models.Actress{identity}}
	merged := mergeRescrapeMovie(existing, scraped, workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, "file.mp4")
	credits, present := merged.RenderingCredits()
	require.True(t, present)
	require.Empty(t, credits, "an explicit empty projection must survive the deliberate display-ID correction")
	require.Equal(t, scraped.Credits, merged.Credits)
}

func TestWithRescrapeStatusPreservesEmptyOutcome(t *testing.T) {
	calls := 0
	outcome, err := withRescrapeStatus(rescrapeLifecycle{}, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		calls++
		require.NotNil(t, tx)
		return nil, nil, nil
	})
	require.NoError(t, err)
	require.Nil(t, outcome)
	require.Equal(t, 1, calls)
}

type cancelAfterPosterGeneration struct {
	fs                afero.Fs
	tempDir           string
	cancel            context.CancelFunc
	calls             int
	contextErrAtEntry error
}

func (g *cancelAfterPosterGeneration) GeneratePoster(ctx context.Context, jobID string, movie *models.Movie) error {
	g.calls++
	g.contextErrAtEntry = ctx.Err()
	for _, suffix := range []string{".jpg", "-full.jpg"} {
		if err := afero.WriteFile(g.fs, filepath.Join(g.tempDir, "posters", jobID, movie.ID+suffix), []byte("uncommitted"+suffix), 0o644); err != nil {
			return err
		}
	}
	// Synchronous cancellation establishes the exact boundary without sleeps:
	// generation succeeded, but publication has not yet begun.
	g.cancel()
	return nil
}

func TestRescrapeCancellationAfterGenerationPreservesResultAndProvenance(t *testing.T) {
	const file, movieID = "QUERY-001.mp4", "QUERY-001"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	posterDir := filepath.Join("temp", "posters", jobID.String())
	require.NoError(t, fs.MkdirAll(posterDir, 0o755))
	for _, suffix := range []string{".jpg", "-full.jpg"} {
		require.NoError(t, afero.WriteFile(fs, filepath.Join(posterDir, movieID+suffix), []byte("committed"+suffix), 0o644))
	}
	store := resultstore.New(1, []string{file})
	store.UpdateFileResult(file, &resultstore.MovieResult{Movie: &models.Movie{ID: movieID, Title: "Committed title"}, Status: models.JobStatusCompleted, Persisted: true})
	store.SetProvenance(file, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "committed-source"}})
	before := store.SnapshotData()
	wf := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: movieID, Title: "Uncommitted title"}, FieldSources: map[string]string{"title": "new-source"}}}
	generator := &cancelAfterPosterGeneration{fs: fs, tempDir: "temp", cancel: cancel}
	inputs := makeRescrapeInputs(wf)
	inputs.JobID, inputs.Fs, inputs.TempDir = jobID, fs, "temp"
	inputs.ResultMap, inputs.PosterGen = store, generator

	result, err := NewRescrapePhase().Rescrape(ctx, inputs, RescrapeCmd{FilePath: file, MovieID: movieID})

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.Equal(t, 1, wf.scrapeCalled)
	require.Equal(t, 1, generator.calls)
	require.NoError(t, generator.contextErrAtEntry, "cancellation must happen inside successful generation, not before it")
	require.Equal(t, before, store.SnapshotData(), "neither result revision nor provenance may publish after cancellation")
	for _, suffix := range []string{".jpg", "-full.jpg"} {
		bytes, readErr := afero.ReadFile(fs, filepath.Join(posterDir, movieID+suffix))
		require.NoError(t, readErr)
		require.Equal(t, []byte("committed"+suffix), bytes, "cancelled generation must restore the committed poster pair")
	}
	entries, readErr := afero.ReadDir(fs, posterDir)
	require.NoError(t, readErr)
	require.Len(t, entries, 2, "settled cancellation must not leave backups or in-flight witnesses")
}

// Tests below assert the EXPECTED rescrape image-refresh semantics across the
// full edge-case matrix. They drive the fix: a rescrape should bring in the
// scraper's poster/cover for the resolved content, not preserve the existing
// movie's (possibly different-content) images via prefer-nfo.
func existingMovie() *models.Movie {
	m := &models.Movie{ID: "OLD-001", Title: "Existing Title"}
	m.Poster.CoverURL = "https://old.invalid/cover.jpg"
	m.Poster.PosterURL = "https://old.invalid/poster.jpg"
	return m
}

// === Content-id change (rescrape resolved a different/corrected ID) ===

// === Same content-id (refresh rescrape) ===

// === Reset baseline (Original*) tracks the scraper, not the prior content ===
// Original* is the revert target the review UI restores on Reset. A rescrape
// establishes a fresh scraper baseline, so Original* must follow the scraped
// movie — never carrying the previous content's URL forward across a
// content-id change (the reported bug).

func TestEstablishScrapedBaseline_NilSafe(t *testing.T) {
	assert.NotPanics(t, func() { establishScrapedBaseline(nil, &models.Movie{}) })
	assert.NotPanics(t, func() { establishScrapedBaseline(&models.Movie{}, nil) })
}

// audit R17 candidate F-R17-1b: same hole through the F-R16-1 success arm —
// Success+PosterError+preExisted now routes to the keyed content-verify
// restore; with genSHA nil the "content verify" is the unconditional legacy
// verdict, rewinding bytes a winner committed AFTER this op's commit but
// BEFORE this op's (delayed) closeout.
func TestWithRescrapeStatusSuccessPosterErrorMustNotRewindWinner(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	dir := filepath.Join("/tmp", "posters", jobID.String())
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "LS-1", "")
	lc := rescrapeLifecycleShim(jobID, fs, store)

	fullCanon := filepath.Join(dir, "LS-1-full.jpg")
	cropCanon := filepath.Join(dir, "LS-1.jpg")
	require.NoError(t, afero.WriteFile(fs, fullCanon, []byte("OLD-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, cropCanon, []byte("OLD-crop"), 0o644))

	// R1 parks + failed generation (no bytes), commits successfully (its
	// metadata refresh won the CAS), closeout delayed past R2's landing.
	parkedR1 := parkCanonicalPosterPair(fs, dir, "LS-1", 0)
	require.True(t, parkedR1.hadFull)

	// R2 refresh: commits a newer row AND its bytes landed at canonical
	// (winner pathway models a resubmitted rescrape that captured r1 and
	// committed r2 before R1's deferred closeout fired).
	require.NoError(t, afero.WriteFile(fs, fullCanon, []byte("WINNER-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, cropCanon, []byte("WINNER-crop"), 0o644))

	// R1's success-arm closeout (F-R16-1): lostGeneration && preExisted ⇒
	// keyed content-verify restore — but with no fingerprints this rewinds.
	genErr := "download wedged"
	_, err := withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = parkedR1
		tx.preExistedPair = true
		return &RescrapeResult{Status: models.RescrapeStatusSuccess},
			&resultstore.MovieResult{Movie: &models.Movie{ID: "LS-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true, PosterError: &genErr}}, nil
	})
	require.NoError(t, err)

	gotFull, ferr := afero.ReadFile(fs, fullCanon)
	gotCrop, cerr := afero.ReadFile(fs, cropCanon)
	require.NoError(t, ferr)
	require.NoError(t, cerr)
	assert.Equal(t, "WINNER-full", string(gotFull), "F-R16-1 success arm must not rewind a later winner's -full leg")
	assert.Equal(t, "WINNER-crop", string(gotCrop), "F-R16-1 success arm must not rewind a later winner's crop leg")
}

// This is the legacy-cast ambiguity from nfo.TestLegacyCastGateSelectionAndStrategy,
// not an injected merge error. The worker promises a wholesale replacement on
// merge failure; these tests exercise that contract, not live scraper behavior.
func rescrapeAmbiguityFixture(t *testing.T, selection string, images bool) (*models.Movie, *models.Movie) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/legacy.nfo", []byte(`<movie><title>Existing</title><id>TEST-001</id><actor><name>Unclassified Face</name></actor></movie>`), 0644))
	parsed, err := nfo.ParseNFO(fs, "/legacy.nfo")
	require.NoError(t, err)
	actress := models.Actress{ID: 1, FirstName: "Canonical", Verified: true}
	credit := models.MovieCredit{ID: 1, MovieContentID: "test001", ActressID: actress.ID, Actress: &actress, CreditedName: "Reported"}
	if selection == "origin" {
		credit.Origin = "user"
	} else {
		credit.UserOverride = true
		credit.OverrideName = "Selected"
	}
	scraped := &models.Movie{ID: "TEST-001", ContentID: "test001", Title: "Scraped", Actresses: []models.Actress{actress}, Credits: []models.MovieCredit{credit}}
	scraped.Poster.ShouldCropPoster = true
	staleCrop := false
	scraped.Poster.OriginalShouldCropPoster = &staleCrop
	scraped.Poster.OriginalPosterURL = "stale poster"
	scraped.Poster.OriginalCroppedPosterURL = "stale crop"
	scraped.Poster.OriginalCoverURL = "stale cover"
	if images {
		scraped.Poster.PosterURL = " https://images.invalid/poster.jpg "
		scraped.Poster.CroppedPosterURL = " https://images.invalid/crop.jpg "
		scraped.Poster.CoverURL = " https://images.invalid/cover.jpg "
	}
	return parsed.Movie, scraped
}

func requireRescrapeAmbiguity(t *testing.T, existing, scraped *models.Movie) {
	t.Helper()
	// Use independent clones: the prerequisite must not prepare or mutate the
	// actual inputs subsequently exercised by the worker.
	_, err := nfo.MergeMovieMetadataWithOptions(scraped.Clone(), existing.Clone(), nfo.PreferScraper, true)
	var ambiguity *nfo.CastAmbiguityError
	require.ErrorAs(t, err, &ambiguity)
}

func expectedRescrapeFallback(scraped *models.Movie) *models.Movie {
	want := scraped.Clone()
	want.Poster.OriginalPosterURL = strings.TrimSpace(scraped.Poster.PosterURL)
	want.Poster.OriginalCroppedPosterURL = strings.TrimSpace(scraped.Poster.CroppedPosterURL)
	want.Poster.OriginalCoverURL = strings.TrimSpace(scraped.Poster.CoverURL)
	want.Poster.OriginalShouldCropPoster = nil
	if want.Poster.OriginalPosterURL != "" || want.Poster.OriginalCroppedPosterURL != "" {
		crop := scraped.Poster.ShouldCropPoster
		want.Poster.OriginalShouldCropPoster = &crop
	}
	return want
}

func TestMergeRescrapeMovieAmbiguityPreservesFallbackContract(t *testing.T) {
	for _, selection := range []string{"origin", "override"} {
		for _, images := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/images=%v", selection, images), func(t *testing.T) {
				existing, scraped := rescrapeAmbiguityFixture(t, selection, images)
				requireRescrapeAmbiguity(t, existing, scraped)
				beforeExisting := existing.Clone()
				want := expectedRescrapeFallback(scraped)
				got := mergeRescrapeMovie(existing, scraped, workflow.MergeOptions{ScalarStrategy: nfo.PreferScraper, ArrayStrategy: true}, "file.mp4")
				require.Same(t, scraped, got, "failure returns the scraped payload, not a partial merge")
				require.Equal(t, want, got, "only the scraped image baseline may change")
				require.Equal(t, beforeExisting, existing, "failed merge must not mutate preserved metadata")
			})
		}
	}
}

func newFixedMovieRescrapeWF(movie *models.Movie, duringFn func()) *funcWorkflow {
	return &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		if duringFn != nil {
			duringFn()
		}
		return &scrape.ScrapeResult{Movie: movie.Clone(), Status: scrape.StatusCompleted}, &workflow.OrchestrationMeta{}, nil
	}}
}

const (
	familyCD1 = "/videos/ABC-001-cd1.mp4"
	familyCD2 = "/videos/ABC-001-cd2.mp4"
	familyXYZ = "/videos/XYZ-002.mp4"
)

// newMultipartFamilyJob builds a completed job holding a two-part movie and an
// unrelated movie, with the real rescrape phase and a workflow that resolves
// every scrape to scraped.
func newMultipartFamilyJob(t *testing.T, scraped *models.Movie) *BatchJob {
	t.Helper()
	fmi := map[string]models.FileMatchInfo{
		familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
		familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
		familyXYZ: {Path: familyXYZ, MovieID: "XYZ-002", Name: "XYZ-002.mp4", Extension: ".mp4"},
	}
	results := map[string]*resultstore.MovieResult{}
	for fp, info := range fmi {
		title := "OLD TITLE"
		if fp == familyXYZ {
			title = "UNRELATED"
		}
		results[fp] = &resultstore.MovieResult{
			ResultID:      "rid-" + info.Name,
			FileMatchInfo: info,
			Status:        models.JobStatusCompleted,
			Revision:      3,
			Movie:         &models.Movie{ID: info.MovieID, Title: title},
		}
	}
	jq := NewJobStore(nil, nil, nil, os.TempDir(), nil, nil)
	job := jq.CreateJobBatch([]string{familyCD1, familyCD2, familyXYZ})
	job.results.LoadResultsRaw(results, fmi)
	job.results.RebuildIndexes()
	job.SetWorkflow(newFixedMovieRescrapeWF(scraped, nil))
	return job
}

func requirePart(t *testing.T, job *BatchJob, fp string) *resultstore.MovieResult {
	t.Helper()
	r, err := job.results.GetMovieResult(fp)
	require.NoError(t, err)
	require.NotNil(t, r.Movie, fp)
	return r
}

// TestRescrape_MultipartFamily_UpdatesEveryPart: apply organizes each part from
// its own result, so a rescrape that lands on one part only sends the other
// parts to the organizer with the old metadata.
func TestRescrape_MultipartFamily_UpdatesEveryPart(t *testing.T) {
	cases := []struct {
		name string
		cmd  RescrapeCmd
	}{
		{"bulk rescrape by movie ID", RescrapeCmd{MovieID: "ABC-001", SelectedScrapers: []string{"x"}}},
		{"single rescrape of the second part", RescrapeCmd{MovieID: "ABC-001", FilePath: familyCD2, SelectedScrapers: []string{"x"}}},
		{"manual search to a new ID", RescrapeCmd{MovieID: "ABC-001", FilePath: familyCD1, ManualSearchInput: "ABC-001R", SelectedScrapers: []string{"x"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scraped := &models.Movie{ID: "ABC-001", Title: "NEW TITLE"}
			if tc.cmd.ManualSearchInput != "" {
				scraped.ID = tc.cmd.ManualSearchInput
			}
			job := newMultipartFamilyJob(t, scraped)

			out, err := job.Controller().Rescrape(context.Background(), tc.cmd)
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, out.Status, out.Error)

			for _, fp := range []string{familyCD1, familyCD2} {
				part := requirePart(t, job, fp)
				assert.Equal(t, "NEW TITLE", part.Movie.Title, fp)
				assert.Equal(t, scraped.ID, part.Movie.ID, fp)
				assert.Equal(t, uint64(4), part.Revision, fp)
				assert.Equal(t, out.Revisions[part.ResultID], part.Revision, "response revisions must cover %s", fp)
			}
			cd1, cd2 := requirePart(t, job, familyCD1), requirePart(t, job, familyCD2)
			assert.Equal(t, 1, cd1.FileMatchInfo.PartNumber)
			assert.Equal(t, 2, cd2.FileMatchInfo.PartNumber)
			assert.Equal(t, familyCD2, cd2.FileMatchInfo.Path)
			assert.Equal(t, "rid-ABC-001-cd2.mp4", cd2.ResultID)
			assert.Equal(t, "ABC-001-cd1.mp4", cd1.Movie.OriginalFileName)
			assert.Equal(t, "ABC-001-cd2.mp4", cd2.Movie.OriginalFileName)

			other := requirePart(t, job, familyXYZ)
			assert.Equal(t, "UNRELATED", other.Movie.Title)
			assert.Equal(t, uint64(3), other.Revision)
		})
	}
}

func TestFamilySiblingRevisions_EdgeCases(t *testing.T) {
	assert.Nil(t, familySiblingRevisions(nil, familyCD1, "ABC-001"))

	const familyCD3 = "/videos/ABC-001-cd3.mp4"
	store := resultstore.New(3, []string{familyCD1, familyCD2, familyCD3})
	fmi := map[string]models.FileMatchInfo{
		familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
		familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
		familyCD3: {Path: familyCD3, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 3, PartSuffix: "-cd3", Name: "ABC-001-cd3.mp4", Extension: ".mp4"},
	}
	results := map[string]*resultstore.MovieResult{
		familyCD1: {ResultID: "rid-1", FileMatchInfo: fmi[familyCD1], Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: "ABC-001", Title: "T1"}},
		familyCD2: {ResultID: "rid-2", FileMatchInfo: fmi[familyCD2], Status: models.JobStatusCompleted, Revision: 5, Movie: &models.Movie{ID: "ABC-001", Title: "T2"}},
		familyCD3: {ResultID: "rid-3", FileMatchInfo: fmi[familyCD3], Status: models.JobStatusFailed, Revision: 2, Movie: nil},
	}
	store.LoadResultsRaw(results, fmi)
	store.RebuildIndexes()

	got := familySiblingRevisions(store, familyCD1, "ABC-001")
	assert.Equal(t, map[string]uint64{familyCD2: 5}, got)
}

func TestReplaceRescrapeResultPropagatesTranslationWarningCode(t *testing.T) {
	outcome := &RescrapeResult{Status: models.RescrapeStatusSuccess}
	warning := "Translation (test): provider unavailable or unusable response"
	mr := &resultstore.MovieResult{
		Movie: &models.Movie{ID: "MV-1"},
		OrchestrationState: models.OrchestrationState{
			TranslationWarning:     &warning,
			TranslationWarningCode: "degraded",
		},
	}

	replaceRescrapeResult(outcome, "/f/mv1.mp4", mr, nil)

	require.Equal(t, warning, outcome.TranslationWarning)
	require.Equal(t, "degraded", outcome.TranslationWarningCode)
	require.Equal(t, "/f/mv1.mp4", outcome.FilePath)
	require.Equal(t, mr.Movie, outcome.Movie)
}

// POSTER-WRITE-HARDENING P2 (D6): rescrape downloads the poster on a STAGED
// identity outside the family lock; the lock window carries only the fs-only
// promote + state commit.

type rescLockOrderTracker struct {
	mu          sync.Mutex
	lockHeld    bool
	events      []string
	lockAtStage bool
	lockAtPromo bool
}

func (t *rescLockOrderTracker) acquire(ids ...string) func() {
	t.mu.Lock()
	t.lockHeld = true
	t.events = append(t.events, "lock")
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		t.lockHeld = false
		t.events = append(t.events, "unlock")
		t.mu.Unlock()
	}
}

func (t *rescLockOrderTracker) note(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, name)
	if name == "stage" {
		t.lockAtStage = t.lockHeld
	}
	if name == "promote" {
		t.lockAtPromo = t.lockHeld
	}
}

type stagingTrackerGen struct {
	tracks    *rescLockOrderTracker
	stageInfo *poster.StagedPoster
	stageErr  error
	stageNil  bool
	commitErr error
	discarded *int
}

func (g *stagingTrackerGen) GeneratePoster(_ context.Context, _ string, _ *models.Movie) error {
	return errors.New("legacy in-lock path must not run for a staging generator")
}

func (g *stagingTrackerGen) StagePoster(_ context.Context, _ string, movie *models.Movie) (*poster.StagedPoster, error) {
	if g.tracks != nil {
		g.tracks.note("stage")
	}
	if g.stageErr != nil {
		return nil, g.stageErr
	}
	if g.stageNil {
		return nil, nil
	}
	if g.stageInfo != nil {
		return g.stageInfo, nil
	}
	return poster.NewStagedPosterHandleForTest("", movie.ID+".stage-x", movie.ID, ""), nil
}

func (g *stagingTrackerGen) CommitStagedPoster(_ *models.Movie, _ *poster.StagedPoster) error {
	if g.tracks != nil {
		g.tracks.note("promote")
	}
	return g.commitErr
}

func (g *stagingTrackerGen) DiscardStaged(_ *poster.StagedPoster) {
	if g.discarded != nil {
		*g.discarded++
	}
}

// Staging download failure mid-op: the rescrape still commits, with the
// poster error recorded on the result — identical surface to the legacy
// in-lock generation error.
func TestRescrape_StageFailureSurfacesAsPosterError(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	require.NoError(t, fs.MkdirAll(filepath.Join("/tmp", "posters", jobID.String()), 0o755))
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-stg", "STG-1", "")
	boom := errors.New("simulated stage wedge")
	gen := &stagingTrackerGen{stageErr: boom}
	wf := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "STG-1"}, Status: scrape.StatusCompleted}}
	inputs := rescrapePhaseInputs{
		WF: wf, ResultMap: store, JobID: jobID,
		PosterGen: gen,
		Fs:        fs, TempDir: "/tmp",
	}
	phase := NewRescrapePhase()
	res, err := phase.Rescrape(context.Background(), inputs, RescrapeCmd{MovieID: "STG-1", FilePath: "f1.mp4"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, models.RescrapeStatusSuccess, res.Status, "poster stage failure is non-fatal")
	committed, cerr := store.GetMovieResult("f1.mp4")
	require.NoError(t, cerr)
	require.NotNil(t, committed.PosterError, "staging error recorded on the committed result")
	assert.Contains(t, *committed.PosterError, boom.Error())
	assert.True(t, committed.PosterGenerated)
}

// Staging nothing (nil handle, nil error): the op commits without any poster
// state mutation — the staged-nil arm.
func TestRescrape_StagedNilNoPosterState(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	require.NoError(t, fs.MkdirAll(filepath.Join("/tmp", "posters", jobID.String()), 0o755))
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-stg2", "STG-2", "")
	gen := &stagingTrackerGen{stageNil: true} // stage resolves to nothing
	wf := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "STG-2"}, Status: scrape.StatusCompleted}}
	inputs := rescrapePhaseInputs{
		WF: wf, ResultMap: store, JobID: jobID,
		PosterGen: gen,
		Fs:        fs, TempDir: "/tmp",
	}
	phase := NewRescrapePhase()
	res, err := phase.Rescrape(context.Background(), inputs, RescrapeCmd{MovieID: "STG-2", FilePath: "f1.mp4"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
	committed, cerr := store.GetMovieResult("f1.mp4")
	require.NoError(t, cerr)
	assert.False(t, committed.PosterGenerated, "no poster attempt recorded for a nil stage")
	assert.Nil(t, committed.PosterError)
}

// A promote/crop witness fencing this family declines the rescrape BEFORE
// the promote and DISCARDS the staged bytes (no unique-name litter).
func TestRescrape_StagedBytesDiscardedWhenWitnessFences(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	dir := filepath.Join("/tmp", "posters", jobID.String())
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "DSC-1.jpg"), []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-DSC-1.json"), []byte("{}"), 0o644))
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-dsc", "DSC-1", "")
	discarded := 0
	gen := &stagingTrackerGen{discarded: &discarded}
	wf := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "DSC-1"}, Status: scrape.StatusCompleted}}
	inputs := rescrapePhaseInputs{
		WF: wf, ResultMap: store, JobID: jobID,
		PosterGen: gen,
		Fs:        fs, TempDir: "/tmp",
	}
	phase := NewRescrapePhase()
	_, err := phase.Rescrape(context.Background(), inputs, RescrapeCmd{MovieID: "DSC-1", FilePath: "f1.mp4"})
	require.Error(t, err, "outstanding witness fences the rescrape")
	var cfe *EditAdmissionConflictError
	assert.ErrorAs(t, err, &cfe)
	assert.Equal(t, 1, discarded, "staged bytes discarded on decline")
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "DSC-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "old", string(got), "canonical bytes untouched by the fenced op")
}

// Legacy (non-staging) generator failing in-lock: same error surface as the
// staged path — PosterError recorded, op commits Success.
func TestRescrape_LegacyGeneratorErrorRecorded(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	require.NoError(t, fs.MkdirAll(filepath.Join("/tmp", "posters", jobID.String()), 0o755))
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-leg", "LEG-1", "")
	boom := errors.New("legacy poster wedge")
	inputs := rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "LEG-1"}, Status: scrape.StatusCompleted}},
		ResultMap: store, JobID: jobID,
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error { return boom }},
		Fs:        fs, TempDir: "/tmp",
	}
	phase := NewRescrapePhase()
	res, err := phase.Rescrape(context.Background(), inputs, RescrapeCmd{MovieID: "LEG-1", FilePath: "f1.mp4"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
	committed, cerr := store.GetMovieResult("f1.mp4")
	require.NoError(t, cerr)
	require.NotNil(t, committed.PosterError)
	assert.Contains(t, *committed.PosterError, boom.Error())
}

// The in-lock staged promote failing records PosterError (still Success) —
// the last staged switch arm.
func TestRescrape_StagedCommitFailureRecorded(t *testing.T) {
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	require.NoError(t, fs.MkdirAll(filepath.Join("/tmp", "posters", jobID.String()), 0o755))
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-cf", "CF-9", "")
	boom := errors.New("promote wedge")
	discarded := 0
	gen := &stagingTrackerGen{commitErr: boom, discarded: &discarded}
	inputs := rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "CF-9"}, Status: scrape.StatusCompleted}},
		ResultMap: store, JobID: jobID,
		PosterGen: gen,
		Fs:        fs, TempDir: "/tmp",
	}
	phase := NewRescrapePhase()
	res, err := phase.Rescrape(context.Background(), inputs, RescrapeCmd{MovieID: "CF-9", FilePath: "f1.mp4"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
	committed, cerr := store.GetMovieResult("f1.mp4")
	require.NoError(t, cerr)
	require.NotNil(t, committed.PosterError)
	assert.Contains(t, *committed.PosterError, boom.Error())
	assert.True(t, committed.PosterGenerated)
	assert.Equal(t, 1, discarded, "failed promote discards the staged residue")
}

func TestRescrapeStatus_String(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status models.RescrapeStatus
		want   string
	}{
		{name: "zero value", status: models.RescrapeStatus(""), want: ""},
		{name: "success", status: models.RescrapeStatusSuccess, want: "success"},
		{name: "failed", status: models.RescrapeStatusFailed, want: "failed"},
		{name: "gone", status: models.RescrapeStatusGone, want: "gone"},
		{name: "conflict", status: models.RescrapeStatusConflict, want: "conflict"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, tt.status.String())
		})
	}
}

func TestRescrapeStatus_JSONRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status models.RescrapeStatus
	}{
		{name: "success", status: models.RescrapeStatusSuccess},
		{name: "failed", status: models.RescrapeStatusFailed},
		{name: "gone", status: models.RescrapeStatusGone},
		{name: "conflict", status: models.RescrapeStatusConflict},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data, err := json.Marshal(tt.status)
			require.NoError(t, err)
			require.JSONEq(t, `"`+tt.status.String()+`"`, string(data))

			var got models.RescrapeStatus
			require.NoError(t, json.Unmarshal(data, &got))
			require.Equal(t, tt.status, got)
		})
	}
}

func TestRescrapeStatus_UnmarshalJSON_ZeroValue(t *testing.T) {
	t.Parallel()

	var got models.RescrapeStatus
	require.NoError(t, json.Unmarshal([]byte(`"success"`), &got))
	require.Equal(t, models.RescrapeStatusSuccess, got)
}

func TestRescrapeStatus_UnmarshalJSON_ArbitraryString(t *testing.T) {
	t.Parallel()

	var got models.RescrapeStatus
	require.NoError(t, json.Unmarshal([]byte(`"unknown"`), &got))
	assert.Equal(t, models.RescrapeStatus("unknown"), got)
}

func TestRescrapeStatus_UnmarshalJSON_NonString(t *testing.T) {
	t.Parallel()

	var got models.RescrapeStatus
	err := json.Unmarshal([]byte(`42`), &got)
	require.Error(t, err)
}

func TestRescrapeStatus_Scan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input any
		want  models.RescrapeStatus
	}{
		{name: "nil", input: nil, want: models.RescrapeStatus("")},
		{name: "string success", input: "success", want: models.RescrapeStatusSuccess},
		{name: "string failed", input: "failed", want: models.RescrapeStatusFailed},
		{name: "string gone", input: "gone", want: models.RescrapeStatusGone},
		{name: "string conflict", input: "conflict", want: models.RescrapeStatusConflict},
		{name: "bytes", input: []byte("success"), want: models.RescrapeStatusSuccess},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got models.RescrapeStatus
			require.NoError(t, got.Scan(tt.input))
			require.Equal(t, tt.want, got)
		})
	}
}

func TestRescrapeStatus_Scan_InvalidType(t *testing.T) {
	t.Parallel()

	var got models.RescrapeStatus
	err := got.Scan(42)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "RescrapeStatus")
}

func TestRescrapeStatus_Value(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status models.RescrapeStatus
		want   string
	}{
		{name: "success", status: models.RescrapeStatusSuccess, want: "success"},
		{name: "failed", status: models.RescrapeStatusFailed, want: "failed"},
		{name: "gone", status: models.RescrapeStatusGone, want: "gone"},
		{name: "conflict", status: models.RescrapeStatusConflict, want: "conflict"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.status.Value()
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
