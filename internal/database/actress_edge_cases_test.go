package database

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCanonicalIndexStageFailuresRollback(t *testing.T) {
	for _, stage := range []string{"queue read", "owner read", "key delete", "key insert", "queue delete", "lookup"} {
		t.Run(stage, func(t *testing.T) {
			db := newCreditTestDB(t)
			owner := models.Actress{JapaneseName: "Owner", Verified: true}
			require.NoError(t, db.Create(&owner).Error)
			require.NoError(t, db.Transaction(syncActressCanonicalKeysTx))
			require.NoError(t, db.Exec("INSERT INTO actress_canonical_keys_dirty(actress_id) VALUES (?)", owner.ID).Error)
			failure := errors.New("injected canonical stage")
			fired := false
			require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:index-stage", func(tx *gorm.DB) {
				hit := (stage == "queue read" && tx.Statement.Table == "actress_canonical_keys_dirty") || (stage == "owner read" && tx.Statement.Table == "actresses")
				if stage == "lookup" && tx.Statement.Table == "actresses" {
					hit = strings.Contains(tx.Statement.SQL.String(), "SELECT actress_id FROM actress_canonical_keys")
				}
				if hit {
					fired = true
					tx.AddError(failure)
				}
			}))
			var trigger string
			switch stage {
			case "key delete":
				trigger = "BEFORE DELETE ON actress_canonical_keys"
			case "key insert":
				trigger = "BEFORE INSERT ON actress_canonical_keys"
			case "queue delete":
				trigger = "BEFORE DELETE ON actress_canonical_keys_dirty"
			}
			if trigger != "" {
				require.NoError(t, db.Exec("CREATE TRIGGER test_index_stage "+trigger+" BEGIN SELECT RAISE(ABORT, 'injected canonical stage'); END").Error)
			}
			err := db.Transaction(func(tx *gorm.DB) error { _, err := canonicalActressesByKeysTx(tx, []string{"owner"}, ""); return err })
			require.ErrorContains(t, err, "injected canonical stage")
			if trigger == "" {
				require.True(t, fired)
			} else {
				require.NoError(t, db.Exec("DROP TRIGGER test_index_stage").Error)
			}
			require.NoError(t, db.Callback().Query().Remove("test:index-stage"))
			var dirty, keys int64
			require.NoError(t, db.Table("actress_canonical_keys_dirty").Count(&dirty).Error)
			require.EqualValues(t, 1, dirty)
			require.NoError(t, db.Table("actress_canonical_keys").Count(&keys).Error)
			require.EqualValues(t, 1, keys)
			require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
				matches, err := canonicalActressesByKeysTx(tx, []string{"owner"}, "")
				require.Len(t, matches, 1)
				return err
			}))
		})
	}
}

func TestCanonicalIndexPositiveEligibilityFailure(t *testing.T) {
	db := newCreditTestDB(t)
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:eligibility-failure", func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "SELECT EXISTS") {
			tx.AddError(errors.New("eligibility unavailable"))
		}
	}))
	incoming := models.Actress{DMMID: 12, JapaneseName: "New"}
	require.ErrorContains(t, NewActressRepository(db).ImportUpsert(t.Context(), &incoming), "eligibility unavailable")
	require.NoError(t, db.Callback().Row().Remove("test:eligibility-failure"))
	count := mustCount(t, db, &models.Actress{})
	require.Zero(t, count)
	require.NoError(t, NewActressRepository(db).ImportUpsert(t.Context(), &incoming))
}

type dmmIDRepoFunc func(ctx context.Context, dmmID int) (*models.Actress, error)

func (f dmmIDRepoFunc) FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	return f(ctx, dmmID)
}

func TestActressDMMIDLookup(t *testing.T) {
	stored := &models.Actress{DMMID: 7, ThumbURL: "https://example.invalid/7.jpg"}
	boom := errors.New("database is locked")
	tests := []struct {
		name    string
		repo    dmmIDRepoFunc
		want    *models.Actress
		wantErr error
	}{
		{name: "found", repo: func(context.Context, int) (*models.Actress, error) { return stored, nil }, want: stored},
		{name: "not found is not an error", repo: func(context.Context, int) (*models.Actress, error) {
			return nil, wrapDBErr("find", "actress", ErrNotFound)
		}},
		{name: "query failure is kept", repo: func(context.Context, int) (*models.Actress, error) { return nil, boom }, wantErr: boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewActressDMMIDLookup(tt.repo).FindByDMMID(context.Background(), 7)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewActressDMMIDLookupNilRepo(t *testing.T) {
	assert.Nil(t, NewActressDMMIDLookup(nil))
	var repo *ActressRepository
	assert.Nil(t, NewActressDMMIDLookup(repo))
}

func TestActressDeleteRollsBackDirtyAndDeleteFailures(t *testing.T) {
	for _, failure := range []string{"dirty", "projection", "delete"} {
		t.Run(failure, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			actress := models.Actress{FirstName: "Rollback", LastName: failure, Verified: true, Origin: ActressOriginUser}
			target := models.Actress{FirstName: "Target", LastName: failure, Verified: true, Origin: ActressOriginUser}
			mustCreate(t, db, &actress, &target)
			movie := models.Movie{ContentID: "delete-rollback-" + failure, ID: "delete-rollback-" + failure, RenderGeneration: 4}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actress.ID, Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, actress.ID).Error)
			reassignment := models.MovieCreditReassignment{SourceActressID: actress.ID, TargetActressID: target.ID}
			require.NoError(t, db.Create(&reassignment).Error)
			collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen}
			require.NoError(t, db.Create(&collision).Error)
			switch failure {
			case "dirty":
				failTrigger(t, db, "fail_delete_dirty", "BEFORE UPDATE OF render_dirty", "movies", "injected dirty failure")
			case "projection":
				failTrigger(t, db, "fail_delete_projection", "BEFORE DELETE", "movie_actresses", "injected projection failure")
			default:
				injectDatabaseCallbackError(t, db, "delete", "actresses", 1)
			}
			require.Error(t, repo.Delete(context.Background(), actress.ID))
			var stored models.Movie
			require.NoError(t, db.First(&stored, "content_id = ?", movie.ContentID).Error)
			require.False(t, stored.RenderDirty)
			require.Equal(t, int64(4), stored.RenderGeneration)
			for table, where := range map[string]string{
				"actresses": "id = ?", "movie_credits": "actress_id = ?", "movie_actresses": "actress_id = ?",
				"movie_credit_reassignments": "source_actress_id = ?", "credit_collisions": "credit_id = ?",
			} {
				value := any(actress.ID)
				if table == "credit_collisions" {
					value = credit.ID
				}
				var count int64
				require.NoError(t, db.Table(table).Where(where, value).Count(&count).Error)
				require.Equal(t, int64(1), count, table)
			}
		})
	}
}

func TestActressMergeFailuresRollBackIdentityGraph(t *testing.T) {
	for _, failure := range []string{"alias write", "source delete"} {
		t.Run(failure, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			target := models.Actress{FirstName: "Target", LastName: "Rollback", JapaneseName: "対象", Verified: true, Origin: ActressOriginUser}
			source := models.Actress{FirstName: "Source", LastName: "Rollback", JapaneseName: "移動元", Verified: true, Origin: ActressOriginUser}
			mustCreate(t, db, &target, &source)
			movie := models.Movie{ContentID: "merge-rollback-" + failure, ID: "merge-rollback-" + failure, RenderGeneration: 5}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, Origin: string(models.CreditOriginUser)}
			require.NoError(t, db.Create(&credit).Error)
			require.NoError(t, db.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", movie.ContentID, source.ID).Error)
			collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldIdentityLink, Status: models.CollisionStatusOpen}
			require.NoError(t, db.Create(&collision).Error)
			storedAlias := models.ActressAlias{AliasName: "Stored Rollback", CanonicalName: source.JapaneseName}
			require.NoError(t, db.Create(&storedAlias).Error)
			if failure == "alias write" {
				injectDatabaseCallbackError(t, db, "create", "actress_aliases", 1)
			} else {
				injectDatabaseCallbackError(t, db, "delete", "actresses", 1)
			}
			_, err := repo.Merge(context.Background(), target.ID, source.ID, map[string]string{"dmm_id": "target"})
			require.Error(t, err)
			for _, actress := range []models.Actress{target, source} {
				var stored models.Actress
				require.NoError(t, db.First(&stored, actress.ID).Error)
				require.Equal(t, actress.JapaneseName, stored.JapaneseName)
			}
			var storedCredit models.MovieCredit
			require.NoError(t, db.First(&storedCredit, credit.ID).Error)
			require.Equal(t, source.ID, storedCredit.ActressID)
			var storedCollision models.CreditCollision
			require.NoError(t, db.First(&storedCollision, collision.ID).Error)
			require.Equal(t, credit.ID, storedCollision.CreditID)
			require.NoError(t, db.First(&storedAlias, storedAlias.ID).Error)
			require.Equal(t, source.JapaneseName, storedAlias.CanonicalName)
			var sourceAssociations int64
			require.NoError(t, db.Table("movie_actresses").Where("movie_content_id = ? AND actress_id = ?", movie.ContentID, source.ID).Count(&sourceAssociations).Error)
			require.Equal(t, int64(1), sourceAssociations)
			var storedMovie models.Movie
			require.NoError(t, db.First(&storedMovie, "content_id = ?", movie.ContentID).Error)
			require.False(t, storedMovie.RenderDirty)
			require.Equal(t, int64(5), storedMovie.RenderGeneration)
		})
	}
}

func TestActressMutationsAbortWhenAffectedMovieUnionCannotBeRead(t *testing.T) {
	operations := []struct {
		name string
		run  func(*ActressRepository, models.Actress) error
	}{
		{
			name: "update",
			run: func(repo *ActressRepository, actress models.Actress) error {
				actress.FirstName = "Changed"
				return repo.Update(t.Context(), &actress)
			},
		},
		{
			name: "rename",
			run: func(repo *ActressRepository, actress models.Actress) error {
				return repo.RenameNameFields(t.Context(), actress.ID, "Changed", actress.LastName, actress.JapaneseName)
			},
		},
		{
			name: "delete",
			run: func(repo *ActressRepository, actress models.Actress) error {
				return repo.Delete(t.Context(), actress.ID)
			},
		},
		{
			name: "canonical update",
			run: func(repo *ActressRepository, actress models.Actress) error {
				return repo.UpdateCanonicalFields(t.Context(), actress.ID, "Changed", actress.LastName, actress.JapaneseName, "changed-thumb")
			},
		},
		{
			name: "import update",
			run: func(repo *ActressRepository, actress models.Actress) error {
				incoming := actress
				incoming.FirstName = "Imported"
				return repo.ImportUpsert(t.Context(), &incoming)
			},
		},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			original := models.Actress{
				DMMID: 91001, FirstName: "Original", LastName: "Identity",
				JapaneseName: "元女優", ThumbURL: "original-thumb", Origin: ActressOriginScrape,
			}
			require.NoError(t, db.Create(&original).Error)
			require.NoError(t, db.Migrator().DropTable("movie_actresses"))
			err := operation.run(NewActressRepository(db), original)
			require.ErrorContains(t, err, "movie_actresses")
			var stored models.Actress
			require.NoError(t, db.First(&stored, original.ID).Error)
			require.Equal(t, original, stored, "failed mutation must preserve the complete persisted identity")
		})
	}
}

func TestCollisionResolutionAbortsWhenAffectedMovieUnionCannotBeRead(t *testing.T) {
	db, service, credit, collision := collisionFixture(t)
	require.NoError(t, db.Migrator().DropTable("movie_actresses"))
	remaining, err := service.Resolve(t.Context(), collision.ID, models.CollisionResolutionKeepIdentity, 0)
	require.ErrorContains(t, err, "movie_actresses")
	require.Zero(t, remaining)
	var storedCollision models.CreditCollision
	require.NoError(t, db.First(&storedCollision, collision.ID).Error)
	require.Equal(t, models.CollisionStatusOpen, storedCollision.Status)
	require.Empty(t, storedCollision.Resolution)
	var storedCredit models.MovieCredit
	require.NoError(t, db.First(&storedCredit, credit.ID).Error)
	require.Equal(t, credit.ActressID, storedCredit.ActressID)
	var movie models.Movie
	require.NoError(t, db.First(&movie, "content_id = ?", credit.MovieContentID).Error)
	require.False(t, movie.RenderDirty)
	require.Zero(t, movie.RenderGeneration)
}

func TestMiss2_FindByJapaneseNameAndDMMID_BothSpecified(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	actress := &models.Actress{DMMID: 76001, JapaneseName: "両方指定2"}
	require.NoError(t, repo.Create(context.TODO(), actress))
	found, err := repo.FindByJapaneseNameAndDMMID(context.TODO(), "両方指定2", 76001)
	require.NoError(t, err)
	assert.Equal(t, 76001, found.DMMID)
}

func TestActressRepository_FindByJapaneseNameAndDMMID_BothEmpty(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	_, err := repo.FindByJapaneseNameAndDMMID(context.TODO(), "", 0)
	assert.Error(t, err)
}

func TestActressRepository_PreviewMerge_NoConflicts(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	target := &models.Actress{DMMID: 0, JapaneseName: "", FirstName: "Target"}
	require.NoError(t, repo.Create(context.TODO(), target))
	source := &models.Actress{DMMID: 60001, JapaneseName: "ソースのみ", LastName: "Source"}
	require.NoError(t, repo.Create(context.TODO(), source))
	preview, err := repo.PreviewMerge(context.TODO(), target.ID, source.ID)
	require.NoError(t, err)
	assert.Empty(t, preview.Conflicts)
	assert.Equal(t, 60001, preview.ProposedMerged.DMMID)
	assert.Equal(t, "ソースのみ", preview.ProposedMerged.JapaneseName)
}

func TestActressRepository_FindByJapaneseNameAndDMMID_NameOnlyNotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	_, err := repo.FindByJapaneseNameAndDMMID(context.TODO(), "存在しない名前2", 0)
	assert.Error(t, err)
}

func TestActressRepository_FindByJapaneseNameAndDMMID_DMMIDOnlyNotFound(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	_, err := repo.FindByJapaneseNameAndDMMID(context.TODO(), "", 999999)
	assert.Error(t, err)
}

func TestActressRepository_Update_Error_Partial(t *testing.T) {
	db := newDatabaseTestDB(t)
	repo := NewActressRepository(db)
	actress := &models.Actress{JapaneseName: "更新テスト", FirstName: "Update"}
	err := repo.Update(context.TODO(), actress)
	require.NoError(t, err)
}

func TestForcedRefreshIdentityConstraintIsOperationOnly(t *testing.T) {
	ctx := context.Background()
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	stored, err := repo.Upsert(ctx, &models.Movie{ContentID: "original001", ID: "ORIGINAL-001", Title: "Original"})
	require.NoError(t, err)
	pending := stored.Clone()
	pending.RequireExactContentID = true
	pending.RefreshMovieID = stored.ID
	pending.RefreshExpectedContentID = stored.ContentID
	assert.Equal(t, stored.ContentID, pending.Clone().RefreshExpectedContentID)
	assert.Equal(t, stored.ID, pending.Clone().RefreshMovieID)
	assert.True(t, pending.Clone().RequireExactContentID, "deferred persistence retains the constraint")
	originalWire, err := json.Marshal(stored)
	require.NoError(t, err)
	pendingWire, err := json.Marshal(pending)
	require.NoError(t, err)
	assert.JSONEq(t, string(originalWire), string(pendingWire), "the constraint must not cross the wire")
	var roundTrip models.Movie
	require.NoError(t, json.Unmarshal([]byte(`{"id":"ORIGINAL-001","content_id":"original001","RequireExactContentID":true,"require_exact_content_id":true,"RefreshMovieID":"OTHER-001","refresh_movie_id":"OTHER-001","RefreshExpectedContentID":"other001","refresh_expected_content_id":"other001"}`), &roundTrip))
	assert.Empty(t, roundTrip.RefreshMovieID)
	assert.Empty(t, roundTrip.RefreshExpectedContentID)
	assert.False(t, db.Migrator().HasColumn(&models.Movie{}, "RefreshExpectedContentID"))
	assert.False(t, db.Migrator().HasColumn(&models.Movie{}, "RefreshMovieID"))
	assert.False(t, roundTrip.RequireExactContentID, "client JSON cannot set the internal operation flag")
	assert.False(t, db.Migrator().HasColumn(&models.Movie{}, "RequireExactContentID"))
	saved, err := repo.Upsert(ctx, pending)
	require.NoError(t, err)
	assert.False(t, pending.RequireExactContentID, "input constraint is consumed")
	assert.Empty(t, pending.RefreshMovieID)
	assert.Empty(t, saved.RefreshMovieID)
	assert.Empty(t, pending.RefreshExpectedContentID)
	assert.Empty(t, saved.RefreshExpectedContentID)
	assert.False(t, saved.RequireExactContentID, "persisted result is ordinary metadata")
	assert.Equal(t, stored.RenderGeneration, saved.RenderGeneration, "the flag is not a render input")
	assert.Equal(t, stored.RenderDirty, saved.RenderDirty)
	pending = stored.Clone()
	pending.ContentID = "legacy-alias"
	pending.Title = "Ordinary fallback"
	saved, err = repo.Upsert(ctx, pending)
	require.NoError(t, err)
	assert.Equal(t, "original001", saved.ContentID)
	assert.Equal(t, "Ordinary fallback", saved.Title)
}

func TestForcedRefreshIdentityCheckErrorRollsBack(t *testing.T) {
	ctx := context.Background()
	db := newDatabaseTestDB(t)
	repo := NewMovieRepository(db)
	stored, err := repo.Upsert(ctx, &models.Movie{ContentID: "original001", ID: "ORIGINAL-001", Title: "Original"})
	require.NoError(t, err)
	const callback = "force-refresh-identity-query-error"
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "content_id <> ") {
			tx.AddError(assert.AnError)
		}
	}))
	pending := stored.Clone()
	pending.Title = "Rejected"
	pending.RequireExactContentID = true
	_, err = repo.Upsert(ctx, pending)
	require.ErrorIs(t, err, assert.AnError)
	assert.ErrorContains(t, err, "check refresh identity")
	assert.False(t, pending.RequireExactContentID)
	require.NoError(t, db.Callback().Query().Remove(callback))
	saved, err := repo.FindByContentID(ctx, stored.ContentID)
	require.NoError(t, err)
	assert.Equal(t, stored, saved)
}

func TestSameDMMContentIDIgnoringPadding(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"1fsdss781", "1fsdss00781", true},
		{"1fsdss926", "1fsdss00926", true},
		{"1FSDSS00781", "1fsdss781", true},
		{"ipx535", "ipx00535", true},
		{"118abf030", "118abf00030", true},
		{"h_452tmvi040", "h_452tmvi00040", true},
		{"n_600abc123", "n_600abc00123", true},
		{"55t28623", "55t2800623", true},
		{"1start276v", "1start00276v", true},
		{"1fsdss781hd", "1fsdss00781hd", true},
		{"436abf00030", "118abf030", false},
		{"h_452tmvi00040", "h_068tmvi040", false},
		{"abf030", "436abf00030", false},
		{"fsdss781", "1fsdss00781", false},
		{"1fsdss782", "1fsdss00781", false},
		{"1ssis781", "1fsdss00781", false},
		{"1start276", "1start00276v", false},
		{"1fsdss781", "1fsdss00781hd", false},
		{"FSDSS-781", "1fsdss781", false},
		{"010126_001", "010126-001", false},
		{"", "1fsdss781", false},
		{"1fsdss781", "", false},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, sameDMMContentIDIgnoringPadding(tc.a, tc.b), "%s vs %s", tc.a, tc.b)
	}
}

func TestForcedRefreshLegacyDMMKey(t *testing.T) {
	const source = "https://video.dmm.co.jp/av/content/?id=1fsvss00004"
	const legacy = "fsvss00004"
	const full = "1fsvss00004"
	for _, tc := range []struct {
		name, expected, savedURL, incomingURL string
		competing, allow                      bool
	}{
		{"known display ID", legacy, source, source + "&ref=search", false, true},
		{"direct URL", "", source + "&ref=search", source, false, true},
		{"different channel", legacy, source, source + "0", false, false},
		{"missing proof", "", "", source, false, false},
		{"wrong host", legacy, strings.Replace(source, "video.dmm.co.jp", "example.org", 1), source, false, false},
		{"ambiguous saved url", legacy, source + "&id=11fsvss00004", source, false, false},
		{"different saved channel", "", strings.Replace(source, "id=1", "id=11", 1), source, false, false},
		{"full key already owned", legacy, source, source, true, false},
		{"direct URL already owned", "", source, source, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			repo := NewMovieRepository(newDatabaseTestDB(t))
			stored, err := repo.Upsert(ctx, &models.Movie{ID: "FSVSS-004", ContentID: legacy, Title: "Original", SourceName: "dmm", SourceURL: tc.savedURL})
			require.NoError(t, err)
			if tc.competing {
				_, err = repo.Upsert(ctx, &models.Movie{ID: "OTHER-001", ContentID: full, Title: "Other"})
				require.NoError(t, err)
			}
			saved, err := repo.Upsert(ctx, &models.Movie{ID: stored.ID, ContentID: full, Title: "Updated", SourceName: "dmm", SourceURL: tc.incomingURL, RequireExactContentID: true, RefreshMovieID: stored.ID, RefreshExpectedContentID: tc.expected})
			if !tc.allow {
				require.ErrorIs(t, err, ErrMovieContentIDConflict)
				unchanged, err := repo.FindByContentID(ctx, legacy)
				require.NoError(t, err)
				require.Equal(t, "Original", unchanged.Title)
				return
			}
			require.NoError(t, err)
			require.Equal(t, legacy, saved.ContentID)
			require.Equal(t, "Updated", saved.Title)
			_, err = repo.FindByContentID(ctx, full)
			require.True(t, IsNotFound(err))
		})
	}
}

func lateAliasMovieFixture(t *testing.T, db *DB, contentID string, candidateNames ...string) (*models.Movie, []models.Actress, models.Actress) {
	t.Helper()
	verified := models.Actress{JapaneseName: "Trusted Canonical", Verified: true, Origin: ActressOriginUser}
	require.NoError(t, db.Create(&verified).Error)
	candidates := make([]models.Actress, len(candidateNames))
	credits := make([]models.MovieCredit, 0, len(candidateNames)+1)
	for i, name := range candidateNames {
		candidates[i] = models.Actress{DMMID: 95000 + i, JapaneseName: name, Origin: ActressOriginScrape}
		require.NoError(t, db.Create(&candidates[i]).Error)
		credits = append(credits, models.MovieCredit{
			CreditedName: name,
			Source:       "dmm",
			Scraped:      models.Actress{DMMID: candidates[i].DMMID, JapaneseName: name},
		})
	}
	credits = append(credits, models.MovieCredit{
		CreditedName: candidateNames[0],
		Source:       "trusted",
		Scraped:      models.Actress{JapaneseName: verified.JapaneseName},
	})
	movie := &models.Movie{
		ContentID:               contentID,
		ID:                      contentID,
		Credits:                 credits,
		CreditPolicy:            string(CollisionPolicyAutoAlias),
		TrustedCollisionSources: []string{"trusted"},
	}
	return movie, candidates, verified
}

func TestArtifactPublicationFenceRejectsQuarantinedCreditedCandidateWithoutCollision(t *testing.T) {
	for _, suppressed := range []bool{false, true} {
		t.Run(map[bool]string{false: "active", true: "suppressed"}[suppressed], func(t *testing.T) {
			db := newCreditTestDB(t)
			movie := models.Movie{ContentID: "legacy-quarantine", ID: "legacy-quarantine", RenderGeneration: 4}
			candidate := models.Actress{DMMID: 96001, JapaneseName: "Legacy Candidate", Origin: ActressOriginScrape, AmbiguityQuarantined: true}
			mustCreate(t, db, &movie, &candidate)
			mustCreate(t, db, &models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, Suppressed: suppressed})
			called := false
			err := NewMovieRepository(db).WithApplyArtifactPublicationFence(context.Background(), movie.ContentID, movie.RenderGeneration, func(*models.Movie) error { called = true; return nil })
			if suppressed {
				require.NoError(t, err)
				require.True(t, called)
			} else {
				require.ErrorIs(t, err, ErrApplyArtifactPublicationBlocked)
				require.ErrorContains(t, err, "quarantined candidate credit")
				require.False(t, called)
			}
		})
	}
}

func TestFinalCandidateCollisionReconcileEvidenceFallbacksAndReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, credited, japanese, want string
	}{
		{name: "credited name", credited: "Credited Fallback", want: "Credited Fallback"},
		{name: "credited Japanese name", japanese: "表示名", want: "表示名"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			movie := models.Movie{ContentID: "fallback-" + tc.name, ID: "fallback-" + tc.name}
			candidate := models.Actress{DMMID: 98001, Origin: ActressOriginScrape, AmbiguityQuarantined: true}
			mustCreate(t, db, &movie, &candidate)
			mustCreate(t, db, &models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: tc.credited, CreditedJapaneseName: tc.japanese})
			require.NoError(t, NewMovieRepository(db).upserter.reconcileFinalCandidateCollisionsTx(db.DB, movie.ContentID))
			open, err := NewCreditCollisionRepository(db).ListOpenByMovie(context.Background(), movie.ContentID)
			require.NoError(t, err)
			require.Len(t, open, 1)
			require.Equal(t, tc.want, open[0].ReportedValue)
		})
	}
	for _, table := range []string{"movie_credits", "actresses"} {
		t.Run(table+" read failure", func(t *testing.T) {
			db := newCreditTestDB(t)
			movie := models.Movie{ContentID: "read-failure-" + table, ID: "read-failure-" + table}
			candidate := models.Actress{DMMID: 98002, JapaneseName: "Read Failure", Origin: ActressOriginScrape, AmbiguityQuarantined: true}
			mustCreate(t, db, &movie, &candidate)
			mustCreate(t, db, &models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID})
			injectDatabaseCallbackError(t, db, "query", table, 1)
			require.Error(t, NewMovieRepository(db).upserter.reconcileFinalCandidateCollisionsTx(db.DB, movie.ContentID))
		})
	}
}

func TestArtifactPublicationQuarantinedCreditProbeFailureIsClosed(t *testing.T) {
	db := newCreditTestDB(t)
	require.NoError(t, db.Migrator().DropTable(&models.Actress{}))
	err := rejectBlockedArtifactPublicationTx(context.Background(), db.DB, "missing-actress-table")
	require.ErrorContains(t, err, "quarantined candidate credits")
}

func TestArtifactPublicationQuarantinedCreditProbeHonorsCancellation(t *testing.T) {
	db := newCreditTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const hook = "cancel_after_quarantined_credit_probe"
	require.NoError(t, db.Callback().Row().After("gorm:row").Register(hook, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "movie_credits") && tx.Error == nil {
			cancel()
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Row().Remove(hook) })
	require.ErrorIs(t, rejectBlockedArtifactPublicationTx(ctx, db.DB, "cancel-probe"), context.Canceled)
}

func TestMovieUpsertLateAliasCollisionFailureRollsBackMovieAliasAndCredits(t *testing.T) {
	db := newCreditTestDB(t)
	movie, candidates, _ := lateAliasMovieFixture(t, db, "late-alias-rollback", "Rollback Stage Name")
	require.NoError(t, db.Exec(`CREATE TRIGGER fail_late_identity_collision BEFORE INSERT ON credit_collisions WHEN NEW.field = 'identity_link' BEGIN SELECT RAISE(ABORT, 'injected identity collision failure'); END`).Error)
	_, err := NewMovieRepository(db).Upsert(context.Background(), movie)
	require.Error(t, err)
	for model, where := range map[any]string{
		&models.Movie{}:           "content_id = 'late-alias-rollback'",
		&models.MovieCredit{}:     "movie_content_id = 'late-alias-rollback'",
		&models.ActressAlias{}:    "alias_name = 'Rollback Stage Name'",
		&models.CreditCollision{}: "movie_content_id = 'late-alias-rollback'",
	} {
		count := mustCount(t, db, model, where)
		require.Zero(t, count)
	}
	var candidate models.Actress
	require.NoError(t, db.First(&candidate, candidates[0].ID).Error)
	require.False(t, candidate.AmbiguityQuarantined)
}
