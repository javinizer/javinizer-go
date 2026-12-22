package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func durableNameFixture(t *testing.T) (*DB, *ActressRepository, *actresscache.Snapshot, ActressSyncReview, time.Time, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "names.db")
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	repo := NewActressRepository(db)
	actor := models.Actress{DMMID: 7, FirstName: "Managed", LastName: "Actor", JapaneseName: "旧名", Aliases: "Keep metadata", ThumbURL: "https://example.invalid/keep.jpg"}
	require.NoError(t, repo.ImportUpsert(t.Context(), &actor))
	now := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	limits := actresscache.Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 100, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}
	dump := "COPY public.derived_actress (id, name_kanji, name_romaji) FROM stdin;\nr18-only-900\t新名\tNot a trusted alias\n\\.\n"
	snapshot, _, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/offline-dump", ParserRevision: "fixture-v1", ObservedAt: now}, r18dump.Limits{MaxInputBytes: 4096, MaxLineBytes: 1024, MaxRows: 10, Output: limits})
	require.NoError(t, err)
	artifactPath := filepath.Join(t.TempDir(), "evidence.ndjson")
	require.NoError(t, os.WriteFile(artifactPath, snapshot.Bytes(), 0600))
	data, err := os.ReadFile(artifactPath)
	require.NoError(t, err)
	snapshot, err = actresscache.Decode(t.Context(), bytes.NewReader(data), limits)
	require.NoError(t, err)
	key, err := actresscache.SourceKey("r18dev", "r18-only-900")
	require.NoError(t, err)
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{actor.ID, key}}, snapshot, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 10})
	require.NoError(t, err)
	return db, repo, snapshot, *review, now, path
}

func TestConfirmedOfflineNameSyncAdmissionAndStaleReview(t *testing.T) {
	_, repo, snapshot, review, now, _ := durableNameFixture(t)
	for _, key := range []string{"", strings.Repeat("x", 129), " bad"} {
		j, e := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), key, review, snapshot, now, ActressSyncQueueLimits{})
		require.Error(t, e)
		require.Nil(t, j)
	}
	for _, ttl := range []time.Duration{0, time.Nanosecond, 25 * time.Hour} {
		l, e := repo.ClaimOfflineNameSync(t.Context(), "none", "owner", now, ttl)
		require.ErrorIs(t, e, ErrActressSyncLease)
		require.Nil(t, l)
	}
	bad := review
	bad.Proposals = append([]ActressSyncProposal(nil), review.Proposals...)
	bad.Proposals[0].AfterName = "Not the reviewed evidence"
	_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "tampered", bad, snapshot, now, ActressSyncQueueLimits{})
	require.ErrorIs(t, err, ErrActressSyncStale)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(ctx, "cancel-before", review, snapshot, now, ActressSyncQueueLimits{})
	require.ErrorIs(t, err, context.Canceled)
	_, err = repo.ReviewOfflineNameSync(ctx, []ActressSyncChoice{{review.Proposals[0].ActressID, review.Proposals[0].SourceKey}}, snapshot, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 1})
	require.ErrorIs(t, err, context.Canceled)
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "old-evidence", review, snapshot, now.Add(2*time.Hour), ActressSyncQueueLimits{})
	require.ErrorIs(t, err, ErrActressSyncStale)
}

func TestConfirmedOfflineNameSyncNonAuthorityPreconditionChangeTerminates(t *testing.T) {
	db, repo, snapshot, review, now, _ := durableNameFixture(t)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "changed-creation", review, snapshot, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", review.Proposals[0].ActressID).Update("created_at", now.Add(-time.Hour)).Error)
	lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
	require.NoError(t, err)
	receipt, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snapshot, now)
	require.NoError(t, err)
	require.Equal(t, "invalidated", receipt.Status)
	require.Equal(t, "identity_changed", receipt.Reason)
	_, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now.Add(time.Hour), time.Minute)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	actor, err := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
	require.NoError(t, err)
	require.Equal(t, "旧名", actor.JapaneseName)
}

func lifecycleSyncEvidence(t *testing.T) (*actresscache.Snapshot, actresssync.Options, string) {
	t.Helper()
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	limits := actresscache.Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 10, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}
	dump := "COPY public.derived_actress (id, name_kanji) FROM stdin;\n7001\t新しい名前\n\\.\n"
	snapshot, _, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/fixture.sql", ParserRevision: "lifecycle-fixture-v1", ObservedAt: now}, r18dump.Limits{MaxInputBytes: 4096, MaxLineBytes: 1024, MaxRows: 10, Output: limits})
	require.NoError(t, err)
	records := snapshot.Records()
	require.Len(t, records, 1)
	key, err := actresscache.SourceKey(records[0].Source, records[0].SourceID)
	require.NoError(t, err)
	return snapshot, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 10}, key
}

func lifecycleSyncManaged(t *testing.T, db *DB, id int, japaneseName string) models.Actress {
	t.Helper()
	actor := models.Actress{DMMID: id, FirstName: fmt.Sprintf("Managed%d", id), JapaneseName: japaneseName}
	require.NoError(t, NewActressRepository(db).ImportUpsert(t.Context(), &actor))
	return actor
}

func lifecycleSyncConfirm(t *testing.T, repo *ActressRepository, id uint, key, request string, snapshot *actresscache.Snapshot, options actresssync.Options) (*ActressSyncReview, *ActressSyncJob, *ActressSyncLease) {
	t.Helper()
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: id, SourceKey: key}}, snapshot, options)
	require.NoError(t, err)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), request, *review, snapshot, options.Now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "lifecycle-worker", options.Now, time.Minute)
	require.NoError(t, err)
	return review, job, lease
}

func lifecycleSyncAssertRetired(t *testing.T, db *DB, jobID string, actorID uint) {
	t.Helper()
	job, err := NewActressRepository(db).OfflineNameSyncJob(t.Context(), jobID)
	require.NoError(t, err)
	require.Len(t, job.Tasks, 1)
	require.Equal(t, "invalidated", job.Tasks[0].Status)
	require.NotEmpty(t, job.Tasks[0].Reason)
	var binding actressSyncBinding
	require.NoError(t, db.First(&binding, job.Tasks[0].BindingID).Error)
	require.Equal(t, actorID, binding.ActressID, "historical binding must not transfer to another identity")
	require.Equal(t, "revoked", binding.Status)
	var protected bool
	require.NoError(t, db.Raw("SELECT protected FROM actress_sync_name_guards WHERE actress_id = ?", actorID).Scan(&protected).Error)
	require.True(t, protected, "manual intent/deletion must outlive import provenance and the actor row")
}

func lifecycleSyncOpen(t *testing.T, path string) *DB {
	t.Helper()
	db, err := New(&Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	return db
}

func TestOfflineNameSyncLifecycleManualIntentCannotBeRegrantedByImport(t *testing.T) {
	for _, method := range []string{"protect", "same-value update", "same-value rename names", "same-value rename identity", "same-value clear", "clear existing", "canonical same-value"} {
		t.Run(method, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			snapshot, options, key := lifecycleSyncEvidence(t)
			name := "旧名"
			if method == "same-value clear" {
				name = ""
			}
			actor := lifecycleSyncManaged(t, db, 802, name)
			review, job, lease := lifecycleSyncConfirm(t, repo, actor.ID, key, "manual-intent", snapshot, options)
			switch method {
			case "protect":
				require.NoError(t, repo.ProtectOfflineSyncName(t.Context(), actor.ID))
			case "same-value update":
				require.NoError(t, repo.Update(t.Context(), &actor))
			case "same-value rename names", "same-value clear":
				require.NoError(t, repo.RenameNameFields(t.Context(), actor.ID, actor.FirstName, actor.LastName, actor.JapaneseName))
			case "same-value rename identity":
				require.NoError(t, repo.RenameIdentityFields(t.Context(), actor.ID, actor.FirstName, actor.LastName, actor.JapaneseName, actor.ThumbURL))
			case "clear existing":
				name = ""
				require.NoError(t, repo.RenameNameFields(t.Context(), actor.ID, actor.FirstName, actor.LastName, ""))
			case "canonical same-value":
				require.NoError(t, repo.UpdateCanonicalFields(t.Context(), actor.ID, actor.FirstName, actor.LastName, actor.JapaneseName, actor.ThumbURL))
			}
			lifecycleSyncAssertRetired(t, db, job.ID, actor.ID)
			got, err := repo.FindByID(t.Context(), actor.ID)
			require.NoError(t, err)
			require.Equal(t, name, got.JapaneseName)
			incoming := models.Actress{ID: actor.ID, DMMID: actor.DMMID, FirstName: actor.FirstName, JapaneseName: "再輸入"}
			_, err = repo.ImportUpsertWithOptions(t.Context(), &incoming, ActressImportOptions{OverwriteNames: true, OverwriteLegacyNames: true})
			require.NoError(t, err)
			if method != "clear existing" && method != "canonical same-value" {
				require.Equal(t, importNamesManaged, lifecycleSyncProvenance(t, db, actor.ID))
			}
			lifecycleSyncAssertRetired(t, db, job.ID, actor.ID)
			_, err = repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}, snapshot, options)
			require.ErrorIs(t, err, ErrActressSyncProtected)
			_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "cannot-regrant", *review, snapshot, options.Now, ActressSyncQueueLimits{})
			require.ErrorIs(t, err, ErrActressSyncProtected)
			_, err = repo.ApplyOfflineNameSync(t.Context(), *lease, snapshot, options.Now)
			require.ErrorIs(t, err, ErrActressSyncLease)
		})
	}
}

func lifecycleSyncProvenance(t *testing.T, db *DB, actorID uint) int {
	t.Helper()
	state, err := importNameProvenanceTx(db.DB, actorID)
	require.NoError(t, err)
	return state
}

func TestOfflineNameSyncLifecycleMalformedConfirmationAdmissionIsReadOnly(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	snapshot, options, key := lifecycleSyncEvidence(t)
	actor := lifecycleSyncManaged(t, db, 814, "入場前")
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}, snapshot, options)
	require.NoError(t, err)
	before := previewDatabaseState(t, db)
	for _, tc := range []struct {
		name   string
		mutate func(*ActressSyncReview)
	}{
		{"non-hex snapshot digest", func(r *ActressSyncReview) { r.SnapshotDigest = strings.Repeat("g", 64) }},
		{"non-hex actor token", func(r *ActressSyncReview) { r.Proposals[0].ActorToken = strings.Repeat("z", 64) }},
		{"empty source key", func(r *ActressSyncReview) { r.Proposals[0].SourceKey = "" }},
		{"oversized source key", func(r *ActressSyncReview) { r.Proposals[0].SourceKey = strings.Repeat("x", 513) }},
		{"empty selection", func(r *ActressSyncReview) { r.Proposals = nil }},
		{"zero actor ID", func(r *ActressSyncReview) { r.Proposals[0].ActressID = 0 }},
		{"duplicate source", func(r *ActressSyncReview) { r.Proposals = append(r.Proposals, r.Proposals[0]) }},
		{"duplicate actor", func(r *ActressSyncReview) {
			p := r.Proposals[0]
			p.SourceKey += "x"
			r.Proposals = append(r.Proposals, p)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			malformed := *review
			malformed.Proposals = append([]ActressSyncProposal(nil), review.Proposals...)
			tc.mutate(&malformed)
			job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "malformed-review", malformed, snapshot, options.Now, ActressSyncQueueLimits{})
			require.Error(t, err)
			require.Nil(t, job)
			require.Equal(t, before, previewDatabaseState(t, db))
		})
	}
	for _, invalidKey := range []string{"", strings.Repeat("x", 513)} {
		_, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: invalidKey}}, snapshot, options)
		require.ErrorIs(t, err, ErrActressSyncConflict)
	}
	require.Equal(t, before, previewDatabaseState(t, db))
}

func TestConfirmedOfflineNameSyncCanonicalStorageFailureRollsBack(t *testing.T) {
	for _, stage := range []string{"movie membership", "render snapshot", "name update", "translation delete", "identity credits", "alias transition", "collision reconciliation", "quarantine", "render reload", "restore provenance", "restore protection"} {
		t.Run(stage, func(t *testing.T) {
			db, repo, snapshot, review, now, _ := durableNameFixture(t)
			actorID := review.Proposals[0].ActressID
			movie := models.Movie{ContentID: "sync-storage", ID: "sync-storage", RenderGeneration: 9}
			require.NoError(t, db.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: actorID, CreditedName: "Actor Managed", CreditedJapaneseName: "旧名", Origin: string(models.CreditOriginUser)}
			mustCreate(t, db, &credit, &models.ActressTranslation{ActressID: actorID, Language: "en", DisplayName: "Prior"})
			job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "storage-rollback", review, snapshot, now, ActressSyncQueueLimits{})
			require.NoError(t, err)
			lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "storage-worker", now, time.Minute)
			require.NoError(t, err)
			before := previewDatabaseState(t, db)
			fault := errors.New("fixture storage operation failed")
			reached, written := false, false
			observer := "test:sync_storage_observe"
			require.NoError(t, db.Callback().Update().After("gorm:update").Register(observer, func(tx *gorm.DB) {
				if tx.Statement.Table == "actresses" && tx.Error == nil && tx.RowsAffected == 1 {
					written = true
				}
			}))
			fail := func(op string, tx *gorm.DB) {
				table, sql := tx.Statement.Table, tx.Statement.SQL.String()
				match := false
				switch stage {
				case "movie membership":
					match = op == "row" && strings.Contains(sql, "FROM movie_credits") && strings.Contains(sql, "UNION")
				case "render snapshot":
					match = op == "query" && table == "movies" && !written
				case "name update":
					match = op == "update" && table == "actresses"
				case "translation delete":
					match = op == "delete" && table == "actress_translations"
				case "identity credits":
					match = op == "update" && table == "movie_credits"
				case "alias transition":
					match = op == "create" && table == "actress_aliases"
				case "collision reconciliation":
					match = op == "query" && table == "credit_collisions" && written
				case "quarantine":
					match = op == "query" && table == "actress_quarantine_state"
				case "render reload":
					match = op == "query" && table == "movies" && written
				case "restore provenance":
					match = op == "raw" && strings.HasPrefix(sql, "INSERT INTO actress_import_name_provenance")
				case "restore protection":
					match = op == "raw" && strings.HasPrefix(sql, "UPDATE actress_sync_name_guards SET protected = 0")
				}
				if match {
					reached = true
					_ = tx.AddError(fault)
				}
			}
			callback := "test:sync_canonical_storage_failure"
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) { fail("query", tx) }))
			require.NoError(t, db.Callback().Row().Before("gorm:row").Register(callback, func(tx *gorm.DB) { fail("row", tx) }))
			require.NoError(t, db.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) { fail("raw", tx) }))
			require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) { fail("update", tx) }))
			require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register(callback, func(tx *gorm.DB) { fail("delete", tx) }))
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) { fail("create", tx) }))
			receipt, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snapshot, now)
			require.NoError(t, db.Callback().Query().Remove(callback))
			require.NoError(t, db.Callback().Row().Remove(callback))
			require.NoError(t, db.Callback().Raw().Remove(callback))
			require.NoError(t, db.Callback().Update().Remove(callback))
			require.NoError(t, db.Callback().Delete().Remove(callback))
			require.NoError(t, db.Callback().Create().Remove(callback))
			require.NoError(t, db.Callback().Update().Remove(observer))
			require.True(t, reached, "failure must occur at the intended reachable storage operation")
			require.ErrorIs(t, err, fault)
			require.Nil(t, receipt)
			require.Equal(t, before, previewDatabaseState(t, db))
			recovered, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snapshot, now)
			require.NoError(t, err, "storage failure must not consume the lease or grant")
			require.Equal(t, "applied", recovered.Status)
		})
	}
}

func TestConfirmedOfflineNameSyncManualProtectionFailureRollsBack(t *testing.T) {
	for _, operation := range []string{"protect", "protect binding", "protect task", "update", "rename", "canonical", "user owned", "merge target", "merge source"} {
		t.Run(operation, func(t *testing.T) {
			db, repo, snapshot, review, now, _ := durableNameFixture(t)
			actor, err := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
			require.NoError(t, err)
			other := models.Actress{DMMID: 9, FirstName: "Other", JapaneseName: "別人"}
			require.NoError(t, repo.ImportUpsert(t.Context(), &other))
			_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "manual-storage", review, snapshot, now, ActressSyncQueueLimits{})
			require.NoError(t, err)
			before := previewDatabaseState(t, db)
			fault := errors.New("fixture protection storage failure")
			reached, inserts := false, 0
			callback := "test:sync_manual_storage_failure"
			require.NoError(t, db.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
				if !strings.HasPrefix(tx.Statement.SQL.String(), "INSERT INTO actress_sync_name_guards") {
					return
				}
				inserts++
				if operation == "protect binding" || operation == "protect task" || (operation == "merge source" && inserts != 2) {
					return
				}
				reached = true
				_ = tx.AddError(fault)
			}))
			require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
				if (operation == "protect binding" && tx.Statement.Table == "actress_sync_bindings") || (operation == "protect task" && tx.Statement.Table == "actress_sync_tasks") {
					reached = true
					_ = tx.AddError(fault)
				}
			}))
			switch operation {
			case "update":
				err = repo.Update(t.Context(), actor)
			case "rename":
				err = repo.RenameIdentityFields(t.Context(), actor.ID, actor.FirstName, actor.LastName, actor.JapaneseName, actor.ThumbURL)
			case "canonical":
				err = repo.UpdateCanonicalFields(t.Context(), actor.ID, actor.FirstName, actor.LastName, actor.JapaneseName, actor.ThumbURL)
			case "user owned":
				err = repo.SetUserOwned(t.Context(), actor.ID)
			case "merge target", "merge source":
				_, err = repo.Merge(t.Context(), actor.ID, other.ID, map[string]string{"dmm_id": "target"})
			default:
				err = repo.ProtectOfflineSyncName(t.Context(), actor.ID)
			}
			require.NoError(t, db.Callback().Raw().Remove(callback))
			require.NoError(t, db.Callback().Update().Remove(callback))
			require.True(t, reached)
			require.ErrorIs(t, err, fault)
			require.Equal(t, before, previewDatabaseState(t, db))
		})
	}
}

func previewFixture(t *testing.T) (*actresscache.Snapshot, actresssync.Options, actresscache.Limits) {
	t.Helper()
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	limits := actresscache.Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 100, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}
	s, err := actresscache.Build(t.Context(), []actresscache.Evidence{{Source: "fixture", SourceID: "independent-7", Provenance: actresscache.Provenance{SourceURL: "https://example.invalid/actors/7", DatasetSHA256: strings.Repeat("a", 64), ParserRevision: "fixture-v1", ObservedAt: now}, Metadata: actresscache.Metadata{JapaneseName: "Incoming", Aliases: []string{"Not trusted"}}, ExternalIDs: []actresscache.ExternalID{{Namespace: "dmm", Value: "7"}}}}, limits)
	require.NoError(t, err)
	return s, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 20}, limits
}

func previewDatabaseState(t *testing.T, db *DB) map[string][]map[string]interface{} {
	t.Helper()
	var names []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name").Scan(&names).Error)
	result := make(map[string][]map[string]interface{})
	for _, name := range names {
		var rows []map[string]interface{}
		require.NoError(t, db.Table(name).Order("rowid").Find(&rows).Error)
		result[name] = rows
	}
	return result
}

func TestOfflineNameSyncProblemLeaseReleaseFencesEveryOldWorker(t *testing.T) {
	db, repo, snapshot, review, now, _ := durableNameFixture(t)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "problem-lease", review, snapshot, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	first, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "first-worker", now, time.Minute)
	require.NoError(t, err)
	_, err = repo.ApplyOfflineNameSync(t.Context(), *first, nil, now)
	require.ErrorIs(t, err, ErrActressSyncStale)
	wrongOwner := *first
	wrongOwner.Owner = "not-the-owner"
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), wrongOwner, ActressSyncProblemApplyFailed, now), ErrActressSyncLease)
	require.NoError(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *first, ActressSyncProblemApplyFailed, now))
	stored, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", stored.Tasks[0].Status)
	require.Equal(t, first.Generation, stored.Tasks[0].LeaseGeneration)
	require.Empty(t, stored.Tasks[0].LeaseOwner)
	require.Zero(t, stored.Tasks[0].LeaseUntilMS)
	require.Equal(t, ActressSyncProblemApplyFailed, stored.Tasks[0].ProblemCode)
	require.Equal(t, 1, stored.Tasks[0].ProblemAttempts)
	require.Equal(t, now.Add(5*time.Second).UnixMilli(), stored.Tasks[0].RetryAfterMS)
	_, err = repo.ApplyOfflineNameSync(t.Context(), *first, snapshot, now)
	require.ErrorIs(t, err, ErrActressSyncLease, "released lease is invalid even before its former expiry")
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *first, ActressSyncProblemSnapshotMissing, now), ErrActressSyncLease)
	_, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "too-early", now.Add(5*time.Second-time.Millisecond), time.Minute)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	second, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "second-worker", now.Add(5*time.Second), time.Minute)
	require.NoError(t, err)
	require.Greater(t, second.Generation, first.Generation)
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *first, ActressSyncProblemSnapshotMissing, now.Add(5*time.Second)), ErrActressSyncLease)
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *second, ActressSyncProblemSnapshotMissing, now.Add(65*time.Second)), ErrActressSyncLease, "expiry is exclusive for error recording too")
	third, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "third-worker", now.Add(65*time.Second), time.Minute)
	require.NoError(t, err)
	require.Greater(t, third.Generation, second.Generation)
	require.NoError(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *third, ActressSyncProblemApplyFailed, now.Add(65*time.Second)))
	stored, err = repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, 2, stored.Tasks[0].ProblemAttempts)
	require.Equal(t, now.Add(75*time.Second).UnixMilli(), stored.Tasks[0].RetryAfterMS)
	fourth, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "fourth-worker", now.Add(75*time.Second), time.Minute)
	require.NoError(t, err)
	_, err = repo.ApplyOfflineNameSync(t.Context(), *fourth, snapshot, now.Add(75*time.Second))
	require.NoError(t, err)
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *fourth, ActressSyncProblemApplyFailed, now.Add(75*time.Second)), ErrActressSyncLease)
	stored, err = repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "applied", stored.Tasks[0].Status)
	require.Empty(t, stored.Tasks[0].ProblemCode)
	require.Zero(t, stored.Tasks[0].ProblemAttempts)
	require.Zero(t, stored.Tasks[0].RetryAfterMS)
	var history actressSyncTaskProblem
	require.NoError(t, db.Where("task_id = ?", first.TaskID).Take(&history).Error)
	require.Equal(t, 2, history.Attempts, "terminal receipts hide, but need not destroy, diagnostic history")
}

func TestOfflineNameSyncProblemBeforeClaimNeverOverwritesLiveLease(t *testing.T) {
	_, repo, snapshot, reviews, now, _ := queueSyncFixture(t, 3)
	batch := reviews[0]
	batch.Proposals = append(append([]ActressSyncProposal(nil), batch.Proposals...), reviews[1].Proposals...)
	batch.Proposals = append(batch.Proposals, reviews[2].Proposals...)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "mixed-lease-job", batch, snapshot, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	live, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "live-worker", now, time.Minute)
	require.NoError(t, err)
	require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now))
	stored, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, live.TaskID, stored.Tasks[0].ID)
	require.Equal(t, "leased", stored.Tasks[0].Status)
	require.Empty(t, stored.Tasks[0].ProblemCode)
	for _, task := range stored.Tasks[1:] {
		require.Equal(t, "pending", task.Status)
		require.Equal(t, ActressSyncProblemSnapshotMissing, task.ProblemCode)
		require.Equal(t, 1, task.ProblemAttempts)
	}
	require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotInvalid, now), ErrActressSyncLease, "a stale discovery result cannot extend an existing backoff")
	_, err = repo.ApplyOfflineNameSync(t.Context(), *live, snapshot, now)
	require.NoError(t, err, "preclaim failures cannot fence another worker's valid lease")
	require.NoError(t, repo.CancelOfflineNameSync(t.Context(), job.ID))
	stored, err = repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.True(t, stored.Cancelled)
	require.Equal(t, "applied", stored.Tasks[0].Status)
	for _, task := range stored.Tasks[1:] {
		require.Equal(t, "cancelled", task.Status)
		require.Empty(t, task.ProblemCode)
		require.Zero(t, task.RetryAfterMS)
		require.Zero(t, task.ProblemAttempts)
	}
	require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now.Add(time.Hour)), ErrActressSyncLease)
}

func TestOfflineNameSyncProblemBackoffIsPersistentlyBoundedAndReadOnlyForIdentity(t *testing.T) {
	_, repo, snapshot, review, now, _ := durableNameFixture(t)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "bounded-backoff", review, snapshot, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	actorBefore, err := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
	require.NoError(t, err)
	at := now
	for attempt := 1; attempt <= 20; attempt++ {
		require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, at))
		stored, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
		require.NoError(t, err)
		task := stored.Tasks[0]
		require.Equal(t, min(attempt, 16), task.ProblemAttempts)
		delay := time.Duration(task.RetryAfterMS-at.UnixMilli()) * time.Millisecond
		require.GreaterOrEqual(t, delay, 5*time.Second)
		require.LessOrEqual(t, delay, 5*time.Minute)
		if attempt >= 7 {
			require.Equal(t, 5*time.Minute, delay)
		}
		require.Equal(t, "pending", task.Status)
		require.Empty(t, task.Reason, "operational errors are not terminal receipt reasons")
		at = time.UnixMilli(task.RetryAfterMS).UTC()
	}
	actorAfter, err := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
	require.NoError(t, err)
	require.Equal(t, actorBefore, actorAfter)
	stored, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, snapshot.Digest(), stored.SnapshotDigest)
	require.Equal(t, snapshot.Digest(), stored.Tasks[0].SnapshotDigest, "blocked evidence is never substituted")
	require.NoError(t, repo.CancelOfflineNameSync(t.Context(), job.ID))
}

func TestOfflineNameSyncProblemRejectsUnsafeCodesAndInvalidInputs(t *testing.T) {
	db, repo, snapshot, review, now, _ := durableNameFixture(t)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "problem-inputs", review, snapshot, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
	require.NoError(t, err)
	before := previewDatabaseState(t, db)
	for _, code := range []string{"", "permission denied: /private/user/path", strings.Repeat("x", 4096)} {
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, code, now), ErrActressSyncConflict)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *lease, code, now), ErrActressSyncConflict)
	}
	require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), "", ActressSyncProblemSnapshotMissing, now), ErrActressSyncConflict)
	require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, time.Time{}), ErrActressSyncConflict)
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), ActressSyncLease{}, ActressSyncProblemApplyFailed, now), ErrActressSyncLease)
	require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *lease, ActressSyncProblemApplyFailed, time.Time{}), ErrActressSyncLease)
	require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), "name-"+strings.Repeat("0", 64), ActressSyncProblemSnapshotMissing, now), gorm.ErrRecordNotFound)
	require.Equal(t, before, previewDatabaseState(t, db))
}

func TestOfflineNameSyncQueueMigrationRollbackRetiresBlockedGrants(t *testing.T) {
	db, repo, snapshot, review, now, _ := durableNameFixture(t)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "problem-migration", review, snapshot, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotInvalid, now))
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	provider := newMigrationProvider(t, sqlDB)
	_, err = provider.DownTo(t.Context(), 26)
	require.NoError(t, err)
	stored, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "invalidated", stored.Tasks[0].Status)
	require.Equal(t, "migration_rollback", stored.Tasks[0].Reason)
	require.Empty(t, stored.Tasks[0].ProblemCode)
	var problem actressSyncTaskProblem
	require.NoError(t, db.Where("task_id = ?", stored.Tasks[0].ID).Take(&problem).Error)
	require.Equal(t, ActressSyncProblemSnapshotInvalid, problem.ProblemCode)
	_, err = provider.Up(t.Context())
	require.NoError(t, err)
	due, err := repo.DueOfflineNameSyncJobs(t.Context(), now.Add(time.Hour), "", 0)
	require.NoError(t, err)
	require.Empty(t, due)
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "rollback-no-regrant", review, snapshot, now, ActressSyncQueueLimits{})
	require.ErrorIs(t, err, ErrActressSyncProtected)
	duplicate, err := repo.OfflineNameSyncJobByRequestKey(t.Context(), "problem-migration")
	require.NoError(t, err)
	require.Equal(t, job.RequestHash, duplicate.RequestHash)
}

func TestOfflineNameSyncQueueStorageFailuresPropagateAndRollback(t *testing.T) {
	for _, fault := range []syncStorageFault{
		{name: "job admission count", operation: "submit", callback: "row", sql: "SELECT DISTINCT t.job_id"},
		{name: "task admission count", operation: "submit", callback: "row", sql: "SELECT t.id FROM actress_sync_tasks"},
		{name: "due job lookup", operation: "due", callback: "query", table: "actress_sync_jobs"},
		{name: "history cursor lookup", operation: "history", callback: "query", table: "actress_sync_jobs"},
		{name: "history page lookup", operation: "history", callback: "query", table: "actress_sync_jobs", nth: 2},
		{name: "request replay lookup", operation: "replay", callback: "query", table: "actress_sync_jobs"},
		{name: "request replay receipt lookup", operation: "replay", callback: "query", table: "actress_sync_tasks"},
		{name: "problem receipt lookup", operation: "read", callback: "query", table: "actress_sync_task_problems"},
		{name: "preclaim write admission", operation: "preclaim", callback: "raw", sql: "UPDATE actress_sync_jobs SET cancelled"},
		{name: "preclaim job read", operation: "preclaim", callback: "query", table: "actress_sync_jobs"},
		{name: "preclaim claimable task read", operation: "preclaim", callback: "query", table: "actress_sync_tasks"},
		{name: "expired preclaim lease release", operation: "preclaim-expired", callback: "update", table: "actress_sync_tasks", after: true},
		{name: "preclaim previous problem read", operation: "preclaim", callback: "query", table: "actress_sync_task_problems"},
		{name: "postclaim lease release", operation: "postclaim", callback: "update", table: "actress_sync_tasks", after: true},
		{name: "postclaim previous problem read", operation: "postclaim", callback: "query", table: "actress_sync_task_problems"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			db, repo, snapshot, review, now, _ := durableNameFixture(t)
			var job *ActressSyncJob
			var lease *ActressSyncLease
			var err error
			if fault.operation != "submit" {
				job, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-storage", review, snapshot, now, ActressSyncQueueLimits{})
				require.NoError(t, err)
			}
			if fault.operation == "postclaim" || fault.operation == "preclaim-expired" {
				lease, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "queue-storage-worker", now, time.Minute)
				require.NoError(t, err)
			}
			if fault.operation == "preclaim-expired" {
				now = now.Add(time.Minute)
			}
			before := previewDatabaseState(t, db)
			injected, remove := injectSyncStorageFault(t, db, fault)
			var result any
			switch fault.operation {
			case "submit":
				result, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-storage", review, snapshot, now, ActressSyncQueueLimits{})
			case "due":
				result, err = repo.DueOfflineNameSyncJobs(t.Context(), now, "", 1)
			case "history":
				result, err = repo.ListOfflineNameSyncJobs(t.Context(), job.ID, 1)
			case "replay":
				result, err = repo.OfflineNameSyncJobByRequestKey(t.Context(), "queue-storage")
			case "read":
				result, err = repo.OfflineNameSyncJob(t.Context(), job.ID)
			case "preclaim", "preclaim-expired":
				err = repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now)
			case "postclaim":
				err = repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *lease, ActressSyncProblemApplyFailed, now)
			}
			remove()
			require.ErrorIs(t, err, injected)
			require.Nil(t, result)
			require.Equal(t, before, previewDatabaseState(t, db))
		})
	}
}

func queueSyncFixture(t *testing.T, n int) (*DB, *ActressRepository, *actresscache.Snapshot, []ActressSyncReview, time.Time, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.db")
	db := lifecycleSyncOpen(t, path)
	t.Cleanup(func() { _ = db.Close() })
	repo := NewActressRepository(db)
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	var dump strings.Builder
	dump.WriteString("COPY public.derived_actress (id, name_kanji) FROM stdin;\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&dump, "queue-%d\t新しい名前%d\n", i, i)
	}
	dump.WriteString("\\.\n")
	limits := actresscache.Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 100, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}
	snapshot, _, err := r18dump.Convert(t.Context(), strings.NewReader(dump.String()), actresscache.Provenance{SourceURL: "https://example.invalid/queue-fixture.sql", ParserRevision: "queue-v1", ObservedAt: now}, r18dump.Limits{MaxInputBytes: 1 << 16, MaxLineBytes: 1024, MaxRows: 100, Output: limits})
	require.NoError(t, err)
	reviews := make([]ActressSyncReview, n)
	for i := range reviews {
		actor := lifecycleSyncManaged(t, db, 9000+i, fmt.Sprintf("旧名%d", i))
		key, err := actresscache.SourceKey("r18dev", fmt.Sprintf("queue-%d", i))
		require.NoError(t, err)
		review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}, snapshot, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 100})
		require.NoError(t, err)
		reviews[i] = *review
	}
	return db, repo, snapshot, reviews, now, path
}

func TestOfflineNameSyncQueueAdmissionTaskBudgetAndCancellation(t *testing.T) {
	_, repo, snapshot, reviews, now, _ := queueSyncFixture(t, 3)
	batch := reviews[0]
	batch.Proposals = append(append([]ActressSyncProposal(nil), batch.Proposals...), reviews[1].Proposals...)
	_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "batch-too-large", batch, snapshot, now, ActressSyncQueueLimits{MaxQueuedJobs: 2, MaxQueuedTasks: 1})
	require.ErrorIs(t, err, ErrActressSyncQueueFull)
	limits := ActressSyncQueueLimits{MaxQueuedJobs: 2, MaxQueuedTasks: 2}
	first, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "two-task-batch", batch, snapshot, now, limits)
	require.NoError(t, err)
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "task-budget-full", reviews[2], snapshot, now, limits)
	require.ErrorIs(t, err, ErrActressSyncQueueFull)
	require.NoError(t, repo.CancelOfflineNameSync(t.Context(), first.ID))
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "task-budget-full", reviews[2], snapshot, now, limits)
	require.NoError(t, err, "cancellation frees capacity without deleting historical work")
}

func TestOfflineNameSyncQueueInputBounds(t *testing.T) {
	_, repo, snapshot, reviews, now, _ := queueSyncFixture(t, 1)
	for _, limits := range []ActressSyncQueueLimits{{MaxQueuedJobs: -1}, {MaxQueuedJobs: MaxActressSyncQueuedJobs + 1}, {MaxQueuedTasks: -1}, {MaxQueuedTasks: MaxActressSyncQueuedTasks + 1}} {
		_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "bad-limits", reviews[0], snapshot, now, limits)
		require.ErrorIs(t, err, ErrActressSyncConflict)
	}
	for _, cursor := range []string{"unsafe", "name-" + strings.Repeat("f", 65), "name-" + strings.Repeat("G", 64)} {
		_, err := repo.DueOfflineNameSyncJobs(t.Context(), now, cursor, 1)
		require.ErrorIs(t, err, ErrActressSyncConflict)
		_, err = repo.ListOfflineNameSyncJobs(t.Context(), cursor, 1)
		require.ErrorIs(t, err, ErrActressSyncConflict)
	}
	for _, limit := range []int{-1, MaxActressSyncHistoryJobs + 1} {
		_, err := repo.DueOfflineNameSyncJobs(t.Context(), now, "", limit)
		require.ErrorIs(t, err, ErrActressSyncConflict)
		_, err = repo.ListOfflineNameSyncJobs(t.Context(), "", limit)
		require.ErrorIs(t, err, ErrActressSyncConflict)
	}
	_, err := repo.DueOfflineNameSyncJobs(t.Context(), now, "", MaxActressSyncDueJobs+1)
	require.ErrorIs(t, err, ErrActressSyncConflict)
	_, err = repo.DueOfflineNameSyncJobs(t.Context(), time.Time{}, "", 1)
	require.ErrorIs(t, err, ErrActressSyncConflict)
	_, err = repo.OfflineNameSyncJobByRequestKey(t.Context(), "")
	require.ErrorIs(t, err, ErrActressSyncConflict)
	_, err = repo.OfflineNameSyncJobByRequestKey(t.Context(), "missing-request")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = repo.ListOfflineNameSyncJobs(t.Context(), "name-"+strings.Repeat("0", 64), 1)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestOfflineNameSyncQueueHistoryKeysetAndRequestReplayAfterReopen(t *testing.T) {
	db, repo, snapshot, reviews, now, path := queueSyncFixture(t, 3)
	var expected []ActressSyncJob
	for i, review := range reviews {
		at := now
		if i == 2 {
			at = now.Add(time.Second)
		}
		job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), fmt.Sprintf("history-%d", i), review, snapshot, at, ActressSyncQueueLimits{})
		require.NoError(t, err)
		expected = append(expected, *job)
	}
	sort.Slice(expected, func(i, j int) bool {
		if expected[i].CreatedAt.Equal(expected[j].CreatedAt) {
			return expected[i].ID > expected[j].ID
		}
		return expected[i].CreatedAt.After(expected[j].CreatedAt)
	})
	var got []string
	cursor := ""
	for range expected {
		page, err := repo.ListOfflineNameSyncJobs(t.Context(), cursor, 1)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Empty(t, page[0].Tasks)
		cursor = page[0].ID
		got = append(got, cursor)
	}
	for i := range expected {
		require.Equal(t, expected[i].ID, got[i])
	}
	page, err := repo.ListOfflineNameSyncJobs(t.Context(), cursor, 1)
	require.NoError(t, err)
	require.Empty(t, page)
	page, err = repo.ListOfflineNameSyncJobs(t.Context(), "", 0)
	require.NoError(t, err)
	require.Len(t, page, 3)
	job, err := repo.OfflineNameSyncJobByRequestKey(t.Context(), "history-0")
	require.NoError(t, err)
	require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotInvalid, now))
	require.NoError(t, db.Close())
	reopened := lifecycleSyncOpen(t, path)
	t.Cleanup(func() { _ = reopened.Close() })
	gotJob, err := NewActressRepository(reopened).OfflineNameSyncJobByRequestKey(t.Context(), "history-0")
	require.NoError(t, err)
	require.Equal(t, job.ID, gotJob.ID)
	require.Equal(t, job.RequestHash, gotJob.RequestHash)
	require.Equal(t, ActressSyncProblemSnapshotInvalid, gotJob.Tasks[0].ProblemCode)
	require.Equal(t, now.Add(5*time.Second).UnixMilli(), gotJob.Tasks[0].RetryAfterMS)
	require.Equal(t, 1, gotJob.Tasks[0].ProblemAttempts)
}

type syncStorageFault struct {
	name      string
	operation string
	callback  string
	table     string
	sql       string
	nth       int
	after     bool
}

func injectSyncStorageFault(t *testing.T, db *DB, fault syncStorageFault) (error, func()) {
	t.Helper()
	injected := errors.New("injected offline name storage failure")
	matches, reached := 0, 0
	var originalError error
	var affected int64
	callbackName := "test:offline_name_storage_fault"
	hook := func(tx *gorm.DB) {
		if tx.Statement == nil || (fault.table != "" && tx.Statement.Table != fault.table) || (fault.sql != "" && !strings.Contains(tx.Statement.SQL.String(), fault.sql)) {
			return
		}
		matches++
		nth := fault.nth
		if nth == 0 {
			nth = 1
		}
		if matches != nth {
			return
		}
		reached++
		originalError = tx.Error
		affected = tx.RowsAffected
		_ = tx.AddError(injected)
	}
	var register func(string, func(*gorm.DB)) error
	var remove func(string) error
	switch fault.callback {
	case "query":
		register = db.Callback().Query().Before("gorm:query").Register
		remove = db.Callback().Query().Remove
	case "row":
		register = db.Callback().Row().Before("gorm:row").Register
		remove = db.Callback().Row().Remove
	case "raw":
		register = db.Callback().Raw().After("gorm:raw").Register
		remove = db.Callback().Raw().Remove
	case "create":
		register = db.Callback().Create().After("gorm:create").Register
		remove = db.Callback().Create().Remove
	case "update":
		if fault.after {
			register = db.Callback().Update().After("gorm:update").Register
		} else {
			register = db.Callback().Update().Before("gorm:update").Register
		}
		remove = db.Callback().Update().Remove
	default:
		t.Fatalf("unsupported fault callback %q", fault.callback)
	}
	require.NoError(t, register(callbackName, hook))
	removed := false
	t.Cleanup(func() {
		if !removed {
			_ = remove(callbackName)
		}
	})
	return injected, func() {
		t.Helper()
		require.NoError(t, remove(callbackName))
		removed = true
		require.Equal(t, 1, reached, "the targeted storage stage must actually be reached: %s", fault.name)
		require.NoError(t, originalError, "the injected failure must be the first error")
		if fault.callback == "create" || (fault.callback == "update" && fault.after) {
			require.Positive(t, affected, "the write must execute before the after-write fault")
		}
	}
}

func TestOfflineNameSyncStorageFailuresPropagateAndRollback(t *testing.T) {
	faults := []syncStorageFault{
		{name: "review actor read", operation: "review", callback: "query", table: "actresses"},
		{name: "review provenance read", operation: "review", callback: "row", sql: "FROM actress_import_name_provenance"},
		{name: "review guard read", operation: "review", callback: "row", sql: "FROM actress_sync_name_guards"},
		{name: "submit write admission", operation: "submit", callback: "raw", sql: "UPDATE actress_sync_jobs SET cancelled"},
		{name: "submit idempotency lookup", operation: "submit", callback: "query", table: "actress_sync_jobs"},
		{name: "submit job creation", operation: "submit", callback: "create", table: "actress_sync_jobs"},
		{name: "submit actor revalidation", operation: "submit", callback: "query", table: "actresses"},
		{name: "submit provenance revalidation", operation: "submit", callback: "row", sql: "FROM actress_import_name_provenance"},
		{name: "submit guard revalidation", operation: "submit", callback: "row", sql: "FROM actress_sync_name_guards"},
		{name: "submit source lookup", operation: "submit", callback: "query", table: "actress_sync_bindings"},
		{name: "submit binding creation", operation: "submit", callback: "create", table: "actress_sync_bindings"},
		{name: "submit task creation", operation: "submit", callback: "create", table: "actress_sync_tasks"},
		{name: "submit final job capture", operation: "submit", callback: "query", table: "actress_sync_jobs", nth: 2},
		{name: "submit final task capture", operation: "submit", callback: "query", table: "actress_sync_tasks"},
		{name: "duplicate request job read", operation: "duplicate", callback: "query", table: "actress_sync_jobs", nth: 2},
		{name: "duplicate request task read", operation: "duplicate", callback: "query", table: "actress_sync_tasks"},
		{name: "replacement retires prior task", operation: "replace", callback: "update", table: "actress_sync_tasks", after: true},
		{name: "replacement updates binding", operation: "replace", callback: "update", table: "actress_sync_bindings", after: true},
		{name: "replacement creates new task", operation: "replace", callback: "create", table: "actress_sync_tasks"},
		{name: "claim write admission", operation: "claim", callback: "raw", sql: "UPDATE actress_sync_jobs SET cancelled"},
		{name: "claim job read", operation: "claim", callback: "query", table: "actress_sync_jobs"},
		{name: "claim task selection", operation: "claim", callback: "query", table: "actress_sync_tasks"},
		{name: "claim lease write", operation: "claim", callback: "update", table: "actress_sync_tasks", after: true},
		{name: "cancel job write", operation: "cancel", callback: "update", table: "actress_sync_jobs", after: true},
		{name: "cancel task write", operation: "cancel", callback: "update", table: "actress_sync_tasks", after: true},
		{name: "read durable job", operation: "read", callback: "query", table: "actress_sync_jobs"},
		{name: "read durable task receipts", operation: "read", callback: "query", table: "actress_sync_tasks"},
		{name: "apply lease CAS write", operation: "apply", callback: "update", table: "actress_sync_tasks", after: true},
		{name: "apply task read", operation: "apply", callback: "query", table: "actress_sync_tasks"},
		{name: "apply job read", operation: "apply", callback: "query", table: "actress_sync_jobs"},
		{name: "apply binding read", operation: "apply", callback: "query", table: "actress_sync_bindings"},
		{name: "apply actor read", operation: "apply", callback: "query", table: "actresses"},
		{name: "apply provenance read", operation: "apply", callback: "row", sql: "FROM actress_import_name_provenance"},
		{name: "apply guard read", operation: "apply", callback: "row", sql: "FROM actress_sync_name_guards"},
		{name: "skipped binding consumption", operation: "expired", callback: "update", table: "actress_sync_bindings", after: true},
		{name: "skipped receipt write", operation: "expired", callback: "update", table: "actress_sync_tasks", nth: 2, after: true},
		{name: "skipped final receipt read", operation: "expired", callback: "query", table: "actress_sync_tasks", nth: 2},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			db := newCreditTestDB(t)
			repo := NewActressRepository(db)
			snapshot, options, key := lifecycleSyncEvidence(t)
			actor := lifecycleSyncManaged(t, db, 818, "保存前")
			choices := []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}
			review, err := repo.ReviewOfflineNameSync(t.Context(), choices, snapshot, options)
			require.NoError(t, err)
			var job *ActressSyncJob
			var lease *ActressSyncLease
			applyAt := options.Now
			if fault.operation != "review" && fault.operation != "submit" {
				job, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "stored-request", *review, snapshot, options.Now, ActressSyncQueueLimits{})
				require.NoError(t, err)
			}
			if fault.operation == "expired" {
				applyAt = options.Now.Add(2 * time.Hour)
			}
			if fault.operation == "apply" || fault.operation == "expired" || fault.operation == "cancel" {
				lease, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "storage-worker", applyAt, time.Minute)
				require.NoError(t, err)
			}
			before := previewDatabaseState(t, db)
			injected, remove := injectSyncStorageFault(t, db, fault)
			var result any
			var operationErr error
			switch fault.operation {
			case "review":
				result, operationErr = repo.ReviewOfflineNameSync(t.Context(), choices, snapshot, options)
			case "submit", "replace":
				result, operationErr = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "failed-request", *review, snapshot, options.Now, ActressSyncQueueLimits{})
			case "duplicate":
				result, operationErr = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "stored-request", *review, snapshot, options.Now, ActressSyncQueueLimits{})
			case "claim":
				result, operationErr = repo.ClaimOfflineNameSync(t.Context(), job.ID, "storage-worker", options.Now, time.Minute)
			case "cancel":
				operationErr = repo.CancelOfflineNameSync(t.Context(), job.ID)
			case "read":
				result, operationErr = repo.OfflineNameSyncJob(t.Context(), job.ID)
			case "apply", "expired":
				result, operationErr = repo.ApplyOfflineNameSync(t.Context(), *lease, snapshot, applyAt)
			default:
				t.Fatalf("unsupported operation %q", fault.operation)
			}
			remove()
			require.ErrorIs(t, operationErr, injected)
			require.Nil(t, result, "storage failures must not expose an uncommitted review, job, lease or receipt")
			require.Equal(t, before, previewDatabaseState(t, db), "storage failures must preserve all actor, job, binding, lease and dependent application state")
		})
	}
}

func TestOfflineNameSyncPublicReviewEvidenceRejectionsAreReadOnly(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	snapshot, options, key := lifecycleSyncEvidence(t)
	actor := lifecycleSyncManaged(t, db, 819, "未確認")
	otherSource, _, _ := previewFixture(t)
	record := otherSource.Records()[0]
	otherKey, err := actresscache.SourceKey(record.Source, record.SourceID)
	require.NoError(t, err)
	missingKey, err := actresscache.SourceKey("r18dev", "not-in-snapshot")
	require.NoError(t, err)
	before := previewDatabaseState(t, db)
	for _, tc := range []struct {
		name     string
		snapshot *actresscache.Snapshot
		key      string
		now      time.Time
	}{
		{"nil snapshot", nil, key, options.Now},
		{"empty snapshot", &actresscache.Snapshot{}, key, options.Now},
		{"missing evidence", snapshot, missingKey, options.Now},
		{"unsupported evidence source", otherSource, otherKey, options.Now},
		{"future evidence", snapshot, key, options.Now.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requestOptions := options
			requestOptions.Now = tc.now
			review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: tc.key}}, tc.snapshot, requestOptions)
			require.ErrorIs(t, err, ErrActressSyncStale)
			require.Nil(t, review)
			require.Equal(t, before, previewDatabaseState(t, db))
		})
	}
}

func TestOfflineNameSyncPublicSelectionAndHashRejectionsAreReadOnly(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	snapshot, options, key := lifecycleSyncEvidence(t)
	actor := lifecycleSyncManaged(t, db, 820, "選択前")
	validChoice := ActressSyncChoice{ActressID: actor.ID, SourceKey: key}
	oversized := make([]ActressSyncChoice, actresssync.MaxSelection+1)
	for i := range oversized {
		oversized[i] = ActressSyncChoice{ActressID: uint(10000 + i), SourceKey: fmt.Sprintf("distinct-source-%d", i)}
	}
	before := previewDatabaseState(t, db)
	for _, choices := range [][]ActressSyncChoice{
		nil,
		{{ActressID: 0, SourceKey: key}},
		{validChoice, {ActressID: actor.ID, SourceKey: key + "-different"}},
		{validChoice, {ActressID: actor.ID + 1, SourceKey: key}},
		oversized,
	} {
		review, err := repo.ReviewOfflineNameSync(t.Context(), choices, snapshot, options)
		require.Error(t, err)
		require.Nil(t, review)
		require.Equal(t, before, previewDatabaseState(t, db))
	}
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{validChoice}, snapshot, options)
	require.NoError(t, err)
	for _, field := range []string{"snapshot digest", "actor token"} {
		t.Run(field, func(t *testing.T) {
			short := *review
			short.Proposals = append([]ActressSyncProposal(nil), review.Proposals...)
			if field == "snapshot digest" {
				short.SnapshotDigest = "abc"
			} else {
				short.Proposals[0].ActorToken = "abc"
			}
			job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "short-hash", short, snapshot, options.Now, ActressSyncQueueLimits{})
			require.ErrorIs(t, err, ErrActressSyncConflict)
			require.Nil(t, job)
			require.Equal(t, before, previewDatabaseState(t, db))
		})
	}
}

func TestOfflineNameSyncPublicLeaseAndMissingIdentityRejectionsAreReadOnly(t *testing.T) {
	db := newCreditTestDB(t)
	repo := NewActressRepository(db)
	snapshot, options, key := lifecycleSyncEvidence(t)
	actor := lifecycleSyncManaged(t, db, 821, "境界前")
	_, job, lease := lifecycleSyncConfirm(t, repo, actor.ID, key, "boundary-job", snapshot, options)
	before := previewDatabaseState(t, db)
	for _, invalid := range []ActressSyncLease{
		{},
		{TaskID: lease.TaskID, Generation: 0, Owner: lease.Owner},
		{TaskID: lease.TaskID, Generation: lease.Generation, Owner: ""},
		{TaskID: lease.TaskID, Generation: lease.Generation, Owner: strings.Repeat("x", 129)},
	} {
		receipt, err := repo.ApplyOfflineNameSync(t.Context(), invalid, snapshot, options.Now)
		require.ErrorIs(t, err, ErrActressSyncLease)
		require.Nil(t, receipt)
		require.Equal(t, before, previewDatabaseState(t, db))
	}
	require.ErrorIs(t, repo.ProtectOfflineSyncName(t.Context(), 0), ErrActressSyncProtected)
	require.Equal(t, before, previewDatabaseState(t, db))
	require.ErrorIs(t, repo.ProtectOfflineSyncName(t.Context(), actor.ID+10000), gorm.ErrRecordNotFound)
	require.Equal(t, before, previewDatabaseState(t, db))
	require.ErrorIs(t, repo.CancelOfflineNameSync(t.Context(), "missing-job"), gorm.ErrRecordNotFound)
	require.Equal(t, before, previewDatabaseState(t, db))
	require.NoError(t, repo.CancelOfflineNameSync(t.Context(), job.ID))
	cancelled := previewDatabaseState(t, db)
	newLease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "cancelled-worker", options.Now, time.Minute)
	require.ErrorIs(t, err, ErrActressSyncLease)
	require.Nil(t, newLease)
	require.Equal(t, cancelled, previewDatabaseState(t, db))
}

func TestOfflineNameSyncQueueAdmissionPreservesIdempotency(t *testing.T) {
	db, repo, snapshot, reviews, now, _ := queueSyncFixture(t, 2)
	limits := ActressSyncQueueLimits{MaxQueuedJobs: 1, MaxQueuedTasks: 1}
	first, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-first", reviews[0], snapshot, now, limits)
	require.NoError(t, err)
	lease, err := repo.ClaimOfflineNameSync(t.Context(), first.ID, "queue-worker", now, time.Minute)
	require.NoError(t, err)
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-second", reviews[1], snapshot, now, limits)
	require.ErrorIs(t, err, ErrActressSyncQueueFull, "live leases count toward admission")
	duplicate, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-first", reviews[0], nil, now.Add(24*time.Hour), limits)
	require.NoError(t, err)
	require.Equal(t, first.ID, duplicate.ID)
	require.Equal(t, "leased", duplicate.Tasks[0].Status)
	changed := reviews[0]
	changed.MaxAge++
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-first", changed, snapshot, now, limits)
	require.ErrorIs(t, err, ErrActressSyncConflict, "idempotent payload conflict wins over queue pressure")
	var jobs, tasks, bindings int64
	require.NoError(t, db.Model(&ActressSyncJob{}).Count(&jobs).Error)
	require.NoError(t, db.Model(&ActressSyncTask{}).Count(&tasks).Error)
	require.NoError(t, db.Model(&actressSyncBinding{}).Count(&bindings).Error)
	require.EqualValues(t, 1, jobs)
	require.EqualValues(t, 1, tasks)
	require.EqualValues(t, 1, bindings, "rejected submission must not create source ownership")
	_, err = repo.ApplyOfflineNameSync(t.Context(), *lease, snapshot, now)
	require.NoError(t, err)
	second, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-second", reviews[1], snapshot, now, limits)
	require.NoError(t, err, "completed receipts do not consume queue capacity")
	require.NotEqual(t, first.ID, second.ID)
}
