package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func mustParseOpID(t *testing.T, opID OperationID) uint {
	t.Helper()
	id, err := strconv.ParseUint(opID, 10, 64)
	require.NoError(t, err)
	return uint(id)
}

type staleFinalizeFencer struct{}

func (staleFinalizeFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}
func (staleFinalizeFencer) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	if err := fn(&models.Movie{}); err != nil {
		return err
	}
	return database.ErrApplyPublicationStale
}

type sealedCopyDigest struct{ path, sha256 string }

type completeCallFaultLog struct {
	RevertLog
	failAt, calls, intentFailAt, intents, deleteFailAt, deletes, reconciles, deleteReconciles, seals int32
	intentErr, deleteErr, reconcileErr, deleteReconcileErr, sealErr                                  error
	deletePaths                                                                                      []models.DeleteEntry
	keepCaptured, movesCaptured                                                                      []models.FileMove
	deleteKeepCaptured                                                                               []string
	sealsCaptured                                                                                    []sealedCopyDigest
	completed                                                                                        *ApplyResult
}

func (l *completeCallFaultLog) Complete(_ context.Context, _ OperationID, r *ApplyResult) error {
	l.completed = r
	if atomic.AddInt32(&l.calls, 1) == l.failAt {
		return errors.New("journal unavailable")
	}
	return nil
}
func (l *completeCallFaultLog) RecordMoveIntent(_ context.Context, _ OperationID, o, n string) error {
	if atomic.AddInt32(&l.intents, 1) == l.intentFailAt {
		return errors.New("intent unavailable")
	}
	l.movesCaptured = append(l.movesCaptured, models.FileMove{OriginalPath: o, NewPath: n})
	return l.intentErr
}
func (l *completeCallFaultLog) RecordDeleteIntent(_ context.Context, _ OperationID, es []models.DeleteEntry) error {
	c := atomic.AddInt32(&l.deletes, 1)
	l.deletePaths = append(l.deletePaths, es...)
	if l.deleteFailAt > 0 && c != l.deleteFailAt {
		return nil
	}
	return l.deleteErr
}
func (l *completeCallFaultLog) ReconcileMoveIntents(_ context.Context, _ OperationID, keep []models.FileMove) error {
	atomic.AddInt32(&l.reconciles, 1)
	l.keepCaptured = append([]models.FileMove(nil), keep...)
	return l.reconcileErr
}
func (l *completeCallFaultLog) ReconcileDeleteIntents(_ context.Context, _ OperationID, keep []string) error {
	atomic.AddInt32(&l.deleteReconciles, 1)
	l.deleteKeepCaptured = append([]string(nil), keep...)
	return l.deleteReconcileErr
}
func (l *completeCallFaultLog) FinalizeDeleteIntentCopyDigest(_ context.Context, _ OperationID, p, d string) error {
	atomic.AddInt32(&l.seals, 1)
	l.sealsCaptured = append(l.sealsCaptured, sealedCopyDigest{p, d})
	return l.sealErr
}

func g3CountRegFiles(fs afero.Fs, root string) int {
	n := 0
	_ = afero.Walk(fs, root, func(_ string, i os.FileInfo, e error) error {
		if e == nil && i.Mode().IsRegular() {
			n++
		}
		return e
	})
	return n
}

func g3SetupDefStage(t *testing.T, slug string, move, subs bool, log RevertLog, fence database.ApplyPublicationFencer, wrapOrg func(*organizer.Organizer, string, string) organizer.OrganizerInterface, wrapFS func(afero.Fs) afero.Fs) (afero.Fs, string, string, string, string, string, string, *organizer.Organizer, *applyOrchImpl, *artifactStage, *organizer.OrganizePlan) {
	t.Helper()
	base, root, src, sub, part, oth, match := pr260FencedFiles(t, slug)
	dest, fs := filepath.Join(root, "library"), base
	if wrapFS != nil {
		fs = wrapFS(base)
	}
	real := g3VerifiedOrg(fs, subs)
	var org organizer.OrganizerInterface = real
	if wrapOrg != nil {
		org = wrapOrg(real, root, sub)
	}
	orch := &applyOrchImpl{fs: fs, organizer: org, revertLog: log}
	cmd := g3VerifiedCmd(slug, match, dest, move, organizer.LinkModeNone)
	if fence != nil {
		cmd.PublicationFence = fence
	}
	st, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	t.Cleanup(st.cleanup)
	sp, err := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: st.stagedSource, Name: filepath.Base(src)}, Movie: st.original.Movie, DestDir: st.root, MoveFiles: move, OperationMode: st.original.OperationMode})
	require.NoError(t, err)
	return base, root, src, sub, part, oth, dest, real, orch, st, sp
}

func g3BuildDefArmEnv(t *testing.T, slug string, wrapFs func(afero.Fs) afero.Fs, wrapOrg func(*organizer.Organizer) organizer.OrganizerInterface) (afero.Fs, *database.DB, *applyOrchImpl, models.Movie, models.FileMatchInfo, string) {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, slug, "")
	base, root, _, _, _, _, match := pr260FencedFiles(t, slug)
	if wrapFs != nil {
		base = wrapFs(base)
	}
	eng := template.NewEngine()
	real := g3NewOrg(t, base, "<ACTRESS>", "<ID>", operationmode.OperationModeOrganize, true, false)
	var org organizer.OrganizerInterface = real
	if wrapOrg != nil {
		org = wrapOrg(real)
	}
	log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), slug, base, nil, nil)
	return base, db, newApplyOrchestrator(base, org, nil, nil, ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}}, eng, log, nil, nil), mv, match, filepath.Join(root, "library")
}

func TestDeferredMovePublishAndRollbackFaults(t *testing.T) {
	base, _, src, _, _, _, match := pr260FencedFiles(t, "ip-copy-fault")
	_, _, err := (&applyOrchImpl{fs: g3StaticOpFS(base, "staged create", src)}).prepareArtifact(context.Background(), ApplyCmd{Movie: &models.Movie{ContentID: "ip-copy-fault"}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, Download: true, OperationMode: operationmode.OperationModeInPlace})
	require.ErrorContains(t, err, "create staged source")
	for _, tc := range []struct {
		name, want    string
		subs, seedNFO bool
		fence         database.ApplyPublicationFencer
		log           *completeCallFaultLog
		wantErr       error
	}{
		{"stale", "", false, false, staleFinalizeFencer{}, nil, database.ErrApplyPublicationStale},
		{"intent", "persist inverse before direct video publication", false, false, nil, &completeCallFaultLog{intentErr: errors.New("down")}, nil},
		{"post_inv", "persist inverse after direct video publication", false, false, nil, &completeCallFaultLog{failAt: 1}, nil},
		{"sub_restore", "persist inverse after direct video publication", true, false, nil, &completeCallFaultLog{failAt: 1}, nil},
		{"art_intent", "journal artifact destination intent", false, true, nil, &completeCallFaultLog{deleteErr: errors.New("down")}, nil},
		{"sub_order", "persist inverse before subtitle publication", true, false, nil, &completeCallFaultLog{intentFailAt: 2}, nil},
		{"reconcile", "reconcile move intents", true, false, nil, &completeCallFaultLog{reconcileErr: errors.New("down")}, nil},
	} {
		var rl RevertLog
		if tc.log != nil {
			rl = tc.log
		}
		b, _, s, sb, pt, o, d, _, orch, st, pl := g3SetupDefStage(t, "def-"+tc.name, true, tc.subs, rl, tc.fence, nil, nil)
		if tc.seedNFO {
			wfWrite(t, b, filepath.Join(pl.TargetDir, "generated.nfo"), "metadata")
		}
		err := st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil)
		if tc.wantErr != nil {
			require.ErrorIs(t, err, tc.wantErr)
		} else {
			require.ErrorContains(t, err, tc.want)
		}
		pr260AssertRetained(t, b, s, sb, pt, o)
		assert.Zero(t, g3CountRegFiles(b, d))
	}
	for _, v := range []string{"arm", "intent", "skipped", "confirm", "sub_arm"} {
		var log RevertLog
		var wrap func(*organizer.Organizer, string, string) organizer.OrganizerInterface
		switch v {
		case "arm":
			wrap = func(r *organizer.Organizer, root, _ string) organizer.OrganizerInterface {
				return &pr260PublicationFaultOrganizer{Organizer: r, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
					for i := range res.Subtitles {
						res.Subtitles[i].NewPath = filepath.Join(root, "missing-parent", filepath.Base(res.Subtitles[i].NewPath))
					}
				}}
			}
		case "intent", "skipped":
			log = &completeCallFaultLog{failAt: 1}
			if v == "skipped" {
				wrap = func(r *organizer.Organizer, _, sb string) organizer.OrganizerInterface {
					return &pr260PublicationFaultOrganizer{Organizer: r, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
						res.Subtitles = append(res.Subtitles, organizer.SubtitleResult{SubtitleMove: models.SubtitleMove{OriginalPath: sb, Copied: true}})
					}}
				}
			}
		}
		b, _, s, sb, _, _, d, real, orch, st, pl := g3SetupDefStage(t, "ds-"+v, true, v != "confirm", log, nil, wrap, nil)
		fp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st.original.Match, Movie: st.original.Movie, DestDir: d, MoveFiles: true, OperationMode: st.original.OperationMode})
		if v == "confirm" {
			st.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == fp.TargetPath {
					return nil, false, errors.New("denied")
				}
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		} else if v == "sub_arm" {
			st.fs = g3StaticOpFS(b, "write", real.PlanSubtitleMoves(fp)[0].NewPath+fsutil.ReplacementBusySuffix)
		}
		require.Error(t, st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil))
		wfExist(t, b, s)
		if v != "arm" {
			wfExist(t, b, sb)
		}
	}
	ledger := &completeCallFaultLog{}
	b, _, s, sb, pt, o, d, real, orch, st, pl := g3SetupDefStage(t, "def-rec-ok", true, true, ledger, nil, nil, nil)
	fp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st.original.Match, Movie: st.original.Movie, DestDir: d, MoveFiles: true, OperationMode: st.original.OperationMode})
	sm := real.PlanSubtitleMoves(fp)
	require.NoError(t, st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil))
	assert.ElementsMatch(t, []models.FileMove{{OriginalPath: s, NewPath: fp.TargetPath}, {OriginalPath: sm[0].OriginalPath, NewPath: sm[0].NewPath}}, ledger.keepCaptured)
	g3Gone(t, b, sb, pt)
	wfExist(t, b, o)
	b2, _, s2, sb2, pt2, o2, d2, real2, orch2, st2, pl2 := g3SetupDefStage(t, "def-skip-sub", true, true, &completeCallFaultLog{}, nil, nil, nil)
	fp2, _ := real2.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st2.original.Match, Movie: st2.original.Movie, DestDir: d2, MoveFiles: true, OperationMode: st2.original.OperationMode})
	subT := filepath.Join(filepath.Dir(fp2.TargetPath), stagedArtifactSiblingName(filepath.Base(s2), filepath.Base(fp2.TargetPath), filepath.Base(sb2)))
	wfWrite(t, b2, subT, "foreign")
	require.NoError(t, st2.publish(context.Background(), orch2, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl2.TargetPath, FolderPath: pl2.TargetDir}}, nil))
	g3Eq(t, b2, subT, "foreign")
	g3Here(t, b2, sb2, o2)
	g3Gone(t, b2, pt2, s2)
}

func TestDeferredCopySidecarsAndRehomeAndHelpers(t *testing.T) {
	for _, tc := range []struct{ op, want string }{{"stat", "preflight staged artifacts"}, {"rename_old", "stage sidecar"}} {
		op, fp, en := tc.op, "", true
		b, _, s, sb, pt, o, _, _, orch, st, pl := g3SetupDefStage(t, "rh-"+tc.op, false, false, nil, nil, nil, func(u afero.Fs) afero.Fs { return g3OpFS(u, &op, &fp, &en) })
		fp = st.siblings[0].stagedPath
		require.ErrorContains(t, st.publish(context.Background(), orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil), tc.want)
		pr260AssertRetained(t, b, s, sb, pt, o)
	}
	for _, tc := range []string{"arm_stat", "confirm_lstat", "armed_ok", "dir_swap", "uncopied", "disabled", "intent_ok", "digest_fault", "intent_fault"} {
		subs := tc != "disabled"
		var log RevertLog
		var wrap func(*organizer.Organizer, string, string) organizer.OrganizerInterface
		switch tc {
		case "disabled", "intent_ok", "digest_fault":
			log = &completeCallFaultLog{}
		case "intent_fault":
			log = &completeCallFaultLog{deleteErr: errors.New("ledger down")}
		case "uncopied":
			wrap = func(r *organizer.Organizer, _, _ string) organizer.OrganizerInterface {
				return &pr260PublicationFaultOrganizer{Organizer: r, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
					for i := range res.Subtitles {
						res.Subtitles[i].Copied = false
					}
				}}
			}
		}
		b, _, s, sb, pt, o, d, real, orch, st, pl := g3SetupDefStage(t, "dc-"+tc, false, subs, log, pr260FailureArtifactFencer{}, wrap, nil)
		fp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st.original.Match, Movie: st.original.Movie, DestDir: d, OperationMode: st.original.OperationMode})
		subT := ""
		if subs {
			subT = real.PlanSubtitleMoves(fp)[0].NewPath
		}
		switch tc {
		case "arm_stat":
			f := g3StaticOpFS(b, "stat", subT)
			st.fs, orch.fs = f, f
		case "confirm_lstat":
			seen := false
			st.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == subT && seen {
					return nil, false, errors.New("denied")
				}
				seen = seen || n == subT
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		case "dir_swap":
			sw := false
			st.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == subT && !sw {
					if i, e := b.Stat(n); e == nil && i.Mode().IsRegular() {
						sw = true
						_ = b.Remove(n)
						_ = b.Mkdir(n, 0o755)
					}
				}
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		case "digest_fault":
			f := &hookFS{Fs: b, onOpen: func(n string) (afero.File, error) {
				if n == sb {
					return nil, errors.New("denied")
				}
				return b.Open(n)
			}}
			st.fs, orch.fs = f, f
		}
		err := st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil)
		if want, ok := map[string]string{"arm_stat": "arm copy-installed sidecar", "confirm_lstat": "denied", "digest_fault": "digest", "intent_fault": "record copy-installed sidecar intent"}[tc]; ok {
			require.ErrorContains(t, err, want)
		} else {
			require.NoError(t, err)
		}
		pr260AssertRetained(t, b, s, sb, pt, o)
	}
	base, deny := wfMemFS(t, map[string]string{"/stage/new.txt": "new", "/x/a.txt": "same", "/x/b.txt": "same"}), "/stage/new.txt"
	fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
		if n == deny {
			return nil, errors.New("denied")
		}
		return base.Open(n)
	}}
	_, err := (&artifactStage{fs: fs, root: "/stage", finalRoot: "/final"}).installPaths([]string{"/stage/new.txt"}, nil, "", "", func([]models.DeleteEntry) error { return nil })
	require.ErrorContains(t, err, "digest")
	eq, err := sameBytes(base, "/x/a.txt", "/x/b.txt")
	require.True(t, err == nil && eq)
	for _, p := range []string{"/x/a.txt", "/x/b.txt"} {
		deny = p
		_, err = sameBytes(fs, "/x/a.txt", "/x/b.txt")
		require.Error(t, err)
	}
}

func TestMoveIntentJournalAndBoundArmAndSiblingRefusals(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, "move-intent", "")
	fs, root, src, _, _, _, match := pr260FencedFiles(t, "move-intent")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "move-intent", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, _ := log.Begin(context.Background(), ApplyCmd{Movie: &mv, Match: match, DestPath: dest})
	v, sA, sB := models.FileMove{OriginalPath: src, NewPath: filepath.Join(dest, "m.mp4")}, models.FileMove{OriginalPath: src + ".srt", NewPath: filepath.Join(dest, "m.srt")}, models.FileMove{OriginalPath: src + "-2", NewPath: filepath.Join(dest, "m2.mp4")}
	for _, m := range []models.FileMove{v, sA, sB} {
		require.NoError(t, log.RecordMoveIntent(context.Background(), opID, m.OriginalPath, m.NewPath))
	}
	require.NoError(t, log.RecordMoveIntent(context.Background(), "", src, v.NewPath))
	for _, bad := range []struct{ id, s string }{{"abc", src}, {"99999999", src}, {opID, ""}} {
		require.Error(t, log.RecordMoveIntent(context.Background(), bad.id, bad.s, v.NewPath))
	}
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, []models.FileMove{v, sB}))
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, []models.FileMove{v, sB}))
	row, _ := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	gf, _ := models.ParseGeneratedFiles(row.GeneratedFiles)
	assert.ElementsMatch(t, []models.FileMove{v, sB}, gf.MoveBack)
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), "", nil))
	require.Error(t, log.ReconcileMoveIntents(context.Background(), "abc", nil))
	require.Error(t, log.ReconcileMoveIntents(context.Background(), "99999999", nil))
	_, db1, o1, mv1, m1, d1 := g3BuildDefArmEnv(t, "arm-missing-pri", nil, func(o *organizer.Organizer) organizer.OrganizerInterface {
		return &pr260PublicationFaultOrganizer{Organizer: o, afterExecute: func(_ *organizer.OrganizePlan, r *organizer.OrganizeResult) { r.InstalledIdentity = nil }}
	})
	_, err := o1.Execute(t.Context(), pr260FencedCommand(&mv1, m1, d1, pr260FencedCounter(t, db1), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "missing bound installed identity")
	fs2, db2, o2, mv2, m2, d2 := g3BuildDefArmEnv(t, "arm-drift", nil, nil)
	oldObs := observeBoundPrimaryPublish
	t.Cleanup(func() { observeBoundPrimaryPublish = oldObs })
	observeBoundPrimaryPublish = func(b *downloader.ReplacementBatch, tgt string, id *fsutil.BoundInstallIdentity) error {
		if e := oldObs(b, tgt, id); e != nil {
			return e
		}
		return afero.WriteFile(fs2, tgt, []byte("drifted"), 0o644)
	}
	_, err = o2.Execute(t.Context(), pr260FencedCommand(&mv2, m2, d2, pr260FencedCounter(t, db2), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "no longer names its bound installed output")
	observeBoundPrimaryPublish = oldObs
	armed := false
	_, db3, o3, mv3, m3, d3 := g3BuildDefArmEnv(t, "sib-stat",
		func(base afero.Fs) afero.Fs {
			return &hookFS{Fs: base, onStat: func(n string) (os.FileInfo, error) {
				if armed && strings.HasSuffix(n, "-cd2.mp4") && strings.Contains(n, string(filepath.Separator)+"library"+string(filepath.Separator)) {
					return nil, errors.New("indeterminate")
				}
				return base.Stat(n)
			}}
		},
		func(o *organizer.Organizer) organizer.OrganizerInterface {
			return &pr260PublicationFaultOrganizer{Organizer: o, afterExecute: func(*organizer.OrganizePlan, *organizer.OrganizeResult) { armed = true }}
		})
	_, err = o3.Execute(t.Context(), pr260FencedCommand(&mv3, m3, d3, pr260FencedCounter(t, db3), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "inspect deferred publication sibling")
	_, db4, o4, mv4, m4, d4 := g3BuildDefArmEnv(t, "sib-intent", nil, nil)
	o4.revertLog = &completeCallFaultLog{RevertLog: o4.revertLog, intentFailAt: 3}
	_, err = o4.Execute(t.Context(), pr260FencedCommand(&mv4, m4, d4, pr260FencedCounter(t, db4), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "journal deferred sibling move intent")
}
