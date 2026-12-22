package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper/javbus"
	"github.com/javinizer/javinizer-go/internal/scraper/mgstage"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/translation"
)

func TestProvenanceAndActressEnrichment(t *testing.T) {
	assert.Nil(t, ScraperResultFromCachedMovie(nil))
	assert.Equal(t, float64(7), ScraperResultFromCachedMovie(&models.Movie{RatingScore: 7}).Rating.Score)
	assert.Nil(t, genreNamesFromModel(nil))
	assert.Equal(t, []string{"A", "B"}, genreNamesFromModel([]models.Genre{{Name: "A"}, {Name: "B"}}))
	assert.Nil(t, buildFieldSourcesFromCachedMovie(nil))
	assert.Nil(t, buildFieldSourcesFromCachedMovie(&models.Movie{}))
	now := time.Now()
	fs := buildFieldSourcesFromCachedMovie(&models.Movie{
		ID: "M", ContentID: "c", Title: "T", DisplayTitle: "D", OriginalTitle: "O", Description: "De",
		Director: "Di", Maker: "Mk", Label: "L", Series: "S", TrailerURL: "tr", Runtime: 90,
		RatingScore: 8, RatingVotes: 5, ReleaseDate: &now, SourceName: "src1",
		Poster:    models.PosterState{PosterURL: "p", CoverURL: "c", ShouldCropPoster: true},
		Actresses: []models.Actress{{DMMID: 1}}, Genres: []models.Genre{{Name: "G"}}, Screenshots: []string{"s"},
	})
	assert.Equal(t, "src1", fs["should_crop_poster"])
	assert.Equal(t, "src1", fs["release_date"])

	assert.Nil(t, buildActressSourcesFromCachedMovie(&models.Movie{SourceName: "dmm", Actresses: []models.Actress{{}}}))
	assert.Equal(t, "scraper", buildActressSourcesFromCachedMovie(&models.Movie{Actresses: []models.Actress{{DMMID: 7}}})["dmmid:7"])
	assert.Nil(t, buildActressSourcesFromScrapeResults([]*models.ScraperResult{{Source: ""}, {Source: "  "}}, nil, nil, []models.Actress{{DMMID: 1}}))
	assert.Nil(t, buildActressSourcesFromScrapeResults([]*models.ScraperResult{nil, {Source: "s1"}}, nil, nil, []models.Actress{{DMMID: 1}}))

	actresses := []models.Actress{{FirstName: "Yui", LastName: "Hatano"}}
	results := []*models.ScraperResult{
		{Source: "first", Actresses: []models.ActressInfo{{FirstName: "Hatano", LastName: "Yui"}}},
		{Source: "second", Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}}},
	}
	assert.Equal(t, "first", buildActressSourcesFromScrapeResults(results, nil, nil, actresses)["name:yui hatano"])
	assert.Equal(t, "second", buildActressSourcesFromScrapeResults(results, nil, []string{"second", "first"}, actresses)["name:yui hatano"])

	assert.Zero(t, enrichActressesFromDB(t.Context(), nil, nil, &Config{ActressDBEnabled: false}))
	assert.Zero(t, enrichActressesFromDB(t.Context(), nil, &mockActressRepo{}, &Config{ActressDBEnabled: true}))
	assert.Zero(t, enrichActressesFromDB(t.Context(), &models.Movie{Actresses: []models.Actress{{DMMID: 1}}}, &mockActressRepo{byDMMIDErr: errors.New("db")}, &Config{ActressDBEnabled: true}))
	assert.Zero(t, enrichActressesFromDB(t.Context(), &models.Movie{Actresses: []models.Actress{{DMMID: 11}}}, &mockActressRepo{byDMMID: &models.Actress{DMMID: 11, Verified: false}}, &Config{ActressDBEnabled: true}))
	_, err := lookupActress(t.Context(), &mockActressRepo{byDMMIDErr: database.ErrNotFound, byJPErr: errors.New("timeout")}, &models.Actress{JapaneseName: "テスト"})
	assert.ErrorIs(t, err, database.ErrNotFound)
	_, err = lookupActress(t.Context(), &mockActressRepo{byFirstLastErr: errors.New("timeout")}, &models.Actress{FirstName: "A", LastName: "B"})
	assert.ErrorIs(t, err, database.ErrNotFound)

	f := newFixture(t)
	require.NoError(t, database.NewActressRepository(f.db).Create(t.Context(), &models.Actress{
		DMMID: 100, JapaneseName: "Test Actress", FirstName: "Test", LastName: "Actress", ThumbURL: "https://example.com/t.jpg", Verified: true,
	}))
	res, err := f.withScraper("mock", &models.ScraperResult{ID: "TEST-001", Title: "T", Actresses: []models.ActressInfo{{DMMID: 100, JapaneseName: "Test Actress"}}}, nil).build().Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001"})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/t.jpg", res.Movie.Actresses[0].ThumbURL)

	t.Run("cached sparse credit enrichment preserves identity and evidence", func(t *testing.T) {
		f := newFixture(t)
		movie := &models.Movie{ContentID: "cache-sparse", ID: "CACHE-SPARSE", Title: "Cached", SourceName: "reported", Credits: []models.MovieCredit{{CreditedName: "報告名", CreditedJapaneseName: "報告名", Source: "reported", Origin: string(models.CreditOriginScrape), Scraped: models.Actress{JapaneseName: "報告名"}}}}
		saved, err := f.movieRepo.Upsert(t.Context(), movie)
		require.NoError(t, err)
		verified := models.Actress{DMMID: 927031, JapaneseName: "報告名", FirstName: "Catalog", LastName: "Name", ThumbURL: "https://example.test/c.jpg", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, database.NewActressRepository(f.db).Create(t.Context(), &verified))
		before, err := f.movieRepo.FindByID(t.Context(), movie.ID)
		require.NoError(t, err)

		f.cfg.Metadata.ActressDatabase.Enabled = true
		res, err := f.build().Scrape(t.Context(), ScrapeCmd{MovieID: movie.ID})
		require.NoError(t, err)
		assert.True(t, res.Cached)
		assert.Equal(t, saved.Credits[0].ActressID, res.Movie.Actresses[0].ID)
		assert.Zero(t, res.Movie.Actresses[0].DMMID)
		assert.Equal(t, verified.ThumbURL, res.Movie.Actresses[0].ThumbURL)
		assert.Equal(t, before.Credits, res.Movie.Credits)
	})
}

func TestBuildCreditsAndCompaction(t *testing.T) {
	BuildCreditsFromScrape(nil, nil, nil)
	empty := &models.Movie{}
	BuildCreditsFromScrape(empty, nil, nil)
	assert.NotNil(t, empty.Credits)
	assert.Equal(t, "Aoi", infoFullName(models.ActressInfo{LastName: "  Aoi  "}))

	movie := &models.Movie{Actresses: []models.Actress{{}, {DMMID: 7, FirstName: "Canonical", ThumbURL: "c.jpg"}, {DMMID: 7, FirstName: "Dup"}}}
	BuildCreditsFromScrape(movie, map[string]string{"dmmid:7": " source "}, []*models.ScraperResult{nil, {Source: "   "}, {Source: " source ", Actresses: []models.ActressInfo{{DMMID: 7, FirstName: "Reported", ThumbURL: "r.jpg"}}}})
	require.Len(t, movie.Credits, 1)
	assert.Equal(t, "Reported", movie.Credits[0].CreditedName)
	assert.Equal(t, "r.jpg", movie.Credits[0].ReportedThumbURL)

	AttachCreditPolicy(nil, &Config{})
	AttachCreditPolicy(&models.Movie{}, nil)
	pol := &models.Movie{}
	AttachCreditPolicy(pol, &Config{CollisionPolicy: "trusted_sources", TrustedCollisionSources: []string{"dmm"}})
	assert.Equal(t, "trusted_sources", pol.CreditPolicy)

	high := models.Actress{DMMID: 77, FirstName: "Canonical"}
	low := high
	high.SetScrapeEvidence("high", models.ActressInfo{FirstName: "Reported", JapaneseName: "報告", ThumbURL: "high.jpg"}, 0)
	low.SetScrapeEvidence("low", models.ActressInfo{FirstName: "Other", ThumbURL: "low.jpg"}, 1)
	for _, actors := range [][]models.Actress{{low, high}, {high, low}, {{DMMID: 77, FirstName: "Canonical"}, high}} {
		require.Equal(t, "high", buildActressSourcesFromScrapeResults([]*models.ScraperResult{{Source: "high"}, {Source: "low"}}, nil, nil, actors)["dmmid:77"])
		m := &models.Movie{Actresses: actors}
		BuildCreditsFromScrape(m, nil, nil)
		require.Len(t, m.Credits, 1)
		assert.Equal(t, "high", m.Credits[0].Source)
	}

	ambig := &models.Movie{Actresses: []models.Actress{{FirstName: "Shared", LastName: "Name"}, {DMMID: 983013, FirstName: "Shared", LastName: "Name"}, {DMMID: 983014, FirstName: "Shared", LastName: "Name"}}}
	BuildCreditsFromScrape(ambig, nil, nil)
	assert.Len(t, ambig.Actresses, 2)

	fill := &models.Movie{Actresses: []models.Actress{{JapaneseName: "アルファ"}, {FirstName: "Alpha", JapaneseName: "アルファ"}}}
	BuildCreditsFromScrape(fill, nil, nil)
	assert.Equal(t, "Alpha", fill.Actresses[0].FirstName)

	db := newMemDB(t)
	tr := &stubTranslator{fn: func(_ context.Context, m *models.Movie) (string, string, bool, *translation.TranslationOutput) {
		data := make([]models.ActressTranslationData, len(m.Actresses))
		for i := range m.Actresses {
			data[i] = models.ActressTranslationData{ActressIndex: i, Language: "en", DisplayName: m.Actresses[i].FirstName + " EN", SourceName: "translation:test"}
		}
		return "", "", true, &translation.TranslationOutput{ActressTranslations: data}
	}}
	cm := &models.Movie{ID: "COMPACT-PERSIST", ContentID: "compact-persist", Actresses: []models.Actress{{FirstName: "Alpha"}, {DMMID: 983031, FirstName: "Alpha", ThumbURL: "rich.jpg"}}}
	processed := postProcessScraped(t.Context(), cm, []*models.ScraperResult{{Source: "rich", Actresses: []models.ActressInfo{{DMMID: 983031, FirstName: "Alpha", ThumbURL: "rich.jpg"}}}}, nil, &Config{TranslationEnabled: true}, tr, nil, ScrapeCmd{MovieID: cm.ID}, time.Now())
	saved, err := database.NewMovieRepository(db).UpsertWithTranslations(t.Context(), processed.Movie, nil, processed.TranslationOutput.ActressTranslations)
	require.NoError(t, err)
	gotTr, err := db.Repositories().ActressTranslationRepo.FindByActressAndLanguage(t.Context(), saved.Credits[0].ActressID, "en")
	require.NoError(t, err)
	assert.Equal(t, "Alpha EN", gotTr.DisplayName)
}

func seedVerifiedActors(t *testing.T, f *testFixture, extra ...models.Actress) []models.Actress {
	t.Helper()
	f.cfg.Scrapers.Priority = nil
	actors := append([]models.Actress{
		{DMMID: 1109243, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ", ThumbURL: "https://example.invalid/nagisa.jpg"},
		{DMMID: 1034095, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月渚", ThumbURL: "https://example.invalid/other.jpg"},
	}, extra...)
	for i := range actors {
		actors[i].Verified = true
		actors[i].Origin = database.ActressOriginUser
		require.NoError(t, f.db.Create(&actors[i]).Error)
	}
	return actors
}

func requireOpenIdentityCollisions(t *testing.T, f *testFixture, want int) {
	t.Helper()
	var cols []models.CreditCollision
	require.NoError(t, f.db.Where("field = ? AND status = ?", models.CreditFieldIdentityLink, models.CollisionStatusOpen).Find(&cols).Error)
	require.Len(t, cols, want)
}

func TestEnrichmentIdentityLifecycle(t *testing.T) {
	t.Run("preserves native identity across refreshes, cache, and JSON replay", func(t *testing.T) {
		for _, bothNative := range []bool{false, true} {
			f := newFixture(t)
			f.cfg.Metadata.ActressDatabase.Enabled = true
			actors := seedVerifiedActors(t, f, models.Actress{DMMID: 1068778, JapaneseName: "真白美生"})
			native := []models.ActressInfo{{JapaneseName: actors[0].JapaneseName}}
			wantIDs := []uint{actors[2].ID, actors[0].ID}
			if bothNative {
				native = append(native, models.ActressInfo{JapaneseName: actors[1].JapaneseName})
				wantIDs = []uint{actors[0].ID, actors[1].ID}
			} else {
				f.withScraper("dmm", &models.ScraperResult{Source: "dmm", Language: "ja", ID: "HMN-065", ContentID: "hmn00065", Title: "Fixture", Actresses: []models.ActressInfo{{DMMID: actors[2].DMMID, JapaneseName: actors[2].JapaneseName}}}, nil)
			}
			raw := &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "HMN-065", ContentID: "hmn00065", Title: "Fixture", Actresses: native}
			orig := raw.Clone()
			f.withScraper("javlibrary", raw, nil)
			s := f.build()
			s.cfg.CollisionPolicy = "auto_keep"
			upserter := database.NewMovieUpserter(database.NewMovieRepository(f.db))

			var saved *models.Movie
			for range 2 {
				res, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "HMN-065", ForceRefresh: true})
				require.NoError(t, err)
				require.Equal(t, orig, raw)
				trs := make([]models.ActressTranslationData, len(res.Movie.Actresses))
				for i, a := range res.Movie.Actresses {
					trs[i] = models.ActressTranslationData{ActressIndex: i, Language: "en", DisplayName: "t:" + a.JapaneseName, SourceName: "translation:fixture"}
				}
				saved, err = upserter.UpsertWithTranslations(t.Context(), res.Movie, nil, trs)
				require.NoError(t, err)
				require.ElementsMatch(t, wantIDs, []uint{saved.Credits[0].ActressID, saved.Credits[1].ActressID})
			}
			cached, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "HMN-065"})
			require.NoError(t, err)
			saved, err = upserter.Upsert(t.Context(), cached.Movie)
			require.NoError(t, err)
			rawJSON, err := json.Marshal(saved)
			require.NoError(t, err)
			var replay models.Movie
			require.NoError(t, json.Unmarshal(rawJSON, &replay))
			replay.SkipCreditReconcile = false
			replay.CreditPolicy = "auto_keep"
			replayed, err := upserter.Upsert(t.Context(), &replay)
			require.NoError(t, err)
			require.ElementsMatch(t, wantIDs, []uint{replayed.Credits[0].ActressID, replayed.Credits[1].ActressID})
			requireOpenIdentityCollisions(t, f, 0)
		}
	})

	t.Run("ambiguous evidence stays blocked", func(t *testing.T) {
		for _, tc := range []struct {
			info                       models.ActressInfo
			duplicateJP, aliasConflict bool
		}{
			{models.ActressInfo{FirstName: "Nagisa", LastName: "Hazuki"}, false, false},
			{models.ActressInfo{FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ"}, false, false},
			{models.ActressInfo{JapaneseName: "葉月なぎさ"}, true, false},
			{models.ActressInfo{JapaneseName: "葉月なぎさ"}, false, true},
		} {
			f := newFixture(t)
			f.cfg.Metadata.ActressDatabase.Enabled = true
			f.cfg.Metadata.ActressDatabase.ConvertAlias = false
			f.cfg.Scrapers.Priority = nil
			actors := []models.Actress{
				{DMMID: 1109243, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ", Verified: true, Origin: database.ActressOriginUser},
				{DMMID: 1034095, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月渚", Verified: true, Origin: database.ActressOriginUser},
			}
			if tc.duplicateJP {
				actors[1].JapaneseName = actors[0].JapaneseName
				actors[1].FirstName = "Different"
			}
			for i := range actors {
				require.NoError(t, f.db.Create(&actors[i]).Error)
			}
			if tc.aliasConflict {
				require.NoError(t, f.db.Create(&models.ActressAlias{AliasName: actors[0].JapaneseName, CanonicalName: actors[1].JapaneseName}).Error)
			}
			f.withScraper("javlibrary", &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "TEST-555", ContentID: "test555", Title: "F", Actresses: []models.ActressInfo{tc.info}}, nil)
			s := f.build()
			s.cfg.CollisionPolicy = "auto_keep"
			res, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
			require.NoError(t, err)
			saved, err := database.NewMovieUpserter(database.NewMovieRepository(f.db)).Upsert(t.Context(), res.Movie)
			require.NoError(t, err)
			assert.False(t, saved.Credits[0].Actress.Verified)
			requireOpenIdentityCollisions(t, f, 1)
		}
	})

	t.Run("JSON round trip, conflicting DMM, and collision reassignment", func(t *testing.T) {
		f := newFixture(t)
		f.cfg.Metadata.ActressDatabase.Enabled = true
		actors := seedVerifiedActors(t, f)
		f.withScraper("javlibrary", &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "TEST-555", ContentID: "test555", Title: "F", Actresses: []models.ActressInfo{{JapaneseName: actors[0].JapaneseName}}}, nil)
		s := f.build()
		s.cfg.CollisionPolicy = "auto_keep"
		upserter := database.NewMovieUpserter(database.NewMovieRepository(f.db))

		res, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
		require.NoError(t, err)
		data, err := json.Marshal(res.Movie)
		require.NoError(t, err)
		var rt models.Movie
		require.NoError(t, json.Unmarshal(data, &rt))
		rt.CreditPolicy = "auto_keep"
		saved, err := upserter.Upsert(t.Context(), &rt)
		require.NoError(t, err)
		assert.Equal(t, actors[0].ID, saved.Credits[0].ActressID)

		movie := &models.Movie{ID: "TEST-556", ContentID: "test556", Title: "F", Actresses: []models.Actress{{DMMID: actors[0].DMMID, JapaneseName: "同名"}, {DMMID: actors[1].DMMID, JapaneseName: "同名"}}}
		pp := postProcessScraped(t.Context(), movie, []*models.ScraperResult{{Source: "dmm", Actresses: []models.ActressInfo{{DMMID: actors[0].DMMID, JapaneseName: "同名"}, {DMMID: actors[1].DMMID, JapaneseName: "同名"}}}}, nil, &Config{ActressDBEnabled: true, CollisionPolicy: "auto_keep"}, nil, database.NewActressRepository(f.db), ScrapeCmd{MovieID: "TEST-556"}, time.Now())
		saved2, err := upserter.Upsert(t.Context(), pp.Movie)
		require.NoError(t, err)
		require.ElementsMatch(t, []uint{actors[0].ID, actors[1].ID}, []uint{saved2.Credits[0].ActressID, saved2.Credits[1].ActressID})

		f2 := newFixture(t)
		f2.cfg.Metadata.ActressDatabase.Enabled = true
		actors2 := seedVerifiedActors(t, f2)
		f2.withScraper("javlibrary", &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "TEST-555", ContentID: "test555", Title: "F", Actresses: []models.ActressInfo{{JapaneseName: actors2[0].JapaneseName}}}, nil)
		s2 := f2.build()
		s2.cfg.CollisionPolicy = "auto_keep"
		up2 := database.NewMovieUpserter(database.NewMovieRepository(f2.db))
		old, err := s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
		require.NoError(t, err)
		old.Movie.Credits[0].Scraped.FirstName = actors2[0].FirstName
		old.Movie.Credits[0].Scraped.LastName = actors2[0].LastName
		prev, err := up2.Upsert(t.Context(), old.Movie)
		require.NoError(t, err)
		refreshed, err := s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
		require.NoError(t, err)
		blocked, err := up2.Upsert(t.Context(), refreshed.Movie)
		require.NoError(t, err)
		require.ElementsMatch(t, []uint{prev.Credits[0].ActressID, actors2[0].ID}, []uint{blocked.Credits[0].ActressID, blocked.Credits[1].ActressID})

		var col models.CreditCollision
		require.NoError(t, f2.db.Where("field = ? AND status = ?", models.CreditFieldIdentityLink, models.CollisionStatusOpen).First(&col).Error)
		counts, err := database.NewCreditCollisionRepository(f2.db).CountOpenByMovieBatch(t.Context(), []string{blocked.ContentID})
		require.NoError(t, err)
		assert.EqualValues(t, 1, counts[blocked.ContentID])
		_, err = database.NewCollisionService(f2.db).Resolve(t.Context(), col.ID, models.CollisionResolutionReassign, actors2[0].ID)
		require.NoError(t, err)
		finalRes, err := s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
		require.NoError(t, err)
		finalSaved, err := up2.Upsert(t.Context(), finalRes.Movie)
		require.NoError(t, err)
		require.Len(t, finalSaved.Credits, 1)
		assert.Equal(t, actors2[0].ID, finalSaved.Credits[0].ActressID)
	})
}

type emptyCastRegistrar struct {
	reg scraperutil.ScraperRegistration
}

func (r *emptyCastRegistrar) Register(reg scraperutil.ScraperRegistration) { r.reg = reg }

type emptyCastHTMLParser interface {
	ParseHTML(*goquery.Document, string) (*models.ScraperResult, error)
}

func TestCreditLifecycleContracts(t *testing.T) {
	t.Run("real adapters with no evidence preserve durable credits", func(t *testing.T) {
		for _, tc := range []struct {
			register  func(scraperutil.ScraperRegistrar)
			html, url string
		}{
			{javbus.Register, `<html><head><title>ABC-123 Product - JavBus</title></head><body><div id="info"><p><span class="header">品番:</span> ABC-123</p></div></body></html>`, "https://www.javbus.com/ABC-123"},
			{javbus.Register, `<html><head><title>ABC-123 Product - JavBus</title></head><body><div id="star-div"><a href="/star/abc"><img title="出演者"></a><a href="/star/def"><img title="画像を拡大"></a></div></body></html>`, "https://www.javbus.com/ABC-123"},
			{mgstage.Register, `<html><head><title>Product</title></head><body><table><tr><th>品番：</th><td>ABC-123</td></tr></table></body></html>`, "https://www.mgstage.com/product/product_detail/ABC-123/"},
			{mgstage.Register, `<html><head><title>Product</title></head><body><table><tr><th>品番：</th><td>ABC-123</td></tr><tr><th>出演：</th><td>Actor Name</td></tr></table></body></html>`, "https://www.mgstage.com/product/product_detail/ABC-123/"},
		} {
			reg := &emptyCastRegistrar{}
			tc.register(reg)
			adapter, err := reg.reg.Constructor(scraperutil.ScraperDeps{Settings: models.ScraperSettings{Enabled: true}, GlobalProxy: &models.ProxyConfig{}})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, adapter.Close()) })
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tc.html))
			require.NoError(t, err)
			raw, err := adapter.(emptyCastHTMLParser).ParseHTML(doc, tc.url)
			require.NoError(t, err)
			require.Empty(t, raw.Actresses)

			f := newFixture(t)
			identity := models.Actress{DMMID: 329001, FirstName: "Canonical", Verified: true, Origin: database.ActressOriginUser}
			require.NoError(t, f.db.Create(&identity).Error)
			saved, err := f.movieRepo.Upsert(t.Context(), &models.Movie{ID: raw.ID, ContentID: raw.ContentID, Title: "Prior", Credits: []models.MovieCredit{{Origin: string(models.CreditOriginScrape), Source: raw.Source, CreditedName: "Reported", Scraped: models.Actress{DMMID: identity.DMMID, FirstName: "Reported"}}}})
			require.NoError(t, err)
			credit := saved.Credits[0]

			svc := database.NewCollisionService(f.db)
			open, err := svc.Collisions.ListOpenByMovie(t.Context(), raw.ContentID)
			require.NoError(t, err)
			_, err = svc.Resolve(t.Context(), open[0].ID, models.CollisionResolutionKeepIdentity, 0)
			require.NoError(t, err)
			before, err := f.movieRepo.FindByContentID(t.Context(), raw.ContentID)
			require.NoError(t, err)
			assert.True(t, before.Credits[0].DisplayForceCanonical)

			engine := f.withScraper(raw.Source, raw, nil).withPriority([]string{raw.Source}).build()
			fresh, err := engine.Scrape(t.Context(), ScrapeCmd{MovieID: raw.ID, ForceRefresh: true})
			require.NoError(t, err)
			persisted, err := f.movieRepo.Upsert(t.Context(), fresh.Movie)
			require.NoError(t, err)
			assert.True(t, fresh.Movie.SkipCreditReconcile)
			assert.Equal(t, credit.ID, persisted.Credits[0].ID)

			f.registry.RegisterInstance(&mockScraper{name: raw.Source, enabled: true, result: &models.ScraperResult{Source: raw.Source, ID: raw.ID, ContentID: raw.ContentID, Title: raw.Title, Actresses: []models.ActressInfo{{DMMID: identity.DMMID, FirstName: "Reported"}}}})
			fresh, err = engine.Scrape(t.Context(), ScrapeCmd{MovieID: raw.ID, ForceRefresh: true})
			require.NoError(t, err)
			persisted, err = f.movieRepo.Upsert(t.Context(), fresh.Movie)
			require.NoError(t, err)
			assert.Equal(t, credit.ID, persisted.Credits[0].ID)
		}
	})

	t.Run("nonempty reconcile, user empty cast, and zero effective evidence", func(t *testing.T) {
		f := newFixture(t)
		saved, err := f.movieRepo.Upsert(t.Context(), &models.Movie{ID: "P-329", ContentID: "P-329", Title: "Orig", Credits: []models.MovieCredit{
			{Origin: string(models.CreditOriginScrape), Source: "fixture", CreditedName: "Retained", Scraped: models.Actress{FirstName: "Retained"}},
			{Origin: string(models.CreditOriginScrape), Source: "fixture", CreditedName: "Obsolete", Scraped: models.Actress{FirstName: "Obsolete"}},
		}})
		require.NoError(t, err)
		fresh, err := f.withScraper("fixture", &models.ScraperResult{Source: "fixture", ID: "P-329", ContentID: "P-329", Title: "Upd", Actresses: []models.ActressInfo{{FirstName: "Retained"}}}, nil).withPriority([]string{"fixture"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "P-329", ForceRefresh: true})
		require.NoError(t, err)
		persisted, err := f.movieRepo.Upsert(t.Context(), fresh.Movie)
		require.NoError(t, err)
		require.Len(t, persisted.Credits, 1)

		edit := saved.Clone()
		edit.Credits = nil
		edit.Actresses = []models.Actress{}
		edit.SkipCreditReconcile = false
		suppressed, err := f.movieRepo.Upsert(t.Context(), edit)
		require.NoError(t, err)
		assert.True(t, suppressed.Credits[0].Suppressed)

		for _, tc := range []struct {
			mode models.UnknownActressMode
			raw  []models.ActressInfo
		}{
			{models.UnknownActressModeFallback, nil},
			{models.UnknownActressModeFallback, []models.ActressInfo{}},
			{models.UnknownActressModeSkip, []models.ActressInfo{{}}},
			{models.UnknownActressModeSkip, []models.ActressInfo{{FirstName: "Unknown"}}},
		} {
			f := newFixture(t)
			f.cfg.Metadata.NFO.Format.UnknownActressMode = tc.mode
			f.cfg.Metadata.NFO.Format.UnknownActressText = "Unknown"
			s0, err := f.movieRepo.Upsert(t.Context(), &models.Movie{ID: "EV-329", ContentID: "EV-329", Title: "Orig", Credits: []models.MovieCredit{{Origin: string(models.CreditOriginScrape), CreditedName: "Retained", Scraped: models.Actress{FirstName: "Retained"}}}})
			require.NoError(t, err)
			fr, err := f.withScraper("fixture", &models.ScraperResult{Source: "fixture", ID: "EV-329", ContentID: "EV-329", Title: "Ref", Actresses: tc.raw}, nil).withPriority([]string{"fixture"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "EV-329", ForceRefresh: true})
			require.NoError(t, err)
			p, err := f.movieRepo.Upsert(t.Context(), fr.Movie)
			require.NoError(t, err)
			assert.Equal(t, s0.Credits[0].ID, p.Credits[0].ID)
			assert.False(t, p.Credits[0].Suppressed)
		}
	})

	t.Run("override lifecycle, partial content ID, and partial actor provenance", func(t *testing.T) {
		overrideOn := true
		for _, enabled := range []bool{true, false} {
			f := newFixture(t)
			settings := &models.ScraperSettings{Enabled: true}
			if enabled {
				settings.ScrapeActress = &overrideOn
			}
			f.registry.RegisterInstance(&mockScraper{name: "ov", enabled: true, settings: settings, searchFn: func(_ context.Context, id string) (*models.ScraperResult, error) {
				res := &models.ScraperResult{Source: "ov", ID: id, ContentID: id, Title: "Override"}
				if settings.ShouldScrapeActress(false) {
					res.Actresses = []models.ActressInfo{{DMMID: 926001, FirstName: "Override", LastName: "Candidate"}}
				}
				return res, nil
			}})
			engine := f.withPriority([]string{"ov"}).build()
			engine.cfg.ScrapeActress = false
			if enabled {
				require.NoError(t, f.db.Create(&models.Actress{FirstName: "Override", LastName: "Candidate", Verified: true, Origin: database.ActressOriginUser}).Error)
				fresh, err := engine.Scrape(t.Context(), ScrapeCmd{MovieID: "OV-001", ForceRefresh: true})
				require.NoError(t, err)
				persisted, err := f.movieRepo.Upsert(t.Context(), fresh.Movie)
				require.NoError(t, err)
				var cand models.Actress
				require.NoError(t, f.db.First(&cand, persisted.Credits[0].ActressID).Error)
				assert.True(t, cand.AmbiguityQuarantined)
				cached, err := engine.Scrape(t.Context(), ScrapeCmd{MovieID: "OV-001"})
				require.NoError(t, err)
				assert.Equal(t, cand.ID, cached.Movie.Credits[0].ActressID)
			} else {
				res, err := engine.Scrape(t.Context(), ScrapeCmd{MovieID: "OV-EMPTY", ForceRefresh: true})
				require.NoError(t, err)
				assert.Empty(t, res.Movie.Credits)
				assert.True(t, res.Movie.SkipCreditReconcile)
			}
		}

		for _, tc := range []struct{ resolved, agg, want string }{{"resolved001", "", "resolved001"}, {"resolved001", "aggregate001", "aggregate001"}, {"ABC-001", "", ""}} {
			f := newFixture(t).withCachedMovie("ABC-001", "Persisted")
			raw := &models.ScraperResult{Source: "id-adapter", ID: "ABC-001", ContentID: "raw001", Title: "Raw"}
			f.registry.RegisterInstance(&cidResolverScraper{mockScraper: &mockScraper{name: "id-adapter", enabled: true, result: raw}, resolvedID: tc.resolved})
			res, err := New(f.registry, &partialIdentityAggregator{movie: &models.Movie{ID: "ABC-001", ContentID: tc.agg, Title: "Agg"}}, nil, f.movieRepo, &Config{ScrapersPriority: []string{"id-adapter"}}, nil).Scrape(t.Context(), ScrapeCmd{MovieID: "ABC-001", ForceRefresh: true, SelectedScrapers: []string{"id-adapter"}})
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.Movie.ContentID)
		}

		f := newFixture(t).withCachedMovie("ABC-001", "Persisted")
		partial := models.Actress{ThumbURL: "https://example.invalid/p.jpg"}
		partial.SetScrapeEvidence("id-adapter", models.ActressInfo{ThumbURL: partial.ThumbURL}, 0)
		neighbor := models.Actress{DMMID: 72, FirstName: "Known", LastName: "Neighbor"}
		neighbor.SetScrapeEvidence("id-adapter", models.ActressInfo{DMMID: 72, FirstName: "Known", LastName: "Neighbor"}, 0)
		agg := &partialIdentityAggregator{movie: &models.Movie{ID: "ABC-001", ContentID: "raw001", Title: "Agg", Actresses: []models.Actress{partial, neighbor}}}
		f.registry.RegisterInstance(&mockScraper{name: "id-adapter", enabled: true, result: &models.ScraperResult{Source: "id-adapter", ID: "ABC-001", ContentID: "raw001", Title: "Raw"}})
		engine := New(f.registry, agg, nil, f.movieRepo, &Config{ScrapersPriority: []string{"id-adapter"}}, nil)
		res, err := engine.Scrape(t.Context(), ScrapeCmd{MovieID: "ABC-001", ForceRefresh: true})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"dmmid:72": "id-adapter"}, res.ActressSources)
		agg.movie.Actresses[0].DMMID = 71
		res, err = engine.Scrape(t.Context(), ScrapeCmd{MovieID: "ABC-001", ForceRefresh: true})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"dmmid:71": "id-adapter", "dmmid:72": "id-adapter"}, res.ActressSources)
	})
}
