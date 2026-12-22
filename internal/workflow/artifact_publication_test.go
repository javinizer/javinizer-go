package workflow

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

func reopenPublicationRecoveryDB(t *testing.T, env *copyIntentE2EEnv) {
	t.Helper()
	var rows []struct{ Name, File string }
	require.NoError(t, env.db.Raw("PRAGMA database_list").Scan(&rows).Error)
	file := ""
	for _, r := range rows {
		if r.Name == "main" {
			file = r.File
		}
	}
	require.NotEmpty(t, file)
	require.NoError(t, env.db.Close())
	fresh, err := database.New(&database.Config{Type: "sqlite", DSN: file, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = fresh.Close() })
	env.db, env.repo = fresh, database.NewBatchFileOperationRepository(fresh)
}

func g3PubClaimsFree(t *testing.T, fs afero.Fs, tracker *organizer.DuplicateTracker, src, target string) {
	t.Helper()
	rel, err := fsutil.AcquireReplacementBusy(fs, target)
	require.NoError(t, err)
	rel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, dup := tracker.ObserveClaim(ctx, src+".next", target, true)
	defer tracker.ReleaseClaim(src+".next", target)
	require.True(t, ctx.Err() == nil && !dup)
}

type g3PubWFStub struct{ cmd ApplyCmd }

func (s *g3PubWFStub) Execute(_ context.Context, cmd ApplyCmd) (*ApplyResult, error) {
	s.cmd = cmd
	return &ApplyResult{Movie: cmd.Movie}, nil
}
func (*g3PubWFStub) planDuplicatePriming(context.Context, ApplyCmd) (organizer.DuplicatePriming, error) {
	return organizer.DuplicatePriming{}, nil
}

func TestApplyGuardAndConfirmAndFenceWiring(t *testing.T) {
	env := setupCopyIntentE2E(t, "guard-replan-failure")
	tr := organizer.NewDuplicateTracker(false)
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	cmd.Organize.DuplicateTracker = tr
	plan, _ := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, ForceUpdate: true, MoveFiles: true})
	wfWrite(t, env.fs, plan.TargetPath, "old video")
	guard := &pr260PublicationFaultOrganizer{Organizer: env.org, failPlanAt: 4}
	guard.onPlan = func(c organizer.OrganizeCmd) {
		if guard.planCalls == 4 {
			require.False(t, c.ForceUpdate)
			wfNoExist(t, env.fs, plan.TargetPath)
			rows, _ := env.repo.FindByBatchJobID(t.Context(), env.jobID)
			l, _ := models.ParseGeneratedFiles(rows[0].GeneratedFiles)
			g3Eq(t, env.fs, l.Replacements[0].Backup, "old video")
		}
	}
	env.orch.organizer = guard
	res, err := env.orch.Execute(t.Context(), cmd)
	require.ErrorContains(t, err, "guard staged video publication")
	g3Eq(t, env.fs, plan.TargetPath, "old video")
	g3PubClaimsFree(t, env.fs, tr, env.source, plan.TargetPath)
	require.Empty(t, p3Ledger(t, env.repo, res.OperationID).Replacements)
	e2 := setupCopyIntentE2E(t, "sidecar-confirm-failure")
	fs, targetPtr, armedPtr := newResidentConfirmationFaultFS(e2.fs)
	real := g3NewOrg(t, fs, "<ID>", "<ID>", operationmode.OperationModeOrganize, true, false)
	e2.orch.fs, e2.orch.organizer = fs, real
	tr2 := organizer.NewDuplicateTracker(false)
	c2 := pr260FencedCommand(&e2.movie, e2.match, e2.dest, pr260FencedCounter(t, e2.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	c2.Organize.DuplicateTracker = tr2
	p2, _ := real.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: e2.match, Movie: &e2.movie, DestDir: e2.dest})
	foreign := filepath.Join(p2.TargetDir, "keep.txt")
	wfWrite(t, e2.fs, foreign, "user")
	orig := observeBoundSidecarPublish
	t.Cleanup(func() { observeBoundSidecarPublish = orig })
	observeBoundSidecarPublish = func(b *downloader.ReplacementBatch, dst string, id *fsutil.BoundInstallIdentity) error {
		e := orig(b, dst, id)
		*targetPtr, *armedPtr = dst, true
		return e
	}
	res2, err := e2.orch.Execute(t.Context(), c2)
	require.True(t, errors.Is(err, os.ErrPermission) && !*armedPtr)
	g3PubClaimsFree(t, e2.fs, tr2, e2.source, p2.TargetPath)
	reopenPublicationRecoveryDB(t, e2)
	require.Len(t, p3Ledger(t, e2.repo, res2.OperationID).PlannedDeletes, 2)
	rev := g3Revert(t, e2)
	require.Zero(t, rev.Failed+rev.Skipped)
	g3Eq(t, e2.fs, foreign, "user")
	fencer, stub := g3LegacyFencer{}, &g3PubWFStub{}
	_, err = (&Workflow{apply: stub}).Apply(context.Background(), ApplyCmd{Movie: &models.Movie{ID: "W", ContentID: "w"}, PublicationFence: fencer})
	require.True(t, err == nil && stub.cmd.PublicationFence == fencer)
}

type g3ResPubOpts struct {
	kind, scenario                                 string
	move, mixedNFO, swapPostFail, removeFault, nop bool
}

func g3RunResidentPubFailure(t *testing.T, opts g3ResPubOpts) {
	t.Helper()
	env := setupCopyIntentE2E(t, "review-artifact-failure")
	_ = env.fs.Remove(env.multipart)
	if opts.kind != "subtitle" {
		_ = env.fs.Remove(env.subtitle)
	}
	targetDir := filepath.Join(env.dest, env.movie.ID)
	require.NoError(t, env.fs.MkdirAll(targetDir, 0755))
	target := filepath.Join(targetDir, env.movie.ID+".mp4")
	require.NoError(t, os.Link(env.source, target))
	armed, prefix, removals := false, "", 0
	fs := &hookLstaterFS{hookFS: hookFS{
		Fs: env.fs,
		onOpenFile: func(p string, fl int, perm os.FileMode) (afero.File, error) {
			if armed && !opts.removeFault && fl&os.O_CREATE != 0 && ((prefix == "" && filepath.Dir(p) == targetDir) || (prefix != "" && strings.HasPrefix(p, prefix))) {
				return nil, os.ErrPermission
			}
			return env.fs.OpenFile(p, fl, perm)
		},
		onRemove: func(p string) error {
			if armed && opts.removeFault && strings.Contains(p, ".vac.") {
				if info, err := env.fs.Stat(p); err == nil && info.Size() > 0 {
					removals++
					return os.ErrPermission
				}
			}
			return env.fs.Remove(p)
		},
	}}
	poster := pr260PosterBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(poster)
	}))
	defer srv.Close()
	env.movie.Poster.PosterURL = srv.URL + "/poster.jpg"
	orch := pr260RealApply(fs, &env.movie, organizer.MediaFormatConfig{PosterFormat: "poster.jpg"}, srv.Client(), true)
	orch.revertLog, orch.organizer = env.orch.revertLog, g3NewOrg(t, fs, "<ID>", "<ID>", operationmode.OperationModeOrganize, true, false)
	output, nfoPath, foreignBody := "", "", "foreign"
	foreign := opts.scenario == "foreign successor" || opts.mixedNFO
	swapForeign := func(p string) string {
		b := wfRead(t, env.fs, p)
		_ = env.fs.Rename(p, p+".saved")
		wfWrite(t, env.fs, p, b)
		return b
	}
	fence := postPublishFence{movie: &env.movie, err: errors.New("fence"), after: func() {
		entries, _ := afero.ReadDir(env.fs, targetDir)
		for _, e := range entries {
			ext, p := filepath.Ext(e.Name()), filepath.Join(targetDir, e.Name())
			if ext == ".nfo" {
				nfoPath = p
			}
			if (opts.kind == "subtitle" && ext == ".srt") || (opts.kind == "nfo" && ext == ".nfo") || (opts.kind == "poster" && ext == ".jpg") {
				output = p
			}
		}
		if foreign {
			foreignBody = swapForeign(output)
			if opts.mixedNFO {
				prefix, armed = nfoPath, true
			}
		} else if !opts.nop && opts.scenario != "successful rollback" {
			armed = true
		}
	}}
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, opts.move, organizer.LinkModeNone, false, false)
	cmd.PublicationFence, cmd.GenerateNFO, cmd.Download = fence, opts.kind == "nfo" || opts.mixedNFO, opts.kind == "poster"
	res, err := orch.Execute(t.Context(), cmd)
	require.Error(t, err)
	armed = false
	if opts.removeFault {
		require.Positive(t, removals)
	}
	if opts.swapPostFail {
		foreignBody, foreign = swapForeign(output), true
	} else if opts.nop {
		require.True(t, res.PrePublication)
	}
	reopenPublicationRecoveryDB(t, env)
	g3Revert(t, env)
	if foreign {
		g3Eq(t, env.fs, output, foreignBody)
	} else {
		wfNoExist(t, env.fs, output)
	}
	require.FileExists(t, target)
}

func TestResidentPublicationArtifactFailureUndo(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false, true} {
			for _, sc := range []string{"owned refusal", "foreign successor", "successful rollback"} {
				g3RunResidentPubFailure(t, g3ResPubOpts{kind: kind, scenario: sc, move: move})
			}
		}
	}
}
func TestResidentPublicationMixedOwnForeignUndo(t *testing.T) {
	for _, move := range []bool{false, true} {
		g3RunResidentPubFailure(t, g3ResPubOpts{kind: "subtitle", move: move, mixedNFO: true})
	}
}
func TestResidentPublicationSwapAfterFailureBeforeUndo(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false, true} {
			g3RunResidentPubFailure(t, g3ResPubOpts{kind: kind, move: move, swapPostFail: true})
		}
	}
}
func TestResidentPublicationActualUnlinkFailureUndo(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		g3RunResidentPubFailure(t, g3ResPubOpts{kind: kind, removeFault: true})
	}
}
func TestResidentPublicationCompensatedOutputNoop(t *testing.T) {
	for _, kind := range []string{"subtitle", "nfo", "poster"} {
		for _, move := range []bool{false, true} {
			g3RunResidentPubFailure(t, g3ResPubOpts{kind: kind, move: move, nop: true})
		}
	}
}

func g3RunWeakProofRetained(t *testing.T, move, symlink bool) {
	env := setupCopyIntentE2E(t, "review-weak-recovery")
	out := filepath.Join(t.TempDir(), "owned.srt")
	if symlink {
		g3SymOrSkip(t, "same-target", out)
		_ = os.Rename(out, out+".saved")
		require.NoError(t, os.Symlink("same-target", out))
	} else {
		wfWrite(t, env.fs, out, "retain")
	}
	proof := models.DeleteEntry{Path: out, RecoveryUnproven: true}
	ledger, typ := models.GeneratedFilesJSON{PrimaryResident: true}, models.OperationTypeCopy
	if move {
		typ, ledger.MoveBack = models.OperationTypeMove, []models.FileMove{{OriginalPath: out + ".original", NewPath: out, Proof: &proof}}
	} else {
		ledger.PlannedDeletes = []models.DeleteEntry{proof}
	}
	row := &models.BatchFileOperation{BatchJobID: env.jobID, MovieID: env.movie.ID, OriginalPath: env.source, OperationType: typ, RevertStatus: models.RevertStatusFailed, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
	require.NoError(t, env.repo.Create(t.Context(), row))
	reopenPublicationRecoveryDB(t, env)
	undone := g3Revert(t, env)
	require.True(t, undone.Succeeded == 0 && undone.Failed == 1)
}

func TestResidentPublicationWeakProofNotReportedSuccess(t *testing.T) {
	for _, m := range []bool{false, true} {
		g3RunWeakProofRetained(t, m, false)
	}
}
func TestResidentPublicationSamePayloadLinkRetained(t *testing.T) {
	for _, m := range []bool{false, true} {
		g3RunWeakProofRetained(t, m, true)
	}
}

func g3RunResidentSubMoveFault(t *testing.T, id string, hook func(*copyIntentE2EEnv, *organizer.OrganizeResult)) (*copyIntentE2EEnv, *ApplyResult, string) {
	env := setupCopyIntentE2E(t, id)
	_ = env.fs.Remove(env.multipart)
	dir := filepath.Join(env.dest, env.movie.ID)
	require.NoError(t, env.fs.MkdirAll(dir, 0755))
	primary := filepath.Join(dir, env.movie.ID+".mp4")
	require.NoError(t, os.Link(env.source, primary))
	env.orch.organizer = &pr260PublicationFaultOrganizer{
		Organizer:    g3NewOrg(t, env.fs, "<ID>", "<ID>", operationmode.OperationModeOrganize, true, false),
		afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) { hook(env, res) },
	}
	res, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.Error(t, err)
	return env, res, primary
}

func TestResidentPublicationUnarmedForeignMovedSubtitleRetained(t *testing.T) {
	var output string
	var foreign os.FileInfo
	env, _, primary := g3RunResidentSubMoveFault(t, "review-unarmed-foreign", func(e *copyIntentE2EEnv, res *organizer.OrganizeResult) {
		for _, sr := range res.Subtitles {
			if sr.Moved {
				output = sr.NewPath
				b := wfRead(t, e.fs, output)
				_ = e.fs.Rename(output, output+".saved")
				wfWrite(t, e.fs, output, b)
				foreign = g3Stat(t, e.fs, output)
			}
		}
	})
	reopenPublicationRecoveryDB(t, env)
	g3Revert(t, env)
	g3Same(t, env.fs, output, foreign)
	require.FileExists(t, primary)
}

func TestResidentPublicationMissingMoveProofRetainsRetryable(t *testing.T) {
	output := ""
	env, res, _ := g3RunResidentSubMoveFault(t, "missing-move-proof", func(_ *copyIntentE2EEnv, r *organizer.OrganizeResult) {
		for i, sr := range r.Subtitles {
			if sr.Moved {
				output, r.Subtitles[i].InstalledIdentity = sr.NewPath, nil
			}
		}
	})
	require.True(t, p3Ledger(t, env.repo, res.OperationID).MoveBack[0].Proof.RecoveryUnproven)
	reopenPublicationRecoveryDB(t, env)
	require.Equal(t, 1, g3Revert(t, env).Failed)
	require.FileExists(t, output)
}

func TestReplacementBusyControlNames(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"fanart.jpg.dlbusy", true}, {"fanart.jpg.dlbusy.takeover-123-abcd", true},
		{"fanart.jpg.dlbusy.quarantine-123-0", true}, {"fanart.jpg.dlbusy.takeover-123-ffffffffffffffff", true},
		{"fanart.jpg.dlbusy.vac." + tok, true}, {"fanart.jpg.dlbusy.takeover-123-abcd.vac." + tok, true},
		{"fanart.jpg.dlbusy.quarantine-123-abcd.vac." + tok + ".vac." + tok, true},
		{"FANART.JPG.DLBUSY.TAKEOVER-123-ABCD.VAC." + strings.ToUpper(tok), true},
		{"movie.dlbusy.nfo", false}, {"movie.dlbusy.takeover-123-abcd.nfo", false}, {"movie.dlbusy.takeover-pid-abcd", false},
		{"movie.dlbusy.takeover-0-abcd", false}, {"movie.dlbusy.takeover-001-abcd", false}, {"movie.dlbusy.takeover-123-abcdef12345678901", false},
		{"movie.dlbusy.quarantine-123-xyz", false}, {"movie.dlbusy.takeover-123-abcd.trailing", false},
		{"movie.dlbusy.vac.001", false}, {"movie.dlbusy.vac." + tok + ".nfo", false}, {"movie.dlbusy-reference.txt", false}, {"", false},
	} {
		require.Equal(t, tc.want, stagedBusyReservation(tc.name), tc.name)
	}
}

func TestReplacementBusyControlNamesMatchProducers(t *testing.T) {
	base, root := afero.NewOsFs(), t.TempDir()
	foreignRel, foreignTok, _ := fsutil.AcquireReplacementBusyEx(base, filepath.Join(root, "foreign"))
	defer foreignRel()
	var names []string
	var marker, pendingTok string
	fs := &hookLstaterFS{hookFS: hookFS{
		Fs: base,
		onOpenFile: func(p string, fl int, m os.FileMode) (afero.File, error) {
			if fl&os.O_EXCL != 0 {
				names = append(names, p)
			}
			return base.OpenFile(p, fl, m)
		},
		onRename: func(o, n string) error {
			if err := base.Rename(o, n); err != nil {
				return err
			}
			if o == marker && pendingTok != "" {
				tok := pendingTok
				pendingTok = ""
				_ = afero.WriteFile(base, n, []byte(tok), 0o600)
				return afero.WriteFile(base, o, []byte(tok), 0o600)
			}
			return nil
		},
	}}
	for _, art := range []string{"movie.dlbusy.nfo", "日本語.dlbusy.fanart.jpg"} {
		for i := 0; i < 3; i++ {
			dst := filepath.Join(root, art)
			rel, _ := fsutil.AcquireReplacementBusy(fs, dst)
			rel()
			marker, pendingTok = fsutil.ReplacementBusyPath(dst), foreignTok
			_ = afero.WriteFile(base, marker, []byte("pid=999999999,time=1"), 0o600)
			_, err := fsutil.AcquireReplacementBusy(fs, dst)
			require.ErrorIs(t, err, fsutil.ErrReplacementBusy)
			_ = base.Remove(marker)
			marker = ""
		}
	}
	tk, qr, vc := false, false, false
	for _, g := range names {
		n := filepath.Base(g)
		require.True(t, stagedBusyReservation(n) && !stagedBusyReservation(n+".nfo"), n)
		tk, qr, vc = tk || strings.Contains(n, ".takeover-"), qr || strings.Contains(n, ".quarantine-"), vc || strings.Contains(n, ".vac.")
	}
	require.True(t, tk && qr && vc)
}

func FuzzReplacementBusyControlNamesPreserveArtifactExtensions(f *testing.F) {
	for _, s := range []string{"movie", "movie.dlbusy", "movie.dlbusy.takeover-123-abcd", "movie.dlbusy.quarantine-123-abcd"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		for _, ext := range []string{".nfo", ".jpg", ".mp4", ".srt"} {
			require.False(t, stagedBusyReservation(name+ext))
		}
	})
}

func TestArtifactStageResidentAliasProof(t *testing.T) {
	for _, kind := range []string{"hardlink", "no lstat capability", "source lookup error", "source followed", "source weak", "source directory", "source symlink", "target lookup error", "target followed", "target weak", "target symlink", "different inode same metadata", "source replaced after target", "source recheck error", "source recheck followed"} {
		base, dir := afero.NewOsFs(), t.TempDir()
		src, target := filepath.Join(dir, "source.mkv"), filepath.Join(dir, "target.mkv")
		wfWrite(t, base, src, "video")
		require.NoError(t, os.Link(src, target))
		orig := g3Lstat(t, src)
		switch kind {
		case "source directory":
			_ = base.Remove(src)
			_ = base.Mkdir(src, 0755)
		case "source symlink", "target symlink":
			p, ref := map[bool]string{true: src, false: target}[kind == "source symlink"], map[bool]string{true: target, false: src}[kind == "source symlink"]
			_ = base.Remove(p)
			g3SymOrSkip(t, ref, p)
		case "different inode same metadata":
			_ = base.Remove(target)
			_ = afero.WriteFile(base, target, []byte("video"), orig.Mode().Perm())
			_ = base.Chtimes(target, orig.ModTime(), orig.ModTime())
		}
		visits := 0
		var probe afero.Fs = &hookLstaterFS{
			hookFS: hookFS{Fs: base},
			onLstat: func(p string) (os.FileInfo, bool, error) {
				if p == src {
					visits++
					if kind == "source lookup error" || (kind == "source recheck error" && visits == 2) {
						return nil, true, os.ErrPermission
					}
				} else if kind == "target lookup error" {
					return nil, true, os.ErrPermission
				}
				info, did, err := base.(afero.Lstater).LstatIfPossible(p)
				if (p == src && kind == "source followed") || (p == target && kind == "target followed") || (p == src && visits == 2 && kind == "source recheck followed") {
					did = false
				}
				if (p == src && kind == "source weak") || (p == target && kind == "target weak") {
					info = weakIdentityInfo{info}
				}
				if p == target && kind == "source replaced after target" {
					_ = base.Rename(src, src+".old")
					_ = afero.WriteFile(base, src, []byte("video"), orig.Mode().Perm())
					_ = base.Chtimes(src, orig.ModTime(), orig.ModTime())
				}
				return info, did, err
			},
		}
		if kind == "no lstat capability" {
			probe = struct{ afero.Fs }{base}
		}
		require.Equal(t, kind == "hardlink", artifactSameRegularFile(probe, src, target), kind)
	}
}

func TestPublicationRecoveryReconcilesOnlyManagedClaims(t *testing.T) {
	ledger := models.GeneratedFilesJSON{Delete: []string{"/managed", "/other"}, PlannedDeletes: []models.DeleteEntry{{Path: "/managed"}, {Path: "/other"}}, MoveBack: []models.FileMove{{NewPath: "/managed"}, {NewPath: "/other"}}}
	proof := models.DeleteEntry{Path: "/owned", IdentityPinned: true}
	next := reconcilePublicationRecovery(ledger, &models.PublicationRecovery{Managed: []string{"/managed"}, Deletes: []models.DeleteEntry{proof}, Moves: []models.FileMove{{NewPath: "/moved", Proof: &proof}}})
	require.True(t, len(next.Delete) == 1 && len(next.PlannedDeletes) == 2 && len(next.MoveBack) == 2)
	_, _, _, err := completionLedgerMergeOpt("invalid", "invalid", "", true, &models.PublicationRecovery{})
	require.Error(t, err)
}

func TestSharedArtifactCoordinator(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fanart.jpg")
	newC := func(names ...string) *SharedArtifactCoordinator { return NewSharedArtifactCoordinator(names) }
	c := newC("p1", "p2")
	f, _ := c.Claim(t.Context(), p, "same", "p1")
	ch := make(chan SharedArtifactClaim, 1)
	go func() { cl, _ := c.Claim(t.Context(), p, "same", "p2"); ch <- cl }()
	c.Complete(f, SharedArtifactPublished)
	require.True(t, f.OwnsPublication() && !(<-ch).OwnsPublication())
	c.Done("p1")
	c.Done("p2")
	c = newC("p1", "p2")
	f, _ = c.Claim(t.Context(), p, "first", "p1")
	c.Complete(f, SharedArtifactPublished)
	_, err := c.Claim(t.Context(), p, "different", "p2")
	require.ErrorContains(t, err, "content conflict")
	c = newC("p1", "p2")
	f, _ = c.Claim(t.Context(), p, "same", "p1")
	go func() { cl2, _ := c.Claim(t.Context(), p, "same", "p2"); ch <- cl2 }()
	c.Complete(f, SharedArtifactSafeToPromote)
	c.Done("p1")
	p2 := <-ch
	require.True(t, p2.OwnsPublication())
	c.Complete(p2, SharedArtifactPublished)
	for _, disp := range []SharedArtifactCompletionDisposition{SharedArtifactPoisoned, SharedArtifactCompletionDisposition(255)} {
		c = newC("p1", "p2", "p3")
		o, _ := c.Claim(t.Context(), p, "same", "p1")
		w := make(chan error, 1)
		go func() { _, e := c.Claim(t.Context(), p, "same", "p2"); w <- e }()
		c.Complete(o, disp)
		_, err = c.Claim(t.Context(), p, "same", "p3")
		require.True(t, <-w != nil && err != nil)
	}
	c = newC("p1", "p2")
	_, _ = c.Claim(t.Context(), p, "same", "p1")
	c.Done("p1")
	_, err = c.Claim(t.Context(), p, "same", "p2")
	require.ErrorContains(t, err, "poisoned")
	c = newC("p1", "p2")
	ctx, cancel := context.WithCancel(context.Background())
	started, resE := make(chan struct{}), make(chan error, 1)
	go func() { close(started); _, e := c.Claim(ctx, p, "same", "p2"); resE <- e }()
	<-started
	cancel()
	require.ErrorIs(t, <-resE, context.Canceled)
	c.Done("p2")
	cl, _ := c.Claim(t.Context(), p, "same", "p1")
	require.True(t, cl.OwnsPublication())
	c = newC("p1", "p2")
	f, _ = c.Claim(t.Context(), p, "same", "p1")
	go func() { _, e := c.Claim(t.Context(), p, "same", "p2"); resE <- e }()
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.paths[f.key] != nil && c.paths[f.key].candidates["p2"] == "same"
	}, time.Second, time.Millisecond)
	c.mu.Lock()
	delete(c.paths, f.key)
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	require.ErrorContains(t, <-resE, "retired")
	var nilC *SharedArtifactCoordinator
	nc, _ := nilC.Claim(t.Context(), "u", "d", "p")
	nilC.Complete(nc, SharedArtifactPublished)
	nilC.Done("p")
	cd, absF := newC("p1", "p2"), newC("p")
	absF.absolute = func(string) (string, error) { return "", errors.New("cwd") }
	_, e1 := cd.Claim(t.Context(), p, "first", "unknown")
	_, e2 := absF.Claim(t.Context(), p, "first", "p")
	df, _ := cd.Claim(t.Context(), p, "first", "p1")
	df2, _ := cd.Claim(t.Context(), p, "first", "p1")
	_, e3 := cd.Claim(t.Context(), p, "changed", "p1")
	cd.Complete(SharedArtifactClaim{}, SharedArtifactPublished)
	cd.Complete(df, SharedArtifactPublished)
	cd.Complete(df, SharedArtifactPublished)
	cd.Done("unknown")
	cd.Done("p1")
	_, e4 := cd.Claim(t.Context(), p, "first", "p1")
	cd.Done("p1")
	ds1, _ := cd.Claim(t.Context(), p, "first", "p2")
	ds2, _ := cd.Claim(t.Context(), p, "first", "p2")
	require.True(t, e1 != nil && e2 != nil && e3 != nil && e4 != nil && df2.OwnsPublication() && !ds1.OwnsPublication() && !ds2.OwnsPublication())
	contenders := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7"}
	sc, sp := NewSharedArtifactCoordinator(contenders), filepath.Join(t.TempDir(), "shared.jpg")
	var owners atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, ct := range contenders {
		wg.Add(1)
		go func(ct string) {
			defer wg.Done()
			defer sc.Done(ct)
			<-start
			cl, e := sc.Claim(t.Context(), sp, "same", ct)
			require.NoError(t, e)
			if cl.OwnsPublication() {
				owners.Add(1)
				sc.Complete(cl, SharedArtifactPublished)
			}
		}(ct)
	}
	close(start)
	wg.Wait()
	require.True(t, owners.Load() == 1 && len(sc.paths) == 0)
	root := t.TempDir()
	checkPair := func(a, b string, same bool) {
		pc := newC("p1", "p2")
		fa, _ := pc.Claim(t.Context(), a, "same", "p1")
		pc.Complete(fa, SharedArtifactPublished)
		pc.Done("p1")
		sb, _ := pc.Claim(t.Context(), b, "same", "p2")
		require.True(t, sb.OwnsPublication() == !same && (fa.key == sb.key) == same)
		if sb.OwnsPublication() {
			pc.Complete(sb, SharedArtifactPublished)
		}
		pc.Done("p2")
	}
	if runtime.GOOS == "windows" {
		p1 := filepath.Join(root, "Library", "Poster.jpg")
		wfOSWrite(t, p1, "poster")
		checkPair(p1, filepath.ToSlash(filepath.Join(root, "library", "poster.JPG")), true)
	} else {
		p1, p2 := filepath.Join(root, "library", "poster.jpg"), filepath.Join(root, `library\poster.jpg`)
		wfOSWrite(t, p1, "slash")
		wfOSWrite(t, p2, "backslash")
		checkPair(p1, p2, false)
		upper, lower := filepath.Join(root, "Poster.jpg"), filepath.Join(root, "poster.jpg")
		wfOSWrite(t, upper, "upper")
		if file, e := os.OpenFile(lower, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); e == nil {
			_ = file.Close()
			checkPair(upper, lower, false)
		}
	}
}

func TestArtifactDigestErrorsPropagateFromSharedPreflight(t *testing.T) {
	for _, tc := range []struct {
		want            string
		openE, rdE, clE bool
	}{{"open staged artifact", true, false, false}, {"digest staged artifact", false, true, false}, {"close staged artifact", false, false, true}} {
		src := filepath.Join("stage", "owned", "movie.nfo")
		base := wfMemFS(t, map[string]string{src: "meta"})
		fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
			if tc.openE {
				return nil, errors.New("open")
			}
			f, err := base.Open(n)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: f,
				onRead: func(p []byte) (int, error) {
					if tc.rdE {
						return 0, errors.New("read")
					}
					return f.Read(p)
				},
				onClose: func() error {
					e := f.Close()
					if tc.clE {
						return errors.New("close")
					}
					return e
				},
			}, nil
		}}
		stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: filepath.Join("library", "movie"), original: ApplyCmd{ArtifactCoordinator: NewSharedArtifactCoordinator([]string{"p1"}), ArtifactOwnerKey: "p1"}, publishCtx: context.Background()}
		_, err := stage.installPaths([]string{src}, nil, "", "", nil)
		require.ErrorContains(t, err, tc.want)
	}
}

func TestArtifactSharedConsumerSkipsInstallAndResultPaths(t *testing.T) {
	root, finalRoot := filepath.Join("stage", "owned"), filepath.Join("library", "movie")
	src, target := filepath.Join(root, "movie.nfo"), filepath.Join(finalRoot, "movie.nfo")
	fs, c := wfMemFS(t, map[string]string{src: "meta"}), NewSharedArtifactCoordinator([]string{"p1", "p2"})
	dig, _ := artifactDigest(fs, src)
	cl, _ := c.Claim(t.Context(), target, dig, "p1")
	c.Complete(cl, SharedArtifactPublished)
	stage := &artifactStage{fs: fs, root: root, finalRoot: finalRoot, stagedSource: filepath.Join(root, ".source", "movie.mp4"), original: ApplyCmd{Organize: OrganizeOptions{Skip: true}, ArtifactCoordinator: c, ArtifactOwnerKey: "p2"}}
	state := &applyPipelineState{nfoPath: src, downloadPaths: []string{src}}
	require.NoError(t, stage.publishUnderFence(t.Context(), &applyOrchImpl{fs: fs}, OperationID("test"), state, nil))
	require.True(t, state.nfoPath == "" && len(state.downloadPaths) == 0)
	wfNoExist(t, fs, target)
}

func TestArtifactSharedOwnerPublishMarksBegan(t *testing.T) {
	root, finalRoot := filepath.Join("stage", "ownerpublish"), filepath.Join("library", "movie")
	src, target := filepath.Join(root, "movie.nfo"), filepath.Join(finalRoot, "movie.nfo")
	fs := wfMemFS(t, map[string]string{src: "meta"})
	stage := &artifactStage{fs: fs, root: root, finalRoot: finalRoot, original: ApplyCmd{Organize: OrganizeOptions{Skip: true}, ArtifactCoordinator: NewSharedArtifactCoordinator([]string{"p1"}), ArtifactOwnerKey: "p1"}, publishCtx: context.Background()}
	_, err := stage.installPaths([]string{src}, nil, "", "", nil)
	require.True(t, err == nil && stage.sharedPublishBegan && len(stage.sharedClaims) == 1)
	g3Eq(t, fs, target, "meta")
}

func TestArtifactSharedClaimRejectsUnknownContender(t *testing.T) {
	src := filepath.Join("stage", "owned", "movie.nfo")
	stage := &artifactStage{fs: wfMemFS(t, map[string]string{src: "meta"}), root: filepath.Join("stage", "owned"), finalRoot: filepath.Join("library", "movie"), original: ApplyCmd{ArtifactCoordinator: NewSharedArtifactCoordinator([]string{"p1"}), ArtifactOwnerKey: "unknown"}, publishCtx: context.Background()}
	_, err := stage.installPaths([]string{src}, nil, "", "", nil)
	require.ErrorContains(t, err, "not registered")
}

type g3PanicArtifactFencer struct{}

func (g3PanicArtifactFencer) WithApplyArtifactPublicationFence(context.Context, string, int64, func(*models.Movie) error) error {
	panic("publication panic")
}

func TestArtifactPublishPanicFailsSharedClaim(t *testing.T) {
	p, c := filepath.Join(t.TempDir(), "movie.nfo"), NewSharedArtifactCoordinator([]string{"p1", "p2"})
	cl, _ := c.Claim(t.Context(), p, "same", "p1")
	stage := &artifactStage{fencer: g3PanicArtifactFencer{}, original: ApplyCmd{Movie: &models.Movie{ContentID: "M"}, ArtifactCoordinator: c}, sharedClaims: []SharedArtifactClaim{cl}}
	require.PanicsWithValue(t, "publication panic", func() { _ = stage.publish(t.Context(), &applyOrchImpl{}, &applyPipelineState{}, nil) })
	promoted, _ := c.Claim(t.Context(), p, "same", "p2")
	require.True(t, promoted.OwnsPublication())
}
