package database

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type dmmIDRepoFunc func(context.Context, int) (*models.Actress, error)

func (f dmmIDRepoFunc) FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	return f(ctx, dmmID)
}

func TestActressRepository_CRUDCatalogAndLookup(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	repo := NewActressRepository(db)
	a := &models.Actress{DMMID: 12345, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", ThumbURL: "http://example.com/thumb.jpg"}
	require.NoError(t, repo.Create(ctx, a))
	a.FirstName, a.LastName = "Updated", "Updated Name"
	require.NoError(t, repo.Update(ctx, a))
	found, err := repo.FindByJapaneseName(ctx, "波多野結衣")
	require.NoError(t, err)
	assert.Equal(t, "Updated", found.FirstName)
	_, err = repo.FindByJapaneseName(ctx, "存在しない女優")
	assert.Error(t, err)
	dup := &models.Actress{JapaneseName: "波多野結衣", FirstName: "Diff"}
	require.NoError(t, repo.FindOrCreate(ctx, dup))
	assert.Equal(t, a.ID, dup.ID)
	fresh := &models.Actress{DMMID: 77777, JapaneseName: "新しい女優", FirstName: "New"}
	require.NoError(t, repo.FindOrCreate(ctx, fresh))
	assert.NotZero(t, fresh.ID)
	for _, s := range []*models.Actress{
		{DMMID: 20001, JapaneseName: "山田花子", FirstName: "Hanako", LastName: "Yamada"},
		{DMMID: 31001, JapaneseName: "小川あい", FirstName: "Ai", LastName: "Ogawa"},
		{DMMID: 31002, JapaneseName: "小川みゆ", FirstName: "Miyu", LastName: "Ogawa"},
		{DMMID: 76001, JapaneseName: "両方指定2"},
	} {
		require.NoError(t, repo.Create(ctx, s))
	}
	page, err := repo.List(ctx, 3, 0)
	require.NoError(t, err)
	assert.Len(t, page, 3)
	for _, q := range []string{"Hanako", "山田", ""} {
		res, err := repo.Search(ctx, q)
		require.NoError(t, err)
		assert.NotEmpty(t, res)
	}
	noRes, _ := repo.Search(ctx, "NonExistentActress12345")
	assert.Empty(t, noRes)
	p1, _ := repo.ListCatalog(ctx, ActressCatalogQuery{Query: "小川", Limit: 1, Offset: 0})
	p2, _ := repo.ListCatalog(ctx, ActressCatalogQuery{Query: "小川", Limit: 1, Offset: 1})
	require.Len(t, p1, 1)
	require.Len(t, p2, 1)
	assert.NotEqual(t, p1[0].ID, p2[0].ID)
	byDMM, err := repo.FindByDMMID(ctx, 12345)
	require.NoError(t, err)
	assert.Equal(t, "波多野結衣", byDMM.JapaneseName)
	_, err = repo.FindByDMMID(ctx, 0)
	assert.True(t, IsNotFound(err))
	assert.ErrorIs(t, func() error { _, e := repo.FindByDMMID(ctx, -1); return e }(), ErrInvalidLookup)
	byName, err := repo.FindByFirstNameLastName(ctx, "Hanako", "Yamada")
	require.NoError(t, err)
	assert.Equal(t, "山田花子", byName.JapaneseName)
	_, err = repo.FindByFirstNameLastName(ctx, "No", "One")
	assert.True(t, IsNotFound(err))
	both, err := repo.FindByJapaneseNameAndDMMID(ctx, "両方指定2", 76001)
	require.NoError(t, err)
	assert.Equal(t, 76001, both.DMMID)
	for _, tc := range []struct {
		n string
		d int
	}{{"", 0}, {"missing", 0}, {"", 999999}} {
		_, err := repo.FindByJapaneseNameAndDMMID(ctx, tc.n, tc.d)
		assert.Error(t, err)
	}
	assert.NoError(t, repo.Update(ctx, &models.Actress{JapaneseName: "更新テスト", FirstName: "Update"}))
	assert.Error(t, repo.Update(ctx, nil))
	injectDBError(t, db, "create", "actresses", 1)
	assert.Error(t, repo.Update(ctx, &models.Actress{FirstName: "CreateFail"}))
	assert.Nil(t, NewActressDMMIDLookup(nil))
	var nilRepo *ActressRepository
	assert.Nil(t, NewActressDMMIDLookup(nilRepo))
	stored := &models.Actress{DMMID: 7}
	boom := errors.New("locked")
	for _, tc := range []struct {
		fn   dmmIDRepoFunc
		want *models.Actress
		err  error
	}{
		{func(context.Context, int) (*models.Actress, error) { return stored, nil }, stored, nil},
		{func(context.Context, int) (*models.Actress, error) {
			return nil, wrapDBErr("find", "actress", ErrNotFound)
		}, nil, nil},
		{func(context.Context, int) (*models.Actress, error) { return nil, boom }, nil, boom},
	} {
		got, err := NewActressDMMIDLookup(tc.fn).FindByDMMID(ctx, 7)
		if tc.err != nil {
			require.ErrorIs(t, err, tc.err)
		} else {
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		}
	}
	assert.Error(t, func() error {
		_, e := normalizeMergeResolutions(map[string]string{"invalid_field": "source"})
		return e
	}())
	assert.ElementsMatch(t, []string{"Alias1", "Alias2"}, sourceAliasesForUpsert([]string{"Canonical", "Alias1", "Alias1", "Alias2"}, "Canonical"))
	require.NoError(t, db.Close())
	_, err = repo.Count(ctx)
	require.Error(t, err)
	_, err = repo.ListAll(ctx)
	require.Error(t, err)
	_, err = repo.List(ctx, 0, 0)
	require.Error(t, err)
}

func TestActressCatalogFiltersSortAndCandidateExclusion(t *testing.T) {
	db := openTestDB(t)
	repo := NewActressRepository(db)
	rows := []models.Actress{
		{ID: 1, DMMID: 101, FirstName: "Complete", JapaneseName: "完全", ThumbURL: "https://example.com/image"},
		{ID: 2, DMMID: 0, FirstName: "No DMM", JapaneseName: "名前", ThumbURL: "https://example.com/image"},
		{ID: 3, DMMID: 103, FirstName: "No thumb", JapaneseName: "名前", ThumbURL: "  "},
		{ID: 4, DMMID: 104, FirstName: "No Japanese", JapaneseName: "  ", ThumbURL: "https://example.com/image"},
		{ID: 5, DMMID: 105, FirstName: " ", LastName: " ", JapaneseName: "名前", ThumbURL: "https://example.com/image"},
		{ID: 6, DMMID: 106, JapaneseName: " ", ThumbURL: "https://pics.dmm.co.jp/mono/noimage/now_printing.jpg"},
		{ID: 7, DMMID: -1, FirstName: "Negative", ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/name"},
		{ID: 8, DMMID: 108, LastName: "Complete", JapaneseName: "名前", ThumbURL: "https://pics.dmm.co.jp/mono/actjpgs/name.jpg"},
		{ID: 9, DMMID: 109, FirstName: "Custom", JapaneseName: "名前", ThumbURL: "https://example.com/mono/actjpgs/name"},
		{ID: 10, DMMID: 110, FirstName: "AWS", JapaneseName: "名前", ThumbURL: "https://awsimgsrc.dmm.com/pics_dig/mono/actjpgs/name?width=125"},
	}
	for i := range rows {
		rows[i].Verified, rows[i].Origin = true, ActressOriginUser
	}
	require.NoError(t, db.Create(&rows).Error)
	for _, a := range rows {
		a.ID += 100
		if a.DMMID > 0 {
			a.DMMID += 1000
		}
		a.Verified, a.Origin = false, "scrape"
		require.NoError(t, db.Create(&a).Error)
	}
	ids := func(as []models.Actress) []uint {
		out := make([]uint, len(as))
		for i, a := range as {
			out[i] = a.ID
		}
		return out
	}
	expected := map[string][]uint{
		"": {1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, "missing_dmm": {2, 7}, "has_dmm": {1, 3, 4, 5, 6, 8, 9, 10},
		"missing_thumbnail": {3, 6, 7, 10}, "missing_japanese_name": {4, 6, 7}, "japanese_name_only": {5}, "missing_metadata": {3, 4, 5, 6, 10},
	}
	for filter, want := range expected {
		c, err := repo.CountCatalog(t.Context(), ActressCatalogQuery{Filter: filter})
		require.NoError(t, err)
		require.EqualValues(t, len(want), c)
		got, err := repo.ListCatalog(t.Context(), ActressCatalogQuery{Filter: filter, Limit: 100, SortBy: "id", SortOrder: "asc"})
		require.NoError(t, err)
		require.Equal(t, want, ids(got))
		for _, q := range []string{"", "10", "Complete", "名前", "No", "not found"} {
			var wantQ []uint
			for _, a := range got {
				for _, f := range []string{a.FirstName, a.LastName, a.JapaneseName, strconv.Itoa(a.DMMID)} {
					if strings.Contains(strings.ToLower(f), strings.ToLower(q)) {
						wantQ = append(wantQ, a.ID)
						break
					}
				}
			}
			s, err := repo.ListCatalog(t.Context(), ActressCatalogQuery{Query: q, Filter: filter, Limit: 100, SortBy: "id", SortOrder: "asc"})
			require.NoError(t, err)
			if len(wantQ) == 0 {
				require.Empty(t, s)
			} else {
				require.Equal(t, wantQ, ids(s))
			}
			tot, _ := repo.CountCatalog(t.Context(), ActressCatalogQuery{Query: q, Filter: filter})
			require.EqualValues(t, len(s), tot)
		}
		desc, err := repo.ListCatalog(t.Context(), ActressCatalogQuery{Filter: filter, Limit: 1, SortBy: "id", SortOrder: "desc"})
		require.NoError(t, err)
		require.Equal(t, want[len(want)-1], desc[0].ID)
	}
	mustExec(t, db, "UPDATE actresses SET dmm_id=NULL, first_name=NULL, last_name=NULL, japanese_name=NULL, thumb_url=NULL WHERE id=2")
	for _, f := range []string{" missing_dmm ", "missing_thumbnail", "missing_japanese_name"} {
		g, _ := repo.ListCatalog(t.Context(), ActressCatalogQuery{Filter: f, Limit: 100, SortBy: "id", SortOrder: "asc"})
		require.Contains(t, ids(g), uint(2))
	}
	g, _ := repo.ListCatalog(t.Context(), ActressCatalogQuery{Filter: "missing_metadata", Limit: 100, SortBy: "id", SortOrder: "asc"})
	require.NotContains(t, ids(g), uint(2))
	for _, tc := range []struct {
		s, o, ws, wo string
		wantErr      bool
		clauses      []string
	}{
		{"unknown", "desc", "", "", true, nil},
		{"id", "desc", "id", "desc", false, []string{"id desc"}},
		{"dmm_id", "asc", "dmm_id", "asc", false, []string{"dmm_id asc", "id asc"}},
		{"japanese_name", "desc", "japanese_name", "desc", false, []string{"japanese_name desc", "id desc"}},
		{"first_name", "desc", "first_name", "desc", false, []string{"first_name desc", "last_name desc", "id desc"}},
		{"last_name", "asc", "last_name", "asc", false, []string{"last_name asc", "first_name asc", "id asc"}},
		{"created_at", "desc", "created_at", "desc", false, []string{"created_at desc", "id desc"}},
		{"updated_at", "asc", "updated_at", "asc", false, []string{"updated_at asc", "id asc"}},
		{"name", "invalid", "name", "asc", false, []string{"last_name asc", "first_name asc", "japanese_name asc", "id asc"}},
		{"", "", "name", "asc", false, []string{"last_name asc", "first_name asc", "japanese_name asc", "id asc"}},
	} {
		gs, go_, err := normalizeActressSort(tc.s, tc.o)
		if tc.wantErr {
			assert.Error(t, err)
			continue
		}
		assert.NoError(t, err)
		assert.Equal(t, tc.ws, gs)
		assert.Equal(t, tc.wo, go_)
		assert.Equal(t, tc.clauses, actressOrderClauses(gs, go_))
	}
	for _, q := range []string{"", "test"} {
		_, err := repo.ListCatalog(t.Context(), ActressCatalogQuery{Query: q, Filter: "bad", Limit: 10})
		require.ErrorIs(t, err, ErrInvalidLookup)
		_, err = repo.CountCatalog(t.Context(), ActressCatalogQuery{Query: q, Filter: "bad"})
		require.ErrorIs(t, err, ErrInvalidLookup)
		_, err = repo.ListCatalog(t.Context(), ActressCatalogQuery{Query: q, Filter: "has_dmm", Limit: 10, SortBy: "invalid"})
		require.Error(t, err)
		_, err = repo.ListCatalog(t.Context(), ActressCatalogQuery{Query: q, Filter: "has_dmm", Limit: 10, SortBy: "id", SortOrder: "invalid"})
		require.NoError(t, err)
		_, err = repo.ListCatalog(canceledCtx(t), ActressCatalogQuery{Query: q, Filter: "has_dmm", Limit: 10})
		require.ErrorIs(t, err, context.Canceled)
		_, err = repo.CountCatalog(canceledCtx(t), ActressCatalogQuery{Query: q, Filter: "has_dmm"})
		require.ErrorIs(t, err, context.Canceled)
	}
	dbEx := openTestDB(t)
	rEx := NewActressRepository(dbEx)
	verified, cand := models.Actress{FirstName: "Catalog", LastName: "Identity"}, models.Actress{FirstName: "Hidden", LastName: "Candidate", Origin: "scrape"}
	require.NoError(t, rEx.Create(t.Context(), &verified))
	require.NoError(t, rEx.Create(t.Context(), &cand))
	require.True(t, verified.Verified)
	require.False(t, cand.Verified)
	all, _ := rEx.ListAll(t.Context())
	require.Len(t, all, 1)
	require.Equal(t, verified.ID, all[0].ID)
	none, _ := rEx.ListCatalog(t.Context(), ActressCatalogQuery{Query: "Hidden", Limit: 10})
	require.Empty(t, none)
	require.NoError(t, db.Close())
	_, err := repo.ListCatalog(t.Context(), ActressCatalogQuery{Query: "test", Filter: "has_dmm", Limit: 10})
	require.Error(t, err)
	_, err = repo.CountCatalog(t.Context(), ActressCatalogQuery{Query: "test", Filter: "has_dmm"})
	require.Error(t, err)
}

func TestActressAliasSeedGroupUnicodeAndLocking(t *testing.T) {
	ctx := context.Background()
	t.Run("seed idempotent and group", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressAliasRepository(db)
		SeedDefaultActressAliases(ctx, repo)
		l1, err := repo.List(ctx)
		require.NoError(t, err)
		m, err := repo.GetAliasMap(ctx)
		require.NoError(t, err)
		assert.Equal(t, "新セリナ", m["青木桃"])
		SeedDefaultActressAliases(ctx, repo)
		l2, _ := repo.List(ctx)
		assert.Len(t, l2, len(l1))
		for _, q := range []string{"unknown", "   "} {
			g, err := repo.GetAliasGroup(ctx, q)
			require.NoError(t, err)
			assert.Empty(t, g.Canonical)
			assert.Empty(t, g.Names)
		}
		require.NoError(t, repo.Create(ctx, &models.ActressAlias{AliasName: "新セリナ", CanonicalName: "新セリナ"}))
		g, err := repo.GetAliasGroup(ctx, "新セリナ")
		require.NoError(t, err)
		cnt := 0
		for _, n := range g.Names {
			if n == "新セリナ" {
				cnt++
			}
		}
		assert.Equal(t, 1, cnt)
		require.NoError(t, repo.Create(ctx, &models.ActressAlias{AliasName: "", CanonicalName: "尾崎えりか"}))
		g, _ = repo.GetAliasGroup(ctx, "尾崎えりか")
		assert.NotContains(t, g.Names, "")
	})
	t.Run("alias group query failure", func(t *testing.T) {
		for _, tc := range []struct{ in, col, key string }{
			{"Canonical", "canonical_name_key", "canonical"}, {"Alias", "alias_name_key", "alias"}, {"Alias", "canonical_name_key", "canonical"},
		} {
			db := openRollbackDB(t)
			repo := NewActressAliasRepository(db)
			require.NoError(t, repo.Create(ctx, &models.ActressAlias{AliasName: "Alias", CanonicalName: "Canonical"}))
			before := dbSnapshot(t, db)
			fault := errors.New("unavailable")
			rem := registerTableCallbackAt(t, db, "query", "actress_aliases", true, func(tx *gorm.DB) {
				if strings.Contains(tx.Statement.SQL.String(), tc.col+" = ?") && len(tx.Statement.Vars) > 0 && tx.Statement.Vars[0] == tc.key {
					_ = tx.AddError(fault)
				}
			})
			g, err := repo.GetAliasGroup(ctx, tc.in)
			rem()
			require.ErrorIs(t, err, fault)
			require.Equal(t, AliasGroup{}, g)
			require.Equal(t, before, dbSnapshot(t, db))
		}
	})
	t.Run("unicode migration conflict and busy lock", func(t *testing.T) {
		path := t.TempDir() + "/unicode.db"
		cfg := &Config{Type: "sqlite", DSN: path, LogLevel: "silent"}
		db, err := New(cfg)
		require.NoError(t, err)
		sqlDB, _ := db.DB.DB()
		_, err = newMigrationProvider(t, sqlDB).UpTo(ctx, 18)
		require.NoError(t, err)
		mustExec(t, db, "INSERT INTO actress_aliases (alias_name, canonical_name) VALUES ('が', 'Owner A'), ('か\u3099', 'Owner B')")
		require.NoError(t, db.Close())
		db, err = New(cfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		require.NoError(t, db.RunMigrationsOnStartup(ctx))
		_, err = NewActressAliasRepository(db).FindByAliasName(ctx, "が")
		require.ErrorIs(t, err, ErrActressAliasAmbiguous)
		owner := models.Actress{DMMID: 99101, JapaneseName: "Owner A", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &owner)
		_, err = NewMovieRepository(db).Upsert(ctx, creditMovie("u-gate", []models.MovieCredit{{CreditedName: "か\u3099", Scraped: models.Actress{DMMID: owner.DMMID}}}))
		require.ErrorIs(t, err, ErrActressAliasAmbiguous)
		require.Zero(t, mustCount(t, db, &models.Movie{}, "content_id = ?", "u-gate"))

		db2 := openTestDB(t)
		orig := lockRetryBaseDelay
		lockRetryBaseDelay = time.Millisecond
		t.Cleanup(func() { lockRetryBaseDelay = orig })
		attempts := 0
		registerTableCallback(t, db2, "create", "actress_aliases", func(tx *gorm.DB) {
			attempts++
			_ = tx.AddError(sqlite3.Error{Code: sqlite3.ErrBusy})
		})
		err = NewActressAliasRepository(db2).Create(ctx, &models.ActressAlias{AliasName: "Locked", CanonicalName: "Owner"})
		require.True(t, isLocked(err))
		require.Equal(t, defaultLockRetries, attempts)
		require.Zero(t, mustCount(t, db2, &models.ActressAlias{}))
	})
}

func TestCanonicalIndexDeleteAndPromotionQuarantine(t *testing.T) {
	t.Run("canonical index stage failures", func(t *testing.T) {
		for _, stage := range []string{"queue read", "owner read", "key delete", "key insert", "queue delete", "lookup"} {
			t.Run(stage, func(t *testing.T) {
				db := openTestDB(t)
				owner := models.Actress{JapaneseName: "Owner", Verified: true}
				mustCreate(t, db, &owner)
				require.NoError(t, db.Transaction(syncActressCanonicalKeysTx))
				mustExec(t, db, "INSERT INTO actress_canonical_keys_dirty(actress_id) VALUES (?)", owner.ID)
				rem := registerTableCallbackAt(t, db, "query", "", true, func(tx *gorm.DB) {
					hit := (stage == "queue read" && tx.Statement.Table == "actress_canonical_keys_dirty") ||
						(stage == "owner read" && tx.Statement.Table == "actresses") ||
						(stage == "lookup" && tx.Statement.Table == "actresses" && strings.Contains(tx.Statement.SQL.String(), "SELECT actress_id FROM actress_canonical_keys"))
					if hit {
						_ = tx.AddError(errors.New("injected canonical stage"))
					}
				})
				switch stage {
				case "key delete":
					failTrigger(t, db, "idx_fail", "BEFORE DELETE", "actress_canonical_keys", "injected canonical stage")
				case "key insert":
					failTrigger(t, db, "idx_fail", "BEFORE INSERT", "actress_canonical_keys", "injected canonical stage")
				case "queue delete":
					failTrigger(t, db, "idx_fail", "BEFORE DELETE", "actress_canonical_keys_dirty", "injected canonical stage")
				}
				require.ErrorContains(t, db.Transaction(func(tx *gorm.DB) error { _, err := canonicalActressesByKeysTx(tx, []string{"owner"}, ""); return err }), "injected canonical stage")
				rem()
				mustExec(t, db, "DROP TRIGGER IF EXISTS idx_fail")
				require.EqualValues(t, 1, mustTableCount(t, db, "actress_canonical_keys_dirty"))
				require.EqualValues(t, 1, mustTableCount(t, db, "actress_canonical_keys"))
			})
		}
		db := openTestDB(t)
		rem := registerTableCallback(t, db, "row", "", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "SELECT EXISTS") {
				_ = tx.AddError(errors.New("eligibility unavailable"))
			}
		})
		require.ErrorContains(t, NewActressRepository(db).ImportUpsert(t.Context(), &models.Actress{DMMID: 12, JapaneseName: "New"}), "eligibility unavailable")
		rem()
		require.NoError(t, NewActressRepository(db).ImportUpsert(t.Context(), &models.Actress{DMMID: 12, JapaneseName: "New"}))
	})
	t.Run("dismissed candidates lifecycle and paging", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewActressRepository(db)
		stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		cands := make([]models.Actress, 51)
		for i := range cands {
			cands[i] = models.Actress{FirstName: fmt.Sprintf("C%d", i), Origin: ActressOriginScrape, UpdatedAt: stamp}
		}
		require.NoError(t, db.Create(&cands).Error)
		for _, c := range cands {
			require.NoError(t, repo.SetCandidateDismissed(t.Context(), c.ID, true))
		}
		for _, lim := range []int{0, -1} {
			p, err := repo.ListDismissedCandidates(t.Context(), lim, 0)
			require.NoError(t, err)
			require.Len(t, p, 50)
			tail, err := repo.ListDismissedCandidates(t.Context(), lim, 50)
			require.NoError(t, err)
			require.Len(t, tail, 1)
		}
		require.NoError(t, repo.SetCandidateDismissed(t.Context(), cands[0].ID, true))
		require.ErrorIs(t, repo.PromoteCandidate(t.Context(), cands[0].ID, "P", "", "", ""), ErrCandidateDismissed)
		require.NoError(t, repo.SetCandidateDismissed(t.Context(), cands[0].ID, false))
		require.NoError(t, repo.SetCandidateDismissed(t.Context(), cands[0].ID, false))
		require.NoError(t, repo.PromoteCandidate(t.Context(), cands[0].ID, "P", "", "", ""))
		for _, d := range []bool{false, true} {
			require.ErrorIs(t, repo.SetCandidateDismissed(t.Context(), cands[0].ID, d), ErrCandidateAlreadyVerified)
			require.ErrorIs(t, repo.SetCandidateDismissed(t.Context(), 0, d), ErrInvalidLookup)
			require.True(t, IsNotFound(repo.SetCandidateDismissed(t.Context(), 99999, d)))
		}
		_, err := repo.ListDismissedCandidates(canceledCtx(t), 10, 0)
		require.ErrorIs(t, err, context.Canceled)
		_, err = repo.CountDismissedCandidates(canceledCtx(t))
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("dismissal cleanup rollback on delete and merge", func(t *testing.T) {
		for _, op := range []string{"delete", "merge"} {
			db := openRollbackDB(t)
			repo := NewActressRepository(db)
			src := models.Actress{FirstName: "Src", Origin: ActressOriginScrape}
			tgt := models.Actress{FirstName: "Tgt", Verified: true, Origin: ActressOriginUser}
			mustCreate(t, db, &src)
			require.NoError(t, repo.Create(t.Context(), &tgt))
			m := models.Movie{ContentID: "d-rb", ID: "D-RB", Actresses: []models.Actress{src}, RenderGeneration: 7}
			mustCreate(t, db, &m)
			cr := models.MovieCredit{MovieContentID: m.ContentID, ActressID: src.ID, OverrideName: "Local", UserOverride: true, Origin: string(models.CreditOriginUser)}
			mustCreate(t, db, &cr)
			mustCreate(t, db, &models.CreditCollision{CreditID: cr.ID, MovieContentID: m.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen}, &models.ActressTranslation{ActressID: src.ID, Language: "en"})
			require.NoError(t, repo.SetCandidateDismissed(t.Context(), src.ID, true))
			before := dbSnapshot(t, db)
			failTrigger(t, db, "rej_dism", "BEFORE DELETE", "actress_candidate_dismissals", "dismissal cleanup rejected")
			run := func() error {
				if op == "delete" {
					return repo.Delete(t.Context(), src.ID)
				}
				_, err := repo.Merge(t.Context(), tgt.ID, src.ID, nil)
				return err
			}
			requireTriggerErr(t, run(), "dismissal cleanup rejected")
			require.Equal(t, before, dbSnapshot(t, db))
			mustExec(t, db, "DROP TRIGGER rej_dism")
			require.NoError(t, run())
			_, err := repo.FindByID(t.Context(), src.ID)
			require.ErrorIs(t, err, ErrNotFound)
		}
	})
	t.Run("promote guards, ignored update, read fault, and writer upgrade race", func(t *testing.T) {
		closed := openTestDB(t)
		require.NoError(t, closed.Close())
		require.ErrorIs(t, NewActressRepository(closed).PromoteCandidate(t.Context(), 42, " ", "Last", " ", "t"), ErrInvalidLookup)
		for _, dismissed := range []bool{false, true} {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			c := models.Actress{FirstName: "Old", LastName: "Cand", JapaneseName: "旧名", Origin: ActressOriginScrape}
			mustCreate(t, db, &c)
			mustCreate(t, db, &models.ActressTranslation{ActressID: c.ID, Language: "en"})
			require.NoError(t, repo.SetCandidateDismissed(t.Context(), c.ID, dismissed))
			fault := errors.New("dismissal lookup unavailable")
			rem := registerTableCallback(t, db, "query", "actress_candidate_dismissals", func(tx *gorm.DB) { _ = tx.AddError(fault) })
			require.ErrorIs(t, repo.PromoteCandidate(t.Context(), c.ID, "New", "Cand", "新名", "t"), fault)
			rem()
			if dismissed {
				require.ErrorIs(t, repo.PromoteCandidate(t.Context(), c.ID, "New", "Cand", "新名", "t"), ErrCandidateDismissed)
				require.NoError(t, repo.SetCandidateDismissed(t.Context(), c.ID, false))
			}
			require.NoError(t, repo.PromoteCandidate(t.Context(), c.ID, "New", "Cand", "新名", "t"))
			require.Zero(t, mustCount(t, db, &models.ActressTranslation{}, "actress_id = ?", c.ID))
		}
		db := openTestDB(t)
		repo := NewActressRepository(db)
		c := models.Actress{FirstName: "Old", Origin: ActressOriginScrape}
		mustCreate(t, db, &c)
		ignoreTrigger(t, db, "ign_prom", "BEFORE UPDATE OF verified", "actresses")
		require.ErrorIs(t, repo.PromoteCandidate(t.Context(), c.ID, "New", "", "", ""), ErrCandidateAlreadyVerified)
		mustExec(t, db, "DROP TRIGGER ign_prom")
		require.NoError(t, repo.PromoteCandidate(t.Context(), c.ID, "New", "", "", ""))

		dbR, _ := openFileDB(t, "prom-race.db")
		sqlR, _ := dbR.DB.DB()
		sqlR.SetMaxOpenConns(2)
		rR := NewActressRepository(dbR)
		cand := models.Actress{FirstName: "Cand", LastName: "Before", Origin: ActressOriginScrape}
		m := models.Movie{ContentID: "pwu", ID: "pwu", RenderGeneration: 4}
		mustCreate(t, dbR, &cand, &m)
		mustCreate(t, dbR, &models.MovieCredit{MovieContentID: m.ContentID, ActressID: cand.ID})
		type ctxKey struct{}
		ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), ctxKey{}, true), 10*time.Second)
		defer cancel()
		readCh, releaseCh := make(chan struct{}), make(chan struct{})
		var once sync.Once
		registerTableCallbackAt(t, dbR, "query", "actresses", true, func(tx *gorm.DB) {
			if tx.Statement.Context.Value(ctxKey{}) == true {
				if l, ok := tx.Statement.Dest.(*models.Actress); ok && l.ID == cand.ID {
					once.Do(func() { close(readCh); <-releaseCh })
				}
			}
		})
		errCh := make(chan error, 1)
		go func() { errCh <- rR.PromoteCandidate(ctx, cand.ID, "Stale", "Req", "", "s") }()
		<-readCh
		require.NoError(t, rR.UpdateCanonicalFields(t.Context(), cand.ID, "Catalog", "Winner", "勝者", "w"))
		close(releaseCh)
		require.ErrorIs(t, <-errCh, ErrCandidateAlreadyVerified)
		var stored models.Actress
		require.NoError(t, dbR.First(&stored, cand.ID).Error)
		require.Equal(t, "Catalog", stored.FirstName)
	})
	t.Run("delete rollback on dirty, projection, delete, and translation", func(t *testing.T) {
		for _, failure := range []string{"dirty", "projection", "delete", "translation"} {
			db, _ := openFileDB(t, "del-"+failure+".db", "?_foreign_keys=0")
			repo := NewActressRepository(db)
			a := models.Actress{FirstName: "Rollback", LastName: failure, Verified: true, Origin: ActressOriginUser}
			tgt := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
			m := models.Movie{ContentID: "dr-" + failure, ID: "dr-" + failure, RenderGeneration: 4}
			mustCreate(t, db, &a, &tgt, &m)
			cr := models.MovieCredit{MovieContentID: m.ContentID, ActressID: a.ID, Origin: string(models.CreditOriginUser)}
			mustCreate(t, db, &cr)
			mustCreate(t, db, &models.ActressTranslation{ActressID: a.ID, Language: "en"}, &models.MovieCreditReassignment{MovieContentID: m.ContentID, SourceActressID: a.ID, TargetActressID: tgt.ID}, &models.CreditCollision{CreditID: cr.ID, MovieContentID: m.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen})
			mustExec(t, db, "INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", m.ContentID, a.ID)
			switch failure {
			case "dirty":
				failTrigger(t, db, "fd", "BEFORE UPDATE OF render_dirty", "movies")
			case "projection":
				failTrigger(t, db, "fp", "BEFORE DELETE", "movie_actresses")
			case "translation":
				failTrigger(t, db, "ft", "BEFORE DELETE", "actress_translations")
			default:
				injectDBError(t, db, "delete", "actresses", 1)
			}
			require.Error(t, repo.Delete(t.Context(), a.ID))
			require.EqualValues(t, 1, mustCount(t, db, &models.Actress{}, "id = ?", a.ID))
			require.EqualValues(t, 1, mustCount(t, db, &models.ActressTranslation{}, "actress_id = ?", a.ID))
			require.EqualValues(t, 1, mustCount(t, db, &models.MovieCredit{}, "actress_id = ?", a.ID))
		}
	})
	t.Run("affected movie union drop and quarantine propagation errors", func(t *testing.T) {
		ops := []struct {
			name string
			run  func(*ActressRepository, models.Actress) error
		}{
			{"update", func(r *ActressRepository, a models.Actress) error {
				a.FirstName = "C"
				return r.Update(t.Context(), &a)
			}},
			{"rename", func(r *ActressRepository, a models.Actress) error {
				return r.RenameNameFields(t.Context(), a.ID, "C", "", "")
			}},
			{"delete", func(r *ActressRepository, a models.Actress) error { return r.Delete(t.Context(), a.ID) }},
			{"canonical", func(r *ActressRepository, a models.Actress) error {
				return r.UpdateCanonicalFields(t.Context(), a.ID, "C", "", "", "")
			}},
			{"import", func(r *ActressRepository, a models.Actress) error {
				a.FirstName = "I"
				return r.ImportUpsert(t.Context(), &a)
			}},
		}
		for _, tc := range ops {
			db := openTestDB(t)
			orig := models.Actress{DMMID: 91001, FirstName: "Orig", Origin: ActressOriginScrape}
			mustCreate(t, db, &orig)
			dropTable(t, db, "movie_actresses")
			require.ErrorContains(t, tc.run(NewActressRepository(db), orig), "movie_actresses")
		}
		propDB := func() *DB {
			db := openTestDB(t)
			repos := db.Repositories()
			mustCreate(t, db, &models.Actress{JapaneseName: "確定名", Verified: true, Origin: ActressOriginUser})
			_, err := repos.MovieRepo.UpsertWithTranslations(t.Context(), creditMovie("pf", []models.MovieCredit{{CreditedName: "舞台名", CreditedJapaneseName: "舞台名", Scraped: models.Actress{DMMID: 991003, JapaneseName: "舞台名"}}}), nil, nil)
			require.NoError(t, err)
			return db
		}
		for _, kind := range []string{"collect-q", "collect-u", "remove", "restore", "dirty"} {
			db := propDB()
			ar := NewActressAliasRepository(db)
			if kind == "collect-u" || kind == "restore" {
				require.NoError(t, ar.Upsert(t.Context(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"}))
			}
			switch kind {
			case "collect-q", "collect-u":
				injectDBError(t, db, "query", "movie_credits", 1)
			case "remove":
				injectRawErr(t, db, "DELETE FROM movie_actresses")
			case "restore":
				injectRawErr(t, db, "INSERT OR IGNORE INTO movie_actresses")
			case "dirty":
				injectDBError(t, db, "update", "movies", 1)
			}
			if kind == "collect-u" || kind == "restore" {
				require.Error(t, ar.Delete(t.Context(), "舞台名"))
			} else {
				require.Error(t, ar.Upsert(t.Context(), &models.ActressAlias{AliasName: "舞台名", CanonicalName: "確定名"}))
			}
		}
		db, svc, _, col := collisionFixture(t)
		dropTable(t, db, "movie_actresses")
		_, err := svc.Resolve(t.Context(), col.ID, models.CollisionResolutionKeepIdentity, 0)
		require.ErrorContains(t, err, "movie_actresses")
	})
}
