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

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	dupKey         = "/dest/lib/x.mkv"
	dupTarget      = "/dest/ABC-123/ABC-123.mkv"
	residentTarget = "/dest/ABC-123/ABC-123.mkv"
	ipfOwnerSrc    = "/pool/oldA/ABC-100 ownA.mkv"
	ipfStandbySrc  = "/pool/oldB/ABC-100 ownB.mkv"
	ipfPlant       = "/pool/oldA/ABC-100 vidfile.mkv"
	ipfTargetDir   = "/pool/shared"
	ipfTarget      = "/pool/shared/ABC-100 vidfile.mkv"
)

func dupPlanFor(src, target string) *OrganizePlan {
	return &OrganizePlan{SourcePath: src, TargetPath: target, WillMove: true}
}

func residentPlan(src string) *OrganizePlan {
	return &OrganizePlan{SourcePath: src, TargetPath: src}
}

func settleClaim(tracker *DuplicateTracker, src, target string) {
	tracker.settle(dupPlanFor(src, target))
}

func newPrimedTracker(t *testing.T, sensitive bool, target string, srcs ...string) *DuplicateTracker {
	t.Helper()
	forceCasePosture(t, sensitive)
	tracker := NewDuplicateTracker(false)
	p := make([]DuplicatePriming, len(srcs))
	for i, s := range srcs {
		p[i] = DuplicatePriming{SourcePath: s, TargetPath: target, WillMove: true}
	}
	tracker.PrimeBatch(p)
	return tracker
}

func waitForWaiter(t *testing.T, tracker *DuplicateTracker, target, src string) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("waiter %s on %s", src, target), func() bool {
		tracker.mu.Lock()
		defer tracker.mu.Unlock()
		e, ok := tracker.claims[tracker.keyLocked(target)]
		if !ok || e.settled {
			return false
		}
		for _, w := range e.waiters {
			if w == src {
				return true
			}
		}
		return false
	})
}

func claimQueueState(t *testing.T, tracker *DuplicateTracker, target string) (owner string, standby, waiters []string, present bool) {
	t.Helper()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	e, ok := tracker.claims[tracker.keyLocked(target)]
	if !ok {
		return "", nil, nil, false
	}
	return e.claim.source, append([]string(nil), e.standby...), append([]string(nil), e.waiters...), true
}

func assertQueue(t *testing.T, tracker *DuplicateTracker, target, wantOwner string, wantStandby, wantWaiters []string) {
	t.Helper()
	owner, standby, waiters, present := claimQueueState(t, tracker, target)
	require.True(t, present)
	assert.Equal(t, wantOwner, owner)
	if len(wantStandby) == 0 {
		assert.Empty(t, standby)
	} else {
		assert.Equal(t, wantStandby, standby)
	}
	if len(wantWaiters) == 0 {
		assert.Empty(t, waiters)
	} else {
		assert.Equal(t, wantWaiters, waiters)
	}
}

func waitForClaimOwner(t *testing.T, tracker *DuplicateTracker, target, src string) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("owner %s on %s", src, target), func() bool {
		owner, _, _, ok := claimQueueState(t, tracker, target)
		return ok && filepath.Clean(owner) == filepath.Clean(src)
	})
}

func parkedEntry(t *testing.T, tracker *DuplicateTracker, target string) *claimEntry {
	t.Helper()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	e, ok := tracker.claims[tracker.keyLocked(target)]
	require.True(t, ok && !e.settled && e.parked)
	select {
	case <-e.done:
		t.Fatal("pending parked claim closed done early")
	default:
	}
	return e
}

func dupBatchFixture(t *testing.T, extra ...string) (*Organizer, afero.Fs) {
	t.Helper()
	fs := afero.NewMemMapFs()
	files := map[string]string{"/in/A.mkv": "a-bytes", "/in/B.mkv": "b-bytes"}
	for i := 0; i+1 < len(extra); i += 2 {
		files[extra[i]] = extra[i+1]
	}
	seedMem(t, fs, files)
	return newOrg(fs, operationmode.OperationModeOrganize, nil), fs
}

func dupBatchCmd(match models.FileMatchInfo, tracker *DuplicateTracker, force, dryRun bool) OrganizeCmd {
	return OrganizeCmd{
		Match: match, Movie: &models.Movie{ID: "ABC-123"}, DestDir: "/dest",
		MoveFiles: true, ForceUpdate: force, DryRun: dryRun, DuplicateTracker: tracker,
	}
}

func dupSrcCmd(src string, tracker *DuplicateTracker, force bool) OrganizeCmd {
	return dupBatchCmd(newMatch("ABC-123", src), tracker, force, false)
}

func runOrganizeAsync(ctx context.Context, org *Organizer, cmd OrganizeCmd) <-chan applyOutcome {
	ch := make(chan applyOutcome, 1)
	go func() { res, err := org.Organize(ctx, cmd); ch <- applyOutcome{res, err} }()
	return ch
}

func observeAsync(ctx context.Context, tracker *DuplicateTracker, plan *OrganizePlan) <-chan observeOutcome {
	ch := make(chan observeOutcome, 1)
	go func() { prior, dup := tracker.observe(ctx, plan); ch <- observeOutcome{plan.SourcePath, prior, dup} }()
	return ch
}

func assertSingleVideo(t *testing.T, fs afero.Fs, target string) {
	t.Helper()
	var videos []string
	require.NoError(t, afero.Walk(fs, "/dest", func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".mkv") {
			videos = append(videos, filepath.ToSlash(p))
		}
		return nil
	}))
	assert.Equal(t, []string{target}, videos)
}

func assertDupSkip(t *testing.T, out applyOutcome, substr string) {
	t.Helper()
	require.NoError(t, out.err)
	assert.True(t, out.res.DuplicateSkipped && !out.res.Moved)
	require.Len(t, out.res.Warnings, 1)
	if substr != "" {
		assert.Contains(t, out.res.Warnings[0], substr)
	}
}

func ipfMatcher(t *testing.T) matcher.MatcherInterface {
	t.Helper()
	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	return m
}

func TestDuplicateTracker_GroupingAndPreflight(t *testing.T) {
	t.Run("concurrent observations are race-free and total", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		var wg sync.WaitGroup
		var mu sync.Mutex
		claims := map[string]int{}
		for i := 0; i < 64; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				key := fmt.Sprintf("/dest/lib/movie-%d.mkv", i%8)
				plan := dupPlanFor(fmt.Sprintf("/in/src-%d.mkv", i), key)
				if _, dup := tracker.observe(context.Background(), plan); !dup {
					mu.Lock()
					claims[key]++
					mu.Unlock()
					tracker.settle(plan)
				}
			}(i)
		}
		wg.Wait()
		for k, n := range claims {
			assert.Equal(t, 1, n, k)
		}
	})

	t.Run("unauthorized duplicate joins plan conflicts", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		settleClaim(tracker, "/in/A.mkv", dupKey)
		plan := dupPlanFor("/in/B.mkv", dupKey)
		warnings, skip := applyDuplicatePreflight(context.Background(), plan, tracker, false)
		assert.True(t, warnings == nil && !skip)
		require.Equal(t, []PlanConflict{{Path: dupKey, Kind: ConflictDuplicate}}, plan.Conflicts)
		assert.Equal(t, "duplicate", plan.Conflicts[0].kindName())
	})

	t.Run("PlanSourceExists", func(t *testing.T) {
		org, _ := dupBatchFixture(t)
		assert.True(t, org.PlanSourceExists(dupPlanFor("/in/A.mkv", dupKey)))
	})
}

func TestOrganize_DryRunAuthorizedDuplicate_WarnsPersistably(t *testing.T) {
	forceCasePosture(t, true)
	org, _ := dupBatchFixture(t)
	tracker := NewDuplicateTracker(true)
	resA, err := org.Organize(context.Background(), dupBatchCmd(newMatch("ABC-123", "/in/A.mkv"), tracker, true, true))
	require.NoError(t, err)
	require.False(t, resA.DuplicateSkipped)
	resB, err := org.Organize(context.Background(), dupBatchCmd(newMatch("ABC-123", "/in/B.mkv"), tracker, true, true))
	assertDupSkip(t, applyOutcome{resB, err}, "duplicate destination within batch")
	assert.Contains(t, resB.Warnings[0], "/in/A.mkv")
	assert.True(t, resB.ShouldGenerateMetadata)
}

func TestDuplicateTracker_PrimingDeterministicOwnership(t *testing.T) {
	for _, order := range [][]string{
		{"/in/A.mkv", "/in/B.mkv", "/in/C.mkv"},
		{"/in/C.mkv", "/in/B.mkv", "/in/A.mkv"},
		{"/in/B.mkv", "/in/C.mkv", "/in/A.mkv"},
	} {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv")
		outcomes := make(chan observeOutcome, 3)
		var wg sync.WaitGroup
		for _, src := range order {
			wg.Add(1)
			go func(src string) {
				defer wg.Done()
				prior, dup := tracker.observe(context.Background(), dupPlanFor(src, dupKey))
				outcomes <- observeOutcome{src, prior, dup}
			}(src)
		}
		got := map[string]observeOutcome{}
		for len(got) < 3 {
			o := <-outcomes
			got[o.src] = o
			if o.src == "/in/A.mkv" {
				settleClaim(tracker, "/in/A.mkv", dupKey)
			}
		}
		wg.Wait()
		for src, o := range got {
			assert.Equal(t, src != "/in/A.mkv", o.dup)
			if src != "/in/A.mkv" {
				assert.Equal(t, "/in/A.mkv", o.prior.source)
			}
		}
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv#retry", dupKey))
		require.True(t, dup)
		assert.Equal(t, "/in/A.mkv", prior.source)
	}

	t.Run("forced out-of-order concurrent observes", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv")
		gates := map[string]chan struct{}{"/in/A.mkv": make(chan struct{}), "/in/B.mkv": make(chan struct{}), "/in/C.mkv": make(chan struct{})}
		results := make(chan observeOutcome, 3)
		for src, g := range gates {
			go func(src string, g chan struct{}) {
				<-g
				prior, dup := tracker.observe(context.Background(), dupPlanFor(src, dupKey))
				results <- observeOutcome{src, prior, dup}
			}(src, g)
		}
		for _, src := range []string{"/in/C.mkv", "/in/B.mkv", "/in/A.mkv"} {
			close(gates[src])
		}
		bySrc := map[string]observeOutcome{}
		for len(bySrc) < 3 {
			o := <-results
			bySrc[o.src] = o
			if o.src == "/in/A.mkv" {
				settleClaim(tracker, "/in/A.mkv", dupKey)
			}
		}
		assert.False(t, bySrc["/in/A.mkv"].dup)
		for _, src := range []string{"/in/B.mkv", "/in/C.mkv"} {
			assert.True(t, bySrc[src].dup && bySrc[src].prior.source == "/in/A.mkv")
		}
	})

	t.Run("primed run observes one winner per key", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		primings := make([]DuplicatePriming, 64)
		for i := range primings {
			primings[i] = DuplicatePriming{SourcePath: fmt.Sprintf("/in/src-%02d.mkv", i), TargetPath: fmt.Sprintf("/dest/lib/movie-%d.mkv", i%8), WillMove: true}
		}
		tracker.PrimeBatch(primings)
		var wg sync.WaitGroup
		var mu sync.Mutex
		winners := map[string][]string{}
		for i := 0; i < 64; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				src, key := fmt.Sprintf("/in/src-%02d.mkv", i), fmt.Sprintf("/dest/lib/movie-%d.mkv", i%8)
				plan := dupPlanFor(src, key)
				if _, dup := tracker.observe(context.Background(), plan); !dup {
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
			require.Equal(t, []string{fmt.Sprintf("/in/src-%02d.mkv", int(key[len("/dest/lib/movie-")]-'0'))}, srcs)
		}
	})

	t.Run("second prime batch ignored and nil tracker safe", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv")
		tracker.PrimeBatch([]DuplicatePriming{
			{SourcePath: "/in/B.mkv", TargetPath: dupKey, WillMove: true},
			{SourcePath: "/in/C.mkv", TargetPath: "/dest/lib/y.mkv", WillMove: true},
		})
		settleClaim(tracker, "/in/A.mkv", dupKey)
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv", dupKey))
		assert.True(t, dup && prior.source == "/in/A.mkv")
		_, dup = tracker.observe(context.Background(), dupPlanFor("/in/D.mkv", "/dest/lib/y.mkv"))
		assert.False(t, dup)
		var nilTracker *DuplicateTracker
		nilTracker.PrimeBatch([]DuplicatePriming{{SourcePath: "/in/A.mkv", TargetPath: dupKey, WillMove: true}})
	})
}

func TestOrganize_ForceUpdatePrimedDuplicate_OnlyWinnerBytesLand(t *testing.T) {
	assertWinner := func(t *testing.T, fs afero.Fs) {
		assertFileContent(t, fs, dupTarget, "a-bytes")
		assertFileContent(t, fs, "/in/B.mkv", "b-bytes")
		assertExists(t, fs, "/in/A.mkv", false)
	}

	t.Run("loser observes first", func(t *testing.T) {
		org, fs := dupBatchFixture(t)
		tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
		bDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/B.mkv", tracker, true))
		waitForWaiter(t, tracker, dupTarget, "/in/B.mkv")
		resA, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, true))
		require.NoError(t, err)
		assert.True(t, resA.Moved)
		outB := <-bDone
		require.NoError(t, outB.err)
		assert.False(t, outB.res.Moved)
		require.Len(t, outB.res.Warnings, 1)
		assert.Contains(t, outB.res.Warnings[0], "already claimed by /in/A.mkv")
		assertWinner(t, fs)
	})

	t.Run("concurrent", func(t *testing.T) {
		org, fs := dupBatchFixture(t)
		tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
		start, outs := make(chan struct{}), make(chan applyOutcome, 2)
		for _, src := range []string{"/in/A.mkv", "/in/B.mkv"} {
			go func(src string) {
				<-start
				r, err := org.Organize(context.Background(), dupSrcCmd(src, tracker, true))
				outs <- applyOutcome{r, err}
			}(src)
		}
		close(start)
		bySrc := map[string]*OrganizeResult{}
		for i := 0; i < 2; i++ {
			o := <-outs
			require.NoError(t, o.err)
			bySrc[o.res.OriginalPath] = o.res
		}
		assert.True(t, bySrc["/in/A.mkv"].Moved && !bySrc["/in/B.mkv"].Moved)
		require.Len(t, bySrc["/in/B.mkv"].Warnings, 1)
		assertWinner(t, fs)
	})
}

func TestDuplicateTracker_ReleaseAndGhostResident(t *testing.T) {
	t.Run("unsettled owner release promotes sorted-first waiter", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv")
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		assert.False(t, dup)
		chB := observeAsync(context.Background(), tracker, dupPlanFor("/in/B.mkv", dupKey))
		chC := observeAsync(context.Background(), tracker, dupPlanFor("/in/C.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		waitForWaiter(t, tracker, dupKey, "/in/C.mkv")
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		assert.False(t, (<-chB).dup)
		settleClaim(tracker, "/in/B.mkv", dupKey)
		last := <-chC
		assert.True(t, last.dup && last.prior.source == "/in/B.mkv")
	})

	t.Run("failed resident promotes standby mover", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{{SourcePath: dupKey, TargetPath: dupKey}, {SourcePath: "/in/B.mkv", TargetPath: dupKey, WillMove: true}})
		parkedEntry(t, tracker, dupKey)
		tracker.release(residentPlan("/in/stranger.mkv"))
		parkedEntry(t, tracker, dupKey)
		chD := observeAsync(context.Background(), tracker, dupPlanFor("/in/D.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/D.mkv")
		tracker.release(residentPlan(dupKey))
		assertQueue(t, tracker, dupKey, "/in/B.mkv", nil, []string{"/in/D.mkv"})
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/B.mkv", dupKey))
		assert.False(t, dup)
		settleClaim(tracker, "/in/B.mkv", dupKey)
		resD := <-chD
		assert.True(t, resD.dup && resD.prior.source == "/in/B.mkv")
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/E.mkv", dupKey))
		assert.True(t, dup && prior.source == "/in/B.mkv")
	})

	t.Run("folded second resident promotes then settles or releases", func(t *testing.T) {
		for _, releaseSecond := range []bool{false, true} {
			forceCasePosture(t, false)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch([]DuplicatePriming{
				{SourcePath: dupKey, TargetPath: dupKey},
				{SourcePath: "/dest/lib/X.mkv", TargetPath: "/dest/lib/X.mkv"},
				{SourcePath: "/in/B.mkv", TargetPath: dupKey, WillMove: true},
			})
			tracker.release(residentPlan(dupKey))
			_, dup := tracker.observe(context.Background(), residentPlan("/dest/lib/X.mkv"))
			assert.False(t, dup)
			chB := observeAsync(context.Background(), tracker, dupPlanFor("/in/B.mkv", dupKey))
			waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
			if releaseSecond {
				tracker.release(residentPlan("/dest/lib/X.mkv"))
				assert.False(t, (<-chB).dup)
				assertQueue(t, tracker, dupKey, "/in/B.mkv", nil, nil)
			} else {
				tracker.settle(residentPlan("/dest/lib/X.mkv"))
				out := <-chB
				assert.True(t, out.dup && out.prior.source == "/dest/lib/X.mkv")
			}
		}
	})
}

func TestOrganize_PrimedStaleWinnerAndGhostResident(t *testing.T) {
	t.Run("stale winner force mode sequential", func(t *testing.T) {
		org, fs := dupBatchFixture(t)
		tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
		require.NoError(t, fs.Remove("/in/A.mkv"))
		_, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, true))
		require.Error(t, err)
		resB, err := org.Organize(context.Background(), dupSrcCmd("/in/B.mkv", tracker, true))
		require.NoError(t, err)
		assert.True(t, resB.Moved && len(resB.Warnings) == 0)
		assertFileContent(t, fs, dupTarget, "b-bytes")
		assertSingleVideo(t, fs, dupTarget)
	})

	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale winner concurrent force=%v", force), func(t *testing.T) {
			org, fs := dupBatchFixture(t)
			tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
			require.NoError(t, fs.Remove("/in/A.mkv"))
			bDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/B.mkv", tracker, force))
			waitForWaiter(t, tracker, dupTarget, "/in/B.mkv")
			_, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, force))
			require.Error(t, err)
			out := <-bDone
			require.NoError(t, out.err)
			assert.True(t, out.res.Moved && len(out.res.Warnings) == 0)
			assertFileContent(t, fs, dupTarget, "b-bytes")
			assertSingleVideo(t, fs, dupTarget)
		})
	}

	t.Run("ghost resident validation failure frees mover", func(t *testing.T) {
		forceCasePosture(t, true)
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/in/B.mkv": "b-bytes", residentTarget: "resident-bytes"})
		org := newOrg(fs, operationmode.OperationModeOrganize, nil)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{{SourcePath: "/in/B.mkv", TargetPath: residentTarget, WillMove: true}, {SourcePath: residentTarget, TargetPath: residentTarget}})
		require.NoError(t, fs.Remove(residentTarget))
		_, err := org.Organize(context.Background(), dupSrcCmd(residentTarget, tracker, false))
		require.ErrorContains(t, err, "source file does not exist")
		resB, err := org.Organize(context.Background(), dupSrcCmd("/in/B.mkv", tracker, false))
		require.NoError(t, err)
		assert.True(t, resB.Moved && !resB.DuplicateSkipped && len(resB.Warnings) == 0)
		assertFileContent(t, fs, residentTarget, "b-bytes")
		assertExists(t, fs, "/in/B.mkv", false)
	})
}

func TestOrganize_InPlaceRenameSurvivesRollbackRefusal_Settles(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%v", force), func(t *testing.T) {
			base := afero.NewMemMapFs()
			poison, fired := newRollbackRefusedFS(base, "/pool/shared", "/pool/oldA")
			seedMem(t, base, map[string]string{ipfOwnerSrc: "a-bytes", ipfStandbySrc: "b-bytes", ipfPlant: "plant-bytes"})
			cfg := &Config{FolderFormat: "shared", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}
			org := NewOrganizer(poison, cfg, nil, ipfMatcher(t))
			tracker := newPrimedTracker(t, true, ipfTarget, ipfOwnerSrc, ipfStandbySrc)
			cmd := func(src string, f bool) OrganizeCmd {
				c := newCmd("ABC-100", src, "/dest", true)
				c.ForceUpdate, c.DuplicateTracker = f, tracker
				return c
			}

			resA, errA := org.Organize(context.Background(), cmd(ipfOwnerSrc, false))
			require.Error(t, errA)
			assert.False(t, fsutil.PublishCompleted(errA))
			require.NotNil(t, resA)
			assert.True(t, fired.Load() && resA.InPlaceRenamed && !resA.PrePublication)
			assert.Equal(t, "/pool/oldA", filepath.ToSlash(resA.OldDirectoryPath))
			assert.Equal(t, ipfTargetDir, filepath.ToSlash(resA.NewDirectoryPath))
			assert.Equal(t, filepath.Join(filepath.FromSlash(ipfTargetDir), "ABC-100 ownA.mkv"), resA.NewPath)
			assertExists(t, base, "/pool/oldA", false)
			assertFileContent(t, base, filepath.Join(ipfTargetDir, "ABC-100 ownA.mkv"), "a-bytes")
			assertFileContent(t, base, filepath.Join(ipfTargetDir, "ABC-100 vidfile.mkv"), "plant-bytes")
			assertQueue(t, tracker, ipfTarget, ipfOwnerSrc, []string{ipfStandbySrc}, nil)

			resB, errB := org.Organize(context.Background(), cmd(ipfStandbySrc, force))
			require.Error(t, errB)
			assert.Nil(t, resB)
			want := "ABC-100 vidfile.mkv"
			if force {
				want = ipfTargetDir
			}
			assert.Contains(t, filepath.ToSlash(errB.Error()), want)
			assertFileContent(t, base, ipfStandbySrc, "b-bytes")
			assertFileContent(t, base, filepath.Join(ipfTargetDir, "ABC-100 ownA.mkv"), "a-bytes")
			assertFileContent(t, base, filepath.Join(ipfTargetDir, "ABC-100 vidfile.mkv"), "plant-bytes")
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
		if info, err := p.Fs.Stat(name); err == nil && info.Mode().IsRegular() && info.Size() > 0 && p.removeFailed.CompareAndSwap(false, true) {
			return &os.PathError{Op: "remove", Path: name, Err: syscall.EPERM}
		}
	}
	return p.Fs.Remove(name)
}

func TestOrganize_OwnerPublishFailureSemantics(t *testing.T) {
	for _, partial := range []bool{true, false} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("partial=%v/force=%v", partial, force), func(t *testing.T) {
				base := afero.NewMemMapFs()
				seedMem(t, base, map[string]string{"/in/A.mkv": "a-bytes", "/in/B.mkv": "b-bytes"})
				poison := &dupOwnerPublishPoisonFs{Fs: base, src: "/in/A.mkv", dst: filepath.FromSlash(dupTarget), renameErr: syscall.EIO}
				if partial {
					poison.renameErr, poison.failCleanup = syscall.EXDEV, true
				}
				org := newOrg(poison, operationmode.OperationModeOrganize, nil)
				tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
				bDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/B.mkv", tracker, force))
				waitForWaiter(t, tracker, dupTarget, "/in/B.mkv")
				resA, errA := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, force))
				require.Error(t, errA)
				require.Equal(t, partial, fsutil.PublishCompleted(errA))
				outB := <-bDone
				if !partial {
					require.NoError(t, outB.err)
					assert.True(t, outB.res.Moved && !outB.res.DuplicateSkipped && len(outB.res.Warnings) == 0)
					assertFileContent(t, base, dupTarget, "b-bytes")
					assertFileContent(t, base, "/in/A.mkv", "a-bytes")
					assertExists(t, base, "/in/B.mkv", false)
					return
				}
				assert.False(t, resA.Moved)
				if force {
					assertDupSkip(t, outB, "already claimed")
				} else {
					require.Error(t, outB.err)
					assert.Contains(t, filepath.ToSlash(outB.err.Error()), dupTarget)
				}
				assertFileContent(t, base, dupTarget, "a-bytes")
				assertFileContent(t, base, "/in/A.mkv", "a-bytes")
				assertFileContent(t, base, "/in/B.mkv", "b-bytes")
			})
		}
	}
}

func TestDuplicateTracker_ResidentParking(t *testing.T) {
	rp := DuplicatePriming{SourcePath: dupKey, TargetPath: dupKey}
	mp := DuplicatePriming{SourcePath: "/in/B.mkv", TargetPath: dupKey, WillMove: true}

	t.Run("resident owns key regardless of priming order", func(t *testing.T) {
		for _, primings := range [][]DuplicatePriming{{rp, mp}, {mp, rp}} {
			forceCasePosture(t, true)
			tracker := NewDuplicateTracker(false)
			tracker.PrimeBatch(primings)
			assert.Equal(t, dupKey, parkedEntry(t, tracker, dupKey).claim.source)
			_, dup := tracker.observe(context.Background(), residentPlan(dupKey))
			assert.False(t, dup)
			ch1 := observeAsync(context.Background(), tracker, dupPlanFor("/in/B.mkv", dupKey))
			ch2 := observeAsync(context.Background(), tracker, dupPlanFor("/in/D.mkv", dupKey))
			waitForWaiter(t, tracker, dupKey, "/in/D.mkv")
			select {
			case o := <-ch1:
				t.Fatalf("mover resolved early: %+v", o)
			default:
			}
			tracker.settle(residentPlan(dupKey))
			for _, ch := range []<-chan observeOutcome{ch1, ch2} {
				o := <-ch
				assert.True(t, o.dup && o.prior.source == dupKey)
			}
		}
	})

	t.Run("second resident retires to inert standby", func(t *testing.T) {
		forceCasePosture(t, false)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{rp, rp, {SourcePath: "/dest/lib/X.mkv", TargetPath: "/dest/lib/X.mkv"}})
		e := parkedEntry(t, tracker, dupKey)
		tracker.mu.Lock()
		assert.Equal(t, []string{"/dest/lib/X.mkv"}, e.standby)
		tracker.mu.Unlock()
		ch := observeAsync(context.Background(), tracker, dupPlanFor("/in/B.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		tracker.settle(residentPlan(dupKey))
		out := <-ch
		assert.True(t, out.dup && out.prior.source == dupKey)
	})

	t.Run("concurrent movers resolve duplicate after resident settles", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.PrimeBatch([]DuplicatePriming{rp})
		parkedEntry(t, tracker, dupKey)
		var wg sync.WaitGroup
		dups := make(chan bool, 16)
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, dup := tracker.observe(context.Background(), dupPlanFor(fmt.Sprintf("/in/mover-%d.mkv", i), dupKey))
				dups <- dup
			}(i)
		}
		waitForWaiter(t, tracker, dupKey, "/in/mover-15.mkv")
		tracker.settle(residentPlan(dupKey))
		wg.Wait()
		close(dups)
		for dup := range dups {
			assert.True(t, dup)
		}
	})

	t.Run("claims stay batch-scoped", func(t *testing.T) {
		forceCasePosture(t, true)
		r1, r2 := NewDuplicateTracker(false), NewDuplicateTracker(false)
		r1.PrimeBatch([]DuplicatePriming{rp})
		parkedEntry(t, r1, dupKey)
		r2.PrimeBatch([]DuplicatePriming{rp})
		_, dup := r2.observe(context.Background(), residentPlan(dupKey))
		assert.False(t, dup)
		_, dup = r2.observe(context.Background(), dupPlanFor("/in/B.mkv", "/dest/lib/y.mkv"))
		assert.False(t, dup)
	})
}

func TestOrganize_ResidentVsMover(t *testing.T) {
	forceCasePosture(t, true)
	fs := afero.NewMemMapFs()
	seedMem(t, fs, map[string]string{"/in/B.mkv": "b-bytes", residentTarget: "resident-bytes"})
	org := newOrg(fs, operationmode.OperationModeOrganize, nil)
	tracker := NewDuplicateTracker(false)
	tracker.PrimeBatch([]DuplicatePriming{{SourcePath: "/in/B.mkv", TargetPath: residentTarget, WillMove: true}, {SourcePath: residentTarget, TargetPath: residentTarget}})
	moverDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/B.mkv", tracker, true))
	waitForWaiter(t, tracker, residentTarget, "/in/B.mkv")
	resA, err := org.Organize(context.Background(), dupSrcCmd(residentTarget, tracker, true))
	require.NoError(t, err)
	assert.False(t, resA.Moved)
	assertDupSkip(t, <-moverDone, "overwrite authorized")
	assertFileContent(t, fs, residentTarget, "resident-bytes")
	assertFileContent(t, fs, "/in/B.mkv", "b-bytes")
}

func TestDuplicateTracker_StandbyPromotion(t *testing.T) {
	bg := context.Background()

	t.Run("owner fails before sibling observes", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv", "/in/D.mkv")
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		assertQueue(t, tracker, dupKey, "/in/A.mkv", []string{"/in/B.mkv", "/in/C.mkv", "/in/D.mkv"}, nil)
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		assertQueue(t, tracker, dupKey, "/in/B.mkv", []string{"/in/C.mkv", "/in/D.mkv"}, nil)
		_, dup = tracker.observe(bg, dupPlanFor("/in/B.mkv", dupKey))
		require.False(t, dup)
		chC := observeAsync(bg, tracker, dupPlanFor("/in/C.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/C.mkv")
		settleClaim(tracker, "/in/B.mkv", dupKey)
		out := <-chC
		assert.True(t, out.dup && out.prior.source == "/in/B.mkv")
		prior, dup := tracker.observe(bg, dupPlanFor("/in/D.mkv", dupKey))
		assert.True(t, dup && prior.source == "/in/B.mkv")
	})

	t.Run("evicts promoted claimant waiter slot across spellings", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in//B.mkv")
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		chB := observeAsync(bg, tracker, dupPlanFor("/in/B.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, (<-chB).dup)
		assertQueue(t, tracker, dupKey, "/in//B.mkv", nil, nil)
		tracker.release(dupPlanFor("/in/B.mkv", dupKey))
		_, _, _, present := claimQueueState(t, tracker, dupKey)
		assert.False(t, present)
		_, dup = tracker.observe(bg, dupPlanFor("/in/C.mkv", dupKey))
		assert.False(t, dup)
		settleClaim(tracker, "/in/C.mkv", dupKey)
	})

	t.Run("ad-hoc waiter never outraces primed standby", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv")
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		chC := observeAsync(bg, tracker, dupPlanFor("/in/C.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/C.mkv")
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		assertQueue(t, tracker, dupKey, "/in/B.mkv", nil, []string{"/in/C.mkv"})
		_, dup = tracker.observe(bg, dupPlanFor("/in/B.mkv", dupKey))
		require.False(t, dup)
		settleClaim(tracker, "/in/B.mkv", dupKey)
		out := <-chC
		assert.True(t, out.dup && out.prior.source == "/in/B.mkv")
	})

	t.Run("re-primings dedup and drained chain frees key", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/A.mkv", "/in/B.mkv", "/in/B.mkv")
		assertQueue(t, tracker, dupKey, "/in/A.mkv", []string{"/in/B.mkv"}, nil)
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		waitForClaimOwner(t, tracker, dupKey, "/in/B.mkv")
		tracker.release(dupPlanFor("/in/B.mkv", dupKey))
		_, _, _, present := claimQueueState(t, tracker, dupKey)
		assert.False(t, present)
		_, dup := tracker.observe(bg, dupPlanFor("/in/C.mkv", dupKey))
		assert.False(t, dup)
		settleClaim(tracker, "/in/C.mkv", dupKey)
	})

	t.Run("drained standby falls back to sorted waiters", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		_, dup := tracker.observe(bg, dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		chB := observeAsync(bg, tracker, dupPlanFor("/in/B.mkv", dupKey))
		chC := observeAsync(bg, tracker, dupPlanFor("/in/C.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		waitForWaiter(t, tracker, dupKey, "/in/C.mkv")
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		assert.False(t, (<-chB).dup)
		settleClaim(tracker, "/in/B.mkv", dupKey)
		last := <-chC
		assert.True(t, last.dup && last.prior.source == "/in/B.mkv")
	})
}

func TestOrganize_StandbyPromotionDeterministic(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%v", force), func(t *testing.T) {
			org, fs := dupBatchFixture(t, "/in/C.mkv", "c-bytes")
			tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv")
			require.NoError(t, fs.Remove("/in/A.mkv"))
			_, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, force))
			require.Error(t, err)
			waitForClaimOwner(t, tracker, dupTarget, "/in/B.mkv")
			cDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/C.mkv", tracker, force))
			waitForWaiter(t, tracker, dupTarget, "/in/C.mkv")
			resB, err := org.Organize(context.Background(), dupSrcCmd("/in/B.mkv", tracker, force))
			require.NoError(t, err)
			require.True(t, resB.Moved)
			outC := <-cDone
			if force {
				assertDupSkip(t, outC, "already claimed by /in/B.mkv")
			} else {
				require.Error(t, outC.err)
				assert.Contains(t, filepath.ToSlash(outC.err.Error()), dupTarget)
			}
			assertFileContent(t, fs, dupTarget, "b-bytes")
			assertFileContent(t, fs, "/in/C.mkv", "c-bytes")
			assertSingleVideo(t, fs, dupTarget)
		})
	}
}

func TestDuplicateTracker_WaitHonorsCancellation(t *testing.T) {
	t.Run("cancelled mid-wait leaves queue", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv")
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		ctxB, cancelB := context.WithCancel(context.Background())
		chB := observeAsync(ctxB, tracker, dupPlanFor("/in/B.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		cancelB()
		out := <-chB
		assert.True(t, !out.dup && out.prior.source == "")
		assertQueue(t, tracker, dupKey, "/in/A.mkv", []string{"/in/C.mkv"}, nil)
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		assertQueue(t, tracker, dupKey, "/in/C.mkv", nil, nil)
		_, dup = tracker.observe(context.Background(), dupPlanFor("/in/C.mkv", dupKey))
		assert.False(t, dup)
		settleClaim(tracker, "/in/C.mkv", dupKey)
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/D.mkv", dupKey))
		assert.True(t, dup && prior.source == "/in/C.mkv")
	})

	t.Run("cancellation racing landed promotion", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv")
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		ctxB, cancelB := context.WithCancel(context.Background())
		chB := observeAsync(ctxB, tracker, dupPlanFor("/in/B.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		tracker.release(dupPlanFor("/in/A.mkv", dupKey))
		waitForClaimOwner(t, tracker, dupKey, "/in/B.mkv")
		cancelB()
		assert.False(t, (<-chB).dup)
		assertQueue(t, tracker, dupKey, "/in/B.mkv", nil, nil)
		tracker.release(dupPlanFor("/in/B.mkv", dupKey))
		_, _, _, present := claimQueueState(t, tracker, dupKey)
		assert.False(t, present)
		_, dup = tracker.observe(context.Background(), dupPlanFor("/in/C.mkv", dupKey))
		assert.False(t, dup)
		settleClaim(tracker, "/in/C.mkv", dupKey)
	})

	t.Run("cancelWaiterLocked tolerates unknown keys", func(t *testing.T) {
		forceCasePosture(t, true)
		tracker := NewDuplicateTracker(false)
		tracker.cancelWaiterLocked("/dest/lib/absent.mkv", "/in/x.mkv")
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		tracker.cancelWaiterLocked(tracker.keyLocked(dupKey), "/in/nobody.mkv")
		assertQueue(t, tracker, dupKey, "/in/A.mkv", nil, nil)
		settleClaim(tracker, "/in/A.mkv", dupKey)
	})
}

func TestOrganize_WaitCancellation(t *testing.T) {
	t.Run("cancelled mid-wait", func(t *testing.T) {
		org, fs := dupBatchFixture(t)
		tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
		ctxB, cancelB := context.WithCancel(context.Background())
		bDone := runOrganizeAsync(ctxB, org, dupSrcCmd("/in/B.mkv", tracker, false))
		waitForWaiter(t, tracker, dupTarget, "/in/B.mkv")
		cancelB()
		out := <-bDone
		require.ErrorIs(t, out.err, context.Canceled)
		assert.Nil(t, out.res)
		assertFileContent(t, fs, "/in/B.mkv", "b-bytes")
		assertExists(t, fs, dupTarget, false)
		assertQueue(t, tracker, dupTarget, "/in/A.mkv", nil, nil)
		resA, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, false))
		require.NoError(t, err)
		require.True(t, resA.Moved)
		assertFileContent(t, fs, dupTarget, "a-bytes")
	})

	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("promoted then cancelled force=%v", force), func(t *testing.T) {
			org, fs := dupBatchFixture(t, "/in/C.mkv", "c-bytes")
			tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv", "/in/C.mkv")
			require.NoError(t, fs.Remove("/in/A.mkv"))
			_, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, force))
			require.Error(t, err)
			waitForClaimOwner(t, tracker, dupTarget, "/in/B.mkv")
			ctxB, cancelB := context.WithCancel(context.Background())
			cancelB()
			resB, err := org.Organize(ctxB, dupSrcCmd("/in/B.mkv", tracker, force))
			require.ErrorIs(t, err, context.Canceled)
			assert.Nil(t, resB)
			assertExists(t, fs, dupTarget, false)
			assertFileContent(t, fs, "/in/B.mkv", "b-bytes")
			tracker.ReleaseAbandonedBy("/in/B.mkv")
			waitForClaimOwner(t, tracker, dupTarget, "/in/C.mkv")
			resC, err := org.Organize(context.Background(), dupSrcCmd("/in/C.mkv", tracker, force))
			require.NoError(t, err)
			require.True(t, resC.Moved)
			assertFileContent(t, fs, dupTarget, "c-bytes")
		})
	}
}

func TestDuplicateTracker_TerminalWaiting(t *testing.T) {
	t.Run("observer blocks until settled", func(t *testing.T) {
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv")
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		chB := observeAsync(context.Background(), tracker, dupPlanFor("/in/B.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		select {
		case out := <-chB:
			t.Fatalf("resolved early: %+v", out)
		default:
		}
		settleClaim(tracker, "/in/A.mkv", dupKey)
		out := <-chB
		assert.True(t, out.dup && out.prior.source == "/in/A.mkv")
	})

	t.Run("ReleaseAbandonedBy frees only open claims", func(t *testing.T) {
		var nilTracker *DuplicateTracker
		nilTracker.ReleaseAbandonedBy("/in/A.mkv")
		tracker := newPrimedTracker(t, true, dupKey, "/in/A.mkv", "/in/B.mkv")
		tracker.ReleaseAbandonedBy("")
		_, dup := tracker.observe(context.Background(), dupPlanFor("/in/A.mkv", dupKey))
		require.False(t, dup)
		tracker.ReleaseAbandonedBy("/in/foreign.mkv")
		chB := observeAsync(context.Background(), tracker, dupPlanFor("/in/B.mkv", dupKey))
		waitForWaiter(t, tracker, dupKey, "/in/B.mkv")
		select {
		case out := <-chB:
			t.Fatalf("foreign abandon disturbed owner: %+v", out)
		default:
		}
		tracker.ReleaseAbandonedBy("/in/A.mkv")
		assert.False(t, (<-chB).dup)
		settleClaim(tracker, "/in/B.mkv", dupKey)
		tracker.ReleaseAbandonedBy("/in/B.mkv")
		prior, dup := tracker.observe(context.Background(), dupPlanFor("/in/C.mkv", dupKey))
		assert.True(t, dup && prior.source == "/in/B.mkv")
	})
}

func TestOrganize_OwnerPanicAndWinnerSuccessLoserConflicts(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner panic force=%v", force), func(t *testing.T) {
			baseFS := afero.NewMemMapFs()
			seedMem(t, baseFS, map[string]string{"/in/A.mkv": "a-bytes", "/in/B.mkv": "b-bytes"})
			var armed atomic.Bool
			armed.Store(true)
			fsys := &hookFS{Fs: baseFS, mkdirAll: func(b afero.Fs, p string, perm os.FileMode) error {
				if strings.HasPrefix(filepath.ToSlash(p), "/dest") && armed.CompareAndSwap(true, false) {
					panic("mkdir boom")
				}
				return b.MkdirAll(p, perm)
			}}
			org := newOrg(fsys, operationmode.OperationModeOrganize, nil)
			tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
			bDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/B.mkv", tracker, force))
			waitForWaiter(t, tracker, dupTarget, "/in/B.mkv")
			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_, _ = org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, force))
			}()
			require.NotNil(t, <-panicked)
			outB := <-bDone
			require.NoError(t, outB.err)
			assert.True(t, outB.res.Moved && len(outB.res.Warnings) == 0)
			assertFileContent(t, baseFS, dupTarget, "b-bytes")
			assertFileContent(t, baseFS, "/in/A.mkv", "a-bytes")
		})

		t.Run(fmt.Sprintf("winner success loser conflicts force=%v", force), func(t *testing.T) {
			org, fs := dupBatchFixture(t)
			tracker := newPrimedTracker(t, true, dupTarget, "/in/A.mkv", "/in/B.mkv")
			bDone := runOrganizeAsync(context.Background(), org, dupSrcCmd("/in/B.mkv", tracker, force))
			waitForWaiter(t, tracker, dupTarget, "/in/B.mkv")
			resA, err := org.Organize(context.Background(), dupSrcCmd("/in/A.mkv", tracker, force))
			require.NoError(t, err)
			require.True(t, resA.Moved)
			outB := <-bDone
			if force {
				assertDupSkip(t, outB, "")
				assertFileContent(t, fs, dupTarget, "a-bytes")
			} else {
				require.Error(t, outB.err)
				assert.Contains(t, filepath.ToSlash(outB.err.Error()), dupTarget)
			}
		})
	}
}
