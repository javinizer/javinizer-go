package actressnamesync

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const reloadLeaseHelperPath = "JAVINIZER_TEST_RELOAD_LEASE_PATH"
const reloadLeaseHelperTimeoutSeconds = 30

func TestReloadCancellationDuringNativeArtifactRead(t *testing.T) {
	if path := os.Getenv(reloadLeaseHelperPath); path != "" {
		holdReloadArtifactLease(t, path)
		return
	}

	f := newServiceFixture(t)
	s, _ := f.service(t, f.repo)
	s.initialize()
	old := s.generation
	review := f.review(t, s)
	ticket := s.tickets[review.ReviewID]
	before := reloadDatabaseState(t, f.db)
	next := f.publish(t, "更新名")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var reloadFinished chan struct{}
	t.Cleanup(func() {
		cancel()
		if reloadFinished != nil {
			awaitServiceSignal(t, reloadFinished)
		}
	})
	events, releaseLease := startNativeArtifactReadLease(t, filepath.Join(f.directory, next.Digest()+".ndjson"))
	type reloadResult struct {
		info SourceInfo
		err  error
	}
	result := make(chan reloadResult, 1)
	reloadFinished = make(chan struct{})
	go func() {
		defer close(reloadFinished)
		info, err := s.Reload(ctx)
		result <- reloadResult{info, err}
	}()

	require.Equal(t, "reader blocked", awaitServiceSignal(t, events))
	cancel()
	releaseLease()
	got := awaitServiceSignal(t, result)
	require.ErrorIs(t, got.err, context.Canceled)
	require.Equal(t, "reload_cancelled", got.info.ReloadProblemCode)
	require.Equal(t, old.snapshot.Digest(), got.info.ArtifactDigest)
	require.Same(t, old, s.generation)
	require.Equal(t, ticket, s.tickets[review.ReviewID])
	require.Empty(t, s.reload)
	require.Empty(t, s.confirm)
	page, err := s.SourcesAt(t.Context(), "", 0, 100, review.ArtifactDigest)
	require.NoError(t, err)
	require.Equal(t, review.ArtifactDigest, page.ArtifactDigest)
	require.Equal(t, before, reloadDatabaseState(t, f.db))
	requireServiceCounts(t, f.db, 0, 0)

	info, err := s.Reload(t.Context())
	require.NoError(t, err)
	require.Equal(t, next.Digest(), info.ArtifactDigest)
	require.Empty(t, info.ReloadProblemCode)
	_, err = s.Confirm(t.Context(), fixturePrincipal, review.ReviewID, true)
	require.ErrorIs(t, err, ErrReviewExpired)
	fresh := f.review(t, s)
	require.Equal(t, next.Digest(), fresh.ArtifactDigest)
	require.Equal(t, "更新名", fresh.Proposals[0].AfterName)
	require.Equal(t, before, reloadDatabaseState(t, f.db))
	requireServiceCounts(t, f.db, 0, 0)
}

func startNativeArtifactReadLease(t *testing.T, path string) (<-chan string, func()) {
	t.Helper()
	executable, err := os.Executable()
	require.NoError(t, err)
	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestReloadCancellationDuringNativeArtifactRead$", fmt.Sprintf("-test.timeout=%ds", reloadLeaseHelperTimeoutSeconds))
	command.Env = append(os.Environ(), reloadLeaseHelperPath+"="+path)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.StdoutPipe()
	require.NoError(t, err)
	release, err := command.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, command.Start())
	finished := make(chan struct{})
	var commandErr error
	var helperOutput bytes.Buffer
	events := make(chan string, 2)
	go func() {
		defer close(finished)
		defer close(events)
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			fmt.Fprintln(&helperOutput, scanner.Text())
			if event := scanner.Text(); event == "leased" || event == "reader blocked" {
				events <- event
			}
		}
		commandErr = command.Wait()
		if err := scanner.Err(); err != nil {
			commandErr = errors.Join(commandErr, fmt.Errorf("read lease helper output: %w", err))
		}
	}()
	t.Cleanup(func() {
		_ = release.Close()
		select {
		case <-finished:
		default:
			_ = command.Process.Kill()
			awaitServiceSignal(t, finished)
		}
		if t.Failed() {
			t.Logf("lease helper: %v\n%s%s", commandErr, helperOutput.String(), stderr.String())
		}
	})
	require.Equal(t, "leased", awaitServiceSignal(t, events))
	return events, func() {
		t.Helper()
		_, err := fmt.Fprintln(release, "release")
		require.NoError(t, err)
		awaitServiceSignal(t, finished)
		require.NoError(t, commandErr, stderr.String())
	}
}

func holdReloadArtifactLease(t *testing.T, path string) {
	t.Helper()
	breakTime, err := os.ReadFile("/proc/sys/fs/lease-break-time")
	require.NoError(t, err, "unsupported environment: cannot verify the Linux lease-break timeout")
	breakSeconds, err := strconv.Atoi(strings.TrimSpace(string(breakTime)))
	require.NoError(t, err, "unsupported environment: invalid Linux lease-break timeout")
	require.Greater(t, breakSeconds, reloadLeaseHelperTimeoutSeconds,
		"unsupported environment: Linux lease-break timeout must exceed the helper lifetime; host settings are never changed")
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer file.Close()
	notifications := make(chan os.Signal, 1)
	signal.Notify(notifications, unix.SIGIO)
	defer signal.Stop(notifications)
	_, err = unix.FcntlInt(file.Fd(), unix.F_SETOWN, os.Getpid())
	require.NoError(t, err)
	_, err = unix.FcntlInt(file.Fd(), unix.F_SETLEASE, unix.F_WRLCK)

	require.NoError(t, err, "native artifact-read cancellation requires Linux file leases")
	fmt.Println("leased")
	awaitServiceSignal(t, notifications)
	lease, err := unix.FcntlInt(file.Fd(), unix.F_GETLEASE, 0)
	require.NoError(t, err)
	require.Equal(t, unix.F_RDLCK, lease, "the pending read-open must have requested a lease downgrade")
	fmt.Println("reader blocked")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "release\n", line)
	_, err = unix.FcntlInt(file.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
	require.NoError(t, err)
}

type historicalReadShutdownRepository struct {
	Repository
	claims, problems int
}

func (r *historicalReadShutdownRepository) ClaimOfflineNameSync(ctx context.Context, jobID, owner string, now time.Time, duration time.Duration) (*database.ActressSyncLease, error) {
	r.claims++
	return r.Repository.ClaimOfflineNameSync(ctx, jobID, owner, now, duration)
}

func (r *historicalReadShutdownRepository) RecordOfflineNameSyncJobProblem(ctx context.Context, jobID, code string, now time.Time) error {
	r.problems++
	return r.Repository.RecordOfflineNameSyncJobProblem(ctx, jobID, code, now)
}

func TestWorkerShutdownDuringHistoricalArtifactReadPreservesPendingJob(t *testing.T) {
	f := newServiceFixture(t)
	admission, _ := f.service(t, f.repo)
	admission.initialize()
	_, job := f.confirm(t, admission)
	oldPath := filepath.Join(f.directory, f.snapshot.Digest()+".ndjson")
	next := f.publish(t, "更新名")
	manifestBefore, err := os.ReadFile(filepath.Join(f.directory, "current.json"))
	require.NoError(t, err)
	before := reloadDatabaseState(t, f.db)
	actorBefore, err := f.repo.FindByID(t.Context(), f.actor.ID)
	require.NoError(t, err)

	shutdownRepo := &historicalReadShutdownRepository{Repository: f.repo}
	worker, cancel := f.service(t, shutdownRepo)
	var workerDone chan struct{}
	t.Cleanup(func() {
		cancel()
		if workerDone != nil {
			awaitServiceSignal(t, workerDone)
		}
	})
	events, releaseLease := startNativeArtifactReadLease(t, oldPath)
	workerDone = make(chan struct{})
	go func() { worker.Run(); close(workerDone) }()
	awaitServiceSignal(t, worker.Ready())
	info, err := worker.Info(t.Context())
	require.NoError(t, err)
	require.Equal(t, next.Digest(), info.ArtifactDigest)
	require.Equal(t, "reader blocked", awaitServiceSignal(t, events))
	cancel()
	releaseLease()
	awaitServiceSignal(t, workerDone)

	require.True(t, shutdownRepo.claims == 0 && shutdownRepo.problems == 0)
	require.Equal(t, before, reloadDatabaseState(t, f.db))
	pending, err := f.repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.True(t, !pending.Cancelled && len(pending.Tasks) == 1 && pending.Tasks[0].Status == "pending" && pending.Tasks[0].LeaseGeneration == 0 && pending.Tasks[0].ProblemAttempts == 0 && pending.Tasks[0].ProblemCode == "")

	f.reopen(t)
	observer := &observedApplyRepository{Repository: f.repo, applied: make(chan applyResult, 1)}
	restarted, stopContext := f.service(t, observer)
	stop := startService(t, restarted, stopContext)
	applied := awaitServiceSignal(t, observer.applied)
	require.True(t, applied.err == nil && applied.task != nil && applied.task.Status == "applied")
	stop()
	durable, err := f.repo.OfflineNameSyncJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Len(t, durable.Tasks, 1)
	task := durable.Tasks[0]
	require.Equal(t, []any{"applied", f.snapshot.Digest(), "旧名", "新名", int64(1), "", 0}, []any{task.Status, task.SnapshotDigest, task.BeforeName, task.AfterName, task.LeaseGeneration, task.ProblemCode, task.ProblemAttempts})
	actorAfter, err := f.repo.FindByID(t.Context(), f.actor.ID)
	require.NoError(t, err)
	require.Equal(t, actorBefore.ID, actorAfter.ID)
	require.Equal(t, actorBefore.DMMID, actorAfter.DMMID)
	require.Equal(t, actorBefore.FirstName, actorAfter.FirstName)
	require.Equal(t, actorBefore.LastName, actorAfter.LastName)
	require.Equal(t, actorBefore.Aliases, actorAfter.Aliases)
	require.Equal(t, actorBefore.ThumbURL, actorAfter.ThumbURL)
	require.Equal(t, "新名", actorAfter.JapaneseName)
	requireServiceCounts(t, f.db, 1, 1)
	manifestAfter, err := os.ReadFile(filepath.Join(f.directory, "current.json"))
	require.NoError(t, err)
	require.Equal(t, manifestBefore, manifestAfter)
	artifactAfter, err := os.ReadFile(oldPath)
	require.NoError(t, err)
	require.Equal(t, f.snapshot.Bytes(), artifactAfter)
}
