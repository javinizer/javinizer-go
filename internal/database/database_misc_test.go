package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/javinizer/javinizer-go/internal/config"
	dbmigrations "github.com/javinizer/javinizer-go/internal/database/migrations"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	gooselock "github.com/pressly/goose/v3/lock"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestDatabaseCoreHelpersAndIndexes(t *testing.T) {
	t.Run("parseLogLevel", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want logger.LogLevel
		}{
			{"silent", logger.Silent}, {"info", logger.Info}, {"warn", logger.Warn}, {"error", logger.Error},
			{"", logger.Silent}, {"Info", logger.Info}, {"WARN", logger.Warn}, {"  info", logger.Info},
			{"warn  ", logger.Warn}, {"  error  ", logger.Error}, {"invalid", logger.Silent},
		} {
			assert.Equal(t, tc.want, parseLogLevel(tc.in), tc.in)
		}
	})
	t.Run("ConfigFromAppConfig and isLocked", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil))
		res := ConfigFromAppConfig(&config.Config{Database: config.DatabaseConfig{Type: "sqlite", DSN: ":memory:", LogLevel: "error"}})
		require.NotNil(t, res)
		assert.Equal(t, "sqlite", res.Type)
		assert.Equal(t, ":memory:", res.DSN)
		assert.True(t, isLocked(&sqlite3.Error{Code: sqlite3.ErrBusy}))
	})
	t.Run("IsDuplicateKey and WrapDuplicateKey", func(t *testing.T) {
		for _, tc := range []struct {
			err  error
			want bool
		}{
			{nil, false}, {ErrDuplicateKey, true}, {fmt.Errorf("w: %w", ErrDuplicateKey), true},
			{gorm.ErrDuplicatedKey, true}, {fmt.Errorf("w: %w", gorm.ErrDuplicatedKey), true},
			{sqlite3.Error{Code: sqlite3.ErrConstraint}, true},
			{sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique}, true},
			{sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintPrimaryKey}, true},
			{sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintCheck}, false},
			{sqlite3.Error{Code: sqlite3.ErrBusy}, false}, {errors.New("refused"), false},
		} {
			assert.Equal(t, tc.want, IsDuplicateKey(tc.err))
			if tc.want {
				assert.ErrorIs(t, WrapDuplicateKey(tc.err), ErrDuplicateKey)
			} else {
				assert.Equal(t, tc.err, WrapDuplicateKey(tc.err))
			}
		}
	})
	t.Run("DMMID partial unique index", func(t *testing.T) {
		db := openTestDB(t)
		var n int
		require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='actresses' AND name='idx_actresses_dmm_id_positive' AND sql LIKE '%WHERE dmm_id > 0%'").Scan(&n).Error)
		require.Equal(t, 1, n)
		r := NewActressRepository(db)
		require.NoError(t, r.Create(context.TODO(), &models.Actress{DMMID: 0, JapaneseName: "零A"}))
		require.NoError(t, r.Create(context.TODO(), &models.Actress{DMMID: 0, JapaneseName: "零B"}))
		require.NoError(t, r.Create(context.TODO(), &models.Actress{DMMID: 123456, JapaneseName: "正A"}))
		require.Error(t, r.Create(context.TODO(), &models.Actress{DMMID: 123456, JapaneseName: "正B"}))
	})
	t.Run("file URI restore hint", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "javinizer.db")
		uriDSN := "file:" + dbPath + "?cache=shared"
		db, err := New(&Config{Type: "sqlite", DSN: uriDSN})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mustExec(t, db, "CREATE TABLE actresses (id INTEGER PRIMARY KEY AUTOINCREMENT, dmm_id INTEGER, first_name TEXT, last_name TEXT, japanese_name TEXT, thumb_url TEXT, aliases TEXT, created_at DATETIME, updated_at DATETIME)")
		mustExec(t, db, "INSERT INTO actresses (dmm_id, japanese_name) VALUES (777, 'A'), (777, 'B')")
		err = db.RunMigrationsOnStartup(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restore with: cp")
		assert.Contains(t, strings.ReplaceAll(filepath.ToSlash(err.Error()), "//", "/"), strings.ReplaceAll(filepath.ToSlash(dbPath), "//", "/"))
		assert.NotContains(t, err.Error(), uriDSN)
	})
}

func TestSimpleRepositoriesLifecycle(t *testing.T) {
	ctx := context.Background()
	t.Run("ApiToken", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewApiTokenRepository(db)
		toks, err := repo.ListActive(ctx)
		require.NoError(t, err)
		assert.Empty(t, toks)
		assert.NoError(t, repo.UpdateLastUsed(ctx, "missing"))
		assert.ErrorIs(t, repo.Revoke(ctx, "missing"), ErrNotFound)
		_, err = repo.FindByID(ctx, "missing")
		assert.Error(t, err)
		_, err = repo.Regenerate(ctx, "missing", "h", "p")
		assert.Error(t, err)
		tok := &models.ApiToken{ID: "t1", Name: "tok", TokenHash: strings.Repeat("1", 64), TokenPrefix: "11111111"}
		require.NoError(t, repo.Create(ctx, tok))
		assert.Error(t, repo.Create(ctx, &models.ApiToken{ID: "t1", Name: "dup", TokenHash: "d", TokenPrefix: "d"}))
		got, err := repo.FindByID(ctx, "t1")
		require.NoError(t, err)
		assert.Nil(t, got.RevokedAt)
		byH, err := repo.FindByTokenHash(ctx, tok.TokenHash)
		require.NoError(t, err)
		assert.Equal(t, "t1", byH.ID)
		_, err = repo.FindByTokenHash(ctx, "nope")
		assert.Error(t, err)
		byP, err := repo.FindByPrefix(ctx, tok.TokenPrefix)
		require.NoError(t, err)
		assert.Equal(t, "t1", byP.ID)
		_, err = repo.FindByPrefix(ctx, "nope")
		assert.Error(t, err)
		revoked := false
		rem := registerTableCallback(t, db, "update", "api_tokens", func(*gorm.DB) {
			if !revoked {
				revoked = true
				require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Exec("UPDATE api_tokens SET revoked_at = CURRENT_TIMESTAMP WHERE id = ?", tok.ID).Error)
			}
		})
		res, err := repo.Regenerate(ctx, tok.ID, "newhash", "newpref")
		rem()
		require.Nil(t, res)
		require.ErrorIs(t, err, ErrNotFound)
		t2 := &models.ApiToken{ID: "t2", Name: "tok2", TokenHash: strings.Repeat("2", 64), TokenPrefix: "22222222"}
		require.NoError(t, repo.Create(ctx, t2))
		regen, err := repo.Regenerate(ctx, "t2", strings.Repeat("3", 64), "33333333")
		require.NoError(t, err)
		assert.Equal(t, "33333333", regen.TokenPrefix)
		failTrigger(t, db, "rej_tok", "BEFORE UPDATE", "api_tokens", "record is protected")
		res, err = repo.Regenerate(ctx, "t2", strings.Repeat("4", 64), "44444444")
		require.Nil(t, res)
		require.EqualError(t, err, "regenerate api token t2: record is protected")
		mustExec(t, db, "DROP TRIGGER rej_tok")
		require.NoError(t, repo.Revoke(ctx, "t2"))
		_, err = repo.Regenerate(ctx, "t2", "h", "p")
		assert.Error(t, err)
	})
	t.Run("ContentIDMapping", func(t *testing.T) {
		repo := NewContentIDMappingRepository(openTestDB(t))
		all, err := repo.GetAll(ctx)
		require.NoError(t, err)
		assert.Empty(t, all)
		require.NoError(t, repo.Create(ctx, &models.ContentIDMapping{SearchID: "abc-123", ContentID: "abc00123", Source: "dmm"}))
		found, err := repo.FindBySearchID(ctx, "ABC-123")
		require.NoError(t, err)
		assert.Equal(t, "ABC-123", found.SearchID)
		_, err = repo.FindBySearchID(ctx, "MISSING")
		assert.Error(t, err)
		assert.NoError(t, repo.Delete(ctx, "MISSING"))
	})
	t.Run("WordReplacement", func(t *testing.T) {
		repo := NewWordReplacementRepository(openTestDB(t))
		assert.True(t, IsDefaultWordReplacement("R**e"))
		assert.True(t, IsDefaultWordReplacement("F***"))
		assert.False(t, IsDefaultWordReplacement("nonexistent"))
		assert.False(t, IsDefaultWordReplacement(""))
		wr := &models.WordReplacement{Original: "B***d", Replacement: "Blood"}
		require.NoError(t, repo.Create(ctx, wr))
		require.NoError(t, repo.Create(ctx, &models.WordReplacement{Original: "F***", Replacement: "Fuck"}))
		m, err := repo.GetReplacementMap(ctx)
		require.NoError(t, err)
		assert.Equal(t, "Fuck", m["F***"])
		require.NoError(t, repo.DeleteByID(ctx, wr.ID))
		_, err = repo.FindByID(ctx, wr.ID)
		assert.Error(t, err)
		require.NoError(t, repo.Delete(ctx, "F***"))
		_, err = repo.FindByOriginal(ctx, "F***")
		assert.Error(t, err)
		require.NoError(t, repo.Create(ctx, &models.WordReplacement{Original: "norm-cjk", Replacement: "v1"}))
		require.NoError(t, repo.Create(ctx, &models.WordReplacement{Original: "wild-one", Replacement: "v2", MatchMode: models.MatchModeWildcard}))
		stored, _ := repo.FindByOriginal(ctx, "wild-one")
		assert.Equal(t, models.MatchModeWildcard, stored.MatchMode)
		require.Error(t, repo.Create(ctx, &models.WordReplacement{Original: "bad-one", Replacement: "v3", MatchMode: "regex"}))
		require.Error(t, repo.Upsert(ctx, &models.WordReplacement{Original: "upsert-bad", Replacement: "v", MatchMode: "regex"}))
		require.NoError(t, repo.Upsert(ctx, &models.WordReplacement{Original: "wild-one", Replacement: "v2"}))
		stored, _ = repo.FindByOriginal(ctx, "wild-one")
		assert.Equal(t, models.MatchModeLiteral, stored.MatchMode)
		entries, err := repo.GetReplacementEntries(ctx)
		require.NoError(t, err)
		assert.NotEmpty(t, entries)
	})
	t.Run("GenreAndBaseRepo", func(t *testing.T) {
		db := openTestDB(t)
		base := NewBaseRepository[models.Genre, uint](db, "genre", func(g models.Genre) string { return g.Name })
		c, err := base.Count(ctx)
		require.NoError(t, err)
		require.Zero(t, c)
		g1, g2 := models.Genre{Name: "g1"}, models.Genre{Name: "g2"}
		require.NoError(t, base.Create(ctx, &g1))
		require.NoError(t, base.Create(ctx, &g2))
		require.NoError(t, base.Delete(ctx, g1.ID))
		_, err = base.FindByID(ctx, g1.ID)
		require.ErrorIs(t, err, ErrNotFound)
		gr := NewGenreReplacementRepository(db)
		for _, r := range []*models.GenreReplacement{{Original: "T1", Replacement: "R1"}, {Original: "T2", Replacement: "R2"}} {
			require.NoError(t, gr.Create(ctx, r))
		}
		assert.ErrorContains(t, gr.Create(ctx, &models.GenreReplacement{Original: "T1", Replacement: "X"}), "genre replacement")
		list, err := gr.List(ctx)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(list), 2)
		require.NoError(t, gr.Upsert(ctx, &models.GenreReplacement{Original: "protected", Replacement: "kept"}))
		rm, err := gr.GetReplacementMap(ctx)
		require.NoError(t, err)
		assert.Equal(t, "kept", rm["protected"])
		failTrigger(t, db, "rej_gr", "BEFORE UPDATE", "genre_replacements", "record is protected")
		require.EqualError(t, gr.Upsert(ctx, &models.GenreReplacement{Original: "protected", Replacement: "rejected"}), "update genre replacement protected: record is protected")
		mustExec(t, db, "DROP TRIGGER rej_gr")
		require.NoError(t, gr.DeleteByID(ctx, list[0].ID))
		_, err = gr.FindByID(ctx, list[0].ID)
		assert.Error(t, err)
		genre, err := newGenreRepository(db).FindOrCreate(ctx, "Action")
		require.NoError(t, err)
		gtr := newGenreTranslationRepository(db)
		_, err = gtr.FindByGenreAndLanguage(ctx, genre.ID, "fr")
		assert.Error(t, err)
		assert.NoError(t, gtr.Delete(ctx, 9999, "xx"))
		require.NoError(t, gtr.Upsert(ctx, &models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "kept"}))
		failTrigger(t, db, "rej_gt", "BEFORE UPDATE", "genre_translations", "record is protected")
		require.EqualError(t, gtr.Upsert(ctx, &models.GenreTranslation{GenreID: genre.ID, Language: "en", Name: "rejected"}), fmt.Sprintf("update genre translation %d/en: record is protected", genre.ID))
	})
	t.Run("CreateConstraintContext", func(t *testing.T) {
		check := func(err error, code sqlite3.ErrNoExtended, want string, cnt func(context.Context) (int64, error)) {
			var se sqlite3.Error
			require.ErrorAs(t, err, &se)
			require.Equal(t, code, se.ExtendedCode)
			require.ErrorContains(t, err, want)
			n, _ := cnt(ctx)
			require.EqualValues(t, 1, n)
		}
		gr := newGenreRepository(openTestDB(t))
		require.NoError(t, gr.Create(ctx, &models.Genre{Name: "Existing genre"}))
		check(gr.Create(ctx, &models.Genre{Name: "Existing genre"}), sqlite3.ErrConstraintUnique, "create genre Existing genre", gr.Count)
		hr := NewHistoryRepository(openTestDB(t))
		h := models.History{MovieID: "orig", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}
		require.NoError(t, hr.Create(ctx, &h))
		check(hr.Create(ctx, &models.History{ID: h.ID}), sqlite3.ErrConstraintPrimaryKey, fmt.Sprintf("create history %d", h.ID), hr.Count)
		jr := NewJobRepository(openTestDB(t))
		require.NoError(t, jr.Create(ctx, &models.Job{ID: "existing-job", Status: models.JobStatusCompleted}))
		check(jr.Create(ctx, &models.Job{ID: "existing-job"}), sqlite3.ErrConstraintPrimaryKey, "create job existing-job", jr.Count)
	})
}

func TestHistoryAndEventRepositories(t *testing.T) {
	ctx := context.Background()
	t.Run("history CRUD stats and filter", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewHistoryRepository(db)
		empty, err := repo.GetStats(ctx)
		require.NoError(t, err)
		assert.Equal(t, &HistoryStats{}, empty)
		h := &models.History{MovieID: "IPX-001", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess}
		require.NoError(t, repo.Create(ctx, h))
		_, err = repo.FindByID(ctx, 99999)
		assert.Error(t, err)
		require.NoError(t, repo.Delete(ctx, h.ID))
		for _, rec := range []models.History{
			{MovieID: "A", Operation: models.HistoryOpScrape, Status: models.HistoryStatusSuccess},
			{MovieID: "A", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed, CreatedAt: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)},
			{MovieID: "A", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed, CreatedAt: time.Date(2026, 1, 1, 0, 0, 2, 0, time.UTC)},
			{MovieID: "A", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed, CreatedAt: time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC)},
			{MovieID: "B", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusSuccess},
			{MovieID: "B", Operation: models.HistoryOpOrganize, Status: models.HistoryStatusReverted},
			{MovieID: "B", Operation: models.HistoryOpDownload, Status: models.HistoryStatusSuccess},
			{MovieID: "B", Operation: models.HistoryOpNFO, Status: models.HistoryStatusFailed},
		} {
			require.NoError(t, repo.Create(ctx, &rec))
		}
		stats, err := repo.GetStats(ctx)
		require.NoError(t, err)
		assert.Equal(t, &HistoryStats{Total: 8, Success: 3, Failed: 4, Reverted: 1, Scrape: 4, Organize: 2, Download: 1, NFO: 1}, stats)
		f := HistoryFilter{MovieID: "A", Operation: models.HistoryOpScrape, Status: models.HistoryStatusFailed}
		for _, lim := range []int{0, -1, 2} {
			rows, err := repo.ListFiltered(ctx, f, lim, 1)
			require.NoError(t, err)
			require.Len(t, rows, map[bool]int{true: 2, false: 3}[lim > 0])
		}
		cnt, _ := repo.CountFiltered(ctx, f)
		assert.EqualValues(t, 3, cnt)
		p1, _ := repo.List(ctx, 2, 0)
		p2, _ := repo.List(ctx, 2, 2)
		assert.NotEqual(t, p1[0].ID, p2[0].ID)
		all, _ := repo.List(ctx, 0, 0)
		assert.Len(t, all, 8)
		neg, _ := repo.List(ctx, 10, -5)
		assert.NotEmpty(t, neg)
		require.NoError(t, repo.DeleteByMovieID(ctx, "A"))
		require.NoError(t, repo.DeleteByMovieID(ctx, "MISSING"))
		require.NoError(t, repo.DeleteOlderThan(ctx, time.Now().Add(time.Hour)))
		cCtx := canceledCtx(t)
		_, err = repo.GetStats(cCtx)
		require.ErrorIs(t, err, context.Canceled)
		_, err = repo.CountFiltered(cCtx, f)
		require.ErrorIs(t, err, context.Canceled)
		_, err = repo.ListFiltered(cCtx, f, 2, 0)
		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, db.Close())
		_, err = repo.GetStats(ctx)
		require.Error(t, err)
		_, err = repo.CountFiltered(ctx, f)
		require.Error(t, err)
		_, err = repo.ListFiltered(ctx, f, 2, 0)
		require.Error(t, err)
	})
	t.Run("events CRUD tiebreak timezone and errors", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewEventRepository(db)
		_, err := repo.FindByID(ctx, 99999)
		assert.Error(t, err)
		now := time.Now().UTC()
		mustCreate(t, db,
			&models.Event{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "old", Source: "test", CreatedAt: now.Add(-72 * time.Hour)},
			&models.Event{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Message: "recent", Source: "test", CreatedAt: now.Add(-time.Hour)},
			&models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityInfo, Message: "r1", Source: "r18dev", CreatedAt: now},
			&models.Event{EventType: models.EventCategoryScraper, Severity: models.SeverityError, Message: "d1", Source: "dmm", CreatedAt: now},
		)
		deleted, err := repo.DeleteOlderThan(ctx, now.Add(-24*time.Hour))
		require.NoError(t, err)
		require.EqualValues(t, 1, deleted)
		bySource, err := repo.CountGroupBySource(ctx)
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"test": 1, "r18dev": 1, "dmm": 1}, bySource)
		ts := now.Add(time.Hour)
		for i := 1; i <= 3; i++ {
			require.NoError(t, repo.Create(ctx, &models.Event{EventType: models.EventCategorySystem, Severity: models.SeverityInfo, Source: "tie", Message: fmt.Sprintf("ev-%d", i), CreatedAt: ts}))
		}
		all, err := repo.FindFiltered(ctx, EventFilter{Source: "tie"}, 0, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{"ev-3", "ev-2", "ev-1"}, []string{all[0].Message, all[1].Message, all[2].Message})
		listed, _ := repo.List(ctx, 3, 0)
		assert.Equal(t, []string{"ev-3", "ev-2", "ev-1"}, []string{listed[0].Message, listed[1].Message, listed[2].Message})
		db2 := openTestDB(t)
		r2 := NewEventRepository(db2)
		startUTC := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
		for i, d := range []time.Duration{-time.Second, 0, 500 * time.Millisecond, time.Second} {
			require.NoError(t, r2.Create(ctx, &models.Event{Message: fmt.Sprint(i), CreatedAt: startUTC.Add(d)}))
		}
		for _, off := range []int{-7 * 3600, 0, 5*3600 + 30*60} {
			z := time.FixedZone("f", off)
			s, e := startUTC.Add(250*time.Millisecond).In(z), startUTC.Add(time.Second+750*time.Millisecond).In(z)
			rows, err := r2.FindFiltered(ctx, EventFilter{Start: &s, End: &e}, -1, 0)
			require.NoError(t, err)
			require.Len(t, rows, 2)
			assert.Equal(t, []string{"2", "1"}, []string{rows[0].Message, rows[1].Message})
			cnt, _ := r2.CountFiltered(ctx, EventFilter{Start: &s, End: &e})
			assert.EqualValues(t, 2, cnt)
		}
		cCtx := canceledCtx(t)
		_, err = r2.FindFiltered(cCtx, EventFilter{}, 2, 0)
		assert.EqualError(t, err, "find filtered events: context canceled")
		_, err = r2.CountFiltered(cCtx, EventFilter{})
		assert.EqualError(t, err, "count filtered events: context canceled")
		require.NoError(t, db2.Close())
		_, err = r2.FindFiltered(ctx, EventFilter{}, 2, 0)
		assert.ErrorContains(t, err, "find filtered events:")
		_, err = r2.CountFiltered(ctx, EventFilter{})
		assert.ErrorContains(t, err, "count filtered events:")
	})
}

func TestProfileRepository_AndJobProfileID(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	repo := db.Repositories().ProfileRepo
	plan := `{"version":1,"video_operation":"organize","destination":"/movies","nfo_output":"write","media_policy":"missing"}`
	p1 := &models.Profile{ID: "prof-1", Slug: "anime-4k", Name: "Zeta Anime", DefaultApplyPlan: &plan, Overrides: `{"output":{"rename_file":false}}`}
	p2 := &models.Profile{ID: "prof-2", Slug: "vr-set", Name: "Alpha VR"}
	require.NoError(t, repo.Create(ctx, p1))
	require.NoError(t, repo.Create(ctx, p2))
	assert.Equal(t, uint64(1), p1.Version)
	assert.Equal(t, "{}", p2.Overrides)
	require.ErrorIs(t, repo.Create(ctx, &models.Profile{ID: "dup", Slug: "anime-4k", Name: "X"}), ErrDuplicateKey)
	gotBySlug, err := repo.FindBySlug(ctx, "  ANIME-4K ")
	require.NoError(t, err)
	assert.Equal(t, "prof-1", gotBySlug.ID)
	for _, k := range []string{"", "missing"} {
		_, err := repo.FindBySlug(ctx, k)
		assert.True(t, IsNotFound(err))
	}
	_, err = repo.FindByID(ctx, "missing")
	assert.True(t, IsNotFound(err))
	list, err := repo.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "Alpha VR", list[0].Name)
	gotBySlug.Name, gotBySlug.DefaultApplyPlan, gotBySlug.Overrides = "Beta Anime", nil, ""
	require.NoError(t, repo.Update(ctx, gotBySlug))
	assert.Equal(t, uint64(2), gotBySlug.Version)
	assert.Equal(t, "{}", gotBySlug.Overrides)
	require.NoError(t, repo.Delete(ctx, "prof-1"))
	require.NoError(t, repo.Delete(ctx, "non-existent"))
	for _, p := range []*models.Profile{
		{ID: "shared-key", Slug: "id-owner", Name: "ID Owner"},
		{ID: "slug-owner-id", Slug: "match-slug", Name: "Slug Owner"},
		{ID: "name-owner-id", Slug: "name-owner-slug", Name: "Exact Name"},
		{ID: "shadow-id", Slug: "shadow-slug", Name: "shared-key"},
	} {
		require.NoError(t, repo.Create(ctx, p))
	}
	for _, tc := range []struct{ key, want string }{
		{"shared-key", "shared-key"}, {"MATCH-SLUG", "slug-owner-id"}, {"exact name", "name-owner-id"},
	} {
		found, err := repo.FindByIDOrSlugOrName(ctx, tc.key)
		require.NoError(t, err)
		assert.Equal(t, tc.want, found.ID)
	}
	for _, miss := range []string{"   ", "nope"} {
		_, err := repo.FindByIDOrSlugOrName(ctx, miss)
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	}
	for _, failAt := range []int{2, 3} {
		db2 := openTestDB(t)
		injectDBError(t, db2, "query", "profiles", failAt)
		_, err := NewProfileRepository(db2).FindByIDOrSlugOrName(ctx, "missing")
		require.ErrorContains(t, err, "injected database error")
	}
	require.Error(t, repo.Create(ctx, nil))
	require.Error(t, repo.Update(ctx, nil))
	assert.True(t, IsNotFound(repo.Update(ctx, &models.Profile{ID: "missing", Slug: "missing", Name: "M"})))
	p := &models.Profile{ID: "conc", Slug: "conc", Name: "C"}
	other := &models.Profile{ID: "oth", Slug: "oth", Name: "O"}
	require.NoError(t, repo.Create(ctx, p))
	require.NoError(t, repo.Create(ctx, other))
	dup := *other
	dup.Slug = p.Slug
	assert.True(t, IsDuplicateKey(repo.Update(ctx, &dup)))
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cp := *p
			cp.Description = time.Now().Format(time.RFC3339Nano)
			errs <- repo.Update(ctx, &cp)
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	final, _ := repo.FindByID(ctx, "conc")
	assert.Equal(t, uint64(1+workers), final.Version)
	cCtx := canceledCtx(t)
	_, err = repo.FindByID(cCtx, "conc")
	require.Error(t, err)
	_, err = repo.FindBySlug(cCtx, "conc")
	require.Error(t, err)
	_, err = repo.FindByIDOrSlugOrName(cCtx, "conc")
	require.Error(t, err)
	_, err = repo.List(cCtx)
	require.Error(t, err)
	require.Error(t, repo.Delete(cCtx, "conc"))
	jr := NewJobRepository(db)
	job := &models.Job{ID: "job-profile-1", Status: models.JobStatusPending, ProfileID: "prof-1", Files: "[]", Results: "{}", Excluded: "{}", FileMatchInfo: "{}", StartedAt: time.Now().UTC()}
	require.NoError(t, jr.Create(ctx, job))
	job.ProfileID = "prof-2"
	require.NoError(t, jr.Update(ctx, job))
	job.ProfileID = "prof-3"
	gen, err := jr.CommitEnvelope(ctx, job, job.EnvelopeGeneration)
	require.NoError(t, err)
	assert.Greater(t, gen, uint64(0))
	raw, _ := json.Marshal(job)
	assert.Contains(t, string(raw), `"profile_id":"prof-3"`)
}

type rejectBackupDirectoryFS struct {
	afero.Fs
	mkdirCalls int
}

func (fs *rejectBackupDirectoryFS) MkdirAll(path string, mode os.FileMode) error {
	if fs.mkdirCalls++; fs.mkdirCalls == 2 {
		return &os.PathError{Op: "mkdir", Path: path, Err: os.ErrPermission}
	}
	return fs.Fs.MkdirAll(path, mode)
}

type migrationReleaseFaultLock struct {
	*flock.Flock
	unlockErr error
	calls     []string
}

func (l *migrationReleaseFaultLock) TryLockContext(ctx context.Context, retry time.Duration) (bool, error) {
	l.calls = append(l.calls, "lock")
	return l.Flock.TryLockContext(ctx, retry)
}
func (l *migrationReleaseFaultLock) Unlock() error {
	l.calls = append(l.calls, "unlock")
	if l.unlockErr != nil {
		return l.unlockErr
	}
	return l.Flock.Unlock()
}
func (l *migrationReleaseFaultLock) Close() error {
	l.calls = append(l.calls, "close")
	return l.Flock.Close()
}

type migrationReleaseObserver struct {
	gooselock.Locker
	unlockContext context.Context
	unlockDB      *sql.DB
	unlockCalls   int
}

func (l *migrationReleaseObserver) Unlock(ctx context.Context, sqlDB *sql.DB) error {
	l.unlockContext, l.unlockDB = ctx, sqlDB
	l.unlockCalls++
	return l.Locker.Unlock(ctx, sqlDB)
}

func TestMigrationRunnerContracts(t *testing.T) {
	newPending := func(t *testing.T, dsn string) (*DB, *sql.DB) {
		t.Helper()
		db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mustExec(t, db, "CREATE TABLE application_state (value TEXT NOT NULL)")
		mustExec(t, db, "INSERT INTO application_state VALUES ('preserved')")
		pool, err := db.DB.DB()
		require.NoError(t, err)
		return db, pool
	}
	t.Run("backup failure preserves pending db and releases lock", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "pending.db")
		db, pool := newPending(t, path)
		require.NoError(t, ensureMigrationHashTable(t.Context(), pool))
		pending, err := newMigrationProvider(t, pool).HasPending(t.Context())
		require.NoError(t, err)
		require.True(t, pending)
		before := dbSnapshot(t, db)
		db.fs = &rejectBackupDirectoryFS{Fs: afero.NewOsFs()}
		err = db.RunMigrationsOnStartup(t.Context())
		require.ErrorIs(t, err, os.ErrPermission)
		require.Equal(t, before, dbSnapshot(t, db))
		db.fs = afero.NewOsFs()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		require.NoError(t, db.RunMigrationsOnStartup(ctx))
		backups, _ := filepath.Glob(path + ".*.backup")
		require.Len(t, backups, 1)
	})
	t.Run("duplicate catalog rejected before backup", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.db")
		db, sqlDB := newPending(t, path)
		cat := t.TempDir()
		body := []byte("-- +goose Up\nUPDATE application_state SET value = 'changed';\n")
		for _, n := range []string{"000001_first.sql", "000001_second.sql"} {
			require.NoError(t, os.WriteFile(filepath.Join(cat, n), body, 0600))
		}
		locker, _ := newStartupMigrationLocker(path, db.fs)
		obs := &migrationReleaseObserver{Locker: locker}
		err := db.runMigrationsWithLocker(t.Context(), sqlDB, obs, os.DirFS(cat))
		require.ErrorContains(t, err, "found duplicate migration version 1:")
		require.Equal(t, 1, obs.unlockCalls)
		probe := flock.New(path + ".migration.lock")
		t.Cleanup(func() { _ = probe.Close() })
		ok, err := probe.TryLock()
		require.NoError(t, err)
		require.True(t, ok)
	})
	t.Run("dedicated conn, malformed hash, rejected hash and version", func(t *testing.T) {
		db := openTestDB(t)
		err := db.Connection(func(conn *gorm.DB) error {
			return (&DB{DB: conn, dsn: db.dsn, fs: db.fs}).RunMigrationsOnStartup(context.Background())
		})
		require.ErrorIs(t, err, gorm.ErrInvalidDB)
		mustExec(t, db, "ALTER TABLE schema_migrations_hash RENAME COLUMN content_hash TO archived_hash")
		require.EqualError(t, db.RunMigrationsOnStartup(context.Background()), "get stored baseline hash: get stored hash: no such column: content_hash")

		db2, pool2 := newPending(t, ":memory:")
		require.NoError(t, ensureMigrationHashTable(t.Context(), pool2))
		failTrigger(t, db2, "rej_hash", "BEFORE INSERT", "schema_migrations_hash", "fixture baseline hash rejected")
		require.EqualError(t, db2.RunMigrationsOnStartup(context.Background()), "store baseline hash: store migration hash: fixture baseline hash rejected")
		mustExec(t, db2, "DROP TRIGGER rej_hash")
		require.NoError(t, db2.RunMigrationsOnStartup(context.Background()))

		db3, _ := newPending(t, ":memory:")
		prov3 := newMigrationProvider(t, func() *sql.DB { p, _ := db3.DB.DB(); return p }())
		_, _ = prov3.HasPending(context.Background())
		failTrigger(t, db3, "rej_ver", "BEFORE INSERT", "schema_migrations", "fixture migration version rejected")
		err = db3.RunMigrationsOnStartup(context.Background())
		require.ErrorContains(t, err, "database migration failed:")
		require.False(t, db3.Migrator().HasTable("movies"))
		mustExec(t, db3, "DROP TRIGGER rej_ver")
		require.NoError(t, db3.RunMigrationsOnStartup(context.Background()))
	})
	t.Run("startup lock failures and cancellations", func(t *testing.T) {
		for _, stage := range []string{"lock dir", "canceled lock", "canceled mem", "held deadline", "metadata readonly"} {
			t.Run(stage, func(t *testing.T) {
				dsn := filepath.Join(t.TempDir(), "state.db")
				if stage == "canceled mem" {
					dsn = ":memory:"
				}
				db, pool := newPending(t, dsn)
				ctx := context.Background()
				var release func()
				switch stage {
				case "lock dir":
					db.fs = afero.NewReadOnlyFs(afero.NewOsFs())
				case "held deadline":
					locker, _ := newStartupMigrationLocker(dsn, db.fs)
					require.NoError(t, locker.Lock(ctx, pool))
					release = func() { _ = locker.Unlock(context.Background(), pool) }
					t.Cleanup(release)
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
					defer cancel()
				case "metadata readonly":
					pool.SetMaxOpenConns(1)
					mustExec(t, db, "PRAGMA query_only = ON")
				default:
					ctx = canceledCtx(t)
				}
				err := db.RunMigrationsOnStartup(ctx)
				require.Error(t, err)
				if release != nil {
					release()
				}
				db.fs = afero.NewOsFs()
				if stage == "metadata readonly" {
					mustExec(t, db, "PRAGMA query_only = OFF")
				}
				retryCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				require.NoError(t, db.RunMigrationsOnStartup(retryCtx))
			})
		}
	})
	t.Run("release failure precedence", func(t *testing.T) {
		for _, reject := range []bool{false, true} {
			path := filepath.Join(t.TempDir(), "app.db")
			db, sqlDB := newPending(t, path)
			_, _ = newMigrationProvider(t, sqlDB).HasPending(t.Context())
			if reject {
				failTrigger(t, db, "rej_ver", "BEFORE INSERT", "schema_migrations", "fixture migration version rejected")
			}
			unlockErr := errors.New("release failed")
			fl := &migrationReleaseFaultLock{Flock: flock.New(path + ".migration.lock"), unlockErr: unlockErr}
			t.Cleanup(func() { _ = fl.Flock.Close() })
			obs := &migrationReleaseObserver{Locker: &fileMigrationLocker{fileLock: fl}}
			err := db.runMigrationsWithLocker(t.Context(), sqlDB, obs, dbmigrations.Filesystem())
			if reject {
				require.ErrorContains(t, err, "database migration failed:")
				require.NotErrorIs(t, err, unlockErr)
			} else {
				require.ErrorIs(t, err, unlockErr)
			}
			require.Equal(t, []string{"lock", "unlock"}, fl.calls)
			require.Equal(t, 1, obs.unlockCalls)
			require.NoError(t, fl.Flock.Unlock())
		}
	})
	t.Run("short stored hash without panic", func(t *testing.T) {
		db := openTestDB(t)
		sqlDB, _ := db.DB.DB()
		orig, _ := GetStoredHash(sqlDB, "000001_baseline.sql")
		for _, n := range []int{1, 11, 12, 13, 64} {
			bad := strings.Repeat("x", n)
			require.NoError(t, StoreMigrationHash(sqlDB, "000001_baseline.sql", bad))
			var err error
			require.NotPanics(t, func() { err = db.RunMigrationsOnStartup(context.Background()) })
			require.ErrorContains(t, err, "baseline migration hash mismatch")
		}
		require.NoError(t, StoreMigrationHash(sqlDB, "000001_baseline.sql", orig))
		require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	})
	t.Run("backup snapshot mkdir err on readonly dir", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root")
		}
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "b.db")
		s, err := sql.Open("sqlite3", dbPath)
		require.NoError(t, err)
		defer s.Close()
		_, _ = s.Exec("CREATE TABLE test (id INTEGER PRIMARY KEY)")
		require.NoError(t, os.Chmod(dir, 0o500))
		defer os.Chmod(dir, 0o755)
		_, _ = createSQLiteBackupSnapshot(context.Background(), s, dbPath, afero.NewOsFs())
	})
	t.Run("restored misc repo and core branches", func(t *testing.T) {
		ctx := context.Background()
		db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(nil))
		_, err = New(&Config{Type: "mysql", DSN: "host=localhost", LogLevel: "error"})
		assert.Error(t, err)
		_, err = New(&Config{Type: "sqlite", DSN: "/no/such/dir/impossible/x.db", LogLevel: "silent"})
		assert.Error(t, err)
		for _, dsn := range []string{"", "file:?cache=shared"} {
			_, ok := sqliteFilePathFromDSN(dsn)
			assert.False(t, ok)
		}
		assert.ErrorContains(t, NewBaseRepository[models.Genre, uint](db, "genre", func(g models.Genre) string { return g.Name }).Create(ctx, nil), "must not be nil")
		bfo := NewBatchFileOperationRepository(db)
		assert.IsType(t, models.BatchFileOperation{}, bfo.newEntity())
		opU := &models.BatchFileOperation{BatchJobID: "bj", RevertStatus: models.RevertStatusReverted}
		require.NoError(t, bfo.Create(ctx, opU))
		require.NoError(t, bfo.Update(ctx, opU))
		cnts, err := bfo.CountRevertedByBatchJobIDs(ctx, []string{"bj"})
		require.NoError(t, err)
		assert.EqualValues(t, 1, cnts["bj"])
		empty, err := bfo.CountRevertedByBatchJobIDs(ctx, nil)
		require.NoError(t, err)
		assert.Empty(t, empty)
		ev := NewEventRepository(db)
		assert.IsType(t, models.Event{}, ev.newEntity())
		_, err = ev.Count(ctx)
		require.NoError(t, err)
		_, err = ev.FindFiltered(ctx, EventFilter{EventType: models.EventCategorySystem, Severity: models.SeverityInfo}, 10, 0)
		require.NoError(t, err)
		gr := NewGenreReplacementRepository(db)
		_, err = gr.FindByOriginal(ctx, "none")
		assert.Error(t, err)
		mr := NewMovieRepository(db)
		assert.IsType(t, models.Movie{}, mr.newEntity())
		old := time.Now().UTC().Add(-48 * time.Hour)
		j := seedJob(t, db, "rel-fail", models.JobStatusOrganized, old)
		require.NoError(t, bfo.Create(ctx, &models.BatchFileOperation{BatchJobID: j.ID, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: &models.PrimaryUndo{State: "copying"}})}))
		failTrigger(t, db, "ur", "BEFORE UPDATE OF status", "jobs", "rf")
		require.Error(t, NewJobRepository(db).DeleteOrganizedOlderThan(ctx, time.Now().UTC().Add(-24*time.Hour)))
		mustExec(t, db, "DROP TRIGGER ur")
		require.NoError(t, db.Model(&models.Job{}).Where("id = ?", j.ID).Update("status", pruningJobStatus).Error)
		require.NoError(t, bfo.UpdateJournalInTx(ctx, 1, func(*models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
			return models.GeneratedFilesJSON{}, false, nil
		}))
		assert.Equal(t, "1", bfo.labelFunc(models.BatchFileOperation{ID: 1}))
		ap := `{"ok":true}`
		preserveDurableEnvelopeColumns(&models.Job{}, &models.Job{ApplyPlan: &ap})
		jAP := &models.Job{ID: "ap-job", Status: models.JobStatusRunning, ApplyPlan: &ap, StartedAt: time.Now().UTC()}
		require.NoError(t, NewJobRepository(db).Create(ctx, jAP))
		_, err = NewJobRepository(db).CommitEnvelope(ctx, jAP, 0)
		require.NoError(t, err)
		dbRF := openTestDB(t)
		jRF := seedJob(t, dbRF, "rf2", models.JobStatusOrganized, old)
		require.NoError(t, NewBatchFileOperationRepository(dbRF).Create(ctx, &models.BatchFileOperation{BatchJobID: jRF.ID, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: &models.PrimaryUndo{State: "copying"}})}))
		mustExec(t, dbRF, "CREATE TRIGGER ur2 BEFORE UPDATE OF status ON jobs WHEN NEW.status = 'organized' BEGIN SELECT RAISE(ABORT, 'release fault'); END")
		require.ErrorContains(t, NewJobRepository(dbRF).DeleteOrganizedOlderThan(ctx, time.Now().UTC().Add(-24*time.Hour)), "release fault")
	})
}
