package organizer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func forceCasePosture(t *testing.T, sensitive bool) {
	t.Helper()
	prev := fsutil.CaseSensitiveProbe
	fsutil.CaseSensitiveProbe = func(string) (bool, error) { return sensitive, nil }
	fsutil.ResetCaseSensitivityCache()
	t.Cleanup(func() {
		fsutil.CaseSensitiveProbe = prev
		fsutil.ResetCaseSensitivityCache()
	})
}

func dupPlanFor(src, target string) *OrganizePlan {
	return &OrganizePlan{SourcePath: src, TargetPath: target, WillMove: true}
}

func settleClaim(tracker *DuplicateTracker, src, target string) {
	tracker.settle(dupPlanFor(src, target))
}

func waitForWaiter(t *testing.T, tracker *DuplicateTracker, target, src string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		tracker.mu.Lock()
		entry, ok := tracker.claims[tracker.keyLocked(target)]
		found := false
		if ok && !entry.settled {
			for _, w := range entry.waiters {
				if w == src {
					found = true
					break
				}
			}
		}
		tracker.mu.Unlock()
		if found {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiter %s never registered on %s", src, target)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDuplicateTracker_Grouping(t *testing.T) {

	t.Run("concurrent observations are race-free and total", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		var wg sync.WaitGroup
		var mu sync.Mutex
		claimsPerKey := map[string]int{}
		for i := 0; i < 64; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				key := fmt.Sprintf("/dest/lib/movie-%d.mkv", i%8)
				plan := dupPlanFor(fmt.Sprintf("/in/src-%d.mkv", i), key)
				_, dup := tracker.observe(context.Background(), plan)
				if !dup {
					mu.Lock()
					claimsPerKey[key]++
					mu.Unlock()
					tracker.settle(plan)
				}
			}(i)
		}
		wg.Wait()
		for key, claims := range claimsPerKey {
			assert.Equal(t, 1, claims, "%s must have exactly one winning claim", key)
		}
	})
}

func TestApplyDuplicatePreflight(t *testing.T) {
	forceCasePosture(t, true)
	tracker := NewDuplicateTracker(false)
	tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", "/dest/lib/x.mkv"))
	settleClaim(tracker, "/in/A.mkv", "/dest/lib/x.mkv")

	t.Run("unauthorized duplicate joins plan conflicts", func(t *testing.T) {
		plan := dupPlanFor("/in/B.mkv", "/dest/lib/x.mkv")
		warnings, skip := applyDuplicatePreflight(context.Background(), plan, tracker, false)
		assert.Nil(t, warnings)
		assert.False(t, skip)
		require.Len(t, plan.Conflicts, 1)
		assert.Equal(t, ConflictDuplicate, plan.Conflicts[0].Kind)
		assert.Equal(t, "/dest/lib/x.mkv", plan.Conflicts[0].Path)
		assert.Equal(t, "duplicate", plan.Conflicts[0].kindName())
	})

}

func dupBatchFixture(t *testing.T) (*Organizer, afero.Fs) {
	t.Helper()
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	require.NoError(t, fs.MkdirAll("/in", 0755))
	require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("a-bytes"), 0644))
	require.NoError(t, afero.WriteFile(fs, "/in/B.mkv", []byte("b-bytes"), 0644))
	return org, fs
}

func dupBatchCmd(match models.FileMatchInfo, tracker *DuplicateTracker, force, dryRun bool) OrganizeCmd {
	return OrganizeCmd{
		Match:            match,
		Movie:            &models.Movie{ID: "ABC-123"},
		DestDir:          "/dest",
		MoveFiles:        true,
		ForceUpdate:      force,
		DryRun:           dryRun,
		DuplicateTracker: tracker,
	}
}

func TestOrganize_DryRunAuthorizedDuplicate_WarnsPersistably(t *testing.T) {
	forceCasePosture(t, true)
	org, _ := dupBatchFixture(t)
	tracker := NewDuplicateTracker(true)

	cmdA := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, true, true)
	resultA, err := org.Organize(context.Background(), cmdA)
	require.NoError(t, err)
	require.False(t, resultA.DuplicateSkipped, "the primed winner is never the skip — dry-run counts reuse live arithmetic")

	cmdB := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, true, true)
	resultB, err := org.Organize(context.Background(), cmdB)
	require.NoError(t, err, "authorized duplicates warn, never block")
	require.Len(t, resultB.Warnings, 1)
	assert.Contains(t, resultB.Warnings[0], "duplicate destination within batch")
	assert.Contains(t, resultB.Warnings[0], "/in/A.mkv")
	assert.True(t, resultB.DuplicateSkipped, "dry-run authorized skip carries the no-op marker exactly like the live leg")
	assert.False(t, resultB.Moved)
	assert.True(t, resultB.ShouldGenerateMetadata, "the skip keeps the live leg's metadata marker")
}

func TestDuplicateTracker_PrimingDeterministicOwnership(t *testing.T) {
	for _, order := range [][]string{
		{"/in/A.mkv", "/in/B.mkv", "/in/C.mkv"},
		{"/in/C.mkv", "/in/B.mkv", "/in/A.mkv"},
		{"/in/B.mkv", "/in/C.mkv", "/in/A.mkv"},
	} {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		type outcome struct {
			src   string
			prior duplicateClaim
			dup   bool
		}
		outcomes := make(chan outcome, 3)
		var wg sync.WaitGroup
		for _, src := range order {
			wg.Add(1)
			go func(src string) {
				defer wg.Done()
				prior, dup := tracker.observe(context.Background(), dupPlanFor(src, "/dest/lib/x.mkv"))
				outcomes <- outcome{src: src, prior: prior, dup: dup}
			}(src)
		}
		got := make(map[string]outcome, 3)
		for len(got) < 3 {
			o := <-outcomes
			got[o.src] = o
			if o.src == "/in/A.mkv" {
				settleClaim(tracker, "/in/A.mkv", "/dest/lib/x.mkv")
			}
		}
		wg.Wait()
		for src, o := range got {
			if src == "/in/A.mkv" {
				assert.False(t, o.dup, "the sorted-first item wins even when it observes last (order %v)", order)
			} else {
				require.True(t, o.dup, "primed losers see the winner even when they observe first (order %v)", order)
				assert.Equal(t, "/in/A.mkv", o.prior.source)
			}
		}
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv#retry", "/dest/lib/x.mkv"))
		require.True(t, dup)
		assert.Equal(t, "/in/A.mkv", prior.source)
	}

	t.Run("forced out-of-order concurrent observes keep the primed winner", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		type outcome struct {
			src   string
			prior duplicateClaim
			dup   bool
		}
		gates := map[string]chan struct{}{}
		results := make(chan outcome, 3)
		for _, src := range []string{"/in/A.mkv", "/in/B.mkv", "/in/C.mkv"} {
			gates[src] = make(chan struct{})
		}
		var wg sync.WaitGroup
		for _, src := range []string{"/in/A.mkv", "/in/B.mkv", "/in/C.mkv"} {
			wg.Add(1)
			go func(src string) {
				defer wg.Done()
				<-gates[src]
				prior, dup := tracker.observe(context.Background(), dupPlanFor(src, "/dest/lib/x.mkv"))
				results <- outcome{src: src, prior: prior, dup: dup}
			}(src)
		}
		for _, src := range []string{"/in/C.mkv", "/in/B.mkv", "/in/A.mkv"} {
			close(gates[src])
		}
		bySrc := map[string]outcome{}
		for len(bySrc) < 3 {
			o := <-results
			bySrc[o.src] = o
			if o.src == "/in/A.mkv" {
				settleClaim(tracker, "/in/A.mkv", "/dest/lib/x.mkv")
			}
		}
		wg.Wait()
		close(results)
		assert.False(t, bySrc["/in/A.mkv"].dup, "the primed winner never conflicts")
		require.True(t, bySrc["/in/B.mkv"].dup)
		require.True(t, bySrc["/in/C.mkv"].dup)
		assert.Equal(t, "/in/A.mkv", bySrc["/in/B.mkv"].prior.source)
		assert.Equal(t, "/in/A.mkv", bySrc["/in/C.mkv"].prior.source)
	})

	t.Run("a primed run observes exactly one winner per key", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		primings := make([]DuplicatePriming, 0, 64)
		for i := 0; i < 64; i++ {
			primings = append(primings, DuplicatePriming{
				SourcePath: fmt.Sprintf("/in/src-%02d.mkv", i),
				TargetPath: fmt.Sprintf("/dest/lib/movie-%d.mkv", i%8),
				WillMove:   true,
			})
		}
		tracker.PrimeBatch(primings)
		var wg sync.WaitGroup
		var mu sync.Mutex
		winners := map[string][]string{}
		for i := 0; i < 64; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				src := fmt.Sprintf("/in/src-%02d.mkv", i)
				key := fmt.Sprintf("/dest/lib/movie-%d.mkv", i%8)
				plan := dupPlanFor(src, key)
				_, dup := tracker.observe(context.Background(), plan)
				if !dup {
					mu.Lock()
					winners[key] = append(winners[key], src)
					mu.Unlock()
					tracker.settle(plan)
				}
			}(i)
		}
		wg.Wait()
		require.Len(t, winners, 8)
		for key, srcs := range winners {
			require.Len(t, srcs, 1, "%s must have exactly one winner", key)
			d := int(key[len("/dest/lib/movie-")] - '0')
			assert.Equal(t, fmt.Sprintf("/in/src-%02d.mkv", d), srcs[0], "the sorted-first priming owns %s", key)
		}
	})
}

func TestDuplicateTracker_PrimeBatchOncePerRun(t *testing.T) {
	t.Run("second prime batch is ignored", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: "/dest/lib/y.mkv", WillMove: true},
		})
		settleClaim(tracker, "/in/A.mkv", "/dest/lib/x.mkv")
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv", "/dest/lib/x.mkv"))
		require.True(t, dup)
		assert.Equal(t, "/in/A.mkv", prior.source, "the first batch's owner survives the ignored re-prime")
		_, dup = tracker.observe(context.Background(), dupPlanFor("/in/D.mkv", "/dest/lib/y.mkv"))
		assert.False(t, dup, "the ignored batch never registered /dest/lib/y.mkv")
	})

	t.Run("nil tracker tolerates priming", func(t *testing.T) {
		var tracker *DuplicateTracker
		tracker.PrimeBatch([]DuplicatePriming{{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true}})
	})

}

func TestOrganize_ForceUpdatePrimedDuplicate_OnlyWinnerBytesLand(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"

	primedFixture := func(t *testing.T) (*Organizer, afero.Fs, *DuplicateTracker, OrganizeCmd, OrganizeCmd) {
		org, fs := dupBatchFixture(t)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
		})
		cmdA := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, true, false)
		cmdB := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, true, false)
		return org, fs, tracker, cmdA, cmdB
	}
	assertWinnerBytes := func(t *testing.T, fs afero.Fs) {
		content, err := afero.ReadFile(fs, target)
		require.NoError(t, err)
		assert.Equal(t, []byte("a-bytes"), content, "only the sorted-first winner's bytes land")
		loser, err := afero.ReadFile(fs, "/in/B.mkv")
		require.NoError(t, err)
		assert.Equal(t, []byte("b-bytes"), loser, "the primed loser keeps its source untouched")
		_, err = fs.Stat("/in/A.mkv")
		assert.Error(t, err, "the winner actually moved out of its source")
	}

	t.Run("loser observes first", func(t *testing.T) {
		org, fs, tracker, cmdA, cmdB := primedFixture(t)
		type applyOutcome struct {
			res *OrganizeResult
			err error
		}
		bDone := make(chan applyOutcome, 1)
		go func() {
			res, err := org.Organize(context.Background(), cmdB)
			bDone <- applyOutcome{res, err}
		}()
		waitForWaiter(t, tracker, target, "/in/B.mkv")
		resultA, err := org.Organize(context.Background(), cmdA)
		require.NoError(t, err)
		assert.True(t, resultA.Moved)
		outB := <-bDone
		require.NoError(t, outB.err)
		assert.False(t, outB.res.Moved)
		require.Len(t, outB.res.Warnings, 1)
		assert.Contains(t, outB.res.Warnings[0], "already claimed by /in/A.mkv")
		assertWinnerBytes(t, fs)
	})

	t.Run("concurrent", func(t *testing.T) {
		org, fs, _, cmdA, cmdB := primedFixture(t)
		start := make(chan struct{})
		results := make(chan *OrganizeResult, 2)
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, cmd := range []OrganizeCmd{cmdA, cmdB} {
			wg.Add(1)
			go func(cmd OrganizeCmd) {
				defer wg.Done()
				<-start
				res, err := org.Organize(context.Background(), cmd)
				results <- res
				errs <- err
			}(cmd)
		}
		close(start)
		wg.Wait()
		close(results)
		close(errs)
		var resA, resB *OrganizeResult
		for res := range results {
			if res.OriginalPath == "/in/A.mkv" {
				resA = res
			} else {
				resB = res
			}
		}
		for err := range errs {
			require.NoError(t, err)
		}
		assert.True(t, resA.Moved, "the winner moves under any schedule")
		assert.False(t, resB.Moved, "the loser skips under any schedule")
		require.Len(t, resB.Warnings, 1)
		assertWinnerBytes(t, fs)
	})
}

func TestDuplicateTracker_Release(t *testing.T) {

	t.Run("unsettled owner release promotes the sorted-first waiter", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", "/dest/lib/x.mkv"))
		assert.False(t, dup)
		type outcome struct {
			src   string
			prior duplicateClaim
			dup   bool
		}
		results := make(chan outcome, 2)
		for _, src := range []string{"/in/B.mkv", "/in/C.mkv"} {
			go func(src string) {
				prior, dup := tracker.observe(context.Background(), dupPlanFor(src, "/dest/lib/x.mkv"))
				results <- outcome{src: src, prior: prior, dup: dup}
			}(src)
		}
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/B.mkv")
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/C.mkv")

		tracker.release(dupPlanFor("/in/A.mkv", "/dest/lib/x.mkv"))
		promoted := <-results
		assert.Equal(t, "/in/B.mkv", promoted.src, "#241 P2: the sorted-first waiter takes over the freed key")
		assert.False(t, promoted.dup, "the promoted waiter proceeds as owner")

		settleClaim(tracker, "/in/B.mkv", "/dest/lib/x.mkv")
		last := <-results
		assert.Equal(t, "/in/C.mkv", last.src)
		require.True(t, last.dup)
		assert.Equal(t, "/in/B.mkv", last.prior.source)
	})
}

func TestOrganize_PrimedStaleWinnerReleasesClaim(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"

	primedStaleFixture := func(t *testing.T) (*Organizer, afero.Fs, *DuplicateTracker) {
		org, fs := dupBatchFixture(t)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
		})
		require.NoError(t, fs.Remove("/in/A.mkv"), "the winner's source vanishes between priming and apply")
		return org, fs, tracker
	}
	assertExactlyOneVideoFromB := func(t *testing.T, fs afero.Fs) {
		content, err := afero.ReadFile(fs, target)
		require.NoError(t, err)
		assert.Equal(t, []byte("b-bytes"), content, "the valid claimant's bytes reach the destination")
		var videos []string
		require.NoError(t, afero.Walk(fs, "/dest", func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && strings.HasSuffix(path, ".mkv") {
				videos = append(videos, filepath.ToSlash(path))
			}
			return nil
		}))
		assert.Equal(t, []string{target}, videos, "destination ends with exactly one video, from the valid claimant")
	}

	t.Run("force mode: no winner-skip-yet-success inconsistency", func(t *testing.T) {
		org, fs, tracker := primedStaleFixture(t)
		_, err := org.Organize(context.Background(), dupBatchCmd(
			models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, true, false))
		require.Error(t, err, "ForceUpdate skips validation, so the disappeared source fails at execute — and releases")

		resultB, err := org.Organize(context.Background(), dupBatchCmd(
			models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, true, false))
		require.NoError(t, err)
		assert.True(t, resultB.Moved, "the valid claimant actually moves — never a skipped 'success'")
		assert.Empty(t, resultB.Warnings, "the new owner earns success with no duplicate warning")
		assertExactlyOneVideoFromB(t, fs)
	})

	for _, force := range []bool{false, true} {
		name := "normal mode"
		if force {
			name = "force mode"
		}
		t.Run("concurrent "+name+": the blocked waiter promotes and moves after the stale owner fails", func(t *testing.T) {
			org, fs, tracker := primedStaleFixture(t)
			type applyOutcome struct {
				res *OrganizeResult
				err error
			}
			bDone := make(chan applyOutcome, 1)
			go func() {
				res, err := org.Organize(context.Background(), dupBatchCmd(
					models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, force, false))
				bDone <- applyOutcome{res, err}
			}()
			waitForWaiter(t, tracker, target, "/in/B.mkv")

			_, err := org.Organize(context.Background(), dupBatchCmd(
				models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, force, false))
			require.Error(t, err)

			out := <-bDone
			require.NoError(t, out.err, "the promoted claimant's organize succeeds")
			assert.True(t, out.res.Moved)
			assert.Empty(t, out.res.Warnings, "a promoted owner is no duplicate")
			assertExactlyOneVideoFromB(t, fs)
		})
	}
}

func TestOrganizer_PlanSourceExists(t *testing.T) {
	t.Run("present source claims", func(t *testing.T) {
		org, _ := dupBatchFixture(t)
		assert.True(t, org.PlanSourceExists(dupPlanFor("/in/A.mkv", "/dest/lib/x.mkv")))
	})

}

func residentPlan(src string) *OrganizePlan {
	return &OrganizePlan{SourcePath: src, TargetPath: src, WillMove: false}
}

func claimOwner(t *testing.T, tracker *DuplicateTracker, target string) (string, bool) {
	t.Helper()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	entry, ok := tracker.claims[tracker.keyLocked(target)]
	if !ok {
		return "", false
	}
	return entry.claim.source, true
}

func TestDuplicateTracker_GhostResidentRelease(t *testing.T) {
	t.Run("a failed resident promotes its primed standby mover", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		parkedEntry(t, tracker, "/dest/lib/x.mkv")

		tracker.release(residentPlan("/in/stranger.mkv"))
		parkedEntry(t, tracker, "/dest/lib/x.mkv")

		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		moverDOut := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/D.mkv", "/dest/lib/x.mkv"))
			moverDOut <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/D.mkv")

		tracker.release(residentPlan("/dest/lib/x.mkv"))

		owner, ok := claimOwner(t, tracker, "/dest/lib/x.mkv")
		require.True(t, ok)
		assert.Equal(t, "/in/B.mkv", owner, "the standby mover promotes onto the released ghost key")
		_, dup := tracker.observe(context.Background(), moverPrimingPlan())
		assert.False(t, dup, "the promoted mover falls through as owner — it moves")
		settleClaim(tracker, "/in/B.mkv", "/dest/lib/x.mkv")

		resD := <-moverDOut
		require.True(t, resD.dup)
		assert.Equal(t, "/in/B.mkv", resD.prior.source)

		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/E.mkv", "/dest/lib/x.mkv"))
		require.True(t, dup, "later movers dup against the promoted owner, not the ghost")
		assert.Equal(t, "/in/B.mkv", prior.source)
	})

	t.Run("a folded second resident promotes, settles, then releases like any owner", func(t *testing.T) {
		forceCasePosture(t, false)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false},
			{SourcePath: "/dest/lib/X.mkv", TargetPath: "/dest/lib/X.mkv", WillMove: false},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})

		tracker.release(residentPlan("/dest/lib/x.mkv"))
		owner, ok := claimOwner(t, tracker, "/dest/lib/x.mkv")
		require.True(t, ok)
		assert.Equal(t, "/dest/lib/X.mkv", owner)

		_, dup := tracker.observe(context.Background(), residentPlan("/dest/lib/X.mkv"))
		assert.False(t, dup, "the promoted resident never conflicts with itself")
		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		moverResult := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(context.Background(), moverPrimingPlan())
			moverResult <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/B.mkv")

		tracker.settle(residentPlan("/dest/lib/X.mkv"))
		result := <-moverResult
		require.True(t, result.dup, "…and the mover wakes to the promoted resident's verdict")
		assert.Equal(t, "/dest/lib/X.mkv", result.prior.source)
	})

	t.Run("a promoted resident's own failure hands the key onward to the mover", func(t *testing.T) {
		forceCasePosture(t, false)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false},
			{SourcePath: "/dest/lib/X.mkv", TargetPath: "/dest/lib/X.mkv", WillMove: false},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})

		tracker.release(residentPlan("/dest/lib/x.mkv"))
		tracker.observe(context.Background(), residentPlan("/dest/lib/X.mkv"))
		moverResult := make(chan bool, 1)
		go func() {
			_, dup := tracker.observe(context.Background(), moverPrimingPlan())
			moverResult <- dup
		}()
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/B.mkv")

		tracker.release(residentPlan("/dest/lib/X.mkv"))
		assert.False(t, <-moverResult, "the mover promotes behind BOTH failed residents and proceeds")
		owner, ok := claimOwner(t, tracker, "/dest/lib/x.mkv")
		require.True(t, ok)
		assert.Equal(t, "/in/B.mkv", owner)
	})

}

func TestOrganize_GhostResident_MoverProceeds(t *testing.T) {
	forceCasePosture(t, true)

	t.Run("normal mode: the resident's validation failure frees the ghost and the mover moves", func(t *testing.T) {
		org, fs := residentFixture(t)
		tracker := NewDuplicateTracker(false)
		primeResidentFirst(tracker)

		require.NoError(t, fs.Remove(residentTarget))
		_, err := org.Organize(context.Background(), dupBatchCmd(residentMatch(), tracker, false, false))
		require.Error(t, err, "the vanished resident fails validation like any inexecutable plan")
		assert.Contains(t, err.Error(), "organization validation failed")
		assert.Contains(t, filepath.ToSlash(err.Error()), "source file does not exist")

		resB, err := org.Organize(context.Background(), dupBatchCmd(moverMatch(), tracker, false, false))
		require.NoError(t, err, "the mover must not die on a ghost resident's claim")
		require.NotNil(t, resB)
		assert.True(t, resB.Moved)
		assert.False(t, resB.DuplicateSkipped)
		assert.Empty(t, resB.Warnings)

		moved, readErr := afero.ReadFile(fs, filepath.FromSlash(residentTarget))
		require.NoError(t, readErr)
		assert.Equal(t, []byte("b-bytes"), moved, "the mover lands its bytes on the freed destination")
		_, statErr := fs.Stat("/in/B.mkv")
		assert.True(t, os.IsNotExist(statErr), "the mover's source moved away")
	})

}

const (
	ipfOwnerSrc   = "/pool/oldA/ABC-100 ownA.mkv"
	ipfStandbySrc = "/pool/oldB/ABC-100 ownB.mkv"
	ipfPlant      = "/pool/oldA/ABC-100 vidfile.mkv"
	ipfTargetDir  = "/pool/shared"
	ipfTarget     = "/pool/shared/ABC-100 vidfile.mkv"
)

func ipfMatcher(t *testing.T) matcher.MatcherInterface {
	t.Helper()
	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	return m
}

func ipfCmd(src, name string, tracker *DuplicateTracker, force bool) OrganizeCmd {
	return OrganizeCmd{
		Match:            models.FileMatchInfo{MovieID: "ABC-100", Path: src, Name: name, Extension: ".mkv"},
		Movie:            &models.Movie{ID: "ABC-100"},
		DestDir:          "/dest",
		MoveFiles:        true,
		ForceUpdate:      force,
		DuplicateTracker: tracker,
	}
}

func newIPFOrganizer(t *testing.T, orgFs afero.Fs, base afero.Fs, withPlant bool) *Organizer {
	t.Helper()
	cfg := &Config{
		FolderFormat:  "shared",
		FileFormat:    "<ID> vidfile",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeInPlace,
	}
	require.NoError(t, base.MkdirAll(filepath.FromSlash("/pool/oldA"), 0o755))
	require.NoError(t, base.MkdirAll(filepath.FromSlash("/pool/oldB"), 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.FromSlash(ipfOwnerSrc), []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.FromSlash(ipfStandbySrc), []byte("b-bytes"), 0o644))
	if withPlant {
		require.NoError(t, afero.WriteFile(base, filepath.FromSlash(ipfPlant), []byte("plant-bytes"), 0o644))
	}
	return NewOrganizer(orgFs, cfg, nil, ipfMatcher(t))
}

func ipfPrime(tracker *DuplicateTracker) {
	tracker.PrimeBatch([]DuplicatePriming{
		{SourcePath: ipfOwnerSrc, TargetPath: ipfTarget, WillMove: true},
		{SourcePath: ipfStandbySrc, TargetPath: ipfTarget, WillMove: true},
	})
}

func ipfExists(t *testing.T, fs afero.Fs, path string) bool {
	t.Helper()
	exists, err := afero.Exists(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	return exists
}

func ipfRead(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, filepath.FromSlash(path))
	require.NoError(t, err)
	return data
}

func TestOrganize_InPlaceRenameSurvivesRollbackRefusal_Settles(t *testing.T) {
	forceCasePosture(t, true)

	for _, force := range []bool{false, true} {
		mode := "normal mode: standby keeps its duplicate conflict"
		if force {
			mode = "force mode: standby keeps the authorized-skip verdict"
		}
		t.Run(mode, func(t *testing.T) {
			base := afero.NewMemMapFs()
			poison, fired := newRollbackRefusedFS(base, "/pool/shared", "/pool/oldA")
			org := newIPFOrganizer(t, poison, base, true)
			tracker := NewDuplicateTracker(false)
			ipfPrime(tracker)

			resA, errA := org.Organize(context.Background(), ipfCmd(ipfOwnerSrc, "ABC-100 ownA.mkv", tracker, false))
			require.Error(t, errA)
			assert.False(t, fsutil.PublishCompleted(errA), "the inner publish never landed — refusal class only")
			require.NotNil(t, resA)
			assert.True(t, fired.Load(), "the rollback rename was attempted and refused")
			assert.False(t, resA.PrePublication,
				"a surviving rename is NOT the pre-publication class — journal semantics stand")
			assert.True(t, resA.InPlaceRenamed, "the directory rename survived on disk")
			assert.Equal(t, "/pool/oldA", filepath.ToSlash(resA.OldDirectoryPath))
			assert.Equal(t, ipfTargetDir, filepath.ToSlash(resA.NewDirectoryPath))
			assert.Equal(t, filepath.Join(filepath.FromSlash(ipfTargetDir), "ABC-100 ownA.mkv"), resA.NewPath,
				"the journal names where the owner's bytes actually went")
			assert.Equal(t, "ABC-100 ownA.mkv", resA.FileName)

			assert.False(t, ipfExists(t, base, "/pool/oldA"))
			assert.Equal(t, []byte("a-bytes"), ipfRead(t, base, filepath.Join(ipfTargetDir, "ABC-100 ownA.mkv")))
			assert.Equal(t, []byte("plant-bytes"), ipfRead(t, base, filepath.Join(ipfTargetDir, "ABC-100 vidfile.mkv")))

			owner, standby, waiters, present := claimQueueState(t, tracker, ipfTarget)
			require.True(t, present)
			assert.Equal(t, ipfOwnerSrc, owner, "settle keeps the failed owner owning its surviving mutation")
			assert.Equal(t, []string{ipfStandbySrc}, standby)
			assert.Empty(t, waiters)

			resB, errB := org.Organize(context.Background(), ipfCmd(ipfStandbySrc, "ABC-100 ownB.mkv", tracker, force))
			require.Error(t, errB, "the standby never publishes onto the owner's surviving directory")
			assert.Nil(t, resB)
			if !force {
				assert.Contains(t, filepath.ToSlash(errB.Error()), "ABC-100 vidfile.mkv",
					"the settled claim verdicts the standby a duplicate conflict")
			} else {
				assert.Contains(t, filepath.ToSlash(errB.Error()), ipfTargetDir,
					"the surviving directory itself refuses the authorized rename (no double-attach)")
			}
			assert.Equal(t, []byte("b-bytes"), ipfRead(t, base, ipfStandbySrc),
				"the standby's bytes never left its source")
			assert.Equal(t, []byte("a-bytes"), ipfRead(t, base, filepath.Join(ipfTargetDir, "ABC-100 ownA.mkv")),
				"the owner's surviving bytes stand untouched")
			assert.Equal(t, []byte("plant-bytes"), ipfRead(t, base, filepath.Join(ipfTargetDir, "ABC-100 vidfile.mkv")),
				"no overwrite displaced the foreign plant either")
		})
	}
}

type dupOwnerPublishPoisonFs struct {
	afero.Fs
	src, dst     string
	renameErr    error
	failCleanup  bool
	removeFailed atomic.Bool
}

func (p *dupOwnerPublishPoisonFs) Rename(oldname, newname string) error {
	if p.renameErr != nil && filepath.Clean(oldname) == filepath.Clean(p.src) && filepath.Clean(newname) == filepath.Clean(p.dst) {
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: p.renameErr}
	}
	return p.Fs.Rename(oldname, newname)
}

func (p *dupOwnerPublishPoisonFs) Remove(name string) error {
	if p.failCleanup {
		if info, err := p.Fs.Stat(name); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if p.removeFailed.CompareAndSwap(false, true) {
				return &os.PathError{Op: "remove", Path: name, Err: syscall.EPERM}
			}
		}
	}
	return p.Fs.Remove(name)
}

func w241PPFixture(t *testing.T, poison *dupOwnerPublishPoisonFs) (*Organizer, afero.Fs) {
	t.Helper()
	base := afero.NewMemMapFs()
	poison.Fs = base
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(poison, cfg, nil, nil)
	require.NoError(t, base.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/in/B.mkv", []byte("b-bytes"), 0o644))
	return org, base
}

func TestOrganize_PartialPublishOwner_SettlesWaitersVerdicts(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"

	for _, force := range []bool{false, true} {
		mode := "normal mode: waiter duplicate-conflicts"
		if force {
			mode = "force mode: waiter keeps the authorized-skip verdict"
		}
		t.Run(mode, func(t *testing.T) {
			poison := &dupOwnerPublishPoisonFs{
				src:         "/in/A.mkv",
				dst:         filepath.FromSlash(target),
				renameErr:   syscall.EXDEV,
				failCleanup: true,
			}
			org, base := w241PPFixture(t, poison)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch([]DuplicatePriming{
				{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
			})

			cmdA := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, force, false)
			cmdB := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, force, false)

			type applyOutcome struct {
				res *OrganizeResult
				err error
			}
			bDone := make(chan applyOutcome, 1)
			go func() {
				res, err := org.Organize(context.Background(), cmdB)
				bDone <- applyOutcome{res, err}
			}()
			waitForWaiter(t, tracker, target, "/in/B.mkv")

			resA, errA := org.Organize(context.Background(), cmdA)
			require.Error(t, errA, "the owner's cleanup wedge surfaces as an apply failure")
			require.True(t, fsutil.PublishCompleted(errA),
				"the failure is the typed partial-publish class — the destination carries the owner's bytes")
			require.NotNil(t, resA)
			assert.False(t, resA.Moved, "no clean move is recorded on the ambiguous leg")

			outB := <-bDone
			if force {
				require.NoError(t, outB.err, "the settled claim keeps the waiter's authorized-skip verdict")
				require.NotNil(t, outB.res)
				assert.True(t, outB.res.DuplicateSkipped)
				assert.False(t, outB.res.Moved, "the waiter must not re-publish over the owner's bytes")
				require.Len(t, outB.res.Warnings, 1)
				assert.Contains(t, outB.res.Warnings[0], "already claimed")
			} else {
				require.Error(t, outB.err, "the settled claim keeps the waiter's duplicate conflict")
				assert.Contains(t, filepath.ToSlash(outB.err.Error()), target)
			}

			content, err := afero.ReadFile(base, filepath.FromSlash(target))
			require.NoError(t, err, "the published destination stands")
			assert.Equal(t, []byte("a-bytes"), content, "target bytes remain the OWNER's — the waiter never overwrote them")
			ownerSrc, err := afero.ReadFile(base, "/in/A.mkv")
			require.NoError(t, err, "the cleanup refusal preserved the owner's source (both kept)")
			assert.Equal(t, []byte("a-bytes"), ownerSrc)
			waiterSrc, err := afero.ReadFile(base, "/in/B.mkv")
			require.NoError(t, err)
			assert.Equal(t, []byte("b-bytes"), waiterSrc, "the waiting claimant's source is untouched")
		})
	}
}

func TestOrganize_PrePublicationFailure_ReleasesWaiterPromotion(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"

	for _, force := range []bool{false, true} {
		mode := "normal mode"
		if force {
			mode = "force mode"
		}
		t.Run(mode, func(t *testing.T) {
			poison := &dupOwnerPublishPoisonFs{
				src:       "/in/A.mkv",
				dst:       filepath.FromSlash(target),
				renameErr: syscall.EIO,
			}
			org, base := w241PPFixture(t, poison)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch([]DuplicatePriming{
				{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
			})

			cmdA := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, force, false)
			cmdB := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, force, false)

			type applyOutcome struct {
				res *OrganizeResult
				err error
			}
			bDone := make(chan applyOutcome, 1)
			go func() {
				res, err := org.Organize(context.Background(), cmdB)
				bDone <- applyOutcome{res, err}
			}()
			waitForWaiter(t, tracker, target, "/in/B.mkv")

			_, errA := org.Organize(context.Background(), cmdA)
			require.Error(t, errA)
			require.False(t, fsutil.PublishCompleted(errA),
				"a rename refusal before any publication must NOT masquerade as a partial publish")

			outB := <-bDone
			require.NoError(t, outB.err, "the released claim promotes the waiter, whose organize proceeds")
			require.NotNil(t, outB.res)
			assert.True(t, outB.res.Moved)
			assert.False(t, outB.res.DuplicateSkipped)
			assert.Empty(t, outB.res.Warnings)

			content, err := afero.ReadFile(base, filepath.FromSlash(target))
			require.NoError(t, err)
			assert.Equal(t, []byte("b-bytes"), content, "the promoted claimant landed its bytes")
			ownerSrc, err := afero.ReadFile(base, "/in/A.mkv")
			require.NoError(t, err)
			assert.Equal(t, []byte("a-bytes"), ownerSrc, "the failed owner's source is untouched (nothing published, nothing consumed)")
			_, statErr := base.Stat("/in/B.mkv")
			assert.Error(t, statErr, "the promoted claimant really moved out of its source")
		})
	}
}

func parkedEntry(t *testing.T, tracker *DuplicateTracker, target string) *claimEntry {
	t.Helper()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	entry, ok := tracker.claims[tracker.keyLocked(target)]
	require.True(t, ok, "no claim registered for %s", target)
	require.False(t, entry.settled, "a resident's claim is born PENDING — its own worker owes the terminal outcome")
	require.True(t, entry.parked, "a resident's primed claim carries the parked discriminant (codex P2, PR #241 F1)")
	select {
	case <-entry.done:
		t.Fatalf("a pending parked claim keeps done open — movers gate on the resident's own terminal outcome")
	default:
	}
	return entry
}

func TestDuplicateTracker_ResidentParking(t *testing.T) {
	residentPriming := DuplicatePriming{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false}
	moverPriming := DuplicatePriming{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true}

	t.Run("the resident owns its key regardless of priming order", func(t *testing.T) {
		for _, primings := range [][]DuplicatePriming{
			{residentPriming, moverPriming},
			{moverPriming, residentPriming},
		} {
			forceCasePosture(t, true)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch(primings)
			entry := parkedEntry(t, tracker, "/dest/lib/x.mkv")
			assert.Equal(t, "/dest/lib/x.mkv", entry.claim.source,
				"ownership must not be priming-arrival order: the resident wins even sorted last")

			_, dup := tracker.observe(context.Background(), &OrganizePlan{
				SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false,
			})
			assert.False(t, dup, "the resident reports a normal no-op, never a conflict")

			type outcome struct {
				prior duplicateClaim
				dup   bool
			}
			moverOut := make(chan outcome, 2)
			go func() {
				prior, dup := tracker.observe(context.Background(), moverPrimingPlan())
				moverOut <- outcome{prior, dup}
			}()
			go func() {
				prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/D.mkv", "/dest/lib/x.mkv"))
				moverOut <- outcome{prior, dup}
			}()
			waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/D.mkv")
			select {
			case o := <-moverOut:
				t.Fatalf("a mover resolved (dup=%v) before the resident's own terminal outcome", o.dup)
			default:
			}

			tracker.settle(&OrganizePlan{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false})
			for i := 0; i < 2; i++ {
				o := <-moverOut
				require.True(t, o.dup, "a validated resident's parked claim rejects every mover")
				assert.Equal(t, "/dest/lib/x.mkv", o.prior.source)
			}
		}
	})

	t.Run("a second resident retires to the parked key's inert standby", func(t *testing.T) {
		forceCasePosture(t, false)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false},
			{SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false},
			{SourcePath: "/dest/lib/X.mkv", TargetPath: "/dest/lib/X.mkv", WillMove: false},
		})
		entry := parkedEntry(t, tracker, "/dest/lib/x.mkv")
		tracker.mu.Lock()
		assert.Equal(t, []string{"/dest/lib/X.mkv"}, entry.standby,
			"the second spelling of the resident retires inertly; a LIVE parked claim never promotes it")
		tracker.mu.Unlock()

		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		moverOut := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv", "/dest/lib/x.mkv"))
			moverOut <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/B.mkv")
		tracker.settle(residentPlan("/dest/lib/x.mkv"))
		res := <-moverOut
		require.True(t, res.dup)
		assert.Equal(t, "/dest/lib/x.mkv", res.prior.source, "the first sorted resident owns the folded key")
	})

	t.Run("concurrent movers all resolve to the duplicate verdict once the parked resident settles", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{residentPriming})
		parkedEntry(t, tracker, "/dest/lib/x.mkv")
		var wg sync.WaitGroup
		dups := make(chan bool, 16)
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, dup := tracker.observe(context.Background(), dupPlanFor(
					fmt.Sprintf("/in/mover-%d.mkv", i), "/dest/lib/x.mkv"))
				dups <- dup
			}(i)
		}
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/mover-15.mkv")
		tracker.settle(residentPlan("/dest/lib/x.mkv"))
		wg.Wait()
		close(dups)
		for dup := range dups {
			assert.True(t, dup, "every mover resolves to the duplicate verdict behind the validated resident")
		}
	})

	t.Run("claims stay batch-scoped across run boundaries", func(t *testing.T) {
		forceCasePosture(t, true)
		runOne := NewDuplicateTracker(false)
		runOne.PrimeBatch([]DuplicatePriming{residentPriming})
		parkedEntry(t, runOne, "/dest/lib/x.mkv")

		runTwo := NewDuplicateTracker(false)
		runTwo.PrimeBatch([]DuplicatePriming{residentPriming})
		_, dup := runTwo.observe(context.Background(), &OrganizePlan{
			SourcePath: "/dest/lib/x.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: false,
		})
		assert.False(t, dup, "the re-processed resident's own no-op is never flagged")

		_, dup = runTwo.observe(context.Background(), dupPlanFor("/in/B.mkv", "/dest/lib/y.mkv"))
		assert.False(t, dup, "no claim bleeds across the run boundary")
	})
}

func moverPrimingPlan() *OrganizePlan {
	return dupPlanFor("/in/B.mkv", "/dest/lib/x.mkv")
}

func residentFixture(t *testing.T) (*Organizer, afero.Fs) {
	t.Helper()
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/in/B.mkv", []byte("b-bytes"), 0o644))
	require.NoError(t, fs.MkdirAll("/dest/ABC-123", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/dest/ABC-123/ABC-123.mkv", []byte("resident-bytes"), 0o644))
	return org, fs
}

const residentTarget = "/dest/ABC-123/ABC-123.mkv"

func residentMatch() models.FileMatchInfo {
	return models.FileMatchInfo{MovieID: "ABC-123", Path: residentTarget, Name: "ABC-123.mkv", Extension: ".mkv"}
}

func moverMatch() models.FileMatchInfo {
	return models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}
}

func primeResidentFirst(tracker *DuplicateTracker) {
	tracker.PrimeBatch([]DuplicatePriming{
		{SourcePath: "/in/B.mkv", TargetPath: residentTarget, WillMove: true},
		{SourcePath: residentTarget, TargetPath: residentTarget, WillMove: false},
	})
}

func TestOrganize_ResidentVsMover(t *testing.T) {
	forceCasePosture(t, true)

	t.Run("force mode: authorized-skip journals the warning and no overwrite lands", func(t *testing.T) {
		org, fs := residentFixture(t)
		tracker := NewDuplicateTracker(false)
		primeResidentFirst(tracker)

		type moverOutcome struct {
			res *OrganizeResult
			err error
		}
		moverDone := make(chan moverOutcome, 1)
		go func() {
			res, err := org.Organize(context.Background(), dupBatchCmd(moverMatch(), tracker, true, false))
			moverDone <- moverOutcome{res, err}
		}()
		waitForWaiter(t, tracker, residentTarget, "/in/B.mkv")
		resA, err := org.Organize(context.Background(), dupBatchCmd(residentMatch(), tracker, true, false))
		require.NoError(t, err)
		assert.False(t, resA.Moved)
		outB := <-moverDone
		resB, err := outB.res, outB.err
		require.NoError(t, err, "authorization demotes the duplicate to a warning, never a failure")
		require.NotNil(t, resB)
		assert.True(t, resB.DuplicateSkipped, "the mover skips execution against the parked resident")
		assert.False(t, resB.Moved)
		require.Len(t, resB.Warnings, 1)
		assert.Contains(t, resB.Warnings[0], "overwrite authorized")

		content, readErr := afero.ReadFile(fs, filepath.FromSlash(residentTarget))
		require.NoError(t, readErr)
		assert.Equal(t, []byte("resident-bytes"), content,
			"codex P1 regression pin: ForceUpdate must NOT replace the resident's bytes with the mover's")
		moverSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("b-bytes"), moverSrc)
	})

}

func claimQueueState(t *testing.T, tracker *DuplicateTracker, target string) (owner string, standby, waiters []string, present bool) {
	t.Helper()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	entry, ok := tracker.claims[tracker.keyLocked(target)]
	if !ok {
		return "", nil, nil, false
	}
	return entry.claim.source,
		append([]string(nil), entry.standby...),
		append([]string(nil), entry.waiters...), true
}

func waitForClaimOwner(t *testing.T, tracker *DuplicateTracker, target, src string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		owner, _, _, ok := claimQueueState(t, tracker, target)
		if ok && filepath.Clean(owner) == filepath.Clean(src) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("claim for %s never promoted to %s", target, src)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDuplicateTracker_StandbyPromotion(t *testing.T) {
	bg := context.Background()
	const key = "/dest/lib/x.mkv"

	t.Run("owner fails before any sibling observes: sorted-next promotes", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/D.mkv", TargetPath: key, WillMove: true},
		})
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)
		owner, standby, waiters, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in/A.mkv", owner)
		assert.Equal(t, []string{"/in/B.mkv", "/in/C.mkv", "/in/D.mkv"}, standby,
			"every primed claimant beyond the owner is retained in priming (= sorted) order")
		assert.Empty(t, waiters)

		tracker.release(dupPlanFor("/in/A.mkv", key))
		owner, standby, waiters, present = claimQueueState(t, tracker, key)
		require.True(t, present, "the claim survives the early owner failure (no waiter race)")
		assert.Equal(t, "/in/B.mkv", owner, "the sorted-next primed claimant promotes without having observed")
		assert.Equal(t, []string{"/in/C.mkv", "/in/D.mkv"}, standby)
		assert.Empty(t, waiters)

		prior, dup := tracker.observe(bg, dupPlanFor("/in/B.mkv", key))
		require.False(t, dup, "the promoted standby's observation falls through as owner")

		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		cDone := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(bg, dupPlanFor("/in/C.mkv", key))
			cDone <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, key, "/in/C.mkv")

		settleClaim(tracker, "/in/B.mkv", key)
		out := <-cDone
		require.True(t, out.dup)
		assert.Equal(t, "/in/B.mkv", out.prior.source, "the carried waiter resolves against the promoted owner")

		prior, dup = tracker.observe(bg, dupPlanFor("/in/D.mkv", key))
		require.True(t, dup)
		assert.Equal(t, "/in/B.mkv", prior.source, "the settled chain keeps the deterministic verdict")
	})

	t.Run("standby promotion evicts the promoted claimant's waiter slot across spellings", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in//B.mkv", TargetPath: key, WillMove: true},
		})
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)

		bDone := make(chan bool, 1)
		go func() {
			_, dup := tracker.observe(bg, dupPlanFor("/in/B.mkv", key))
			bDone <- dup
		}()
		waitForWaiter(t, tracker, key, "/in/B.mkv")

		tracker.release(dupPlanFor("/in/A.mkv", key))
		require.False(t, <-bDone, "the promoted standby's observation falls through as owner")
		owner, standby, waiters, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in//B.mkv", owner, "promotion keeps the primed claim spelling")
		assert.Empty(t, standby)
		assert.Empty(t, waiters,
			"the promoted claimant vacates its own waiter slot — a stale slot re-promotes the corpse")

		tracker.release(dupPlanFor("/in/B.mkv", key))
		_, _, _, present = claimQueueState(t, tracker, key)
		assert.False(t, present,
			"no corpse re-promotion: the failed owner's key frees outright")

		ctxC, cancelC := context.WithCancel(bg)
		defer cancelC()
		_, dup = tracker.observe(ctxC, dupPlanFor("/in/C.mkv", key))
		assert.False(t, dup, "a later claimant registers first-come on the freed key")
		settleClaim(tracker, "/in/C.mkv", key)
	})

	t.Run("ad-hoc waiter never outraces the unstarted primed standby", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: key, WillMove: true},
		})
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)

		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		cDone := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(bg, dupPlanFor("/in/C.mkv", key))
			cDone <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, key, "/in/C.mkv")

		tracker.release(dupPlanFor("/in/A.mkv", key))
		owner, standby, waiters, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in/B.mkv", owner,
			"determinism: the ordered standby wins over ad-hoc racers even when the racer waited longer")
		assert.Empty(t, standby)
		assert.Equal(t, []string{"/in/C.mkv"}, waiters, "the racer carries forward behind the promoted standby")

		_, dup = tracker.observe(bg, dupPlanFor("/in/B.mkv", key))
		require.False(t, dup)
		settleClaim(tracker, "/in/B.mkv", key)
		out := <-cDone
		require.True(t, out.dup)
		assert.Equal(t, "/in/B.mkv", out.prior.source)
	})

	t.Run("re-primings register once and a drained chain frees the key", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: key, WillMove: true},
		})
		owner, standby, _, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in/A.mkv", owner)
		assert.Equal(t, []string{"/in/B.mkv"}, standby, "re-primings never grow the standby queue")

		tracker.release(dupPlanFor("/in/A.mkv", key))
		waitForClaimOwner(t, tracker, key, "/in/B.mkv")
		tracker.release(dupPlanFor("/in/B.mkv", key))
		_, _, _, present = claimQueueState(t, tracker, key)
		assert.False(t, present, "with the standby drained and no waiters the key frees outright")

		_, dup := tracker.observe(bg, dupPlanFor("/in/C.mkv", key))
		assert.False(t, dup, "the freed key re-registers first-come")
		settleClaim(tracker, "/in/C.mkv", key)
	})

	t.Run("drained standby falls back to sorted waiters (unprimed first-come preserved)", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)

		type outcome struct {
			src   string
			prior duplicateClaim
			dup   bool
		}
		results := make(chan outcome, 2)
		for _, src := range []string{"/in/B.mkv", "/in/C.mkv"} {
			go func(src string) {
				prior, dup := tracker.observe(bg, dupPlanFor(src, key))
				results <- outcome{src: src, prior: prior, dup: dup}
			}(src)
		}
		waitForWaiter(t, tracker, key, "/in/B.mkv")
		waitForWaiter(t, tracker, key, "/in/C.mkv")

		tracker.release(dupPlanFor("/in/A.mkv", key))
		promoted := <-results
		assert.Equal(t, "/in/B.mkv", promoted.src, "with no priming the sorted-first waiter still promotes")
		assert.False(t, promoted.dup)
		settleClaim(tracker, "/in/B.mkv", key)
		last := <-results
		assert.Equal(t, "/in/C.mkv", last.src)
		require.True(t, last.dup)
		assert.Equal(t, "/in/B.mkv", last.prior.source)
	})
}

func dupStandbyFixture(t *testing.T) (*Organizer, afero.Fs) {
	t.Helper()
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/in/B.mkv", []byte("b-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/in/C.mkv", []byte("c-bytes"), 0o644))
	return org, fs
}

func TestOrganize_StandbyPromotionDeterministic(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"
	cmdFor := func(src string, tracker *DuplicateTracker, force bool) OrganizeCmd {
		name := filepath.Base(src)
		return dupBatchCmd(models.FileMatchInfo{
			MovieID: "ABC-123", Path: src, Name: name, Extension: ".mkv",
		}, tracker, force, false)
	}

	for _, force := range []bool{false, true} {
		mode := "normal mode"
		if force {
			mode = "force mode"
		}
		t.Run(mode, func(t *testing.T) {
			org, fs := dupStandbyFixture(t)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch([]DuplicatePriming{
				{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/C.mkv", TargetPath: target, WillMove: true},
			})
			require.NoError(t, fs.Remove("/in/A.mkv"),
				"the primed owner's source vanishes before any worker applies")

			_, err := org.Organize(context.Background(), cmdFor("/in/A.mkv", tracker, force))
			require.Error(t, err)
			waitForClaimOwner(t, tracker, target, "/in/B.mkv")

			type applyOutcome struct {
				res *OrganizeResult
				err error
			}
			cDone := make(chan applyOutcome, 1)
			go func() {
				res, err := org.Organize(context.Background(), cmdFor("/in/C.mkv", tracker, force))
				cDone <- applyOutcome{res, err}
			}()
			waitForWaiter(t, tracker, target, "/in/C.mkv")

			resB, err := org.Organize(context.Background(), cmdFor("/in/B.mkv", tracker, force))
			require.NoError(t, err, "the sorted-next primed claimant organizes as owner")
			require.True(t, resB.Moved)

			outC := <-cDone
			if force {
				require.NoError(t, outC.err)
				assert.False(t, outC.res.Moved)
				assert.True(t, outC.res.DuplicateSkipped)
				require.Len(t, outC.res.Warnings, 1)
				assert.Contains(t, outC.res.Warnings[0], "already claimed by /in/B.mkv")
			} else {
				require.Error(t, outC.err, "the interleaved loser keeps its duplicate-conflict verdict")
				assert.Contains(t, filepath.ToSlash(outC.err.Error()), target)
			}

			content, readErr := afero.ReadFile(fs, filepath.FromSlash(target))
			require.NoError(t, readErr)
			assert.Equal(t, []byte("b-bytes"), content,
				"deterministic fallback: the sorted-next primed claimant's bytes land")

			var videos []string
			require.NoError(t, afero.Walk(fs, "/dest", func(path string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() && strings.HasSuffix(path, ".mkv") {
					videos = append(videos, filepath.ToSlash(path))
				}
				return nil
			}))
			assert.Equal(t, []string{target}, videos, "exactly one video lands, from the promoted standby")
			loserSrc, readErr := afero.ReadFile(fs, "/in/C.mkv")
			require.NoError(t, readErr)
			assert.Equal(t, []byte("c-bytes"), loserSrc, "the losing claimant's source is untouched")
		})
	}
}

func TestDuplicateTracker_WaitHonorsCancellation(t *testing.T) {
	const key = "/dest/lib/x.mkv"

	t.Run("cancelled mid-wait leaves the queue and the chain continues", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: key, WillMove: true},
		})
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)

		ctxB, cancelB := context.WithCancel(context.Background())
		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		bDone := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(ctxB, dupPlanFor("/in/B.mkv", key))
			bDone <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, key, "/in/B.mkv")
		owner, standby, _, _ := claimQueueState(t, tracker, key)
		assert.Equal(t, []string{"/in/B.mkv", "/in/C.mkv"}, standby, "B waits while still holding its standby slot")
		assert.Equal(t, "/in/A.mkv", owner)

		cancelB()
		out := <-bDone
		assert.False(t, out.dup, "the cancelled waiter's observe aborts instead of blocking forever")
		assert.Empty(t, out.prior.source)

		owner, standby, waiters, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in/A.mkv", owner)
		assert.Empty(t, waiters, "the cancelled claimaint vacated its waiter slot")
		assert.Equal(t, []string{"/in/C.mkv"}, standby, "the cancelled claimant vacated its standby slot")

		tracker.release(dupPlanFor("/in/A.mkv", key))
		owner, _, _, _ = claimQueueState(t, tracker, key)
		assert.Equal(t, "/in/C.mkv", owner, "the chain skips the cancelled claimant entirely")

		_, dup = tracker.observe(context.Background(), dupPlanFor("/in/C.mkv", key))
		assert.False(t, dup)
		settleClaim(tracker, "/in/C.mkv", key)
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/D.mkv", key))
		require.True(t, dup)
		assert.Equal(t, "/in/C.mkv", prior.source, "verdicts keep flowing through the cleaned queue")
	})

	t.Run("cancellation racing a landed promotion never leaks the claim", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: key, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: key, WillMove: true},
		})
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)

		ctxB, cancelB := context.WithCancel(context.Background())
		bDone := make(chan bool, 1)
		go func() {
			_, dup := tracker.observe(ctxB, dupPlanFor("/in/B.mkv", key))
			bDone <- dup
		}()
		waitForWaiter(t, tracker, key, "/in/B.mkv")

		tracker.release(dupPlanFor("/in/A.mkv", key))
		waitForClaimOwner(t, tracker, key, "/in/B.mkv")
		cancelB()
		assert.False(t, <-bDone, "no-duplicate either way: owner of the key or cleaned-out waiter")
		owner, standby, waiters, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in/B.mkv", owner)
		assert.Empty(t, standby)
		assert.Empty(t, waiters)

		tracker.release(dupPlanFor("/in/B.mkv", key))
		_, _, _, present = claimQueueState(t, tracker, key)
		assert.False(t, present, "the key frees outright once the dead owner is closed out")
		_, dup = tracker.observe(context.Background(), dupPlanFor("/in/C.mkv", key))
		assert.False(t, dup)
		settleClaim(tracker, "/in/C.mkv", key)
	})

	t.Run("cancelWaiterLocked tolerates unknown keys and empty queues", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.cancelWaiterLocked("/dest/lib/absent.mkv", "/in/x.mkv")

		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", key))
		require.False(t, dup)
		tracker.cancelWaiterLocked(tracker.keyLocked(key), "/in/nobody.mkv")
		owner, standby, waiters, present := claimQueueState(t, tracker, key)
		require.True(t, present)
		assert.Equal(t, "/in/A.mkv", owner, "a scrub that matches nothing disturbs nothing")
		assert.Empty(t, standby)
		assert.Empty(t, waiters)
		settleClaim(tracker, "/in/A.mkv", key)
	})
}

func TestOrganize_WaitCancellation(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"
	cmdFor := func(src string, tracker *DuplicateTracker, force bool) OrganizeCmd {
		name := filepath.Base(src)
		return dupBatchCmd(models.FileMatchInfo{
			MovieID: "ABC-123", Path: src, Name: name, Extension: ".mkv",
		}, tracker, force, false)
	}

	t.Run("cancelled mid-wait: no execution, queue cleaned, batch continues", func(t *testing.T) {
		org, fs := dupBatchFixture(t)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
		})

		ctxB, cancelB := context.WithCancel(context.Background())
		type applyOutcome struct {
			res *OrganizeResult
			err error
		}
		bDone := make(chan applyOutcome, 1)
		go func() {
			res, err := org.Organize(ctxB, cmdFor("/in/B.mkv", tracker, false))
			bDone <- applyOutcome{res, err}
		}()
		waitForWaiter(t, tracker, target, "/in/B.mkv")

		cancelB()
		out := <-bDone
		require.ErrorIs(t, out.err, context.Canceled,
			"a waiter cancelled mid-wait surfaces the context error, not a duplicate verdict")
		assert.Nil(t, out.res)
		bSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("b-bytes"), bSrc, "the cancelled claimant executed nothing")
		destExists, statErr := afero.Exists(fs, filepath.FromSlash(target))
		require.NoError(t, statErr)
		assert.False(t, destExists, "no filesystem mutation happened on the cancelled claimant's behalf")

		owner, standby, waiters, present := claimQueueState(t, tracker, target)
		require.True(t, present)
		assert.Equal(t, "/in/A.mkv", owner, "the mid-flight owner is untouched")
		assert.Empty(t, standby, "the cancelled claimant vacated its standby slot")
		assert.Empty(t, waiters, "the cancelled claimant vacated its waiter slot")

		resA, err := org.Organize(context.Background(), cmdFor("/in/A.mkv", tracker, false))
		require.NoError(t, err)
		require.True(t, resA.Moved)
		content, readErr := afero.ReadFile(fs, filepath.FromSlash(target))
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content,
			"the batch continues normally after the cancelled waiter's exit")
	})

	for _, force := range []bool{false, true} {
		mode := "normal mode"
		if force {
			mode = "force mode"
		}
		t.Run("promoted then cancelled: no filesystem mutation, hand-off continues ("+mode+")", func(t *testing.T) {
			org, fs := dupStandbyFixture(t)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch([]DuplicatePriming{
				{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/C.mkv", TargetPath: target, WillMove: true},
			})
			require.NoError(t, fs.Remove("/in/A.mkv"))

			_, err := org.Organize(context.Background(), cmdFor("/in/A.mkv", tracker, force))
			require.Error(t, err)
			waitForClaimOwner(t, tracker, target, "/in/B.mkv")

			ctxB, cancelB := context.WithCancel(context.Background())
			cancelB()
			resB, err := org.Organize(ctxB, cmdFor("/in/B.mkv", tracker, force))
			require.ErrorIs(t, err, context.Canceled)
			assert.Nil(t, resB)
			destExists, statErr := afero.Exists(fs, filepath.FromSlash(target))
			require.NoError(t, statErr)
			assert.False(t, destExists, "a cancelled promoted claimant mutates nothing")
			bSrc, readErr := afero.ReadFile(fs, "/in/B.mkv")
			require.NoError(t, readErr)
			assert.Equal(t, []byte("b-bytes"), bSrc, "the cancelled claimant's source is untouched")

			tracker.ReleaseAbandonedBy("/in/B.mkv")
			waitForClaimOwner(t, tracker, target, "/in/C.mkv")
			resC, err := org.Organize(context.Background(), cmdFor("/in/C.mkv", tracker, force))
			require.NoError(t, err)
			require.True(t, resC.Moved)
			content, readErr := afero.ReadFile(fs, filepath.FromSlash(target))
			require.NoError(t, readErr)
			assert.Equal(t, []byte("c-bytes"), content, "the key settles on the next live claimant")
		})
	}
}

func TestDuplicateTracker_TerminalWaiting(t *testing.T) {
	t.Run("observer blocks until the settled owner keeps its key", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", "/dest/lib/x.mkv"))
		require.False(t, dup)

		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		results := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv", "/dest/lib/x.mkv"))
			results <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/B.mkv")
		select {
		case out := <-results:
			t.Fatalf("the waiter resolved before any terminal outcome: %+v", out)
		default:
		}

		settleClaim(tracker, "/in/A.mkv", "/dest/lib/x.mkv")
		out := <-results
		require.True(t, out.dup, "owner success leaves the waiter's duplicate verdict unchanged")
		assert.Equal(t, "/in/A.mkv", out.prior.source)
	})

	t.Run("ReleaseAbandonedBy frees only open claims of the abandoned source", func(t *testing.T) {
		forceCasePosture(t, true)
		var nilTracker *DuplicateTracker
		nilTracker.ReleaseAbandonedBy("/in/A.mkv")

		tracker := NewDuplicateTracker(false)
		tracker.ReleaseAbandonedBy("")
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: "/dest/lib/x.mkv", WillMove: true},
		})
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", "/dest/lib/x.mkv"))
		require.False(t, dup)
		tracker.ReleaseAbandonedBy("/in/foreign.mkv")

		type outcome struct {
			prior duplicateClaim
			dup   bool
		}
		results := make(chan outcome, 1)
		go func() {
			prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv", "/dest/lib/x.mkv"))
			results <- outcome{prior, dup}
		}()
		waitForWaiter(t, tracker, "/dest/lib/x.mkv", "/in/B.mkv")
		select {
		case out := <-results:
			t.Fatalf("the foreign abandon disturbed the waiter's owner: %+v", out)
		default:
		}

		tracker.ReleaseAbandonedBy("/in/A.mkv")
		promoted := <-results
		assert.False(t, promoted.dup, "the abandoned owner's open claim hands the key to its waiter")

		settleClaim(tracker, "/in/B.mkv", "/dest/lib/x.mkv")
		tracker.ReleaseAbandonedBy("/in/B.mkv")
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/C.mkv", "/dest/lib/x.mkv"))
		require.True(t, dup, "a settled claim is final — the abandon safety net never touches it")
		assert.Equal(t, "/in/B.mkv", prior.source)
	})
}

func TestOrganize_OwnerPanicReleasesWaiters(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"

	for _, force := range []bool{false, true} {
		mode := "normal mode"
		if force {
			mode = "force mode"
		}
		t.Run(mode, func(t *testing.T) {
			baseFS := afero.NewMemMapFs()
			require.NoError(t, baseFS.MkdirAll("/in", 0o755))
			require.NoError(t, afero.WriteFile(baseFS, "/in/A.mkv", []byte("a-bytes"), 0o644))
			require.NoError(t, afero.WriteFile(baseFS, "/in/B.mkv", []byte("b-bytes"), 0o644))
			armed := &atomic.Bool{}
			armed.Store(true)
			fsys := &hookFS{
				Fs: baseFS,
				mkdirAll: func(b afero.Fs, path string, perm os.FileMode) error {
					if strings.HasPrefix(filepath.ToSlash(path), "/dest") && armed.CompareAndSwap(true, false) {
						panic("mkdir boom")
					}
					return b.MkdirAll(path, perm)
				},
			}
			org := NewOrganizer(fsys, &Config{
				FolderFormat:  "<ID>",
				FileFormat:    "<ID>",
				RenameFile:    true,
				OperationMode: operationmode.OperationModeOrganize,
			}, nil, nil)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch([]DuplicatePriming{
				{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
				{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
			})
			cmdB := dupBatchCmd(models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, force, false)

			type applyOutcome struct {
				res *OrganizeResult
				err error
			}
			bDone := make(chan applyOutcome, 1)
			go func() {
				res, err := org.Organize(context.Background(), cmdB)
				bDone <- applyOutcome{res, err}
			}()
			waitForWaiter(t, tracker, target, "/in/B.mkv")

			aPanicked := make(chan any, 1)
			go func() {
				defer func() { aPanicked <- recover() }()
				_, _ = org.Organize(context.Background(), dupBatchCmd(
					models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, force, false))
			}()
			r := <-aPanicked
			require.NotNil(t, r, "the owner panic re-panics after the deferred claim close-out")

			outB := <-bDone
			require.NoError(t, outB.err, "the promoted waiter's organize succeeds — no deadlock behind the dead owner")
			assert.True(t, outB.res.Moved)
			assert.Empty(t, outB.res.Warnings)
			content, err := afero.ReadFile(baseFS, filepath.FromSlash(target))
			require.NoError(t, err)
			assert.Equal(t, []byte("b-bytes"), content, "the promoted claimant landed its bytes")
			loserSrc, err := afero.ReadFile(baseFS, "/in/A.mkv")
			require.NoError(t, err)
			assert.Equal(t, []byte("a-bytes"), loserSrc, "the panicked owner's source is untouched")
		})
	}
}

func TestOrganize_WinnerSuccessLoserStillConflicts(t *testing.T) {
	forceCasePosture(t, true)
	const target = "/dest/ABC-123/ABC-123.mkv"

	t.Run("normal mode", func(t *testing.T) {
		org, _ := dupBatchFixture(t)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
		})
		bDone := make(chan error, 1)
		go func() {
			_, err := org.Organize(context.Background(), dupBatchCmd(
				models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, false, false))
			bDone <- err
		}()
		waitForWaiter(t, tracker, target, "/in/B.mkv")
		resA, err := org.Organize(context.Background(), dupBatchCmd(
			models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, false, false))
		require.NoError(t, err)
		require.True(t, resA.Moved)

		loserErr := <-bDone
		require.Error(t, loserErr, "the blocked loser's duplicate conflict resolves after the winner settles")
		assert.Contains(t, filepath.ToSlash(loserErr.Error()), target)
	})

	t.Run("force mode", func(t *testing.T) {
		org, fs := dupBatchFixture(t)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/A.mkv", TargetPath: target, WillMove: true},
			{SourcePath: "/in/B.mkv", TargetPath: target, WillMove: true},
		})
		type applyOutcome struct {
			res *OrganizeResult
			err error
		}
		bDone := make(chan applyOutcome, 1)
		go func() {
			res, err := org.Organize(context.Background(), dupBatchCmd(
				models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/B.mkv", Name: "B.mkv", Extension: ".mkv"}, tracker, true, false))
			bDone <- applyOutcome{res, err}
		}()
		waitForWaiter(t, tracker, target, "/in/B.mkv")
		resA, err := org.Organize(context.Background(), dupBatchCmd(
			models.FileMatchInfo{MovieID: "ABC-123", Path: "/in/A.mkv", Name: "A.mkv", Extension: ".mkv"}, tracker, true, false))
		require.NoError(t, err)
		require.True(t, resA.Moved)

		outB := <-bDone
		require.NoError(t, outB.err, "the blocked loser resolves to the unchanged authorized-skip verdict")
		assert.False(t, outB.res.Moved)
		assert.True(t, outB.res.DuplicateSkipped)
		require.Len(t, outB.res.Warnings, 1)
		content, readErr := afero.ReadFile(fs, filepath.FromSlash(target))
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content, "only the winner's bytes land")
	})
}
