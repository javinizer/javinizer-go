package organizer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthScope_AuthorizedRefusals(t *testing.T) {
	cases := []struct {
		name    string
		run     func(t *testing.T, dir string) (error, string)
		wantErr string
	}{
		{"move onto symlink", func(t *testing.T, dir string) (error, string) {
			src, dst, foreign := filepath.Join(dir, "in", "m.mp4"), filepath.Join(dir, "out", "m", "m.mp4"), filepath.Join(dir, "real target")
			seedOS(t, map[string]string{src: "new", foreign: "foreign"})
			require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, os.Symlink(foreign, dst))
			plan := &OrganizePlan{Match: newMatch("m", src), SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: "m.mp4", WillMove: true, moveFiles: true, overwriteAuthorized: true}
			res, err := newOrganizeStrategy(afero.NewOsFs(), stdCfg(""), nil, &MemLinker{}).Execute(plan)
			assert.True(t, res != nil && res.Error != nil && !res.Moved)
			assertFileContent(t, afero.NewOsFs(), foreign, "foreign")
			return err, dst
		}, ""},
		{"in-place onto symlink", func(t *testing.T, dir string) (error, string) {
			src, dst, foreign := filepath.Join(dir, "in", "ABC-123.mp4"), filepath.Join(dir, "in", "ABC-123-renamed.mp4"), filepath.Join(dir, "foreign.mp4")
			seedOS(t, map[string]string{src: "mine", foreign: "foreign"})
			require.NoError(t, os.Symlink(foreign, dst))
			plan := &OrganizePlan{SourcePath: src, TargetDir: filepath.Dir(src), TargetPath: dst, TargetFile: "ABC-123-renamed.mp4", WillMove: true, overwriteAuthorized: true}
			_, err := newInPlaceNoRenameFolderStrategy(afero.NewOsFs(), stdCfg(""), nil, nil).Execute(plan)
			return err, dst
		}, ""},
		{"link onto empty dir", func(t *testing.T, dir string) (error, string) {
			src, dst := filepath.Join(dir, "in", "ABC-123.mp4"), filepath.Join(dir, "out", "ABC-123", "ABC-123.mp4")
			seedOS(t, map[string]string{src: "video"})
			require.NoError(t, os.MkdirAll(dst, 0o755))
			plan := &OrganizePlan{Match: newMatch("ABC-123", src), SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: "ABC-123.mp4", WillMove: true, LinkMode: LinkModeHard, overwriteAuthorized: true}
			_, err := newOrganizeStrategy(afero.NewOsFs(), stdCfg(""), nil, &MemLinker{}).Execute(plan)
			info, statErr := os.Stat(dst)
			require.NoError(t, statErr)
			assert.True(t, info.IsDir())
			return err, ""
		}, "not a regular file"},
		{"link onto symlink", func(t *testing.T, dir string) (error, string) {
			src, dst, foreign := filepath.Join(dir, "in", "ABC-123.mp4"), filepath.Join(dir, "out", "ABC-123", "ABC-123.mp4"), filepath.Join(dir, "foreign.mp4")
			seedOS(t, map[string]string{src: "mine", foreign: "foreign"})
			require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, os.Symlink(foreign, dst))
			plan := &OrganizePlan{Match: newMatch("ABC-123", src), SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: "ABC-123.mp4", WillMove: true, LinkMode: LinkModeHard, overwriteAuthorized: true}
			_, err := newOrganizeStrategy(afero.NewOsFs(), stdCfg(""), nil, &MemLinker{}).Execute(plan)
			return err, dst
		}, "regular file"},
		{"inner rollback on symlink", func(t *testing.T, dir string) (error, string) {
			oldDir, newDir := filepath.Join(dir, "mixed"), filepath.Join(dir, "ABC-123")
			seedOS(t, map[string]string{filepath.Join(oldDir, "ABC-123.mp4"): "mine", filepath.Join(oldDir, "foreign.mp4"): "foreign"})
			link := filepath.Join(oldDir, "ABC-123-new.mp4")
			require.NoError(t, os.Symlink(filepath.Join(oldDir, "foreign.mp4"), link))
			plan := &OrganizePlan{SourcePath: filepath.Join(oldDir, "ABC-123.mp4"), OldDir: oldDir, TargetDir: newDir, TargetFile: "ABC-123-new.mp4", WillMove: true, InPlace: true, IsDedicated: true, TargetPath: filepath.Join(newDir, "ABC-123-new.mp4"), Match: newMatch("ABC-123", filepath.Join(oldDir, "ABC-123.mp4")), overwriteAuthorized: true, Conflicts: []PlanConflict{}}
			_, err := newInPlaceStrategy(afero.NewOsFs(), stdCfg(""), nil, nil).Execute(plan)
			assertExists(t, afero.NewOsFs(), newDir, false)
			assertFileContent(t, afero.NewOsFs(), filepath.Join(oldDir, "ABC-123.mp4"), "mine")
			return err, link
		}, "symlink"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err, symlinkPath := tc.run(t, t.TempDir())
			require.Error(t, err)
			if tc.wantErr != "" {
				assert.Contains(t, err.Error(), tc.wantErr)
			}
			if symlinkPath != "" {
				assertSymlink(t, symlinkPath)
			}
		})
	}
}

func TestAuthScope_PlanKindMatrix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(dir string) string
		kinds []ConflictKind
	}{
		{"regular file + force", func(dir string) string {
			d := filepath.Join(dir, "t1")
			seedOS(t, map[string]string{filepath.Join(d, "m", "m.mp4"): "x"})
			return d
		}, nil},
		{"dir dest + force", func(dir string) string {
			d := filepath.Join(dir, "t2")
			seedOS(t, map[string]string{filepath.Join(d, "m"): "file at folder"})
			return d
		}, []ConflictKind{ConflictDirectory}},
		{"symlink + force", func(dir string) string {
			d := filepath.Join(dir, "t3")
			require.NoError(t, os.MkdirAll(filepath.Join(d, "m"), 0o755))
			require.NoError(t, os.Symlink(filepath.Join(dir, "dangling.mp4"), filepath.Join(d, "m", "m.mp4")))
			return d
		}, []ConflictKind{ConflictSymlink}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "in", "m.mp4")
			seedOS(t, map[string]string{src: "v"})
			plan, err := newOrganizeStrategy(afero.NewOsFs(), stdCfg(""), nil, &MemLinker{}).Plan(newMatch("m", src), &models.Movie{ID: "m"}, tc.plant(dir), true)
			require.NoError(t, err)
			var kinds []ConflictKind
			for _, c := range plan.Conflicts {
				kinds = append(kinds, c.Kind)
			}
			assert.Equal(t, tc.kinds, kinds)
		})
	}
}

func TestPlanCheckTargetConflict_DanglingViaStatFallback(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src", "m.mp4"), filepath.Join(dir, "dest", "m", "m.mp4")
	seedOS(t, map[string]string{src: "mine"})
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "dangling-target.mp4"), dst))
	conflicts := checkTargetConflict(plainStatFs{Fs: afero.NewOsFs()}, src, dst, true, true)
	require.Len(t, conflicts, 1)
	assert.Equal(t, ConflictSymlink, conflicts[0].Kind)
}

func TestMapNoReplaceRefusal(t *testing.T) {
	collision := mapNoReplaceRefusal(fmt.Errorf("wrapped: %w", fsutil.ErrPublishCollision), "/dst/x.mp4")
	require.ErrorContains(t, collision, "refusing to overwrite")
	assert.Contains(t, collision.Error(), "/dst/x.mp4")
	unsupported := mapNoReplaceRefusal(fmt.Errorf("wrapped: %w", fsutil.ErrPublishNoReplaceUnsupported), "/dst/x.mp4")
	require.ErrorContains(t, unsupported, "cannot express an atomic no-clobber write")
	assert.NotContains(t, unsupported.Error(), "refusing to overwrite")
	assert.NotContains(t, unsupported.Error(), "destination volume")
	plain := errors.New("io failure")
	assert.ErrorIs(t, mapNoReplaceRefusal(plain, "/dst/x.mp4"), plain)
	done := mapNoReplaceRefusal(fmt.Errorf("%w: cleanup: %w", fsutil.ErrPublishCompleted, fmt.Errorf("vacate: %w", fsutil.ErrPublishNoReplaceUnsupported)), "/dst/x.mp4")
	require.Error(t, done)
	assert.True(t, strings.HasPrefix(done.Error(), "published to destination but source cleanup refused"))
	assert.NotContains(t, done.Error(), "refusing to overwrite")
}

func TestHandleSubtitles_PublishRefusalMapsToSkip(t *testing.T) {
	for name, ferr := range map[string]error{
		"collision":   fmt.Errorf("publish: %w", fsutil.ErrPublishCollision),
		"unsupported": fmt.Errorf("publish: %w", fsutil.ErrPublishNoReplaceUnsupported),
		"realfailure": errors.New("disk read died"),
		"completed":   fmt.Errorf("%w: cleanup: %w", fsutil.ErrPublishCompleted, fsutil.ErrPublishCollision),
	} {
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			seedMem(t, fs, map[string]string{"/in/ABC-123.mp4": "v", "/in/ABC-123.srt": "srt"})
			o := NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)
			plan := &OrganizePlan{Match: newMatch("ABC-123", "/in/ABC-123.mp4"), SourcePath: "/in/ABC-123.mp4", TargetDir: "/out", TargetFile: "ABC-123.mp4", TargetPath: "/out/ABC-123.mp4", WillMove: true}
			res := &OrganizeResult{}
			o.handleSubtitles(plan, res, subtitleInstall{op: func(afero.Fs, string, string) error { return ferr }})
			require.Len(t, res.Subtitles, 1)
			sub := res.Subtitles[0]
			switch name {
			case "realfailure":
				require.ErrorContains(t, sub.Error, "failed to handle subtitle")
			case "completed":
				assert.False(t, sub.Moved || sub.Skipped)
				require.ErrorContains(t, sub.Error, "both copies retained")
			default:
				assert.True(t, sub.Skipped && !sub.Moved && sub.Error == nil)
			}
		})
	}
}

func TestConcurrentSameDestinationCollisions(t *testing.T) {
	t.Run("organize 10 workers exactly one wins", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		org := newOrg(fs, operationmode.OperationModeOrganize, nil)
		const workers = 10
		var okCount, failCount atomic.Int64
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				src := fmt.Sprintf("/incoming/IPX-123-%02d.mp4", i)
				if err := afero.WriteFile(fs, src, []byte(fmt.Sprintf("part-%d", i)), 0o644); err != nil {
					t.Errorf("write: %v", err)
					return
				}
				if _, err := org.Organize(context.Background(), newCmd("IPX-123", src, "/sorted", true)); err != nil {
					failCount.Add(1)
				} else {
					okCount.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		assert.Equal(t, int64(1), okCount.Load())
		assert.Equal(t, int64(workers-1), failCount.Load())
		entries, err := afero.ReadDir(fs, "/sorted/IPX-123")
		require.NoError(t, err)
		require.Len(t, entries, 1)
		data, err := afero.ReadFile(fs, "/sorted/IPX-123/IPX-123.mp4")
		require.NoError(t, err)
		assert.Contains(t, string(data), "part-")
	})

	t.Run("in-place sibling dir rename collision", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		strategy := newInPlaceStrategy(fs, stdCfg(operationmode.OperationModeInPlace), nil, nil)
		seedMem(t, fs, map[string]string{"/a/old/ABC-555.mp4": "a-content", "/b/old/ABC-555.mp4": "b-content"})
		mk := func(old string) *OrganizePlan {
			return &OrganizePlan{SourcePath: old + "/ABC-555.mp4", TargetDir: "/a/new", TargetFile: "ABC-555.mp4", TargetPath: "/a/new/ABC-555.mp4", WillMove: true, InPlace: true, OldDir: old, Match: newMatch("", old+"/ABC-555.mp4")}
		}
		var wg sync.WaitGroup
		start, outs := make(chan struct{}), make([]applyOutcome, 2)
		for i, old := range []string{"/a/old", "/b/old"} {
			wg.Add(1)
			go func(i int, old string) {
				defer wg.Done()
				<-start
				r, err := strategy.Execute(mk(old))
				outs[i] = applyOutcome{r, err}
			}(i, old)
		}
		close(start)
		wg.Wait()
		ok := func(o applyOutcome) bool { return o.err == nil && o.res != nil && o.res.Moved }
		require.NotEqual(t, ok(outs[0]), ok(outs[1]))
		data, err := afero.ReadFile(fs, "/a/new/ABC-555.mp4")
		require.NoError(t, err)
		assert.Contains(t, [][]byte{[]byte("a-content"), []byte("b-content")}, data)
		if ok(outs[0]) {
			assertFileContent(t, fs, "/b/old/ABC-555.mp4", "b-content")
		} else {
			assertFileContent(t, fs, "/a/old/ABC-555.mp4", "a-content")
		}
	})

	t.Run("undetected multipart siblings serialize", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID><IF:MULTIPART>-pt<PART></IF>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}
		strategy := NewOrganizer(fs, cfg, nil, nil).strategyFromType(strategyOrganize)
		movie := testutil.NewMovieBuilder().WithID("IPX-535").Build()
		const parts = 7
		plans := make([]*OrganizePlan, parts)
		for i := 1; i <= parts; i++ {
			src := fmt.Sprintf("/incoming/IPX-535-x%d.mp4", i)
			seedMem(t, fs, map[string]string{src: fmt.Sprintf("part-%d", i)})
			p, err := strategy.Plan(newMatch("IPX-535", src), movie, "/sorted", false)
			require.NoError(t, err)
			plans[i-1] = p
		}
		var wg sync.WaitGroup
		start, outs := make(chan struct{}), make([]applyOutcome, parts)
		for i := 0; i < parts; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				r, err := strategy.Execute(plans[i])
				outs[i] = applyOutcome{r, err}
			}(i)
		}
		close(start)
		wg.Wait()
		moved := 0
		for _, o := range outs {
			if o.err == nil && o.res != nil && o.res.Moved {
				moved++
			}
		}
		assert.Equal(t, 1, moved)
		winnerDest, err := afero.ReadFile(fs, "/sorted/IPX-535/IPX-535.mp4")
		require.NoError(t, err)
		winnerIdx := -1
		for i := 1; i <= parts; i++ {
			if string(winnerDest) == fmt.Sprintf("part-%d", i) {
				winnerIdx = i
			}
		}
		require.NotEqual(t, -1, winnerIdx)
		for i := 1; i <= parts; i++ {
			if i != winnerIdx {
				assertFileContent(t, fs, fmt.Sprintf("/incoming/IPX-535-x%d.mp4", i), fmt.Sprintf("part-%d", i))
			}
		}
		entries, err := afero.ReadDir(fs, "/sorted/IPX-535")
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "IPX-535.mp4", entries[0].Name())
	})
}

func TestOrganize_DanglingSymlink_Conflicts(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "IPX-123.mp4"), filepath.Join(dir, "out", "IPX-123", "IPX-123.mp4")
	seedOS(t, map[string]string{src: "mine"})
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "does-not-exist.mp4"), dst))
	res, err := newOrg(afero.NewOsFs(), operationmode.OperationModeOrganize, nil).Organize(context.Background(), newCmd("IPX-123", src, filepath.Join(dir, "out"), true))
	require.Error(t, err)
	require.Nil(t, res)
	assert.Contains(t, filepath.ToSlash(err.Error()), filepath.ToSlash(dst))
	assertSymlink(t, dst)
	assertFileContent(t, afero.NewOsFs(), src, "mine")
}

func assertBlocksUntil(t *testing.T, fn, release func(), msg string) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
		t.Fatal(msg)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	waitChan(t, done, "lock waiter starved")
}

func waitChan(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
	}
}

func runAsync(fn func()) <-chan struct{} {
	ch := make(chan struct{})
	go func() { fn(); close(ch) }()
	return ch
}

func TestDestAndDirLocks(t *testing.T) {
	t.Run("churn and serialized waiters", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 100; j++ {
					_ = withDestFileLock(fmt.Sprintf("/dst-%d", j%25), func() error { return nil })
				}
			}()
		}
		wg.Wait()
		waitChan(t, runAsync(func() { _ = withDestFileLock("/dst-1", func() error { return nil }) }), "churned key starved")

		var inFlight, maxSeen atomic.Int32
		executed, start := make(chan int, 4), make(chan struct{})
		for i := 1; i <= 4; i++ {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				<-start
				_ = withDestFileLock("/x-child", func() error {
					cur := inFlight.Add(1)
					for m := maxSeen.Load(); cur > m && !maxSeen.CompareAndSwap(m, cur); m = maxSeen.Load() {
					}
					time.Sleep(time.Millisecond)
					inFlight.Add(-1)
					executed <- n
					return nil
				})
			}(i)
		}
		close(start)
		wg.Wait()
		close(executed)
		assert.Equal(t, int32(1), maxSeen.Load())
		assert.Len(t, executed, 4)
	})

	t.Run("dir exclusive vs shared and churn", func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		exDone := runAsync(func() {
			_ = withDestDirExclusiveLock("/target-dir", func() error { close(held); <-release; return nil })
		})
		<-held
		assertBlocksUntil(t, func() { _ = withDestDirSharedLock("/target-dir", func() error { return nil }) }, func() { close(release); <-exDone }, "shared entered during exclusive")

		var inFlight, maxSeen atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_ = withDestDirSharedLock("/target-dir", func() error {
					cur := inFlight.Add(1)
					for m := maxSeen.Load(); cur > m && !maxSeen.CompareAndSwap(m, cur); m = maxSeen.Load() {
					}
					time.Sleep(2 * time.Millisecond)
					inFlight.Add(-1)
					return nil
				})
			}()
		}
		close(start)
		wg.Wait()
		assert.Greater(t, maxSeen.Load(), int32(1))

		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				_ = withDestDirSharedLock(fmt.Sprintf("/evictable-%d", n), func() error { return nil })
			}(i)
		}
		wg.Wait()
		waitChan(t, runAsync(func() { _ = withDestDirExclusiveLock("/evictable-1", func() error { return nil }) }), "exclusive dir lock starved")
	})

	t.Run("shared registry and case variants", func(t *testing.T) {
		rel := fsutil.SharedDestLocks().Acquire("/phase-d-unify/file.mp4")
		assertBlocksUntil(t, func() { _ = withDestFileLock("/phase-d-unify/file.mp4", func() error { return nil }) }, rel, "bypassed shared registry")
		rel = fsutil.SharedDestLocks().Acquire("/PHASE-D-CASE/Movie.MKV")
		assertBlocksUntil(t, func() { _ = withDestFileLock("/phase-d-case/movie.mkv", func() error { return nil }) }, rel, "case spelling bypassed lock")

		rel = fsutil.SharedDestLocks().AcquireDirExclusive("/phase-d-unify/dir")
		exB := runAsync(func() { _ = withDestDirExclusiveLock("/phase-d-unify/dir", func() error { return nil }) })
		shB := runAsync(func() { _ = withDestDirSharedLock("/phase-d-unify/dir", func() error { return nil }) })
		select {
		case <-exB:
			t.Fatal("exclusive entered")
		case <-shB:
			t.Fatal("shared entered")
		case <-time.After(100 * time.Millisecond):
		}
		rel()
		waitChan(t, exB, "exclusive never acquired")
		waitChan(t, shB, "shared never acquired")

		shRel := fsutil.SharedDestLocks().AcquireDirShared("/phase-d-unify/dir2")
		waitChan(t, runAsync(func() { _ = withDestDirSharedLock("/phase-d-unify/dir2", func() error { return nil }) }), "shared blocked")
		waitChan(t, runAsync(func() { _ = withDestFileLock("/phase-d-unify/dir2/file.mp4", func() error { return nil }) }), "child blocked")
		assertBlocksUntil(t, func() { _ = withDestDirExclusiveLock("/phase-d-unify/dir2", func() error { return nil }) }, shRel, "exclusive entered during shared")
	})

	t.Run("nested and degenerate no deadlock", func(t *testing.T) {
		const dir = "/phase-d-nest"
		file := filepath.Join(dir, "movie.mkv")
		start, done := make(chan struct{}), make(chan struct{}, 16)
		for i := 0; i < 8; i++ {
			for _, lf := range []func(string, func() error) error{withDestDirSharedLock, withDestDirExclusiveLock} {
				go func(lf func(string, func() error) error) {
					<-start
					_ = lf(dir, func() error { return withDestFileLock(file, func() error { return nil }) })
					done <- struct{}{}
				}(lf)
			}
		}
		close(start)
		for i := 0; i < 16; i++ {
			waitChan(t, done, "nested lock deadlocked")
		}
		for _, lf := range []func(string, func() error) error{withDestDirExclusiveLock, withDestDirSharedLock} {
			waitChan(t, runAsync(func() {
				_ = lf("/phase-d-degenerate", func() error { return withDestFileLock("/phase-d-degenerate/", func() error { return nil }) })
			}), "degenerate lock deadlocked")
		}
	})
}

func mkInPlacePlan(oldDir, targetDir string) *OrganizePlan {
	return &OrganizePlan{SourcePath: oldDir + "/v.mp4", TargetDir: targetDir, TargetFile: "v.mp4", TargetPath: targetDir + "/v.mp4", WillMove: true, InPlace: true, OldDir: oldDir, Match: newMatch("", oldDir+"/v.mp4")}
}

func TestStatFallbackAndInPlaceConflicts(t *testing.T) {
	t.Run("refuseExistingDestination dangling symlink fallback", func(t *testing.T) {
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "src.mp4"), filepath.Join(dir, "dst.mp4")
		seedOS(t, map[string]string{src: "mine"})
		require.NoError(t, os.Symlink(filepath.Join(dir, "gone.mp4"), dst))
		for name, fs := range map[string]afero.Fs{"didLstat=false": newForceStatFallbackFS(afero.NewOsFs()), "no Lstater": plainStatFs{afero.NewOsFs()}} {
			identical, sameIn, err := refuseExistingDestination(fs, src, dst)
			require.ErrorContains(t, err, "refusing to overwrite", name)
			assert.False(t, identical || sameIn, name)
		}
	})

	t.Run("pathExistsBestEffort legs", func(t *testing.T) {
		dir := t.TempDir()
		seedOS(t, map[string]string{filepath.Join(dir, "real.txt"): "x"})
		ok, err := pathExistsBestEffort(plainStatFs{afero.NewOsFs()}, filepath.Join(dir, "real.txt"))
		require.NoError(t, err)
		assert.True(t, ok)
		permErr := errors.New("permission denied")
		ok, err = pathExistsBestEffort(plainStatFs{newFailStatPathsFS(afero.NewMemMapFs(), map[string]error{"/boom.txt": permErr}, nil)}, "/boom.txt")
		require.ErrorIs(t, err, permErr)
		assert.False(t, ok)
	})

	t.Run("in-place target dir symlink refused", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation needs privileges on windows CI")
		}
		dir := t.TempDir()
		realDir, oldDir := filepath.Join(dir, "real"), filepath.Join(dir, "old")
		require.NoError(t, os.MkdirAll(realDir, 0o755))
		seedOS(t, map[string]string{filepath.Join(oldDir, "v.mp4"): "v"})
		symlinkDir, danglingDir := filepath.Join(dir, "link"), filepath.Join(dir, "dangling")
		require.NoError(t, os.Symlink(realDir, symlinkDir))
		require.NoError(t, os.Symlink(filepath.Join(dir, "gone"), danglingDir))
		cfg := stdCfg(operationmode.OperationModeInPlace)
		for _, tc := range []struct {
			fs  afero.Fs
			dir string
		}{{newForceStatFallbackFS(afero.NewOsFs()), danglingDir}, {plainStatFs{afero.NewOsFs()}, symlinkDir}} {
			_, err := newInPlaceStrategy(tc.fs, cfg, nil, nil).Execute(mkInPlacePlan(oldDir, tc.dir))
			require.ErrorContains(t, err, "target directory is a symlink")
		}
	})

	t.Run("in-place target dir check error surfaces", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/old/v.mp4": "v"})
		bad := newFailStatPathsFS(fs, map[string]error{normKey("/new"): errors.New("permission denied")}, nil)
		_, err := newInPlaceStrategy(bad, stdCfg(operationmode.OperationModeInPlace), nil, nil).Execute(mkInPlacePlan("/old", "/new"))
		require.ErrorContains(t, err, "failed to check target directory")
	})

	t.Run("in-place inner rename fails rollback succeeds", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{"/old/ABC-777.mp4": "mine"})
		hook := newRenamePolicyFS(base, func(o, n string) bool {
			return normKey(o) == "/new/ABC-777.mp4" && normKey(n) == "/new/ABC-777-renamed.mp4"
		})
		plan := mkInPlacePlan("/old", "/new")
		plan.SourcePath, plan.TargetFile, plan.TargetPath, plan.Match = "/old/ABC-777.mp4", "ABC-777-renamed.mp4", "/new/ABC-777-renamed.mp4", newMatch("", "/old/ABC-777.mp4")
		_, err := newInPlaceStrategy(hook, stdCfg(operationmode.OperationModeInPlace), nil, nil).Execute(plan)
		require.ErrorContains(t, err, "failed to rename file after directory rename")
	})

	t.Run("link mode authorized remove failure", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		seedMem(t, mem, map[string]string{"/src/IPX-123.mp4": "new", "/dest/IPX-123/IPX-123.mp4": "old"})
		s := newOrganizeStrategy(mem, stdCfg(operationmode.OperationModeOrganize), nil, &MemLinker{})
		plan, err := s.Plan(newMatch("IPX-123", "/src/IPX-123.mp4"), testutil.NewMovieBuilder().WithID("IPX-123").Build(), "/dest", true)
		require.NoError(t, err)
		plan.moveFiles, plan.LinkMode, plan.Conflicts = false, LinkModeHard, nil
		s.fs = &hookFS{Fs: mem, remove: func(b afero.Fs, name string) error {
			if normKey(name) == "/dest/IPX-123/IPX-123.mp4" {
				return errors.New("injected remove failure")
			}
			return b.Remove(name)
		}}
		_, err = s.Execute(plan)
		require.ErrorContains(t, err, "failed to prepare target path for link")
	})

	t.Run("link mode same inode idempotent", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("hardlink semantics differ on windows CI")
		}
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "src.mp4"), filepath.Join(dir, "alias.mp4")
		seedOS(t, map[string]string{src: "video"})
		require.NoError(t, os.Link(src, dst))
		for _, mode := range []LinkMode{LinkModeHard, LinkModeNone} {
			ml := &MemLinker{}
			plan := &OrganizePlan{SourcePath: src, TargetDir: dir, TargetFile: "alias.mp4", TargetPath: dst, WillMove: true, LinkMode: mode, Match: newMatch("", src)}
			res, err := newOrganizeStrategy(afero.NewOsFs(), stdCfg(operationmode.OperationModeOrganize), nil, ml).Execute(plan)
			require.NoError(t, err)
			assert.True(t, res != nil && len(ml.Links) == 0)
			assertFileContent(t, afero.NewOsFs(), src, "video")
		}
	})

	t.Run("subtitle stat failure surfaced", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		seedMem(t, mem, map[string]string{"/src/IPX-535.mp4": "video", "/src/IPX-535.srt": "subtitle"})
		fs := newFailStatPathsFS(mem, map[string]error{normKey("/dest/IPX-535/IPX-535.srt"): errors.New("permission denied")}, nil)
		cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}
		res, err := NewOrganizer(fs, cfg, nil, nil).Organize(context.Background(), newCmd("IPX-535", "/src/IPX-535.mp4", "/dest", true))
		require.NoError(t, err)
		require.Len(t, res.Subtitles, 1)
		require.ErrorContains(t, res.Subtitles[0].Error, "failed to check subtitle destination")
		assert.False(t, res.Subtitles[0].Moved || res.Subtitles[0].Skipped)
	})

	t.Run("in-place conflict when old dir stat fails", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		seedMem(t, mem, map[string]string{"/source/old-name/ABC-123.mp4": "video"})
		require.NoError(t, mem.MkdirAll("/source/ABC-123", 0o777))
		fs := newFailStatPathsFS(mem, map[string]error{normKey("/source/old-name"): errors.New("injected stat failure")}, nil)
		plan, err := newInPlaceStrategy(fs, stdCfg(operationmode.OperationModeInPlace), mustMatcher(t), nil).Plan(newMatch("ABC-123", "/source/old-name/ABC-123.mp4"), &models.Movie{ID: "ABC-123"}, "/dest", false)
		require.NoError(t, err)
		require.True(t, plan.InPlace)
		assert.Contains(t, plan.Conflicts, PlanConflict{Path: filepath.FromSlash("/source/ABC-123"), Kind: ConflictDirectory})
	})

	t.Run("in-place inner target same inode through symlink is no-op", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation needs privileges on windows CI")
		}
		dir := t.TempDir()
		oldDir, newDir, alias := filepath.Join(dir, "old"), filepath.Join(dir, "new"), filepath.Join(dir, "alias")
		seedOS(t, map[string]string{filepath.Join(oldDir, "v.mp4"): "video"})
		require.NoError(t, os.Symlink(newDir, alias))
		plan := mkInPlacePlan(oldDir, newDir)
		plan.TargetPath = filepath.Join(alias, "v.mp4")
		res, err := newInPlaceStrategy(afero.NewOsFs(), stdCfg(operationmode.OperationModeInPlace), nil, nil).Execute(plan)
		require.NoError(t, err)
		require.NotNil(t, res)
		assertFileContent(t, afero.NewOsFs(), filepath.Join(newDir, "v.mp4"), "video")
		link, err := os.Readlink(alias)
		require.NoError(t, err)
		assert.Equal(t, newDir, link)
	})

	t.Run("in-place dedication scan error propagates", func(t *testing.T) {
		injErr := errors.New("injected readdir failure")
		mem := afero.NewMemMapFs()
		seedMem(t, mem, map[string]string{"/src/ABC-123/ABC-123.mp4": "v"})
		fs := newFailStatPathsFS(mem, nil, map[string]error{normKey("/src/ABC-123"): injErr})
		_, err := newInPlaceStrategy(fs, stdCfg(operationmode.OperationModeInPlace), mustMatcher(t), nil).Plan(newMatch("ABC-123", "/src/ABC-123/ABC-123.mp4"), &models.Movie{ID: "ABC-123"}, "/dest", false)
		require.ErrorIs(t, err, injErr)
	})
}
