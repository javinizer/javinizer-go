package internal_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scanner"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestFullWorkflow(t *testing.T) {
	ctx, tmpDir := context.Background(), t.TempDir()
	sourceDir, destDir, dataDir := filepath.Join(tmpDir, "source"), filepath.Join(tmpDir, "dest"), filepath.Join(tmpDir, "data")
	for _, dir := range []string{sourceDir, destDir, dataDir} {
		require.NoError(t, os.MkdirAll(dir, 0755))
	}
	testFiles := map[string]string{
		"IPX-535.mp4": "test video content 1", "abc-123 sample.mkv": "test video content 2", "[ThirdParty] xyz-999 [1080p].mp4": "test video content 3",
	}
	for name, body := range testFiles {
		require.NoError(t, os.WriteFile(filepath.Join(sourceDir, name), []byte(body), 0644))
	}

	cfg := config.DefaultConfig(nil, nil)
	cfg.Server.Port, cfg.Scrapers.UserAgent, cfg.Scrapers.Priority = 8080, "Mozilla/5.0", []string{"r18dev", "dmm"}
	cfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": {Enabled: true}, "dmm": {Enabled: true}}
	cfg.Metadata.Priority.Priority = []string{"r18dev", "dmm"}
	cfg.Metadata.GenreReplacement.Enabled, cfg.Metadata.GenreReplacement.AutoAdd = true, true
	cfg.Metadata.IgnoreGenres = []string{"Sample", "Trailer"}
	cfg.Metadata.NFO.Format.FilenameTemplate, cfg.Metadata.NFO.Format.FirstNameOrder = "<ID>.nfo", true
	cfg.Metadata.NFO.Feature.IncludeFanart, cfg.Metadata.NFO.Feature.IncludeTrailer = true, true
	cfg.Matching.Extensions, cfg.Matching.ExcludePatterns = []string{".mp4", ".mkv", ".avi", ".mov"}, []string{"*-trailer.*", "*-sample.*"}
	cfg.Matching.RegexPattern = `(?i)([a-z]{2,10})-?(\d{2,5})`
	cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat, cfg.Output.Template.ActressDelimiter = "<ID> [<STUDIO>] - <TITLE> (<YEAR>)", "<ID>", ", "
	cfg.Output.Download.DownloadCover, cfg.Database.DSN, cfg.Logging.Level = true, filepath.Join(dataDir, "javinizer-test.db"), "info"

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(ctx))

	genreRepo := database.NewGenreReplacementRepository(db)
	require.NoError(t, genreRepo.Upsert(ctx, &models.GenreReplacement{Original: "Blow", Replacement: "Blowjob"}))
	require.NoError(t, genreRepo.Upsert(ctx, &models.GenreReplacement{Original: "3P", Replacement: "Threesome"}))

	osFs := afero.NewOsFs()
	scnr := scanner.NewScanner(osFs, &scanner.Config{Extensions: cfg.Matching.Extensions, MinSizeMB: cfg.Matching.MinSizeMB, ExcludePatterns: cfg.Matching.ExcludePatterns})
	scanRes, err := scnr.Scan(sourceDir)
	require.NoError(t, err)
	assert.Len(t, scanRes.Files, 3)

	mtchr, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: cfg.Matching.RegexEnabled, RegexPattern: cfg.Matching.RegexPattern})
	require.NoError(t, err)
	var matches []matcher.MatchResult
	for _, file := range scanRes.Files {
		if m := mtchr.MatchFile(file); m != nil {
			matches = append(matches, *m)
		}
	}
	assert.Len(t, matches, 3)

	aggCfg := aggregator.ConfigFromAppConfig(cfg)
	agg := aggregator.New(aggCfg,
		aggregator.NewGenreProcessor(aggCfg.Metadata, database.NewGenreReplacementRepository(db)),
		aggregator.NewWordProcessor(aggCfg.Metadata, database.NewWordReplacementRepository(db)),
		aggregator.NewAliasResolver(aggCfg.Metadata, database.NewActressAliasRepository(db)),
	)

	movies := make(map[string]*models.Movie)
	nfoGen := nfo.NewGenerator(osFs, &nfo.Config{
		FirstNameOrder: true, UnknownActressText: cfg.Metadata.NFO.Format.UnknownActressText,
		FilenameTemplate: "<ID>.nfo", IncludeFanart: true, IncludeTrailer: true, RatingSource: "themoviedb",
	})
	tmplEngine := template.NewEngine()
	for id, results := range createMockScraperResults() {
		movie, _, err := agg.Aggregate(results)
		require.NoError(t, err)
		movies[id] = movie
		for _, g := range movie.Genres {
			assert.NotContains(t, []string{"Blow", "3P"}, g.Name)
		}
		require.NoError(t, nfoGen.Generate(ctx, movie, tmpDir, "", "", nil))
		nfoData, err := os.ReadFile(filepath.Join(tmpDir, id+".nfo"))
		require.NoError(t, err)
		for _, field := range []string{"<title>", "<plot>", "<actor>", "<genre>", "<studio>"} {
			assert.Contains(t, string(nfoData), field)
		}
		tctx := template.NewContextFromMovie(movie)
		folderName, err := tmplEngine.Execute(cfg.Output.Template.FolderFormat, tctx)
		require.NoError(t, err)
		assert.Contains(t, folderName, id)
		_, err = tmplEngine.Execute(cfg.Output.Template.FileFormat, tctx)
		require.NoError(t, err)
	}

	nfoName := nfo.NFONameConfigFromAppConfig(cfg)
	org := organizer.NewOrganizer(osFs, organizer.ConfigFromAppConfig(cfg, nfoName), nil, nil)
	for _, match := range matches {
		fmi := models.FileMatchInfo{
			Path: match.File.Path, Name: match.File.Name, Extension: match.File.Extension,
			MovieID: match.ID, IsMultiPart: match.IsMultiPart, PartNumber: match.PartNumber, PartSuffix: match.PartSuffix,
		}
		dryRes, err := org.Organize(ctx, organizer.OrganizeCmd{Match: fmi, Movie: movies[match.ID], DestDir: destDir, DryRun: true, MoveFiles: true})
		require.NoError(t, err)
		assert.False(t, dryRes.Moved)
		assert.FileExists(t, fmi.Path)

		res, err := org.Organize(ctx, organizer.OrganizeCmd{Match: fmi, Movie: movies[match.ID], DestDir: destDir, MoveFiles: true})
		require.NoError(t, err)
		assert.True(t, res.Moved)
		assert.NoFileExists(t, fmi.Path)
		content, err := os.ReadFile(res.NewPath)
		require.NoError(t, err)
		assert.Equal(t, testFiles[fmi.Name], string(content))
	}

	_ = downloader.NewDownloader(http.DefaultClient, osFs, downloader.ConfigFromAppConfig(cfg, nfoName), nil)
	movieRepo := database.NewMovieRepository(db)
	for _, movie := range movies {
		require.NoError(t, movieRepo.Create(ctx, movie))
		got, err := movieRepo.FindByID(ctx, movie.ID)
		require.NoError(t, err)
		assert.Equal(t, [2]string{movie.ID, movie.Title}, [2]string{got.ID, got.Title})
	}
	srcRes, _ := scnr.Scan(sourceDir)
	assert.Empty(t, srcRes.Files)
	dstRes, _ := scnr.Scan(destDir)
	assert.Len(t, dstRes.Files, 3)
}

func createMockScraperResults() map[string][]*models.ScraperResult {
	d := func(y int, m time.Month, day int) *time.Time {
		t := time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
		return &t
	}
	return map[string][]*models.ScraperResult{
		"IPX-535": {
			{
				Source: "r18dev", SourceURL: "https://r18.dev/videos/vod/movies/detail/-/id=ipx00535/", ID: "IPX-535", ContentID: "ipx00535",
				Title: "Beautiful Day With Momo", Description: "A beautiful day with Momo Sakura", ReleaseDate: d(2020, 9, 13), Runtime: 120,
				Maker: "IdeaPocket", Label: "Tissue", CoverURL: "https://example.com/cover.jpg", TrailerURL: "https://example.com/trailer.mp4", Language: "en",
				Actresses: []models.ActressInfo{{FirstName: "Momo", LastName: "Sakura", JapaneseName: "桜空もも", ThumbURL: "https://example.com/momo.jpg"}},
				Genres:    []string{"Drama", "Blow", "Beautiful Girl"}, ScreenshotURL: []string{"https://example.com/shot1.jpg", "https://example.com/shot2.jpg"},
				Rating: &models.Rating{Score: 4.5, Votes: 100},
			},
			{
				Source: "dmm", SourceURL: "https://dmm.co.jp/ipx00535/", ID: "IPX-535", ContentID: "ipx00535",
				Title: "もも先輩と過ごす最高の一日", Description: "桜空ももと過ごす素敵な一日", ReleaseDate: d(2020, 9, 13), Runtime: 120,
				Maker: "アイデアポケット", Label: "ティッシュ", Language: "ja",
				Actresses: []models.ActressInfo{{FirstName: "Momo", LastName: "Sakura", JapaneseName: "桜空もも"}},
				Genres:    []string{"ドラマ", "フェラ", "美少女"}, Rating: &models.Rating{Score: 4.6, Votes: 250},
			},
		},
		"ABC-123": {{
			Source: "r18dev", SourceURL: "https://r18.dev/videos/vod/movies/detail/-/id=abc00123/", ID: "ABC-123", ContentID: "abc00123",
			Title: "Summer Adventure", Description: "An exciting summer adventure", ReleaseDate: d(2021, 5, 20), Runtime: 150,
			Maker: "TestStudio", Label: "Premium", CoverURL: "https://example.com/abc-cover.jpg", Language: "en",
			Actresses: []models.ActressInfo{{FirstName: "Yua", LastName: "Mikami", JapaneseName: "三上悠亜"}}, Genres: []string{"3P", "Drama", "Beautiful Girl"},
		}},
		"XYZ-999": {{
			Source: "r18dev", SourceURL: "https://r18.dev/videos/vod/movies/detail/-/id=xyz00999/", ID: "XYZ-999", ContentID: "xyz00999",
			Title: "Winter Romance", Description: "A romantic winter story", ReleaseDate: d(2022, 3, 15), Runtime: 135,
			Maker: "WinterStudios", Label: "Special", CoverURL: "https://example.com/xyz-cover.jpg", Language: "en",
			Actresses: []models.ActressInfo{{FirstName: "Aika", LastName: "Yumeno", JapaneseName: "夢乃あいか"}}, Genres: []string{"Romance", "Drama"},
		}},
	}
}
