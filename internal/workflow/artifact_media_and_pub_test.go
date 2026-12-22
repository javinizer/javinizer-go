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
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func g3Pin(t *testing.T, fs afero.Fs, p string) artifactSourceIdentity {
	info, err := lstatArtifactSource(fs, p)
	require.NoError(t, err)
	id := captureArtifactSourceIdentity(fs, p, info)
	require.True(t, id.hasDevIno, p)
	return id
}
func g3MatchPin(t *testing.T, fs afero.Fs, p string, id artifactSourceIdentity) {
	info, err := lstatArtifactSource(fs, p)
	require.True(t, err == nil && id.matches(fs, p, info), p)
}
func g3MatchPins(t *testing.T, fs afero.Fs, pins map[string]artifactSourceIdentity) {
	for p, id := range pins {
		g3MatchPin(t, fs, p, id)
	}
}
func g3Stat(t *testing.T, fs afero.Fs, p string) os.FileInfo {
	i, err := fs.Stat(p)
	require.NoError(t, err, p)
	_ = os.SameFile(i, i)
	return i
}
func g3Lstat(t *testing.T, p string) os.FileInfo {
	i, err := os.Lstat(p)
	require.NoError(t, err, p)
	return i
}
func g3Same(t *testing.T, fs afero.Fs, p string, ref os.FileInfo) {
	require.True(t, os.SameFile(ref, g3Stat(t, fs, p)), p)
}
func g3Gone(t *testing.T, fs afero.Fs, ps ...string) {
	for _, p := range ps {
		wfNoExist(t, fs, p)
	}
}
func g3Here(t *testing.T, fs afero.Fs, ps ...string) {
	for _, p := range ps {
		wfExist(t, fs, p)
	}
}
func g3Body(t *testing.T, fs afero.Fs, want map[string]string) {
	for p, w := range want {
		require.Equal(t, w, wfRead(t, fs, p), p)
	}
}
func g3Eq(t *testing.T, fs afero.Fs, p, want string) { require.Equal(t, want, wfRead(t, fs, p), p) }
func g3RevertRepo(t *testing.T, fs afero.Fs, repo database.BatchFileOperationRepositoryInterface, jobID string) *history.RevertBatchResult {
	res, err := history.NewReverter(fs, repo).RevertBatch(t.Context(), jobID)
	require.NoError(t, err)
	return res
}
func g3NoOwnLedger(t *testing.T, l models.GeneratedFilesJSON) {
	require.True(t, len(l.Replacements)+len(l.MoveBack)+len(l.Delete)+len(l.PlannedDeletes) == 0)
}
func g3NewOrg(t *testing.T, fs afero.Fs, folder, file string, mode operationmode.OperationMode, subs, withM bool) *organizer.Organizer {
	cfg := &organizer.Config{FolderFormat: folder, FileFormat: file, RenameFile: true, OperationMode: mode}
	if subs {
		cfg.MoveSubtitles, cfg.SubtitleExtensions = true, []string{".srt"}
	}
	var m matcher.MatcherInterface
	if withM {
		m = g3MustMatcher(t)
	}
	return organizer.NewOrganizer(fs, cfg, template.NewEngine(), m)
}
func g3PubStaged(t *testing.T, orch *applyOrchImpl, org organizer.OrganizerInterface, stage *artifactStage, src string, move bool) (*applyPipelineState, error) {
	p, err := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(src)}, Movie: stage.original.Movie, DestDir: stage.root, MoveFiles: move, OperationMode: stage.original.OperationMode})
	require.NoError(t, err)
	st := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: p.TargetPath, FolderPath: p.TargetDir}}
	return st, stage.publish(context.Background(), orch, st, nil)
}
func g3Unowned(t *testing.T, env *copyIntentE2EEnv, paths ...string) {
	recs, _ := env.repo.FindByBatchJobID(t.Context(), env.jobID)
	raw := recs[0].GeneratedFiles
	for _, target := range paths {
		require.NotContains(t, raw, target)
	}
}
func g3Revert(t *testing.T, env *copyIntentE2EEnv) *history.RevertBatchResult {
	return g3RevertRepo(t, env.fs, env.repo, env.jobID)
}
func g3InPlaceOrg(fs afero.Fs, subs bool) *organizer.Organizer {
	cfg := &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
	if subs {
		cfg.FolderFormat, cfg.MoveSubtitles, cfg.SubtitleExtensions = "movie", true, []string{".srt"}
	}
	return organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
}
func g3InPlaceCmd(t *testing.T, env *copyIntentE2EEnv, mode operationmode.OperationMode, force bool) ApplyCmd {
	cmd := pr260FencedCommand(&env.movie, env.match, filepath.Dir(env.source), pr260FencedCounter(t, env.db), mode, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = force
	return cmd
}
func g3EnSub(t *testing.T, env *copyIntentE2EEnv) string {
	old := env.subtitle
	env.subtitle = strings.TrimSuffix(old, ".srt") + ".en.srt"
	require.NoError(t, os.Rename(old, env.subtitle))
	return env.subtitle
}
func subtitleStagingOrganizer(fs afero.Fs) *organizer.Organizer {
	return organizer.NewOrganizer(fs, &organizer.Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)
}

type stagedCaseFoldFS struct {
	afero.Fs
	root string
}

func (f *stagedCaseFoldFS) p(p string) string {
	if rel, e := filepath.Rel(f.root, p); e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Join(f.root, strings.ToLower(rel))
	}
	return p
}
func (f *stagedCaseFoldFS) Create(p string) (afero.File, error)    { return f.Fs.Create(f.p(p)) }
func (f *stagedCaseFoldFS) Mkdir(p string, m os.FileMode) error    { return f.Fs.Mkdir(f.p(p), m) }
func (f *stagedCaseFoldFS) MkdirAll(p string, m os.FileMode) error { return f.Fs.MkdirAll(f.p(p), m) }
func (f *stagedCaseFoldFS) Open(p string) (afero.File, error)      { return f.Fs.Open(f.p(p)) }
func (f *stagedCaseFoldFS) OpenFile(p string, fl int, m os.FileMode) (afero.File, error) {
	return f.Fs.OpenFile(f.p(p), fl, m)
}
func (f *stagedCaseFoldFS) Remove(p string) error                  { return f.Fs.Remove(f.p(p)) }
func (f *stagedCaseFoldFS) RemoveAll(p string) error               { return f.Fs.RemoveAll(f.p(p)) }
func (f *stagedCaseFoldFS) Rename(a, b string) error               { return f.Fs.Rename(f.p(a), f.p(b)) }
func (f *stagedCaseFoldFS) Stat(p string) (os.FileInfo, error)     { return f.Fs.Stat(f.p(p)) }
func (f *stagedCaseFoldFS) Chmod(p string, m os.FileMode) error    { return f.Fs.Chmod(f.p(p), m) }
func (f *stagedCaseFoldFS) Chown(p string, u, g int) error         { return f.Fs.Chown(f.p(p), u, g) }
func (f *stagedCaseFoldFS) Chtimes(p string, a, m time.Time) error { return f.Fs.Chtimes(f.p(p), a, m) }
func (f *stagedCaseFoldFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(f.p(p))
}

type g3FollowingFS struct{ afero.Fs }

func (fs *g3FollowingFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	i, e := fs.Stat(p)
	return i, false, e
}

func stagedSubtitleFixture(t *testing.T) (*artifactStage, *applyOrchImpl, *organizer.OrganizeResult, *completeCallFaultLog, string, string) {
	t.Helper()
	fs, root := afero.NewOsFs(), t.TempDir()
	sd, td := filepath.Join(root, "stage"), filepath.Join(root, "out")
	src, target := filepath.Join(sd, "movie.eng.srt"), filepath.Join(td, "movie.eng.srt")
	require.NoError(t, fs.MkdirAll(sd, 0755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("subtitle"), 0640))
	b, _ := downloader.NewReplacementBatch(fs, "1", nil)
	log := &completeCallFaultLog{RevertLog: noOpRevertLog{}}
	s := &artifactStage{fs: fs, root: sd, finalRoot: td, inPlace: true, publishBatch: b, stagedSubtitleOutputs: map[string]int{src: 0}, stagedSubtitleResults: []organizer.SubtitleResult{{SubtitleMove: models.SubtitleMove{OriginalPath: filepath.Join(root, "original.en.srt"), NewPath: target}, Skipped: true}}}
	t.Cleanup(func() { _ = b.Rollback(context.Background()) })
	return s, &applyOrchImpl{fs: fs, revertLog: log}, &organizer.OrganizeResult{}, log, src, target
}

func g3StagedVideoFixture(t *testing.T) (*artifactStage, *completeCallFaultLog, string, string) {
	t.Helper()
	fs, root := afero.NewOsFs(), t.TempDir()
	sd, td := filepath.Join(root, "stage"), filepath.Join(root, "out")
	src, target := filepath.Join(sd, "movie.mp4"), filepath.Join(td, "movie.mp4")
	require.NoError(t, fs.MkdirAll(sd, 0755))
	require.NoError(t, fs.MkdirAll(td, 0755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("video"), 0640))
	log := &completeCallFaultLog{RevertLog: noOpRevertLog{}}
	b, _ := downloader.NewReplacementBatch(fs, "1", log)
	t.Cleanup(func() { _ = b.Rollback(context.Background()) })
	return &artifactStage{fs: fs, root: sd, finalRoot: td, publishBatch: b, publishCtx: context.Background(), publishVideoLog: log, publishVideoOpID: "1"}, log, src, target
}

func g3SubOpenFailFS(base afero.Fs, dir bool) (afero.Fs, *bool) {
	fired := false
	return &hookFS{Fs: base, onOpen: func(p string) (afero.File, error) {
		if !fired && strings.Contains(p, artifactStageDirPrefix) && ((dir && strings.HasPrefix(filepath.Base(p), artifactStageDirPrefix)) || (!dir && strings.HasSuffix(p, ".en.srt"))) {
			fired = true
			return nil, os.ErrPermission
		}
		return base.Open(p)
	}}, &fired
}

func TestStagedSubtitleCaseSpelling(t *testing.T) {
	for _, folded := range []bool{false, true} {
		for _, lang := range []string{"eng", "en"} {
			for _, ext := range []string{".srt", ".TTML"} {
				for _, out := range []string{"vacant", "late occupant", "rollback", "resident"} {
					env := setupCopyIntentE2E(t, "case-subtitle")
					inc := filepath.Dir(env.source)
					for _, p := range []string{env.source, env.subtitle, env.multipart, env.unrelated} {
						require.NoError(t, env.fs.Remove(p))
					}
					fs, useExt := env.fs, ext
					if folded {
						fs, useExt = &stagedCaseFoldFS{Fs: fs, root: filepath.Dir(inc)}, strings.ToLower(ext)
					}
					src, sub := filepath.Join(inc, "abc-123.mp4"), filepath.Join(inc, "abc-123."+lang+useExt)
					wfWrite(t, fs, src, "video")
					wfWrite(t, fs, sub, "subtitle")
					env.movie.ID, env.source, env.fs, env.orch.fs = "ABC-123", src, fs, fs
					env.match = models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: env.movie.ID}
					env.orch.revertLog = NewDBRevertLog(env.repo, NewRevertLogConfig(true, nil), env.jobID, fs, nil, nil)
					mode, finalDir := operationmode.OperationModeInPlace, filepath.Join(filepath.Dir(inc), "renamed")
					if out == "resident" {
						mode, finalDir = operationmode.OperationModeInPlaceNoRenameFolder, inc
					}
					target := filepath.Join(finalDir, "ABC-123.eng"+useExt)
					org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{strings.ToLower(useExt)}, OperationMode: mode}, template.NewEngine(), g3MustMatcher(t))
					env.orch.organizer = org
					if out == "late occupant" {
						env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) { wfWrite(t, fs, target, "foreign") }}
					}
					ids := map[string]artifactSourceIdentity{src: g3Pin(t, fs, src), sub: g3Pin(t, fs, sub)}
					cmd := g3InPlaceCmd(t, env, mode, false)
					cmd.PublicationFence = g3Fence(&env.movie, map[bool]error{true: os.ErrPermission}[out == "rollback"])
					res, err := env.orch.Execute(t.Context(), cmd)
					if out == "rollback" {
						require.ErrorIs(t, err, os.ErrPermission)
					} else {
						require.NoError(t, err)
						require.Equal(t, target, res.OrganizeResult.Subtitles[0].NewPath)
						g3Revert(t, env)
					}
					g3MatchPins(t, fs, ids)
				}
			}
		}
	}
}

func TestStagedSubtitleOutputCaseExclusion(t *testing.T) {
	s := &artifactStage{stagedSubtitleOutputs: map[string]int{filepath.Join("stage", "ABC-123.eng.srt"): 0}}
	require.True(t, s.isStagedSubtitleOutput(filepath.Join("stage", "abc-123.eng.srt")) && !s.isStagedSubtitleOutput(filepath.Join("stage", "different.eng.srt")))
}

func TestStagedSubtitlePublisherBoundaries(t *testing.T) {
	fail := errors.New("sub-fail")
	oCopy, oPart, oBef, oConf, oObs := stagedSubtitleCopy, stagedSubtitlePartialDigest, stagedSubtitleBeforePublish, stagedSubtitleConfirmPublish, stagedSubtitleBindPublish
	reset := func() {
		stagedSubtitleCopy, stagedSubtitlePartialDigest, stagedSubtitleBeforePublish, stagedSubtitleConfirmPublish, stagedSubtitleBindPublish = oCopy, oPart, oBef, oConf, oObs
	}
	t.Cleanup(reset)
	for _, tc := range []struct {
		name     string
		wantErr  bool
		wantInst bool
	}{
		{"success", false, true}, {"no_rec", false, true}, {"occupied", false, false}, {"target_stat", true, false},
		{"source_stat", true, false}, {"source_dir", true, false}, {"mkdir", true, false}, {"arm_fail", true, false},
		{"arm_occ", false, false}, {"partial_dig", true, false}, {"src_drift", true, false}, {"rec_intent", true, false},
		{"copy_col", false, false}, {"copy_err", true, false}, {"copy_done", true, false}, {"copy_proof", true, false},
		{"obs_fail", true, false}, {"obs_succ", false, false}, {"conf_fail", true, false}, {"conf_succ", true, false},
		{"conf_abs", true, false}, {"bind_abs", true, false}, {"seal_fail", true, false},
	} {
		reset()
		s, o, res, log, src, tgt := stagedSubtitleFixture(t)
		b := s.fs
		lFail := func(p string) {
			s.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == p {
					return nil, true, fail
				}
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		}
		switch tc.name {
		case "no_rec":
			o.revertLog = nil
		case "occupied":
			wfWrite(t, s.fs, tgt, "foreign")
		case "target_stat":
			lFail(tgt)
		case "source_stat":
			lFail(src)
		case "source_dir":
			_ = s.fs.Remove(src)
			_ = s.fs.Mkdir(src, 0755)
		case "mkdir":
			s.fs = &hookLstaterFS{hookFS: hookFS{Fs: b, onMkdirAll: func(string, os.FileMode) error { return fail }}}
		case "arm_fail":
			stagedSubtitleBeforePublish = func(*downloader.ReplacementBatch, context.Context, string, bool) (bool, error) { return false, fail }
		case "arm_occ":
			stagedSubtitleBeforePublish = func(_ *downloader.ReplacementBatch, _ context.Context, p string, _ bool) (bool, error) {
				wfWrite(t, s.fs, p, "f")
				return false, fail
			}
		case "partial_dig":
			stagedSubtitlePartialDigest = func(afero.Fs, string) (os.FileInfo, string, error) { return nil, "", fail }
		case "src_drift":
			stagedSubtitlePartialDigest = func(fs afero.Fs, p string) (os.FileInfo, string, error) {
				wfWrite(t, fs, p, "drifted")
				return oPart(fs, p)
			}
		case "rec_intent":
			log.deleteErr = fail
		case "copy_col":
			stagedSubtitleCopy = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				wfWrite(t, fs, b, "f")
				return oCopy(fs, a, b, pr, m)
			}
		case "copy_err":
			stagedSubtitleCopy = func(afero.Fs, string, string, fsutil.VerifiedSourceProof, os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				return "", nil, fail
			}
		case "copy_done":
			stagedSubtitleCopy = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				d, id, _ := oCopy(fs, a, b, pr, m)
				return d, id, fsutil.ErrPublishCompleted
			}
		case "copy_proof":
			stagedSubtitleCopy = func(fs afero.Fs, a, _ string, pr fsutil.VerifiedSourceProof, _ os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				wfWrite(t, fs, a, "d")
				return "", nil, pr(a, g3Stat(t, fs, a))
			}
		case "obs_fail":
			stagedSubtitleBindPublish = func(*downloader.ReplacementBatch, string, *fsutil.BoundInstallIdentity) error { return fail }
		case "obs_succ":
			stagedSubtitleCopy = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				d, id, _ := oCopy(fs, a, b, pr, m)
				_ = fs.Rename(b, b+".o")
				wfWrite(t, fs, b, "subtitle")
				return d, id, nil
			}
		case "conf_fail":
			stagedSubtitleConfirmPublish = func(*downloader.ReplacementBatch, context.Context, string) error { return fail }
		case "conf_succ":
			stagedSubtitleConfirmPublish = func(rb *downloader.ReplacementBatch, ctx context.Context, p string) error {
				_ = oConf(rb, ctx, p)
				_ = s.fs.Rename(p, p+".o")
				wfWrite(t, s.fs, p, "subtitle")
				return nil
			}
		case "conf_abs":
			stagedSubtitleConfirmPublish = func(rb *downloader.ReplacementBatch, ctx context.Context, p string) error {
				_ = oConf(rb, ctx, p)
				_ = s.fs.Remove(p)
				return nil
			}
		case "bind_abs":
			stagedSubtitleBindPublish = func(rb *downloader.ReplacementBatch, p string, id *fsutil.BoundInstallIdentity) error {
				_ = s.fs.Rename(p, p+".o")
				e := oObs(rb, p, id)
				wfWrite(t, s.fs, p, "subtitle")
				return e
			}
		case "seal_fail":
			log.sealErr = fail
		}
		err := s.publishStagedSubtitles(context.Background(), o, "1", res)
		require.True(t, (err != nil) == tc.wantErr && (tc.wantErr || res.Subtitles[0].Copied == tc.wantInst), tc.name)
		if tc.name == "copy_done" || tc.name == "obs_succ" {
			require.NoError(t, s.publishBatch.Rollback(context.Background()))
		}
	}
	reset()
	s, o, res, _, _, _ := stagedSubtitleFixture(t)
	s.publishBatch = nil
	require.Error(t, s.publishStagedSubtitles(context.Background(), o, "1", res))
	s.stagedSubtitleOutputs = nil
	require.NoError(t, s.publishStagedSubtitles(context.Background(), o, "1", nil))
}

func TestCollectStagedSubtitleOutputs(t *testing.T) {
	s, _, _, _, src, target := stagedSubtitleFixture(t)
	orig, in := filepath.Join(filepath.Dir(s.root), "original.en.srt"), filepath.Join(s.root, "original.en.srt")
	s.siblings = []artifactSibling{{sourcePath: orig, stagedPath: in, subtitle: true}}
	res := &organizer.OrganizeResult{Subtitles: []organizer.SubtitleResult{{SubtitleMove: models.SubtitleMove{OriginalPath: in, NewPath: src, Copied: true}}, {Skipped: true}}}
	require.NoError(t, s.collectStagedSubtitleOutputs(res))
	require.True(t, s.stagedSubtitleResults[0].OriginalPath == orig && s.stagedSubtitleResults[0].NewPath == target && s.isStagedSubtitleOutput(src))
	res.Subtitles[0].NewPath = filepath.Join(filepath.Dir(s.root), "outside.srt")
	require.ErrorContains(t, s.collectStagedSubtitleOutputs(res), "escapes staging")
	res.Subtitles[0].NewPath, res.Subtitles[0].OriginalPath = src, "unknown"
	require.ErrorContains(t, s.collectStagedSubtitleOutputs(res), "no admitted source")
	for _, fn := range []func(){func() { s.videoDeferred = true }, func() { s.videoDeferred, s.inPlace = false, false }, func() { s.inPlace, res = true, nil }} {
		fn()
		require.NoError(t, s.collectStagedSubtitleOutputs(res))
	}
}

func TestCollectStagedSubtitleInputsExhaustive(t *testing.T) {
	for _, out := range []string{"self skip", "different source skip", "error", "missing result"} {
		s, o, _, _, src, target := stagedSubtitleFixture(t)
		orig := filepath.Join(filepath.Dir(s.root), "movie.eng.srt")
		s.siblings = []artifactSibling{{sourcePath: orig, stagedPath: src, subtitle: true}, {stagedPath: filepath.Join(s.root, "video.mp4")}, {subtitle: true}}
		sr := organizer.SubtitleResult{SubtitleMove: models.SubtitleMove{OriginalPath: src, NewPath: src}, Skipped: true}
		if out == "different source skip" {
			sr.NewPath = filepath.Join(s.root, "other.eng.srt")
		} else if out == "error" {
			sr.Skipped, sr.Error = false, os.ErrPermission
		}
		res := &organizer.OrganizeResult{Subtitles: []organizer.SubtitleResult{sr}}
		if out == "missing result" {
			res.Subtitles = nil
		}
		require.NoError(t, s.collectStagedSubtitleOutputs(res))
		require.NoError(t, s.publishStagedSubtitles(t.Context(), o, "1", &organizer.OrganizeResult{}))
		require.Equal(t, out == "self skip", s.isStagedSubtitleOutput(src))
		if out == "self skip" {
			require.FileExists(t, target)
		} else {
			require.NoFileExists(t, target)
		}
	}
}

func TestStagedSubtitleCanonicalOccupantPreserved(t *testing.T) {
	for _, kind := range []string{"file", "dangling symlink", "late file", "vacant"} {
		env := setupCopyIntentE2E(t, "canonical-"+kind)
		g3EnSub(t, env)
		inc, target, org := filepath.Dir(env.source), filepath.Join(filepath.Dir(env.source), env.movie.ID+".eng.srt"), g3InPlaceOrg(env.fs, true)
		env.orch.organizer = org
		switch kind {
		case "file":
			wfOSWrite(t, target, "foreign")
		case "dangling symlink":
			if !pr260LinkSupported(t, organizer.LinkModeSoft, env.source) {
				continue
			}
			require.NoError(t, os.Symlink(filepath.Join(inc, "missing"), target))
		case "late file":
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) { wfOSWrite(t, target, "foreign") }}
		}
		res, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
		require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Copied == (kind == "vacant"))
		if kind != "vacant" {
			g3Unowned(t, env, target)
		}
		g3Revert(t, env)
	}
}

type g3EscapingSubOrg struct {
	*organizer.Organizer
	outside string
}

func (o *g3EscapingSubOrg) Organize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	res, err := o.Organizer.Organize(ctx, cmd)
	if err == nil && len(res.Subtitles) > 0 {
		res.Subtitles[0].NewPath = o.outside
	}
	return res, err
}

func TestStagedSubtitleFailureLeavesOriginals(t *testing.T) {
	for _, escape := range []bool{false, true} {
		env := setupCopyIntentE2E(t, "canonical-failure")
		g3EnSub(t, env)
		inc, org := filepath.Dir(env.source), g3InPlaceOrg(env.fs, true)
		if escape {
			env.orch.organizer = &g3EscapingSubOrg{org, filepath.Join(filepath.Dir(inc), "outside.srt")}
		} else {
			env.orch.organizer = org
			old := stagedSubtitleCopy
			stagedSubtitleCopy = func(afero.Fs, string, string, fsutil.VerifiedSourceProof, os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
				return "", nil, os.ErrPermission
			}
			t.Cleanup(func() { stagedSubtitleCopy = old })
		}
		_, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
		require.Error(t, err)
		g3Revert(t, env)
		pr260AssertRetained(t, env.fs, env.source, env.subtitle, env.multipart, env.unrelated)
	}
}

func TestStagedSubtitleIdenticalForeignRaceSurvivesUndo(t *testing.T) {
	for _, afterCopy := range []bool{false, true} {
		env := setupCopyIntentE2E(t, "canonical-race")
		g3EnSub(t, env)
		target := filepath.Join(filepath.Dir(env.source), env.movie.ID+".eng.srt")
		env.orch.organizer = g3InPlaceOrg(env.fs, true)
		var foreign artifactSourceIdentity
		old := stagedSubtitleCopy
		stagedSubtitleCopy = func(fs afero.Fs, src, dst string, pr fsutil.VerifiedSourceProof, m os.FileMode) (string, *fsutil.BoundInstallIdentity, error) {
			if afterCopy {
				d, id, e := old(fs, src, dst, pr, m)
				require.NoError(t, e)
				_ = fs.Rename(dst, dst+".previous")
				wfWrite(t, fs, dst, "subtitle")
				foreign = g3Pin(t, fs, dst)
				return d, id, nil
			}
			wfWrite(t, fs, dst, "subtitle")
			foreign = g3Pin(t, fs, dst)
			return old(fs, src, dst, pr, m)
		}
		res, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
		stagedSubtitleCopy = old
		require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Skipped)
		g3Revert(t, env)
		g3MatchPin(t, env.fs, target, foreign)
	}
}

func TestStagedSubtitleSelfPathFinalOwnership(t *testing.T) {
	for _, ext := range []string{".srt", ".SRT", ".ttml"} {
		for _, kind := range []string{"vacant", "late occupant", "resident"} {
			env := setupCopyIntentE2E(t, "self-subtitle")
			inc := filepath.Dir(env.source)
			_ = os.Remove(env.multipart)
			_ = os.Remove(env.unrelated)
			ns, nsub := filepath.Join(inc, env.movie.ID+".mp4"), filepath.Join(inc, env.movie.ID+".eng"+ext)
			require.NoError(t, os.Rename(env.source, ns))
			require.NoError(t, os.Rename(env.subtitle, nsub))
			env.source, env.subtitle, env.match.Path, env.match.Name = ns, nsub, ns, filepath.Base(ns)
			mode, finalDir := operationmode.OperationModeInPlace, filepath.Join(filepath.Dir(inc), "renamed")
			if kind == "resident" {
				mode, finalDir = operationmode.OperationModeInPlaceNoRenameFolder, inc
			}
			target := filepath.Join(finalDir, env.movie.ID+".eng"+ext)
			org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{strings.ToLower(ext)}, OperationMode: mode}, template.NewEngine(), g3MustMatcher(t))
			env.orch.organizer = org
			if kind == "late occupant" {
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) { wfOSWrite(t, target, "foreign") }}
			}
			res, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, mode, false))
			require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Copied == (kind == "vacant"))
			g3Revert(t, env)
			g3Here(t, env.fs, env.source, env.subtitle)
		}
	}
}

func TestStagedSubtitleErrorCannotPublishFallback(t *testing.T) {
	env := setupCopyIntentE2E(t, "input-error")
	g3EnSub(t, env)
	fb := filepath.Join(filepath.Dir(env.source), env.movie.ID+".en.srt")
	wfOSWrite(t, fb, "foreign")
	fs, fired := g3SubOpenFailFS(env.fs, false)
	env.orch.fs, env.orch.organizer = fs, g3InPlaceOrg(fs, true)
	res, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
	require.True(t, err == nil && *fired && errors.Is(res.OrganizeResult.Subtitles[0].Error, os.ErrPermission))
	g3Revert(t, env)
	require.Equal(t, "foreign", wfOSRead(t, fb))
}

func TestStagedSubtitleCannotRetryIntoGenericTree(t *testing.T) {
	for _, dir := range []bool{false, true} {
		env := setupCopyIntentE2E(t, "canonical-input-error")
		inc := filepath.Dir(env.source)
		ns, nsub := filepath.Join(inc, env.movie.ID+".mp4"), filepath.Join(inc, env.movie.ID+".en.srt")
		require.NoError(t, os.Rename(env.source, ns))
		require.NoError(t, os.Rename(env.subtitle, nsub))
		env.source, env.subtitle, env.match.Path, env.match.Name = ns, nsub, ns, filepath.Base(ns)
		target := filepath.Join(inc, env.movie.ID+".eng.srt")
		fs, openFired := g3SubOpenFailFS(env.fs, dir)
		env.orch.fs, env.orch.organizer = fs, &pr260PublicationFaultOrganizer{Organizer: g3InPlaceOrg(fs, true), preExecute: func(*organizer.OrganizePlan) { wfOSWrite(t, target, "foreign") }}
		res, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
		require.True(t, err == nil && *openFired && (len(res.OrganizeResult.Subtitles) == 0) == dir)
		g3Revert(t, env)
		require.Equal(t, "foreign", wfOSRead(t, target))
	}
}

func g3ResidentAliasCheck(t *testing.T, slug string, mp bool) {
	env := setupCopyIntentE2E(t, slug)
	src, leaf := env.source, env.movie.ID+".mp4"
	if mp {
		src, leaf = env.multipart, env.movie.ID+"-cd2.mp4"
	}
	target := filepath.Join(filepath.Dir(env.source), leaf)
	require.NoError(t, os.Link(src, target))
	pin := g3Pin(t, env.fs, src)
	env.orch.organizer = g3InPlaceOrg(env.fs, false)
	_, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
	require.NoError(t, err)
	g3Unowned(t, env, target)
	g3Revert(t, env)
	g3MatchPins(t, env.fs, map[string]artifactSourceIdentity{src: pin, target: pin})
}

func TestStagedVideoPrimaryResidentHardlinkAlias(t *testing.T) {
	g3ResidentAliasCheck(t, "resident-hardlink-alias", false)
}
func TestStagedVideoResidentMultipartHardlinkAlias(t *testing.T) {
	g3ResidentAliasCheck(t, "resident-multipart-alias", true)
}

func TestStagedVideoPrimaryAliasBoundaries(t *testing.T) {
	for _, kind := range []string{"alias", "missing", "lookup failure", "weak identity", "same bytes", "symlink", "changed source", "multipart unmapped", "no lstat capability", "following probe"} {
		fs, root := afero.NewOsFs(), t.TempDir()
		src, target := filepath.Join(root, "source.mp4"), filepath.Join(root, "target.mp4")
		wfOSWrite(t, src, "video")
		info, pin := g3Lstat(t, src), g3Pin(t, fs, src)
		s, pri, wantRes, wantErr := &artifactStage{fs: fs, sourcePath: src, sourceIdentity: pin}, true, false, false
		if kind != "missing" && kind != "same bytes" && kind != "symlink" {
			require.NoError(t, os.Link(src, target))
		}
		switch kind {
		case "alias":
			wantRes = true
		case "lookup failure":
			s.fs, wantErr = &publicationBranchFS{Fs: fs, lstatPath: target}, true
		case "weak identity":
			s.sourceIdentity.hasDevIno = false
		case "same bytes":
			wfOSWrite(t, target, "video")
			_ = os.Chtimes(target, info.ModTime(), info.ModTime())
		case "symlink":
			g3SymOrSkip(t, src, target)
		case "changed source":
			_ = os.Rename(src, src+".old")
			wfOSWrite(t, src, "video")
			_ = os.Chtimes(src, info.ModTime(), info.ModTime())
			wantRes, wantErr = true, true
		case "no lstat capability":
			s.fs = struct{ afero.Fs }{fs}
		case "following probe":
			s.fs = &g3FollowingFS{fs}
		case "multipart unmapped":
			pri, s.siblings = false, []artifactSibling{{sourcePath: src, identity: pin}}
		}
		res, err := s.stagedVideoResident("unmapped", target, pri)
		require.True(t, res == wantRes && (err != nil) == wantErr, kind)
	}
}

func TestStagedVideoPrimaryAliasPublicationMatrix(t *testing.T) {
	for _, kind := range []string{"late alias", "forced alias", "rejected fence", "same bytes", "symlink", "target substitution", "source substitution"} {
		env := setupCopyIntentE2E(t, "primary-alias-matrix")
		target := filepath.Join(filepath.Dir(env.source), env.movie.ID+".mp4")
		pins := map[string]artifactSourceIdentity{env.source: g3Pin(t, env.fs, env.source)}
		switch kind {
		case "same bytes":
			wfOSWrite(t, target, "video")
			pins[target] = g3Pin(t, env.fs, target)
		case "symlink":
			g3SymOrSkip(t, env.source, target)
		case "late alias":
		default:
			require.NoError(t, os.Link(env.source, target))
			pins[target] = g3Pin(t, env.fs, target)
		}
		org := g3InPlaceOrg(env.fs, false)
		env.orch.organizer = org
		if kind == "late alias" || strings.HasSuffix(kind, "substitution") {
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
				if kind == "late alias" {
					require.NoError(t, os.Link(env.source, target))
					pins[target] = g3Pin(t, env.fs, target)
					return
				}
				p := map[bool]string{true: env.source, false: target}[kind == "source substitution"]
				old := pins[p]
				_ = os.Rename(p, p+".old")
				wfOSWrite(t, p, "video")
				_ = os.Chtimes(p, old.modTime, old.modTime)
				pins[p] = g3Pin(t, env.fs, p)
			}}
		}
		cmd := g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, kind == "forced alias")
		if kind == "rejected fence" {
			cmd.PublicationFence = g3Fence(&env.movie, os.ErrPermission)
		}
		_, err := env.orch.Execute(t.Context(), cmd)
		require.Equal(t, kind != "late alias" && kind != "forced alias", err != nil, kind)
		_, _ = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
		g3MatchPins(t, env.fs, pins)
	}
}

func TestStagedVideoPrimaryCaseOnlyAlias(t *testing.T) {
	env := setupCopyIntentE2E(t, "case-only-alias")
	inc := filepath.Dir(env.source)
	src, target := filepath.Join(inc, strings.ToLower(env.movie.ID)+".mp4"), filepath.Join(inc, env.movie.ID+".mp4")
	require.NoError(t, os.Rename(env.source, src))
	if _, err := os.Lstat(target); os.IsNotExist(err) {
		t.Skip("case-sensitive host")
	}
	env.source, env.match.Path, env.match.Name = src, src, filepath.Base(src)
	pin := g3Pin(t, env.fs, src)
	res, err := (&artifactStage{fs: env.fs, sourcePath: src, sourceIdentity: pin}).stagedVideoResident(src, target, true)
	require.True(t, err == nil && res)
	env.orch.organizer = g3InPlaceOrg(env.fs, false)
	_, err = env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
	require.NoError(t, err)
	g3Revert(t, env)
	g3MatchPins(t, env.fs, map[string]artifactSourceIdentity{src: pin, target: pin})
}

func TestStagedVideoMultipartAliasCannotAdoptOtherSource(t *testing.T) {
	env := setupCopyIntentE2E(t, "multipart-wrong-alias")
	ext := filepath.Ext(env.source)
	other := strings.TrimSuffix(env.source, ext) + "-cd3" + ext
	wfOSWrite(t, other, "third")
	target := filepath.Join(filepath.Dir(env.source), env.movie.ID+"-cd2.mp4")
	require.NoError(t, os.Link(other, target))
	pin := g3Pin(t, env.fs, other)
	env.orch.organizer = g3InPlaceOrg(env.fs, false)
	_, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
	require.Error(t, err)
	g3Revert(t, env)
	g3MatchPin(t, env.fs, target, pin)
}

func TestStagedVideoPublisherBoundaries(t *testing.T) {
	fail := errors.New("vid-fail")
	oMove, oPart, oDig, oBef, oBind, oConf := stagedVideoMove, stagedVideoPartialDigest, stagedVideoDigest, stagedVideoBeforePublish, stagedVideoBindPublish, stagedVideoConfirmPublish
	reset := func() {
		stagedVideoMove, stagedVideoPartialDigest, stagedVideoDigest, stagedVideoBeforePublish, stagedVideoBindPublish, stagedVideoConfirmPublish = oMove, oPart, oDig, oBef, oBind, oConf
	}
	t.Cleanup(reset)
	for _, tc := range []struct {
		name             string
		wantErr, replace bool
	}{
		{"ok", false, false}, {"no_rec", false, false}, {"no_op", false, false}, {"no_batch", true, false},
		{"missing", true, false}, {"src_dir", true, false}, {"occ", true, false}, {"auth_rep", false, true},
		{"arm", true, false}, {"partial", true, false}, {"drift", true, false}, {"intent", true, false},
		{"digest", true, false}, {"mv_col", true, false}, {"mv_err", true, false}, {"mv_done", true, false},
		{"mv_succ", true, false}, {"src_proof", true, false}, {"bind", true, false}, {"conf", true, false},
		{"conf_succ", true, false}, {"conf_vac", true, false}, {"seal", true, false},
	} {
		reset()
		s, log, src, tgt := g3StagedVideoFixture(t)
		switch tc.name {
		case "no_rec":
			s.publishVideoLog = nil
		case "no_op":
			s.publishVideoOpID = ""
		case "no_batch":
			s.publishBatch = nil
		case "missing":
			_ = s.fs.Remove(src)
		case "src_dir":
			_ = s.fs.Remove(src)
			_ = s.fs.Mkdir(src, 0755)
		case "occ", "auth_rep":
			wfWrite(t, s.fs, tgt, "foreign")
		case "arm":
			stagedVideoBeforePublish = func(*downloader.ReplacementBatch, context.Context, string, bool) (bool, error) { return false, fail }
		case "partial":
			stagedVideoPartialDigest = func(afero.Fs, string) (os.FileInfo, string, error) { return nil, "", fail }
		case "drift":
			stagedVideoPartialDigest = func(fs afero.Fs, p string) (os.FileInfo, string, error) {
				_ = afero.WriteFile(fs, p, []byte("ch"), 0640)
				return oPart(fs, p)
			}
		case "intent":
			log.deleteErr = fail
		case "digest":
			stagedVideoDigest = func(afero.Fs, string) (string, error) { return "", fail }
		case "mv_col":
			stagedVideoMove = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (*fsutil.BoundInstallIdentity, error) {
				wfWrite(t, fs, b, "f")
				return oMove(fs, a, b, pr, m)
			}
		case "mv_err":
			stagedVideoMove = func(afero.Fs, string, string, fsutil.VerifiedSourceProof, os.FileMode) (*fsutil.BoundInstallIdentity, error) {
				return nil, fail
			}
		case "mv_done":
			stagedVideoMove = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (*fsutil.BoundInstallIdentity, error) {
				id, _ := oMove(fs, a, b, pr, m)
				return id, fsutil.ErrPublishCompleted
			}
		case "mv_succ":
			stagedVideoMove = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (*fsutil.BoundInstallIdentity, error) {
				id, _ := oMove(fs, a, b, pr, m)
				_ = fs.Rename(b, b+".o")
				wfWrite(t, fs, b, "f")
				return id, errors.Join(fsutil.ErrPublishCompleted, fsutil.ErrPublishSuccessorUnproven)
			}
		case "src_proof":
			stagedVideoMove = func(fs afero.Fs, a, b string, pr fsutil.VerifiedSourceProof, m os.FileMode) (*fsutil.BoundInstallIdentity, error) {
				wfWrite(t, fs, a, "f")
				return oMove(fs, a, b, pr, m)
			}
		case "bind":
			stagedVideoBindPublish = func(*downloader.ReplacementBatch, string, string, *fsutil.BoundInstallIdentity) error { return fail }
		case "conf":
			stagedVideoConfirmPublish = func(*downloader.ReplacementBatch, context.Context, string) error { return fail }
		case "conf_succ":
			stagedVideoConfirmPublish = func(rb *downloader.ReplacementBatch, ctx context.Context, p string) error {
				_ = oConf(rb, ctx, p)
				_ = s.fs.Rename(p, p+".o")
				wfWrite(t, s.fs, p, "video")
				return nil
			}
		case "conf_vac":
			stagedVideoConfirmPublish = func(rb *downloader.ReplacementBatch, ctx context.Context, p string) error {
				_ = oConf(rb, ctx, p)
				_ = s.fs.Rename(p, p+".o")
				return nil
			}
		case "seal":
			log.sealErr = fail
		}
		require.Equal(t, tc.wantErr, s.publishStagedVideo(src, tgt, tc.replace) != nil, tc.name)
		if !tc.wantErr || tc.name == "mv_done" || tc.name == "conf" || tc.name == "seal" {
			require.NoError(t, s.publishBatch.Rollback(context.Background()))
		}
	}
}

func TestStagedVideoCaseOnlyPublication(t *testing.T)       { g3StagedVideoCaseOnly(t, false) }
func TestStagedVideoCaseOnlyNativePublication(t *testing.T) { g3StagedVideoCaseOnly(t, true) }

func g3StagedVideoCaseOnly(t *testing.T, native bool) {
	for _, part := range []string{"primary", "multipart"} {
		for _, occ := range []bool{false, true} {
			env := setupCopyIntentE2E(t, "casefold-video")
			inc := filepath.Dir(env.source)
			src, mp := filepath.Join(inc, "abc-123.mp4"), filepath.Join(inc, "abc-123-cd2.mp4")
			require.NoError(t, os.Rename(env.source, src))
			_ = os.Remove(env.subtitle)
			if part == "multipart" {
				require.NoError(t, os.Rename(env.multipart, mp))
			} else {
				_ = os.Remove(env.multipart)
			}
			if native {
				if _, err := os.Lstat(filepath.Join(inc, "ABC-123.mp4")); os.IsNotExist(err) {
					t.Skip("case-sensitive host")
				}
			} else {
				env.fs = &stagedCaseFoldFS{Fs: env.fs, root: filepath.Dir(inc)}
				env.orch.fs = env.fs
			}
			env.movie.ID, env.source = "ABC-123", src
			env.match = models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: env.movie.ID}
			pins := map[string]artifactSourceIdentity{src: g3Pin(t, env.fs, src)}
			if part == "multipart" {
				pins[mp] = g3Pin(t, env.fs, mp)
			}
			org := g3NewOrg(t, env.fs, "renamed", "<ID>", operationmode.OperationModeInPlace, false, true)
			target, want := filepath.Join(filepath.Dir(inc), "renamed", "ABC-123.mp4"), "video"
			if part == "multipart" {
				target, want = filepath.Join(filepath.Dir(target), "ABC-123-cd2.mp4"), "part two"
			}
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
				if occ {
					wfWrite(t, env.fs, target, want)
					pins[target] = g3Pin(t, env.fs, target)
				}
			}}
			cmd := g3InPlaceCmd(t, env, operationmode.OperationModeInPlace, false)
			cmd.PublicationFence = g3Fence(&env.movie, nil)
			_, err := env.orch.Execute(t.Context(), cmd)
			require.Equal(t, occ, err != nil)
			g3Revert(t, env)
			g3MatchPins(t, env.fs, pins)
		}
	}
}

func TestStagedVideoOutputRoleBoundaries(t *testing.T) {
	for _, kind := range []string{"exact", "unrelated", "alias", "different inode", "missing registered", "symlink", "no lstat capability", "following probe", "weak identity"} {
		base, root := afero.NewOsFs(), t.TempDir()
		reg, act := filepath.Join(root, "VIDEO.mp4"), filepath.Join(root, "video.mp4")
		wfWrite(t, base, reg, "video")
		if _, err := base.Stat(act); os.IsNotExist(err) {
			require.NoError(t, os.Link(reg, act))
		}
		s, wantVideo, wantErr := &artifactStage{fs: base, root: root, finalRoot: filepath.Join(root, "final"), stagedVideoOutputs: map[string]bool{reg: false}}, false, false
		switch kind {
		case "exact":
			act, wantVideo = reg, true
		case "unrelated":
			act = filepath.Join(root, "trailer.mp4")
		case "alias":
			wantVideo = true
		case "different inode", "missing registered", "symlink":
			if es, _ := os.ReadDir(root); len(es) != 2 {
				continue
			}
			_ = base.Remove(act)
			if kind == "symlink" {
				g3SymOrSkip(t, reg, act)
			} else {
				wfWrite(t, base, act, "video")
			}
			if kind == "missing registered" {
				_ = base.Remove(reg)
			}
			wantErr = true
		case "no lstat capability":
			s.fs, wantErr = struct{ afero.Fs }{base}, true
		case "following probe":
			s.fs, wantErr = &g3FollowingFS{base}, true
		case "weak identity":
			s.fs, wantErr = &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(p string) (os.FileInfo, bool, error) { i, e := os.Lstat(p); return weakIdentityInfo{i}, true, e }}, true
		}
		_, _, vid, err := s.stagedVideoOutput(act)
		require.True(t, vid == wantVideo && (err != nil) == wantErr, kind)
		if wantErr {
			_, iErr := s.installPaths([]string{act}, nil, "", "", nil)
			require.ErrorIs(t, iErr, errArtifactSourceChanged)
		}
	}
}

func TestStagedVideoRehomeCaseOnlyBoundaries(t *testing.T) {
	for _, kind := range []string{"native rename", "proven alias", "hidden no-follow", "false no-follow", "distinct target", "symlink"} {
		root, base := t.TempDir(), afero.NewOsFs()
		src, target := filepath.Join(root, "movie-cd2.mp4"), filepath.Join(root, "MOVIE-cd2.mp4")
		wfWrite(t, base, src, "part two")
		var fs afero.Fs = base
		wantErr := false
		switch kind {
		case "proven alias", "hidden no-follow", "false no-follow":
			fs = &stagedCaseFoldFS{Fs: base, root: root}
			if kind == "hidden no-follow" {
				fs, wantErr = struct{ afero.Fs }{fs}, true
			} else if kind == "false no-follow" {
				fs, wantErr = &g3FollowingFS{fs}, true
			}
		case "distinct target", "symlink":
			if _, err := base.Stat(target); err == nil {
				continue
			}
			if kind == "symlink" {
				g3SymOrSkip(t, src, target)
			} else {
				wfWrite(t, base, target, "foreign")
			}
			wantErr = true
		}
		err := (&artifactStage{fs: fs, stagedSource: filepath.Join(root, "movie.mp4"), siblings: []artifactSibling{{stagedPath: src}}}).rehomeRemainingSiblings(filepath.Join(root, "MOVIE.mp4"), nil)
		require.Equal(t, wantErr, errors.Is(err, errArtifactSourceChanged), kind)
	}
}

func TestStagedVideoLatePublicationPolicyMatrix(t *testing.T) {
	for _, pri := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			for _, rb := range []bool{false, true} {
				env := setupCopyIntentE2E(t, "late-video-policy")
				target := filepath.Join(filepath.Dir(env.source), env.movie.ID+map[bool]string{false: "-cd2.mp4", true: ".mp4"}[pri])
				env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: g3InPlaceOrg(env.fs, false), preExecute: func(*organizer.OrganizePlan) { wfOSWrite(t, target, "foreign") }}
				cmd := g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, force)
				if rb {
					cmd.PublicationFence = g3Fence(&env.movie, os.ErrPermission)
				}
				_, err := env.orch.Execute(t.Context(), cmd)
				require.Equal(t, pri && force && rb, errors.Is(err, os.ErrPermission))
				g3Eq(t, env.fs, target, map[bool]string{true: "video", false: "foreign"}[pri && force && !rb])
			}
		}
	}
}

func TestStagedVideoResidentSourcesRemainUnowned(t *testing.T) {
	for _, sub := range []string{"", "primary", "multipart"} {
		env := setupCopyIntentE2E(t, "resident-video")
		inc := filepath.Dir(env.source)
		pri, mp := filepath.Join(inc, env.movie.ID+".mp4"), filepath.Join(inc, env.movie.ID+"-cd2.mp4")
		_ = os.Rename(env.source, pri)
		_ = os.Rename(env.multipart, mp)
		env.source, env.multipart, env.match.Path, env.match.Name = pri, mp, pri, filepath.Base(pri)
		org := g3InPlaceOrg(env.fs, false)
		env.orch.organizer = org
		ids := map[string]artifactSourceIdentity{pri: g3Pin(t, env.fs, pri), mp: g3Pin(t, env.fs, mp)}
		if sub != "" {
			env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
				p := map[string]string{"primary": pri, "multipart": mp}[sub]
				_ = os.Rename(p, p+".old")
				wfOSWrite(t, p, "repl")
				ids[p] = g3Pin(t, env.fs, p)
			}}
		}
		_, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
		require.Equal(t, sub != "", errors.Is(err, errArtifactSourceChanged))
		_, _ = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
		g3MatchPins(t, env.fs, ids)
	}
}

type g3PlantAfterIntentLog struct {
	RevertLog
	fs      afero.Fs
	target  string
	fired   bool
	body    string
	planted artifactSourceIdentity
}

func (l *g3PlantAfterIntentLog) RecordDeleteIntent(ctx context.Context, id OperationID, es []models.DeleteEntry) error {
	if err := l.RevertLog.RecordDeleteIntent(ctx, id, es); err != nil {
		return err
	}
	for _, e := range es {
		if filepath.Clean(e.Path) == filepath.Clean(l.target) && !l.fired {
			l.fired = true
			if err := os.WriteFile(l.target, []byte(l.body), 0644); err != nil {
				return err
			}
			i, _ := os.Stat(l.target)
			l.planted = captureArtifactSourceIdentity(l.fs, l.target, i)
		}
	}
	return nil
}

func g3RunAfterArm(t *testing.T, pri, force, sameBytes bool) {
	env := setupCopyIntentE2E(t, "after-arm-video")
	target := filepath.Join(filepath.Dir(env.source), env.movie.ID+map[bool]string{false: "-cd2.mp4", true: ".mp4"}[pri])
	body := map[bool]string{false: "foreign", true: map[bool]string{false: "part two", true: "video"}[pri]}[sameBytes]
	env.orch.organizer = g3InPlaceOrg(env.fs, false)
	l := &g3PlantAfterIntentLog{RevertLog: env.orch.revertLog, fs: env.fs, target: target, body: body}
	env.orch.revertLog = l
	_, _ = env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, force))
	require.True(t, l.fired && l.planted.hasDevIno)
	if sameBytes {
		_, _ = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
	}
	g3MatchPin(t, env.fs, target, l.planted)
}

func TestStagedVideoAfterArmMatrix(t *testing.T) {
	for _, pri := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			g3RunAfterArm(t, pri, force, false)
		}
	}
}
func TestStagedVideoSameBytesAfterArmRetainsOwnership(t *testing.T) {
	for _, pri := range []bool{false, true} {
		g3RunAfterArm(t, pri, false, true)
	}
}

func TestDeferredDuplicateSubtitleEndpoints(t *testing.T) {
	dup := func(slug string) (afero.Fs, string, string, string, string, string, string, models.FileMatchInfo) {
		fs, root := afero.NewOsFs(), t.TempDir()
		dir, b := filepath.Join(root, "incoming"), "PR260-"+strings.ToUpper(slug)
		src, s1, s2, mp, oth := filepath.Join(dir, b+".mp4"), filepath.Join(dir, b+".en.srt"), filepath.Join(dir, b+".eng.srt"), filepath.Join(dir, b+"-cd2.mp4"), filepath.Join(dir, "do-not-touch.txt")
		for p, v := range map[string]string{src: "video", s1: "first", s2: "second", mp: "part", oth: "other"} {
			wfWrite(t, fs, p, v)
		}
		return fs, root, src, s1, s2, mp, oth, models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4"}
	}
	base, root, src, _, _, _, _, match := dup("copy-dup")
	dest, real, ledger := filepath.Join(root, "library"), copyIntentOrganizer(base), &completeCallFaultLog{}
	orch := &applyOrchImpl{fs: base, organizer: real, revertLog: ledger}
	st, _, _ := orch.prepareArtifact(context.Background(), copyIntentCommand(&models.Movie{ContentID: "copy-dup"}, match, dest))
	defer st.cleanup()
	sp, fp := copyIntentPlans(t, real, st, match, src, dest)
	state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: sp.TargetPath, FolderPath: sp.TargetDir}}
	require.NoError(t, st.publish(context.Background(), orch, state, nil))
	require.True(t, state.organizeResult.Subtitles[0].Copied && state.organizeResult.Subtitles[1].Skipped && len(ledger.deleteKeepCaptured) == 1)
	_ = fp
	fs, root, src, _, _, _, _, match := dup("move-dup")
	dest, real, ledger = filepath.Join(root, "library"), g3VerifiedOrg(fs, true), &completeCallFaultLog{}
	st, state, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: real, revertLog: ledger}, real, fs, root, src, dest, match, g3VerifiedCmd("move-dup", match, dest, true, organizer.LinkModeNone))
	defer st.cleanup()
	require.True(t, err == nil && state.organizeResult.Subtitles[0].Moved && state.organizeResult.Subtitles[1].Skipped)
	fs2, root2, src2, s1b, _, _, _, match2 := dup("move-dup-refusal")
	dest2, real2 := filepath.Join(root2, "library"), g3VerifiedOrg(fs2, true)
	flt := &pr260PublicationFaultOrganizer{Organizer: real2, preExecute: func(*organizer.OrganizePlan) {
		_ = fs2.Rename(s1b, filepath.Join(root2, "incoming", "aside.srt"))
		_ = afero.WriteFile(fs2, s1b, []byte("repl"), 0o644)
	}}
	st2, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs2, organizer: flt, revertLog: &completeCallFaultLog{}}, real2, fs2, root2, src2, dest2, match2, g3VerifiedCmd("move-dup-refusal", match2, dest2, true, organizer.LinkModeNone))
	defer st2.cleanup()
	require.ErrorIs(t, err, errArtifactSourceChanged)
}

func g3DanglingSubCase(t *testing.T, withForeign bool) {
	for _, move := range []bool{false, true} {
		fs, root := afero.NewOsFs(), t.TempDir()
		src, sub := filepath.Join(root, "incoming", "ABC-123.mkv"), filepath.Join(root, "incoming", "ABC-123.en.srt")
		wfOSWrite(t, src, "video")
		wfOSWrite(t, sub, "subtitle")
		lib, mDir := filepath.Join(root, "library"), filepath.Join(root, "library", "movie")
		require.NoError(t, os.MkdirAll(mDir, 0755))
		target, fb := filepath.Join(mDir, "movie.eng.srt"), filepath.Join(mDir, "movie.en.srt")
		g3SymOrSkip(t, filepath.Join(root, "missing"), target)
		if withForeign {
			wfOSWrite(t, fb, "foreign")
		}
		mv := models.Movie{ID: "ABC-123", ContentID: "dangling-sub", RenderGeneration: 1}
		res, err := (&applyOrchImpl{fs: fs, organizer: g3VerifiedOrg(fs, true)}).Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize})
		require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Skipped)
		if withForeign {
			require.Equal(t, "foreign", wfOSRead(t, fb))
		}
	}
}
func TestArtifactSubtitleSkippedDanglingSubtitle(t *testing.T) { g3DanglingSubCase(t, false) }
func TestArtifactSubtitleSkippedDanglingSubtitleForeignFallback(t *testing.T) {
	g3DanglingSubCase(t, true)
}

func g3DurableForeignSubFallback(t *testing.T, vacated bool) {
	env := setupCopyIntentE2E(t, map[bool]string{false: "dangling-foreign", true: "vacated-foreign"}[vacated])
	g3EnSub(t, env)
	plan, _ := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, OperationMode: operationmode.OperationModeOrganize})
	target := env.org.PlanSubtitleMoves(plan)[0].NewPath
	fb := strings.TrimSuffix(target, ".eng.srt") + ".en.srt"
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0755))
	if vacated {
		wfOSWrite(t, target, "canonical")
		env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: env.org, preExecute: func(*organizer.OrganizePlan) { _ = os.Remove(target) }}
	} else {
		g3SymOrSkip(t, filepath.Join(filepath.Dir(env.dest), "missing"), target)
	}
	wfOSWrite(t, fb, "foreign")
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	res, err := env.orch.Execute(t.Context(), cmd)
	require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Skipped && wfOSRead(t, fb) == "foreign")
	g3Unowned(t, env, target, fb)
	require.Equal(t, 1, g3Revert(t, env).Succeeded)
}
func TestArtifactSubtitleDanglingSubtitleDurableForeignFallback(t *testing.T) {
	g3DurableForeignSubFallback(t, false)
}
func TestArtifactSubtitleVacatedCanonicalForeignFallback(t *testing.T) {
	g3DurableForeignSubFallback(t, true)
}

func TestArtifactSubtitleInPlaceSubtitlePolicies(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, pol := range []struct {
				ext     string
				enabled bool
			}{{".SRT", false}, {".SRT", true}, {".ttml", true}} {
				fs, root := afero.NewOsFs(), t.TempDir()
				inc := filepath.Join(root, "incoming")
				src, sub := filepath.Join(inc, "ABC-123 original.mkv"), filepath.Join(inc, "ABC-123 original.en"+pol.ext)
				wfOSWrite(t, src, "video")
				wfOSWrite(t, sub, "sub")
				mv := models.Movie{ID: "ABC-123", ContentID: "inplace-policy", RenderGeneration: 1}
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: pol.enabled, SubtitleExtensions: []string{pol.ext}, OperationMode: mode}, template.NewEngine(), g3MustMatcher(t))
				res, err := (&applyOrchImpl{fs: fs, organizer: org}).Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: inc, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: mode})
				require.NoError(t, err)
				require.Equal(t, pol.enabled, len(res.OrganizeResult.Subtitles) > 0)
			}
		}
	}
}

func TestArtifactSubtitleInPlaceCopyForeignFallback(t *testing.T) {
	env := setupCopyIntentE2E(t, "adversarial-inplace-foreign")
	g3EnSub(t, env)
	fb := filepath.Join(filepath.Dir(env.source), env.movie.ID+".en.srt")
	wfOSWrite(t, fb, "foreign")
	env.orch.organizer = g3InPlaceOrg(env.fs, true)
	res, err := env.orch.Execute(t.Context(), g3InPlaceCmd(t, env, operationmode.OperationModeInPlaceNoRenameFolder, false))
	require.True(t, err == nil && res.OrganizeResult != nil && wfOSRead(t, fb) == "foreign")
}

type g3ErrSubPub struct {
	*organizer.Organizer
	src  string
	omit bool
}

func (o g3ErrSubPub) SubtitleSourcePaths(models.FileMatchInfo) []string { return []string{o.src} }
func (o g3ErrSubPub) PlanSubtitleMoves(p *organizer.OrganizePlan) []models.SubtitleMove {
	return []models.SubtitleMove{{OriginalPath: o.src, NewPath: filepath.Join(p.TargetDir, strings.TrimSuffix(filepath.Base(p.TargetPath), filepath.Ext(p.TargetPath))+".eng.srt")}}
}
func (o g3ErrSubPub) ExecuteOrganizePlan(p *organizer.OrganizePlan, move bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	res, err := o.Organizer.ExecuteOrganizePlan(p, move, link)
	if res != nil && !o.omit {
		res.Subtitles = []organizer.SubtitleResult{{SubtitleMove: o.PlanSubtitleMoves(p)[0], Error: os.ErrPermission}}
	}
	return res, err
}

func TestDeferredSubtitleErrorNeverPublishesFallback(t *testing.T) {
	for _, tc := range []struct{ move, omit bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		env := setupCopyIntentE2E(t, "failed-subtitle")
		g3EnSub(t, env)
		org := g3ErrSubPub{g3NewOrg(t, env.fs, "movie", "<ID>", operationmode.OperationModeOrganize, false, false), env.subtitle, tc.omit}
		env.orch.organizer = org
		plan, _ := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, OperationMode: operationmode.OperationModeOrganize})
		target := org.PlanSubtitleMoves(plan)[0].NewPath
		fb := strings.TrimSuffix(target, ".eng.srt") + ".en.srt"
		wfWrite(t, env.fs, fb, "foreign")
		res, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, tc.move, organizer.LinkModeNone, false, false))
		require.True(t, err == nil && (len(res.OrganizeResult.Subtitles) == 0) == tc.omit)
		require.NoFileExists(t, target)
		g3Revert(t, env)
		g3Eq(t, env.fs, fb, "foreign")
	}
}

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
