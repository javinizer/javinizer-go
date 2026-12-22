package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type stubApplyWorkflow struct {
	noopWorkflow
	applyResult *workflow.ApplyResult
	applyErr    error
	applyCalled int
	lastCmd     workflow.ApplyCmd
	mu          sync.Mutex
}

func (s *stubApplyWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCalled++
	s.lastCmd = cmd
	s.mu.Unlock()
	return s.applyResult, s.applyErr
}
func (s *stubApplyWorkflow) getLastCmd() workflow.ApplyCmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCmd
}
func (s *stubApplyWorkflow) getApplyCalled() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyCalled
}

func makeApplyInputs(wf workflow.WorkflowInterface) applyPhaseInputs {
	return applyPhaseInputs{
		JobID: "test-apply-001", Concurrency: concurrencyConfig{MaxWorkers: 1}, NFOEnabled: true,
		WF: wf, Results: map[string]*resultstore.MovieResult{}, Excluded: map[string]bool{},
		Destination: "/output", Broadcaster: &stubBroadcaster{}, Updater: newStubUpdater(), Lifecycle: &stubLifecycle{},
	}
}

func minimalApplyInputs(t *testing.T, store resultstore.Store, withLock bool) applyPhaseInputs {
	t.Helper()
	in := applyPhaseInputs{
		JobID: models.NewJobID(), WF: noopWorkflow{}, Results: map[string]*resultstore.MovieResult{},
		Updater: store, Broadcaster: &stubBroadcaster{}, Lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
	}
	if withLock {
		in.Family = newMovieFamily(store, lockerFunc(func([]string) func() { return func() {} }), nil, "", "")
	}
	return in
}

type g1AuditEvent struct {
	message  string
	severity models.EventSeverity
	eventCtx map[string]any
}

type recordingEmitter struct {
	mu     sync.Mutex
	events []g1AuditEvent
	err    error
}

func (e *recordingEmitter) EmitOrganizeEvent(ctx context.Context, _, msg string, sev models.EventSeverity, ectx map[string]any) error {
	if ctx.Err() != nil {
		return fmt.Errorf("event emitter: caller context cancelled: %w", ctx.Err())
	}
	e.mu.Lock()
	e.events = append(e.events, g1AuditEvent{message: msg, severity: sev, eventCtx: ectx})
	e.mu.Unlock()
	return e.err
}
func (e *recordingEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *recordingEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *recordingEmitter) Stats() (int64, int64) { return 0, 0 }
func (e *recordingEmitter) recorded() []g1AuditEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]g1AuditEvent(nil), e.events...)
}
func (e *recordingEmitter) messages() []string {
	var out []string
	for _, ev := range e.recorded() {
		out = append(out, ev.message)
	}
	return out
}

func g1MR(p, id string) *resultstore.MovieResult {
	return &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: filepath.Ext(p), MovieID: id},
		Status:        models.JobStatusCompleted, Movie: &models.Movie{ID: id, Title: "T"},
	}
}

func g1WaitCh(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
}

func g1BlockCheck(t *testing.T, ch <-chan error, d time.Duration) {
	t.Helper()
	select {
	case err := <-ch:
		t.Fatalf("did not block: %v", err)
	case <-time.After(d):
	}
}

func TestApplyPhaseProgressSkipsAndCmdFallback(t *testing.T) {
	var mu sync.Mutex
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
	in := makeApplyInputs(wf)
	in.Concurrency.MaxWorkers = 4
	for i := range 5 {
		p := fmt.Sprintf("/s/%d.mp4", i)
		in.Results[p] = g1MR(p, "IPX-777")
	}
	seen, starts := map[int]bool{}, map[string]bool{}
	NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, MergeOptions: workflow.MergeOptions{ForceOverwrite: true}, Destination: "/out",
		OnFileOrganizeStart: func(p string) { mu.Lock(); starts[p] = true; mu.Unlock() },
		OnFileProgress:      func(proc, tot int) { assert.Equal(t, 5, tot); mu.Lock(); seen[proc] = true; mu.Unlock() },
	})
	assert.True(t, len(seen) == 5 && len(starts) == 5)

	inFail, inCan := makeApplyInputs(&stubApplyWorkflow{applyErr: errors.New("disk full")}), makeApplyInputs(wf)
	for i := range 3 {
		p := fmt.Sprintf("/s/%d.mp4", i)
		inFail.Results[p], inCan.Results[p] = g1MR(p, "IPX-777"), g1MR(p, "IPX-777")
	}
	fSeen, fCalls, pCalls := map[int]bool{}, 0, 0
	NewApplyPhase().Run(context.Background(), inFail, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out", OnFileProgress: func(proc, _ int) { mu.Lock(); fSeen[proc] = true; mu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewApplyPhase().Run(ctx, inCan, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out", OnFileProgress: func(int, int) { fCalls++ }, OnPhaseComplete: func(int, int) { pCalls++ }})
	assert.True(t, len(fSeen) == 3 && inCan.Lifecycle.(*stubLifecycle).cancelled && fCalls == 3 && pCalls == 0)

	for _, kind := range []string{"excluded", "nil-movie", "failed"} {
		wfS := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
		inS := makeApplyInputs(wfS)
		r := g1MR("/s/a.mp4", "IPX-777")
		switch kind {
		case "excluded":
			inS.Excluded["/s/a.mp4"] = true
		case "nil-movie":
			r.Movie = nil
		case "failed":
			r.Status = models.JobStatusFailed
		}
		inS.Results["/s/a.mp4"] = r
		NewApplyPhase().Run(context.Background(), inS, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out"})
		assert.Zero(t, wfS.getApplyCalled())
	}

	st := resultstore.New(2, []string{"/prior", "/skipped"})
	st.UpdateFileResult("/prior", &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "p"}})
	st.UpdateFileResult("/skipped", &resultstore.MovieResult{Status: models.JobStatusFailed, Movie: &models.Movie{ID: "s"}})
	assert.Equal(t, int64(3), countRemainingApplyFailures(applyPhaseInputs{
		Results: map[string]*resultstore.MovieResult{
			"/prior": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "p"}}, "/skipped": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "s"}},
			"/scrape": {Status: models.JobStatusFailed}, "/excl": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "e"}},
		},
		Excluded: map[string]bool{"/excl": true}, Updater: st,
	}, []applyFileOutcome{{FilePath: "/prior", Success: true}, {FilePath: "/skipped", Success: true}, {FilePath: "/fail", Failed: true}, {FilePath: "/panic", Panic: true}}))

	const fp = "/source/folder/IPX-777.mp4"
	fr := g1MR(fp, "IPX-777")
	inB := makeApplyInputs(&stubApplyWorkflow{})
	inB.Destination = ""
	c1, afc1, ok1 := buildApplyCmd(fp, fr.Movie, fr, inB, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, OperationModeOverride: operationmode.OperationModeInPlaceNoRenameFolder}, context.Background())
	c2, _, ok2 := buildApplyCmd(fp, fr.Movie, fr, inB, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{Skip: true}}, context.Background())
	assert.True(t, ok1 && ok2 && c1.DestPath == filepath.Dir(fp) && afc1.Destination == filepath.Dir(fp) && c2.DestPath == filepath.Dir(fp))
}

type g1PrimingStubWF struct {
	stubApplyWorkflow
	planErrOn, planBlock map[string]bool
	mu                   sync.Mutex
	primeCalls           []string
	applyCmds            []workflow.ApplyCmd
}

func (s *g1PrimingStubWF) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	src := cmd.Match.Path
	s.mu.Lock()
	s.primeCalls = append(s.primeCalls, src)
	block, errs := s.planBlock[src], s.planErrOn[src]
	s.mu.Unlock()
	if block {
		<-ctx.Done()
		return organizer.DuplicatePriming{}, ctx.Err()
	}
	if errs {
		return organizer.DuplicatePriming{}, fmt.Errorf("plan boom %s", src)
	}
	return organizer.DuplicatePriming{SourcePath: src, TargetPath: filepath.Join(cmd.DestPath, strings.ToLower(cmd.Match.MovieID)+".mkv"), WillMove: true}, nil
}
func (s *g1PrimingStubWF) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCmds = append(s.applyCmds, cmd)
	s.mu.Unlock()
	return s.stubApplyWorkflow.Apply(ctx, cmd)
}

type g1OrgBackedWF struct {
	noopWorkflow
	mu                                    sync.Mutex
	org                                   *organizer.Organizer
	dl                                    *downloader.Downloader
	fs                                    afero.Fs
	failPath                              string
	vanishBeforeApply, panicBeforeApply   map[string]bool
	applyReturnSignal, waitForApplyReturn map[string]chan struct{}
	entryErr                              error
}

func (w *g1OrgBackedWF) orgCmd(cmd workflow.ApplyCmd) organizer.OrganizeCmd {
	return organizer.OrganizeCmd{
		Match: cmd.Match, Movie: cmd.Movie, DestDir: cmd.DestPath, ForceUpdate: cmd.Organize.ForceUpdate,
		MoveFiles: cmd.Organize.MoveFiles, LinkMode: cmd.Organize.LinkMode, DryRun: cmd.DryRun,
		OperationMode: cmd.OperationMode, ForceRenameFile: cmd.Organize.ForceRenameFile, DuplicateTracker: cmd.Organize.DuplicateTracker,
	}
}
func (w *g1OrgBackedWF) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	if cmd.Organize.Skip || w.org == nil {
		return organizer.DuplicatePriming{}, nil
	}
	plan, err := w.org.PlanOrganize(ctx, w.orgCmd(cmd))
	if err != nil || (plan.TargetPath != "" && !w.org.PlanSourceExists(plan)) {
		return organizer.DuplicatePriming{}, err
	}
	return organizer.DuplicatePriming{SourcePath: plan.SourcePath, TargetPath: plan.TargetPath, WillMove: plan.WillMove}, nil
}
func (w *g1OrgBackedWF) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.mu.Lock()
	w.entryErr = ctx.Err()
	w.mu.Unlock()
	if ch := w.waitForApplyReturn[cmd.Match.Path]; ch != nil {
		<-ch
	}
	if ch := w.applyReturnSignal[cmd.Match.Path]; ch != nil {
		defer close(ch)
	}
	if w.panicBeforeApply[cmd.Match.Path] {
		panic("owner apply boom")
	}
	if w.failPath != "" && cmd.Match.Path == w.failPath {
		return nil, errors.New("organize failed before download")
	}
	if w.vanishBeforeApply[cmd.Match.Path] {
		_ = w.fs.Remove(cmd.Match.Path)
	}
	var orgRes *organizer.OrganizeResult
	destDir := cmd.DestPath
	if w.org != nil {
		var err error
		if orgRes, err = w.org.Organize(ctx, w.orgCmd(cmd)); err != nil {
			return nil, err
		}
		destDir = orgRes.FolderPath
	}
	if w.dl != nil {
		if _, err := w.dl.Download(ctx, downloader.DownloadCmd{
			Movie: cmd.Movie, DestDir: destDir, OverwriteExistingMedia: cmd.OverwriteExistingMedia,
			Dedup: cmd.Dedup, DedupOwnerKey: cmd.DedupOwnerKey, DedupLogicalKey: cmd.DedupLogicalKey,
		}); err != nil {
			return nil, err
		}
	}
	return &workflow.ApplyResult{Movie: cmd.Movie, OrganizeResult: orgRes}, nil
}

func g1Org(fs afero.Fs) *organizer.Organizer {
	return organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
}

func g1DupRun(t *testing.T, wf *g1OrgBackedWF, maxWorkers int, force, resident bool, tweak func(resPath string)) (afero.Fs, string, string, *sync.Map) {
	t.Helper()
	fs := afero.NewMemMapFs()
	wf.fs, wf.org = fs, g1Org(fs)
	dest := filepath.Join(t.TempDir(), "dest")
	var paths []string
	var resPath string
	if resident {
		mustWriteFile(t, fs, "/in/B.mkv", "b-bytes")
		resPath = filepath.Join(dest, "ABC-123", "ABC-123.mkv")
		mustWriteFile(t, fs, resPath, "resident-bytes")
		paths = []string{"/in/B.mkv", resPath}
	} else {
		mustWriteFile(t, fs, "/in/A.mkv", "a-bytes")
		mustWriteFile(t, fs, "/in/B.mkv", "b-bytes")
		paths = []string{"/in/A.mkv", "/in/B.mkv"}
	}
	if tweak != nil {
		tweak(resPath)
	}
	in := makeApplyInputs(wf)
	in.Concurrency.MaxWorkers, in.Destination = maxWorkers, dest
	for _, p := range paths {
		in.Results[p] = g1MR(p, "ABC-123")
	}
	failed := &sync.Map{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true, ForceUpdate: force}, Destination: dest, OnFileFailed: func(fp, m string) { failed.Store(fp, m) }})
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("apply phase deadlocked")
	}
	return fs, dest, resPath, failed
}

func TestApplyPhasePrimingBudgetsAndDuplicateClaims(t *testing.T) {
	wf := &g1PrimingStubWF{planErrOn: map[string]bool{"/s/bad.mp4": true}}
	wf.applyResult = &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}
	in := makeApplyInputs(wf)
	in.Concurrency.MaxWorkers = 2
	for _, p := range []string{"/s/skip.mp4", "/s/bad.mp4", "/s/good.mp4"} {
		in.Results[p] = g1MR(p, "M-100")
	}
	NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/s/skip.mp4" {
				return errors.New("skip")
			}
			return nil
		},
	})
	assert.Equal(t, []string{"/s/bad.mp4", "/s/good.mp4"}, wf.primeCalls)
	assert.Len(t, wf.applyCmds, 2)

	var org, fail int
	var hasDL bool
	inH := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}})
	inH.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 120 * time.Millisecond}
	inH.Results["/s/a.mp4"], inH.Results["/s/b.mp4"] = g1MR("/s/a.mp4", "M-100"), g1MR("/s/b.mp4", "M-100")
	NewApplyPhase().Run(context.Background(), inH, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out",
		PreApplyFunc: func(ctx context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/s/a.mp4" {
				_, hasDL = ctx.Deadline()
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
		OnPhaseComplete: func(o, f int) { org, fail = o, f },
	})
	assert.True(t, hasDL && org == 1 && fail == 0)

	inP := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}})
	inP.Concurrency.MaxWorkers = 2
	inP.Results["/s/pan.mp4"], inP.Results["/s/ok.mp4"] = g1MR("/s/pan.mp4", "M-100"), g1MR("/s/ok.mp4", "M-100")
	NewApplyPhase().Run(context.Background(), inP, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/s/pan.mp4" {
				panic("priming hook boom")
			}
			return nil
		},
		OnPhaseComplete: func(o, f int) { org, fail = o, f },
	})
	assert.True(t, org == 1 && fail == 1 && strings.Contains(inP.Updater.(*stubUpdater).getResult("/s/pan.mp4").Error, "priming hook boom"))

	fs := mkMemFS(t, map[string]string{"/in/A.mkv": "a-bytes"})
	wfF := &g1OrgBackedWF{fs: fs, org: g1Org(fs)}
	inF := makeApplyInputs(wfF)
	inF.Concurrency = concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 100 * time.Millisecond}
	inF.Results["/in/A.mkv"] = g1MR("/in/A.mkv", "ABC-123")
	NewApplyPhase().Run(context.Background(), inF, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/dest",
		PreApplyFunc: func(context.Context, *ApplyFileContext) error { time.Sleep(220 * time.Millisecond); return nil },
	})
	assert.ErrorIs(t, wfF.entryErr, context.DeadlineExceeded)
	assert.Contains(t, inF.Updater.(*stubUpdater).getResult("/in/A.mkv").Error, "timed out")
	mustStatOK(t, fs, "/in/A.mkv")
	mustNotExist(t, fs, "/dest/ABC-123/ABC-123.mkv")

	wfT := &g1PrimingStubWF{planBlock: map[string]bool{"/s/slow.mp4": true}}
	wfT.applyResult = &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}
	inT := makeApplyInputs(wfT)
	inT.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 120 * time.Millisecond}
	inT.Results["/s/slow.mp4"], inT.Results["/s/ok.mp4"] = g1MR("/s/slow.mp4", "M-100"), g1MR("/s/ok.mp4", "M-100")
	NewApplyPhase().Run(context.Background(), inT, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out", OnPhaseComplete: func(o, f int) { org, fail = o, f }})
	assert.True(t, org == 1 && fail == 1 && strings.Contains(inT.Updater.(*stubUpdater).getResult("/s/slow.mp4").Error, "duplicate preflight planning timed out"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9})
	}))
	defer srv.Close()
	dlCfg := &downloader.Config{DownloadPoster: true, PosterFormat: "<ID>-poster.jpg"}
	for _, mw := range []int{1, 2} {
		dest, mover, res := "/zzz/dest", "/aaa/ABC-123.mkv", "/zzz/dest/ABC-123/ABC-123.mkv"
		fsD := mkMemFS(t, map[string]string{mover: "m", res: "r"})
		inD := makeApplyInputs(&g1OrgBackedWF{org: g1Org(fsD), dl: downloader.NewDownloader(srv.Client(), fsD, dlCfg, nil)})
		inD.Concurrency, inD.Destination = concurrencyConfig{MaxWorkers: mw, WorkerTimeout: 2 * time.Second}, dest
		for _, p := range []string{mover, res} {
			mr := g1MR(p, "ABC-123")
			mr.Movie.Poster.PosterURL = srv.URL + "/p.jpg"
			inD.Results[p] = mr
		}
		var fd sync.Map
		NewApplyPhase().Run(context.Background(), inD, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Download: true, OverwriteExistingMedia: true, Destination: dest, OnFileFailed: func(p, e string) { fd.Store(p, e) }})
		_, rf := fd.Load(res)
		assert.False(t, rf)
	}

	fsR := afero.NewMemMapFs()
	require.NoError(t, fsR.MkdirAll("/dest", 0o755))
	owner, sib := "/src/a-p1.mkv", "/src/b-p2.mkv"
	inR := makeApplyInputs(&g1OrgBackedWF{failPath: owner, dl: downloader.NewDownloader(srv.Client(), fsR, dlCfg, nil)})
	inR.Concurrency, inR.Destination = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 2 * time.Second}, "/dest"
	for _, p := range []string{owner, sib} {
		mr := g1MR(p, "OLD-100")
		mr.Movie.Poster.PosterURL = srv.URL + "/p.jpg"
		inR.Results[p] = mr
	}
	var fR sync.Map
	NewApplyPhase().Run(context.Background(), inR, ApplyPhaseConfig{
		Download: true, OverwriteExistingMedia: true, Destination: "/dest",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			c := afc.Movie.Clone()
			c.ID = "NEW-200"
			afc.Movie = c
			afc.Match.MovieID = "NEW-200"
			return nil
		},
		OnFileFailed: func(p, e string) { fR.Store(p, e) },
	})
	_, of := fR.Load(owner)
	_, sf := fR.Load(sib)
	assert.True(t, of && !sf)
	mustStatOK(t, fsR, "/dest/NEW-200-poster.jpg")

	for _, force := range []bool{false, true} {
		fsV, destV, _, fV := g1DupRun(t, &g1OrgBackedWF{vanishBeforeApply: map[string]bool{"/in/A.mkv": true}}, 2, force, false, nil)
		b, _ := afero.ReadFile(fsV, filepath.Join(destV, "ABC-123", "ABC-123.mkv"))
		_, fA := fV.Load("/in/A.mkv")
		_, fB := fV.Load("/in/B.mkv")
		assert.True(t, string(b) == "b-bytes" && fA && !fB)

		fsS, destS, _, fS := g1DupRun(t, &g1OrgBackedWF{}, 1, force, false, nil)
		bS, _ := afero.ReadFile(fsS, filepath.Join(destS, "ABC-123", "ABC-123.mkv"))
		_, fsB := fS.Load("/in/B.mkv")
		assert.True(t, string(bS) == "a-bytes" && fsB == !force)
	}
	fsPan, destPan, _, _ := g1DupRun(t, &g1OrgBackedWF{panicBeforeApply: map[string]bool{"/in/A.mkv": true}}, 2, false, false, nil)
	bP, _ := afero.ReadFile(fsPan, filepath.Join(destPan, "ABC-123", "ABC-123.mkv"))
	assert.Equal(t, []byte("b-bytes"), bP)

	for _, mw := range []int{1, 2} {
		for _, force := range []bool{false, true} {
			for _, ghost := range []bool{false, true} {
				wfRes := &g1OrgBackedWF{}
				fsG, _, resP, fG := g1DupRun(t, wfRes, mw, force, true, func(rp string) {
					if ghost {
						wfRes.vanishBeforeApply = map[string]bool{rp: true}
					}
					ch := make(chan struct{})
					wfRes.applyReturnSignal, wfRes.waitForApplyReturn = map[string]chan struct{}{rp: ch}, map[string]chan struct{}{"/in/B.mkv": ch}
				})
				got, _ := afero.ReadFile(fsG, resP)
				_, fm := fG.Load("/in/B.mkv")
				if ghost {
					assert.True(t, string(got) == "b-bytes" && !fm)
				} else {
					assert.True(t, string(got) == "resident-bytes" && fm == !force)
				}
			}
		}
	}
	wfAb := &g1OrgBackedWF{}
	fsAb, _, resAb, _ := g1DupRun(t, wfAb, 2, false, true, func(rp string) { wfAb.panicBeforeApply = map[string]bool{rp: true} })
	bAb, _ := afero.ReadFile(fsAb, resAb)
	assert.Equal(t, []byte("resident-bytes"), bAb)
}

type g1FailPersister struct{ calls *int32 }

func (p *g1FailPersister) Persist() error { *p.calls++; return errors.New("disk read-only") }

type g1RetryLedgerRepo struct {
	*mockJobRepoForPersist
	saved   *models.Job
	failure error
}

func (r *g1RetryLedgerRepo) CommitEnvelope(_ context.Context, row *models.Job, gen uint64) (uint64, error) {
	if r.failure != nil {
		return gen, r.failure
	}
	cp := *row
	r.saved = &cp
	return gen + 1, nil
}

type g1StallingEmitter struct{ recordingEmitter }

func (e *g1StallingEmitter) EmitOrganizeEvent(ctx context.Context, _, _ string, _ models.EventSeverity, _ map[string]any) error {
	<-ctx.Done()
	return ctx.Err()
}

type g1BlockingCollisionRepo struct {
	database.CreditCollisionRepositoryInterface
	entered, release chan struct{}
	retOK            bool
}

func (r *g1BlockingCollisionRepo) CountOpenByMovieBatch(ctx context.Context, ids []string) (map[string]int64, error) {
	close(r.entered)
	<-r.release
	if r.retOK {
		return map[string]int64{}, nil
	}
	return r.CreditCollisionRepositoryInterface.CountOpenByMovieBatch(ctx, ids)
}

func TestApplyPhaseRecoveryRetryAuditAndGates(t *testing.T) {
	var pCalls int32
	require.NotPanics(t, func() {
		(&applyPhase{}).Run(context.Background(), applyPhaseInputs{
			JobID: models.NewJobID(), WF: noopWorkflow{}, Results: map[string]*resultstore.MovieResult{},
			Updater: resultstore.New(0, nil), Lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
			persister: &g1FailPersister{calls: &pCalls},
		}, ApplyPhaseConfig{})
	})
	assert.Equal(t, int32(1), pCalls)

	mv := &models.Movie{ID: "TEST-002"}
	inW := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: mv, PublicationFinalized: true, RecoveryWarning: "cleanup pending"}})
	row := g1MR("/s/t.mp4", mv.ID)
	inW.Results["/s/t.mp4"] = row
	inW.Updater.(*stubUpdater).UpdateFileResult("/s/t.mp4", row)
	org, fail, warn := 0, 0, 0
	NewApplyPhase().Run(t.Context(), inW, ApplyPhaseConfig{Destination: "/out", OnFileOrganized: func(string) { org++ }, OnFileRecoveryWarning: func(_, w string) { require.Equal(t, "cleanup pending", w); warn++ }, OnFileFailed: func(string, string) { fail++ }})
	assert.True(t, org == 0 && fail == 0 && warn == 1 && inW.Lifecycle.(*stubLifecycle).organized)

	require.False(t, retryWritebackClearedFailure(applyPhaseInputs{}, applyFileOutcome{FilePath: "/x.mp4"}))
	var ce *EditAdmissionConflictError
	require.ErrorAs(t, formatPosterWitnessConflict("IPX-100", poster.WitnessConflictKind(99)), &ce)
	mRepo := &stubMovieRepo{
		upsertWithTranslationsFn: func(context.Context, *models.Movie, []models.GenreTranslationData, []models.ActressTranslationData) (*models.Movie, error) {
			return nil, context.Canceled
		},
	}
	require.False(t, persistScrapeOutcome(context.Background(), scrapeFileOutcome{FilePath: "/x.mp4", MovieID: "IPX-100", Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "IPX-100"}}}, scrapePhaseInputs{MovieRepo: mRepo}, nil))

	f := g1NewSkippedFenceFixture(t)
	comp := f.store.CloneResults()[g1SkippedFencePath]
	comp.Status, comp.Error, comp.ErrorCode, comp.VideoCollision = models.JobStatusCompleted, "", "", nil
	f.store.UpdateFileResult(g1SkippedFencePath, comp)
	adm, _ := f.store.GetMovieResult(g1SkippedFencePath)
	f.afc.MovieResult = adm
	job := newBatchJob([]string{g1SkippedFencePath})
	job.results = f.store
	f.inputs.RecordApplyRetryFailure = job.recordApplyRetryFailure
	fs, dir := witnessFixture(t)
	w, _ := json.Marshal(poster.PromoteWitness{PosterID: f.movie.ID, URL: f.movie.Poster.PosterURL, ResultID: adm.ResultID, PrevRevision: adm.Revision, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
	mustWriteFile(t, fs, filepath.Join(dir, ".promote-"+f.movie.ID+".json"), string(w))
	mustWriteFile(t, fs, filepath.Join(dir, f.movie.ID+".jpg"), "uncommitted")
	mustWriteFile(t, fs, filepath.Join(dir, f.movie.ID+".jpg.bak"), "old")
	ed := newEditorForStore(f.store)
	ed.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-W1"})
	f.inputs.Family = ed.family()
	before, prov := f.store.CloneResults(), f.store.GetProvenance(g1SkippedFencePath)
	f.assertFenced(t, f.run(t), before, prov)
	dRepo := &g1RetryLedgerRepo{mockJobRepoForPersist: &mockJobRepoForPersist{}}
	require.NoError(t, persistToDatabase(dRepo, job))
	restored := (&JobStore{fs: afero.NewMemMapFs()}).reconstructBatchJob(dRepo.saved)
	require.Equal(t, "APPLY_RECEIPT_PERSIST_FAILED", restored.GetStatus().Results[g1SkippedFencePath].ErrorCode)
	rIn := restored.controller.buildApplyInputs(nil, BatchJobConfig{}, ApplyPhaseConfig{}, nil)
	require.True(t, countRemainingApplyFailures(rIn, nil) == 1 && !retryWritebackClearedFailure(rIn, applyFileOutcome{FilePath: g1SkippedFencePath, Success: true}))
	mjRepo := &hookJobRepo{
		findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
			assert.Equal(t, "JOB-W1", id)
			return dRepo.saved, nil
		},
	}
	n, err := (&TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: mjRepo}).ReconcileRekeyWitnesses(t.Context())
	require.True(t, err == nil && n == 1)
	f.inputs = rIn
	retry := f.run(t)
	require.True(t, retry.Success && !retry.Failed && countRemainingApplyFailures(rIn, []applyFileOutcome{{FilePath: g1SkippedFencePath, Success: true}}) == 0)

	j2 := newBatchJob([]string{"a"})
	j2.recordApplyRetryFailure("a", nil, "ign")
	j2.recordApplyRetryFailure("a", &resultstore.MovieResult{}, "ign")
	j2.results.UpdateFileResult("a", &resultstore.MovieResult{ResultID: "r1", Movie: &models.Movie{ID: "ABC-123"}, Status: models.JobStatusCompleted})
	adm2, _ := j2.results.GetMovieResult("a")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				j2.recordApplyRetryFailure("a", adm2, "fenced")
				_ = j2.GetStatus()
				_ = j2.applyRetryFailurePending("a", adm2)
				_, _ = snapshotForPersist(j2)
			}
		}()
	}
	wg.Wait()
	require.ErrorContains(t, persistToDatabase(&g1RetryLedgerRepo{mockJobRepoForPersist: &mockJobRepoForPersist{}, failure: errors.New("disk full")}, j2), "disk full")
	require.Contains(t, j2.GetStatus().PersistError, "disk full")

	const af, am, ad = "/source/IPX-777.mp4", "IPX-777", "/output/IPX-777/IPX-777.mp4"
	orgRes := func(ws ...string) *workflow.ApplyResult {
		return &workflow.ApplyResult{Movie: &models.Movie{ID: am}, OrganizeResult: &organizer.OrganizeResult{NewPath: ad, Warnings: ws}}
	}
	runA := func(wf workflow.WorkflowInterface, em eventlog.EventEmitter) (*recordingEmitter, []models.History) {
		db := newHistoryTestDB(t)
		rec := &recordingEmitter{}
		if em == nil {
			em = rec
		}
		in := makeApplyInputs(wf)
		in.JobID, in.OperationMode, in.ApplyGeneration, in.Emitter, in.HistoryRepo = "aj", "organize", 7, em, db.Repositories().HistoryRepo
		in.Results[af] = g1MR(af, am)
		in.Updater.(*stubUpdater).UpdateFileResult(af, in.Results[af])
		NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, MergeOptions: workflow.MergeOptions{ForceOverwrite: true}, Destination: "/output"})
		rows, _ := db.Repositories().HistoryRepo.FindByBatchJobID(context.Background(), "aj")
		return rec, rows
	}
	canceled := fmt.Errorf("int: %w", context.Canceled)
	e1, r1 := runA(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{}, applyErr: canceled}, nil)
	assert.True(t, len(e1.recorded()) == 0 && len(r1) == 0)
	e2, _ := runA(&stubApplyWorkflow{applyResult: orgRes("clobbered"), applyErr: canceled}, nil)
	assert.Equal(t, []string{"Organize warning for IPX-777: clobbered"}, e2.messages())
	resW := orgRes("dup skipped")
	resW.RecoveryWarning = "pending at https://alice:s3cret@example.com/x?token=abc"
	e3, _ := runA(&stubApplyWorkflow{applyResult: resW}, nil)
	assert.True(t, len(e3.messages()) == 3 && !strings.Contains(e3.messages()[2], "s3cret"))
	prev := applyAuditTimeout
	applyAuditTimeout = 40 * time.Millisecond
	t.Cleanup(func() { applyAuditTimeout = prev })
	_, r4 := runA(&stubApplyWorkflow{applyResult: orgRes("w1"), applyErr: errors.New("disk full")}, &g1StallingEmitter{})
	assert.True(t, len(r4) == 1 && r4[0].Status == models.HistoryStatusFailed)

	em := &recordingEmitter{}
	jA := newBatchJob([]string{af}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: &stubApplyWorkflow{applyResult: orgRes()}, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second}, Emitter: em}})
	jA.SetResultDirect(af, g1MR(af, am))
	jA.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	jA.lifecycle.MarkCompleted()
	jA.lifecycle.applyGeneration = 10
	require.NoError(t, jA.Controller().StartApply(context.Background(), ApplyPhaseConfig{Destination: "/output", OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}}))
	require.NoError(t, jA.Controller().Wait())
	assert.Equal(t, uint64(11), em.recorded()[0].eventCtx["apply_generation"])

	for _, retOK := range []bool{true, false} {
		var lookup *g1BlockingCollisionRepo
		if retOK {
			lookup = &g1BlockingCollisionRepo{entered: make(chan struct{}), release: make(chan struct{}), retOK: true}
		} else {
			db := newActressEditTestDB(t)
			mv, act := models.Movie{ContentID: "c1", ID: "C-1"}, models.Actress{FirstName: "Col", Verified: true, Origin: "user"}
			require.NoError(t, db.Create(&mv).Error)
			require.NoError(t, db.Create(&act).Error)
			cr := models.MovieCredit{MovieContentID: mv.ContentID, ActressID: act.ID, CreditedName: "Col"}
			require.NoError(t, db.Create(&cr).Error)
			require.NoError(t, db.Create(&models.CreditCollision{CreditID: cr.ID, MovieContentID: mv.ContentID, Field: models.CreditFieldCreditedName, Status: models.CollisionStatusOpen}).Error)
			lookup = &g1BlockingCollisionRepo{CreditCollisionRepositoryInterface: db.Repositories().CreditCollisionRepo, entered: make(chan struct{}), release: make(chan struct{})}
		}
		wfG := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "x"}}}
		inG := makeApplyInputs(wfG)
		inG.CollisionRepo = lookup
		rG := &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "C-1", ContentID: "c1"}}
		inG.Results["/in/c.mp4"] = rG
		inG.Updater.UpdateFileResult("/in/c.mp4", rG)
		ctxG, canG := context.WithCancel(context.Background())
		doneG := make(chan struct{})
		go func() { NewApplyPhase().Run(ctxG, inG, ApplyPhaseConfig{Destination: t.TempDir()}); close(doneG) }()
		<-lookup.entered
		canG()
		close(lookup.release)
		<-doneG
		assert.True(t, inG.Lifecycle.(*stubLifecycle).cancelled && wfG.getApplyCalled() == 0)
	}

	for _, tc := range []struct {
		counts       map[string]int64
		err          error
		code, reason string
	}{
		{map[string]int64{"movie": 1}, nil, models.FileErrorCodeCreditConflict, "apply blocked by an open credit collision"},
		{nil, errors.New("db down"), models.FileErrorCodeCreditStatusUnavailable, "apply blocked because credit collision status is unavailable"},
	} {
		for _, pre := range []bool{false, true} {
			calls := 0
			repo := &stubCollisionRepo{
				countOpenByMovieBatchFn: func(_ context.Context, ids []string) (map[string]int64, error) {
					calls++
					assert.Equal(t, []string{"movie"}, ids)
					return tc.counts, tc.err
				},
			}
			t.Cleanup(func() { assert.Equal(t, 1, calls) })
			in, orig := makeApplyInputs(&stubApplyWorkflow{}), &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "movie", ContentID: "movie"}}
			in.CollisionRepo, in.Results["s.mp4"] = repo, orig
			if pre {
				in.Updater.UpdateFileResult("s.mp4", orig.Clone())
			}
			fCnt, pFail := 0, 0
			NewApplyPhase().Run(t.Context(), in, ApplyPhaseConfig{Destination: t.TempDir(), OnFileFailed: func(string, string) { fCnt++ }, OnPhaseComplete: func(_, f int) { pFail = f }})
			st := in.Updater.(*stubUpdater).getResult("s.mp4")
			assert.True(t, st.ErrorCode == tc.code && st.Error == tc.reason && fCnt == 1 && pFail == 1)
		}
	}
	for _, tc := range []struct {
		cur  string
		base *resultstore.MovieResult
	}{
		{models.FileErrorCodeCreditConflict, nil},
		{models.FileErrorCodeCreditStatusUnavailable, &resultstore.MovieResult{ErrorCode: models.FileErrorCodeCreditConflict}},
		{string(models.ScraperErrorKindBlocked), &resultstore.MovieResult{ErrorCode: string(models.ScraperErrorKindBlocked)}},
		{downloader.PosterRecropRequiredCode, &resultstore.MovieResult{ErrorCode: downloader.PosterRecropRequiredCode}},
	} {
		cur := &resultstore.MovieResult{ErrorCode: tc.cur}
		clearPriorCreditGateError(cur, tc.base)
		assert.Equal(t, tc.cur, cur.ErrorCode)
	}

	for _, wrapped := range []bool{false, true} {
		st, r := resultstore.New(1, []string{af}), g1MR(af, am)
		r.VideoOutcome = "skipped"
		st.UpdateFileResult(af, r)
		before, _ := st.GetMovieResult(af)
		conf := &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE", Collision: videocollision.Collision{Source: af, Destination: "/lib/a.mp4", Kind: "file", ReviewToken: "tok"}}
		var aErr error = conf
		if wrapped {
			aErr = fmt.Errorf("wrap: %w", conf)
		}
		in := makeApplyInputs(nil)
		in.Updater = st
		out := interpretApplyResult(af, r.Movie, time.Now().Add(-time.Second), time.Minute, in, ApplyPhaseConfig{}, t.Context(), &ApplyFileContext{FilePath: af, Movie: r.Movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: r.Movie.Clone()}, nil, aErr)
		cur, _ := st.GetMovieResult(af)
		assert.True(t, out.Failed && cur.VideoOutcome == "" && cur.ErrorCode == conf.Code)
		assert.Equal(t, conf, cur.VideoCollision)
	}
	for _, code := range []string{"VIDEO_COLLISION_STALE", "VIDEO_COLLISION_UNRESOLVED", "VIDEO_COLLISION_REFRESHED"} {
		st, r := resultstore.New(1, []string{af}), g1MR(af, am)
		r.Status, r.Error, r.ErrorCode, r.VideoCollision = models.JobStatusFailed, "prior", code, &videocollision.ConflictError{Code: code}
		st.UpdateFileResult(af, r)
		before, _ := st.GetMovieResult(af)
		in := makeApplyInputs(nil)
		in.Updater = st
		out := interpretApplyResult(af, r.Movie, time.Now(), time.Minute, in, ApplyPhaseConfig{}, t.Context(), &ApplyFileContext{FilePath: af, Movie: r.Movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: r.Movie.Clone()}, &workflow.ApplyResult{Movie: r.Movie.Clone(), VideoOutcome: "replaced"}, nil)
		cur, _ := st.GetMovieResult(af)
		assert.True(t, out.Success && !out.Failed && cur.VideoOutcome == "replaced" && cur.VideoCollision == nil && cur.ErrorCode == "")
	}
}
