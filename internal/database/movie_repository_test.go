package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

func TestMovieRepository_CRUDTagsAndTranslations(t *testing.T) {
	ctx := context.Background()
	t.Run("basic CRUD, ensure actresses, and movieEntityID", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieRepository(db)
		assert.Equal(t, "ABC-123", movieEntityID(&models.Movie{ID: "ABC-123"}))
		m := createTestMovie("IPX-010")
		require.NoError(t, repo.Create(ctx, m))
		assert.Error(t, repo.Create(ctx, createTestMovie("IPX-010")))
		m.Title, m.Runtime = "Updated Title", 150
		require.NoError(t, repo.Update(ctx, m))
		found, err := repo.FindByID(ctx, "IPX-010")
		require.NoError(t, err)
		assert.Equal(t, "Updated Title", found.Title)
		assert.NoError(t, repo.Delete(ctx, "NONEXISTENT-999"))
		list, err := repo.List(ctx, 10, 0)
		require.NoError(t, err)
		assert.Len(t, list, 1)
		_, err = repo.Upsert(ctx, &models.Movie{Title: "No IDs"})
		assert.ErrorContains(t, err, "content_id is required")
		m1, m2 := createTestMovie("IPX-082"), createTestMovie("IPX-083")
		m1.Actresses = []models.Actress{{JapaneseName: "山田太郎", FirstName: "Taro", LastName: "Yamada"}}
		m2.Actresses = []models.Actress{{JapaneseName: "山田太郎", FirstName: "Diff", LastName: "Name"}}
		_, err = repo.Upsert(ctx, m1)
		require.NoError(t, err)
		_, err = repo.Upsert(ctx, m2)
		require.NoError(t, err)
		f1, _ := repo.FindByID(ctx, "IPX-082")
		f2, _ := repo.FindByID(ctx, "IPX-083")
		assert.Equal(t, f1.Actresses[0].ID, f2.Actresses[0].ID)
		m3 := createTestMovie("IPX-084")
		m3.Actresses = []models.Actress{{}}
		_, err = repo.Upsert(ctx, m3)
		require.NoError(t, err)
		f3, _ := repo.FindByID(ctx, "IPX-084")
		assert.Empty(t, f3.Actresses)
		assert.NoError(t, newMovieTranslationRepository(db).Delete(ctx, "NONE", "xx"))
		dbC := openTestDB(t)
		mc := createTestMovie("IPX-031")
		mc.ContentID = "credit-query-failure"
		require.NoError(t, NewMovieRepository(dbC).Create(ctx, mc))
		dropTable(t, dbC, "movie_credits")
		_, err = NewMovieRepository(dbC).FindByContentID(ctx, mc.ContentID)
		require.ErrorContains(t, err, "list credits for movie credit-query-failure")
	})
	t.Run("movie tag lifecycle, canonicalization, and concurrency", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieTagRepository(db)
		require.NoError(t, NewMovieRepository(db).Create(ctx, createTestMovie("TAG-UNC-001")))
		require.NoError(t, repo.AddTag(ctx, "tag-unc-001", "watched"))
		assert.Error(t, repo.AddTag(ctx, "tag-unc-001", "watched"))
		require.NoError(t, repo.AddTag(ctx, "tag-unc-001", "favorite"))
		tags, err := repo.GetTagsForMovie(ctx, "tag-unc-001")
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"favorite", "watched"}, tags)
		require.NoError(t, repo.RemoveTag(ctx, "tag-unc-001", "watched"))
		mIDs, _ := repo.GetMoviesWithTag(ctx, "favorite")
		assert.Contains(t, mIDs, "tag-unc-001")
		pag, _ := repo.ListTagsPaginated(ctx, 10, 0)
		assert.NotEmpty(t, pag)
		all, _ := repo.ListAll(ctx)
		assert.NotEmpty(t, all)
		c1, _ := repo.ListAllChunked(ctx, 100)
		c2, _ := repo.ListAllChunked(ctx, 0)
		assert.NotEmpty(t, c1)
		assert.NotEmpty(t, c2)
		uniq, _ := repo.GetUniqueTagsList(ctx)
		assert.Contains(t, uniq, "favorite")
		require.NoError(t, repo.RemoveAllTags(ctx, "tag-unc-001"))
		key, err := resolveMovieTagKey(db.DB, "")
		require.NoError(t, err)
		require.Equal(t, movieTagKey{}, key)
		mustCreate(t, db, &models.Movie{ContentID: "leg-add", ID: "LEG-ADD"}, &models.MovieTag{MovieID: "LEG-ADD", Tag: "existing"})
		require.NoError(t, repo.AddTag(ctx, "LEG-ADD", "existing"))
		mustCreate(t, db, &models.Movie{ContentID: "aa", ID: "AMB"}, &models.Movie{ContentID: "ab", ID: "AMB"})
		_, err = repo.GetTagsForMovie(ctx, "AMB")
		require.ErrorContains(t, err, "ambiguous")
		for _, op := range []string{"add", "remove", "read", "resolve"} {
			dbE := openTestDB(t)
			dropTable(t, dbE, "movies")
			rE := NewMovieTagRepository(dbE)
			switch op {
			case "add":
				err = rE.AddTag(ctx, "k", "t")
			case "remove":
				err = rE.RemoveTag(ctx, "k", "t")
			case "read":
				_, err = rE.GetTagsForMovie(ctx, "k")
			case "resolve":
				_, err = resolveMovieTagKey(dbE.DB, "k")
			}
			require.Error(t, err)
		}
		dbL := openTestDB(t)
		mustCreate(t, dbL, &models.Movie{ContentID: "lc", ID: "LC"})
		dropTable(t, dbL, "movie_tags")
		require.Error(t, NewMovieTagRepository(dbL).AddTag(ctx, "LC", "t"))
		for _, tc := range []struct {
			sql   string
			canon bool
		}{
			{"CREATE TRIGGER f BEFORE DELETE ON movie_tags BEGIN SELECT RAISE(ABORT, 'd'); END", true},
			{"CREATE TRIGGER f BEFORE UPDATE OF movie_id ON movie_tags BEGIN SELECT RAISE(ABORT, 'u'); END", false},
		} {
			dbN := openTestDB(t)
			mustCreate(t, dbN, &models.Movie{ContentID: "nc", ID: "NC"}, &models.MovieTag{MovieID: "NC", Tag: "t"})
			if tc.canon {
				mustCreate(t, dbN, &models.MovieTag{MovieID: "nc", Tag: "t"})
			}
			mustExec(t, dbN, tc.sql)
			require.Error(t, NewMovieTagRepository(dbN).RemoveTag(ctx, "NC", "missing"))
		}
		dbV := openTestDB(t)
		mustCreate(t, dbV, &models.Movie{ContentID: "vc", ID: "VC"})
		mustExec(t, dbV, "CREATE TRIGGER v BEFORE UPDATE OF render_generation ON movies BEGIN DELETE FROM movies WHERE content_id = OLD.content_id; SELECT RAISE(IGNORE); END")
		require.Error(t, NewMovieTagRepository(dbV).AddTag(ctx, "VC", "t"))

		dbConc, _ := openFileDB(t, "tags.sqlite")
		mustCreate(t, dbConc, &models.Movie{ContentID: "tc", ID: "TC"})
		rConc := NewMovieTagRepository(dbConc)
		start := make(chan struct{})
		errs := make(chan error, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) { defer wg.Done(); <-start; errs <- rConc.AddTag(ctx, "TC", fmt.Sprintf("tag-%d", i)) }(i)
		}
		close(start)
		wg.Wait()
		close(errs)
		for e := range errs {
			require.NoError(t, e)
		}
		gotT, _ := rConc.GetTagsForMovie(ctx, "tc")
		require.Len(t, gotT, 8)
	})
	t.Run("duplicate races, forced refresh, and delete rollbacks", func(t *testing.T) {
		db := openTestDB(t)
		mr, tr := NewMovieRepository(db), newMovieTranslationRepository(db)
		m := createTestMovie("IPX-RACE-TX-001")
		require.NoError(t, mr.Create(ctx, m))
		ins := false
		rem := registerTableCallback(t, db, "create", "movie_translations", func(tx *gorm.DB) {
			if !ins {
				if d, ok := tx.Statement.Dest.(*models.MovieTranslation); ok {
					ins = true
					_ = db.DB.Exec("INSERT INTO movie_translations (movie_id, language, title, created_at, updated_at) VALUES (?, ?, 's', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)", d.MovieID, d.Language).Error
					_ = tx.AddError(gorm.ErrDuplicatedKey)
				}
			}
		})
		require.NoError(t, tr.UpsertTx(db.DB, &models.MovieTranslation{MovieID: m.ContentID, Language: "en", Title: "Updated"}))
		rem()
		insA := false
		remA := registerTableCallback(t, db, "create", "actresses", func(tx *gorm.DB) {
			if !insA {
				if d, ok := tx.Statement.Dest.(*models.Actress); ok {
					insA = true
					_ = db.DB.Exec("INSERT INTO actresses (dmm_id, japanese_name, first_name, last_name, thumb_url, created_at, updated_at) VALUES (0, '', ?, ?, '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)", d.FirstName, d.LastName).Error
					_ = tx.AddError(gorm.ErrDuplicatedKey)
				}
			}
		})
		as := []models.Actress{{FirstName: "Retry", LastName: "Pair", ThumbURL: "https://e.com/p.jpg"}}
		require.NoError(t, mr.upserter.ensureActressesExistTx(db.DB, as))
		remA()
		assert.NotZero(t, as[0].ID)

		for _, tbl := range []string{"movie_actresses", "movie_translations", "movie_tags"} {
			dbD := openTestDB(t)
			mD := createTestMovie("IPX-DEL-" + tbl)
			_, _ = NewMovieRepository(dbD).Upsert(ctx, mD)
			dropTable(t, dbD, tbl)
			require.Error(t, NewMovieRepository(dbD).Delete(ctx, mD.ID))
		}
		dbE := openTestDB(t)
		mustExec(t, dbE, "INSERT INTO movies (content_id, id, created_at, updated_at) VALUES ('', 'EMPTY-CID', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)")
		require.NoError(t, NewMovieRepository(dbE).Delete(ctx, "EMPTY-CID"))
		for _, tc := range []struct{ tbl, key, want string }{
			{"movie_genres", "movie_content_id", "clear genres for movie"},
			{"movies", "content_id", "delete movie"},
		} {
			dbRB := openRollbackDB(t)
			a, g := models.Actress{FirstName: "P", Verified: true}, models.Genre{Name: "G"}
			mustCreate(t, dbRB, &a, &g, &models.Movie{ContentID: "drb", ID: "DRB", Actresses: []models.Actress{a}, Genres: []models.Genre{g}})
			failTrigger(t, dbRB, "fdrb", "BEFORE DELETE", tc.tbl, "movie delete rejected")
			err := NewMovieRepository(dbRB).Delete(ctx, "DRB")
			require.ErrorContains(t, err, tc.want)
			requireTriggerErr(t, err, "movie delete rejected")
		}
		dbFR := openTestDB(t)
		stored, _ := NewMovieRepository(dbFR).Upsert(ctx, &models.Movie{ContentID: "original001", ID: "ORIGINAL-001", Title: "Original"})
		pend := stored.Clone()
		pend.RequireExactContentID, pend.RefreshMovieID, pend.RefreshExpectedContentID = true, stored.ID, stored.ContentID
		remFR := registerTableCallbackAt(t, dbFR, "query", "", true, func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "content_id <> ") {
				_ = tx.AddError(assert.AnError)
			}
		})
		_, err := NewMovieRepository(dbFR).Upsert(ctx, pend)
		remFR()
		require.ErrorIs(t, err, assert.AnError)
		_, err = NewMovieRepository(dbFR).Upsert(ctx, &models.Movie{ContentID: stored.ContentID, ID: stored.ID, Title: "Updated", RefreshMovieID: stored.ID})
		require.NoError(t, err)
		for _, tc := range []struct {
			a, b string
			want bool
		}{
			{"1fsdss781", "1fsdss00781", true}, {"1FSDSS00781", "1fsdss781", true},
			{"436abf00030", "118abf030", false}, {"1start276", "1start00276v", false}, {"", "1fsdss781", false},
		} {
			assert.Equal(t, tc.want, sameDMMContentIDIgnoringPadding(tc.a, tc.b))
		}
		const srcURL = "https://video.dmm.co.jp/av/content/?id=1fsvss00004"
		for _, tc := range []struct {
			exp, sURL, iURL  string
			competing, allow bool
		}{
			{"fsvss00004", srcURL, srcURL + "&ref=s", false, true}, {"", srcURL + "&ref=s", srcURL, false, true},
			{"fsvss00004", srcURL, srcURL + "0", false, false}, {"", "", srcURL, false, false},
			{"fsvss00004", strings.Replace(srcURL, "video.dmm.co.jp", "example.org", 1), srcURL, false, false},
			{"fsvss00004", srcURL, srcURL, true, false},
		} {
			dbL := openTestDB(t)
			rL := NewMovieRepository(dbL)
			st, _ := rL.Upsert(ctx, &models.Movie{ID: "FSVSS-004", ContentID: "fsvss00004", SourceName: "dmm", SourceURL: tc.sURL})
			if tc.competing {
				_, _ = rL.Upsert(ctx, &models.Movie{ID: "OTHER", ContentID: "1fsvss00004"})
			}
			_, err := rL.Upsert(ctx, &models.Movie{ID: st.ID, ContentID: "1fsvss00004", SourceName: "dmm", SourceURL: tc.iURL, RequireExactContentID: true, RefreshMovieID: st.ID, RefreshExpectedContentID: tc.exp})
			if tc.allow {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrMovieContentIDConflict)
			}
		}
	})
}

type movieTranslationLookupRendezvous struct {
	logger.Interface
	miss, writerDone chan struct{}
	once             sync.Once
	duplicates       atomic.Int32
}

func (l *movieTranslationLookupRendezvous) Trace(ctx context.Context, begin time.Time, sqlFn func() (string, int64), err error) {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		l.duplicates.Add(1)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if q, _ := sqlFn(); strings.Contains(q, "`movie_translations`") {
			l.once.Do(func() {
				close(l.miss)
				select {
				case <-l.writerDone:
				case <-ctx.Done():
				}
			})
		}
	}
	l.Interface.Trace(ctx, begin, sqlFn, err)
}

type titleLegacyRepository struct {
	MovieRepositoryInterface
	got *models.Movie
}

func (r *titleLegacyRepository) UpsertWithTranslations(_ context.Context, m *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	r.got = m.Clone()
	return m, nil
}

func TestMovieRepository_CreditsOrderDisplayTitleAndPersistence(t *testing.T) {
	ctx := context.Background()
	t.Run("actress order, transfer, and rollbacks", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieRepository(db)
		actors := []models.Actress{{FirstName: "Alpha", Verified: true}, {FirstName: "Beta", Verified: true}, {FirstName: "Gamma", Verified: true}}
		require.NoError(t, db.Create(&actors).Error)
		a, b, c := actors[0], actors[1], actors[2]
		orig, err := repo.Upsert(ctx, creditMovie("ord", []models.MovieCredit{{ActressID: a.ID}, {ActressID: b.ID}}))
		require.NoError(t, err)
		edit := func(m *models.Movie, order string, cast ...models.Actress) *models.Movie {
			in := m.Clone()
			in.Credits, in.ActressOrder, in.Actresses = nil, order, cast
			sv, err := repo.Upsert(ctx, in)
			require.NoError(t, err)
			return sv
		}
		nat := edit(orig, "manual", a, b)
		require.Equal(t, 0, *nat.Credits[0].ManualOrder)
		rev := edit(nat, "manual", b, a)
		require.Equal(t, 1, *rev.Credits[0].ManualOrder)
		ref, _ := repo.Upsert(ctx, creditMovie("ord", []models.MovieCredit{{ActressID: c.ID}, {ActressID: a.ID}, {ActressID: b.ID}}))
		require.Nil(t, ref.Credits[0].ManualOrder)
		reset := edit(ref, "reset", b, a, c)
		require.Nil(t, reset.Credits[0].ManualOrder)
		for _, tc := range []struct {
			order string
			cast  []models.Actress
		}{
			{"random", []models.Actress{a, b}}, {"manual", nil}, {"reset", nil}, {"manual", []models.Actress{a, {}}},
			{"manual", []models.Actress{b, b}}, {"manual", []models.Actress{a, {FirstName: a.FirstName}}}, {"manual", []models.Actress{a, {ID: 999, FirstName: "U"}}},
		} {
			in := reset.Clone()
			in.ActressOrder, in.Actresses, in.Credits = tc.order, tc.cast, nil
			_, err := repo.Upsert(ctx, in)
			require.ErrorIs(t, err, ErrInvalidActressOrder)
		}
		for _, method := range []string{"merge", "reassign"} {
			dbT := openTestDB(t)
			s, tg := models.Actress{FirstName: "S", Verified: true}, models.Actress{FirstName: "T", Verified: true}
			mustCreate(t, dbT, &s, &tg, &models.Movie{ID: "tr", ContentID: "tr"})
			rank := 0
			crs := []models.MovieCredit{{MovieContentID: "tr", ActressID: s.ID, ManualOrder: &rank}, {MovieContentID: "tr", ActressID: tg.ID, OrderIndex: 1}}
			require.NoError(t, dbT.Create(&crs).Error)
			if method == "merge" {
				_, err = NewActressRepository(dbT).MergeWithOptions(ctx, tg.ID, s.ID, ActressMergeOptions{Policy: MergePolicyPreserveTarget})
			} else {
				crs[0].ManualOrder = nil
				err = NewMovieCreditRepository(dbT).ReassignCredit(ctx, &crs[0], tg.ID)
			}
			require.NoError(t, err)
			saved, _ := NewMovieCreditRepository(dbT).ListByMovie(ctx, "tr")
			require.Equal(t, &rank, saved[0].ManualOrder)
		}
		cast := []models.Actress{{ID: 1, FirstName: "F", Verified: true}}
		require.ErrorIs(t, applyActressOrderTx(db.DB, "manual", cast, nil, nil), ErrInvalidActressOrder)
		require.ErrorIs(t, applyActressOrderTx(db.DB, "manual", cast, cast, nil), ErrInvalidActressOrder)
		require.ErrorIs(t, applyActressOrderTx(db.DB, "manual", nil, nil, []models.MovieCredit{{ActressID: 1, Actress: &cast[0]}}), ErrInvalidActressOrder)
		failTrigger(t, db, "rej_rk", "BEFORE UPDATE OF manual_order", "movie_credits", "rejected rank")
		in := nat.Clone()
		in.Credits, in.ActressOrder, in.Actresses = nil, "manual", []models.Actress{a, b}
		_, err = repo.Upsert(ctx, in)
		require.ErrorContains(t, err, "rejected rank")
	})
	t.Run("AddUserCredit validation and storage failures", func(t *testing.T) {
		db := openTestDB(t)
		a := models.Actress{FirstName: "V", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &a, &models.Actress{FirstName: "C"}, &models.Movie{ContentID: "one", ID: "DUP"}, &models.Movie{ContentID: "two", ID: "DUP"}, &models.Movie{ContentID: "DUP", ID: "u"})
		repo := NewMovieCreditRepository(db)
		for _, tc := range []struct {
			m    string
			a    uint
			want error
		}{
			{" ", a.ID, ErrInvalidLookup}, {"one", 0, ErrInvalidLookup}, {"abs", a.ID, ErrNotFound},
			{"one", 99999, ErrNotFound}, {"one", 2, ErrMovieCreditUnverified}, {"DUP", a.ID, ErrMovieCreditAmbiguous},
		} {
			_, err := repo.AddUserCredit(ctx, tc.m, tc.a)
			require.ErrorIs(t, err, tc.want)
		}
		seedArtifactMovie(t, db, "rest", 2, false)
		orig := models.MovieCredit{MovieContentID: "rest", ActressID: a.ID, Origin: "scrape", OverrideName: "Custom", UserOverride: true}
		mustCreate(t, db, &orig)
		res, err := repo.AddUserCredit(ctx, "rest", a.ID)
		require.NoError(t, err)
		require.Equal(t, "Custom", res.OverrideName)
		require.NoError(t, db.Model(&orig).Update("suppressed", true).Error)
		_, err = repo.AddUserCredit(ctx, "rest", a.ID)
		require.ErrorIs(t, err, ErrMovieCreditSuppressed)
		leg := models.Movie{ID: "leg-nc", Title: "L"}
		require.NoError(t, NewMovieRepository(db).Create(ctx, &leg))
		_, err = repo.AddUserCredit(ctx, "leg-nc", a.ID)
		require.ErrorIs(t, err, ErrInvalidLookup)
		orderQ := func(tx *gorm.DB) bool {
			return tx.Statement.Table == "movie_credits" && len(tx.Statement.Selects) == 1 && tx.Statement.Selects[0] == "COALESCE(MAX(order_index), -1) + 1"
		}
		for _, tc := range []struct {
			name, op string
			exist    bool
			occ      int
			match    func(*gorm.DB) bool
		}{
			{"write adm", "raw", false, 1, func(tx *gorm.DB) bool {
				return strings.HasPrefix(tx.Statement.SQL.String(), "UPDATE movies SET content_id = content_id WHERE 0")
			}},
			{"movie", "query", false, 1, func(tx *gorm.DB) bool { _, ok := tx.Statement.Dest.(*[]models.Movie); return ok }},
			{"actress", "query", false, 1, func(tx *gorm.DB) bool { _, ok := tx.Statement.Dest.(*models.Actress); return ok }},
			{"legacy cast", "query", false, 1, func(tx *gorm.DB) bool { return tx.Statement.Table == "actresses" && len(tx.Statement.Joins) > 0 }},
			{"legacy ord", "row", false, 1, orderQ},
			{"legacy cr", "create", false, 1, func(tx *gorm.DB) bool {
				c, ok := tx.Statement.Dest.(*models.MovieCredit)
				return ok && c.LegacyInferred
			}},
			{"exist cr", "query", true, 1, func(tx *gorm.DB) bool {
				_, ok := tx.Statement.Dest.(*models.MovieCredit)
				return ok && len(tx.Statement.Preloads) == 0
			}},
			{"own upd", "update", true, 1, func(tx *gorm.DB) bool { return tx.Statement.Table == "movie_credits" }},
			{"new ord", "row", false, 2, orderQ},
			{"new cr", "create", false, 1, func(tx *gorm.DB) bool {
				c, ok := tx.Statement.Dest.(*models.MovieCredit)
				return ok && !c.LegacyInferred
			}},
			{"proj ins", "raw", false, 1, func(tx *gorm.DB) bool {
				return strings.HasPrefix(tx.Statement.SQL.String(), "INSERT OR IGNORE INTO movie_actresses")
			}},
			{"quarantine", "query", false, 1, func(tx *gorm.DB) bool { return tx.Statement.Table == "actress_quarantine_state" }},
			{"snapshot", "query", false, 1, func(tx *gorm.DB) bool {
				_, ok := tx.Statement.Dest.(*models.MovieCredit)
				return ok && len(tx.Statement.Preloads) > 0
			}},
		} {
			dbF := openTestDB(t)
			l, ad := models.Actress{FirstName: "L", Verified: true}, models.Actress{FirstName: "A", Verified: true}
			mustCreate(t, dbF, &l, &ad)
			seedArtifactMovie(t, dbF, "csf", 7, false)
			mustExec(t, dbF, "INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES ('csf', ?)", l.ID)
			if tc.exist {
				mustCreate(t, dbF, &models.MovieCredit{MovieContentID: "csf", ActressID: ad.ID, Origin: "scrape"})
			}
			inj := errors.New("inj")
			seen := 0
			registerTableCallback(t, dbF, tc.op, "", func(tx *gorm.DB) {
				if tc.match(tx) {
					if seen++; seen == tc.occ {
						_ = tx.AddError(inj)
					}
				}
			})
			_, err := NewMovieCreditRepository(dbF).AddUserCredit(ctx, "csf", ad.ID)
			require.ErrorIs(t, err, inj, tc.name)
		}
	})
	t.Run("display title, prepare, duplicate recovery, and translation race", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieRepository(db)
		canon := models.Actress{FirstName: "C", LastName: "P", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, db, &canon)
		m, _ := repo.Upsert(ctx, &models.Movie{ID: "TITLE-001", Title: "Base", DisplayTitle: "Old", Actresses: []models.Actress{canon}})
		m.SkipCreditReconcile = true
		saved, err := UpsertWithDisplayTitle(ctx, repo, m, nil, nil, func(_ context.Context, l *models.Movie) string {
			return l.Credits[0].Actress.FullName() + " " + l.Title
		})
		require.NoError(t, err)
		require.Equal(t, "P C Base", saved.DisplayTitle)
		lr := &titleLegacyRepository{}
		_, err = UpsertWithDisplayTitle(ctx, lr, &models.Movie{Title: "B"}, nil, nil, func(context.Context, *models.Movie) string { return "D" })
		require.NoError(t, err)
		require.Equal(t, "D", lr.got.DisplayTitle)
		for _, stage := range []string{"title write", "render invalidation", "render state reload"} {
			dbT := openTestDB(t)
			rT := NewMovieRepository(dbT)
			orig, _ := rT.Upsert(ctx, &models.Movie{ID: "TF", Title: "B", DisplayTitle: "BD"})
			cand := orig.Clone()
			cand.Title = "A"
			rendered := false
			op := "query"
			if stage == "title write" {
				op = "update"
			}
			registerTableCallback(t, dbT, op, "movies", func(tx *gorm.DB) {
				if rendered && (stage == "title write" || (stage == "render invalidation" && len(tx.Statement.Selects) == 0) || (stage == "render state reload" && strings.Join(tx.Statement.Selects, ",") == "render_dirty,render_generation")) {
					_ = tx.AddError(errors.New("tf"))
				}
			})
			_, err := UpsertWithDisplayTitle(ctx, rT, cand, nil, nil, func(context.Context, *models.Movie) string { rendered = true; return "AD" })
			require.ErrorContains(t, err, "tf")
		}
		dbR, _ := openFileDB(t, "race.db")
		mv := createTestMovie("MT-RACE")
		require.NoError(t, NewMovieRepository(dbR).Create(ctx, mv))
		gate := &movieTranslationLookupRendezvous{Interface: dbR.Config.Logger, miss: make(chan struct{}), writerDone: make(chan struct{})}
		pool, _ := dbR.DB.DB()
		fac, _ := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{TranslateError: true, Logger: gate, NowFunc: dbR.Config.NowFunc})
		ord, comp := newMovieTranslationRepository(dbR), newMovieTranslationRepository(&DB{DB: fac})
		failTrigger(t, dbR, "rmt", "BEFORE UPDATE", "movie_translations", "policy")
		wCh := make(chan error, 1)
		go func() {
			defer close(gate.writerDone)
			<-gate.miss
			wCh <- ord.Upsert(ctx, &models.MovieTranslation{MovieID: mv.ContentID, Language: "en", Title: "Win"})
		}()
		err = comp.Upsert(ctx, &models.MovieTranslation{MovieID: mv.ContentID, Language: "en", Title: "Lose"})
		require.NoError(t, <-wCh)
		require.ErrorContains(t, err, "policy")
		dbU := openTestDB(t)
		um := createTestMovie("UNRES")
		um.Genres, um.Actresses = []models.Genre{{Name: "ug"}}, []models.Actress{{JapaneseName: "未"}}
		prep, err := prepareMovieForUpsert(dbU.DB, um, []models.GenreTranslationData{{GenreIndex: 0, Language: "en"}}, []models.ActressTranslationData{{ActressIndex: 0, Language: "en"}})
		require.NoError(t, err)
		require.NoError(t, persistTranslations(dbU.DB, dbU, prep, nil))
		require.Zero(t, mustCount(t, dbU, &models.GenreTranslation{}))
		dbP := openTestDB(t)
		pm := createTestMovie("RES-001")
		pm.Genres, pm.Actresses = []models.Genre{{Name: "rg"}}, []models.Actress{{DMMID: 88001, JapaneseName: "識別"}, {FirstName: "N", LastName: "M", JapaneseName: "名"}}
		_, _ = NewMovieRepository(dbP).Upsert(ctx, pm)
		in := models.Movie{ContentID: pm.ContentID, ID: pm.ID, Genres: []models.Genre{{Name: "rg"}}, Actresses: []models.Actress{{DMMID: 88001}, {FirstName: "N", LastName: "M", JapaneseName: "名"}}}
		_, err = prepareMovieForUpsert(dbP.DB, &in, []models.GenreTranslationData{{GenreIndex: 0, Language: "en"}}, []models.ActressTranslationData{{ActressIndex: 0, Language: "en"}})
		require.NoError(t, err)
		require.NotZero(t, in.Genres[0].ID)
	})
	t.Run("persistence rollback, credit errors, legacy edits, and projections", func(t *testing.T) {
		for _, tc := range []struct {
			name, want string
			prep       func(*models.Movie)
			match      func(*gorm.DB) bool
		}{
			{"display fallback", "find movie PERSIST", func(m *models.Movie) { m.ContentID = "nope" }, func(tx *gorm.DB) bool {
				w, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
				if !ok || tx.Statement.Table != "movies" {
					return false
				}
				for _, e := range w.Exprs {
					if ex, ok := e.(clause.Expr); ok && ex.SQL == "id = ?" {
						return true
					}
				}
				return false
			}},
			{"legacy actress pk", "ensure actresses", func(m *models.Movie) { m.Credits = nil }, func(tx *gorm.DB) bool {
				_, ok := tx.Statement.Dest.(*models.Actress)
				return ok && strings.Contains(tx.Statement.SQL.String(), "WHERE `actresses`.`id` = ?")
			}},
			{"trans identity", "reload resolved credit actresses", nil, func(tx *gorm.DB) bool {
				w, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
				if !ok || tx.Statement.Table != "actresses" {
					return false
				}
				for _, e := range w.Exprs {
					if ex, ok := e.(clause.Expr); ok && ex.SQL == "id IN ?" {
						return true
					}
				}
				return false
			}},
			{"genre carry", "reload genres", nil, func(tx *gorm.DB) bool {
				return tx.Statement.Table == "genres" && strings.Contains(tx.Statement.SQL.String(), "JOIN `movie_genres`")
			}},
			{"actress carry", "reload actresses", nil, func(tx *gorm.DB) bool {
				return tx.Statement.Table == "actresses" && strings.Contains(tx.Statement.SQL.String(), "JOIN `movie_actresses`")
			}},
			{"movie reload", "reload movie", nil, func(tx *gorm.DB) bool {
				m, ok := tx.Statement.Dest.(*models.Movie)
				return ok && m.Title == "U" && len(tx.Statement.Preloads) == 3
			}},
		} {
			db := openTestDB(t)
			a, g := models.Actress{DMMID: 879001, LastName: "C", FirstName: "P", Verified: true, Origin: ActressOriginUser}, models.Genre{Name: "OG"}
			mustCreate(t, db, &a, &g)
			mustCreate(t, db, &models.Movie{ContentID: "persist", ID: "PERSIST", Title: "O", Actresses: []models.Actress{a}, Genres: []models.Genre{g}}, &models.Movie{ContentID: "other", ID: "OTHER", Title: "Keep"})
			before := dbSnapshot(t, db)
			in := &models.Movie{ContentID: "persist", ID: "PERSIST", Title: "U", Genres: []models.Genre{{Name: "NG"}}, Actresses: []models.Actress{a}, Credits: []models.MovieCredit{{ActressID: a.ID, CreditedName: "NS", Source: "t", Origin: "scrape", Scraped: a}}}
			if tc.prep != nil {
				tc.prep(in)
			}
			fired := false
			rem := registerTableCallbackAt(t, db, "query", "", true, func(tx *gorm.DB) {
				if !fired && tx.Error == nil && tc.match(tx) {
					fired = true
					_ = tx.AddError(errors.New("mp read fail"))
				}
			})
			_, err := creditUpserter(db).UpsertWithTranslations(ctx, in, []models.GenreTranslationData{{GenreIndex: 0, Language: "en"}}, []models.ActressTranslationData{{ActressIndex: 0, Language: "en"}})
			rem()
			require.ErrorContains(t, err, tc.want, tc.name)
			assert.Equal(t, before, dbSnapshot(t, db), tc.name)
		}
		for _, tc := range []struct {
			name string
			run  func(t *testing.T, db *DB) error
		}{
			{"credit_list", func(t *testing.T, db *DB) error {
				dropTable(t, db, "movie_credits")
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{}})
			}},
			{"col_list", func(t *testing.T, db *DB) error {
				dropTable(t, db, "credit_collisions")
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{}})
			}},
			{"id_err", func(t *testing.T, db *DB) error {
				injectTableError(t, db, "query", "actresses", errors.New("e"))
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{{CreditedName: "N"}}})
			}},
			{"id_col_rec", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"})
				injectDBError(t, db, "update", "credit_collisions", 1)
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{{CreditedName: "N"}}})
			}},
			{"upsert_pub", func(t *testing.T, db *DB) error {
				injectTableError(t, db, "create", "movie_credits", errors.New("e"))
				_, e := NewMovieRepository(db).UpsertWithTranslations(ctx, creditMovie("cwe", []models.MovieCredit{{CreditedName: "N"}}), nil, nil)
				return e
			}},
			{"ambig_col", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &models.Actress{JapaneseName: "同", FirstName: "1", Verified: true}, &models.Actress{JapaneseName: "同", FirstName: "2", Verified: true})
				injectTableError(t, db, "create", "credit_collisions", errors.New("e"))
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{{CreditedName: "同", Scraped: models.Actress{JapaneseName: "同"}}}})
			}},
			{"del_cols", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "A", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape"})
				injectRawErr(t, db, "DELETE FROM credit_collisions")
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{}})
			}},
			{"rep_assoc", func(t *testing.T, db *DB) error {
				a := models.Actress{DMMID: 7302, FirstName: "N", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				injectTableError(t, db, "create", "movie_actresses", errors.New("e"))
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{{CreditedName: "N", Scraped: models.Actress{DMMID: 7302}}}})
			}},
			{"close_cols", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "A", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape"})
				injectTableError(t, db, "update", "credit_collisions", errors.New("e"))
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{}})
			}},
			{"del_cr", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "A", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape"})
				injectTableError(t, db, "delete", "movie_credits", errors.New("e"))
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{}})
			}},
			{"pres_reload", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "R", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: string(models.CreditOriginUser)})
				injectDBError(t, db, "query", "movie_credits", 2)
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m"})
			}},
			{"reassign_tgt", func(t *testing.T, db *DB) error {
				s, tg := models.Actress{FirstName: "S", Verified: true}, models.Actress{FirstName: "T"}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &s, &tg)
				mustCreate(t, db, &models.MovieCreditReassignment{MovieContentID: "m", SourceActressID: s.ID, TargetActressID: tg.ID})
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m", Credits: []models.MovieCredit{{CreditedName: s.FullName(), Scraped: s}}})
			}},
			{"reassign_q", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"})
				dropTable(t, db, "movie_credit_reassignments")
				return creditUpserter(db).persistCreditsTx(db.DB, &models.Movie{ContentID: "m"})
			}},
			{"legacy_q", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "E", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape"})
				injectDBError(t, db, "query", "movie_credits", 2)
				_, e := NewMovieRepository(db).Upsert(ctx, &models.Movie{ContentID: "m", ID: "m"})
				return e
			}},
			{"legacy_unsup", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "E", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape", Suppressed: true})
				injectDBError(t, db, "update", "movie_credits", 1)
				return NewMovieRepository(db).upserter.reconcileLegacyActressEditsTx(db.DB, &models.Movie{ContentID: "m", Actresses: []models.Actress{a}})
			}},
			{"legacy_add", func(t *testing.T, db *DB) error {
				a, ad := models.Actress{FirstName: "E", Verified: true}, models.Actress{FirstName: "A", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a, &ad)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape"})
				injectDBError(t, db, "create", "movie_credits", 1)
				return NewMovieRepository(db).upserter.reconcileLegacyActressEditsTx(db.DB, &models.Movie{ContentID: "m", Actresses: []models.Actress{a, ad}})
			}},
			{"legacy_sup", func(t *testing.T, db *DB) error {
				a := models.Actress{FirstName: "E", Verified: true}
				mustCreate(t, db, &models.Movie{ContentID: "m", ID: "m"}, &a)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "m", ActressID: a.ID, Origin: "scrape"})
				injectDBError(t, db, "update", "movie_credits", 1)
				return NewMovieRepository(db).upserter.reconcileLegacyActressEditsTx(db.DB, &models.Movie{ContentID: "m"})
			}},
			{"empty_ptr", func(t *testing.T, db *DB) error {
				sv, e := NewMovieRepository(db).UpsertWithTranslations(ctx, creditMovie("ep", []models.MovieCredit{{Actress: &models.Actress{}}}), nil, nil)
				require.NoError(t, e)
				require.Empty(t, sv.Credits)
				return errors.New("ok")
			}},
			{"dangling_id", func(t *testing.T, db *DB) error {
				_, e := NewMovieRepository(db).UpsertWithTranslations(ctx, creditMovie("di", []models.MovieCredit{{ActressID: 424242}}), nil, nil)
				return e
			}},
			{"late_alias_col", func(t *testing.T, db *DB) error {
				v := models.Actress{JapaneseName: "TC", Verified: true}
				c := models.Actress{DMMID: 95000, JapaneseName: "RS", Origin: ActressOriginScrape}
				mustCreate(t, db, &v, &c)
				failTrigger(t, db, "flc", "BEFORE INSERT", "credit_collisions")
				m := &models.Movie{ContentID: "la", ID: "la", CreditPolicy: string(CollisionPolicyAutoAlias), TrustedCollisionSources: []string{"trusted"}, Credits: []models.MovieCredit{{CreditedName: "RS", Source: "dmm", Scraped: c}, {CreditedName: "RS", Source: "trusted", Scraped: v}}}
				_, e := NewMovieRepository(db).Upsert(ctx, m)
				return e
			}},
			{"reassign_chain_self", func(t *testing.T, db *DB) error {
				a, s, tg, d := models.Actress{DMMID: 95001}, models.Actress{DMMID: 95002}, models.Actress{DMMID: 95003}, models.Actress{DMMID: 95004}
				mustCreate(t, db, &a, &s, &tg, &d, &models.Movie{ContentID: "c1", ID: "c1"}, &models.Movie{ContentID: "l1", ID: "l1"})
				mustCreate(t, db, &models.MovieCreditReassignment{MovieContentID: "c1", SourceActressID: a.ID, TargetActressID: s.ID}, &models.MovieCreditReassignment{MovieContentID: "c1", SourceActressID: tg.ID, TargetActressID: d.ID}, &models.MovieCreditReassignment{MovieContentID: "l1", SourceActressID: s.ID, TargetActressID: s.ID})
				require.NoError(t, moveCreditReassignmentsTx(db.DB, s.ID, tg.ID))
				failTrigger(t, db, "fd", "BEFORE DELETE", "movie_credit_reassignments")
				mustCreate(t, db, &models.MovieCreditReassignment{MovieContentID: "l1", SourceActressID: s.ID, TargetActressID: d.ID})
				return moveCreditReassignmentsTx(db.DB, s.ID, tg.ID)
			}},
			{"move_reassign_drop_actress", func(t *testing.T, db *DB) error {
				a := models.Actress{DMMID: 95003}
				mustCreate(t, db, &a)
				dropTable(t, db, "movie_credit_reassignments")
				return NewActressRepository(db).Delete(ctx, a.ID)
			}},
			{"move_reassign_drop_movie", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "rc", ID: "rc"})
				dropTable(t, db, "movie_credit_reassignments")
				return NewMovieRepository(db).Delete(ctx, "rc")
			}},
			{"move_reassign_drop_merge", func(t *testing.T, db *DB) error {
				r := NewActressRepository(db)
				t1, s1 := models.Actress{DMMID: 95001}, models.Actress{DMMID: 95002}
				mustCreate(t, db, &t1, &s1)
				p, _ := r.merger.PlanMerge(ctx, t1.ID, s1.ID, nil)
				dropTable(t, db, "movie_credit_reassignments")
				_, e := r.merger.ExecuteMerge(ctx, p, db)
				return e
			}},
			{"dup_group_miss", func(t *testing.T, db *DB) error {
				injectTableError(t, db, "create", "actresses", sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique})
				as := []models.Actress{{DMMID: 777101, FirstName: "G"}}
				return NewMovieRepository(db).upserter.resolveActressGroup(db.DB, as, []actressGroupEntry{{0, &as[0]}}, func(*gorm.DB, *models.Actress) (models.Actress, bool, error) { return models.Actress{}, false, nil })
			}},
			{"dup_group_err", func(t *testing.T, db *DB) error {
				injectTableError(t, db, "create", "actresses", gorm.ErrDuplicatedKey)
				n := 0
				as := []models.Actress{{DMMID: 984501, FirstName: "M"}}
				return NewMovieRepository(db).upserter.resolveActressGroup(db.DB, as, []actressGroupEntry{{0, &as[0]}}, func(*gorm.DB, *models.Actress) (models.Actress, bool, error) {
					n++
					if n == 1 {
						return models.Actress{}, false, nil
					}
					return models.Actress{}, false, errors.New("e")
				})
			}},
			{"generic_upd_rb", func(t *testing.T, db *DB) error {
				m := models.Movie{ContentID: "gu", ID: "gu", Title: "b"}
				mustCreate(t, db, &m)
				failTrigger(t, db, "fgu", "BEFORE UPDATE OF title", "movies")
				m.Title = "a"
				return NewMovieRepository(db).Update(ctx, &m)
			}},
			{"legacy_trans_del_rb", func(t *testing.T, db *DB) error {
				a := models.Actress{DMMID: 882213, LastName: "P", Verified: true}
				mustCreate(t, db, &a)
				mustCreate(t, db, &models.ActressTranslation{ActressID: a.ID, Language: "en"})
				_, _ = NewMovieRepository(db).Upsert(ctx, &models.Movie{ContentID: "lr", ID: "LR", Actresses: []models.Actress{a}})
				failTrigger(t, db, "flt", "BEFORE DELETE", "actress_translations")
				_, e := NewMovieRepository(db).UpsertWithTranslations(ctx, &models.Movie{ContentID: "lr", ID: "LR", Actresses: []models.Actress{{DMMID: a.DMMID, FirstName: "N", LastName: "P"}}}, nil, nil)
				return e
			}},
			{"final_cand_cr", func(t *testing.T, db *DB) error {
				c := models.Actress{DMMID: 98002, Origin: ActressOriginScrape, AmbiguityQuarantined: true}
				mustCreate(t, db, &models.Movie{ContentID: "rf", ID: "rf"}, &c)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "rf", ActressID: c.ID})
				injectDBError(t, db, "query", "movie_credits", 1)
				return NewMovieRepository(db).upserter.reconcileFinalCandidateCollisionsTx(db.DB, "rf")
			}},
			{"final_cand_ac", func(t *testing.T, db *DB) error {
				c := models.Actress{DMMID: 98002, Origin: ActressOriginScrape, AmbiguityQuarantined: true}
				mustCreate(t, db, &models.Movie{ContentID: "rf", ID: "rf"}, &c)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "rf", ActressID: c.ID})
				injectDBError(t, db, "query", "actresses", 1)
				return NewMovieRepository(db).upserter.reconcileFinalCandidateCollisionsTx(db.DB, "rf")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) { require.Error(t, tc.run(t, openTestDB(t))) })
		}
		for _, tc := range []struct {
			op, tbl string
			pol     CollisionPolicy
			tr      map[string]bool
			occ     int
		}{
			{"create", "credit_collisions", CollisionPolicyBlock, nil, 1},
			{"update", "credit_collisions", CollisionPolicyBlock, nil, 1},
			{"update", "credit_collisions", CollisionPolicyAutoKeep, nil, 3},
			{"update", "movie_credits", CollisionPolicyAutoKeep, nil, 1},
			{"create", "actress_aliases", CollisionPolicyAutoAlias, map[string]bool{"trusted": true}, 1},
		} {
			db := openTestDB(t)
			a := models.Actress{LastName: "R", FirstName: "N", Verified: true}
			mustCreate(t, db, &models.Movie{ContentID: "fe", ID: "fe"}, &a)
			cr := models.MovieCredit{MovieContentID: "fe", ActressID: a.ID, CreditedName: "Wrong", Source: "trusted"}
			mustCreate(t, db, &cr)
			injectDBError(t, db, tc.op, tc.tbl, tc.occ)
			require.Error(t, creditUpserter(db).recordFieldCollisionsTx(db.DB, NewCreditCollisionRepository(db), &cr, &a, tc.pol, tc.tr))
		}
		dbD := openTestDB(t)
		for _, table := range []string{"movies", "movie_tags", "movie_translations", "genre_translations", "actress_translations", "actresses", "genres", "jobs", "history", "content_id_mappings", "events", "api_tokens", "batch_file_operations", "word_replacements", "genre_replacements", "actress_aliases"} {
			_ = dbD
			d := openTestDB(t)
			dropTable(t, d, table)
			switch table {
			case "movies":
				_, err := NewMovieRepository(d).List(ctx, 1, 0)
				assert.Error(t, err)
				_, err = NewMovieRepository(d).FindByID(ctx, "x")
				assert.Error(t, err)
				_, err = NewMovieRepository(d).FindByContentID(ctx, "x")
				assert.Error(t, err)
				assert.Error(t, NewMovieRepository(d).Delete(ctx, "x"))
				_, err = NewMovieRepository(d).Upsert(ctx, createTestMovie("E"))
				assert.Error(t, err)
			case "movie_tags":
				r := NewMovieTagRepository(d)
				assert.Error(t, r.RemoveTag(ctx, "m", "t"))
				assert.Error(t, r.RemoveAllTags(ctx, "m"))
				_, err := r.GetTagsForMovie(ctx, "m")
				assert.Error(t, err)
				_, err = r.GetMoviesWithTag(ctx, "t")
				assert.Error(t, err)
				_, err = r.ListAll(ctx)
				assert.Error(t, err)
				_, err = r.ListAllChunked(ctx, 10)
				assert.Error(t, err)
				_, err = r.GetUniqueTagsList(ctx)
				assert.Error(t, err)
			case "batch_file_operations":
				r := NewBatchFileOperationRepository(d)
				_, err := r.FindByBatchJobID(ctx, "b")
				assert.Error(t, err)
				_, err = r.FindByBatchJobIDAndRevertStatus(ctx, "b", models.RevertStatusApplied)
				assert.Error(t, err)
				assert.Error(t, r.UpdateRevertStatus(ctx, 1, models.RevertStatusReverted))
				_, err = r.CountByBatchJobID(ctx, "b")
				assert.Error(t, err)
				_, err = r.CountByBatchJobIDAndRevertStatus(ctx, "b", models.RevertStatusApplied)
				assert.Error(t, err)
				_, err = r.CountByBatchJobIDs(ctx, []string{"b"})
				assert.Error(t, err)
			case "actresses":
				r := NewActressRepository(d)
				assert.Error(t, r.Update(ctx, &models.Actress{ID: 1}))
				_, err := r.Search(ctx, "t")
				assert.Error(t, err)
				_, err = r.Search(ctx, "")
				assert.Error(t, err)
				_, _, err = r.merger.loadPair(ctx, 1, 2)
				assert.Error(t, err)
			case "jobs":
				assert.Error(t, NewJobRepository(d).Update(ctx, &models.Job{ID: "j"}))
				assert.Error(t, NewJobRepository(d).DeleteOrganizedOlderThan(ctx, time.Now()))
			case "history":
				r := NewHistoryRepository(d)
				assert.Error(t, r.DeleteByMovieID(ctx, "m"))
				assert.Error(t, r.DeleteOlderThan(ctx, time.Now()))
				_, err := r.FindByBatchJobID(ctx, "b")
				assert.Error(t, err)
			case "content_id_mappings":
				r := NewContentIDMappingRepository(d)
				assert.Error(t, r.Create(ctx, &models.ContentIDMapping{SearchID: "a"}))
				assert.Error(t, r.Delete(ctx, "a"))
				_, err := r.GetAll(ctx)
				assert.Error(t, err)
			case "events":
				r := NewEventRepository(d)
				_, err := r.DeleteOlderThan(ctx, time.Now())
				assert.Error(t, err)
				_, err = r.CountGroupBySource(ctx)
				assert.Error(t, err)
			case "api_tokens":
				r := NewApiTokenRepository(d)
				_, err := r.ListActive(ctx)
				assert.Error(t, err)
				assert.Error(t, r.Revoke(ctx, "x"))
				assert.Error(t, r.UpdateLastUsed(ctx, "x"))
			case "genres":
				_, err := NewBaseRepository[models.Genre, uint](d, "genre", func(g models.Genre) string { return g.Name }).List(ctx, 1, 0)
				assert.Error(t, err)
				_, err = newGenreRepository(d).FindOrCreate(ctx, "g")
				assert.Error(t, err)
			case "movie_translations":
				_, err := newMovieTranslationRepository(d).base.findAllByOwner(ctx, "m")
				assert.Error(t, err)
			case "genre_translations":
				r := newGenreTranslationRepository(d)
				_, err := r.FindAllByGenre(ctx, 1)
				assert.Error(t, err)
				_, err = r.FindByGenreIDsAndLanguage(ctx, []uint{1}, "en")
				assert.Error(t, err)
			case "actress_translations":
				assert.Error(t, newActressTranslationRepository(d).Delete(ctx, 1, "en"))
				_, err := NewActressRepository(d).FreshTranslationsByActress(ctx, 1)
				assert.Error(t, err)
			case "word_replacements":
				_, err := NewWordReplacementRepository(d).GetReplacementMap(ctx)
				assert.Error(t, err)
				SeedDefaultWordReplacements(ctx, NewWordReplacementRepository(d))
			case "genre_replacements":
				assert.Error(t, NewGenreReplacementRepository(d).Delete(ctx, "g"))
			case "actress_aliases":
				_, err := NewActressAliasRepository(d).GetAliasMap(ctx)
				assert.Error(t, err)
			}
		}
	})
	t.Run("authoritative projections bounded queries and faults", func(t *testing.T) {
		db := openTestDB(t)
		ver, cand := models.Actress{JapaneseName: "Verified", Verified: true, Origin: ActressOriginUser}, models.Actress{JapaneseName: "Cand", Origin: ActressOriginScrape}
		mustCreate(t, db, &ver, &cand)
		movies := make([]models.Movie, 20)
		credits := make([]models.MovieCredit, 0, 22)
		for i := range movies {
			movies[i] = models.Movie{ContentID: fmt.Sprintf("pc-%03d", i), ID: fmt.Sprintf("PC-%03d", i)}
			credits = append(credits, models.MovieCredit{MovieContentID: movies[i].ContentID, ActressID: ver.ID, OrderIndex: 2})
		}
		credits = append(credits, models.MovieCredit{MovieContentID: movies[0].ContentID, ActressID: cand.ID, OrderIndex: 1}, models.MovieCredit{MovieContentID: movies[0].ContentID, ActressID: 99999, Suppressed: true})
		require.NoError(t, db.Create(&movies).Error)
		require.NoError(t, db.Create(&credits).Error)
		repo := NewMovieRepository(db)
		cids := make([]string, 0, len(movies)+1)
		ids := make([]string, 0, len(movies)+1)
		for _, m := range movies {
			cids = append(cids, m.ContentID)
			ids = append(ids, m.ID)
		}
		cids = append(cids, movies[0].ContentID)
		ids = append(ids, movies[0].ID)
		var q atomic.Int64
		rem := registerTableCallbackAt(t, db, "query", "", true, func(*gorm.DB) { q.Add(1) })
		proj, err := repo.FindAuthoritativeProjections(ctx, cids, ids)
		rem()
		require.NoError(t, err)
		require.EqualValues(t, 3, q.Load())
		require.Len(t, proj.ByContentID, len(movies))
		require.Len(t, proj.ByCanonicalID, len(movies))
		require.Len(t, proj.ByContentID[movies[0].ContentID].Credits, 2)
		empty, err := repo.FindAuthoritativeProjections(ctx, nil, nil)
		require.NoError(t, err)
		require.Empty(t, empty.ByContentID)
		_, err = repo.FindAuthoritativeProjections(canceledCtx(t), []string{movies[0].ContentID}, nil)
		require.ErrorIs(t, err, context.Canceled)
		for _, tbl := range []string{"movies", "movie_credits", "actresses"} {
			dbP := openTestDB(t)
			a := models.Actress{JapaneseName: "P", Verified: true}
			m := models.Movie{ContentID: "pp", ID: "PP"}
			mustCreate(t, dbP, &a, &m)
			mustCreate(t, dbP, &models.MovieCredit{MovieContentID: "pp", ActressID: a.ID})
			c, cancel := context.WithCancel(ctx)
			defer cancel()
			registerTableCallbackAt(t, dbP, "query", tbl, true, func(*gorm.DB) { cancel() })
			_, err := NewMovieRepository(dbP).FindAuthoritativeProjections(c, []string{"pp"}, []string{"PP"})
			require.ErrorIs(t, err, context.Canceled)
			if tbl != "movies" {
				dbE := openTestDB(t)
				mustCreate(t, dbE, &a, &m)
				mustCreate(t, dbE, &models.MovieCredit{MovieContentID: "pp", ActressID: a.ID})
				injectDBError(t, dbE, "query", tbl, 1)
				_, err = NewMovieRepository(dbE).FindAuthoritativeProjections(ctx, []string{"pp"}, []string{"PP"})
				require.Error(t, err)
			}
		}
		dbA := openTestDB(t)
		as := []models.Actress{{JapaneseName: "1", Verified: true}, {JapaneseName: "2", Verified: true}}
		mustCreate(t, dbA, &as[0], &as[1], &models.Movie{ContentID: "da", ID: "DUP"}, &models.Movie{ContentID: "db", ID: "DUP"}, &models.Movie{ContentID: "u", ID: "U"})
		mustCreate(t, dbA, &models.MovieCredit{MovieContentID: "da", ActressID: as[0].ID}, &models.MovieCredit{MovieContentID: "db", ActressID: as[1].ID})
		pA, err := NewMovieRepository(dbA).FindAuthoritativeProjections(ctx, []string{"da", "db"}, []string{"DUP", "U"})
		require.NoError(t, err)
		require.Contains(t, pA.AmbiguousCanonicalIDs, "DUP")
		require.NotContains(t, pA.ByCanonicalID, "DUP")
	})
}

func BenchmarkFindAuthoritativeProjections(b *testing.B) {
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(b, err)
	require.NoError(b, db.RunMigrationsOnStartup(context.Background()))
	b.Cleanup(func() { _ = db.Close() })
	a := models.Actress{JapaneseName: "B", Verified: true, Origin: ActressOriginUser}
	require.NoError(b, db.Create(&a).Error)
	movies := make([]models.Movie, 100)
	credits := make([]models.MovieCredit, 100)
	for i := range movies {
		movies[i] = models.Movie{ContentID: fmt.Sprintf("bc-%03d", i), ID: fmt.Sprintf("BC-%03d", i)}
		credits[i] = models.MovieCredit{MovieContentID: movies[i].ContentID, ActressID: a.ID}
	}
	require.NoError(b, db.CreateInBatches(&movies, 50).Error)
	require.NoError(b, db.CreateInBatches(&credits, 50).Error)
	repo := NewMovieRepository(db)
	cIDs, kIDs := make([]string, len(movies)), make([]string, len(movies))
	for i := range movies {
		cIDs[i], kIDs[i] = movies[i].ContentID, movies[i].ID
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := repo.FindAuthoritativeProjections(context.Background(), cIDs, kIDs); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMovieRepository_RestoredEdgeBranches(t *testing.T) {
	ctx := context.Background()
	t.Run("upsertMovieCore, translations, json, and lookup branches", func(t *testing.T) {
		db := openTestDB(t)
		repo := NewMovieRepository(db)
		m1 := createTestMovie("IPX-GOUT-001")
		m1.Genres = []models.Genre{{Name: "Action"}}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := repo.upserter.ensureGenresExistTx(tx, m1.Genres); err != nil {
				return err
			}
			return upsertMovieCore(tx, db, m1, nil, []models.GenreTranslationData{{GenreIndex: 5, Language: "en", Name: "OOR"}}, nil)
		}))
		m2 := createTestMovie("IPX-AOUT-001")
		m2.Actresses = []models.Actress{{DMMID: 77010, JapaneseName: "Solo"}}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := repo.upserter.ensureActressesExistTx(tx, m2.Actresses); err != nil {
				return err
			}
			return upsertMovieCore(tx, db, m2, nil, nil, []models.ActressTranslationData{{ActressIndex: -1, Language: "en", DisplayName: "Neg"}})
		}))
		m3 := createTestMovie("IPX-ACOMPOSITE-001")
		m3.Actresses = []models.Actress{{FirstName: "Jane", LastName: "Doe", JapaneseName: "ジェーン"}}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := repo.upserter.ensureActressesExistTx(tx, m3.Actresses); err != nil {
				return err
			}
			return upsertMovieCore(tx, db, m3, nil, nil, []models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "Jane EN"}})
		}))
		found, err := repo.FindByID(ctx, "IPX-ACOMPOSITE-001")
		require.NoError(t, err)
		atRepo := newActressTranslationRepository(db)
		require.NoError(t, atRepo.Upsert(ctx, &models.ActressTranslation{ActressID: found.Actresses[0].ID, Language: "en", DisplayName: "Jane2"}))
		_, err = atRepo.FindByActressAndLanguage(ctx, found.Actresses[0].ID, "en")
		require.NoError(t, err)
		gotMap, err := atRepo.FindByActressIDsAndLanguage(ctx, []uint{found.Actresses[0].ID}, "en")
		require.NoError(t, err)
		require.Len(t, gotMap[found.Actresses[0].ID], 1)
		emptyMap, err := atRepo.FindByActressIDsAndLanguage(ctx, nil, "en")
		require.NoError(t, err)
		require.Empty(t, emptyMap)
		closed := openTestDB(t)
		require.NoError(t, closed.Close())
		require.ErrorIs(t, newActressTranslationRepository(closed).UpsertTx(closed.DB, &models.ActressTranslation{ActressID: 1, Language: "  "}), ErrInvalidLookup)
		require.NoError(t, upsertActressAliases(db.WithContext(ctx), []string{"A"}, ""))
		require.NoError(t, upsertActressAliases(db.WithContext(ctx), []string{"C"}, "C"))

		aLast, aJP := &models.Actress{LastName: "LastOnlyL"}, &models.Actress{JapaneseName: "JPPrioL", FirstName: "Other"}
		mustCreate(t, db, aLast, aJP)
		f, ok, err := lookupActressByName(db.WithContext(ctx), &models.Actress{LastName: "LastOnlyL"})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, aLast.ID, f.ID)
		f, ok, err = lookupActressByName(db.WithContext(ctx), &models.Actress{JapaneseName: "JPPrioL", FirstName: "Diff"})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "JPPrioL", f.JapaneseName)

		mRaw, err := found.MarshalJSON()
		require.NoError(t, err)
		var decoded models.Movie
		require.NoError(t, decoded.UnmarshalJSON(mRaw))
		assert.Error(t, decoded.UnmarshalJSON([]byte("{")))
	})
	t.Run("duplicate recovery, field collision branches, and update errors", func(t *testing.T) {
		db := openTestDB(t)
		u := creditUpserter(db)
		m := &models.Movie{ContentID: "fb", ID: "fb", Title: "fb"}
		a := models.Actress{LastName: "Real", FirstName: "Name", ThumbURL: "real.jpg", Verified: true}
		mustCreate(t, db, m, &a)
		cr := models.MovieCredit{MovieContentID: m.ContentID, ActressID: a.ID, Scraped: models.Actress{LastName: "Real", FirstName: "Name", ThumbURL: "real.jpg"}}
		mustCreate(t, db, &cr)
		cols := NewCreditCollisionRepository(db)
		require.NoError(t, u.recordFieldCollisionsTx(db.DB, cols, &cr, &a, CollisionPolicyBlock, nil))
		cr.CreditedName, cr.ReportedThumbURL = "Diff Name", "diff.jpg"
		require.NoError(t, u.recordFieldCollisionsTx(db.DB, cols, &cr, &a, CollisionPolicyBlock, nil))
		var ex models.CreditCollision
		require.NoError(t, db.First(&ex, "credit_id = ? AND field = ?", cr.ID, models.CreditFieldCreditedName).Error)
		ex.Status = models.CollisionStatusResolved
		require.NoError(t, db.Save(&ex).Error)
		require.NoError(t, u.recordFieldCollisionsTx(db.DB, cols, &cr, &a, CollisionPolicyAutoKeep, nil))

		dbDup := openTestDB(t)
		orig := models.Movie{ContentID: "dupr", ID: "DUPR", Title: "O", Genres: []models.Genre{{Name: "OG"}}}
		_, err := NewMovieRepository(dbDup).Upsert(ctx, &orig)
		require.NoError(t, err)
		pool, _ := dbDup.DB.DB()
		fac, _ := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{TranslateError: true, Logger: dbDup.Config.Logger})
		rFac := NewMovieRepository(&DB{DB: fac})
		var res *models.Movie
		require.NoError(t, fac.Transaction(func(tx *gorm.DB) error {
			return rFac.upserter.insertOrHandleDuplicateTx(tx, &models.Movie{ContentID: orig.ContentID, ID: orig.ID, Title: "N", Genres: []models.Genre{{Name: "NG"}}}, &res)
		}))
		remF := registerTableCallback(t, &DB{DB: fac}, "query", "movies", func(tx *gorm.DB) {
			if len(tx.Statement.Preloads) == 3 {
				_ = tx.AddError(errors.New("reload fail"))
			}
		})
		require.Error(t, fac.Transaction(func(tx *gorm.DB) error {
			return rFac.upserter.insertOrHandleDuplicateTx(tx, &models.Movie{ContentID: orig.ContentID, ID: orig.ID, Title: "N2"}, &res)
		}))
		remF()

		dbTr := openTestDB(t)
		mt := createTestMovie("TR-UPD")
		_, _ = NewMovieRepository(dbTr).Upsert(ctx, mt)
		dropTable(t, dbTr, "movie_translations")
		mt.Translations = []models.MovieTranslation{{Language: "en", Title: "E"}}
		_, err = NewMovieRepository(dbTr).Upsert(ctx, mt)
		require.Error(t, err)

		for _, tc := range []struct {
			name string
			run  func(t *testing.T, db *DB) error
		}{
			{"mt_dup_findfail", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "mtff", ID: "MTFF"})
				injectTableErrorOnce(t, db, "create", "movie_translations", gorm.ErrDuplicatedKey)
				return newMovieTranslationRepository(db).UpsertTx(db.WithContext(ctx), &models.MovieTranslation{MovieID: "mtff", Language: "en", Title: "T"})
			}},
			{"save_assoc_genre", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "sg", ID: "SG"})
				dropTable(t, db, "genres")
				return db.Transaction(func(tx *gorm.DB) error {
					return NewMovieRepository(db).upserter.saveMovieWithAssociations(tx, &models.Movie{ContentID: "sg", ID: "SG", Genres: []models.Genre{{Name: "G"}}})
				})
			}},
			{"save_assoc_actress", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "sa", ID: "SA"})
				dropTable(t, db, "actresses")
				return db.Transaction(func(tx *gorm.DB) error {
					return NewMovieRepository(db).upserter.saveMovieWithAssociations(tx, &models.Movie{ContentID: "sa", ID: "SA", Actresses: []models.Actress{{DMMID: 20002}}})
				})
			}},
			{"core_assoc_actress", func(t *testing.T, db *DB) error {
				mustCreate(t, db, &models.Movie{ContentID: "ca", ID: "CA"})
				dropTable(t, db, "movie_actresses")
				return upsertMovieCore(db.WithContext(ctx), db, &models.Movie{ContentID: "ca", ID: "CA", Actresses: []models.Actress{{DMMID: 40111}}}, nil, nil, nil)
			}},
			{"mt_block_rollback", func(t *testing.T, db *DB) error {
				m := createTestMovie("MT-BLK")
				_, _ = NewMovieRepository(db).Upsert(ctx, m)
				failTrigger(t, db, "fmt", "BEFORE INSERT", "movie_translations", "blocked")
				return db.Transaction(func(tx *gorm.DB) error {
					return upsertMovieCore(tx, db, m, []models.MovieTranslation{{Language: "en", Title: "b"}}, nil, nil)
				})
			}},
			{"upsert_genre_trans_err", func(t *testing.T, db *DB) error {
				dropTable(t, db, "genre_translations")
				_, e := NewMovieRepository(db).UpsertWithTranslations(ctx, &models.Movie{ContentID: "gt", ID: "GT", Genres: []models.Genre{{Name: "G"}}}, []models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "G"}}, nil)
				return e
			}},
			{"upsert_actress_trans_err", func(t *testing.T, db *DB) error {
				dropTable(t, db, "actress_translations")
				_, e := NewMovieRepository(db).UpsertWithTranslations(ctx, &models.Movie{ContentID: "at", ID: "AT", Actresses: []models.Actress{{DMMID: 99850, JapaneseName: "A"}}}, nil, []models.ActressTranslationData{{ActressIndex: 0, Language: "en", DisplayName: "A"}})
				return e
			}},
			{"tag_invalidation_err", func(t *testing.T, db *DB) error {
				m := &models.Movie{ContentID: "ti", ID: "TI"}
				mustCreate(t, db, m)
				failTrigger(t, db, "fti", "BEFORE UPDATE OF render_generation", "movies", "gfail")
				return NewMovieTagRepository(db).AddTag(ctx, m.ID, "t")
			}},
			{"ambig_kept_credit", func(t *testing.T, db *DB) error {
				r := NewMovieRepository(db)
				_, e := r.UpsertWithTranslations(ctx, creditMovie("kc", []models.MovieCredit{{CreditedName: "Stage Name", Scraped: models.Actress{JapaneseName: "Stage Name"}}}), nil, nil)
				require.NoError(t, e)
				mustCreate(t, db, &models.Actress{DMMID: 93001, JapaneseName: "Ｓｔａｇｅ　Ｎａｍｅ", Origin: ActressOriginScrape})
				_, e = r.UpsertWithTranslations(ctx, creditMovie("kc", []models.MovieCredit{{CreditedName: "ｓｔａｇｅ  name", Scraped: models.Actress{JapaneseName: "ｓｔａｇｅ  name"}}}), nil, nil)
				require.NoError(t, e)
				return errors.New("ok")
			}},
			{"final_cand_jp_and_cr", func(t *testing.T, db *DB) error {
				c := models.Actress{DMMID: 98001, Origin: ActressOriginScrape, AmbiguityQuarantined: true}
				mustCreate(t, db, &models.Movie{ContentID: "fc", ID: "fc"}, &c)
				mustCreate(t, db, &models.MovieCredit{MovieContentID: "fc", ActressID: c.ID, CreditedJapaneseName: "表示名"})
				require.NoError(t, NewMovieRepository(db).upserter.reconcileFinalCandidateCollisionsTx(db.DB, "fc"))
				return errors.New("ok")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) { require.Error(t, tc.run(t, openTestDB(t))) })
		}
		dbN := openTestDB(t)
		_, _ = NewMovieRepository(dbN).Upsert(ctx, &models.Movie{ID: "NP", ContentID: "np", Title: "T", Translations: []models.MovieTranslation{{Language: "en", Title: "T"}}})
		_, err = NewMovieRepository(dbN).FindAuthoritativeProjections(ctx, []string{"np", " "}, []string{"NP"})
		require.NoError(t, err)
		_, err = NewMovieRepository(dbN).FindAuthoritativeProjections(ctx, nil, []string{"NP"})
		require.NoError(t, err)
		_, err = captureMovieRenderSnapshotsTx(dbN.DB, []string{"np"})
		require.NoError(t, err)

		dbG := openTestDB(t)
		g, _ := newGenreRepository(dbG).FindOrCreate(ctx, "NormG")
		mustCreate(t, dbG, &models.GenreTranslation{GenreID: g.ID, Language: " EN ", Name: "G"})
		gts, err := newGenreTranslationRepository(dbG).FindAllByGenre(ctx, g.ID)
		require.NoError(t, err)
		require.Len(t, gts, 1)

		dbM := openTestDB(t)
		rM := NewMovieRepository(dbM)
		a1 := models.Actress{FirstName: "A1", Verified: true}
		a2 := models.Actress{FirstName: "A2", Verified: true}
		mustCreate(t, dbM, &a1, &a2)
		ordM, _ := rM.Upsert(ctx, creditMovie("mo2", []models.MovieCredit{{ActressID: a1.ID}, {ActressID: a2.ID}}))
		inM := ordM.Clone()
		inM.Credits, inM.ActressOrder, inM.Actresses = nil, "manual", []models.Actress{a1, a2}
		inM, _ = rM.Upsert(ctx, inM)
		inM2 := inM.Clone()
		inM2.Credits, inM2.ActressOrder, inM2.Actresses = nil, "manual", []models.Actress{a1, a2}
		_, err = rM.Upsert(ctx, inM2)
		require.NoError(t, err)
		assert.False(t, sameDMMContentIDIgnoringPadding("1fsdss781", ""))
		mustCreate(t, dbM, &models.MovieCredit{MovieContentID: "mo2", ActressID: 99999})
		var pinCr models.MovieCredit
		require.NoError(t, dbM.First(&pinCr, "movie_content_id = ? AND actress_id = ?", "mo2", a1.ID).Error)
		require.NoError(t, dbM.Model(&pinCr).Update("order_pinned", true).Error)
		_, err = rM.Upsert(ctx, creditMovie("mo2", []models.MovieCredit{{ActressID: a1.ID}, {Actress: &a2}}))
		require.NoError(t, err)
		_, err = rM.Upsert(ctx, creditMovie("mo2", []models.MovieCredit{{CreditedName: "A1", Scraped: a1}}))
		require.NoError(t, err)
		_, err = rM.Upsert(ctx, &models.Movie{ContentID: "other-cid", ID: "mo2", Title: "Fallback"})
		require.NoError(t, err)

		dbFC := openTestDB(t)
		cFC := models.Actress{DMMID: 98003, JapaneseName: "Q", Origin: ActressOriginScrape, AmbiguityQuarantined: true}
		mustCreate(t, dbFC, &models.Movie{ContentID: "fc2", ID: "fc2"}, &models.Actress{JapaneseName: "Q", Verified: true}, &cFC)
		mustCreate(t, dbFC, &models.MovieCredit{MovieContentID: "fc2", ActressID: cFC.ID, CreditedName: "Q"})
		failTrigger(t, dbFC, "ffc2", "BEFORE INSERT", "credit_collisions")
		require.Error(t, NewMovieRepository(dbFC).upserter.reconcileFinalCandidateCollisionsTx(dbFC.DB, "fc2"))
		_, err = NewMovieRepository(dbFC).Upsert(ctx, &models.Movie{ContentID: "fc2", ID: "fc2", Credits: []models.MovieCredit{{ActressID: cFC.ID, CreditedName: "Q"}}})
		require.Error(t, err)

		dbPR := openTestDB(t)
		rPR := NewMovieRepository(dbPR)
		mustCreate(t, dbPR, &models.Movie{ContentID: "pr1", ID: "PR1", Title: "O"})
		sawRel := false
		registerTableCallbackAt(t, dbPR, "query", "", true, func(tx *gorm.DB) {
			if m, ok := tx.Statement.Dest.(*models.Movie); ok && m.Title == "U" && len(tx.Statement.Preloads) == 3 {
				sawRel = true
				return
			}
			if _, ok := tx.Statement.Dest.(*[]models.MovieCredit); ok && sawRel && tx.Statement.Table == "movie_credits" && len(tx.Statement.Preloads) == 1 {
				_ = tx.AddError(errors.New("credits reload fail"))
			}
		})
		_, err = rPR.Upsert(ctx, &models.Movie{ContentID: "pr1", ID: "PR1", Title: "U"})
		require.ErrorContains(t, err, "list credits for movie pr1")

		dbDG := openTestDB(t)
		mustCreate(t, dbDG, &models.Movie{ContentID: "dg1", ID: "DG1"})
		injectTableErrorOnce(t, dbDG, "create", "movies", gorm.ErrDuplicatedKey)
		dropTable(t, dbDG, "movie_genres")
		_, err = NewMovieRepository(dbDG).Upsert(ctx, &models.Movie{ContentID: "dg2", ID: "DG2", Genres: []models.Genre{{Name: "G"}}})
		require.Error(t, err)

		dbRG := openTestDB(t)
		exA := models.Actress{DMMID: 777202, LastName: "Existing", Verified: true, Origin: ActressOriginUser}
		mustCreate(t, dbRG, &exA)
		asRG := []models.Actress{{ID: 999999, DMMID: 777202, FirstName: "Rec", LastName: "Existing"}}
		require.NoError(t, NewMovieRepository(dbRG).upserter.resolveActressGroup(dbRG.DB, asRG, []actressGroupEntry{{0, &asRG[0]}}, lookupActressByID))
		require.Equal(t, exA.ID, asRG[0].ID)
		injectDBError(t, dbRG, "update", "actresses", 1)
		asRG2 := []models.Actress{{DMMID: 777202, FirstName: "Fail", LastName: "Existing", JapaneseName: "失敗"}}
		require.Error(t, NewMovieRepository(dbRG).upserter.resolveActressGroup(dbRG.DB, asRG2, []actressGroupEntry{{0, &asRG2[0]}}, lookupActressByName))

		dbProj := openTestDB(t)
		aP := models.Actress{FirstName: "AP", Verified: true}
		mustCreate(t, dbProj, &models.Movie{ContentID: "pj", ID: "pj"}, &aP)
		mustCreate(t, dbProj, &models.MovieCredit{MovieContentID: "pj", ActressID: aP.ID, Origin: string(models.CreditOriginUser)})
		armed := 0
		registerTableCallbackAt(t, dbProj, "query", "", true, func(tx *gorm.DB) {
			if tx.Statement.Table == "movie_credits" && len(tx.Statement.Preloads) > 0 {
				armed++
				return
			}
			if armed >= 2 && tx.Statement.Table == "actresses" {
				if _, ok := tx.Statement.Dest.(*models.Actress); ok {
					_ = tx.AddError(errors.New("proj err"))
				}
			}
		})
		require.Error(t, creditUpserter(dbProj).persistCreditsTx(dbProj.DB, &models.Movie{ContentID: "pj"}))
		dbTrR := openTestDB(t)
		aTR := models.Actress{FirstName: "TR"}
		mustCreate(t, dbTrR, &aTR)
		mustCreate(t, dbTrR, &models.ActressTranslation{ActressID: aTR.ID, Language: " EN ", DisplayName: "E"})
		trs, err := newActressTranslationRepository(dbTrR).FindAllByActress(ctx, aTR.ID)
		require.NoError(t, err)
		require.Len(t, trs, 1)
		dbRR := openTestDB(t)
		eRR := models.Actress{DMMID: 882215, LastName: "Person"}
		mustCreate(t, dbRR, &eRR)
		mustCreate(t, dbRR, &models.ActressTranslation{ActressID: eRR.ID, Language: "en"})
		failTrigger(t, dbRR, "frtd", "BEFORE DELETE", "actress_translations")
		inRR := []models.Actress{{DMMID: eRR.DMMID, FirstName: "Race", LastName: "Person"}}
		callsRR := 0
		injectTableError(t, dbRR, "create", "actresses", gorm.ErrDuplicatedKey)
		require.Error(t, NewMovieRepository(dbRR).upserter.resolveActressGroup(dbRR.DB, inRR, []actressGroupEntry{{0, &inRR[0]}}, func(tx *gorm.DB, _ *models.Actress) (models.Actress, bool, error) {
			callsRR++
			if callsRR == 1 {
				return models.Actress{}, false, nil
			}
			var f models.Actress
			e := tx.First(&f, eRR.ID).Error
			return f, e == nil, e
		}))

		dbCore := openTestDB(t)
		dropTable(t, dbCore, "movies")
		require.Error(t, upsertMovieCore(dbCore.DB, dbCore, &models.Movie{ContentID: "x", ID: "x"}, nil, nil, nil))
		dbCore2 := openTestDB(t)
		dropTable(t, dbCore2, "movie_genres")
		require.Error(t, upsertMovieCore(dbCore2.DB, dbCore2, &models.Movie{ContentID: "x", ID: "x", Genres: []models.Genre{{Name: "G"}}}, nil, nil, nil))
	})
}
