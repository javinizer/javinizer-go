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
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMapNoReplaceRefusal(t *testing.T) {
	collision := mapNoReplaceRefusal(fmt.Errorf("wrapped: %w", fsutil.ErrPublishCollision), "/dst/x.mp4")
	require.Error(t, collision)
	assert.Contains(t, collision.Error(), "refusing to overwrite")
	assert.Contains(t, collision.Error(), "/dst/x.mp4")

	unsupported := mapNoReplaceRefusal(fmt.Errorf("wrapped: %w", fsutil.ErrPublishNoReplaceUnsupported), "/dst/x.mp4")
	require.Error(t, unsupported)
	assert.Contains(t, unsupported.Error(), "cannot express an atomic no-clobber write")
	assert.NotContains(t, unsupported.Error(), "refusing to overwrite")
	assert.NotContains(t, unsupported.Error(), "destination volume")

	plain := errors.New("io failure")
	assert.ErrorIs(t, mapNoReplaceRefusal(plain, "/dst/x.mp4"), plain)

	completed := fmt.Errorf("%w: cleanup: %w", fsutil.ErrPublishCompleted, fmt.Errorf("vacate: %w", fsutil.ErrPublishNoReplaceUnsupported))
	done := mapNoReplaceRefusal(completed, "/dst/x.mp4")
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
			require.NoError(t, fs.MkdirAll("/in", 0o755))
			require.NoError(t, afero.WriteFile(fs, "/in/ABC-123.mp4", []byte("v"), 0o644))
			require.NoError(t, afero.WriteFile(fs, "/in/ABC-123.srt", []byte("srt"), 0o644))

			o := NewOrganizer(fs, &Config{
				MoveSubtitles:      true,
				SubtitleExtensions: []string{".srt"},
			}, nil, nil)

			plan := &OrganizePlan{
				Match: models.FileMatchInfo{
					MovieID: "ABC-123",
					Path:    "/in/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4",
				},
				SourcePath: "/in/ABC-123.mp4",
				TargetDir:  "/out",
				TargetFile: "ABC-123.mp4",
				TargetPath: "/out/ABC-123.mp4",
				WillMove:   true,
			}
			result := &OrganizeResult{}

			o.handleSubtitles(plan, result, subtitleInstall{op: func(afero.Fs, string, string) error { return ferr }})

			require.Len(t, result.Subtitles, 1)
			sr := result.Subtitles[0].SubtitleMove
			if name == "realfailure" {
				assert.Contains(t, result.Subtitles[0].Error.Error(), "failed to handle subtitle")
			} else if name == "completed" {
				assert.False(t, result.Subtitles[0].Moved)
				assert.False(t, result.Subtitles[0].Skipped)
				require.Error(t, result.Subtitles[0].Error)
				assert.Contains(t, result.Subtitles[0].Error.Error(), "both copies retained")
			} else {
				assert.True(t, result.Subtitles[0].Skipped)
				assert.False(t, sr.Moved)
				assert.Nil(t, result.Subtitles[0].Error)
			}
		})
	}
}

func TestOrganizeStrategy_Execute_ConcurrentSameDestination_ExactlyOneWins(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	movie := testutil.NewMovieBuilder().WithID("IPX-123").Build()

	const workers = 10
	var okCount, failCount int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			src := fmt.Sprintf("/incoming/IPX-123-%02d.mp4", i)
			if err := afero.WriteFile(fs, src, []byte(fmt.Sprintf("part-%d", i)), 0644); err != nil {
				t.Errorf("write: %v", err)
				return
			}
			match := models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: "IPX-123"}
			_, err := org.Organize(context.Background(), OrganizeCmd{
				Match: match, Movie: movie, DestDir: "/sorted", MoveFiles: true,
			})
			if err != nil {
				atomic.AddInt64(&failCount, 1)
			} else {
				atomic.AddInt64(&okCount, 1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int64(1), atomic.LoadInt64(&okCount))
	assert.Equal(t, int64(workers-1), atomic.LoadInt64(&failCount))

	entries, err := afero.ReadDir(fs, "/sorted/IPX-123")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	data, err := afero.ReadFile(fs, "/sorted/IPX-123/IPX-123.mp4")
	require.NoError(t, err)
	assert.Contains(t, string(data), "part-")
}

func TestOrganize_DanglingSymlink_Conflicts(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "IPX-123.mp4")
	dst := filepath.Join(dir, "out", "IPX-123", "IPX-123.mp4")
	require.NoError(t, os.WriteFile(src, []byte("mine"), 0644))
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "does-not-exist.mp4"), dst))

	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}
	org := NewOrganizer(fs, cfg, nil, nil)
	movie := testutil.NewMovieBuilder().WithID("IPX-123").Build()
	match := models.FileMatchInfo{Path: src, Name: "IPX-123.mp4", Extension: ".mp4", MovieID: "IPX-123"}

	result, err := org.Organize(context.Background(), OrganizeCmd{
		Match: match, Movie: movie, DestDir: filepath.Join(dir, "out"), MoveFiles: true,
	})
	require.Error(t, err)
	require.Nil(t, result)
	assert.Contains(t, filepath.ToSlash(err.Error()), filepath.ToSlash(dst))

	info, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
	srcData, _ := os.ReadFile(src)
	assert.Equal(t, []byte("mine"), srcData)
}

func TestInPlaceStrategy_SiblingCollision_NeverIllegalClobber(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	strategy := newInPlaceStrategy(fs, cfg, nil, nil)

	require.NoError(t, afero.WriteFile(fs, "/a/old/ABC-555.mp4", []byte("a-content"), 0644))
	require.NoError(t, afero.WriteFile(fs, "/b/old/ABC-555.mp4", []byte("b-content"), 0644))

	mk := func(old string) *OrganizePlan {
		return &OrganizePlan{
			SourcePath: old + "/ABC-555.mp4",
			TargetDir:  "/a/new",
			TargetFile: "ABC-555.mp4",
			TargetPath: "/a/new/ABC-555.mp4",
			WillMove:   true,
			InPlace:    true,
			OldDir:     old,
			Match:      models.FileMatchInfo{Path: old + "/ABC-555.mp4", Name: "ABC-555.mp4"},
		}
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	var mu sync.Mutex
	var r1, r2 *OrganizeResult
	var err1, err2 error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		r, err := strategy.Execute(mk("/a/old"))
		mu.Lock()
		r1, err1 = r, err
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		<-start
		r, err := strategy.Execute(mk("/b/old"))
		mu.Lock()
		r2, err2 = r, err
		mu.Unlock()
	}()
	close(start)
	wg.Wait()

	succeeded, failed := 0, 0
	for _, okres := range []bool{err1 == nil && r1 != nil && r1.Moved, err2 == nil && r2 != nil && r2.Moved} {
		if okres {
			succeeded++
		} else {
			failed++
		}
	}
	assert.Equal(t, 1, succeeded, "exactly one dir rename succeeds")
	assert.Equal(t, 1, failed, "the other refuses")

	data, err := afero.ReadFile(fs, "/a/new/ABC-555.mp4")
	require.NoError(t, err)
	assert.Contains(t, [][]byte{[]byte("a-content"), []byte("b-content")}, data, "winner content intact")
	if err1 == nil && r1 != nil && r1.Moved {
		loser, err := afero.ReadFile(fs, "/b/old/ABC-555.mp4")
		require.NoError(t, err, "loser source preserved in its original directory")
		assert.Equal(t, loser, []byte("b-content"))
	} else {
		loser, err := afero.ReadFile(fs, "/a/old/ABC-555.mp4")
		require.NoError(t, err, "loser source preserved in its original directory")
		assert.Equal(t, loser, []byte("a-content"))
	}
}

func TestLockRegistry_ChurnThroughSharedRegistry(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				dst := fmt.Sprintf("/dst-%d", j%25)
				_ = withDestFileLock(dst, func() error { return nil })
			}
		}(i)
	}
	wg.Wait()
	done := make(chan struct{})
	go func() {
		_ = withDestFileLock("/dst-1", func() error { return nil })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a churned destination key must be handed out again once traffic drains")
	}
}

func TestLockRegistry_WaiterQueuedSerialized(t *testing.T) {
	var inFlight atomic.Int32
	var maxSeen atomic.Int32
	executed := make(chan int, 4)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 1; i <= 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			<-start
			_ = withDestFileLock("/x-child", func() error {
				cur := inFlight.Add(1)
				for {
					m := maxSeen.Load()
					if cur <= m || maxSeen.CompareAndSwap(m, cur) {
						break
					}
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
	assert.Equal(t, int32(1), maxSeen.Load(), "critical sections under one key must never overlap")
	count := 0
	for range executed {
		count++
	}
	assert.Equal(t, 4, count, "every queued waiter must be served exactly once")
}

func TestDirOperationLocks_ExclusiveExcludesShared(t *testing.T) {
	held := make(chan struct{})
	release := make(chan struct{})
	exclusiveDone := make(chan struct{})
	go func() {
		defer close(exclusiveDone)
		_ = withDestDirExclusiveLock("/target-dir", func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held

	sharedEntered := make(chan struct{})
	go func() {
		defer close(sharedEntered)
		_ = withDestDirSharedLock("/target-dir", func() error { return nil })
	}()

	select {
	case <-sharedEntered:
		t.Fatal("shared child lock entered while the exclusive directory rename was held")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-exclusiveDone
	select {
	case <-sharedEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("shared child lock never entered after the exclusive holder released")
	}
}

func TestDirOperationLocks_SharedChildrenRunInParallel(t *testing.T) {
	var inFlight atomic.Int32
	var maxSeen atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_ = withDestDirSharedLock("/target-dir", func() error {
				cur := inFlight.Add(1)
				for {
					m := maxSeen.Load()
					if cur <= m || maxSeen.CompareAndSwap(m, cur) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
				inFlight.Add(-1)
				return nil
			})
		}()
	}
	close(start)
	wg.Wait()
	assert.Greater(t, maxSeen.Load(), int32(1), "shared directory locks must permit concurrent child writes (batch copy throughput)")
}

func TestDirOperationLocks_DrainedSharedChurnAdmitsExclusive(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = withDestDirSharedLock(fmt.Sprintf("/evictable-%d", n), func() error { return nil })
		}(i)
	}
	wg.Wait()
	done := make(chan struct{})
	go func() {
		_ = withDestDirExclusiveLock("/evictable-1", func() error { return nil })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("exclusive directory lock starved after shared child traffic drained")
	}
}

func TestOrganize_UndetectedMultipartSiblings_ConcurrentPlansSerialize(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID><IF:MULTIPART>-pt<PART></IF>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	movie := testutil.NewMovieBuilder().WithID("IPX-535").Build()
	strategy := org.strategyFromType(strategyOrganize)

	const parts = 7
	plans := make([]*OrganizePlan, parts)
	for i := 1; i <= parts; i++ {
		src := fmt.Sprintf("/incoming/IPX-535-x%d.mp4", i)
		require.NoError(t, afero.WriteFile(fs, src, []byte(fmt.Sprintf("part-%d", i)), 0644))
		match := models.FileMatchInfo{
			Path: src, Name: fmt.Sprintf("IPX-535-x%d.mp4", i), Extension: ".mp4",
			MovieID: "IPX-535",
		}
		p, err := strategy.Plan(match, movie, "/sorted", false)
		require.NoError(t, err)
		plans[i-1] = p
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]*OrganizeResult, parts)
	errs := make([]error, parts)
	for i := 0; i < parts; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = strategy.Execute(plans[idx])
		}(i)
	}
	close(start)
	wg.Wait()

	moved := 0
	for i := range errs {
		if errs[i] == nil && results[i] != nil && results[i].Moved {
			moved++
		}
	}
	assert.Equal(t, 1, moved, "exactly one racing part may occupy the shared destination")

	winnerDest, derr := afero.ReadFile(fs, "/sorted/IPX-535/IPX-535.mp4")
	require.NoError(t, derr, "shared destination must exist and be readable after one winner moves in")
	winnerIdx := -1
	for i := 1; i <= parts; i++ {
		if string(winnerDest) == fmt.Sprintf("part-%d", i) {
			winnerIdx = i
			break
		}
	}
	require.NotEqual(t, -1, winnerIdx, "destination bytes must be exactly one part's payload — any mixture or foreign bytes means a clobber")

	preserved := 0
	for i := 1; i <= parts; i++ {
		if i == winnerIdx {
			continue
		}
		data, err := afero.ReadFile(fs, fmt.Sprintf("/incoming/IPX-535-x%d.mp4", i))
		if err == nil && string(data) == fmt.Sprintf("part-%d", i) {
			preserved++
		}
	}
	assert.Equal(t, parts-1, preserved, "all losing parts must remain at their source paths with original bytes")

	entries, err := afero.ReadDir(fs, "/sorted/IPX-535")
	require.NoError(t, err)
	require.Len(t, entries, 1, "shared destination holds exactly one file")
	assert.Equal(t, "IPX-535.mp4", entries[0].Name())
}

func TestDestLocks_FileLockSharesProcessRegistry(t *testing.T) {
	release := fsutil.SharedDestLocks().Acquire("/phase-d-unify/file.mp4")
	held := true
	defer func() {
		if held {
			release()
		}
	}()

	blocked := make(chan struct{})
	go func() {
		_ = withDestFileLock("/phase-d-unify/file.mp4", func() error { return nil })
		close(blocked)
	}()
	select {
	case <-blocked:
		t.Fatal("organizer file lock bypassed the shared destination registry")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	held = false
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("organizer file lock never acquired after registry release")
	}
}

func TestDestLocks_FileLockContendsAcrossCaseSpellings(t *testing.T) {
	release := fsutil.SharedDestLocks().Acquire("/PHASE-D-CASE/Movie.MKV")
	blocked := make(chan struct{})
	go func() {
		_ = withDestFileLock("/phase-d-case/movie.mkv", func() error { return nil })
		close(blocked)
	}()
	select {
	case <-blocked:
		t.Fatal("case spelling variant bypassed the shared destination lock")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("organizer file lock never acquired after case-variant release")
	}
}

func TestDestLocks_DirLocksShareProcessRegistry(t *testing.T) {
	release := fsutil.SharedDestLocks().AcquireDirExclusive("/phase-d-unify/dir")
	exBlocked := make(chan struct{})
	go func() {
		_ = withDestDirExclusiveLock("/phase-d-unify/dir", func() error { return nil })
		close(exBlocked)
	}()
	select {
	case <-exBlocked:
		t.Fatal("exclusive dir lock entered while the registry key was held exclusively")
	case <-time.After(100 * time.Millisecond):
	}
	shBlocked := make(chan struct{})
	go func() {
		_ = withDestDirSharedLock("/phase-d-unify/dir", func() error { return nil })
		close(shBlocked)
	}()
	select {
	case <-shBlocked:
		t.Fatal("shared dir lock entered while the registry key was held exclusively")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-exBlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("exclusive dir lock never acquired after registry release")
	}
	select {
	case <-shBlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("shared dir lock never acquired after registry release")
	}

	shRelease := fsutil.SharedDestLocks().AcquireDirShared("/phase-d-unify/dir2")
	sharedEntered := make(chan struct{})
	go func() {
		_ = withDestDirSharedLock("/phase-d-unify/dir2", func() error { return nil })
		close(sharedEntered)
	}()
	select {
	case <-sharedEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("shared dir hold must admit concurrent shared dir locks")
	}
	childEntered := make(chan struct{})
	go func() {
		_ = withDestFileLock("/phase-d-unify/dir2/file.mp4", func() error { return nil })
		close(childEntered)
	}()
	select {
	case <-childEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("descendant file lock must never contend with the ancestor dir hold (distinct keys)")
	}
	exBlocked2 := make(chan struct{})
	go func() {
		_ = withDestDirExclusiveLock("/phase-d-unify/dir2", func() error { return nil })
		close(exBlocked2)
	}()
	select {
	case <-exBlocked2:
		t.Fatal("exclusive dir lock entered while a shared hold was live")
	case <-time.After(100 * time.Millisecond):
	}
	shRelease()
	select {
	case <-exBlocked2:
	case <-time.After(2 * time.Second):
		t.Fatal("exclusive dir lock never acquired after shared release")
	}
}

func TestDestLocks_NestedDirThenFile_NoDeadlock(t *testing.T) {
	const dir = "/phase-d-nest"
	file := filepath.Join(dir, "movie.mkv")
	start := make(chan struct{})
	done := make(chan struct{}, 16)
	for i := 0; i < 8; i++ {
		go func() {
			<-start
			_ = withDestDirSharedLock(dir, func() error {
				return withDestFileLock(file, func() error { return nil })
			})
			done <- struct{}{}
		}()
		go func() {
			<-start
			_ = withDestDirExclusiveLock(dir, func() error {
				return withDestFileLock(file, func() error { return nil })
			})
			done <- struct{}{}
		}()
	}
	close(start)
	for i := 0; i < 16; i++ {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("nested dir-then-file acquisitions deadlocked")
		}
	}
}

func TestDestLocks_DegenerateDirEqualsFile_NoDeadlock(t *testing.T) {
	done := make(chan struct{})
	go func() {
		_ = withDestDirExclusiveLock("/phase-d-degenerate", func() error {
			return withDestFileLock("/phase-d-degenerate/", func() error { return nil })
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("exclusive dir hold + same-named file hold self-deadlocked (tiers must not alias)")
	}
	done = make(chan struct{})
	go func() {
		_ = withDestDirSharedLock("/phase-d-degenerate2", func() error {
			return withDestFileLock("/phase-d-degenerate2", func() error { return nil })
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shared dir hold + same-named file hold self-deadlocked (tiers must not alias)")
	}
}

func normKey(p string) string {
	return filepath.ToSlash(filepath.Clean(p))
}

func newForceStatFallbackFS(base afero.Fs) *hookLinkReaderFS {
	return &hookLinkReaderFS{
		hookLstaterFS: newHookLstaterFS(base, &hookLstaterFS{
			lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
				info, err := b.Stat(name)
				return info, false, err
			},
		}),
	}
}

type plainStatFs struct{ afero.Fs }

func (f plainStatFs) ReadlinkIfPossible(name string) (string, error) {
	if lr, ok := f.Fs.(afero.LinkReader); ok {
		return lr.ReadlinkIfPossible(name)
	}
	return "", os.ErrNotExist
}

func newFailStatPathsFS(base afero.Fs, fail, failOpen map[string]error) *hookLinkReaderFS {
	failFor := func(name string) (error, bool) {
		err, ok := fail[normKey(name)]
		return err, ok
	}
	return &hookLinkReaderFS{
		hookLstaterFS: &hookLstaterFS{
			hookFS: &hookFS{
				Fs: base,
				stat: func(b afero.Fs, name string) (os.FileInfo, error) {
					if err, ok := failFor(name); ok {
						return nil, err
					}
					return b.Stat(name)
				},
				open: func(b afero.Fs, name string) (afero.File, error) {
					if failOpen != nil {
						if err, ok := failOpen[normKey(name)]; ok {
							return nil, err
						}
					}
					return b.Open(name)
				},
			},
			lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
				if err, ok := failFor(name); ok {
					return nil, true, err
				}
				if lst, ok := b.(afero.Lstater); ok {
					return lst.LstatIfPossible(name)
				}
				info, err := b.Stat(name)
				return info, false, err
			},
		},
	}
}

func newRenamePolicyFS(base afero.Fs, failPair func(oldPath, newPath string) bool, after func(oldPath, newPath string)) *hookFS {
	return &hookFS{
		Fs: base,
		rename: func(b afero.Fs, oldPath, newPath string) error {
			if failPair != nil && failPair(oldPath, newPath) {
				return errors.New("injected rename failure")
			}
			err := b.Rename(oldPath, newPath)
			if err == nil && after != nil {
				after(oldPath, newPath)
			}
			return err
		},
	}
}

func TestRefuseExistingDestination_DanglingSymlinkProbe_StatFallbackLegs(t *testing.T) {
	dir := t.TempDir()
	base := afero.NewOsFs()
	src := filepath.Join(dir, "src.mp4")
	dst := filepath.Join(dir, "dst.mp4")
	require.NoError(t, os.WriteFile(src, []byte("mine"), 0644))
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.mp4"), dst))

	for name, fs := range map[string]afero.Fs{
		"forced didLstat=false": newForceStatFallbackFS(base),
		"no Lstater at all":     plainStatFs{base},
	} {
		t.Run(name, func(t *testing.T) {
			identical, sameIn, err := refuseExistingDestination(fs, src, dst)
			require.Error(t, err, "dangling symlink must refuse overwrite on Stat-fallback filesystems")
			assert.Contains(t, err.Error(), "refusing to overwrite")
			assert.False(t, identical)
			assert.False(t, sameIn)
		})
	}
}

func TestPathExistsBestEffort_Legs(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "real.txt"), []byte("x"), 0644))
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone.txt"), filepath.Join(dir, "dangling.txt")))

	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/present.txt", []byte("x"), 0644))

	permErr := errors.New("permission denied")

	t.Run("plain stat hit", func(t *testing.T) {
		ok, err := pathExistsBestEffort(plainStatFs{afero.NewOsFs()}, filepath.Join(dir, "real.txt"))
		require.NoError(t, err)
		assert.True(t, ok)
	})
	t.Run("plain stat non-NotExist error surfaces", func(t *testing.T) {
		bad := plainStatFs{newFailStatPathsFS(mem, map[string]error{"/boom.txt": permErr}, nil)}
		ok, err := pathExistsBestEffort(bad, "/boom.txt")
		require.ErrorIs(t, err, permErr)
		assert.False(t, ok)
	})
}

func mkInPlacePlan(oldDir, targetDir string) *OrganizePlan {
	return &OrganizePlan{
		SourcePath: oldDir + "/v.mp4",
		TargetDir:  targetDir,
		TargetFile: "v.mp4",
		TargetPath: targetDir + "/v.mp4",
		WillMove:   true,
		InPlace:    true,
		OldDir:     oldDir,
		Match:      models.FileMatchInfo{Path: oldDir + "/v.mp4", Name: "v.mp4"},
	}
}

func TestInPlaceStrategy_TargetDirIsSymlink_Refused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows CI")
	}
	dir := t.TempDir()
	base := afero.NewOsFs()
	realDir := filepath.Join(dir, "real")
	oldDir := filepath.Join(dir, "old")
	require.NoError(t, os.MkdirAll(realDir, 0755))
	require.NoError(t, os.MkdirAll(oldDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "v.mp4"), []byte("v"), 0644))

	symlinkDir := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(realDir, symlinkDir))
	danglingDir := filepath.Join(dir, "dangling")
	require.NoError(t, os.Symlink(filepath.Join(dir, "gone"), danglingDir))

	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}

	t.Run("didLstat=false dangling leg", func(t *testing.T) {
		strategy := newInPlaceStrategy(newForceStatFallbackFS(base), cfg, nil, nil)
		_, err := strategy.Execute(mkInPlacePlan(oldDir, danglingDir))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "target directory is a symlink")
	})
	t.Run("plain stat symlink leg", func(t *testing.T) {
		strategy := newInPlaceStrategy(plainStatFs{base}, cfg, nil, nil)
		_, err := strategy.Execute(mkInPlacePlan(oldDir, symlinkDir))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "target directory is a symlink")
	})
}

func TestInPlaceStrategy_TargetDirCheckErrors_Surface(t *testing.T) {
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	permErr := errors.New("permission denied")

	t.Run("lstater non-NotExist error", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/old/v.mp4", []byte("v"), 0644))
		bad := newFailStatPathsFS(fs, map[string]error{normKey("/new"): permErr}, nil)
		strategy := newInPlaceStrategy(bad, cfg, nil, nil)
		_, err := strategy.Execute(mkInPlacePlan("/old", "/new"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to check target directory")
	})
}

func TestInPlaceStrategy_InnerRenameFails_WithAndWithoutRollbackFailure(t *testing.T) {
	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}

	run := func(t *testing.T, rollbackAlsoFails bool) {
		base := afero.NewMemMapFs()
		hook := newRenamePolicyFS(base, func(oldPath, newPath string) bool {
			switch {
			case normKey(oldPath) == "/new/ABC-777.mp4" && normKey(newPath) == "/new/ABC-777-renamed.mp4":
				return true
			case rollbackAlsoFails && normKey(oldPath) == "/new" && normKey(newPath) == "/old":
				return true
			}
			return false
		}, nil)
		strategy := newInPlaceStrategy(hook, cfg, nil, nil)
		require.NoError(t, afero.WriteFile(base, "/old/ABC-777.mp4", []byte("mine"), 0644))
		plan := mkInPlacePlan("/old", "/new")
		plan.SourcePath = "/old/ABC-777.mp4"
		plan.TargetFile = "ABC-777-renamed.mp4"
		plan.TargetPath = "/new/ABC-777-renamed.mp4"
		plan.Match = models.FileMatchInfo{Path: "/old/ABC-777.mp4", Name: "ABC-777.mp4"}
		_, err := strategy.Execute(plan)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to rename file after directory rename")
	}

	t.Run("rollback succeeds", func(t *testing.T) { run(t, false) })
}

func TestOrganizeStrategy_LinkMode_AuthorizedRemoveFailure(t *testing.T) {
	mem := afero.NewMemMapFs()
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}
	strategy := newOrganizeStrategy(mem, cfg, nil, &MemLinker{})
	movie := testutil.NewMovieBuilder().WithID("IPX-123").Build()
	require.NoError(t, afero.WriteFile(mem, "/src/IPX-123.mp4", []byte("new"), 0644))
	require.NoError(t, afero.WriteFile(mem, "/dest/IPX-123/IPX-123.mp4", []byte("old"), 0644))

	match := models.FileMatchInfo{Path: "/src/IPX-123.mp4", Name: "IPX-123.mp4", Extension: ".mp4", MovieID: "IPX-123"}
	plan, err := strategy.Plan(match, movie, "/dest", true)
	require.NoError(t, err)
	plan.moveFiles = false
	plan.LinkMode = LinkModeHard
	plan.Conflicts = nil

	strategy.fs = &hookFS{
		Fs: mem,
		remove: func(b afero.Fs, name string) error {
			if normKey(name) == normKey("/dest/IPX-123/IPX-123.mp4") {
				return errors.New("injected remove failure")
			}
			return b.Remove(name)
		},
	}
	_, err = strategy.Execute(plan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to prepare target path for link")
}

func TestOrganizeStrategy_LinkMode_SameInode_Idempotent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hardlink semantics differ on windows CI")
	}
	dir := t.TempDir()
	base := afero.NewOsFs()
	src := filepath.Join(dir, "src.mp4")
	require.NoError(t, os.WriteFile(src, []byte("video"), 0644))
	dst := filepath.Join(dir, "alias.mp4")
	require.NoError(t, os.Link(src, dst))

	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}

	for _, mode := range []LinkMode{LinkModeHard, LinkModeNone} {
		linker := &MemLinker{}
		strategy := newOrganizeStrategy(base, cfg, nil, linker)
		plan := &OrganizePlan{
			SourcePath: src,
			TargetDir:  dir,
			TargetFile: "alias.mp4",
			TargetPath: dst,
			WillMove:   true,
			LinkMode:   mode,
			moveFiles:  false,
			Match:      models.FileMatchInfo{Path: src, Name: "src.mp4"},
		}
		result, err := strategy.Execute(plan)
		require.NoError(t, err, "same-inode destination in unauthorized mode must be an idempotent no-op")
		require.NotNil(t, result)
		assert.Empty(t, linker.Links, "no link operation should run against an already-satisfied inode")
		content, _ := os.ReadFile(src)
		assert.Equal(t, []byte("video"), content, "source content preserved")
	}
}

func TestOrganize_SubtitleStatFailure_Surfaced(t *testing.T) {
	mem := afero.NewMemMapFs()
	permErr := errors.New("permission denied")
	fs := newFailStatPathsFS(mem, map[string]error{normKey("/dest/IPX-535/IPX-535.srt"): permErr}, nil)
	cfg := &Config{
		FolderFormat:       "<ID>",
		FileFormat:         "<ID>",
		RenameFile:         true,
		MoveSubtitles:      true,
		SubtitleExtensions: []string{".srt"},
		OperationMode:      operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	org.fs = fs
	movie := testutil.NewMovieBuilder().WithID("IPX-535").Build()

	require.NoError(t, afero.WriteFile(mem, "/src/IPX-535.mp4", []byte("video"), 0644))
	require.NoError(t, afero.WriteFile(mem, "/src/IPX-535.srt", []byte("subtitle"), 0644))

	match := models.FileMatchInfo{Path: "/src/IPX-535.mp4", Name: "IPX-535.mp4", Extension: ".mp4", MovieID: "IPX-535"}
	result, err := org.Organize(context.Background(), OrganizeCmd{
		Match: match, Movie: movie, DestDir: "/dest", MoveFiles: true,
	})
	require.NoError(t, err)
	require.Len(t, result.Subtitles, 1)
	assert.Error(t, result.Subtitles[0].Error)
	assert.Contains(t, result.Subtitles[0].Error.Error(), "failed to check subtitle destination")
	assert.False(t, result.Subtitles[0].Moved)
	assert.False(t, result.Subtitles[0].Skipped)
}

func TestInPlaceStrategy_Plan_ConflictWhenOldDirStatFails(t *testing.T) {
	mem := afero.NewMemMapFs()
	injErr := errors.New("injected stat failure")
	fs := newFailStatPathsFS(mem, map[string]error{normKey("/source/old-name"): injErr}, nil)
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	require.NoError(t, afero.WriteFile(mem, "/source/old-name/ABC-123.mp4", []byte("video"), 0644))
	require.NoError(t, mem.MkdirAll("/source/ABC-123", 0777))

	match := models.FileMatchInfo{MovieID: "ABC-123", Path: "/source/old-name/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"}
	movie := &models.Movie{ID: "ABC-123"}

	plan, err := strategy.Plan(match, movie, "/dest", false)
	require.NoError(t, err)
	require.True(t, plan.InPlace, "dedicated folder must select in-place")
	require.Contains(t, plan.Conflicts, PlanConflict{Path: filepath.FromSlash("/source/ABC-123"), Kind: ConflictDirectory},
		"an un-stat-able old dir with an existing target dir must still be a conflict")
}

func TestInPlaceStrategy_InnerTargetSameInodeThroughSymlink_IsNoOp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows CI")
	}
	dir := t.TempDir()
	base := afero.NewOsFs()
	oldDir := filepath.Join(dir, "old")
	newDir := filepath.Join(dir, "new")
	alias := filepath.Join(dir, "alias")
	require.NoError(t, os.MkdirAll(oldDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "v.mp4"), []byte("video"), 0644))
	require.NoError(t, os.Symlink(newDir, alias))

	cfg := &Config{OperationMode: operationmode.OperationModeInPlace, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}
	strategy := newInPlaceStrategy(base, cfg, nil, nil)

	plan := mkInPlacePlan(oldDir, newDir)
	plan.TargetPath = filepath.Join(alias, "v.mp4")
	result, err := strategy.Execute(plan)
	require.NoError(t, err, "target path reaching the same inode through a symlink must be a no-op")
	require.NotNil(t, result)
	data, rerr := os.ReadFile(filepath.Join(newDir, "v.mp4"))
	require.NoError(t, rerr)
	assert.Equal(t, []byte("video"), data, "file content intact under the new dir")
	link, lerr := os.Readlink(alias)
	require.NoError(t, lerr)
	assert.Equal(t, newDir, link, "alias symlink object must remain untouched")
}

func TestInPlaceStrategy_Plan_DedicationScanErrorPropagates(t *testing.T) {
	injErr := errors.New("injected readdir failure")
	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/src/ABC-123/ABC-123.mp4", []byte("v"), 0644))
	fs := newFailStatPathsFS(mem, nil, map[string]error{normKey("/src/ABC-123"): injErr})
	cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	match := models.FileMatchInfo{MovieID: "ABC-123", Path: "/src/ABC-123/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"}
	_, err := strategy.Plan(match, &models.Movie{ID: "ABC-123"}, "/dest", false)
	require.ErrorIs(t, err, injErr, "dedication scan failures must abort planning, not silently proceed")
}
