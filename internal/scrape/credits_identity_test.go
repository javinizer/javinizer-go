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
	now := time.Now()
	assert.True(t, ScraperResultFromCachedMovie(nil) == nil && ScraperResultFromCachedMovie(&models.Movie{RatingScore: 7}).Rating.Score == 7 && genreNamesFromModel(nil) == nil)
	assert.Equal(t, []string{"A", "B"}, genreNamesFromModel([]models.Genre{{Name: "A"}, {Name: "B"}}))
	assert.True(t, buildFieldSourcesFromCachedMovie(nil) == nil && buildFieldSourcesFromCachedMovie(&models.Movie{}) == nil)
	fs := buildFieldSourcesFromCachedMovie(&models.Movie{
		ID: "M", ContentID: "c", Title: "T", DisplayTitle: "D", OriginalTitle: "O", Description: "De",
		Director: "Di", Maker: "Mk", Label: "L", Series: "S", TrailerURL: "tr", Runtime: 90,
		RatingScore: 8, RatingVotes: 5, ReleaseDate: &now, SourceName: "src1",
		Poster:    models.PosterState{PosterURL: "p", CoverURL: "c", ShouldCropPoster: true},
		Actresses: []models.Actress{{DMMID: 1}}, Genres: []models.Genre{{Name: "G"}}, Screenshots: []string{"s"},
	})
	assert.Equal(t, []string{"src1", "src1"}, []string{fs["should_crop_poster"], fs["release_date"]})
	assert.True(t, buildActressSourcesFromCachedMovie(&models.Movie{SourceName: "dmm", Actresses: []models.Actress{{}}}) == nil && buildActressSourcesFromCachedMovie(&models.Movie{Actresses: []models.Actress{{DMMID: 7}}})["dmmid:7"] == "scraper")
	assert.True(t, buildActressSourcesFromScrapeResults([]*models.ScraperResult{{Source: ""}, {Source: "  "}}, nil, nil, []models.Actress{{DMMID: 1}}) == nil && buildActressSourcesFromScrapeResults([]*models.ScraperResult{nil, {Source: "s1"}}, nil, nil, []models.Actress{{DMMID: 1}}) == nil)

	actresses := []models.Actress{{FirstName: "Yui", LastName: "Hatano"}}
	results := []*models.ScraperResult{{Source: "first", Actresses: []models.ActressInfo{{FirstName: "Hatano", LastName: "Yui"}}}, {Source: "second", Actresses: []models.ActressInfo{{FirstName: "Yui", LastName: "Hatano"}}}}
	assert.Equal(t, []string{"first", "second"}, []string{buildActressSourcesFromScrapeResults(results, nil, nil, actresses)["name:yui hatano"], buildActressSourcesFromScrapeResults(results, nil, []string{"second", "first"}, actresses)["name:yui hatano"]})
	assert.True(t, enrichActressesFromDB(t.Context(), nil, nil, &Config{ActressDBEnabled: false}) == 0 && enrichActressesFromDB(t.Context(), nil, &mockActressRepo{}, &Config{ActressDBEnabled: true}) == 0)
	assert.True(t, enrichActressesFromDB(t.Context(), &models.Movie{Actresses: []models.Actress{{DMMID: 1}}}, &mockActressRepo{byDMMIDErr: errors.New("db")}, &Config{ActressDBEnabled: true}) == 0 && enrichActressesFromDB(t.Context(), &models.Movie{Actresses: []models.Actress{{DMMID: 11}}}, &mockActressRepo{byDMMID: &models.Actress{DMMID: 11}}, &Config{ActressDBEnabled: true}) == 0)
	_, e1 := lookupActress(t.Context(), &mockActressRepo{byDMMIDErr: database.ErrNotFound, byJPErr: errors.New("timeout")}, &models.Actress{JapaneseName: "テスト"})
	_, e2 := lookupActress(t.Context(), &mockActressRepo{byFirstLastErr: errors.New("timeout")}, &models.Actress{FirstName: "A", LastName: "B"})
	assert.True(t, errors.Is(e1, database.ErrNotFound) && errors.Is(e2, database.ErrNotFound))

	f := newFixture(t)
	require.NoError(t, database.NewActressRepository(f.db).Create(t.Context(), &models.Actress{DMMID: 100, JapaneseName: "Test Actress", FirstName: "Test", LastName: "Actress", ThumbURL: "https://example.com/t.jpg", Verified: true}))
	res, err := f.withScraper("mock", &models.ScraperResult{ID: "TEST-001", Title: "T", Actresses: []models.ActressInfo{{DMMID: 100, JapaneseName: "Test Actress"}}}, nil).build().Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-001"})
	require.True(t, err == nil && res.Movie.Actresses[0].ThumbURL == "https://example.com/t.jpg")

	f2 := newFixture(t)
	movie := &models.Movie{ContentID: "cache-sparse", ID: "CACHE-SPARSE", Title: "Cached", SourceName: "reported", Credits: []models.MovieCredit{{CreditedName: "報告名", CreditedJapaneseName: "報告名", Source: "reported", Origin: string(models.CreditOriginScrape), Scraped: models.Actress{JapaneseName: "報告名"}}}}
	saved, err := f2.movieRepo.Upsert(t.Context(), movie)
	require.NoError(t, err)
	verified := models.Actress{DMMID: 927031, JapaneseName: "報告名", FirstName: "Catalog", LastName: "Name", ThumbURL: "https://example.test/c.jpg", Verified: true, Origin: database.ActressOriginUser}
	require.NoError(t, database.NewActressRepository(f2.db).Create(t.Context(), &verified))
	before, err := f2.movieRepo.FindByID(t.Context(), movie.ID)
	require.NoError(t, err)
	f2.cfg.Metadata.ActressDatabase.Enabled = true
	res, err = f2.build().Scrape(t.Context(), ScrapeCmd{MovieID: movie.ID})
	require.True(t, err == nil && res.Cached && res.Movie.Actresses[0].ID == saved.Credits[0].ActressID && res.Movie.Actresses[0].DMMID == 0 && res.Movie.Actresses[0].ThumbURL == verified.ThumbURL)
	assert.Equal(t, before.Credits, res.Movie.Credits)
}

func TestBuildCreditsAndCompaction(t *testing.T) {
	BuildCreditsFromScrape(nil, nil, nil)
	empty := &models.Movie{}
	BuildCreditsFromScrape(empty, nil, nil)
	assert.True(t, empty.Credits != nil && infoFullName(models.ActressInfo{LastName: "  Aoi  "}) == "Aoi")

	movie := &models.Movie{Actresses: []models.Actress{{}, {DMMID: 7, FirstName: "Canonical", ThumbURL: "c.jpg"}, {DMMID: 7, FirstName: "Dup"}}}
	BuildCreditsFromScrape(movie, map[string]string{"dmmid:7": " source "}, []*models.ScraperResult{nil, {Source: "   "}, {Source: " source ", Actresses: []models.ActressInfo{{DMMID: 7, FirstName: "Reported", ThumbURL: "r.jpg"}}}})
	require.True(t, len(movie.Credits) == 1 && movie.Credits[0].CreditedName == "Reported" && movie.Credits[0].ReportedThumbURL == "r.jpg")

	AttachCreditPolicy(nil, &Config{})
	AttachCreditPolicy(&models.Movie{}, nil)
	pol := &models.Movie{}
	AttachCreditPolicy(pol, &Config{CollisionPolicy: "trusted_sources", TrustedCollisionSources: []string{"dmm"}})
	assert.Equal(t, "trusted_sources", pol.CreditPolicy)

	high, low := models.Actress{DMMID: 77, FirstName: "Canonical"}, models.Actress{DMMID: 77, FirstName: "Canonical"}
	high.SetScrapeEvidence("high", models.ActressInfo{FirstName: "Reported", JapaneseName: "報告", ThumbURL: "high.jpg"}, 0)
	low.SetScrapeEvidence("low", models.ActressInfo{FirstName: "Other", ThumbURL: "low.jpg"}, 1)
	for _, actors := range [][]models.Actress{{low, high}, {high, low}, {{DMMID: 77, FirstName: "Canonical"}, high}} {
		require.Equal(t, "high", buildActressSourcesFromScrapeResults([]*models.ScraperResult{{Source: "high"}, {Source: "low"}}, nil, nil, actors)["dmmid:77"])
		m := &models.Movie{Actresses: actors}
		BuildCreditsFromScrape(m, nil, nil)
		require.True(t, len(m.Credits) == 1 && m.Credits[0].Source == "high")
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
	pp := postProcessScraped(t.Context(), cm, []*models.ScraperResult{{Source: "rich", Actresses: []models.ActressInfo{{DMMID: 983031, FirstName: "Alpha", ThumbURL: "rich.jpg"}}}}, nil, &Config{TranslationEnabled: true}, tr, nil, ScrapeCmd{MovieID: cm.ID}, time.Now())
	saved, err := database.NewMovieRepository(db).UpsertWithTranslations(t.Context(), pp.Movie, nil, pp.TranslationOutput.ActressTranslations)
	require.NoError(t, err)
	gotTr, err := db.Repositories().ActressTranslationRepo.FindByActressAndLanguage(t.Context(), saved.Credits[0].ActressID, "en")
	require.True(t, err == nil && gotTr.DisplayName == "Alpha EN")
}

func seedVerifiedActors(t *testing.T, f *testFixture, extra ...models.Actress) []models.Actress {
	t.Helper()
	f.cfg.Scrapers.Priority = nil
	actors := append([]models.Actress{
		{DMMID: 1109243, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ", ThumbURL: "https://example.invalid/nagisa.jpg"},
		{DMMID: 1034095, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月渚", ThumbURL: "https://example.invalid/other.jpg"},
	}, extra...)
	for i := range actors {
		actors[i].Verified, actors[i].Origin = true, database.ActressOriginUser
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
	for _, bothNative := range []bool{false, true} {
		f := newFixture(t)
		f.cfg.Metadata.ActressDatabase.Enabled = true
		actors := seedVerifiedActors(t, f, models.Actress{DMMID: 1068778, JapaneseName: "真白美生"})
		native, wantIDs := []models.ActressInfo{{JapaneseName: actors[0].JapaneseName}}, []uint{actors[2].ID, actors[0].ID}
		if bothNative {
			native, wantIDs = append(native, models.ActressInfo{JapaneseName: actors[1].JapaneseName}), []uint{actors[0].ID, actors[1].ID}
		} else {
			f.withScraper("dmm", &models.ScraperResult{Source: "dmm", Language: "ja", ID: "HMN-065", ContentID: "hmn00065", Title: "Fixture", Actresses: []models.ActressInfo{{DMMID: actors[2].DMMID, JapaneseName: actors[2].JapaneseName}}}, nil)
		}
		raw := &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "HMN-065", ContentID: "hmn00065", Title: "Fixture", Actresses: native}
		orig := raw.Clone()
		s := f.withScraper("javlibrary", raw, nil).build()
		s.cfg.CollisionPolicy = "auto_keep"
		upserter := database.NewMovieUpserter(database.NewMovieRepository(f.db))
		var saved *models.Movie
		for range 2 {
			res, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "HMN-065", ForceRefresh: true})
			require.True(t, err == nil)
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
		rawJSON, _ := json.Marshal(saved)
		var replay models.Movie
		require.NoError(t, json.Unmarshal(rawJSON, &replay))
		replay.SkipCreditReconcile, replay.CreditPolicy = false, "auto_keep"
		replayed, err := upserter.Upsert(t.Context(), &replay)
		require.NoError(t, err)
		require.ElementsMatch(t, wantIDs, []uint{replayed.Credits[0].ActressID, replayed.Credits[1].ActressID})
		requireOpenIdentityCollisions(t, f, 0)
	}

	for _, tc := range []struct {
		info             models.ActressInfo
		dupJP, aliasConf bool
	}{
		{models.ActressInfo{FirstName: "Nagisa", LastName: "Hazuki"}, false, false},
		{models.ActressInfo{FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ"}, false, false},
		{models.ActressInfo{JapaneseName: "葉月なぎさ"}, true, false},
		{models.ActressInfo{JapaneseName: "葉月なぎさ"}, false, true},
	} {
		f := newFixture(t)
		f.cfg.Metadata.ActressDatabase.Enabled, f.cfg.Metadata.ActressDatabase.ConvertAlias, f.cfg.Scrapers.Priority = true, false, nil
		actors := []models.Actress{
			{DMMID: 1109243, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月なぎさ", Verified: true, Origin: database.ActressOriginUser},
			{DMMID: 1034095, FirstName: "Nagisa", LastName: "Hazuki", JapaneseName: "葉月渚", Verified: true, Origin: database.ActressOriginUser},
		}
		if tc.dupJP {
			actors[1].JapaneseName, actors[1].FirstName = actors[0].JapaneseName, "Different"
		}
		for i := range actors {
			require.NoError(t, f.db.Create(&actors[i]).Error)
		}
		if tc.aliasConf {
			require.NoError(t, f.db.Create(&models.ActressAlias{AliasName: actors[0].JapaneseName, CanonicalName: actors[1].JapaneseName}).Error)
		}
		s := f.withScraper("javlibrary", &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "TEST-555", ContentID: "test555", Title: "F", Actresses: []models.ActressInfo{tc.info}}, nil).build()
		s.cfg.CollisionPolicy = "auto_keep"
		res, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
		require.NoError(t, err)
		saved, err := database.NewMovieUpserter(database.NewMovieRepository(f.db)).Upsert(t.Context(), res.Movie)
		require.True(t, err == nil && !saved.Credits[0].Actress.Verified)
		requireOpenIdentityCollisions(t, f, 1)
	}

	f := newFixture(t)
	f.cfg.Metadata.ActressDatabase.Enabled = true
	actors := seedVerifiedActors(t, f)
	s := f.withScraper("javlibrary", &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "TEST-555", ContentID: "test555", Title: "F", Actresses: []models.ActressInfo{{JapaneseName: actors[0].JapaneseName}}}, nil).build()
	s.cfg.CollisionPolicy = "auto_keep"
	up := database.NewMovieUpserter(database.NewMovieRepository(f.db))
	res, err := s.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
	require.NoError(t, err)
	data, _ := json.Marshal(res.Movie)
	var rt models.Movie
	require.NoError(t, json.Unmarshal(data, &rt))
	rt.CreditPolicy = "auto_keep"
	saved, err := up.Upsert(t.Context(), &rt)
	require.True(t, err == nil && saved.Credits[0].ActressID == actors[0].ID)

	mv := &models.Movie{ID: "TEST-556", ContentID: "test556", Title: "F", Actresses: []models.Actress{{DMMID: actors[0].DMMID, JapaneseName: "同名"}, {DMMID: actors[1].DMMID, JapaneseName: "同名"}}}
	pp := postProcessScraped(t.Context(), mv, []*models.ScraperResult{{Source: "dmm", Actresses: []models.ActressInfo{{DMMID: actors[0].DMMID, JapaneseName: "同名"}, {DMMID: actors[1].DMMID, JapaneseName: "同名"}}}}, nil, &Config{ActressDBEnabled: true, CollisionPolicy: "auto_keep"}, nil, database.NewActressRepository(f.db), ScrapeCmd{MovieID: "TEST-556"}, time.Now())
	saved2, err := up.Upsert(t.Context(), pp.Movie)
	require.NoError(t, err)
	require.ElementsMatch(t, []uint{actors[0].ID, actors[1].ID}, []uint{saved2.Credits[0].ActressID, saved2.Credits[1].ActressID})

	f2 := newFixture(t)
	f2.cfg.Metadata.ActressDatabase.Enabled = true
	a2 := seedVerifiedActors(t, f2)
	s2 := f2.withScraper("javlibrary", &models.ScraperResult{Source: "javlibrary", Language: "ja", ID: "TEST-555", ContentID: "test555", Title: "F", Actresses: []models.ActressInfo{{JapaneseName: a2[0].JapaneseName}}}, nil).build()
	s2.cfg.CollisionPolicy = "auto_keep"
	up2 := database.NewMovieUpserter(database.NewMovieRepository(f2.db))
	old, err := s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
	require.NoError(t, err)
	old.Movie.Credits[0].Scraped.FirstName, old.Movie.Credits[0].Scraped.LastName = a2[0].FirstName, a2[0].LastName
	prev, err := up2.Upsert(t.Context(), old.Movie)
	require.NoError(t, err)
	ref, err := s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
	require.NoError(t, err)
	blocked, err := up2.Upsert(t.Context(), ref.Movie)
	require.NoError(t, err)
	require.ElementsMatch(t, []uint{prev.Credits[0].ActressID, a2[0].ID}, []uint{blocked.Credits[0].ActressID, blocked.Credits[1].ActressID})
	var col models.CreditCollision
	require.NoError(t, f2.db.Where("field = ? AND status = ?", models.CreditFieldIdentityLink, models.CollisionStatusOpen).First(&col).Error)
	counts, err := database.NewCreditCollisionRepository(f2.db).CountOpenByMovieBatch(t.Context(), []string{blocked.ContentID})
	require.True(t, err == nil && counts[blocked.ContentID] == 1)
	_, err = database.NewCollisionService(f2.db).Resolve(t.Context(), col.ID, models.CollisionResolutionReassign, a2[0].ID)
	require.NoError(t, err)
	finalRes, err := s2.Scrape(t.Context(), ScrapeCmd{MovieID: "TEST-555", ForceRefresh: true})
	require.NoError(t, err)
	finalSaved, err := up2.Upsert(t.Context(), finalRes.Movie)
	require.True(t, err == nil && len(finalSaved.Credits) == 1 && finalSaved.Credits[0].ActressID == a2[0].ID)
}

type emptyCastRegistrar struct {
	reg scraperutil.ScraperRegistration
}

func (r *emptyCastRegistrar) Register(reg scraperutil.ScraperRegistration) { r.reg = reg }

type emptyCastHTMLParser interface {
	ParseHTML(*goquery.Document, string) (*models.ScraperResult, error)
}

func TestCreditLifecycleContracts(t *testing.T) {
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
		require.True(t, err == nil && len(raw.Actresses) == 0)

		f := newFixture(t)
		identity := models.Actress{DMMID: 329001, FirstName: "Canonical", Verified: true, Origin: database.ActressOriginUser}
		require.NoError(t, f.db.Create(&identity).Error)
		saved, err := f.movieRepo.Upsert(t.Context(), &models.Movie{ID: raw.ID, ContentID: raw.ContentID, Title: "Prior", Credits: []models.MovieCredit{{Origin: string(models.CreditOriginScrape), Source: raw.Source, CreditedName: "Reported", Scraped: models.Actress{DMMID: identity.DMMID, FirstName: "Reported"}}}})
		require.NoError(t, err)
		svc := database.NewCollisionService(f.db)
		open, err := svc.Collisions.ListOpenByMovie(t.Context(), raw.ContentID)
		require.NoError(t, err)
		_, err = svc.Resolve(t.Context(), open[0].ID, models.CollisionResolutionKeepIdentity, 0)
		require.NoError(t, err)
		before, err := f.movieRepo.FindByContentID(t.Context(), raw.ContentID)
		require.True(t, err == nil && before.Credits[0].DisplayForceCanonical)

		engine := f.withScraper(raw.Source, raw, nil).withPriority([]string{raw.Source}).build()
		fresh, err := engine.Scrape(t.Context(), ScrapeCmd{MovieID: raw.ID, ForceRefresh: true})
		require.NoError(t, err)
		persisted, err := f.movieRepo.Upsert(t.Context(), fresh.Movie)
		require.True(t, err == nil && fresh.Movie.SkipCreditReconcile && persisted.Credits[0].ID == saved.Credits[0].ID)

		f.registry.RegisterInstance(&mockScraper{name: raw.Source, enabled: true, result: &models.ScraperResult{Source: raw.Source, ID: raw.ID, ContentID: raw.ContentID, Title: raw.Title, Actresses: []models.ActressInfo{{DMMID: identity.DMMID, FirstName: "Reported"}}}})
		fresh, err = engine.Scrape(t.Context(), ScrapeCmd{MovieID: raw.ID, ForceRefresh: true})
		require.NoError(t, err)
		persisted, err = f.movieRepo.Upsert(t.Context(), fresh.Movie)
		require.True(t, err == nil && persisted.Credits[0].ID == saved.Credits[0].ID)
	}

	f := newFixture(t)
	saved, err := f.movieRepo.Upsert(t.Context(), &models.Movie{ID: "P-329", ContentID: "P-329", Title: "Orig", Credits: []models.MovieCredit{
		{Origin: string(models.CreditOriginScrape), Source: "fixture", CreditedName: "Retained", Scraped: models.Actress{FirstName: "Retained"}},
		{Origin: string(models.CreditOriginScrape), Source: "fixture", CreditedName: "Obsolete", Scraped: models.Actress{FirstName: "Obsolete"}},
	}})
	require.NoError(t, err)
	fresh, err := f.withScraper("fixture", &models.ScraperResult{Source: "fixture", ID: "P-329", ContentID: "P-329", Title: "Upd", Actresses: []models.ActressInfo{{FirstName: "Retained"}}}, nil).withPriority([]string{"fixture"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "P-329", ForceRefresh: true})
	require.NoError(t, err)
	persisted, err := f.movieRepo.Upsert(t.Context(), fresh.Movie)
	require.True(t, err == nil && len(persisted.Credits) == 1)

	edit := saved.Clone()
	edit.Credits, edit.Actresses, edit.SkipCreditReconcile = nil, []models.Actress{}, false
	suppressed, err := f.movieRepo.Upsert(t.Context(), edit)
	require.True(t, err == nil && suppressed.Credits[0].Suppressed)

	for _, tc := range []struct {
		mode models.UnknownActressMode
		raw  []models.ActressInfo
	}{
		{models.UnknownActressModeFallback, nil}, {models.UnknownActressModeFallback, []models.ActressInfo{}},
		{models.UnknownActressModeSkip, []models.ActressInfo{{}}}, {models.UnknownActressModeSkip, []models.ActressInfo{{FirstName: "Unknown"}}},
	} {
		fx := newFixture(t)
		fx.cfg.Metadata.NFO.Format.UnknownActressMode, fx.cfg.Metadata.NFO.Format.UnknownActressText = tc.mode, "Unknown"
		s0, err := fx.movieRepo.Upsert(t.Context(), &models.Movie{ID: "EV-329", ContentID: "EV-329", Title: "Orig", Credits: []models.MovieCredit{{Origin: string(models.CreditOriginScrape), CreditedName: "Retained", Scraped: models.Actress{FirstName: "Retained"}}}})
		require.NoError(t, err)
		fr, err := fx.withScraper("fixture", &models.ScraperResult{Source: "fixture", ID: "EV-329", ContentID: "EV-329", Title: "Ref", Actresses: tc.raw}, nil).withPriority([]string{"fixture"}).build().Scrape(t.Context(), ScrapeCmd{MovieID: "EV-329", ForceRefresh: true})
		require.NoError(t, err)
		p, err := fx.movieRepo.Upsert(t.Context(), fr.Movie)
		require.True(t, err == nil && p.Credits[0].ID == s0.Credits[0].ID && !p.Credits[0].Suppressed)
	}

	ovOn := true
	for _, enabled := range []bool{true, false} {
		fx := newFixture(t)
		st := &models.ScraperSettings{Enabled: true}
		if enabled {
			st.ScrapeActress = &ovOn
		}
		fx.registry.RegisterInstance(&mockScraper{name: "ov", enabled: true, settings: st, searchFn: func(_ context.Context, id string) (*models.ScraperResult, error) {
			r := &models.ScraperResult{Source: "ov", ID: id, ContentID: id, Title: "Override"}
			if st.ShouldScrapeActress(false) {
				r.Actresses = []models.ActressInfo{{DMMID: 926001, FirstName: "Override", LastName: "Candidate"}}
			}
			return r, nil
		}})
		eng := fx.withPriority([]string{"ov"}).build()
		eng.cfg.ScrapeActress = false
		if enabled {
			require.NoError(t, fx.db.Create(&models.Actress{FirstName: "Override", LastName: "Candidate", Verified: true, Origin: database.ActressOriginUser}).Error)
			fr, err := eng.Scrape(t.Context(), ScrapeCmd{MovieID: "OV-001", ForceRefresh: true})
			require.NoError(t, err)
			per, err := fx.movieRepo.Upsert(t.Context(), fr.Movie)
			require.NoError(t, err)
			var cand models.Actress
			require.NoError(t, fx.db.First(&cand, per.Credits[0].ActressID).Error)
			cached, err := eng.Scrape(t.Context(), ScrapeCmd{MovieID: "OV-001"})
			require.True(t, err == nil && cand.AmbiguityQuarantined && cached.Movie.Credits[0].ActressID == cand.ID)
		} else {
			r, err := eng.Scrape(t.Context(), ScrapeCmd{MovieID: "OV-EMPTY", ForceRefresh: true})
			require.True(t, err == nil && len(r.Movie.Credits) == 0 && r.Movie.SkipCreditReconcile)
		}
	}

	for _, tc := range [][3]string{{"resolved001", "", "resolved001"}, {"resolved001", "aggregate001", "aggregate001"}, {"ABC-001", "", ""}} {
		fx := newFixture(t).withCachedMovie("ABC-001", "Persisted")
		fx.registry.RegisterInstance(&cidResolverScraper{mockScraper: &mockScraper{name: "id-adapter", enabled: true, result: &models.ScraperResult{Source: "id-adapter", ID: "ABC-001", ContentID: "raw001", Title: "Raw"}}, resolvedID: tc[0]})
		r, err := New(fx.registry, &partialIdentityAggregator{&models.Movie{ID: "ABC-001", ContentID: tc[1], Title: "Agg"}}, nil, fx.movieRepo, &Config{ScrapersPriority: []string{"id-adapter"}}, nil).Scrape(t.Context(), ScrapeCmd{MovieID: "ABC-001", ForceRefresh: true, SelectedScrapers: []string{"id-adapter"}})
		require.True(t, err == nil && r.Movie.ContentID == tc[2])
	}

	fx := newFixture(t).withCachedMovie("ABC-001", "Persisted")
	partial, neighbor := models.Actress{ThumbURL: "https://example.invalid/p.jpg"}, models.Actress{DMMID: 72, FirstName: "Known", LastName: "Neighbor"}
	partial.SetScrapeEvidence("id-adapter", models.ActressInfo{ThumbURL: partial.ThumbURL}, 0)
	neighbor.SetScrapeEvidence("id-adapter", models.ActressInfo{DMMID: 72, FirstName: "Known", LastName: "Neighbor"}, 0)
	agg := &partialIdentityAggregator{&models.Movie{ID: "ABC-001", ContentID: "raw001", Title: "Agg", Actresses: []models.Actress{partial, neighbor}}}
	fx.registry.RegisterInstance(&mockScraper{name: "id-adapter", enabled: true, result: &models.ScraperResult{Source: "id-adapter", ID: "ABC-001", ContentID: "raw001", Title: "Raw"}})
	eng := New(fx.registry, agg, nil, fx.movieRepo, &Config{ScrapersPriority: []string{"id-adapter"}}, nil)
	r, err := eng.Scrape(t.Context(), ScrapeCmd{MovieID: "ABC-001", ForceRefresh: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"dmmid:72": "id-adapter"}, r.ActressSources)
	agg.movie.Actresses[0].DMMID = 71
	r, err = eng.Scrape(t.Context(), ScrapeCmd{MovieID: "ABC-001", ForceRefresh: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"dmmid:71": "id-adapter", "dmmid:72": "id-adapter"}, r.ActressSources)
}
