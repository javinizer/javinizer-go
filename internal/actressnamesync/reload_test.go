package actressnamesync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/javinizer/javinizer-go/internal/actressmetadata"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/stretchr/testify/require"
)

func TestReloadChangesGenerationRequiresNewReview(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	before, err := f.repo.FindByID(t.Context(), f.actor.ID)
	require.NoError(t, err)
	databaseBefore := reloadDatabaseState(t, f.db)
	old := f.review(t, s)
	page, err := s.SourcesAt(t.Context(), "", 0, 1, old.ArtifactDigest)
	require.NoError(t, err)
	next := f.publish(t, "更新名")
	info, err := s.Reload(t.Context())
	require.NoError(t, err)
	require.Equal(t, next.Digest(), info.ArtifactDigest)
	require.Equal(t, s.opts, s.generation.options)
	require.True(t, info.RestartRequiredForConfigChanges)
	_, err = s.Confirm(t.Context(), fixturePrincipal, old.ReviewID, true)
	require.ErrorIs(t, err, ErrReviewExpired)
	_, err = s.SourcesAt(t.Context(), "", *page.NextOffset, 1, old.ArtifactDigest)
	require.ErrorIs(t, err, ErrStaleGeneration)
	_, err = s.ReviewAt(t.Context(), fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}}, old.ArtifactDigest)
	require.ErrorIs(t, err, ErrStaleGeneration)
	fresh := f.review(t, s)
	require.Equal(t, next.Digest(), fresh.ArtifactDigest)
	require.Equal(t, "更新名", fresh.Proposals[0].AfterName)
	require.Equal(t, f.now, fresh.Proposals[0].Source.ObservedAt)
	after, err := f.repo.FindByID(t.Context(), f.actor.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, databaseBefore, reloadDatabaseState(t, f.db))
	requireServiceCounts(t, f.db, 0, 0)
	job, err := s.Confirm(t.Context(), fixturePrincipal, fresh.ReviewID, true)
	require.NoError(t, err)
	require.Equal(t, next.Digest(), job.SnapshotDigest)
}

func TestReloadSameDigestPreservesReviewAndGeneration(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	old := s.generation
	review := f.review(t, s)
	for range 12 {
		info, err := s.Reload(t.Context())
		require.NoError(t, err)
		require.Equal(t, f.snapshot.Digest(), info.ArtifactDigest)
		require.Same(t, old, s.generation)
		require.Equal(t, s.opts, s.generation.options)
		require.Equal(t, int64(s.generation.options.MaxAge.Seconds()), info.MaxAgeSeconds)
		require.Len(t, s.tickets, 1)
		require.Empty(t, s.reload)
	}
	_, err := s.Confirm(t.Context(), fixturePrincipal, review.ReviewID, true)
	require.NoError(t, err)
}

func TestReloadLostResponseReturnsOriginalReceiptAndWorkerUsesOldArtifact(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	review, job := f.confirm(t, s)
	next := f.publish(t, "更新名")
	_, err := s.Reload(t.Context())
	require.NoError(t, err)
	replay, err := s.Confirm(t.Context(), fixturePrincipal, review.ReviewID, true)
	require.NoError(t, err)
	require.Equal(t, job, replay)
	require.NotEqual(t, next.Digest(), replay.SnapshotDigest)
	s.workPass(t.Context(), "", nil)
	actor, err := f.repo.FindByID(t.Context(), f.actor.ID)
	require.NoError(t, err)
	require.Equal(t, "新名", actor.JapaneseName)
	requireServiceCounts(t, f.db, 1, 1)
}

func TestReloadConcurrentReviewCannotResurrectOldTicket(t *testing.T) {
	f := newServiceFixture(t)
	repo := &blockedReviewRepository{Repository: f.repo, entered: make(chan struct{}, 1), release: make(chan struct{})}
	s, cancel := f.service(t, repo)
	s.initialize()
	result := make(chan error, 1)
	go func() {
		_, err := s.Review(t.Context(), fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}})
		result <- err
	}()
	t.Cleanup(cancel)
	awaitServiceSignal(t, repo.entered)
	f.publish(t, "更新名")
	_, err := s.Reload(t.Context())
	require.NoError(t, err)
	close(repo.release)
	require.ErrorIs(t, awaitServiceSignal(t, result), ErrStaleGeneration)
	require.Empty(t, s.tickets)
	requireServiceCounts(t, f.db, 0, 0)
}

func TestReloadConcurrentDiscoveryNeverMixesSnapshotAndIndex(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	manifestA, err := os.ReadFile(filepath.Join(f.directory, "current.json"))
	require.NoError(t, err)
	b := f.publish(t, "更新名")
	manifestB, err := os.ReadFile(filepath.Join(f.directory, "current.json"))
	require.NoError(t, err)
	names := map[string]string{f.snapshot.Digest(): "新名", b.Digest(): "更新名"}
	stop := make(chan struct{})
	results := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				results <- nil
				return
			default:
			}
			page, err := s.Sources(t.Context(), "r18-only-900", 0, 100)
			if err != nil {
				results <- err
				return
			}
			if len(page.Items) != 1 || page.Items[0].JapaneseName != names[page.ArtifactDigest] {
				results <- ErrStaleGeneration
				return
			}
		}
	}()
	for i := range 20 {
		manifest := manifestA
		if i%2 == 0 {
			manifest = manifestB
		}
		require.NoError(t, os.WriteFile(filepath.Join(f.directory, "current.json"), manifest, 0600))
		_, err := s.Reload(t.Context())
		require.NoError(t, err)
	}
	close(stop)
	require.NoError(t, awaitServiceSignal(t, results))
	require.Empty(t, s.readSlots)
	require.Empty(t, s.reload)
}

func TestReloadAlreadyLeasedJobRetainsOriginalSnapshot(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	_, job := f.confirm(t, s)
	pinned, err := s.snapshotForJob(t.Context(), job.SnapshotDigest, nil)
	require.NoError(t, err)
	lease, err := f.repo.ClaimOfflineNameSync(t.Context(), job.ID, "reload-fixture-worker", f.now, workerLease)
	require.NoError(t, err)
	f.publish(t, "更新名")
	_, err = s.Reload(t.Context())
	require.NoError(t, err)
	_, err = f.repo.ApplyOfflineNameSync(t.Context(), *lease, pinned, f.now)
	require.NoError(t, err)
	actor, err := f.repo.FindByID(t.Context(), f.actor.ID)
	require.NoError(t, err)
	require.Equal(t, "新名", actor.JapaneseName)
}

func TestReloadCancellationWhileWaitingForStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newServiceFixture(t)
		s, _ := f.service(t, f.repo)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := s.Reload(ctx); result <- err }()
		synctest.Wait()
		require.Len(t, s.reload, 1)
		cancel()
		require.ErrorIs(t, awaitServiceSignal(t, result), context.Canceled)
		require.Empty(t, s.reload)
		require.Nil(t, s.generation)
		require.Equal(t, "reload_cancelled", s.info.ReloadProblemCode)
		requireServiceCounts(t, f.db, 0, 0)
	})
}

func TestReloadCancellationWhileWaitingForConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newServiceFixture(t)
		s, _ := f.service(t, f.repo)
		s.initialize()
		old := s.generation
		review := f.review(t, s)
		f.publish(t, "更新名")
		s.confirm <- struct{}{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := s.Reload(ctx); result <- err }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, awaitServiceSignal(t, result), context.Canceled)
		<-s.confirm
		require.Same(t, old, s.generation)
		require.Contains(t, s.tickets, review.ReviewID)
		require.Empty(t, s.reload)
		require.Equal(t, "reload_cancelled", s.info.ReloadProblemCode)
		requireServiceCounts(t, f.db, 0, 0)
	})
}

func TestReloadCancellationAfterConfirmationAdmissionBeforePublication(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	old := s.generation
	review := f.review(t, s)
	f.publish(t, "更新名")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		go func() { _, err := s.Reload(ctx); result <- err }()
		awaitServiceSignal(t, s.confirm)
		s.confirm <- struct{}{}
		cancel()
	}()
	require.ErrorIs(t, awaitServiceSignal(t, result), context.Canceled)
	require.Same(t, old, s.generation)
	require.Contains(t, s.tickets, review.ReviewID)
	require.Empty(t, s.reload)
	require.Empty(t, s.confirm)
	require.Equal(t, "reload_cancelled", s.info.ReloadProblemCode)
	requireServiceCounts(t, f.db, 0, 0)
}

func TestReloadFailurePreservesUsableGenerationAndTickets(t *testing.T) {
	for _, mode := range []string{"corrupt", "recovery", "oversized", "cancelled", "busy"} {
		f := newServiceFixture(t)
		s, _ := f.init(t, f.repo)
		old, ctx := s.generation, t.Context()
		switch mode {
		case "corrupt":
			require.NoError(t, os.WriteFile(filepath.Join(f.directory, "current.json"), []byte("broken"), 0600))
		case "recovery":
			f.publish(t, "更新名")
			require.NoError(t, os.WriteFile(filepath.Join(f.directory, "current.json"), []byte("broken"), 0600))
		case "oversized":
			require.NoError(t, os.Truncate(filepath.Join(f.directory, "current.json"), 16<<20))
		case "cancelled":
			c, cancel := context.WithCancel(ctx)
			cancel()
			ctx = c
		case "busy":
			s.reload <- struct{}{}
			defer func() { <-s.reload }()
		}
		require.Error(t, errOf(s.Reload(ctx)))
		require.Same(t, old, s.generation)
	}
}

func TestReloadDisabledHasNoArtifactOrConsentSideEffects(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo, Options{})
	require.ErrorIs(t, errOf(s.Reload(t.Context())), ErrDisabled)
}

func TestReloadAdmittedCancellationCannotPublishAcrossConfirmationGate(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo)
	f.publish(t, "更新名")
	s.confirm <- struct{}{}
	defer func() { <-s.confirm }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := s.Reload(ctx); done <- e }()
	awaitServiceSignal(t, s.reload)
	s.reload <- struct{}{}
	cancel()
	require.ErrorIs(t, awaitServiceSignal(t, done), context.Canceled)
}

func TestReloadGenerationReadBoundsAndPreconditionValidation(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo)
	for range cap(s.readSlots) {
		s.readSlots <- struct{}{}
	}
	require.ErrorIs(t, errOf(s.SourcesAt(t.Context(), "", 0, 1, f.snapshot.Digest())), ErrReviewCapacity)
	for range cap(s.readSlots) {
		<-s.readSlots
	}
	ch := []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}}
	for _, d := range []string{"x", "../current.json", string(make([]byte, 64))} {
		require.ErrorIs(t, errOf(s.SourcesAt(t.Context(), "", 0, 1, d)), ErrInvalid)
		require.ErrorIs(t, errOf(s.ReviewAt(t.Context(), fixturePrincipal, ch, d)), ErrInvalid)
	}
}

func TestReloadReviewRejectsMissingSourceAndInconsistentBundle(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo)
	require.ErrorIs(t, errOf(s.Review(t.Context(), fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: "missing"}})), ErrInvalid)
	bad := *s.generation
	bad.provider = must(actressmetadata.NewSnapshotProvider(f.publish(t, "更新名"), "r18dev"))(t)
	s.generation = &bad
	require.ErrorIs(t, errOf(s.Review(t.Context(), fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}})), ErrUnavailable)
}

func TestReloadReviewCancellationAfterAdmissionReleasesAuthority(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		go func() {
			_, e := s.Review(ctx, fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}})
			done <- e
		}()
		awaitServiceSignal(t, s.reviewSlots)
		s.reviewSlots <- struct{}{}
		cancel()
	}()
	require.ErrorIs(t, awaitServiceSignal(t, done), context.Canceled)
}

func TestReloadConfirmationRejectsStaleHeldTicket(t *testing.T) {
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo)
	rv := f.review(t, s)
	f.publish(t, "更新名")
	s.generation = must(s.loadGeneration(t.Context()))(t)
	require.ErrorIs(t, errOf(s.Confirm(t.Context(), fixturePrincipal, rv.ReviewID, true)), ErrStaleGeneration)
}

func TestReloadStartupWaitCancellationAndStoppingReleaseAdmission(t *testing.T) {
	f := newServiceFixture(t)
	s, cancel := f.service(t, f.repo)
	ctx, rc := context.WithCancel(t.Context())
	rc()
	require.ErrorIs(t, errOf(s.Reload(ctx)), context.Canceled)
	s.initialize()
	cancel()
	require.ErrorIs(t, errOf(s.Reload(t.Context())), ErrStopping)
}

func reloadDatabaseState(t *testing.T, db *database.DB) map[string][]map[string]interface{} {
	t.Helper()
	var names []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name").Scan(&names).Error)
	res := make(map[string][]map[string]interface{}, len(names))
	for _, n := range names {
		var rows []map[string]interface{}
		require.NoError(t, db.Table(n).Order("rowid").Find(&rows).Error)
		res[n] = rows
	}
	return res
}
