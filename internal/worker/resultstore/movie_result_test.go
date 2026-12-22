package resultstore

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

func TestMovieResultClone_NilReceiver(t *testing.T) {
	t.Parallel()
	var mr *MovieResult
	if got := mr.Clone(); got != nil {
		t.Errorf("(*MovieResult)(nil).Clone() = %v, want nil", got)
	}
}

func TestMovieResultClone_DelegatesToMovieClone(t *testing.T) {
	t.Parallel()
	orig := &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "ABCD-123"},
		Movie: &models.Movie{
			ContentID: "ABCD-123",
			Actresses: []models.Actress{
				{FirstName: "Yui", LastName: "Hatano"},
			},
		},
		Revision: 1,
		Status:   models.JobStatusCompleted,
	}
	clone := orig.Clone()
	if clone == nil {
		t.Fatal("Clone() returned nil for non-nil receiver")
	}

	// Mutate clone.Movie.Actresses — original must be unchanged
	clone.Movie.Actresses = append(clone.Movie.Actresses, models.Actress{FirstName: "Aoi"})

	if len(orig.Movie.Actresses) != 1 {
		t.Errorf("original Movie.Actresses length: got %d, want 1 (clone mutation affected original)", len(orig.Movie.Actresses))
	}
}

func TestMovieResultClone_PointerFields_Independent(t *testing.T) {
	t.Parallel()
	now := time.Now()
	posterErr := "download failed"
	transWarn := "translation incomplete"

	orig := &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4"},
		EndedAt:       &now,
		OrchestrationState: models.OrchestrationState{
			PosterError:        &posterErr,
			TranslationWarning: &transWarn,
		},
	}
	clone := orig.Clone()

	// Modify clone's pointers
	later := now.Add(time.Hour)
	clone.EndedAt = &later
	*clone.PosterError = "new error"
	*clone.TranslationWarning = "new warning"

	if !orig.EndedAt.Equal(now) {
		t.Errorf("original EndedAt changed: got %v, want %v", *orig.EndedAt, now)
	}
	if *orig.PosterError != "download failed" {
		t.Errorf("original PosterError changed: got %q, want %q", *orig.PosterError, "download failed")
	}
	if *orig.TranslationWarning != "translation incomplete" {
		t.Errorf("original TranslationWarning changed: got %q, want %q", *orig.TranslationWarning, "translation incomplete")
	}
}

// The job envelope persists MovieResult via encoding/json; manual poster crop
// geometry on Movie must survive the marshal/unmarshal round-trip so the
// review-page crop is still available at organize time after a reload.
func TestMovieResultEnvelopeRoundTrip_PreservesPosterCropGeometry(t *testing.T) {
	t.Parallel()

	orig := &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "ABCD-123"},
		Movie: &models.Movie{
			ContentID: "ABCD-123",
			Poster: models.PosterState{
				PosterURL:            "https://example.com/poster.jpg",
				CoverURL:             "https://example.com/cover.jpg",
				CroppedPosterURL:     "/tmp/crop-abcd123.jpg",
				ShouldCropPoster:     true,
				PosterCropBounds:     &models.CropBounds{X: 0, Y: 0.05, Width: 0.42, Height: 0.9},
				PosterCropSourceFull: true,
			},
		},
		Revision: 3,
		Status:   models.JobStatusCompleted,
	}

	data, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	var reloaded MovieResult
	if err := json.Unmarshal(data, &reloaded); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}

	got := reloaded.Movie.Poster
	if got.PosterCropBounds == nil {
		t.Fatal("poster crop bounds lost in job-envelope round-trip")
	}
	if *got.PosterCropBounds != *orig.Movie.Poster.PosterCropBounds {
		t.Errorf("poster crop bounds: got %+v, want %+v", *got.PosterCropBounds, *orig.Movie.Poster.PosterCropBounds)
	}
	if !got.PosterCropSourceFull {
		t.Error("poster_crop_source_full lost in job-envelope round-trip")
	}
	if got.CroppedPosterURL != orig.Movie.Poster.CroppedPosterURL {
		t.Errorf("cropped poster url: got %q, want %q", got.CroppedPosterURL, orig.Movie.Poster.CroppedPosterURL)
	}
}

func TestProvenanceData_Clone_NilReceiver(t *testing.T) {
	t.Parallel()
	var p *ProvenanceData
	clone := p.Clone()
	if clone != nil {
		t.Errorf("Clone() on nil receiver should return nil, got %v", clone)
	}
}

func TestProvenanceData_Clone_Independent(t *testing.T) {
	t.Parallel()
	orig := &ProvenanceData{
		FieldSources:   map[string]string{"title": "r18dev", "maker": "dmm"},
		ActressSources: map[string]string{"actress_0": "r18dev"},
	}

	clone := orig.Clone()

	// Modify clone's maps
	clone.FieldSources["title"] = "javlibrary"
	clone.FieldSources["newkey"] = "newvalue"
	clone.ActressSources["actress_1"] = "dmm"

	if orig.FieldSources["title"] != "r18dev" {
		t.Errorf("original FieldSources[\"title\"] changed: got %q, want %q", orig.FieldSources["title"], "r18dev")
	}
	if _, ok := orig.FieldSources["newkey"]; ok {
		t.Error("original FieldSources should not contain 'newkey'")
	}
	if orig.ActressSources["actress_0"] != "r18dev" {
		t.Errorf("original ActressSources[\"actress_0\"] changed: got %q, want %q", orig.ActressSources["actress_0"], "r18dev")
	}
	if _, ok := orig.ActressSources["actress_1"]; ok {
		t.Error("original ActressSources should not contain 'actress_1'")
	}
}

func TestMovieResultClone_PrimitiveFields_Equal(t *testing.T) {
	t.Parallel()
	orig := &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "ABCD-123", IsMultiPart: true, PartNumber: 2, PartSuffix: "CD2"},
		Revision:      5,
		Status:        models.JobStatusCompleted,
		Error:         "some error",
		StartedAt:     time.Now(),
	}
	clone := orig.Clone()

	if clone.FileMatchInfo.Path != orig.FileMatchInfo.Path {
		t.Errorf("FilePath: got %q, want %q", clone.FileMatchInfo.Path, orig.FileMatchInfo.Path)
	}
	if clone.FileMatchInfo.MovieID != orig.FileMatchInfo.MovieID {
		t.Errorf("MovieID: got %q, want %q", clone.FileMatchInfo.MovieID, orig.FileMatchInfo.MovieID)
	}
	if clone.Revision != orig.Revision {
		t.Errorf("Revision: got %d, want %d", clone.Revision, orig.Revision)
	}
	if clone.Status != orig.Status {
		t.Errorf("Status: got %v, want %v", clone.Status, orig.Status)
	}
	if clone.Error != orig.Error {
		t.Errorf("Error: got %q, want %q", clone.Error, orig.Error)
	}
	if clone.FileMatchInfo.IsMultiPart != orig.FileMatchInfo.IsMultiPart {
		t.Errorf("IsMultiPart: got %v, want %v", clone.FileMatchInfo.IsMultiPart, orig.FileMatchInfo.IsMultiPart)
	}
	if clone.FileMatchInfo.PartNumber != orig.FileMatchInfo.PartNumber {
		t.Errorf("PartNumber: got %d, want %d", clone.FileMatchInfo.PartNumber, orig.FileMatchInfo.PartNumber)
	}
	if clone.FileMatchInfo.PartSuffix != orig.FileMatchInfo.PartSuffix {
		t.Errorf("PartSuffix: got %q, want %q", clone.FileMatchInfo.PartSuffix, orig.FileMatchInfo.PartSuffix)
	}
}

func TestMovieResultClone_ErrorScrapers_DeepCopy(t *testing.T) {
	t.Parallel()
	orig := &MovieResult{ErrorScrapers: []string{"dmm", "javdb"}}
	clone := orig.Clone()
	if len(clone.ErrorScrapers) != 2 || clone.ErrorScrapers[0] != "dmm" || clone.ErrorScrapers[1] != "javdb" {
		t.Fatalf("unexpected cloned ErrorScrapers: %v", clone.ErrorScrapers)
	}
	clone.ErrorScrapers[0] = "r18dev"
	if orig.ErrorScrapers[0] != "dmm" {
		t.Fatalf("mutating clone affected original ErrorScrapers: %v", orig.ErrorScrapers)
	}
}

func TestMovieResultCloneVideoCollisionIsolation(t *testing.T) {
	t.Parallel()
	expected := videocollision.ConflictError{
		Code: "video_collision_review_stale",
		Collision: videocollision.Collision{
			SelectedSource:  "/incoming/selected.mp4",
			Source:          "/incoming/video.mp4",
			Destination:     "/library/video.mp4",
			SourceSize:      123,
			DestinationSize: 456,
			Kind:            "destination_changed",
			ReviewToken:     "signed-review-token",
		},
	}
	conflict := expected
	original := &MovieResult{VideoCollision: &conflict, VideoOutcome: "conflict"}
	clone := original.Clone()
	require.NotNil(t, clone)
	require.Equal(t, original, clone)
	require.NotSame(t, original.VideoCollision, clone.VideoCollision)

	clone.VideoCollision.Code = "changed-code"
	clone.VideoCollision.Collision = videocollision.Collision{
		SelectedSource:  "/changed/selected.mp4",
		Source:          "/changed/source.mp4",
		Destination:     "/changed/destination.mp4",
		SourceSize:      789,
		DestinationSize: 987,
		Kind:            "changed-kind",
		ReviewToken:     "changed-token",
	}
	require.Equal(t, expected, *original.VideoCollision)
	require.NotEqual(t, *original.VideoCollision, *clone.VideoCollision)
}

// Terminal-status counter migration: Completed→Failed transitions the
// counters one-for-one under the single revision bump.
func TestAtomicUpdateFileResultWithProvenance_TerminalStatusCounters(t *testing.T) {
	s := New(1, []string{"/f/t.mp4"})
	s.UpdateFileResult("/f/t.mp4", &MovieResult{ResultID: "res-t", Status: models.JobStatusCompleted})
	_, before := s.SnapshotForStatus()
	require.Equal(t, 1, before.Completed)

	err := s.AtomicUpdateFileResultWithProvenance("/f/t.mp4", func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		cur.Status = models.JobStatusFailed
		return cur, prov, nil
	})
	require.NoError(t, err)
	_, after := s.SnapshotForStatus()
	assert.Equal(t, 0, after.Completed)
	assert.Equal(t, 1, after.Failed, "completed counter moves to failed exactly once")

	// And back: Failed→Completed re-covers the increment arms.
	err = s.AtomicUpdateFileResultWithProvenance("/f/t.mp4", func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		cur.Status = models.JobStatusCompleted
		return cur, prov, nil
	})
	require.NoError(t, err)
	_, again := s.SnapshotForStatus()
	assert.Equal(t, 1, again.Completed)
	assert.Equal(t, 0, again.Failed)
}

// Excluded files take the full-recalc path instead of the counter fast path.
func TestAtomicUpdateFileResultWithProvenance_ExcludedFileRecalculates(t *testing.T) {
	s := New(1, []string{"/f/x.mp4"})
	s.UpdateFileResult("/f/x.mp4", &MovieResult{ResultID: "res-x", Status: models.JobStatusRunning})
	s.MarkExcluded("/f/x.mp4")
	_, before := s.SnapshotForStatus()

	err := s.AtomicUpdateFileResultWithProvenance("/f/x.mp4", func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		cur.Status = models.JobStatusCompleted
		return cur, &ProvenanceData{FieldSources: map[string]string{"title": "scraper"}}, nil
	})
	require.NoError(t, err)
	_, after := s.SnapshotForStatus()
	assert.Equal(t, before.Completed, after.Completed, "excluded rows never shift the counters")
	assert.Equal(t, "scraper", s.GetProvenance("/f/x.mp4").FieldSources["title"])
}

func TestAtomicUpdateFileResultWithProvenance_NilProvenanceMapInitialized(t *testing.T) {
	rt := &ResultTracker{
		Results:      map[string]*MovieResult{"/f/bare.mp4": {Status: models.JobStatusRunning}},
		Excluded:     map[string]bool{},
		movieIDIndex: map[string][]string{},
	}
	err := rt.AtomicUpdateFileResultWithProvenance("/f/bare.mp4", func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		require.Nil(t, prov)
		return cur, &ProvenanceData{FieldSources: map[string]string{"a": "b"}}, nil
	})
	require.NoError(t, err)
	require.NotNil(t, rt.Provenance)
	assert.Equal(t, "b", rt.Provenance["/f/bare.mp4"].FieldSources["a"])
}

func TestAtomicUpdateFileResultWithProvenance_IdentitySkipPublishesNothing(t *testing.T) {
	rt := &ResultTracker{
		Results:      map[string]*MovieResult{"/f/skip.mp4": {Status: models.JobStatusRunning, Revision: 4}},
		Excluded:     map[string]bool{},
		Provenance:   map[string]*ProvenanceData{"/f/skip.mp4": {FieldSources: map[string]string{"title": "orig"}}},
		movieIDIndex: map[string][]string{},
	}

	err := rt.AtomicUpdateFileResultWithProvenance("/f/skip.mp4", func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		return cur, prov, nil
	})
	require.NoError(t, err)
	assert.Equal(t, uint64(4), rt.Results["/f/skip.mp4"].Revision, "no phantom revision")
	assert.Equal(t, "orig", rt.Provenance["/f/skip.mp4"].FieldSources["title"])

	err = rt.AtomicUpdateFileResultWithProvenance("/f/skip.mp4", func(cur *MovieResult, prov *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		cur.Status = models.JobStatusCompleted
		return cur, prov, nil
	})
	require.NoError(t, err)
	assert.Equal(t, uint64(5), rt.Results["/f/skip.mp4"].Revision, "mutations still advance the revision")
}

func TestUpsertFileResultWithProvenance_InitializesNilMap(t *testing.T) {
	tracker := New(1, []string{"/f/upsert.mp4"}).(*ResultTracker)
	tracker.Provenance = nil
	prov := &ProvenanceData{FieldSources: map[string]string{"title": "frozen"}}
	tracker.UpsertFileResultWithProvenance("/f/upsert.mp4", &MovieResult{Status: models.JobStatusFailed}, prov)

	got := tracker.Provenance["/f/upsert.mp4"]
	require.NotNil(t, got)
	assert.Equal(t, "frozen", got.FieldSources["title"])
}

func reportFixture(digest string) *scrapeevidence.Report {
	observed := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	return &scrapeevidence.Report{Outcome: scrapeevidence.Available, SnapshotDigest: digest, AdmittedAt: observed, Observations: []scrapeevidence.Observation{{Source: "r18dev:derived_actress", SourceID: "007", Outcome: scrapeevidence.Available, JapaneseName: "Source name", Aliases: []string{"Whole alias"}, ObservedAt: &observed}}}
}

func TestEvidenceCommitOptOutClearsReportPreservingLegacyAttribution(t *testing.T) {
	for _, incoming := range []*ProvenanceData{nil, {}, {FieldSources: map[string]string{"title": "new"}}} {
		s := New(1, []string{"a"})
		s.UpdateFileResult("a", &MovieResult{ResultID: "stable"})
		s.SetProvenance("a", &ProvenanceData{FieldSources: map[string]string{"title": "old"}, OfflineEvidence: reportFixture("A")})
		before, _ := s.GetMovieResult("a")
		require.NoError(t, s.CommitResultAndProvenance("a", &MovieResult{}, before.Revision, incoming))
		got := s.GetProvenance("a")
		require.Nil(t, got.OfflineEvidence)
		want := "old"
		if incoming != nil && incoming.FieldSources != nil {
			want = "new"
		}
		require.Equal(t, want, got.FieldSources["title"])
	}
	s := New(1, []string{"a"})
	require.NoError(t, s.CommitResultAndProvenance("a", &MovieResult{}, 0, &ProvenanceData{}))
	require.Nil(t, s.GetProvenance("a"))
}

func TestFamilyCommitPreservesPartIdentity(t *testing.T) {
	s := New(2, []string{"a", "b"})
	first := models.FileMatchInfo{Path: "a", Name: "part1.mp4", PartNumber: 1, MovieID: "ABC-001"}
	second := models.FileMatchInfo{Path: "b", Name: "part2.mp4", PartNumber: 2, MovieID: "ABC-001"}
	s.SetFileMatchInfo("a", first)
	s.UpdateFileResult("a", &MovieResult{ResultID: "first", Movie: &models.Movie{ID: first.MovieID}})
	s.UpdateFileResult("b", &MovieResult{ResultID: "second", FileMatchInfo: second, Movie: &models.Movie{ID: second.MovieID}})
	candidate := &MovieResult{Movie: &models.Movie{ID: first.MovieID, OriginalFileName: first.Name, Title: "Updated"}}
	require.NoError(t, s.CommitFamilyAndProvenance("a", candidate, 1, map[string]uint64{"b": 1}, nil, nil))
	candidate.Movie.Title = "Changed afterward"
	snap := s.SnapshotData()
	for id, info := range map[string]models.FileMatchInfo{"first": first, "second": second} {
		part := snap.Results[info.Path]
		require.Equal(t, id, part.ResultID)
		require.Equal(t, info, part.FileMatchInfo)
		require.Equal(t, info.Name, part.Movie.OriginalFileName)
		require.Equal(t, "Updated", part.Movie.Title)
	}
}

func TestFamilyCommitChecksRevisionsBeforeAndAfterHook(t *testing.T) {
	s := New(2, []string{"a", "b"})
	for _, path := range []string{"a", "b"} {
		s.UpdateFileResult(path, &MovieResult{ResultID: path, Movie: &models.Movie{Title: "old"}})
	}
	candidate := &MovieResult{Movie: &models.Movie{Title: "new"}}
	prov := &ProvenanceData{OfflineEvidence: reportFixture("new")}
	before := s.SnapshotData()
	unexpected := func() { t.Fatal("invalid family ran the hook") }
	for _, siblings := range []map[string]uint64{{"missing": 0}, {"b": 0}, {"a": 1}} {
		require.ErrorContains(t, s.CommitFamilyAndProvenance("a", candidate, 1, siblings, prov, unexpected), "conflict:")
	}
	siblings := map[string]uint64{"b": 1}
	require.ErrorContains(t, s.CommitFamilyAndProvenance("a", candidate, 0, siblings, prov, unexpected), "conflict:")
	require.Equal(t, before, s.SnapshotData())
	err := s.CommitFamilyAndProvenance("a", candidate, 1, siblings, prov, func() {
		s.UpdateFileResult("b", &MovieResult{Movie: &models.Movie{Title: "edit"}})
	})
	require.ErrorContains(t, err, "conflict:")
	after := s.SnapshotData()
	require.Equal(t, before.Results["a"], after.Results["a"])
	require.Equal(t, "edit", after.Results["b"].Movie.Title)
	require.Equal(t, before.Provenance, after.Provenance)
	require.Zero(t, candidate.Revision)
}

func TestEvidenceCommitConcurrentSnapshotsStayCoherent(t *testing.T) {
	s := New(2, []string{"a", "b"})
	for _, path := range []string{"a", "b"} {
		require.NoError(t, s.CommitResultAndProvenance(path, &MovieResult{ResultID: path, Movie: &models.Movie{Title: "0"}}, 0, &ProvenanceData{FieldSources: map[string]string{"title": path}, OfflineEvidence: reportFixture("0")}))
	}
	var wg sync.WaitGroup
	done := make(chan struct{})
	bad := make(chan string, 1)
	wg.Go(func() {
		defer close(done)
		for i := 1; i <= 400; i++ {
			value := fmt.Sprint(i)
			if err := s.CommitFamilyAndProvenance("a", &MovieResult{Movie: &models.Movie{Title: value}}, uint64(i), map[string]uint64{"b": uint64(i)}, &ProvenanceData{OfflineEvidence: reportFixture(value)}, nil); err != nil {
				select {
				case bad <- err.Error():
				default:
				}
				return
			}
		}
	})
	wg.Go(func() {
		for {
			snap := s.SnapshotData()
			a, b := snap.Results["a"], snap.Results["b"]
			if a.Revision != b.Revision || a.Movie.Title != b.Movie.Title ||
				a.Movie.Title != snap.Provenance["a"].OfflineEvidence.SnapshotDigest ||
				b.Movie.Title != snap.Provenance["b"].OfflineEvidence.SnapshotDigest ||
				snap.Provenance["a"].FieldSources["title"] != "a" || snap.Provenance["b"].FieldSources["title"] != "b" {
				select {
				case bad <- "mixed snapshot":
				default:
				}
				return
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	wg.Wait()
	select {
	case problem := <-bad:
		t.Fatal(problem)
	default:
	}
}

func TestEvidenceOnlyReplacementDoesNotChangeLegacyAttribution(t *testing.T) {
	current := &ProvenanceData{FieldSources: map[string]string{"title": "old"}, ActressSources: map[string]string{"actor": "old"}, ScraperResults: []*models.ScraperResult{{Source: "old"}}, OfflineEvidence: reportFixture("A")}
	incoming := &ProvenanceData{OfflineEvidence: reportFixture("B")}
	got := ScrapeReplacementProvenance(current, incoming)
	require.Equal(t, current.FieldSources, got.FieldSources)
	require.Equal(t, current.ActressSources, got.ActressSources)
	require.Equal(t, current.ScraperResults, got.ScraperResults)
	require.Equal(t, "B", got.OfflineEvidence.SnapshotDigest)
	got.FieldSources["title"] = "mutated"
	got.ScraperResults[0].Source = "mutated"
	got.OfflineEvidence.Observations[0].Aliases[0] = "mutated"
	require.Equal(t, "old", current.FieldSources["title"])
	require.Equal(t, "old", current.ScraperResults[0].Source)
	require.Equal(t, "Whole alias", incoming.OfflineEvidence.Observations[0].Aliases[0])
}

func TestEvidenceRestoreOwnsHistoricalReports(t *testing.T) {
	decoded := map[string]*ProvenanceData{"file": {OfflineEvidence: reportFixture("historical")}}
	store := NewFromSnapshot(1, []string{"file"}, map[string]*MovieResult{"file": {ResultID: "stable", Revision: 9}}, decoded, nil, nil, 1, 0, 100)
	decoded["file"].OfflineEvidence.SnapshotDigest = "latest"
	decoded["file"].OfflineEvidence.Observations[0].Aliases[0] = "changed"
	delete(decoded, "file")
	got := store.GetProvenance("file")
	require.Equal(t, "historical", got.OfflineEvidence.SnapshotDigest)
	require.Equal(t, "Whole alias", got.OfflineEvidence.Observations[0].Aliases[0])
	r, err := store.GetMovieResult("file")
	require.NoError(t, err)
	require.Equal(t, uint64(9), r.Revision)
}

func TestEvidenceNilCandidateCannotPublish(t *testing.T) {
	store := New(0, nil)
	require.ErrorContains(t, store.CommitResultAndProvenance("missing", nil, 0, &ProvenanceData{OfflineEvidence: reportFixture("A")}), "nil result")
	require.Empty(t, store.SnapshotData().Results)
	require.Empty(t, store.SnapshotData().Provenance)
}

func minimalStateProvenance() *ProvenanceData {
	return &ProvenanceData{
		FieldSources:    map[string]string{"title": "source"},
		OfflineEvidence: reportFixture("minimal"),
	}
}

func TestProvenanceHelpersInitializeAndOwnMinimalState(t *testing.T) {
	rt := &ResultTracker{}
	require.Nil(t, rt.GetProvenance("file"))
	input := minimalStateProvenance()
	want := input.Clone()
	rt.SetProvenance("file", input)
	input.FieldSources["title"] = "caller mutation"
	input.OfflineEvidence.Observations[0].Aliases[0] = "caller alias"
	*input.OfflineEvidence.Observations[0].ObservedAt = input.OfflineEvidence.AdmittedAt.AddDate(1, 0, 0)
	got := rt.GetProvenance("file")
	require.Equal(t, want, got)
	got.FieldSources["title"] = "reader mutation"
	got.OfflineEvidence.Observations[0].Aliases[0] = "reader alias"
	require.Equal(t, want, rt.GetProvenance("file"))
	require.Nil(t, rt.GetProvenance("missing"))
}

func TestEvidenceCommitInitializesProvenanceWithoutBreakingOwnership(t *testing.T) {
	store := newPopulatedTracker(&ResultTracker{TotalFiles: 1, Files: []string{"file"}})
	require.Nil(t, store.Provenance)
	candidate := &MovieResult{ResultID: "stable", Movie: &models.Movie{ID: "TEST-001", Title: "fresh"}, Status: models.JobStatusCompleted}
	input := minimalStateProvenance()
	want := input.Clone()
	require.NoError(t, store.CommitResultAndProvenance("file", candidate, 0, input))
	require.Equal(t, uint64(1), candidate.Revision)
	result, path, found := store.GetFileResultByResultID("stable")
	require.True(t, found)
	require.Equal(t, "file", path)
	require.Equal(t, "TEST-001", result.Movie.ID)
	lookup, err := store.FindFileForMovieID("TEST-001")
	require.NoError(t, err)
	require.Equal(t, "file", lookup.FilePath)
	require.Equal(t, uint64(1), lookup.CapturedRevision)
	_, progress := store.SnapshotForStatus()
	require.Equal(t, 1, progress.Completed)
	require.Zero(t, progress.Failed)
	require.Equal(t, float64(100), progress.Progress)
	candidate.Movie.Title = "candidate mutation"
	input.FieldSources["title"] = "input mutation"
	input.OfflineEvidence.Observations[0].Aliases[0] = "input alias"
	require.Equal(t, want, store.GetProvenance("file"))
	before := store.SnapshotData()
	require.Equal(t, "fresh", before.Results["file"].Movie.Title)
	stale := &MovieResult{ResultID: "replacement", Movie: &models.Movie{ID: "OTHER", Title: "stale"}}
	require.ErrorContains(t, store.CommitResultAndProvenance("file", stale, 0, minimalStateProvenance()), "conflict:")
	require.Zero(t, stale.Revision)
	require.Equal(t, before, store.SnapshotData(), "stale CAS cannot publish a result, provenance, or index")
	_, afterProgress := store.SnapshotForStatus()
	require.Equal(t, progress, afterProgress)
	before.Results["file"].Movie.Title = "snapshot mutation"
	before.Provenance["file"].OfflineEvidence.Observations[0].Aliases[0] = "snapshot alias"
	fresh, err := store.GetMovieResult("file")
	require.NoError(t, err)
	require.Equal(t, "fresh", fresh.Movie.Title)
	require.Equal(t, want, store.GetProvenance("file"))
}
