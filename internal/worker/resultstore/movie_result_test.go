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

func reportFixture(digest string) *scrapeevidence.Report {
	obs := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	return &scrapeevidence.Report{
		Outcome: scrapeevidence.Available, SnapshotDigest: digest, AdmittedAt: obs,
		Observations: []scrapeevidence.Observation{{Source: "r18dev:derived_actress", SourceID: "007", Outcome: scrapeevidence.Available, JapaneseName: "Source name", Aliases: []string{"Whole alias"}, ObservedAt: &obs}},
	}
}

func minimalStateProvenance() *ProvenanceData {
	return &ProvenanceData{FieldSources: map[string]string{"title": "source"}, OfflineEvidence: reportFixture("minimal")}
}

func TestMovieResultAndProvenanceCloneAndJSON(t *testing.T) {
	t.Parallel()
	assert.Nil(t, (*MovieResult)(nil).Clone())
	assert.Nil(t, (*ProvenanceData)(nil).Clone())
	now := time.Now()
	pErr, tWarn := "download failed", "translation incomplete"
	vc := videocollision.ConflictError{Code: "stale", Collision: videocollision.Collision{SelectedSource: "/in/s.mp4", Source: "/in/v.mp4", Destination: "/lib/v.mp4", SourceSize: 123, DestinationSize: 456, Kind: "changed", ReviewToken: "tok"}}
	vcCopy := vc
	orig := &MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/p/f.mp4", MovieID: "ABCD-123", IsMultiPart: true, PartNumber: 2, PartSuffix: "CD2"},
		Movie:         &models.Movie{ContentID: "ABCD-123", Actresses: []models.Actress{{FirstName: "Yui", LastName: "Hatano"}}, Poster: models.PosterState{PosterURL: "https://e/p.jpg", CoverURL: "https://e/c.jpg", CroppedPosterURL: "/tmp/c.jpg", ShouldCropPoster: true, PosterCropBounds: &models.CropBounds{X: 0, Y: 0.05, Width: 0.42, Height: 0.9}, PosterCropSourceFull: true}},
		Revision:      5, Status: models.JobStatusCompleted, Error: "err", StartedAt: now, EndedAt: &now,
		OrchestrationState: models.OrchestrationState{PosterError: &pErr, TranslationWarning: &tWarn},
		ErrorScrapers:      []string{"dmm", "javdb"}, VideoCollision: &vcCopy, VideoOutcome: "conflict",
	}
	clone := orig.Clone()
	require.Equal(t, orig, clone)
	require.NotSame(t, orig.VideoCollision, clone.VideoCollision)
	later := now.Add(time.Hour)
	clone.EndedAt, *clone.PosterError, *clone.TranslationWarning, clone.ErrorScrapers[0], clone.VideoCollision.Code = &later, "new", "new", "r18dev", "changed"
	clone.Movie.Actresses = append(clone.Movie.Actresses, models.Actress{FirstName: "Aoi"})
	assert.True(t, len(orig.Movie.Actresses) == 1 && orig.EndedAt.Equal(now) && *orig.PosterError == "download failed" && *orig.TranslationWarning == "translation incomplete" && orig.ErrorScrapers[0] == "dmm" && *orig.VideoCollision == vc)

	data, err := json.Marshal(orig)
	require.NoError(t, err)
	var reloaded MovieResult
	require.NoError(t, json.Unmarshal(data, &reloaded))
	assert.True(t, reloaded.Movie.Poster.PosterCropBounds != nil && *reloaded.Movie.Poster.PosterCropBounds == *orig.Movie.Poster.PosterCropBounds && reloaded.Movie.Poster.PosterCropSourceFull && reloaded.Movie.Poster.CroppedPosterURL == "/tmp/c.jpg")

	pOrig := &ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}, ActressSources: map[string]string{"a0": "r18dev"}}
	pClone := pOrig.Clone()
	pClone.FieldSources["title"], pClone.FieldSources["k"], pClone.ActressSources["a1"] = "j", "v", "d"
	assert.True(t, pOrig.FieldSources["title"] == "r18dev" && pOrig.FieldSources["k"] == "" && pOrig.ActressSources["a1"] == "")
}

func TestAtomicUpdateAndUpsertWithProvenance(t *testing.T) {
	s := New(1, []string{"/f/t.mp4"})
	s.UpdateFileResult("/f/t.mp4", &MovieResult{ResultID: "res-t", Status: models.JobStatusCompleted})
	require.NoError(t, s.AtomicUpdateFileResultWithProvenance("/f/t.mp4", func(c *MovieResult, p *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		c.Status = models.JobStatusFailed
		return c, p, nil
	}))
	_, p := s.SnapshotForStatus()
	assert.True(t, p.Completed == 0 && p.Failed == 1)
	require.NoError(t, s.AtomicUpdateFileResultWithProvenance("/f/t.mp4", func(c *MovieResult, p *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		c.Status = models.JobStatusCompleted
		return c, p, nil
	}))
	_, p = s.SnapshotForStatus()
	assert.True(t, p.Completed == 1 && p.Failed == 0)

	sx := New(1, []string{"/f/x.mp4"})
	sx.UpdateFileResult("/f/x.mp4", &MovieResult{ResultID: "rx", Status: models.JobStatusRunning})
	sx.MarkExcluded("/f/x.mp4")
	require.NoError(t, sx.AtomicUpdateFileResultWithProvenance("/f/x.mp4", func(c *MovieResult, _ *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		c.Status = models.JobStatusCompleted
		return c, &ProvenanceData{FieldSources: map[string]string{"title": "scraper"}}, nil
	}))
	_, px := sx.SnapshotForStatus()
	assert.True(t, px.Completed == 0 && sx.GetProvenance("/f/x.mp4").FieldSources["title"] == "scraper")

	rt := &ResultTracker{Results: map[string]*MovieResult{"/f/b.mp4": {Status: models.JobStatusRunning, Revision: 4}}, Excluded: map[string]bool{}, movieIDIndex: map[string][]string{}}
	require.NoError(t, rt.AtomicUpdateFileResultWithProvenance("/f/b.mp4", func(c *MovieResult, p *ProvenanceData) (*MovieResult, *ProvenanceData, error) { return c, p, nil }))
	assert.Equal(t, uint64(4), rt.Results["/f/b.mp4"].Revision)
	require.NoError(t, rt.AtomicUpdateFileResultWithProvenance("/f/b.mp4", func(c *MovieResult, _ *ProvenanceData) (*MovieResult, *ProvenanceData, error) {
		c.Status = models.JobStatusCompleted
		return c, &ProvenanceData{FieldSources: map[string]string{"a": "b"}}, nil
	}))
	assert.True(t, rt.Results["/f/b.mp4"].Revision == 5 && rt.Provenance["/f/b.mp4"].FieldSources["a"] == "b")

	tr := New(1, []string{"/f/u.mp4"}).(*ResultTracker)
	tr.Provenance = nil
	tr.UpsertFileResultWithProvenance("/f/u.mp4", &MovieResult{Status: models.JobStatusFailed}, &ProvenanceData{FieldSources: map[string]string{"title": "frozen"}})
	assert.Equal(t, "frozen", tr.Provenance["/f/u.mp4"].FieldSources["title"])
}

func TestEvidenceCommitsAndOwnership(t *testing.T) {
	for _, inc := range []*ProvenanceData{nil, {}, {FieldSources: map[string]string{"title": "new"}}} {
		s := New(1, []string{"a"})
		s.UpdateFileResult("a", &MovieResult{ResultID: "stable"})
		s.SetProvenance("a", &ProvenanceData{FieldSources: map[string]string{"title": "old"}, OfflineEvidence: reportFixture("A")})
		before, _ := s.GetMovieResult("a")
		require.NoError(t, s.CommitResultAndProvenance("a", &MovieResult{}, before.Revision, inc))
		got := s.GetProvenance("a")
		want := "old"
		if inc != nil && inc.FieldSources != nil {
			want = "new"
		}
		require.True(t, got.OfflineEvidence == nil && got.FieldSources["title"] == want)
	}
	sEmpty := New(1, []string{"a"})
	require.NoError(t, sEmpty.CommitResultAndProvenance("a", &MovieResult{}, 0, &ProvenanceData{}))
	require.Nil(t, sEmpty.GetProvenance("a"))

	sf := New(2, []string{"a", "b"})
	first, second := models.FileMatchInfo{Path: "a", Name: "p1.mp4", PartNumber: 1, MovieID: "ABC-001"}, models.FileMatchInfo{Path: "b", Name: "p2.mp4", PartNumber: 2, MovieID: "ABC-001"}
	sf.SetFileMatchInfo("a", first)
	sf.UpdateFileResult("a", &MovieResult{ResultID: "first", Movie: &models.Movie{ID: first.MovieID}})
	sf.UpdateFileResult("b", &MovieResult{ResultID: "second", FileMatchInfo: second, Movie: &models.Movie{ID: second.MovieID}})
	cand := &MovieResult{Movie: &models.Movie{ID: first.MovieID, OriginalFileName: first.Name, Title: "Updated"}}
	require.NoError(t, sf.CommitFamilyAndProvenance("a", cand, 1, map[string]uint64{"b": 1}, nil, nil))
	cand.Movie.Title = "Changed"
	snap := sf.SnapshotData()
	for id, info := range map[string]models.FileMatchInfo{"first": first, "second": second} {
		part := snap.Results[info.Path]
		require.True(t, part.ResultID == id && part.FileMatchInfo == info && part.Movie.OriginalFileName == info.Name && part.Movie.Title == "Updated")
	}

	s2 := New(2, []string{"a", "b"})
	for _, p := range []string{"a", "b"} {
		s2.UpdateFileResult(p, &MovieResult{ResultID: p, Movie: &models.Movie{Title: "old"}})
	}
	c2, prov, before := &MovieResult{Movie: &models.Movie{Title: "new"}}, &ProvenanceData{OfflineEvidence: reportFixture("new")}, s2.SnapshotData()
	noHook := func() { t.Fatal("unexpected hook") }
	for _, sibs := range []map[string]uint64{{"missing": 0}, {"b": 0}, {"a": 1}} {
		require.ErrorContains(t, s2.CommitFamilyAndProvenance("a", c2, 1, sibs, prov, noHook), "conflict:")
	}
	require.ErrorContains(t, s2.CommitFamilyAndProvenance("a", c2, 0, map[string]uint64{"b": 1}, prov, noHook), "conflict:")
	require.ErrorContains(t, s2.CommitFamilyAndProvenance("a", c2, 1, map[string]uint64{"b": 1}, prov, func() { s2.UpdateFileResult("b", &MovieResult{Movie: &models.Movie{Title: "edit"}}) }), "conflict:")
	require.True(t, s2.SnapshotData().Results["b"].Movie.Title == "edit" && c2.Revision == 0)
	require.Equal(t, before.Results["a"], s2.SnapshotData().Results["a"])

	sc := New(2, []string{"a", "b"})
	for _, p := range []string{"a", "b"} {
		require.NoError(t, sc.CommitResultAndProvenance(p, &MovieResult{ResultID: p, Movie: &models.Movie{Title: "0"}}, 0, &ProvenanceData{FieldSources: map[string]string{"title": p}, OfflineEvidence: reportFixture("0")}))
	}
	var wg sync.WaitGroup
	done, bad := make(chan struct{}), make(chan string, 1)
	wg.Go(func() {
		defer close(done)
		for i := 1; i <= 200; i++ {
			v := fmt.Sprint(i)
			if err := sc.CommitFamilyAndProvenance("a", &MovieResult{Movie: &models.Movie{Title: v}}, uint64(i), map[string]uint64{"b": uint64(i)}, &ProvenanceData{OfflineEvidence: reportFixture(v)}, nil); err != nil {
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
			sn := sc.SnapshotData()
			a, b := sn.Results["a"], sn.Results["b"]
			if a.Revision != b.Revision || a.Movie.Title != b.Movie.Title || a.Movie.Title != sn.Provenance["a"].OfflineEvidence.SnapshotDigest || sn.Provenance["a"].FieldSources["title"] != "a" {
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
	require.Empty(t, bad)

	cur := &ProvenanceData{FieldSources: map[string]string{"title": "old"}, ActressSources: map[string]string{"a": "old"}, ScraperResults: []*models.ScraperResult{{Source: "old"}}, OfflineEvidence: reportFixture("A")}
	inc := &ProvenanceData{OfflineEvidence: reportFixture("B")}
	got := ScrapeReplacementProvenance(cur, inc)
	got.FieldSources["title"], got.ScraperResults[0].Source, got.OfflineEvidence.Observations[0].Aliases[0] = "m", "m", "m"
	require.True(t, cur.FieldSources["title"] == "old" && cur.ScraperResults[0].Source == "old" && inc.OfflineEvidence.Observations[0].Aliases[0] == "Whole alias")

	dec := map[string]*ProvenanceData{"f": {OfflineEvidence: reportFixture("hist")}}
	st := NewFromSnapshot(1, []string{"f"}, map[string]*MovieResult{"f": {ResultID: "stable", Revision: 9}}, dec, nil, nil, 1, 0, 100)
	dec["f"].OfflineEvidence.SnapshotDigest = "latest"
	require.Equal(t, "hist", st.GetProvenance("f").OfflineEvidence.SnapshotDigest)
	require.ErrorContains(t, New(0, nil).CommitResultAndProvenance("m", nil, 0, minimalStateProvenance()), "nil result")

	rt := &ResultTracker{}
	require.Nil(t, rt.GetProvenance("f"))
	in := minimalStateProvenance()
	want := in.Clone()
	rt.SetProvenance("f", in)
	in.FieldSources["title"], in.OfflineEvidence.Observations[0].Aliases[0] = "c", "c"
	require.Equal(t, want, rt.GetProvenance("f"))
	require.Nil(t, rt.GetProvenance("missing"))

	pop := newPopulatedTracker(&ResultTracker{TotalFiles: 1, Files: []string{"f"}})
	c3, in3 := &MovieResult{ResultID: "stable", Movie: &models.Movie{ID: "TEST-001", Title: "fresh"}, Status: models.JobStatusCompleted}, minimalStateProvenance()
	require.NoError(t, pop.CommitResultAndProvenance("f", c3, 0, in3))
	lk, err := pop.FindFileForMovieID("TEST-001")
	require.NoError(t, err)
	require.Equal(t, "TEST-001", lk.OldMovieID)
	require.ErrorContains(t, pop.CommitResultAndProvenance("f", &MovieResult{ResultID: "rep"}, 0, minimalStateProvenance()), "conflict:")
}
