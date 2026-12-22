package database

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTranslationIdentityEvidenceRejectsConflictingStableIDs(t *testing.T) {
	db := newCreditTestDB(t)
	destination := models.Actress{DMMID: 984201, FirstName: "Destination", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&destination).Error)

	for _, tc := range []struct {
		name      string
		aggregate models.Actress
		scraped   models.Actress
	}{
		{
			name:      "matching database id cannot override dmm conflict",
			aggregate: models.Actress{ID: 41, DMMID: 984211, FirstName: "Same"},
			scraped:   models.Actress{ID: 41, DMMID: 984212, FirstName: "Same"},
		},
		{
			name:      "matching dmm cannot override database id conflict",
			aggregate: models.Actress{ID: 51, DMMID: 984221, FirstName: "Same"},
			scraped:   models.Actress{ID: 52, DMMID: 984221, FirstName: "Same"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mapped, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{tc.aggregate}, []models.MovieCredit{{ActressID: destination.ID, Scraped: tc.scraped}})
			require.NoError(t, err)
			require.Empty(t, mapped)
		})
	}
}

func TestTranslationIdentityEvidenceSupportsEachFallbackTier(t *testing.T) {
	db := newCreditTestDB(t)
	canonical := models.Actress{DMMID: 984301, FirstName: "Canonical", LastName: "Person", JapaneseName: "正規名", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&canonical).Error)

	tests := []struct {
		name      string
		aggregate models.Actress
		credit    models.MovieCredit
	}{
		{
			name:      "credited full alias is matched directly",
			aggregate: models.Actress{FirstName: "Mary Jane", LastName: "Alias"},
			credit:    models.MovieCredit{ActressID: canonical.ID, CreditedName: "Alias Mary Jane"},
		},
		{
			name:      "credited Japanese alias is matched directly",
			aggregate: models.Actress{JapaneseName: "別名"},
			credit:    models.MovieCredit{ActressID: canonical.ID, CreditedJapaneseName: "別名"},
		},
		{
			name:      "caller actress fallback",
			aggregate: models.Actress{DMMID: 984302, FirstName: "Caller"},
			credit:    models.MovieCredit{ActressID: canonical.ID, Actress: &models.Actress{DMMID: 984302, FirstName: "Caller"}},
		},
		{
			name:      "resolved actress id fallback",
			aggregate: canonical,
			credit:    models.MovieCredit{ActressID: canonical.ID},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mapped, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{tc.aggregate}, []models.MovieCredit{tc.credit})
			require.NoError(t, err)
			require.Equal(t, map[int]uint{0: canonical.ID}, mapped)
		})
	}
}

func TestTranslationIdentityEvidenceWithoutAnySourceIdentityIsDropped(t *testing.T) {
	db := newCreditTestDB(t)
	mapped, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{{FirstName: "Aggregate"}}, []models.MovieCredit{{ActressID: 999999}})
	require.NoError(t, err)
	require.Empty(t, mapped)
}

func TestResolveActressGroupDuplicateReloadMissingReturnsLookupError(t *testing.T) {
	db := newCreditTestDB(t)
	name := "pr260:duplicate-reload-missing"
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actresses" {
			_ = tx.AddError(gorm.ErrDuplicatedKey)
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })

	lookupErr := errors.New("duplicate actress remained unavailable")
	lookups := 0
	lookup := func(*gorm.DB, *models.Actress) (models.Actress, bool, error) {
		lookups++
		if lookups == 1 {
			return models.Actress{}, false, nil
		}
		return models.Actress{}, false, lookupErr
	}
	actresses := []models.Actress{{DMMID: 984501, FirstName: "Missing"}}
	err := NewMovieRepository(db).upserter.resolveActressGroup(db.DB, actresses, []actressGroupEntry{{index: 0, act: &actresses[0]}}, lookup)
	require.ErrorIs(t, err, lookupErr)
	require.Equal(t, 2, lookups)
}

func TestCandidateResolutionUnionsKeyedAndKeylessRepresentations(t *testing.T) {
	t.Run("mixed candidates fail closed without mutation", func(t *testing.T) {
		db := newCreditTestDB(t)
		key := models.NormalizeActressNameKey("Stage Name")
		keyed := models.Actress{JapaneseName: "Stage Name", Origin: ActressOriginScrape, NameKey: key}
		keyless := models.Actress{DMMID: 91001, JapaneseName: "Ｓｔａｇｅ　Ｎａｍｅ", Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&keyed).Error)
		require.NoError(t, db.Create(&keyless).Error)

		_, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "stage name"})
		require.ErrorIs(t, err, ErrActressCandidateAmbiguous)

		var actresses, credits int64
		require.NoError(t, db.Model(&models.Actress{}).Count(&actresses).Error)
		require.NoError(t, db.Model(&models.MovieCredit{}).Count(&credits).Error)
		require.EqualValues(t, 2, actresses)
		require.Zero(t, credits)
		for _, id := range []uint{keyed.ID, keyless.ID} {
			var preserved models.Actress
			require.NoError(t, db.First(&preserved, id).Error)
		}
	})

	t.Run("single keyed and keyless candidates still resolve", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			candidate models.Actress
			incoming  models.Actress
		}{
			{"keyed", models.Actress{FirstName: "Name", LastName: "Keyed", Origin: ActressOriginScrape, NameKey: models.NormalizeActressNameKey("Keyed Name")}, models.Actress{FirstName: "Name", LastName: "Keyed"}},
			{"keyless positive DMM", models.Actress{DMMID: 91002, JapaneseName: "か\u3099", Origin: ActressOriginScrape}, models.Actress{JapaneseName: "が"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := newCreditTestDB(t)
				require.NoError(t, db.Create(&tc.candidate).Error)
				resolved, outcome, err := ResolveActressIdentityTx(db.DB, &tc.incoming)
				require.NoError(t, err)
				require.Equal(t, ResolutionCandidateLinked, outcome)
				require.Equal(t, tc.candidate.ID, resolved.ID)
			})
		}
	})

	t.Run("positive DMM name evidence excludes a different positive DMM", func(t *testing.T) {
		db := newCreditTestDB(t)
		conflicting := models.Actress{DMMID: 91005, JapaneseName: "Shared Evidence", Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&conflicting).Error)
		_, err := findCandidateByNameEvidenceTx(db.DB, &models.Actress{DMMID: 91006, JapaneseName: "shared evidence"})
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})

	t.Run("exact positive DMM fails closed on live candidate component ambiguity", func(t *testing.T) {
		db := newCreditTestDB(t)
		dmmless := models.Actress{JapaneseName: "Same Name", Origin: ActressOriginScrape, NameKey: models.NormalizeActressNameKey("Same Name")}
		exact := models.Actress{DMMID: 91003, JapaneseName: "Ｓａｍｅ　Ｎａｍｅ", Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&dmmless).Error)
		require.NoError(t, db.Create(&exact).Error)

		resolved, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: exact.DMMID, JapaneseName: "Different Evidence"})
		require.NoError(t, err)
		require.Equal(t, ResolutionAmbiguous, outcome)
		require.Equal(t, exact.ID, resolved.ID)
		require.True(t, resolved.AmbiguityQuarantined)
	})
}

func TestDeleteStaleCandidatesGuardFailureRollsBack(t *testing.T) {
	db := newCreditTestDB(t)
	stale := models.Actress{JapaneseName: "Delete Failure", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&stale).Error)
	require.NoError(t, db.Exec("UPDATE actresses SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-48*time.Hour), stale.ID).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_candidate_gc BEFORE DELETE ON actresses BEGIN SELECT RAISE(ABORT, 'guard failure'); END").Error)

	pruned, err := NewActressRepository(db).DeleteStaleCandidates(t.Context(), time.Now().UTC().Add(-24*time.Hour))
	require.ErrorContains(t, err, "delete stale candidate")
	require.Zero(t, pruned)
	var preserved models.Actress
	require.NoError(t, db.First(&preserved, stale.ID).Error)
}

func TestDeleteStaleCandidatesTranslationFailureRollsBackIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "candidate-translation-failure.db") + "?_foreign_keys=0"
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	candidate := models.Actress{JapaneseName: "Translation Rollback", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: candidate.ID, Language: "en", DisplayName: "Rollback"}).Error)
	require.NoError(t, db.Exec("UPDATE actresses SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-48*time.Hour), candidate.ID).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_candidate_translation_gc BEFORE DELETE ON actress_translations BEGIN SELECT RAISE(ABORT, 'translation guard failure'); END").Error)

	pruned, err := NewActressRepository(db).DeleteStaleCandidates(t.Context(), time.Now().UTC().Add(-24*time.Hour))
	require.ErrorContains(t, err, "translations for stale candidate")
	require.Zero(t, pruned)
	var count int64
	require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", candidate.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)
	require.NoError(t, db.Model(&models.ActressTranslation{}).Where("actress_id = ?", candidate.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestCatalogUpdateGuardContractsPR260(t *testing.T) {
	t.Run("nil actress", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.Error(t, NewActressRepository(db).Update(context.Background(), nil))
	})

	t.Run("create compatibility failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)
		actress := &models.Actress{FirstName: "Create", LastName: "Failure"}
		require.Error(t, NewActressRepository(db).Update(context.Background(), actress))
		var count int64
		require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
		require.Zero(t, count)
	})
}

func corroborationMovie(contentID, source string, dmmID int) *models.Movie {
	movie := creditMovie(contentID, []models.MovieCredit{{
		CreditedName: "Corroborated Alias",
		Source:       source,
		Scraped:      models.Actress{DMMID: dmmID, LastName: "Reported", FirstName: "Name"},
	}})
	movie.CreditPolicy = string(CollisionPolicyAutoAlias)
	return movie
}

func requireCorroborationState(t *testing.T, db *DB, contentID, resolution, sources string, occurrences int) models.CreditCollision {
	t.Helper()
	var collision models.CreditCollision
	require.NoError(t, db.Where("movie_content_id = ? AND field = ? AND reported_value = ?", contentID, models.CreditFieldCreditedName, "Corroborated Alias").Take(&collision).Error)
	require.Equal(t, models.CollisionStatusResolved, collision.Status)
	require.Equal(t, resolution, collision.Resolution)
	if sources != "" {
		require.Equal(t, sources, collision.SourcesSeen)
	}
	require.Equal(t, occurrences, collision.Occurrences)
	return collision
}

func TestMovieRepositoryAutoAliasConcurrentDistinctSources(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "corroboration.sqlite"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	actress := models.Actress{DMMID: 42603, LastName: "Canonical", FirstName: "Owner", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, source := range []string{"sourceA", "sourceB"} {
		wg.Add(1)
		go func(source string) {
			defer wg.Done()
			<-start
			_, err := NewMovieRepository(db).Upsert(context.Background(), corroborationMovie("concurrent", source, actress.DMMID))
			errs <- err
		}(source)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	collision := requireCorroborationState(t, db, "concurrent", models.CollisionResolutionAutoAlias, "", 2)
	require.Equal(t, 2, collision.DistinctSourceCount())
	var aliases int64
	require.NoError(t, db.Model(&models.ActressAlias{}).Where("alias_name_key = ?", models.NormalizeActressNameKey("Corroborated Alias")).Count(&aliases).Error)
	require.EqualValues(t, 1, aliases)
}

func TestMovieRepositoryAutoAliasOwnershipConflictRollsBack(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewMovieRepository(db)
	actress := models.Actress{DMMID: 42605, LastName: "Canonical", FirstName: "Owner", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Corroborated Alias", CanonicalName: "Different Owner"}).Error)
	_, err := repo.Upsert(t.Context(), corroborationMovie("ownership-rollback", "sourceA", actress.DMMID))
	require.NoError(t, err)
	_, err = repo.Upsert(t.Context(), corroborationMovie("ownership-rollback", "sourceB", actress.DMMID))
	require.ErrorIs(t, err, ErrActressAliasOwnershipConflict)
	requireCorroborationState(t, db, "ownership-rollback", models.CollisionResolutionAutoKeep, "sourceA", 1)
	var alias models.ActressAlias
	require.NoError(t, db.Where("alias_name_key = ?", models.NormalizeActressNameKey("Corroborated Alias")).Take(&alias).Error)
	require.Equal(t, "Different Owner", alias.CanonicalName)
}

func TestCreditHasIdentityEvidence(t *testing.T) {
	cases := []struct {
		name   string
		credit *models.MovieCredit
		want   bool
	}{
		{"nil credit", nil, false},
		{"no evidence", &models.MovieCredit{}, false},
		{"credited name", &models.MovieCredit{CreditedName: "Name"}, true},
		{"credited japanese name", &models.MovieCredit{CreditedJapaneseName: "名"}, true},
		{"override name", &models.MovieCredit{OverrideName: "Override"}, false},
		{"actress id", &models.MovieCredit{ActressID: 7}, true},
		{"bare actress pointer", &models.MovieCredit{Actress: &models.Actress{}}, false},
		{"named actress pointer", &models.MovieCredit{Actress: &models.Actress{JapaneseName: "名前"}}, true},
		{"dmm actress pointer", &models.MovieCredit{Actress: &models.Actress{DMMID: 5}}, true},
		{"scraped name", &models.MovieCredit{Scraped: models.Actress{LastName: "Scraped"}}, true},
		{"scraped dmm id", &models.MovieCredit{Scraped: models.Actress{DMMID: 9}}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, creditHasIdentityEvidence(tc.credit))
		})
	}
}

func TestPR260SuppressionAndRestoreFaultsRollbackOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		restore       bool
	}{
		{"suppress-collision", "BEFORE UPDATE OF status ON credit_collisions", false},
		{"suppress-projection", "BEFORE DELETE ON movie_actresses", false},
		{"restore-collision", "BEFORE UPDATE OF status ON credit_collisions", true},
		{"restore-projection", "BEFORE INSERT ON movie_actresses", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service, credit, collision := collisionFixture(t)
			require.NoError(t, db.Model(&models.CreditCollision{}).Where("id = ?", collision.ID).Update("user_pinned", true).Error)
			require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", credit.MovieContentID, credit.ActressID).Error)
			if tc.restore {
				require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
			}
			var creditBefore models.MovieCredit
			require.NoError(t, db.First(&creditBefore, credit.ID).Error)
			before := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
			var projectionBefore []uint
			require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", credit.MovieContentID).Pluck("actress_id", &projectionBefore).Error)
			require.NoError(t, db.Exec("CREATE TRIGGER fail_suppression "+tc.trigger+" BEGIN SELECT RAISE(ABORT, 'suppression fault'); END").Error)
			t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS fail_suppression").Error) })
			err := service.SetCreditSuppressed(context.Background(), credit.ID, !tc.restore)
			require.ErrorContains(t, err, "suppression fault")
			var savedCredit models.MovieCredit
			require.NoError(t, db.First(&savedCredit, credit.ID).Error)
			require.Equal(t, tc.restore, savedCredit.Suppressed)
			require.Equal(t, credit.ActressID, savedCredit.ActressID)
			require.Equal(t, credit.CreditedName, savedCredit.CreditedName)
			require.Equal(t, creditBefore.Origin, savedCredit.Origin)
			var savedCollision models.CreditCollision
			require.NoError(t, db.First(&savedCollision, collision.ID).Error)
			require.True(t, savedCollision.UserPinned)
			if tc.restore {
				require.Equal(t, models.CollisionStatusResolved, savedCollision.Status)
				require.Equal(t, models.CollisionResolutionBySuppression, savedCollision.Resolution)
			} else {
				require.Equal(t, models.CollisionStatusOpen, savedCollision.Status)
				require.Empty(t, savedCollision.Resolution)
			}
			var projectionAfter []uint
			require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", credit.MovieContentID).Pluck("actress_id", &projectionAfter).Error)
			require.Equal(t, projectionBefore, projectionAfter)
			after := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
			require.Equal(t, before.RenderGeneration, after.RenderGeneration)
			require.Equal(t, before.RenderDirty, after.RenderDirty)
		})
	}
}

func TestPR260ApplyPublicationTranslationLoadFailureNeverPublishes(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	seedArtifactPublicationMovie(t, db, "apply-translation", 3, true)
	require.NoError(t, db.Create(&models.MovieTranslation{MovieID: "apply-translation", Language: "en"}).Error)
	require.NoError(t, db.Exec("DROP TABLE movie_translations").Error)
	called := false
	err := NewMovieRepository(db).WithApplyPublicationFence(context.Background(), "apply-translation", 3, func(*models.Movie) error { called = true; return nil })
	require.ErrorContains(t, err, "movie_translations")
	require.False(t, called)
	saved := loadArtifactPublicationMovie(t, db, "apply-translation")
	require.True(t, saved.RenderDirty)
	require.EqualValues(t, 3, saved.RenderGeneration)
}

func TestPR260PublicationWriterFailuresKeepMovieAndSkipCallback(t *testing.T) {
	for _, tc := range []struct {
		name, trigger   string
		artifact, dirty bool
	}{
		{"apply-lock", "BEFORE UPDATE OF render_generation ON movies", false, true},
		{"artifact-lock", "BEFORE UPDATE OF render_generation ON movies", true, true},
		{"admission", "BEFORE UPDATE OF render_dirty ON movies", true, false},
		{"clean", "BEFORE UPDATE OF render_dirty ON movies", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupBaseRepoTestDB(t)
			seedArtifactPublicationMovie(t, db, "fault-movie", 4, tc.dirty)
			require.NoError(t, db.Exec("CREATE TRIGGER fail_publication "+tc.trigger+" BEGIN SELECT RAISE(ABORT, 'writer fault'); END").Error)
			t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS fail_publication").Error) })
			called := false
			publish := func(*models.Movie) error { called = true; return nil }
			repo := NewMovieRepository(db)
			var err error
			if tc.artifact {
				err = repo.WithApplyArtifactPublicationFence(context.Background(), "fault-movie", 4, publish)
			} else {
				err = repo.WithApplyPublicationFence(context.Background(), "fault-movie", 4, publish)
			}
			require.ErrorContains(t, err, "writer fault")
			require.Equal(t, tc.name == "clean", called)
			saved := loadArtifactPublicationMovie(t, db, "fault-movie")
			require.EqualValues(t, 4, saved.RenderGeneration)
			require.Equal(t, tc.dirty, saved.RenderDirty)
		})
	}
}

func TestPR260PublicationLoadFailureNeverCallsPublisher(t *testing.T) {
	for _, artifact := range []bool{false, true} {
		t.Run(map[bool]string{true: "artifact", false: "apply"}[artifact], func(t *testing.T) {
			db := setupBaseRepoTestDB(t)
			seedArtifactPublicationMovie(t, db, "load-fault", 2, true)
			require.NoError(t, db.Exec("DROP TABLE movie_credits").Error)
			called := false
			publish := func(*models.Movie) error { called = true; return nil }
			repo := NewMovieRepository(db)
			var err error
			if artifact {
				err = repo.WithApplyArtifactPublicationFence(context.Background(), "load-fault", 2, publish)
			} else {
				err = repo.WithApplyPublicationFence(context.Background(), "load-fault", 2, publish)
			}
			require.ErrorContains(t, err, "movie_credits")
			require.False(t, called)
			saved := loadArtifactPublicationMovie(t, db, "load-fault")
			require.True(t, saved.RenderDirty)
			require.EqualValues(t, 2, saved.RenderGeneration)
		})
	}
}

func TestPR260PublicationAdmissionGuards(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	repo := NewMovieRepository(db)
	for _, artifact := range []bool{false, true} {
		called := false
		publish := func(*models.Movie) error { called = true; return nil }
		var err error
		if artifact {
			err = repo.WithApplyArtifactPublicationFence(context.Background(), " ", 1, publish)
			require.ErrorContains(t, err, "empty content id")
			err = repo.WithApplyArtifactPublicationFence(context.Background(), "guard", 1, nil)
			require.ErrorContains(t, err, "nil publisher")
		} else {
			err = repo.WithApplyPublicationFence(context.Background(), " ", 1, publish)
			require.ErrorContains(t, err, "empty content id")
			err = repo.WithApplyPublicationFence(context.Background(), "guard", 1, nil)
			require.ErrorContains(t, err, "nil publisher")
		}
		require.False(t, called)
	}
	seedArtifactPublicationMovie(t, db, "guard", 7, false)
	called := false
	err := repo.WithApplyPublicationFence(context.Background(), "guard", 6, func(*models.Movie) error { called = true; return nil })
	require.ErrorIs(t, err, ErrApplyPublicationStale)
	require.False(t, called)
	require.False(t, loadArtifactPublicationMovie(t, db, "guard").RenderDirty)
	actress := models.Actress{FirstName: "Guard", Verified: true}
	require.NoError(t, db.Create(&actress).Error)
	credit := models.MovieCredit{MovieContentID: "guard", ActressID: actress.ID}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Create(&models.CreditCollision{CreditID: credit.ID, MovieContentID: "guard", Status: models.CollisionStatusOpen, Field: models.CreditFieldCreditedName}).Error)
	err = repo.WithApplyArtifactPublicationFence(context.Background(), "guard", 7, func(*models.Movie) error { called = true; return nil })
	require.ErrorIs(t, err, ErrApplyArtifactPublicationBlocked)
	require.False(t, called)
	require.False(t, loadArtifactPublicationMovie(t, db, "guard").RenderDirty)
}

func TestPR260PublicationPreloadFailureRollsBackAdmission(t *testing.T) {
	db := setupBaseRepoTestDB(t)
	seedArtifactPublicationMovie(t, db, "preload", 5, false)
	// A present association makes the preload query authoritative, not an empty shortcut.
	require.NoError(t, db.Create(&models.MovieTranslation{MovieID: "preload", Language: "en"}).Error)
	require.NoError(t, db.Exec("DROP TABLE movie_translations").Error)
	called := false
	err := NewMovieRepository(db).WithApplyArtifactPublicationFence(context.Background(), "preload", 5, func(*models.Movie) error { called = true; return nil })
	require.ErrorContains(t, err, "movie_translations")
	require.False(t, called)
	saved := loadArtifactPublicationMovie(t, db, "preload")
	require.False(t, saved.RenderDirty)
	require.EqualValues(t, 5, saved.RenderGeneration)
}

func TestPR260RestoreJapaneseAndAliasIdentity(t *testing.T) {
	for _, mode := range []string{"japanese", "alias", "alias-query-fault"} {
		t.Run(mode, func(t *testing.T) {
			db, service, credit, collision := collisionFixture(t)
			require.NoError(t, db.Model(&credit).Updates(map[string]interface{}{"credited_name": "", "credited_japanese_name": "日本名"}).Error)
			require.NoError(t, db.Model(&collision).Updates(map[string]interface{}{"reported_value": "日本名", "canonical_value": "Truth Original"}).Error)
			if mode != "japanese" {
				require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", credit.ActressID).Update("japanese_name", "別名").Error)
				require.NoError(t, db.Create(&models.ActressAlias{AliasName: "日本名", CanonicalName: "Original Truth"}).Error)
			} else {
				require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", credit.ActressID).Update("japanese_name", "日本名").Error)
			}
			require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
			before := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
			const hook = "pr260_alias_restore_query_fault"
			if mode == "alias-query-fault" {
				require.NoError(t, db.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
					if tx.Statement.Table == "actress_aliases" {
						tx.AddError(errors.New("alias lookup fault"))
					}
				}))
				t.Cleanup(func() { db.Callback().Query().Remove(hook) })
			}
			err := service.SetCreditSuppressed(context.Background(), credit.ID, false)
			if mode == "alias-query-fault" {
				require.ErrorContains(t, err, "alias lookup fault")
				var stored models.MovieCredit
				require.NoError(t, db.First(&stored, credit.ID).Error)
				require.True(t, stored.Suppressed)
				require.Equal(t, credit.ActressID, stored.ActressID)
				db.Callback().Query().Remove(hook)
				require.Equal(t, before.RenderGeneration, loadArtifactPublicationMovie(t, db, credit.MovieContentID).RenderGeneration)
			} else {
				require.NoError(t, err)
				var stored models.MovieCredit
				require.NoError(t, db.First(&stored, credit.ID).Error)
				require.False(t, stored.Suppressed)
				require.Equal(t, "日本名", stored.CreditedJapaneseName)
				var open int64
				require.NoError(t, db.Model(&models.CreditCollision{}).Where("credit_id = ? AND status = ?", credit.ID, models.CollisionStatusOpen).Count(&open).Error)
				require.Zero(t, open, "Japanese canonical and recorded alias are both valid identities")
			}
		})
	}
}

func TestPR260ResidualRestoreNewCollisionInsertRollsBack(t *testing.T) {
	db, service, credit, existing := collisionFixture(t)
	require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", credit.ActressID).Update("thumb_url", "https://example.com/old.jpg").Error)
	require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	before := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	require.NoError(t, db.Exec("CREATE TRIGGER pr260_residual_insert BEFORE INSERT ON credit_collisions BEGIN SELECT RAISE(ABORT, 'new collision insert fault'); END").Error)
	t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS pr260_residual_insert").Error) })
	err := service.SetCreditSuppressed(context.Background(), credit.ID, false)
	require.ErrorContains(t, err, "new collision insert fault")
	var saved models.MovieCredit
	require.NoError(t, db.First(&saved, credit.ID).Error)
	require.True(t, saved.Suppressed)
	require.Equal(t, credit.ActressID, saved.ActressID)
	var collision models.CreditCollision
	require.NoError(t, db.First(&collision, existing.ID).Error)
	require.Equal(t, models.CollisionStatusResolved, collision.Status)
	require.Equal(t, models.CollisionResolutionBySuppression, collision.Resolution)
	var count int64
	require.NoError(t, db.Model(&models.CreditCollision{}).Where("credit_id = ?", credit.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)
	after := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	require.Equal(t, before.RenderGeneration, after.RenderGeneration)
	require.Equal(t, before.RenderDirty, after.RenderDirty)
}

func TestPR260ResidualJapaneseIdentityRestoresPinnedCollision(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", credit.ActressID).Update("verified", false).Error)
	require.NoError(t, db.Model(&models.MovieCredit{}).Where("id = ?", credit.ID).Updates(map[string]interface{}{"credited_name": "", "credited_japanese_name": "日本語名"}).Error)
	require.NoError(t, db.Model(&models.CreditCollision{}).Where("id = ?", collision.ID).Updates(map[string]interface{}{"field": models.CreditFieldIdentityLink, "reported_value": "日本語名", "user_pinned": true}).Error)
	require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, false))
	var saved models.MovieCredit
	require.NoError(t, db.First(&saved, credit.ID).Error)
	require.False(t, saved.Suppressed)
	require.Equal(t, credit.ActressID, saved.ActressID)
	require.Equal(t, "日本語名", saved.CreditedJapaneseName)
	var restored models.CreditCollision
	require.NoError(t, db.First(&restored, collision.ID).Error)
	require.True(t, restored.UserPinned)
	require.Equal(t, models.CollisionStatusOpen, restored.Status)
	require.Equal(t, models.CreditFieldIdentityLink, restored.Field)
	require.Equal(t, "日本語名", restored.ReportedValue)
}

func TestPR260ResidualRelinkProjectionFailureRollsBackMerge(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	target := models.Actress{FirstName: "Target", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&target).Error)
	survivor := models.MovieCredit{MovieContentID: credit.MovieContentID, ActressID: target.ID, Origin: "scrape"}
	require.NoError(t, db.Create(&survivor).Error)
	require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", credit.MovieContentID, credit.ActressID).Error)
	require.NoError(t, db.Model(&models.CreditCollision{}).Where("id = ?", collision.ID).Update("user_pinned", true).Error)
	before := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	require.NoError(t, db.Exec("CREATE TRIGGER pr260_residual_projection BEFORE DELETE ON movie_actresses BEGIN SELECT RAISE(ABORT, 'projection delete fault'); END").Error)
	t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS pr260_residual_projection").Error) })
	_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionReassign, target.ID)
	require.ErrorContains(t, err, "projection delete fault")
	var original, savedTarget models.MovieCredit
	require.NoError(t, db.First(&original, credit.ID).Error)
	require.NoError(t, db.First(&savedTarget, survivor.ID).Error)
	require.Equal(t, credit.ActressID, original.ActressID)
	require.Equal(t, target.ID, savedTarget.ActressID)
	var stored models.CreditCollision
	require.NoError(t, db.First(&stored, collision.ID).Error)
	require.Equal(t, credit.ID, stored.CreditID)
	require.True(t, stored.UserPinned)
	require.Equal(t, models.CollisionStatusOpen, stored.Status)
	var projection []uint
	require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", credit.MovieContentID).Pluck("actress_id", &projection).Error)
	require.Equal(t, []uint{credit.ActressID}, projection)
	after := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	require.Equal(t, before.RenderGeneration, after.RenderGeneration)
	require.Equal(t, before.RenderDirty, after.RenderDirty)
}

func finalTranslationData(names ...string) []models.ActressTranslationData {
	out := make([]models.ActressTranslationData, len(names))
	for i, name := range names {
		out[i] = models.ActressTranslationData{ActressIndex: i, Language: "en", DisplayName: name}
	}
	return out
}

func TestFinalTranslationIdentityMappingFailureBranches(t *testing.T) {
	t.Run("deduplicates resolved ids", func(t *testing.T) {
		db := newCreditTestDB(t)
		actress := models.Actress{DMMID: 982071, FirstName: "Same"}
		require.NoError(t, db.Create(&actress).Error)
		mapped, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{actress}, []models.MovieCredit{{Scraped: models.Actress{FirstName: "Other"}}, {ActressID: actress.ID, Scraped: actress}, {ActressID: actress.ID, Scraped: actress}})
		require.NoError(t, err)
		require.Nil(t, mapped)
	})
	t.Run("resolved identity reload", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Migrator().DropTable(&models.Actress{}))
		_, err := actressTranslationIDsByIdentityTx(db.DB, []models.Actress{{DMMID: 1}}, []models.MovieCredit{{ActressID: 1}})
		require.Error(t, err)
	})
	t.Run("upsert propagation", func(t *testing.T) {
		db := newCreditTestDB(t)
		verified := models.Actress{DMMID: 982072, FirstName: "Verified", Verified: true, Origin: ActressOriginUser}
		require.NoError(t, db.Create(&verified).Error)
		name := "final:translation-identity-reload"
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.Actress); ok {
				_ = tx.AddError(errors.New("resolved identity reload"))
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
		movie := &models.Movie{ContentID: "identity-reload-error", ID: "identity-reload-error", Actresses: []models.Actress{verified}, Credits: []models.MovieCredit{{Scraped: verified}}}
		_, err := NewMovieRepository(db).UpsertWithTranslations(t.Context(), movie, nil, finalTranslationData("Verified EN"))
		require.Error(t, err)
	})
}

func TestFinalMergeTranslationNormalizationFailures(t *testing.T) {
	for _, test := range []struct {
		name                                      string
		targetLanguage, sourceLanguage, operation string
		occurrence                                int
	}{
		{name: "target normalize update", targetLanguage: " EN ", sourceLanguage: "ja", operation: "update", occurrence: 1},
		{name: "source list", targetLanguage: "en", sourceLanguage: "ja", operation: "query", occurrence: 2},
		{name: "source normalize update", targetLanguage: "en", sourceLanguage: " JA ", operation: "update", occurrence: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			target := models.Actress{FirstName: "Same"}
			source := models.Actress{FirstName: "Same"}
			require.NoError(t, db.Create(&target).Error)
			require.NoError(t, db.Create(&source).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: target.ID, Language: test.targetLanguage}).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: test.sourceLanguage}).Error)
			injectDatabaseCallbackError(t, db, test.operation, "actress_translations", test.occurrence)
			require.Error(t, reconcileMergedActressTranslationsTx(db.DB, target.ID, source.ID, "same", "same", "same"))
		})
	}
}

func TestFinalSaveMergedActressWriteFailure(t *testing.T) {
	db := newCreditTestDB(t)
	require.NoError(t, db.Close())
	previous := models.Actress{ID: 1, FirstName: "Before"}
	merged := models.Actress{ID: 1, FirstName: "After"}
	require.Error(t, saveMergedActressTx(db.DB, &previous, &merged))
}

func TestActressTranslationUpsertTxRejectsEmptyBeforeDatabaseOperation(t *testing.T) {
	db := newCreditTestDB(t)
	require.NoError(t, db.Close())
	record := models.ActressTranslation{ActressID: 1, Language: "  "}
	err := newActressTranslationRepository(db).UpsertTx(db.DB, &record)
	require.ErrorIs(t, err, ErrInvalidLookup)
	require.False(t, errors.Is(err, ErrNotFound))
	require.Equal(t, "  ", record.Language)
}

func TestTransitionActressCanonicalNamesGuardAndFailureContracts(t *testing.T) {
	t.Run("nil prior identity", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.Nil(t, canonicalActressRepresentations(nil))
		require.NoError(t, transitionActressCanonicalNamesTx(db.DB, 1, nil))
	})

	t.Run("missing and unnamed current identity", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.Error(t, transitionActressCanonicalNamesTx(db.DB, 999999, &models.Actress{FirstName: "Before"}))
		unnamed := models.Actress{Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&unnamed).Error)
		require.NoError(t, transitionActressCanonicalNamesTx(db.DB, unnamed.ID, &models.Actress{FirstName: "Before"}))
	})

	t.Run("alias lookup failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		current := models.Actress{FirstName: "After", Verified: true, Origin: ActressOriginImport}
		require.NoError(t, db.Create(&current).Error)
		injectDatabaseCallbackError(t, db, "query", "actress_aliases", 1)
		require.Error(t, transitionActressCanonicalNamesTx(db.DB, current.ID, &models.Actress{FirstName: "Before"}))
		var aliases int64
		require.NoError(t, db.Model(&models.ActressAlias{}).Count(&aliases).Error)
		require.Zero(t, aliases)
	})

	t.Run("owned alias update failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		current := models.Actress{FirstName: "After", JapaneseName: "新名", Verified: true, Origin: ActressOriginImport}
		require.NoError(t, db.Create(&current).Error)
		alias := models.ActressAlias{AliasName: "旧名", CanonicalName: "Name Before"}
		require.NoError(t, db.Create(&alias).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_owned_alias_update BEFORE UPDATE ON actress_aliases WHEN OLD.alias_name = '旧名' BEGIN SELECT RAISE(ABORT, 'injected owned alias update failure'); END").Error)
		previous := models.Actress{FirstName: "Before", LastName: "Name", JapaneseName: "旧名"}
		require.Error(t, transitionActressCanonicalNamesTx(db.DB, current.ID, &previous))
		require.NoError(t, db.First(&alias, alias.ID).Error)
		require.Equal(t, "Name Before", alias.CanonicalName)
	})
}

func openLegacyLifecycleDB(t *testing.T, foreignKeys bool, name string) *DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), name) + map[bool]string{false: "?_foreign_keys=0", true: "?_foreign_keys=1"}[foreignKeys]
	db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	return db
}

func TestDeleteStaleCandidatesLegacyGuardQueryFailureRollsBack(t *testing.T) {
	db := openLegacyLifecycleDB(t, false, "candidate-guard-failure.db")
	candidate := models.Actress{JapaneseName: "Guard Failure", Origin: ActressOriginScrape}
	require.NoError(t, db.Create(&candidate).Error)
	require.NoError(t, db.Exec("UPDATE actresses SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-48*time.Hour), candidate.ID).Error)
	require.NoError(t, db.Exec("DROP TABLE movie_actresses").Error)

	pruned, err := NewActressRepository(db).DeleteStaleCandidates(t.Context(), time.Now().UTC().Add(-24*time.Hour))
	require.ErrorContains(t, err, "stale candidate")
	require.Zero(t, pruned)
	require.NoError(t, db.First(&models.Actress{}, candidate.ID).Error)
}

// When no identity matches the exact order, the swapped order still resolves.
func TestSwappedNameOrderStillMatchesWhenUnique(t *testing.T) {
	db := newCreditTestDB(t)
	repos := db.Repositories()
	ctx := context.Background()

	only := models.Actress{FirstName: "Li", LastName: "Na", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&only).Error)

	movie := creditMovie("order-swapped", []models.MovieCredit{{
		CreditedName: "Li Na",
		Scraped:      models.Actress{FirstName: "Na", LastName: "Li"},
	}})
	saved, err := repos.MovieRepo.UpsertWithTranslations(ctx, movie, nil, nil)
	require.NoError(t, err)
	require.Len(t, saved.Credits, 1)
	assert.Equal(t, only.ID, saved.Credits[0].ActressID, "a unique swapped match still resolves")

	var count int64
	require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
	assert.Equal(t, int64(1), count)
}

func TestQuarantinePositiveDMMNameMatchPropagatesLookupFailure(t *testing.T) {
	db := newCreditTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	found, outcome, err := quarantinePositiveDMMNameMatchTx(db.WithContext(ctx), &models.Actress{DMMID: 444, FirstName: "Failed"})
	require.Error(t, err)
	require.Nil(t, found)
	require.Equal(t, ResolutionAmbiguous, outcome)
}

func injectDatabaseCallbackError(t *testing.T, db *DB, operation, table string, occurrence int) {
	t.Helper()
	name := fmt.Sprintf("pr260:%s:%s:%d", operation, table, occurrence)
	seen := 0
	callback := func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != table {
			return
		}
		seen++
		if seen == occurrence {
			_ = tx.AddError(errors.New("injected database error"))
		}
	}
	switch operation {
	case "query":
		require.NoError(t, db.DB.Callback().Query().Before("gorm:query").Register(name, callback))
		t.Cleanup(func() { _ = db.DB.Callback().Query().Remove(name) })
	case "create":
		require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(name, callback))
		t.Cleanup(func() { _ = db.DB.Callback().Create().Remove(name) })
	case "update":
		require.NoError(t, db.DB.Callback().Update().Before("gorm:update").Register(name, callback))
		t.Cleanup(func() { _ = db.DB.Callback().Update().Remove(name) })
	case "delete":
		require.NoError(t, db.DB.Callback().Delete().Before("gorm:delete").Register(name, callback))
		t.Cleanup(func() { _ = db.DB.Callback().Delete().Remove(name) })
	}
}

func TestPR260RepositoryFactoriesAndPolicyGuards(t *testing.T) {
	db := newCreditTestDB(t)
	require.IsType(t, models.ActressAlias{}, NewActressAliasRepository(db).newEntity())
	require.IsType(t, models.CreditCollision{}, NewCreditCollisionRepository(db).newEntity())
	require.IsType(t, models.MovieCredit{}, NewMovieCreditRepository(db).newEntity())
	require.Equal(t, PolicyDecision{}, ApplyFieldCollisionPolicy(CollisionPolicyAutoKeep, nil, "", nil))
	require.Equal(t, PolicyDecision{AutoResolved: false}, ApplyFieldCollisionPolicy(CollisionPolicyAutoKeep, &models.CreditCollision{UserPinned: true}, "", nil))
	require.Equal(t, PolicyDecision{AutoResolved: false}, ApplyFieldCollisionPolicy(CollisionPolicyAutoKeep, &models.CreditCollision{Field: models.CreditFieldIdentityLink}, "", nil))
}

func TestPR260PromoteCandidateErrorPaths(t *testing.T) {
	t.Run("missing candidate", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		require.Error(t, repo.PromoteCandidate(context.Background(), 999999, "First", "Last", "", ""))
	})
	t.Run("alias persistence", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		candidate := models.Actress{FirstName: "Old", LastName: "Stage", Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&candidate).Error)
		injectDatabaseCallbackError(t, db, "create", "actress_aliases", 1)
		require.Error(t, repo.PromoteCandidate(context.Background(), candidate.ID, "New", "Canonical", "", ""))
	})
}

func TestPR260CollisionRecordErrors(t *testing.T) {
	for _, tc := range []struct {
		name, operation string
		existing        bool
	}{
		{"update", "update", true},
		{"create", "create", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service, credit, collision := collisionFixture(t)
			if !tc.existing {
				require.NoError(t, db.Delete(&collision).Error)
				collision.ID = 0
			}
			injectDatabaseCallbackError(t, db, tc.operation, "credit_collisions", 1)
			require.Error(t, service.Collisions.RecordTx(db.DB, &models.CreditCollision{CreditID: credit.ID, MovieContentID: credit.MovieContentID, Field: collision.Field, ReportedValue: collision.ReportedValue}, "dmm"))
		})
	}
}

func TestPR260MovieCreditUpsertRaceRecovery(t *testing.T) {
	db, service, credit, _ := collisionFixture(t)
	require.NoError(t, db.Delete(&credit).Error)
	incoming := models.MovieCredit{MovieContentID: credit.MovieContentID, ActressID: credit.ActressID, CreditedName: "race"}
	injected := false
	name := "pr260:credit-duplicate"
	require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if injected || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "movie_credits" {
			return
		}
		injected = true
		require.NoError(t, tx.Exec("INSERT INTO movie_credits (movie_content_id, actress_id, credited_name, created_at, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)", incoming.MovieContentID, incoming.ActressID, "winner").Error)
		_ = tx.AddError(gorm.ErrDuplicatedKey)
	}))
	t.Cleanup(func() { _ = db.DB.Callback().Create().Remove(name) })
	require.NoError(t, service.Credits.UpsertTx(db.DB, &incoming))
	require.NotZero(t, incoming.ID)
}

func TestPR260CandidateRaceRecovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scraped models.Actress
		insert  string
		args    []any
	}{
		{"dmm", models.Actress{DMMID: 81234, FirstName: "Race"}, "INSERT INTO actresses (dmm_id, first_name, verified, origin, created_at, updated_at) VALUES (?, ?, 0, 'scrape', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)", []any{81234, "Winner"}},
		{"name key", models.Actress{FirstName: "Key", LastName: "Race"}, "INSERT INTO actresses (first_name, last_name, verified, origin, name_key, created_at, updated_at) VALUES (?, ?, 0, 'scrape', ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)", []any{"Key", "Race", "race key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			name := "pr260:candidate-duplicate:" + tc.name
			fired := false
			require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
				if fired || tx.Statement == nil || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "actresses" {
					return
				}
				fired = true
				require.NoError(t, tx.Exec(tc.insert, tc.args...).Error)
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}))
			t.Cleanup(func() { _ = db.DB.Callback().Create().Remove(name) })
			found, err := createCandidateTx(db.DB.Session(&gorm.Session{SkipDefaultTransaction: true}), &tc.scraped, actressNameKey(&tc.scraped))
			require.NoError(t, err)
			require.NotZero(t, found.ID)
		})
	}
}

func TestPR260ActressRepositoryRemainingPaths(t *testing.T) {
	t.Run("alias second query error", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "alias", CanonicalName: "canonical"}).Error)
		injectDatabaseCallbackError(t, db, "query", "actresses", 1)
		_, err := repo.FindVerifiedByAlias(context.Background(), "alias")
		require.Error(t, err)
	})
	t.Run("import create error", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)
		require.Error(t, repo.ImportUpsert(context.Background(), &models.Actress{DMMID: 99111, FirstName: "new"}))
	})
	t.Run("import save error", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		existing := models.Actress{DMMID: 99112, FirstName: "old", Verified: false}
		require.NoError(t, db.Create(&existing).Error)
		injectDatabaseCallbackError(t, db, "update", "actresses", 1)
		require.Error(t, repo.ImportUpsert(context.Background(), &models.Actress{DMMID: existing.DMMID, FirstName: "new"}))
	})
}

func TestPR260ReconcileActressCollisionsErrors(t *testing.T) {
	t.Run("actress lookup", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "actresses", 1)
		require.Error(t, reconcileActressCollisionsTx(db.DB, 1))
	})
	t.Run("collision lookup", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		require.Error(t, reconcileActressCollisionsTx(db.DB, credit.ActressID))
	})
	t.Run("collision update", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "credit_collisions", 1)
		require.Error(t, reconcileActressCollisionsTx(db.DB, credit.ActressID))
	})
}

func TestPR260CollisionServiceDatabaseErrors(t *testing.T) {
	cases := []struct {
		name, operation, table string
		occurrence             int
		resolution             string
		field                  string
	}{
		{"resolve update", "update", "credit_collisions", 1, models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName},
		{"load collision", "query", "credit_collisions", 1, models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName},
		{"load credit", "query", "movie_credits", 1, models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName},
		{"force canonical", "update", "movie_credits", 1, models.CollisionResolutionKeepIdentity, models.CreditFieldCreditedName},
		{"identity adoption", "update", "actresses", 1, models.CollisionResolutionAdoptCanonical, models.CreditFieldIdentityLink},
		{"thumb adoption", "update", "actresses", 1, models.CollisionResolutionAdoptCanonical, models.CreditFieldReportedThumb},
		{"cjk adoption", "update", "actresses", 1, models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName},
		{"western adoption", "update", "actresses", 1, models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName},
		{"alias force canonical", "update", "movie_credits", 1, models.CollisionResolutionAdoptAlias, models.CreditFieldCreditedName},
		{"canonical dirty", "update", "movies", 1, models.CollisionResolutionAdoptCanonical, models.CreditFieldCreditedName},
		{"movie dirty", "update", "movies", 1, models.CollisionResolutionKeepIdentity, models.CreditFieldIdentityLink},
		{"remaining count", "query", "credit_collisions", 2, models.CollisionResolutionKeepIdentity, models.CreditFieldIdentityLink},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, service, _, collision := collisionFixture(t)
			collision.Field = tc.field
			if tc.name == "cjk adoption" {
				collision.ReportedValue = "日本名"
			} else {
				collision.ReportedValue = "Last First"
			}
			require.NoError(t, db.Save(&collision).Error)
			if tc.table == "movies" {
				require.NoError(t, db.Exec("CREATE TRIGGER pr260_fail_movie_update BEFORE UPDATE ON movies BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
			} else {
				injectDatabaseCallbackError(t, db, tc.operation, tc.table, tc.occurrence)
			}
			_, err := service.Resolve(context.Background(), collision.ID, tc.resolution, 0)
			require.Error(t, err)
		})
	}
}

func TestPR260CollisionServiceMutationErrors(t *testing.T) {
	t.Run("override update", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, service.UpdateCreditOverride(context.Background(), credit.ID, "x", true))
	})
	t.Run("override pluck", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		require.Error(t, service.UpdateCreditOverride(context.Background(), credit.ID, "x", true))
	})
	t.Run("suppressed update", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	})
	t.Run("close collisions", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "credit_collisions", 1)
		require.Error(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	})
	t.Run("suppressed pluck", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		require.Error(t, service.SetCreditSuppressed(context.Background(), credit.ID, false))
	})
	t.Run("suppressed legacy association delete", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		movie := models.Movie{ContentID: credit.MovieContentID}
		require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{{ID: credit.ActressID}}))
		require.NoError(t, db.Exec("CREATE TRIGGER pr260_fail_suppressed_legacy_delete BEFORE DELETE ON movie_actresses BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
		require.Error(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	})
	t.Run("unsuppressed legacy association insert", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		require.NoError(t, db.Exec("CREATE TRIGGER pr260_fail_unsuppressed_legacy_insert BEFORE INSERT ON movie_actresses BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
		require.Error(t, service.SetCreditSuppressed(context.Background(), credit.ID, false))
	})
}

func TestPR260CreditReassignmentPersistenceErrors(t *testing.T) {
	t.Run("mapping update", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Migrator().DropTable(&models.MovieCreditReassignment{}))
		require.Error(t, reassignCreditTx(db.DB, &credit, target.ID))
	})
	t.Run("mapping insert", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_credit_reassignment_insert BEFORE INSERT ON movie_credit_reassignments BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
		require.Error(t, reassignCreditTx(db.DB, &credit, target.ID))
	})
	t.Run("mapping target lookup", func(t *testing.T) {
		db := newCreditTestDB(t)
		u := creditCoverageUpserter(db)
		movie := creditCoverageMovie(t, db, "credit-reassignment-target")
		source := models.Actress{FirstName: "Source", Verified: true}
		target := models.Actress{FirstName: "Candidate", Verified: false}
		require.NoError(t, db.Create(&source).Error)
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCreditReassignment{MovieContentID: movie.ContentID, SourceActressID: source.ID, TargetActressID: target.ID}).Error)
		movie.Credits = []models.MovieCredit{{CreditedName: source.FullName(), Scraped: source}}
		require.Error(t, u.persistCreditsTx(db.DB, movie))
	})
}

func TestPersistCreditsTxReassignmentQueryError(t *testing.T) {
	db := newCreditTestDB(t)
	u := creditCoverageUpserter(db)
	movie := creditCoverageMovie(t, db, "credit-reassignment-query")
	require.NoError(t, db.Migrator().DropTable(&models.MovieCreditReassignment{}))
	require.Error(t, u.persistCreditsTx(db.DB, movie))
}

func TestPR260CollisionHelpersErrors(t *testing.T) {
	t.Run("alias helpers", func(t *testing.T) {
		db := newCreditTestDB(t)
		existing := models.ActressAlias{AliasName: "alias", CanonicalName: "old"}
		require.NoError(t, db.Create(&existing).Error)
		injectDatabaseCallbackError(t, db, "update", "actress_aliases", 1)
		require.Error(t, upsertAliasTx(db.DB, &models.ActressAlias{AliasName: "alias", CanonicalName: "new"}))
	})
	t.Run("alias find", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "actress_aliases", 1)
		require.Error(t, upsertAliasTx(db.DB, &models.ActressAlias{AliasName: "alias"}))
	})
	t.Run("alias create", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "create", "actress_aliases", 1)
		require.Error(t, upsertAliasTx(db.DB, &models.ActressAlias{AliasName: "alias"}))
	})
	t.Run("reassign lookup", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		require.Error(t, reassignCreditTx(db.DB, &credit, credit.ActressID+10))
	})
	t.Run("reassign update", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, reassignCreditTx(db.DB, &credit, credit.ActressID+10))
	})
	t.Run("transfer source query", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		require.Error(t, transferCollisionsTx(db.DB, 1, 2))
	})
	t.Run("transfer target query", func(t *testing.T) {
		db, _, credit, collision := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 2)
		require.Error(t, transferCollisionsTx(db.DB, credit.ID, credit.ID+1))
		require.NotZero(t, collision.ID)
	})
	t.Run("transfer move update", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "credit_collisions", 1)
		require.Error(t, transferCollisionsTx(db.DB, credit.ID, credit.ID+1))
	})
	require.Equal(t, "b", mergeSourceLists("", "b"))
	require.Equal(t, "a", mergeSourceLists("a", ""))
	require.Equal(t, "a,b", mergeSourceLists("a,,a", " b "))
}

func TestPR260IdentityResolutionErrorOutcomes(t *testing.T) {
	t.Run("verified alias catalog error", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "alias", CanonicalName: "canonical"}).Error)
		injectDatabaseCallbackError(t, db, "query", "actresses", 1)
		_, err := findVerifiedByAliasTx(db.DB, "alias", "", "")
		require.Error(t, err)
	})
	t.Run("candidate duplicate reload miss", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)
		_, err := createCandidateTx(db.DB, &models.Actress{DMMID: 42}, "")
		require.Error(t, err)
	})
	t.Run("ambiguous alias candidate error", func(t *testing.T) {
		db := newCreditTestDB(t)
		for _, a := range []models.Actress{{JapaneseName: "一", Verified: true}, {JapaneseName: "二", Verified: true}} {
			require.NoError(t, db.Create(&a).Error)
		}
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "別", CanonicalName: "一"}).Error)
		require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Name Alias", CanonicalName: "二"}).Error)
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)
		_, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{JapaneseName: "別", FirstName: "Alias", LastName: "Name"})
		require.Equal(t, ResolutionAmbiguous, outcome)
		require.Error(t, err)
	})
	t.Run("verified name query error", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "actresses", 1)
		_, _, err := ResolveActressIdentityTx(db.DB, &models.Actress{FirstName: "First", LastName: "Last"})
		require.Error(t, err)
	})
	t.Run("ambiguous name candidate error", func(t *testing.T) {
		db := newCreditTestDB(t)
		for i := 0; i < 2; i++ {
			require.NoError(t, db.Create(&models.Actress{FirstName: "Same", LastName: "Name", JapaneseName: fmt.Sprintf("名%d", i), Verified: true}).Error)
		}
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)
		_, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{FirstName: "Same", LastName: "Name"})
		require.Equal(t, ResolutionAmbiguous, outcome)
		require.Error(t, err)
	})
	t.Run("dmm candidate create error", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "create", "actresses", 1)
		_, outcome, err := ResolveActressIdentityTx(db.DB, &models.Actress{DMMID: 98765})
		require.Equal(t, ResolutionCandidateLinked, outcome)
		require.Error(t, err)
	})
}

func TestPR260MovieCreditUpsertUpdateError(t *testing.T) {
	db, service, credit, _ := collisionFixture(t)
	incoming := credit
	incoming.CreditedName = "changed"
	injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
	require.Error(t, service.Credits.UpsertTx(db.DB, &incoming))
	require.Equal(t, "movie/0", NewMovieCreditRepository(db).labelFunc(models.MovieCredit{MovieContentID: "movie"}))
	require.Equal(t, "0/", NewCreditCollisionRepository(db).labelFunc(models.CreditCollision{}))
	require.Equal(t, "", NewActressAliasRepository(db).labelFunc(models.ActressAlias{}))
}

func TestPR260ReassignAndTransferMutationErrors(t *testing.T) {
	t.Run("destination update", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}).Error)
		source.UserOverride = true
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, reassignCreditTx(db.DB, &source, target.ID))
	})
	t.Run("collision transfer", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}).Error)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		require.Error(t, reassignCreditTx(db.DB, &source, target.ID))
	})
	t.Run("direct credit update", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, reassignCreditTx(db.DB, &source, target.ID))
	})
	t.Run("merged source credit delete", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}).Error)
		injectDatabaseCallbackError(t, db, "delete", "movie_credits", 1)
		require.Error(t, reassignCreditTx(db.DB, &source, target.ID))
	})
	t.Run("legacy association insert", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Migrator().DropTable("movie_actresses"))
		require.Error(t, reassignCreditTx(db.DB, &source, target.ID))
	})
	t.Run("legacy association delete", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		movie := models.Movie{ContentID: source.MovieContentID}
		require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{{ID: source.ActressID}}))
		require.NoError(t, db.Exec("CREATE TRIGGER pr260_fail_legacy_delete BEFORE DELETE ON movie_actresses BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
		require.Error(t, reassignCreditTx(db.DB, &source, target.ID))
	})
	for _, operation := range []string{"update", "delete"} {
		t.Run("merged collision "+operation, func(t *testing.T) {
			db, _, source, sourceCollision := collisionFixture(t)
			target := models.Actress{FirstName: "Target", Verified: true}
			require.NoError(t, db.Create(&target).Error)
			targetCredit := models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}
			require.NoError(t, db.Create(&targetCredit).Error)
			require.NoError(t, db.Create(&models.CreditCollision{CreditID: targetCredit.ID, MovieContentID: source.MovieContentID, Field: sourceCollision.Field, ReportedValue: sourceCollision.ReportedValue, Status: models.CollisionStatusOpen}).Error)
			injectDatabaseCallbackError(t, db, operation, "credit_collisions", 1)
			require.Error(t, transferCollisionsTx(db.DB, source.ID, targetCredit.ID))
		})
	}
}

func TestPR260MoveCreditsErrors(t *testing.T) {
	t.Run("source credits query", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		require.Error(t, moveCredits(db.DB, 1, 2, "", "", ""))
	})
	t.Run("destination lookup", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 2)
		require.Error(t, moveCredits(db.DB, source.ActressID, source.ActressID+1, "", "", ""))
	})
	t.Run("destination update", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target"}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}).Error)
		source.UserOverride = true
		require.NoError(t, db.Save(&source).Error)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, moveCredits(db.DB, source.ActressID, target.ID, "", "", ""))
	})
	t.Run("collision transfer", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target"}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}).Error)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		require.Error(t, moveCredits(db.DB, source.ActressID, target.ID, "", "", ""))
	})
	t.Run("source credit delete", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target"}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: source.MovieContentID, ActressID: target.ID}).Error)
		injectDatabaseCallbackError(t, db, "delete", "movie_credits", 1)
		require.Error(t, moveCredits(db.DB, source.ActressID, target.ID, "", "", ""))
	})
	t.Run("credit move", func(t *testing.T) {
		db, _, source, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
		require.Error(t, moveCredits(db.DB, source.ActressID, source.ActressID+1, "", "", ""))
	})
	t.Run("target translation languages query", func(t *testing.T) {
		db := newCreditTestDB(t)
		injectDatabaseCallbackError(t, db, "query", "actress_translations", 1)
		require.Error(t, moveCredits(db.DB, 1, 2, "Same", "Same", "Same"))
	})
	for _, operation := range []string{"delete", "update"} {
		t.Run("translation "+operation, func(t *testing.T) {
			db := newCreditTestDB(t)
			source := models.Actress{FirstName: "Source"}
			target := models.Actress{FirstName: "Target"}
			require.NoError(t, db.Create(&source).Error)
			require.NoError(t, db.Create(&target).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: "en"}).Error)
			if operation == "delete" {
				require.NoError(t, db.Create(&models.ActressTranslation{ActressID: target.ID, Language: "en"}).Error)
			}
			injectDatabaseCallbackError(t, db, operation, "actress_translations", 1)
			if operation == "delete" {
				require.Error(t, moveCredits(db.DB, source.ID, target.ID, target.FullName(), source.FullName(), target.FullName()))
			} else {
				require.Error(t, moveCredits(db.DB, source.ID, target.ID, target.FullName(), source.FullName(), source.FullName()))
			}
		})
	}
	t.Run("stale target translation delete", func(t *testing.T) {
		db := newCreditTestDB(t)
		source := models.Actress{FirstName: "Source"}
		target := models.Actress{FirstName: "Target"}
		require.NoError(t, db.Create(&source).Error)
		require.NoError(t, db.Create(&target).Error)
		translation := models.ActressTranslation{ActressID: target.ID, Language: "en", SourceName: "Old Name"}
		require.NoError(t, db.Create(&translation).Error)
		injectDatabaseCallbackError(t, db, "delete", "actress_translations", 1)
		err := db.Transaction(func(tx *gorm.DB) error {
			return moveCredits(tx, source.ID, target.ID, "Old Name", "Final Name", "Final Name")
		})
		require.Error(t, err)
		require.NoError(t, db.First(&translation, translation.ID).Error)
		require.Equal(t, target.ID, translation.ActressID)
	})
	t.Run("source move after stale target delete rolls back", func(t *testing.T) {
		db := newCreditTestDB(t)
		source := models.Actress{FirstName: "Source"}
		target := models.Actress{FirstName: "Target"}
		require.NoError(t, db.Create(&source).Error)
		require.NoError(t, db.Create(&target).Error)
		staleTarget := models.ActressTranslation{ActressID: target.ID, Language: "en", SourceName: "Old Name"}
		freshSource := models.ActressTranslation{ActressID: source.ID, Language: "en", SourceName: "Final Name"}
		require.NoError(t, db.Create(&staleTarget).Error)
		require.NoError(t, db.Create(&freshSource).Error)
		injectDatabaseCallbackError(t, db, "update", "actress_translations", 1)
		err := db.Transaction(func(tx *gorm.DB) error {
			return moveCredits(tx, source.ID, target.ID, "Old Name", "Final Name", "Final Name")
		})
		require.Error(t, err)
		var rows []models.ActressTranslation
		require.NoError(t, db.Order("id").Find(&rows).Error)
		require.Len(t, rows, 2)
		require.Equal(t, target.ID, rows[0].ActressID)
		require.Equal(t, source.ID, rows[1].ActressID)
	})
	t.Run("target translation lookup", func(t *testing.T) {
		db := newCreditTestDB(t)
		source := models.Actress{FirstName: "Source"}
		target := models.Actress{FirstName: "Target"}
		require.NoError(t, db.Create(&source).Error)
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: "en"}).Error)
		injectDatabaseCallbackError(t, db, "query", "actress_translations", 1)
		require.Error(t, moveCredits(db.DB, source.ID, target.ID, "Same", "Same", "Same"))
	})
}

func TestPR260ExecuteMergeLateErrors(t *testing.T) {
	for _, stage := range []string{"credits", "dirty"} {
		t.Run(stage, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			target := models.Actress{FirstName: "Target", Verified: true}
			source := models.Actress{FirstName: "Source", Verified: true}
			require.NoError(t, db.Create(&target).Error)
			require.NoError(t, db.Create(&source).Error)
			movie := models.Movie{ContentID: "merge-late-" + stage, ID: "merge-late-" + stage}
			require.NoError(t, db.Create(&movie).Error)
			creditedActressID := target.ID
			if stage == "dirty" {
				creditedActressID = source.ID
			}
			require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: creditedActressID}).Error)
			plan, err := repo.merger.PlanMerge(context.Background(), target.ID, source.ID, nil)
			require.NoError(t, err)
			if stage == "credits" {
				injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
			} else {
				require.NoError(t, db.Exec("CREATE TRIGGER pr260_fail_merge_dirty BEFORE UPDATE ON movies BEGIN SELECT RAISE(ABORT, 'injected database error'); END").Error)
			}
			_, err = repo.merger.ExecuteMerge(context.Background(), plan, db)
			require.Error(t, err)
		})
	}
}

func TestPR260DuplicateRecoveryReloadErrors(t *testing.T) {
	t.Run("candidate", func(t *testing.T) {
		db := newCreditTestDB(t)
		name := "pr260:candidate-duplicate-reload-error"
		require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actresses" {
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		}))
		t.Cleanup(func() { _ = db.DB.Callback().Create().Remove(name) })
		_, err := createCandidateTx(db.DB, &models.Actress{DMMID: 777001}, "")
		require.Error(t, err)
	})
	t.Run("credit", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewMovieCreditRepository(db)
		name := "pr260:credit-duplicate-reload-error"
		require.NoError(t, db.DB.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "movie_credits" {
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		}))
		t.Cleanup(func() { _ = db.DB.Callback().Create().Remove(name) })
		err := repo.UpsertTx(db.DB, &models.MovieCredit{MovieContentID: "missing", ActressID: 777001})
		require.Error(t, err)
	})
}

func TestLegacyMovieUpsertCanonicalMutationInvalidatesTranslations(t *testing.T) {
	for _, field := range []string{"first", "last", "japanese"} {
		t.Run(field, func(t *testing.T) {
			db := newCreditTestDB(t)
			existing := models.Actress{DMMID: 882211, Verified: true, Origin: ActressOriginUser}
			incoming := models.Actress{DMMID: existing.DMMID}
			switch field {
			case "first":
				existing.LastName, incoming.FirstName, incoming.LastName = "Person", "New", "Person"
			case "last":
				existing.FirstName, incoming.FirstName, incoming.LastName = "New", "New", "Person"
			case "japanese":
				incoming.JapaneseName = "新名"
			}
			require.NoError(t, db.Create(&existing).Error)
			require.NoError(t, db.Create(&models.ActressTranslation{ActressID: existing.ID, Language: "en", DisplayName: "stale", SourceName: "translation:test"}).Error)
			movie := &models.Movie{ContentID: "legacy-" + field, ID: "LEGACY-" + field, DisplayTitle: "legacy", Actresses: []models.Actress{incoming}}
			_, err := NewMovieRepository(db).UpsertWithTranslations(t.Context(), movie, nil, nil)
			require.NoError(t, err)
			var count int64
			require.NoError(t, db.Model(&models.ActressTranslation{}).Where("actress_id = ?", existing.ID).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}

func TestLegacyMovieUpsertTranslationDeleteFailureRollsBackMovieAndCanonicalMutation(t *testing.T) {
	db := newCreditTestDB(t)
	actress := models.Actress{DMMID: 882213, LastName: "Person", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	translation := models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "Before EN"}
	require.NoError(t, db.Create(&translation).Error)
	original := models.Movie{ContentID: "legacy-rollback", ID: "LEGACY-ROLLBACK", DisplayTitle: "before", Actresses: []models.Actress{actress}}
	_, err := NewMovieRepository(db).Upsert(t.Context(), &original)
	require.NoError(t, err)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_legacy_translation_delete BEFORE DELETE ON actress_translations BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)

	changed := models.Movie{ContentID: original.ContentID, ID: original.ID, DisplayTitle: "after", Actresses: []models.Actress{{DMMID: actress.DMMID, FirstName: "New", LastName: actress.LastName}}}
	_, err = NewMovieRepository(db).UpsertWithTranslations(t.Context(), &changed, nil, nil)
	require.Error(t, err)
	var storedActress models.Actress
	require.NoError(t, db.First(&storedActress, actress.ID).Error)
	require.Empty(t, storedActress.FirstName)
	var storedMovie models.Movie
	require.NoError(t, db.First(&storedMovie, "content_id = ?", original.ContentID).Error)
	require.Equal(t, "before", storedMovie.DisplayTitle)
	require.NoError(t, db.First(&translation, translation.ID).Error)
}

func TestResolveActressGroupRaceRetryDeleteFailureRollsBackCanonicalMutation(t *testing.T) {
	db := newCreditTestDB(t)
	existing := models.Actress{DMMID: 882215, LastName: "Person"}
	require.NoError(t, db.Create(&existing).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: existing.ID, Language: "en", DisplayName: "stale"}).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_race_translation_delete BEFORE DELETE ON actress_translations BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
	incoming := []models.Actress{{DMMID: existing.DMMID, FirstName: "Race", LastName: existing.LastName}}
	calls := 0
	lookup := func(tx *gorm.DB, _ *models.Actress) (models.Actress, bool, error) {
		calls++
		if calls == 1 {
			return models.Actress{}, false, nil
		}
		var found models.Actress
		err := tx.First(&found, existing.ID).Error
		return found, err == nil, err
	}
	name := "test:legacy-race-delete-failure"
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "actresses" {
			_ = tx.AddError(gorm.ErrDuplicatedKey)
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })
	err := db.Transaction(func(tx *gorm.DB) error {
		return NewMovieRepository(db).upserter.resolveActressGroup(tx, incoming, []actressGroupEntry{{index: 0, act: &incoming[0]}}, lookup)
	})
	require.Error(t, err)
	var stored models.Actress
	require.NoError(t, db.First(&stored, existing.ID).Error)
	require.Empty(t, stored.FirstName)
	var count int64
	require.NoError(t, db.Model(&models.ActressTranslation{}).Where("actress_id = ?", existing.ID).Count(&count).Error)
	require.Equal(t, int64(1), count)
}

func TestFreshTranslationsByActressCompatibilityReturnsFindError(t *testing.T) {
	db := newCreditTestDB(t)
	require.NoError(t, db.Exec("DROP TABLE actress_translations").Error)
	translations, err := NewActressRepository(db).FreshTranslationsByActress(t.Context(), 42)
	require.Error(t, err)
	require.Nil(t, translations)
}

func TestMergeTranslationOverlapUsesNormalizedLanguageAndTargetProvenance(t *testing.T) {
	db := newCreditTestDB(t)
	target := models.Actress{FirstName: "Same"}
	source := models.Actress{FirstName: "Same"}
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&source).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: target.ID, Language: "EN", DisplayName: "target", SourceName: "provider-target"}).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: source.ID, Language: " en ", DisplayName: "source", SourceName: "provider-source"}).Error)
	require.NoError(t, reconcileMergedActressTranslationsTx(db.DB, target.ID, source.ID, "same", "same", "same"))
	var rows []models.ActressTranslation
	require.NoError(t, db.Order("id").Find(&rows).Error)
	require.Len(t, rows, 1)
	require.Equal(t, target.ID, rows[0].ActressID)
	require.Equal(t, "en", rows[0].Language)
	require.Equal(t, "target", rows[0].DisplayName)
	require.Equal(t, "provider-target", rows[0].SourceName)
}

func renameIdentityFixture(t *testing.T) (*DB, *ActressRepository, models.Actress, models.Movie, models.ActressAlias, models.CreditCollision) {
	t.Helper()
	db := newCreditTestDB(t)
	actress := models.Actress{FirstName: "Truth", LastName: "Original", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	movie := models.Movie{ContentID: "rename-identity", ID: "rename-identity", RenderGeneration: 7}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, CreditedName: "Person Reported"}
	require.NoError(t, db.Create(&credit).Error)
	alias := models.ActressAlias{AliasName: "Adopted Alias", CanonicalName: actress.FullName()}
	require.NoError(t, db.Create(&alias).Error)
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Renamed Person", CanonicalValue: actress.FullName(), Status: models.CollisionStatusOpen}
	require.NoError(t, db.Create(&collision).Error)
	return db, NewActressRepository(db), actress, movie, alias, collision
}

func TestPR260ReviewRenameRollsBackAliasAndCollisionFailures(t *testing.T) {
	for _, tc := range []struct{ name, operation, table string }{
		{name: "alias retarget", operation: "update", table: "actress_aliases"},
		{name: "collision reconcile", operation: "update", table: "credit_collisions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, repo, actress, movie, alias, collision := renameIdentityFixture(t)
			injectDatabaseCallbackError(t, db, tc.operation, tc.table, 1)
			err := repo.RenameNameFields(context.Background(), actress.ID, "Person", "Renamed", "")
			require.Error(t, err)
			require.NoError(t, db.First(&actress, actress.ID).Error)
			require.Equal(t, "Truth", actress.FirstName)
			require.Equal(t, "Original", actress.LastName)
			require.NoError(t, db.First(&alias, alias.ID).Error)
			require.Equal(t, "Original Truth", alias.CanonicalName)
			require.NoError(t, db.First(&collision, collision.ID).Error)
			require.Equal(t, models.CollisionStatusOpen, collision.Status)
			require.Equal(t, "Original Truth", collision.CanonicalValue)
			require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
			require.False(t, movie.RenderDirty)
			require.Equal(t, int64(7), movie.RenderGeneration)
		})
	}
}

func TestPR260ReviewRenameDatabaseFailuresRollback(t *testing.T) {
	t.Run("load", func(t *testing.T) {
		db := newCreditTestDB(t)
		err := NewActressRepository(db).RenameNameFields(context.Background(), 999999, "New", "Name", "")
		require.Error(t, err)
	})

	t.Run("actress update", func(t *testing.T) {
		db, repo, actress, movie, alias, _ := renameIdentityFixture(t)
		injectDatabaseCallbackError(t, db, "update", "actresses", 1)
		err := repo.RenameNameFields(context.Background(), actress.ID, "Person", "Renamed", "")
		require.Error(t, err)
		require.NoError(t, db.First(&actress, actress.ID).Error)
		require.Equal(t, "Original Truth", actress.FullName())
		require.NoError(t, db.First(&alias, alias.ID).Error)
		require.Equal(t, "Original Truth", alias.CanonicalName)
		require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
		require.False(t, movie.RenderDirty)
	})

	t.Run("dirty generation", func(t *testing.T) {
		db, repo, actress, movie, alias, collision := renameIdentityFixture(t)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_rename_dirty BEFORE UPDATE OF render_dirty ON movies BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
		err := repo.RenameNameFields(context.Background(), actress.ID, "Person", "Renamed", "")
		require.Error(t, err)
		require.NoError(t, db.First(&actress, actress.ID).Error)
		require.Equal(t, "Original Truth", actress.FullName())
		require.NoError(t, db.First(&alias, alias.ID).Error)
		require.Equal(t, "Original Truth", alias.CanonicalName)
		require.NoError(t, db.First(&collision, collision.ID).Error)
		require.Equal(t, models.CollisionStatusOpen, collision.Status)
		require.NoError(t, db.First(&movie, "content_id = ?", movie.ContentID).Error)
		require.False(t, movie.RenderDirty)
		require.Equal(t, int64(7), movie.RenderGeneration)
	})
}

func TestRefreshIdentitySnapshotCreditsTxGuards(t *testing.T) {
	db := newCreditTestDB(t)

	// No previous identity snapshot means there is nothing to re-derive.
	require.NoError(t, refreshIdentitySnapshotCreditsTx(db.DB, 1, nil, "First", "Last", ""))

	// A previous identity without any canonical name has no snapshot to match.
	require.NoError(t, refreshIdentitySnapshotCreditsTx(db.DB, 1, &models.Actress{ThumbURL: "https://only-thumb"}, "First", "Last", ""))

	// A blank new canonical name leaves the credits untouched as well.
	previous := &models.Actress{FirstName: "Old", LastName: "Name"}
	require.NoError(t, refreshIdentitySnapshotCreditsTx(db.DB, 1, previous, "", "", ""))
}

func TestRenameIdentityFieldsPropagatesSnapshotRefreshFailure(t *testing.T) {
	db := newCreditTestDB(t)
	repos := db.Repositories()

	identity := models.Actress{FirstName: "Boom", LastName: "Case", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&identity).Error)
	credit := models.MovieCredit{MovieContentID: "boom-movie", ActressID: identity.ID, CreditedName: "Case Boom", Source: "legacy", Origin: string(models.CreditOriginUser)}
	require.NoError(t, db.Create(&credit).Error)

	// Force the snapshot refresh UPDATE to fail: the rename must propagate the
	// error and roll the whole transaction back.
	require.NoError(t, db.Exec("CREATE TRIGGER fail_credit_update BEFORE UPDATE ON movie_credits BEGIN SELECT RAISE(ABORT, 'boom'); END;").Error)

	err := repos.ActressRepo.RenameIdentityFields(context.Background(), identity.ID, "New", "Boom", "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "identity snapshot credits")

	var stored models.Actress
	require.NoError(t, db.First(&stored, identity.ID).Error)
	assert.Equal(t, "Boom", stored.FirstName, "the identity rename rolls back with the failed refresh")
}

func TestRenderInvalidationHelperGuardsAndFailures(t *testing.T) {
	t.Run("normalization", func(t *testing.T) {
		require.Equal(t, []string{"a", "b"}, uniqueContentIDs([]string{"", "b", "a", "b"}))
		ids, err := movieContentIDsForActressesTx(newCreditTestDB(t).DB)
		require.NoError(t, err)
		require.Nil(t, ids)
	})
	t.Run("missing credit", func(t *testing.T) {
		db := newCreditTestDB(t)
		_, err := movieContentIDForCreditTx(db.DB, 999)
		require.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("missing movies are skipped", func(t *testing.T) {
		db := newCreditTestDB(t)
		snapshots, err := captureMovieRenderSnapshotsTx(db.DB, []string{"missing"})
		require.NoError(t, err)
		require.Empty(t, snapshots)
		before := movieRenderSnapshot{"deleted": {projection: movieRenderInputs{}, renderGeneration: 2}}
		require.NoError(t, invalidateChangedMovieRenderInputsTx(db.DB, before, []string{"deleted"}))
	})
	t.Run("snapshot movie read", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Migrator().DropTable(&models.Movie{}))
		_, err := captureMovieRenderSnapshotsTx(db.DB, []string{"broken"})
		require.Error(t, err)
	})
	t.Run("snapshot eligibility read", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Create(&models.Movie{ContentID: "snapshot", ID: "snapshot"}).Error)
		require.NoError(t, db.Migrator().DropTable(&models.CreditCollision{}))
		_, err := captureMovieRenderSnapshotsTx(db.DB, []string{"snapshot"})
		require.Error(t, err)
	})
	t.Run("reload movie read", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Create(&models.Movie{ContentID: "reload", ID: "reload"}).Error)
		before, err := captureMovieRenderSnapshotsTx(db.DB, []string{"reload"})
		require.NoError(t, err)
		require.NoError(t, db.Migrator().DropTable(&models.Movie{}))
		require.Error(t, invalidateChangedMovieRenderInputsTx(db.DB, before, []string{"reload"}))
	})
	t.Run("reload eligibility read", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Create(&models.Movie{ContentID: "eligibility", ID: "eligibility"}).Error)
		before, err := captureMovieRenderSnapshotsTx(db.DB, []string{"eligibility"})
		require.NoError(t, err)
		require.NoError(t, db.Migrator().DropTable(&models.CreditCollision{}))
		require.Error(t, invalidateChangedMovieRenderInputsTx(db.DB, before, []string{"eligibility"}))
	})
	t.Run("mutation failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		sentinel := errors.New("mutation failed")
		err := mutateMovieRenderInputsTx(db.DB, nil, func() error { return sentinel })
		require.ErrorIs(t, err, sentinel)
	})
	t.Run("generation guard", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, invalidateMovieRenderGenerationTx(db.DB, nil, &models.Movie{}))
		require.NoError(t, invalidateMovieRenderGenerationTx(db.DB, &models.Movie{}, nil))
		require.NoError(t, invalidateMovieRenderGenerationTx(db.DB, &models.Movie{RenderGeneration: 1}, &models.Movie{RenderGeneration: 2}))
	})
}

func TestStructuralMutationBoundaryFailures(t *testing.T) {
	type boundary struct {
		name string
		run  func(context.Context, *ActressRepository, models.Actress) error
	}
	boundaries := []boundary{
		{"update", func(ctx context.Context, r *ActressRepository, a models.Actress) error {
			a.Aliases = "changed"
			return r.Update(ctx, &a)
		}},
		{"rename", func(ctx context.Context, r *ActressRepository, a models.Actress) error {
			return r.RenameNameFields(ctx, a.ID, "changed", a.LastName, a.JapaneseName)
		}},
		{"delete", func(ctx context.Context, r *ActressRepository, a models.Actress) error { return r.Delete(ctx, a.ID) }},
		{"promote", func(ctx context.Context, r *ActressRepository, a models.Actress) error {
			return r.PromoteCandidate(ctx, a.ID, "changed", a.LastName, a.JapaneseName, a.ThumbURL)
		}},
		{"canonical", func(ctx context.Context, r *ActressRepository, a models.Actress) error {
			return r.UpdateCanonicalFields(ctx, a.ID, "changed", a.LastName, a.JapaneseName, a.ThumbURL)
		}},
		{"import", func(ctx context.Context, r *ActressRepository, a models.Actress) error {
			a.FirstName = "imported"
			a.Origin = ActressOriginScrape
			a.Verified = false
			return r.ImportUpsert(ctx, &a)
		}},
	}
	for _, tc := range boundaries {
		t.Run(tc.name+" affected-key read", func(t *testing.T) {
			db, _, credit, _ := collisionFixture(t)
			var actress models.Actress
			require.NoError(t, db.First(&actress, credit.ActressID).Error)
			injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
			require.Error(t, tc.run(t.Context(), NewActressRepository(db), actress))
		})
		t.Run(tc.name+" snapshot read", func(t *testing.T) {
			db, _, credit, _ := collisionFixture(t)
			var actress models.Actress
			require.NoError(t, db.First(&actress, credit.ActressID).Error)
			injectDatabaseCallbackError(t, db, "query", "movies", 1)
			require.Error(t, tc.run(t.Context(), NewActressRepository(db), actress))
		})
	}

	t.Run("canonical missing row", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.Error(t, NewActressRepository(db).UpdateCanonicalFields(t.Context(), 999, "x", "", "", ""))
	})
	for _, fault := range []struct{ operation, table string }{{"update", "actresses"}, {"create", "actress_aliases"}, {"query", "credit_collisions"}} {
		t.Run("canonical "+fault.operation+" "+fault.table, func(t *testing.T) {
			db, _, credit, _ := collisionFixture(t)
			injectDatabaseCallbackError(t, db, fault.operation, fault.table, 1)
			err := NewActressRepository(db).UpdateCanonicalFields(t.Context(), credit.ActressID, "Changed", "Name", "", "thumb")
			require.Error(t, err)
		})
	}
}

func TestUpdateCanonicalFieldsProjectionFailureRollsBack(t *testing.T) {
	db, _, credit, _ := collisionFixture(t)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_projection BEFORE INSERT ON movie_actresses BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
	err := NewActressRepository(db).UpdateCanonicalFields(t.Context(), credit.ActressID, "Changed", "Name", "", "thumb")
	require.Error(t, err)
}

func TestStructuralCollisionAndWrapperFailures(t *testing.T) {
	t.Run("resolve collision reload", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		_, err := service.resolveTx(db.DB, collision.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
	})
	t.Run("resolve credit reload", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		_, err := service.resolveTx(db.DB, collision.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
	})
	t.Run("resolve remaining count", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 2)
		_, err := service.resolveTx(db.DB, collision.ID, models.CollisionResolutionKeepIdentity, 0)
		require.Error(t, err)
	})
	t.Run("resolve canonical projection", func(t *testing.T) {
		db, service, _, collision := collisionFixture(t)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_resolve_projection BEFORE INSERT ON movie_actresses BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
		_, err := service.resolveTx(db.DB, collision.ID, models.CollisionResolutionAdoptCanonical, 0)
		require.Error(t, err)
	})
	t.Run("suppression missing and read failure", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.ErrorIs(t, setCreditSuppressedDeferredTx(db.DB, 999, true), ErrNotFound)
		db, service, credit, _ := collisionFixture(t)
		require.NoError(t, service.SetCreditSuppressed(t.Context(), credit.ID, true))
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		require.Error(t, service.SetCreditSuppressed(t.Context(), credit.ID, false))
	})
	t.Run("direct wrapper missing credit", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.ErrorIs(t, NewMovieCreditRepository(db).UpdateOverride(t.Context(), 999, "x", true), ErrNotFound)
	})
	t.Run("reassign empty content id", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		copy := credit
		copy.MovieContentID = ""
		require.NoError(t, NewMovieCreditRepository(db).ReassignCredit(t.Context(), &copy, target.ID))
		copy.ID = 999
		require.Error(t, NewMovieCreditRepository(db).ReassignCredit(t.Context(), &copy, target.ID))
	})
	t.Run("reassign target-credit query", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 3)
		require.Error(t, NewMovieCreditRepository(db).ReassignCredit(t.Context(), &credit, target.ID))
	})
	t.Run("generic movie update rollback", func(t *testing.T) {
		db := newCreditTestDB(t)
		movie := models.Movie{ContentID: "generic-update", ID: "generic-update", Title: "before"}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_generic_update BEFORE UPDATE OF title ON movies BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
		movie.Title = "after"
		require.Error(t, NewMovieRepository(db).Update(t.Context(), &movie))
	})
	t.Run("merge credit failure after snapshot", func(t *testing.T) {
		db := newCreditTestDB(t)
		repo := NewActressRepository(db)
		target, source := models.Actress{FirstName: "Target", Verified: true}, models.Actress{FirstName: "Source", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		require.NoError(t, db.Create(&source).Error)
		movie := models.Movie{ContentID: "merge-credit-fault", ID: "merge-credit-fault"}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID}).Error)
		plan, err := repo.merger.PlanMerge(t.Context(), target.ID, source.ID, nil)
		require.NoError(t, err)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 3)
		_, err = repo.merger.ExecuteMerge(t.Context(), plan, db)
		require.Error(t, err)
	})
}

func TestStructuralResidualFaultBranches(t *testing.T) {
	t.Run("canonical collision reconcile", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 2)
		require.Error(t, NewActressRepository(db).UpdateCanonicalFields(t.Context(), credit.ActressID, "Changed", "Name", "", "thumb"))
	})
	t.Run("import projection restore", func(t *testing.T) {
		db := newCreditTestDB(t)
		candidate := models.Actress{FirstName: "Candidate", Verified: false, Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&candidate).Error)
		movie := models.Movie{ContentID: "import-projection", ID: "import-projection"}
		require.NoError(t, db.Create(&movie).Error)
		require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID}).Error)
		require.NoError(t, db.Exec("CREATE TRIGGER fail_import_projection BEFORE INSERT ON movie_actresses BEGIN SELECT RAISE(ABORT, 'injected'); END").Error)
		incoming := candidate
		incoming.FirstName = "Imported"
		require.Error(t, NewActressRepository(db).ImportUpsert(t.Context(), &incoming))
	})
	t.Run("suppression credit read", func(t *testing.T) {
		db := newCreditTestDB(t)
		require.NoError(t, db.Close())
		require.Error(t, setCreditSuppressedDeferredTx(db.DB, 1, true))
	})
	t.Run("suppression collision restore read", func(t *testing.T) {
		db, service, credit, _ := collisionFixture(t)
		require.NoError(t, service.SetCreditSuppressed(t.Context(), credit.ID, true))
		require.NoError(t, db.Preload("Actress").First(&credit, credit.ID).Error)
		injectDatabaseCallbackError(t, db, "query", "credit_collisions", 1)
		require.Error(t, restoreSuppressedCreditCollisionsTx(db.DB, &credit))
	})
	t.Run("reassign target credit read", func(t *testing.T) {
		db, _, credit, _ := collisionFixture(t)
		target := models.Actress{FirstName: "Target", Verified: true}
		require.NoError(t, db.Create(&target).Error)
		injectDatabaseCallbackError(t, db, "query", "movie_credits", 1)
		require.Error(t, reassignCreditTx(db.DB, &credit, target.ID))
	})
	t.Run("override success block", func(t *testing.T) {
		_, service, credit, _ := collisionFixture(t)
		require.NoError(t, service.UpdateCreditOverride(t.Context(), credit.ID, "covered", true))
	})
}

// The restore helper also rejects incomplete identities when called independently
// of SetCreditSuppressed's preloaded-credit path.
func TestPR260RestoreHelperRejectsMissingIdentityWithoutWrites(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	require.NoError(t, service.SetCreditSuppressed(context.Background(), credit.ID, true))
	before := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	for _, tc := range []struct {
		name   string
		credit *models.MovieCredit
	}{
		{"nil credit", nil},
		{"nil actress", &models.MovieCredit{ID: credit.ID, MovieContentID: credit.MovieContentID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := db.Transaction(func(tx *gorm.DB) error {
				return restoreSuppressedCreditCollisionsTx(tx, tc.credit)
			})
			require.ErrorContains(t, err, "credit identity is missing")
			var saved models.MovieCredit
			require.NoError(t, db.First(&saved, credit.ID).Error)
			require.True(t, saved.Suppressed)
			require.Equal(t, credit.ActressID, saved.ActressID)
			var stored models.CreditCollision
			require.NoError(t, db.First(&stored, collision.ID).Error)
			require.Equal(t, models.CollisionStatusResolved, stored.Status)
			require.Equal(t, models.CollisionResolutionBySuppression, stored.Resolution)
			after := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
			require.Equal(t, before.RenderGeneration, after.RenderGeneration)
			require.Equal(t, before.RenderDirty, after.RenderDirty)
			var ids []uint
			require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ?", credit.MovieContentID).Pluck("actress_id", &ids).Error)
			require.NotContains(t, ids, credit.ActressID)
		})
	}
}

// SQLite RAISE(IGNORE) silently skips an UPDATE without a driver error; the
// repository must treat that real RowsAffected=0 as non-publication, not success.
func TestPR260SQLiteIgnoredUpdatesRemainFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name, trigger              string
		artifact, dirty, published bool
		want                       error
	}{
		{"apply lock", "BEFORE UPDATE OF render_generation ON movies", false, true, false, ErrNotFound},
		{"artifact lock", "BEFORE UPDATE OF render_generation ON movies", true, true, false, ErrNotFound},
		{"admission", "BEFORE UPDATE OF render_dirty ON movies", true, false, false, ErrApplyPublicationStale},
		{"clean", "BEFORE UPDATE OF render_dirty ON movies", true, true, true, ErrApplyPublicationStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupBaseRepoTestDB(t)
			seedArtifactPublicationMovie(t, db, "ignored-movie", 4, tc.dirty)
			before := loadArtifactPublicationMovie(t, db, "ignored-movie")
			require.NoError(t, db.Exec("CREATE TRIGGER pr260_ignore "+tc.trigger+" BEGIN SELECT RAISE(IGNORE); END").Error)
			t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS pr260_ignore").Error) })
			called := false
			publish := func(*models.Movie) error { called = true; return nil }
			repo := NewMovieRepository(db)
			var err error
			if tc.artifact {
				err = repo.WithApplyArtifactPublicationFence(context.Background(), "ignored-movie", 4, publish)
			} else {
				err = repo.WithApplyPublicationFence(context.Background(), "ignored-movie", 4, publish)
			}
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.published, called)
			saved := loadArtifactPublicationMovie(t, db, "ignored-movie")
			require.Equal(t, before.RenderGeneration, saved.RenderGeneration)
			require.Equal(t, before.RenderDirty, saved.RenderDirty)
		})
	}
}

func TestPR260SQLiteIgnoredCreditSuppressionDoesNotMutateAuthority(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	before := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	require.NoError(t, db.Exec("CREATE TRIGGER pr260_ignore_credit BEFORE UPDATE OF suppressed ON movie_credits BEGIN SELECT RAISE(IGNORE); END").Error)
	t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS pr260_ignore_credit").Error) })
	err := service.SetCreditSuppressed(context.Background(), credit.ID, true)
	require.ErrorIs(t, err, ErrNotFound)
	var saved models.MovieCredit
	require.NoError(t, db.First(&saved, credit.ID).Error)
	require.False(t, saved.Suppressed)
	require.Equal(t, credit.ActressID, saved.ActressID)
	var stored models.CreditCollision
	require.NoError(t, db.First(&stored, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, stored.Status)
	after := loadArtifactPublicationMovie(t, db, credit.MovieContentID)
	require.Equal(t, before.RenderGeneration, after.RenderGeneration)
	require.Equal(t, before.RenderDirty, after.RenderDirty)
}

func TestPR260MarkMovieRenderInputsChangedRejectsLostRow(t *testing.T) {
	db := newCreditTestDB(t)
	before := &models.Movie{ContentID: "lost-render-row", Title: "Before", RenderGeneration: 3}
	after := before.Clone()
	after.Title = "After"
	err := invalidateMovieRenderGenerationTx(db.DB, before, after)
	require.ErrorIs(t, err, ErrApplyPublicationStale)
	require.Equal(t, int64(3), after.RenderGeneration)
	require.False(t, after.RenderDirty)
}

func TestActressDeleteTranslationFailureRollsBackEntireIdentityGraph(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "delete-rollback.db") + "?_foreign_keys=0"
	db, err := New(&Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	actress := models.Actress{JapaneseName: "Rollback Graph", Verified: true, Origin: ActressOriginUser}
	target := models.Actress{JapaneseName: "Rollback Target", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&actress).Error)
	require.NoError(t, db.Create(&target).Error)
	require.NoError(t, db.Create(&models.ActressTranslation{ActressID: actress.ID, Language: "en", DisplayName: "Rollback"}).Error)
	movie := models.Movie{ContentID: "delete-rollback-translation", ID: "delete-rollback-translation", RenderGeneration: 9}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, Origin: string(models.CreditOriginUser)}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Create(&models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen}).Error)
	require.NoError(t, db.Create(&models.MovieCreditReassignment{MovieContentID: movie.ContentID, SourceActressID: actress.ID, TargetActressID: target.ID}).Error)
	require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, actress.ID).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_explicit_translation_delete BEFORE DELETE ON actress_translations BEGIN SELECT RAISE(ABORT, 'translation delete failure'); END").Error)

	require.Error(t, NewActressRepository(db).Delete(t.Context(), actress.ID))
	for table, predicate := range map[string]struct {
		where string
		value any
	}{
		"actresses": {"id = ?", actress.ID}, "actress_translations": {"actress_id = ?", actress.ID},
		"movie_credits": {"actress_id = ?", actress.ID}, "credit_collisions": {"credit_id = ?", credit.ID},
		"movie_credit_reassignments": {"source_actress_id = ?", actress.ID}, "movie_actresses": {"actress_id = ?", actress.ID},
	} {
		var count int64
		require.NoError(t, db.Table(table).Where(predicate.where, predicate.value).Count(&count).Error)
		require.EqualValues(t, 1, count, table)
	}
	var storedMovie models.Movie
	require.NoError(t, db.First(&storedMovie, "content_id = ?", movie.ContentID).Error)
	require.False(t, storedMovie.RenderDirty)
	require.Equal(t, int64(9), storedMovie.RenderGeneration)
}

// A nested Actress pointer without any data is not identity evidence.
func TestUpsertDropsCreditWithEmptyActressPointer(t *testing.T) {
	db := newCreditTestDB(t)
	repos := db.Repositories()

	movie := creditMovie("empty-actress-pointer", []models.MovieCredit{{Actress: &models.Actress{}}})
	saved, err := repos.MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, saved.Credits)

	var credits, actresses int64
	require.NoError(t, db.Model(&models.MovieCredit{}).Count(&credits).Error)
	require.NoError(t, db.Model(&models.Actress{}).Count(&actresses).Error)
	assert.Equal(t, int64(0), credits, "a bare actress pointer must not create a credit")
	assert.Equal(t, int64(0), actresses, "and must not create a nameless identity")
}

// An alias that agrees with one identity's exact field order must not also
// match a second identity whose parts are swapped.
func TestAliasMatchPrefersExactOrder(t *testing.T) {
	db := newCreditTestDB(t)

	exact := models.Actress{FirstName: "Li", LastName: "Na", Verified: true, Origin: ActressOriginUser}
	swapped := models.Actress{FirstName: "Na", LastName: "Li", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&exact).Error)
	require.NoError(t, db.Create(&swapped).Error)
	require.NoError(t, db.Create(&models.ActressAlias{AliasName: "Na Li", CanonicalName: "Na Li"}).Error)

	matches, err := findVerifiedByAliasTx(db.DB, "", "Li", "Na")
	require.NoError(t, err)
	require.Len(t, matches, 1, "only the exact-order identity may match")
	assert.Equal(t, exact.ID, matches[0].ID)
}

func TestCatalogSnapshotRefreshFailureRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name   string
		update func(context.Context, *ActressRepository, *models.Actress) error
	}{
		{
			name: "update",
			update: func(ctx context.Context, repo *ActressRepository, actress *models.Actress) error {
				actress.FirstName = "New"
				actress.LastName = "Identity"
				return repo.Update(ctx, actress)
			},
		},
		{
			name: "canonical fields",
			update: func(ctx context.Context, repo *ActressRepository, actress *models.Actress) error {
				return repo.UpdateCanonicalFields(ctx, actress.ID, "New", "Identity", "新名", actress.ThumbURL)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			identity := models.Actress{FirstName: "Old", LastName: "Name", JapaneseName: "旧名", Verified: true, Origin: ActressOriginUser}
			require.NoError(t, db.Create(&identity).Error)
			movie := models.Movie{ContentID: "refresh-failure-" + tc.name, ID: "refresh-failure-" + tc.name, Title: "Refresh Failure"}
			require.NoError(t, db.Create(&movie).Error)
			require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{identity}))
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: identity.ID, CreditedName: "Name Old", CreditedJapaneseName: "旧名", Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)

			err := tc.update(t.Context(), repo, &identity)
			require.Error(t, err)

			var storedActress models.Actress
			require.NoError(t, db.First(&storedActress, identity.ID).Error)
			assert.Equal(t, "Name Old", storedActress.FullName())
			var storedCredit models.MovieCredit
			require.NoError(t, db.First(&storedCredit, credit.ID).Error)
			assert.Equal(t, "Name Old", storedCredit.CreditedName)
			assert.Equal(t, "旧名", storedCredit.CreditedJapaneseName)
		})
	}
}

func TestCollisionAdoptionRefreshFailureRollsBack(t *testing.T) {
	db := newCreditTestDB(t)
	service := NewCollisionService(db)

	identity := models.Actress{FirstName: "Truth", LastName: "Original", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&identity).Error)
	for _, contentID := range []string{"collision-refresh-failure-movie", "collision-refresh-failure-snapshot"} {
		require.NoError(t, db.Create(&models.Movie{ContentID: contentID, ID: contentID, Title: contentID}).Error)
	}
	credit := models.MovieCredit{
		MovieContentID: "collision-refresh-failure-movie", ActressID: identity.ID,
		CreditedName: "Reported Person", Source: "dmm", Origin: string(models.CreditOriginScrape),
	}
	require.NoError(t, db.Create(&credit).Error)
	collision := models.CreditCollision{
		CreditID: credit.ID, MovieContentID: credit.MovieContentID,
		Field: models.CreditFieldCreditedName, ReportedValue: "Reported Person", CanonicalValue: "Original Truth",
		Status: models.CollisionStatusOpen, Occurrences: 1, SourcesSeen: "dmm",
	}
	require.NoError(t, db.Create(&collision).Error)
	snapshot := models.MovieCredit{MovieContentID: "collision-refresh-failure-snapshot", ActressID: identity.ID, CreditedName: "Original Truth", Origin: string(models.CreditOriginUser)}
	require.NoError(t, db.Create(&snapshot).Error)

	injectDatabaseCallbackError(t, db, "update", "movie_credits", 1)
	_, err := service.Resolve(context.Background(), collision.ID, models.CollisionResolutionAdoptCanonical, 0)
	require.Error(t, err)

	var storedIdentity models.Actress
	require.NoError(t, db.First(&storedIdentity, identity.ID).Error)
	assert.Equal(t, "Original Truth", storedIdentity.FullName(), "adoption rolls back when the snapshot refresh fails")
	var storedSnapshot models.MovieCredit
	require.NoError(t, db.First(&storedSnapshot, snapshot.ID).Error)
	assert.Equal(t, "Original Truth", storedSnapshot.CreditedName)
	var storedCollision models.CreditCollision
	require.NoError(t, db.First(&storedCollision, collision.ID).Error)
	assert.Equal(t, models.CollisionStatusOpen, storedCollision.Status)
}

func TestUpsertSparseCreditWithDanglingActressIDFails(t *testing.T) {
	db := newCreditTestDB(t)
	repos := db.Repositories()

	movie := creditMovie("dangling-actress-id", []models.MovieCredit{{ActressID: 424242}})
	_, err := repos.MovieRepo.UpsertWithTranslations(context.Background(), movie, nil, nil)
	require.Error(t, err, "a dangling explicit link fails the upsert loudly")

	var credits int64
	require.NoError(t, db.Model(&models.MovieCredit{}).Count(&credits).Error)
	assert.EqualValues(t, 0, credits, "the failed upsert leaves no credits behind")
}

func TestPR260DeferredDMMQueryError(t *testing.T) {
	db := newCreditTestDB(t)
	injectDatabaseCallbackError(t, db, "query", "actresses", 1)

	resolved, outcome, err := resolveActressIdentityDeferredTx(db.DB, &models.Actress{DMMID: 777000}, nil)
	require.Nil(t, resolved)
	require.Equal(t, ResolutionMatched, outcome)
	require.ErrorContains(t, err, "resolve dmm")
}
