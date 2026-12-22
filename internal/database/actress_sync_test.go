package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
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

var syncTestLimits = actresscache.Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 100, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}

func durableNameFixture(t *testing.T) (*DB, *ActressRepository, *actresscache.Snapshot, ActressSyncReview, time.Time, string) {
	t.Helper()
	db, path := openFileDB(t, "names.db")
	repo := NewActressRepository(db)
	actor := models.Actress{DMMID: 7, FirstName: "Managed", LastName: "Actor", JapaneseName: "旧名", Aliases: "Keep metadata", ThumbURL: "https://example.invalid/keep.jpg"}
	require.NoError(t, repo.ImportUpsert(t.Context(), &actor))
	now := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	dump := "COPY public.derived_actress (id, name_kanji, name_romaji) FROM stdin;\nr18-only-900\t新名\tNot a trusted alias\n\\.\n"
	snap, _, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/offline-dump", ParserRevision: "fixture-v1", ObservedAt: now}, r18dump.Limits{MaxInputBytes: 4096, MaxLineBytes: 1024, MaxRows: 10, Output: syncTestLimits})
	require.NoError(t, err)
	art := filepath.Join(t.TempDir(), "evidence.ndjson")
	require.NoError(t, os.WriteFile(art, snap.Bytes(), 0600))
	data, err := os.ReadFile(art)
	require.NoError(t, err)
	snap, err = actresscache.Decode(t.Context(), bytes.NewReader(data), syncTestLimits)
	require.NoError(t, err)
	key, err := actresscache.SourceKey("r18dev", "r18-only-900")
	require.NoError(t, err)
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{actor.ID, key}}, snap, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 10})
	require.NoError(t, err)
	return db, repo, snap, *review, now, path
}

func lifecycleSyncEvidence(t *testing.T) (*actresscache.Snapshot, actresssync.Options, string) {
	t.Helper()
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	dump := "COPY public.derived_actress (id, name_kanji) FROM stdin;\n7001\t新しい名前\n\\.\n"
	snap, _, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/fixture.sql", ParserRevision: "lifecycle-fixture-v1", ObservedAt: now}, r18dump.Limits{MaxInputBytes: 4096, MaxLineBytes: 1024, MaxRows: 10, Output: syncTestLimits})
	require.NoError(t, err)
	recs := snap.Records()
	key, err := actresscache.SourceKey(recs[0].Source, recs[0].SourceID)
	require.NoError(t, err)
	return snap, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 10}, key
}

func lifecycleSyncManaged(t *testing.T, db *DB, id int, jp string) models.Actress {
	t.Helper()
	a := models.Actress{DMMID: id, FirstName: fmt.Sprintf("Managed%d", id), JapaneseName: jp}
	require.NoError(t, NewActressRepository(db).ImportUpsert(t.Context(), &a))
	return a
}

func lifecycleSyncConfirm(t *testing.T, repo *ActressRepository, id uint, key, req string, snap *actresscache.Snapshot, opts actresssync.Options) (*ActressSyncReview, *ActressSyncJob, *ActressSyncLease) {
	t.Helper()
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: id, SourceKey: key}}, snap, opts)
	require.NoError(t, err)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), req, *review, snap, opts.Now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "lifecycle-worker", opts.Now, time.Minute)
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
	var b actressSyncBinding
	require.NoError(t, db.First(&b, job.Tasks[0].BindingID).Error)
	require.Equal(t, actorID, b.ActressID)
	require.Equal(t, "revoked", b.Status)
	var protected bool
	require.NoError(t, db.Raw("SELECT protected FROM actress_sync_name_guards WHERE actress_id = ?", actorID).Scan(&protected).Error)
	require.True(t, protected)
}

func queueSyncFixture(t *testing.T, n int) (*DB, *ActressRepository, *actresscache.Snapshot, []ActressSyncReview, time.Time, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.db")
	db := openSingleConnDB(t, path)
	repo := NewActressRepository(db)
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	var dump strings.Builder
	dump.WriteString("COPY public.derived_actress (id, name_kanji) FROM stdin;\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&dump, "queue-%d\t新しい名前%d\n", i, i)
	}
	dump.WriteString("\\.\n")
	snap, _, err := r18dump.Convert(t.Context(), strings.NewReader(dump.String()), actresscache.Provenance{SourceURL: "https://example.invalid/queue-fixture.sql", ParserRevision: "queue-v1", ObservedAt: now}, r18dump.Limits{MaxInputBytes: 1 << 16, MaxLineBytes: 1024, MaxRows: 100, Output: syncTestLimits})
	require.NoError(t, err)
	reviews := make([]ActressSyncReview, n)
	for i := range reviews {
		a := lifecycleSyncManaged(t, db, 9000+i, fmt.Sprintf("旧名%d", i))
		key, err := actresscache.SourceKey("r18dev", fmt.Sprintf("queue-%d", i))
		require.NoError(t, err)
		r, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: a.ID, SourceKey: key}}, snap, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 100})
		require.NoError(t, err)
		reviews[i] = *r
	}
	return db, repo, snap, reviews, now, path
}

func previewFixture(t *testing.T) (*actresscache.Snapshot, actresssync.Options, actresscache.Limits) {
	t.Helper()
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	s, err := actresscache.Build(t.Context(), []actresscache.Evidence{{Source: "fixture", SourceID: "independent-7", Provenance: actresscache.Provenance{SourceURL: "https://example.invalid/actors/7", DatasetSHA256: strings.Repeat("a", 64), ParserRevision: "fixture-v1", ObservedAt: now}, Metadata: actresscache.Metadata{JapaneseName: "Incoming", Aliases: []string{"Not trusted"}}, ExternalIDs: []actresscache.ExternalID{{Namespace: "dmm", Value: "7"}}}}, syncTestLimits)
	require.NoError(t, err)
	return s, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 20}, syncTestLimits
}

func syncIntegrityDependents(t *testing.T, db *DB, actorID uint) {
	t.Helper()
	mustCreate(t, db, &models.Movie{ContentID: "integrity-film", ID: "integrity-film", RenderGeneration: 17}, &models.MovieCredit{MovieContentID: "integrity-film", ActressID: actorID, CreditedName: "Preserved credit", Origin: string(models.CreditOriginUser), UserOverride: true, OverrideName: "Manual override", Suppressed: true}, &models.ActressTranslation{ActressID: actorID, Language: "en", DisplayName: "Preserved translation"})
	var actor models.Actress
	require.NoError(t, db.First(&actor, actorID).Error)
	mustCreate(t, db, &models.ActressAlias{AliasName: "Curated integrity alias", CanonicalName: canonicalActressName(&actor)})
	other := lifecycleSyncManaged(t, db, 909, "別の旧名")
	otherSnap, opts, key := lifecycleSyncEvidence(t)
	_, _, _ = lifecycleSyncConfirm(t, NewActressRepository(db), other.ID, key, "unrelated-integrity-job", otherSnap, opts)
	mustCreate(t, db, &models.Movie{ContentID: "unrelated-film", ID: "unrelated-film", RenderGeneration: 23}, &models.MovieCredit{MovieContentID: "unrelated-film", ActressID: other.ID, CreditedName: "Unrelated credit", Origin: string(models.CreditOriginUser), UserOverride: true, OverrideName: "Unrelated override", Suppressed: true})
}

type syncStorageFault struct {
	name, operation, callback, table, sql string
	nth                                   int
	after                                 bool
}

func injectSyncStorageFault(t *testing.T, db *DB, fault syncStorageFault) (error, func()) {
	t.Helper()
	injected := errors.New("injected offline name storage failure")
	matches, reached := 0, 0
	var origErr error
	var affected int64
	nth := max(fault.nth, 1)
	remove := registerTableCallbackAt(t, db, fault.callback, fault.table, fault.after || fault.callback == "create", func(tx *gorm.DB) {
		if fault.sql != "" && !strings.Contains(tx.Statement.SQL.String(), fault.sql) {
			return
		}
		if matches++; matches != nth {
			return
		}
		reached++
		origErr, affected = tx.Error, tx.RowsAffected
		_ = tx.AddError(injected)
	})
	return injected, func() {
		t.Helper()
		remove()
		require.Equal(t, 1, reached, "stage not reached: %s", fault.name)
		require.NoError(t, origErr)
		if fault.callback == "create" || (fault.callback == "update" && fault.after) {
			require.Positive(t, affected)
		}
	}
}

func TestConfirmedOfflineNameSyncAdmissionAndStaleReview(t *testing.T) {
	_, repo, snap, review, now, _ := durableNameFixture(t)
	for _, key := range []string{"", strings.Repeat("x", 129), " bad"} {
		j, e := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), key, review, snap, now, ActressSyncQueueLimits{})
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
	_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "tampered", bad, snap, now, ActressSyncQueueLimits{})
	require.ErrorIs(t, err, ErrActressSyncStale)
	ctx := canceledCtx(t)
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(ctx, "cancel-before", review, snap, now, ActressSyncQueueLimits{})
	require.ErrorIs(t, err, context.Canceled)
	_, err = repo.ReviewOfflineNameSync(ctx, []ActressSyncChoice{{review.Proposals[0].ActressID, review.Proposals[0].SourceKey}}, snap, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 1})
	require.ErrorIs(t, err, context.Canceled)
	_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "old-evidence", review, snap, now.Add(2*time.Hour), ActressSyncQueueLimits{})
	require.ErrorIs(t, err, ErrActressSyncStale)
}

func TestConfirmedOfflineNameSyncNonAuthorityPreconditionChangeTerminates(t *testing.T) {
	db, repo, snap, review, now, _ := durableNameFixture(t)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "changed-creation", review, snap, now, ActressSyncQueueLimits{})
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.Actress{}).Where("id = ?", review.Proposals[0].ActressID).Update("created_at", now.Add(-time.Hour)).Error)
	lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
	require.NoError(t, err)
	receipt, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
	require.NoError(t, err)
	require.Equal(t, "invalidated", receipt.Status)
	require.Equal(t, "identity_changed", receipt.Reason)
	_, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now.Add(time.Hour), time.Minute)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	actor, err := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
	require.NoError(t, err)
	require.Equal(t, "旧名", actor.JapaneseName)
}

func TestOfflineNameSyncLifecycleManualIntentCannotBeRegrantedByImport(t *testing.T) {
	for _, method := range []string{"protect", "same-value update", "same-value rename names", "same-value rename identity", "same-value clear", "clear existing", "canonical same-value"} {
		t.Run(method, func(t *testing.T) {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			snap, opts, key := lifecycleSyncEvidence(t)
			name := "旧名"
			if method == "same-value clear" {
				name = ""
			}
			actor := lifecycleSyncManaged(t, db, 802, name)
			review, job, lease := lifecycleSyncConfirm(t, repo, actor.ID, key, "manual-intent", snap, opts)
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
			_, err = repo.ImportUpsertWithOptions(t.Context(), &models.Actress{ID: actor.ID, DMMID: actor.DMMID, FirstName: actor.FirstName, JapaneseName: "再輸入"}, ActressImportOptions{OverwriteNames: true, OverwriteLegacyNames: true})
			require.NoError(t, err)
			if method != "clear existing" && method != "canonical same-value" {
				state, err := importNameProvenanceTx(db.DB, actor.ID)
				require.NoError(t, err)
				require.Equal(t, importNamesManaged, state)
			}
			lifecycleSyncAssertRetired(t, db, job.ID, actor.ID)
			_, err = repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}, snap, opts)
			require.ErrorIs(t, err, ErrActressSyncProtected)
			_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "cannot-regrant", *review, snap, opts.Now, ActressSyncQueueLimits{})
			require.ErrorIs(t, err, ErrActressSyncProtected)
			_, err = repo.ApplyOfflineNameSync(t.Context(), *lease, snap, opts.Now)
			require.ErrorIs(t, err, ErrActressSyncLease)
		})
	}
}

func TestOfflineNameSyncLifecycleMalformedAdmissionAndRejections(t *testing.T) {
	db := openTestDB(t)
	repo := NewActressRepository(db)
	snap, opts, key := lifecycleSyncEvidence(t)
	actor := lifecycleSyncManaged(t, db, 814, "入場前")
	review, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}, snap, opts)
	require.NoError(t, err)
	before := dbSnapshot(t, db)
	for _, mutate := range []func(*ActressSyncReview){
		func(r *ActressSyncReview) { r.SnapshotDigest = strings.Repeat("g", 64) },
		func(r *ActressSyncReview) { r.SnapshotDigest = "abc" },
		func(r *ActressSyncReview) { r.Proposals[0].ActorToken = strings.Repeat("z", 64) },
		func(r *ActressSyncReview) { r.Proposals[0].ActorToken = "abc" },
		func(r *ActressSyncReview) { r.Proposals[0].SourceKey = "" },
		func(r *ActressSyncReview) { r.Proposals[0].SourceKey = strings.Repeat("x", 513) },
		func(r *ActressSyncReview) { r.Proposals = nil },
		func(r *ActressSyncReview) { r.Proposals[0].ActressID = 0 },
		func(r *ActressSyncReview) { r.Proposals = append(r.Proposals, r.Proposals[0]) },
		func(r *ActressSyncReview) {
			p := r.Proposals[0]
			p.SourceKey += "x"
			r.Proposals = append(r.Proposals, p)
		},
	} {
		m := *review
		m.Proposals = append([]ActressSyncProposal(nil), review.Proposals...)
		mutate(&m)
		job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "malformed-review", m, snap, opts.Now, ActressSyncQueueLimits{})
		require.Error(t, err)
		require.Nil(t, job)
		require.Equal(t, before, dbSnapshot(t, db))
	}
	for _, invalidKey := range []string{"", strings.Repeat("x", 513)} {
		_, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: invalidKey}}, snap, opts)
		require.ErrorIs(t, err, ErrActressSyncConflict)
	}
	otherSnap, _, _ := previewFixture(t)
	rec := otherSnap.Records()[0]
	otherKey, _ := actresscache.SourceKey(rec.Source, rec.SourceID)
	missingKey, _ := actresscache.SourceKey("r18dev", "not-in-snapshot")
	for _, tc := range []struct {
		s   *actresscache.Snapshot
		k   string
		now time.Time
	}{
		{nil, key, opts.Now}, {&actresscache.Snapshot{}, key, opts.Now},
		{snap, missingKey, opts.Now}, {otherSnap, otherKey, opts.Now}, {snap, key, opts.Now.Add(-time.Second)},
	} {
		o := opts
		o.Now = tc.now
		r, err := repo.ReviewOfflineNameSync(t.Context(), []ActressSyncChoice{{ActressID: actor.ID, SourceKey: tc.k}}, tc.s, o)
		require.ErrorIs(t, err, ErrActressSyncStale)
		require.Nil(t, r)
	}
	valid := ActressSyncChoice{ActressID: actor.ID, SourceKey: key}
	over := make([]ActressSyncChoice, actresssync.MaxSelection+1)
	for i := range over {
		over[i] = ActressSyncChoice{ActressID: uint(10000 + i), SourceKey: fmt.Sprintf("distinct-source-%d", i)}
	}
	for _, choices := range [][]ActressSyncChoice{nil, {{0, key}}, {valid, {actor.ID, key + "-d"}}, {valid, {actor.ID + 1, key}}, over} {
		r, err := repo.ReviewOfflineNameSync(t.Context(), choices, snap, opts)
		require.Error(t, err)
		require.Nil(t, r)
	}
	require.Equal(t, before, dbSnapshot(t, db))
}

func TestConfirmedOfflineNameSyncCanonicalAndProtectionStorageRollbacks(t *testing.T) {
	for _, stage := range []string{"movie membership", "render snapshot", "name update", "translation delete", "identity credits", "alias transition", "collision reconciliation", "quarantine", "render reload", "restore provenance", "restore protection"} {
		t.Run("canonical/"+stage, func(t *testing.T) {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			actorID := review.Proposals[0].ActressID
			mustCreate(t, db, &models.Movie{ContentID: "sync-storage", ID: "sync-storage", RenderGeneration: 9}, &models.MovieCredit{MovieContentID: "sync-storage", ActressID: actorID, CreditedName: "Actor Managed", CreditedJapaneseName: "旧名", Origin: string(models.CreditOriginUser)}, &models.ActressTranslation{ActressID: actorID, Language: "en", DisplayName: "Prior"})
			job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "storage-rollback", review, snap, now, ActressSyncQueueLimits{})
			require.NoError(t, err)
			lease, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "storage-worker", now, time.Minute)
			require.NoError(t, err)
			before := dbSnapshot(t, db)
			fault := errors.New("fixture storage operation failed")
			reached, written := false, false
			remObs := registerTableCallbackAt(t, db, "update", "actresses", true, func(tx *gorm.DB) {
				if tx.Error == nil && tx.RowsAffected == 1 {
					written = true
				}
			})
			var rems []func()
			for _, op := range []string{"query", "row", "raw", "update", "delete", "create"} {
				op := op
				rems = append(rems, registerTableCallback(t, db, op, "", func(tx *gorm.DB) {
					tbl, sql := tx.Statement.Table, tx.Statement.SQL.String()
					hit := (stage == "movie membership" && op == "row" && strings.Contains(sql, "FROM movie_credits") && strings.Contains(sql, "UNION")) ||
						(stage == "render snapshot" && op == "query" && tbl == "movies" && !written) ||
						(stage == "name update" && op == "update" && tbl == "actresses") ||
						(stage == "translation delete" && op == "delete" && tbl == "actress_translations") ||
						(stage == "identity credits" && op == "update" && tbl == "movie_credits") ||
						(stage == "alias transition" && op == "create" && tbl == "actress_aliases") ||
						(stage == "collision reconciliation" && op == "query" && tbl == "credit_collisions" && written) ||
						(stage == "quarantine" && op == "query" && tbl == "actress_quarantine_state") ||
						(stage == "render reload" && op == "query" && tbl == "movies" && written) ||
						(stage == "restore provenance" && op == "raw" && strings.HasPrefix(sql, "INSERT INTO actress_import_name_provenance")) ||
						(stage == "restore protection" && op == "raw" && strings.HasPrefix(sql, "UPDATE actress_sync_name_guards SET protected = 0"))
					if hit {
						reached = true
						_ = tx.AddError(fault)
					}
				}))
			}
			receipt, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
			for _, rem := range rems {
				rem()
			}
			remObs()
			require.True(t, reached)
			require.ErrorIs(t, err, fault)
			require.Nil(t, receipt)
			require.Equal(t, before, dbSnapshot(t, db))
			recovered, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
			require.NoError(t, err)
			require.Equal(t, "applied", recovered.Status)
		})
	}
	for _, op := range []string{"protect", "protect binding", "protect task", "update", "rename", "canonical", "user owned", "merge target", "merge source"} {
		t.Run("protection/"+op, func(t *testing.T) {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			actor, err := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
			require.NoError(t, err)
			other := models.Actress{DMMID: 9, FirstName: "Other", JapaneseName: "別人"}
			require.NoError(t, repo.ImportUpsert(t.Context(), &other))
			_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "manual-storage", review, snap, now, ActressSyncQueueLimits{})
			require.NoError(t, err)
			before := dbSnapshot(t, db)
			fault := errors.New("fixture protection storage failure")
			reached, inserts := false, 0
			r1 := registerTableCallback(t, db, "raw", "", func(tx *gorm.DB) {
				if !strings.HasPrefix(tx.Statement.SQL.String(), "INSERT INTO actress_sync_name_guards") {
					return
				}
				inserts++
				if op == "protect binding" || op == "protect task" || (op == "merge source" && inserts != 2) {
					return
				}
				reached = true
				_ = tx.AddError(fault)
			})
			r2 := registerTableCallback(t, db, "update", "", func(tx *gorm.DB) {
				if (op == "protect binding" && tx.Statement.Table == "actress_sync_bindings") || (op == "protect task" && tx.Statement.Table == "actress_sync_tasks") {
					reached = true
					_ = tx.AddError(fault)
				}
			})
			switch op {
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
			r1()
			r2()
			require.True(t, reached)
			require.ErrorIs(t, err, fault)
			require.Equal(t, before, dbSnapshot(t, db))
		})
	}
}

func TestOfflineNameSyncProblemLeaseAndQueue(t *testing.T) {
	t.Run("release fences old workers", func(t *testing.T) {
		db, repo, snap, review, now, _ := durableNameFixture(t)
		job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "problem-lease", review, snap, now, ActressSyncQueueLimits{})
		require.NoError(t, err)
		first, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "first-worker", now, time.Minute)
		require.NoError(t, err)
		_, err = repo.ApplyOfflineNameSync(t.Context(), *first, nil, now)
		require.ErrorIs(t, err, ErrActressSyncStale)
		wrong := *first
		wrong.Owner = "not-the-owner"
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), wrong, ActressSyncProblemApplyFailed, now), ErrActressSyncLease)
		require.NoError(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *first, ActressSyncProblemApplyFailed, now))
		stored, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
		require.NoError(t, err)
		require.Equal(t, "pending", stored.Tasks[0].Status)
		require.Equal(t, ActressSyncProblemApplyFailed, stored.Tasks[0].ProblemCode)
		require.Equal(t, 1, stored.Tasks[0].ProblemAttempts)
		require.Equal(t, now.Add(5*time.Second).UnixMilli(), stored.Tasks[0].RetryAfterMS)
		_, err = repo.ApplyOfflineNameSync(t.Context(), *first, snap, now)
		require.ErrorIs(t, err, ErrActressSyncLease)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *first, ActressSyncProblemSnapshotMissing, now), ErrActressSyncLease)
		_, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "too-early", now.Add(5*time.Second-time.Millisecond), time.Minute)
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
		second, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "second-worker", now.Add(5*time.Second), time.Minute)
		require.NoError(t, err)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *first, ActressSyncProblemSnapshotMissing, now.Add(5*time.Second)), ErrActressSyncLease)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *second, ActressSyncProblemSnapshotMissing, now.Add(65*time.Second)), ErrActressSyncLease)
		third, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "third-worker", now.Add(65*time.Second), time.Minute)
		require.NoError(t, err)
		require.NoError(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *third, ActressSyncProblemApplyFailed, now.Add(65*time.Second)))
		fourth, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "fourth-worker", now.Add(75*time.Second), time.Minute)
		require.NoError(t, err)
		_, err = repo.ApplyOfflineNameSync(t.Context(), *fourth, snap, now.Add(75*time.Second))
		require.NoError(t, err)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *fourth, ActressSyncProblemApplyFailed, now.Add(75*time.Second)), ErrActressSyncLease)
		var hist actressSyncTaskProblem
		require.NoError(t, db.Where("task_id = ?", first.TaskID).Take(&hist).Error)
		require.Equal(t, 2, hist.Attempts)
	})
	t.Run("preclaim never overwrites live lease", func(t *testing.T) {
		_, repo, snap, reviews, now, _ := queueSyncFixture(t, 3)
		batch := reviews[0]
		batch.Proposals = append(append([]ActressSyncProposal(nil), batch.Proposals...), reviews[1].Proposals...)
		batch.Proposals = append(batch.Proposals, reviews[2].Proposals...)
		job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "mixed-lease-job", batch, snap, now, ActressSyncQueueLimits{})
		require.NoError(t, err)
		live, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "live-worker", now, time.Minute)
		require.NoError(t, err)
		require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now))
		stored, _ := repo.OfflineNameSyncJob(t.Context(), job.ID)
		require.Equal(t, "leased", stored.Tasks[0].Status)
		require.Empty(t, stored.Tasks[0].ProblemCode)
		for _, task := range stored.Tasks[1:] {
			require.Equal(t, ActressSyncProblemSnapshotMissing, task.ProblemCode)
		}
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotInvalid, now), ErrActressSyncLease)
		_, err = repo.ApplyOfflineNameSync(t.Context(), *live, snap, now)
		require.NoError(t, err)
		require.NoError(t, repo.CancelOfflineNameSync(t.Context(), job.ID))
		stored, _ = repo.OfflineNameSyncJob(t.Context(), job.ID)
		require.True(t, stored.Cancelled)
		require.Equal(t, "applied", stored.Tasks[0].Status)
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now.Add(time.Hour)), ErrActressSyncLease)
	})
	t.Run("bounded backoff and invalid inputs", func(t *testing.T) {
		db, repo, snap, review, now, _ := durableNameFixture(t)
		job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "bounded-backoff", review, snap, now, ActressSyncQueueLimits{})
		actorBefore, _ := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
		at := now
		for attempt := 1; attempt <= 20; attempt++ {
			require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, at))
			stored, _ := repo.OfflineNameSyncJob(t.Context(), job.ID)
			task := stored.Tasks[0]
			require.Equal(t, min(attempt, 16), task.ProblemAttempts)
			delay := time.Duration(task.RetryAfterMS-at.UnixMilli()) * time.Millisecond
			require.GreaterOrEqual(t, delay, 5*time.Second)
			require.LessOrEqual(t, delay, 5*time.Minute)
			if attempt >= 7 {
				require.Equal(t, 5*time.Minute, delay)
			}
			at = time.UnixMilli(task.RetryAfterMS).UTC()
		}
		actorAfter, _ := repo.FindByID(t.Context(), review.Proposals[0].ActressID)
		require.Equal(t, actorBefore, actorAfter)
		lease, _ := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", at, time.Minute)
		before := dbSnapshot(t, db)
		for _, code := range []string{"", "permission denied: /private/user/path", strings.Repeat("x", 4096)} {
			require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, code, at), ErrActressSyncConflict)
			require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *lease, code, at), ErrActressSyncConflict)
		}
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), "", ActressSyncProblemSnapshotMissing, at), ErrActressSyncConflict)
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, time.Time{}), ErrActressSyncConflict)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), ActressSyncLease{}, ActressSyncProblemApplyFailed, at), ErrActressSyncLease)
		require.ErrorIs(t, repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *lease, ActressSyncProblemApplyFailed, time.Time{}), ErrActressSyncLease)
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), "name-"+strings.Repeat("0", 64), ActressSyncProblemSnapshotMissing, at), gorm.ErrRecordNotFound)
		for _, inv := range []ActressSyncLease{{}, {TaskID: lease.TaskID, Owner: lease.Owner}, {TaskID: lease.TaskID, Generation: lease.Generation}, {TaskID: lease.TaskID, Generation: lease.Generation, Owner: strings.Repeat("x", 129)}} {
			r, err := repo.ApplyOfflineNameSync(t.Context(), inv, snap, at)
			require.ErrorIs(t, err, ErrActressSyncLease)
			require.Nil(t, r)
		}
		require.ErrorIs(t, repo.ProtectOfflineSyncName(t.Context(), 0), ErrActressSyncProtected)
		require.ErrorIs(t, repo.ProtectOfflineSyncName(t.Context(), actorBefore.ID+10000), gorm.ErrRecordNotFound)
		require.ErrorIs(t, repo.CancelOfflineNameSync(t.Context(), "missing-job"), gorm.ErrRecordNotFound)
		require.Equal(t, before, dbSnapshot(t, db))
		require.NoError(t, repo.CancelOfflineNameSync(t.Context(), job.ID))
		_, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "cancelled-worker", at, time.Minute)
		require.ErrorIs(t, err, ErrActressSyncLease)
	})
	t.Run("migration rollback retires blocked grants", func(t *testing.T) {
		db, repo, snap, review, now, _ := durableNameFixture(t)
		job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "problem-migration", review, snap, now, ActressSyncQueueLimits{})
		require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotInvalid, now))
		sqlDB, _ := db.DB.DB()
		prov := newMigrationProvider(t, sqlDB)
		_, err := prov.DownTo(t.Context(), 26)
		require.NoError(t, err)
		stored, _ := repo.OfflineNameSyncJob(t.Context(), job.ID)
		require.Equal(t, "invalidated", stored.Tasks[0].Status)
		require.Equal(t, "migration_rollback", stored.Tasks[0].Reason)
		var prob actressSyncTaskProblem
		require.NoError(t, db.Where("task_id = ?", stored.Tasks[0].ID).Take(&prob).Error)
		require.Equal(t, ActressSyncProblemSnapshotInvalid, prob.ProblemCode)
		_, err = prov.Up(t.Context())
		require.NoError(t, err)
		due, err := repo.DueOfflineNameSyncJobs(t.Context(), now.Add(time.Hour), "", 0)
		require.NoError(t, err)
		require.Empty(t, due)
		_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "rollback-no-regrant", review, snap, now, ActressSyncQueueLimits{})
		require.ErrorIs(t, err, ErrActressSyncProtected)
		dup, err := repo.OfflineNameSyncJobByRequestKey(t.Context(), "problem-migration")
		require.NoError(t, err)
		require.Equal(t, job.RequestHash, dup.RequestHash)
	})
}

func TestOfflineNameSyncQueueBudgetHistoryBoundsAndIdempotency(t *testing.T) {
	t.Run("task budget and cancel", func(t *testing.T) {
		_, repo, snap, reviews, now, _ := queueSyncFixture(t, 3)
		batch := reviews[0]
		batch.Proposals = append(append([]ActressSyncProposal(nil), batch.Proposals...), reviews[1].Proposals...)
		_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "batch-too-large", batch, snap, now, ActressSyncQueueLimits{MaxQueuedJobs: 2, MaxQueuedTasks: 1})
		require.ErrorIs(t, err, ErrActressSyncQueueFull)
		limits := ActressSyncQueueLimits{MaxQueuedJobs: 2, MaxQueuedTasks: 2}
		first, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "two-task-batch", batch, snap, now, limits)
		require.NoError(t, err)
		_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "task-budget-full", reviews[2], snap, now, limits)
		require.ErrorIs(t, err, ErrActressSyncQueueFull)
		require.NoError(t, repo.CancelOfflineNameSync(t.Context(), first.ID))
		_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "task-budget-full", reviews[2], snap, now, limits)
		require.NoError(t, err)
	})
	t.Run("input bounds", func(t *testing.T) {
		_, repo, snap, reviews, now, _ := queueSyncFixture(t, 1)
		for _, l := range []ActressSyncQueueLimits{{MaxQueuedJobs: -1}, {MaxQueuedJobs: MaxActressSyncQueuedJobs + 1}, {MaxQueuedTasks: -1}, {MaxQueuedTasks: MaxActressSyncQueuedTasks + 1}} {
			_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "bad-limits", reviews[0], snap, now, l)
			require.ErrorIs(t, err, ErrActressSyncConflict)
		}
		for _, cur := range []string{"unsafe", "name-" + strings.Repeat("f", 65), "name-" + strings.Repeat("G", 64)} {
			_, err := repo.DueOfflineNameSyncJobs(t.Context(), now, cur, 1)
			require.ErrorIs(t, err, ErrActressSyncConflict)
			_, err = repo.ListOfflineNameSyncJobs(t.Context(), cur, 1)
			require.ErrorIs(t, err, ErrActressSyncConflict)
		}
		for _, lim := range []int{-1, MaxActressSyncHistoryJobs + 1} {
			_, err := repo.DueOfflineNameSyncJobs(t.Context(), now, "", lim)
			require.ErrorIs(t, err, ErrActressSyncConflict)
			_, err = repo.ListOfflineNameSyncJobs(t.Context(), "", lim)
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
	})
	t.Run("history keyset and replay after reopen", func(t *testing.T) {
		db, repo, snap, reviews, now, path := queueSyncFixture(t, 3)
		var expected []ActressSyncJob
		for i, r := range reviews {
			at := now
			if i == 2 {
				at = now.Add(time.Second)
			}
			j, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), fmt.Sprintf("history-%d", i), r, snap, at, ActressSyncQueueLimits{})
			require.NoError(t, err)
			expected = append(expected, *j)
		}
		sort.Slice(expected, func(i, j int) bool {
			if expected[i].CreatedAt.Equal(expected[j].CreatedAt) {
				return expected[i].ID > expected[j].ID
			}
			return expected[i].CreatedAt.After(expected[j].CreatedAt)
		})
		cur := ""
		for i := range expected {
			page, err := repo.ListOfflineNameSyncJobs(t.Context(), cur, 1)
			require.NoError(t, err)
			require.Len(t, page, 1)
			require.Equal(t, expected[i].ID, page[0].ID)
			cur = page[0].ID
		}
		page, err := repo.ListOfflineNameSyncJobs(t.Context(), cur, 1)
		require.NoError(t, err)
		require.Empty(t, page)
		page, err = repo.ListOfflineNameSyncJobs(t.Context(), "", 0)
		require.NoError(t, err)
		require.Len(t, page, 3)
		job, _ := repo.OfflineNameSyncJobByRequestKey(t.Context(), "history-0")
		require.NoError(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotInvalid, now))
		require.NoError(t, db.Close())
		reopened := openSingleConnDB(t, path)
		got, err := NewActressRepository(reopened).OfflineNameSyncJobByRequestKey(t.Context(), "history-0")
		require.NoError(t, err)
		require.Equal(t, job.ID, got.ID)
		require.Equal(t, ActressSyncProblemSnapshotInvalid, got.Tasks[0].ProblemCode)
		require.Equal(t, 1, got.Tasks[0].ProblemAttempts)
	})
	t.Run("admission preserves idempotency", func(t *testing.T) {
		db, repo, snap, reviews, now, _ := queueSyncFixture(t, 2)
		limits := ActressSyncQueueLimits{MaxQueuedJobs: 1, MaxQueuedTasks: 1}
		first, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-first", reviews[0], snap, now, limits)
		lease, _ := repo.ClaimOfflineNameSync(t.Context(), first.ID, "queue-worker", now, time.Minute)
		_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-second", reviews[1], snap, now, limits)
		require.ErrorIs(t, err, ErrActressSyncQueueFull)
		dup, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-first", reviews[0], nil, now.Add(24*time.Hour), limits)
		require.NoError(t, err)
		require.Equal(t, "leased", dup.Tasks[0].Status)
		changed := reviews[0]
		changed.MaxAge++
		_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-first", changed, snap, now, limits)
		require.ErrorIs(t, err, ErrActressSyncConflict)
		require.EqualValues(t, 1, mustCount(t, db, &ActressSyncJob{}))
		require.EqualValues(t, 1, mustCount(t, db, &ActressSyncTask{}))
		require.EqualValues(t, 1, mustCount(t, db, &actressSyncBinding{}))
		_, err = repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
		require.NoError(t, err)
		_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-second", reviews[1], snap, now, limits)
		require.NoError(t, err)
	})
}

func TestOfflineNameSyncStorageFaultMatrix(t *testing.T) {
	queueFaults := []syncStorageFault{
		{"job admission count", "submit", "row", "", "SELECT DISTINCT t.job_id", 0, false},
		{"task admission count", "submit", "row", "", "SELECT t.id FROM actress_sync_tasks", 0, false},
		{"due job lookup", "due", "query", "actress_sync_jobs", "", 0, false},
		{"history cursor lookup", "history", "query", "actress_sync_jobs", "", 0, false},
		{"history page lookup", "history", "query", "actress_sync_jobs", "", 2, false},
		{"request replay lookup", "replay", "query", "actress_sync_jobs", "", 0, false},
		{"request replay receipt lookup", "replay", "query", "actress_sync_tasks", "", 0, false},
		{"problem receipt lookup", "read", "query", "actress_sync_task_problems", "", 0, false},
		{"preclaim write admission", "preclaim", "raw", "", "UPDATE actress_sync_jobs SET cancelled", 0, false},
		{"preclaim job read", "preclaim", "query", "actress_sync_jobs", "", 0, false},
		{"preclaim claimable task read", "preclaim", "query", "actress_sync_tasks", "", 0, false},
		{"expired preclaim lease release", "preclaim-expired", "update", "actress_sync_tasks", "", 0, true},
		{"preclaim previous problem read", "preclaim", "query", "actress_sync_task_problems", "", 0, false},
		{"postclaim lease release", "postclaim", "update", "actress_sync_tasks", "", 0, true},
		{"postclaim previous problem read", "postclaim", "query", "actress_sync_task_problems", "", 0, false},
	}
	for _, f := range queueFaults {
		t.Run("queue/"+f.name, func(t *testing.T) {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			var job *ActressSyncJob
			var lease *ActressSyncLease
			if f.operation != "submit" {
				job, _ = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-storage", review, snap, now, ActressSyncQueueLimits{})
			}
			if f.operation == "postclaim" || f.operation == "preclaim-expired" {
				lease, _ = repo.ClaimOfflineNameSync(t.Context(), job.ID, "queue-storage-worker", now, time.Minute)
			}
			if f.operation == "preclaim-expired" {
				now = now.Add(time.Minute)
			}
			before := dbSnapshot(t, db)
			injected, remove := injectSyncStorageFault(t, db, f)
			var res any
			var err error
			switch f.operation {
			case "submit":
				res, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "queue-storage", review, snap, now, ActressSyncQueueLimits{})
			case "due":
				res, err = repo.DueOfflineNameSyncJobs(t.Context(), now, "", 1)
			case "history":
				res, err = repo.ListOfflineNameSyncJobs(t.Context(), job.ID, 1)
			case "replay":
				res, err = repo.OfflineNameSyncJobByRequestKey(t.Context(), "queue-storage")
			case "read":
				res, err = repo.OfflineNameSyncJob(t.Context(), job.ID)
			case "preclaim", "preclaim-expired":
				err = repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now)
			case "postclaim":
				err = repo.RecordOfflineNameSyncLeaseProblem(t.Context(), *lease, ActressSyncProblemApplyFailed, now)
			}
			remove()
			require.ErrorIs(t, err, injected)
			require.Nil(t, res)
			require.Equal(t, before, dbSnapshot(t, db))
		})
	}
	coreFaults := []syncStorageFault{
		{"review actor read", "review", "query", "actresses", "", 0, false},
		{"review provenance read", "review", "row", "", "FROM actress_import_name_provenance", 0, false},
		{"review guard read", "review", "row", "", "FROM actress_sync_name_guards", 0, false},
		{"submit write admission", "submit", "raw", "", "UPDATE actress_sync_jobs SET cancelled", 0, false},
		{"submit idempotency lookup", "submit", "query", "actress_sync_jobs", "", 0, false},
		{"submit job creation", "submit", "create", "actress_sync_jobs", "", 0, false},
		{"submit actor revalidation", "submit", "query", "actresses", "", 0, false},
		{"submit provenance revalidation", "submit", "row", "", "FROM actress_import_name_provenance", 0, false},
		{"submit guard revalidation", "submit", "row", "", "FROM actress_sync_name_guards", 0, false},
		{"submit source lookup", "submit", "query", "actress_sync_bindings", "", 0, false},
		{"submit binding creation", "submit", "create", "actress_sync_bindings", "", 0, false},
		{"submit task creation", "submit", "create", "actress_sync_tasks", "", 0, false},
		{"submit final job capture", "submit", "query", "actress_sync_jobs", "", 2, false},
		{"submit final task capture", "submit", "query", "actress_sync_tasks", "", 0, false},
		{"duplicate request job read", "duplicate", "query", "actress_sync_jobs", "", 2, false},
		{"duplicate request task read", "duplicate", "query", "actress_sync_tasks", "", 0, false},
		{"replacement retires prior task", "replace", "update", "actress_sync_tasks", "", 0, true},
		{"replacement updates binding", "replace", "update", "actress_sync_bindings", "", 0, true},
		{"replacement creates new task", "replace", "create", "actress_sync_tasks", "", 0, false},
		{"claim write admission", "claim", "raw", "", "UPDATE actress_sync_jobs SET cancelled", 0, false},
		{"claim job read", "claim", "query", "actress_sync_jobs", "", 0, false},
		{"claim task selection", "claim", "query", "actress_sync_tasks", "", 0, false},
		{"claim lease write", "claim", "update", "actress_sync_tasks", "", 0, true},
		{"cancel job write", "cancel", "update", "actress_sync_jobs", "", 0, true},
		{"cancel task write", "cancel", "update", "actress_sync_tasks", "", 0, true},
		{"read durable job", "read", "query", "actress_sync_jobs", "", 0, false},
		{"read durable task receipts", "read", "query", "actress_sync_tasks", "", 0, false},
		{"apply lease CAS write", "apply", "update", "actress_sync_tasks", "", 0, true},
		{"apply task read", "apply", "query", "actress_sync_tasks", "", 0, false},
		{"apply job read", "apply", "query", "actress_sync_jobs", "", 0, false},
		{"apply binding read", "apply", "query", "actress_sync_bindings", "", 0, false},
		{"apply actor read", "apply", "query", "actresses", "", 0, false},
		{"apply provenance read", "apply", "row", "", "FROM actress_import_name_provenance", 0, false},
		{"apply guard read", "apply", "row", "", "FROM actress_sync_name_guards", 0, false},
		{"skipped binding consumption", "expired", "update", "actress_sync_bindings", "", 0, true},
		{"skipped receipt write", "expired", "update", "actress_sync_tasks", "", 2, true},
		{"skipped final receipt read", "expired", "query", "actress_sync_tasks", "", 2, false},
	}
	for _, f := range coreFaults {
		t.Run("core/"+f.name, func(t *testing.T) {
			db := openTestDB(t)
			repo := NewActressRepository(db)
			snap, opts, key := lifecycleSyncEvidence(t)
			actor := lifecycleSyncManaged(t, db, 818, "保存前")
			choices := []ActressSyncChoice{{ActressID: actor.ID, SourceKey: key}}
			review, _ := repo.ReviewOfflineNameSync(t.Context(), choices, snap, opts)
			var job *ActressSyncJob
			var lease *ActressSyncLease
			applyAt := opts.Now
			if f.operation != "review" && f.operation != "submit" {
				job, _ = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "stored-request", *review, snap, opts.Now, ActressSyncQueueLimits{})
			}
			if f.operation == "expired" {
				applyAt = opts.Now.Add(2 * time.Hour)
			}
			if f.operation == "apply" || f.operation == "expired" || f.operation == "cancel" {
				lease, _ = repo.ClaimOfflineNameSync(t.Context(), job.ID, "storage-worker", applyAt, time.Minute)
			}
			before := dbSnapshot(t, db)
			injected, remove := injectSyncStorageFault(t, db, f)
			var res any
			var err error
			switch f.operation {
			case "review":
				res, err = repo.ReviewOfflineNameSync(t.Context(), choices, snap, opts)
			case "submit", "replace":
				res, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "failed-request", *review, snap, opts.Now, ActressSyncQueueLimits{})
			case "duplicate":
				res, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "stored-request", *review, snap, opts.Now, ActressSyncQueueLimits{})
			case "claim":
				res, err = repo.ClaimOfflineNameSync(t.Context(), job.ID, "storage-worker", opts.Now, time.Minute)
			case "cancel":
				err = repo.CancelOfflineNameSync(t.Context(), job.ID)
			case "read":
				res, err = repo.OfflineNameSyncJob(t.Context(), job.ID)
			case "apply", "expired":
				res, err = repo.ApplyOfflineNameSync(t.Context(), *lease, snap, applyAt)
			}
			remove()
			require.ErrorIs(t, err, injected)
			require.Nil(t, res)
			require.Equal(t, before, dbSnapshot(t, db))
		})
	}
}

func TestOfflineNameSyncIntegrityBoundaries(t *testing.T) {
	t.Run("generation exhaustion", func(t *testing.T) {
		for _, target := range []string{"lease", "binding"} {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			syncIntegrityDependents(t, db, review.Proposals[0].ActressID)
			job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "exhaustion", review, snap, now, ActressSyncQueueLimits{})
			if target == "lease" {
				require.NoError(t, db.Model(&ActressSyncTask{}).Where("id = ?", job.Tasks[0].ID).Update("lease_generation", int64(math.MaxInt64)).Error)
			} else {
				require.NoError(t, db.Model(&actressSyncBinding{}).Where("id = ?", job.Tasks[0].BindingID).Update("revision", int64(math.MaxInt64)).Error)
			}
			before := dbSnapshot(t, db)
			if target == "lease" {
				_, err := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
				require.ErrorIs(t, err, ErrActressSyncLease)
			} else {
				_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "exhausted-replacement", review, snap, now, ActressSyncQueueLimits{})
				require.ErrorIs(t, err, ErrActressSyncConflict)
			}
			require.Equal(t, before, dbSnapshot(t, db))
		}
	})
	t.Run("binding revalidation", func(t *testing.T) {
		for _, tc := range []struct {
			name, col string
			val       any
		}{
			{"missing", "", nil}, {"status", "status", "revoked"}, {"revision", "revision", int64(2)},
			{"actor", "actress_id", uint(999999)}, {"source", "source_key", "different-source"},
			{"digest", "snapshot_digest", strings.Repeat("f", 64)}, {"token", "actor_token", strings.Repeat("e", 64)}, {"name", "japanese_name", "別名"},
		} {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			syncIntegrityDependents(t, db, review.Proposals[0].ActressID)
			job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "binding-integrity", review, snap, now, ActressSyncQueueLimits{})
			lease, _ := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
			id := job.Tasks[0].BindingID
			if tc.name == "missing" {
				require.NoError(t, db.Delete(&actressSyncBinding{}, id).Error)
			} else {
				require.NoError(t, db.Model(&actressSyncBinding{}).Where("id = ?", id).Update(tc.col, tc.val).Error)
			}
			before := dbSnapshot(t, db)
			receipt, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
			require.NoError(t, err)
			require.Equal(t, "invalidated", receipt.Status)
			wantReason := "binding_changed"
			if tc.name == "missing" {
				wantReason = "binding_missing"
			}
			require.Equal(t, wantReason, receipt.Reason)
			after := dbSnapshot(t, db)
			omitSnapshotRow(before, "actress_sync_tasks", lease.TaskID)
			omitSnapshotRow(after, "actress_sync_tasks", lease.TaskID)
			if tc.name != "revision" {
				omitSnapshotRow(before, "actress_sync_bindings", id)
				omitSnapshotRow(after, "actress_sync_bindings", id)
			}
			require.Equal(t, before, after)
		}
	})
	t.Run("evidence mismatch and bounds", func(t *testing.T) {
		db, repo, snap, review, now, _ := durableNameFixture(t)
		syncIntegrityDependents(t, db, review.Proposals[0].ActressID)
		job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "evidence-integrity", review, snap, now, ActressSyncQueueLimits{})
		lease, _ := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
		require.NoError(t, db.Model(&ActressSyncTask{}).Where("id = ?", lease.TaskID).Update("after_name", "Not in evidence").Error)
		require.NoError(t, db.Model(&actressSyncBinding{}).Where("id = ?", job.Tasks[0].BindingID).Update("japanese_name", "Not in evidence").Error)
		before := dbSnapshot(t, db)
		_, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
		require.ErrorIs(t, err, ErrActressSyncStale)
		require.Equal(t, before, dbSnapshot(t, db))
		key := review.Proposals[0].SourceKey
		for _, tc := range []struct {
			k   string
			at  time.Time
			age time.Duration
		}{{strings.Repeat("x", 513), now, time.Hour}, {key, time.Time{}, time.Hour}, {key, now, 0}} {
			_, err := syncNameEvidence(snap, tc.k, tc.at, tc.age)
			require.ErrorIs(t, err, ErrActressSyncStale)
		}
	})
	t.Run("oversized tasks and CAS guards", func(t *testing.T) {
		db, repo, snap, review, now, _ := durableNameFixture(t)
		job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "oversized-history", review, snap, now, ActressSyncQueueLimits{})
		tasks := make([]ActressSyncTask, actresssync.MaxSelection)
		for i := range tasks {
			tasks[i] = job.Tasks[0]
			tasks[i].ID, tasks[i].ActressID = 0, uint(10000+i)
		}
		require.NoError(t, db.CreateInBatches(tasks, 50).Error)
		_, err := repo.OfflineNameSyncJob(t.Context(), job.ID)
		require.ErrorIs(t, err, ErrActressSyncConflict)
		require.ErrorIs(t, repo.RecordOfflineNameSyncJobProblem(t.Context(), job.ID, ActressSyncProblemSnapshotMissing, now), ErrActressSyncConflict)

		db2, repo2, snap2, review2, now2, _ := durableNameFixture(t)
		job2, _ := repo2.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "claim-cas", review2, snap2, now2, ActressSyncQueueLimits{})
		ignoreTrigger(t, db2, "test_ignore_lease", "BEFORE UPDATE OF lease_generation", "actress_sync_tasks")
		_, err = repo2.ClaimOfflineNameSync(t.Context(), job2.ID, "worker", now2, time.Minute)
		require.ErrorIs(t, err, ErrActressSyncLease)
		mustExec(t, db2, "DROP TRIGGER test_ignore_lease")
		lease, err := repo2.ClaimOfflineNameSync(t.Context(), job2.ID, "worker", now2, time.Minute)
		require.NoError(t, err)
		err = db2.Transaction(func(tx *gorm.DB) error {
			return finishOfflineNameTaskTx(tx, job2.Tasks[0], *lease, "applied", "", "consumed", now2)
		})
		require.ErrorIs(t, err, ErrActressSyncLease)
	})
	t.Run("unavailable identity and snapshot mismatch", func(t *testing.T) {
		for _, missing := range []bool{false, true} {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			syncIntegrityDependents(t, db, review.Proposals[0].ActressID)
			job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "unavailable", review, snap, now, ActressSyncQueueLimits{})
			lease, _ := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
			if missing {
				require.NoError(t, db.Model(&ActressSyncTask{}).Where("id = ?", lease.TaskID).Update("actress_id", 999999).Error)
				require.NoError(t, db.Model(&actressSyncBinding{}).Where("id = ?", job.Tasks[0].BindingID).Update("actress_id", 999999).Error)
			} else {
				mustExec(t, db, "INSERT INTO actress_sync_name_guards (actress_id, protected) VALUES (?, 1) ON CONFLICT(actress_id) DO UPDATE SET protected = 1", review.Proposals[0].ActressID)
			}
			receipt, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
			require.NoError(t, err)
			require.Equal(t, "invalidated", receipt.Status)
			require.Equal(t, "identity_unavailable", receipt.Reason)
		}
		_, repo, _, review, now, _ := durableNameFixture(t)
		other, _, _ := previewFixture(t)
		for _, s := range []*actresscache.Snapshot{nil, other} {
			_, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "snapshot-mismatch", review, s, now, ActressSyncQueueLimits{})
			require.ErrorIs(t, err, ErrActressSyncStale)
		}
	})
	t.Run("cancellation after writes and postconditions", func(t *testing.T) {
		for _, stage := range []string{"submit", "claim", "finish"} {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			var job *ActressSyncJob
			var lease *ActressSyncLease
			if stage != "submit" {
				job, _ = repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "cancel-writes", review, snap, now, ActressSyncQueueLimits{})
			}
			if stage == "finish" {
				lease, _ = repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
			}
			before := dbSnapshot(t, db)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			op := "update"
			if stage == "submit" {
				op = "create"
			}
			rem := registerTableCallbackAt(t, db, op, "actress_sync_tasks", true, func(tx *gorm.DB) {
				if tx.Error == nil && tx.RowsAffected == 1 && (stage != "finish" || strings.Contains(tx.Statement.SQL.String(), "finished_at")) {
					cancel()
				}
			})
			var err error
			switch stage {
			case "submit":
				_, err = repo.SubmitConfirmedOfflineNameSyncWithLimits(ctx, "cancel-writes", review, snap, now, ActressSyncQueueLimits{})
			case "claim":
				_, err = repo.ClaimOfflineNameSync(ctx, job.ID, "worker", now, time.Minute)
			case "finish":
				_, err = repo.ApplyOfflineNameSync(ctx, *lease, snap, now)
			}
			rem()
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, before, dbSnapshot(t, db))
		}
		for _, stage := range []string{"changed identity", "missing protection write", "final identity read"} {
			db, repo, snap, review, now, _ := durableNameFixture(t)
			actorID := review.Proposals[0].ActressID
			syncIntegrityDependents(t, db, actorID)
			job, _ := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "canonical-postcondition", review, snap, now, ActressSyncQueueLimits{})
			lease, _ := repo.ClaimOfflineNameSync(t.Context(), job.ID, "worker", now, time.Minute)
			before := dbSnapshot(t, db)
			switch stage {
			case "changed identity":
				actor, _ := repo.FindByID(t.Context(), actorID)
				actor.DMMID++
				require.ErrorIs(t, db.Transaction(func(tx *gorm.DB) error { return applyConfirmedJapaneseNameTx(tx, actor, "新名") }), ErrActressSyncProtected)
			case "missing protection write":
				ignoreTrigger(t, db, "test_ignore_protection", "BEFORE UPDATE OF protected", "actress_sync_name_guards")
				_, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
				require.ErrorContains(t, err, "sync name protection state disappeared")
			case "final identity read":
				reconciled := false
				r1 := registerTableCallbackAt(t, db, "raw", "", true, func(tx *gorm.DB) {
					if tx.Error == nil && strings.HasPrefix(tx.Statement.SQL.String(), "UPDATE actress_quarantine_state SET consumed_revision") {
						reconciled = true
					}
				})
				r2 := registerTableCallback(t, db, "query", "actresses", func(tx *gorm.DB) {
					if reconciled {
						_ = tx.AddError(gorm.ErrInvalidDB)
					}
				})
				_, err := repo.ApplyOfflineNameSync(t.Context(), *lease, snap, now)
				r1()
				r2()
				require.ErrorIs(t, err, gorm.ErrInvalidDB)
			}
			require.Equal(t, before, dbSnapshot(t, db))
		}
	})
}
