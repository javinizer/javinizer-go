package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

type pr260FiniteAuthorityFence struct {
	pr260FailureArtifactFencer
	authoritative *models.Movie
	result        error
	callbacks     int
}

func (f *pr260FiniteAuthorityFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, cb func(*models.Movie) error) error {
	if f.result != nil {
		return f.result
	}
	f.callbacks++
	return cb(f.authoritative)
}

func TestPR260ClosurePrepareMappingAndValidation(t *testing.T) {
	for _, tc := range []struct{ op, want string }{{"mkdir", "create artifact staging parent"}, {"temp", "create artifact staging area"}} {
		base, root, _, _, _, _, match := pr260FencedFiles(t, "cl-"+tc.op)
		_, _, err := (&applyOrchImpl{fs: g3StaticOpFS(base, tc.op, root)}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl-" + tc.op}, match, filepath.Join(root, "pub")))
		require.ErrorContains(t, err, tc.want)
	}
	base, root, src, _, _, _, match := pr260FencedFiles(t, "cl-noop")
	orch, dest := &applyOrchImpl{fs: base}, filepath.Join(root, "pub")
	for _, mut := range []func(*ApplyCmd){
		func(c *ApplyCmd) { c.PublicationFence = nil },
		func(c *ApplyCmd) { c.Movie = nil },
		func(c *ApplyCmd) { c.Movie = &models.Movie{ContentID: "  "} },
		func(c *ApplyCmd) { c.DryRun = true },
		func(c *ApplyCmd) { c.Download, c.Organize.Skip = false, true },
	} {
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl"}, match, dest)
		mut(&cmd)
		st, _, err := orch.prepareArtifact(context.Background(), cmd)
		require.True(t, err == nil && st == nil)
	}
	require.True(t, stagedArtifactMultipartRoot("ABC-disc2") == "abc" && stagedArtifactMultipartRoot("ABC-discX") == "")
	markArtifactDirty(ApplyCmd{})
	markArtifactDirty(ApplyCmd{Movie: &models.Movie{ContentID: " ", RenderGeneration: 2}, PublicationFence: pr260FailureArtifactFencer{}})
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeMetadataArtwork, operationmode.OperationModeInPlaceNoRenameFolder} {
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl-mode"}, match, "")
		cmd.OperationMode, cmd.Organize.Skip, cmd.GenerateNFO, cmd.Download = mode, true, true, true
		st, sc, err := orch.prepareArtifact(context.Background(), cmd)
		require.True(t, err == nil && st.finalRoot == filepath.Dir(src) && sc.DestPath == st.root)
		st.cleanup()
	}
	cmdM := pr260ArtifactFailureCommand(&models.Movie{ContentID: "ms"}, match, "")
	cmdM.OperationMode, cmdM.Organize.Skip, cmdM.GenerateNFO, cmdM.Match.Path = operationmode.OperationModeMetadataArtwork, true, true, ""
	_, _, err := orch.prepareArtifact(context.Background(), cmdM)
	require.ErrorContains(t, err, "requires a source path")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl-map"}, match, dest)
	st, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	got, err := st.finalPath(st.root)
	require.True(t, err == nil && got == dest)
	_, err = st.finalPath("relative-path.nfo")
	require.ErrorContains(t, err, "escapes staging area")
	st.inPlace = true
	_, err = st.finalPath(filepath.Join(filepath.Dir(root), "outside.nfo"))
	require.ErrorContains(t, err, "escapes staging area")
	sib := filepath.Join(filepath.Dir(dest), "other.nfo")
	got, err = st.finalPath(sib)
	require.True(t, err == nil && got == sib)
	st.cleanup()
	st.cleanup()
	(*artifactStage)(nil).cleanup()
	cmd.OperationMode, cmd.Organize.Skip = operationmode.OperationModeInPlace, false
	st, _, err = orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	pp := filepath.Join(filepath.Dir(st.finalRoot), "existing.nfo")
	got, err = st.finalPath(pp)
	require.True(t, err == nil && got == pp)
	_, err = st.finalPath(filepath.Join(filepath.Dir(root), "outside.nfo"))
	require.ErrorContains(t, err, "escapes staging area")
	st.cleanup()
	pres, err := st.installTree("", "", nil, "", "", nil)
	require.True(t, err == nil && !pres)
	mem := wfMemFS(t, map[string]string{filepath.Join("in", "out.jpg"): "out", filepath.Join("in", "m.srt"): "sub"})
	_, err = (&artifactStage{fs: mem, root: filepath.Join("st", "o"), finalRoot: filepath.Join("lib", "m")}).installPaths([]string{filepath.Join("in", "out.jpg")}, nil, "", "", nil)
	require.ErrorContains(t, err, "staged path escapes staging area")
	subP := filepath.Join("in", "m.srt")
	pres, err = (&artifactStage{fs: mem, root: filepath.Join("st", "o"), finalRoot: filepath.Join("in", "m.mp4"), inPlace: true}).installPaths([]string{subP}, []string{subP}, "", "", nil)
	require.True(t, err == nil && pres)
	for _, tc := range []struct {
		name, want       string
		skip, claim, dup bool
		mut              func(*artifactStage, *applyPipelineState, string)
	}{
		{"movie_missing", "requires movie content id", true, false, false, func(s *artifactStage, _ *applyPipelineState, _ string) { s.original.Movie = nil }},
		{"dl_escapes", "escapes staging area", true, false, false, func(_ *artifactStage, st *applyPipelineState, r string) {
			st.downloadPaths = []string{filepath.Join(r, "out.jpg")}
		}},
		{"no_org_res", "has no organize result", false, false, false, nil},
		{"claim_seam", "planned execution seam", false, true, false, nil},
		{"pub_seam", "planned execution seam", false, false, false, nil},
		{"dup_skip", "", false, false, true, nil},
	} {
		b, r, _, _, _, _, m := pr260FencedFiles(t, "v-"+tc.name)
		d, o2 := filepath.Join(r, "pub"), &applyOrchImpl{fs: b}
		c := pr260ArtifactFailureCommand(&models.Movie{ContentID: "v-" + tc.name}, m, d)
		c.Organize.Skip = tc.skip
		if tc.claim {
			c.Organize.DuplicateTracker = organizer.NewDuplicateTracker(false)
		}
		st, _, err := o2.prepareArtifact(context.Background(), c)
		if tc.claim {
			require.ErrorContains(t, err, tc.want)
			continue
		}
		require.NoError(t, err)
		state := &applyPipelineState{}
		if tc.name == "pub_seam" || tc.dup {
			state.organizeResult = &organizer.OrganizeResult{DuplicateSkipped: tc.dup}
		}
		if tc.mut != nil {
			tc.mut(st, state, r)
		}
		err = st.publish(context.Background(), o2, state, nil)
		if tc.want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, tc.want)
		}
		st.cleanup()
	}
	b, r, _, _, _, _, m := pr260FencedFiles(t, "pub-cancel")
	st, _, err = (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "pub-cancel"}, m, filepath.Join(r, "pub")))
	require.NoError(t, err)
	defer st.cleanup()
	sp := filepath.Join(st.root, "movie.nfo")
	wfWrite(t, b, sp, "rendered")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, st.publish(ctx, &applyOrchImpl{fs: b}, &applyPipelineState{nfoPath: sp}, nil), context.Canceled)
}

func TestPR260FiniteAuthorityAndPosterAndClaim(t *testing.T) {
	for _, tc := range []struct {
		name, want          string
		auth                *models.Movie
		fenceErr            error
		persisted, pub, rej bool
		cbs                 int
	}{
		{"nil", "authoritative movie changed", nil, nil, false, false, false, 1},
		{"gen", "authoritative movie changed", &models.Movie{RenderGeneration: 9}, nil, false, false, false, 1},
		{"stale", database.ErrApplyPublicationStale.Error(), nil, database.ErrApplyPublicationStale, false, false, true, 0},
		{"pmiss", "record not found", nil, database.ErrNotFound, true, false, false, 0},
		{"lmiss", "", nil, database.ErrNotFound, false, true, false, 0},
		{"match", "", &models.Movie{RenderGeneration: 3}, nil, false, true, false, 1},
		{"ferr", "fence denied", nil, errors.New("fence denied"), false, false, false, 0},
	} {
		b, r, _, _, _, _, m := pr260FencedFiles(t, "auth-"+tc.name)
		d, fencer := filepath.Join(r, "pub"), &pr260FiniteAuthorityFence{authoritative: tc.auth, result: tc.fenceErr}
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "auth", RenderGeneration: 3}, m, d)
		cmd.PublicationFence, cmd.PersistedMovie = fencer, tc.persisted
		st, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), cmd)
		require.NoError(t, err)
		sp := filepath.Join(st.root, "generated.nfo")
		wfWrite(t, b, sp, "rendered")
		err = st.publish(context.Background(), &applyOrchImpl{fs: b}, &applyPipelineState{nfoPath: sp, downloadPaths: []string{sp}}, nil)
		require.True(t, (err != nil) == (tc.want != "") && fencer.callbacks == tc.cbs && st.rejected == tc.rej)
		if tc.pub {
			g3Eq(t, b, filepath.Join(d, "generated.nfo"), "rendered")
		} else {
			pr260AssertNoFinals(t, b, d)
		}
		st.cleanup()
	}
	b, r, s, _, _, _, m := pr260FencedFiles(t, "exact-poster")
	d := filepath.Join(r, "pub")
	st, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-poster"}, m, d))
	require.NoError(t, err)
	defer st.cleanup()
	sp, tp := filepath.Join(st.root, "poster.jpg"), filepath.Join(d, "poster.jpg")
	wfWrite(t, b, sp, "new")
	wfWrite(t, b, tp, "current")
	state, steps := &applyPipelineState{downloadPaths: []string{sp}}, &stepCompletion{PosterVerified: true}
	require.NoError(t, st.publish(context.Background(), &applyOrchImpl{fs: b}, state, steps))
	require.True(t, !steps.PosterVerified && wfRead(t, b, tp) == "current" && len(state.downloadPaths) == 0)
	tr, w, wt := organizer.NewDuplicateTracker(false), filepath.Join(r, "incoming", "winner.mp4"), filepath.Join(d, "winner.mp4")
	tr.ObserveClaim(context.Background(), w, wt, true)
	st.original.Organize.DuplicateTracker, st.duplicatePlan = tr, &organizer.OrganizePlan{SourcePath: w, TargetPath: wt}
	st.finishDuplicateClaim(nil)
	_, dup := tr.ObserveClaim(context.Background(), s, wt, true)
	require.True(t, st.duplicatePlan == nil && dup)
}

func TestPR260FiniteInstallRehomeAndSidecarFaults(t *testing.T) {
	for _, tc := range []struct {
		op, where, want string
		existing        bool
	}{{"mkdir", "parent", "create artifact destination", false}, {"stat", "target", "inspect artifact destination", false}, {"remove", "target", "replace artifact destination", true}, {"rename", "target", "publish staged artifact", false}} {
		b, r, _, _, _, _, m := pr260FencedFiles(t, "ins-"+tc.op)
		d, op, fp, en := filepath.Join(r, "pub"), tc.op, "", false
		fs := g3OpFS(b, &op, &fp, &en)
		st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "ins"}, m, d))
		require.NoError(t, err)
		defer st.cleanup()
		sp, tp := filepath.Join(st.root, "g.nfo"), filepath.Join(d, "g.nfo")
		wfWrite(t, b, sp, "new")
		if tc.existing {
			wfWrite(t, b, tp, "current")
		}
		fp, en = map[string]string{"parent": d, "target": tp}[tc.where], true
		require.ErrorContains(t, st.publish(context.Background(), &applyOrchImpl{fs: fs}, &applyPipelineState{}, nil), tc.want)
		en = false
		_, err = st.installTree("", "", nil, "", "", nil)
		require.True(t, err == nil && wfRead(t, b, tp) == "new")
	}
	for _, tc := range []struct {
		op, where, want string
		existing        bool
	}{{"stat", "source", "inspect staged sidecar", false}, {"mkdir", "parent", "create staged sidecar directory", false}, {"stat", "target", "inspect staged sidecar target", false}, {"remove", "target", "replace staged sidecar", true}, {"rename", "target", "stage sidecar", false}} {
		b, r, _, _, pt, _, m := pr260FencedFiles(t, "rh-"+tc.op+tc.where)
		op, fp, en := tc.op, "", false
		fs := g3OpFS(b, &op, &fp, &en)
		st, _, err := (&applyOrchImpl{fs: fs, organizer: subtitleStagingOrganizer(fs)}).prepareArtifact(context.Background(), ApplyCmd{Movie: &models.Movie{ContentID: "rh"}, PublicationFence: pr260FailureArtifactFencer{}, Match: m, DestPath: filepath.Join(r, "pub")})
		require.NoError(t, err)
		defer st.cleanup()
		vid, sib := filepath.Join(st.root, "renamed", "NEW.mp4"), ""
		for _, a := range st.siblings {
			if a.sourcePath == pt {
				sib = a.stagedPath
			}
		}
		tp := filepath.Join(filepath.Dir(vid), stagedArtifactSiblingName(filepath.Base(st.stagedSource), filepath.Base(vid), filepath.Base(sib)))
		require.NoError(t, b.MkdirAll(filepath.Dir(tp), 0o755))
		if tc.existing {
			wfWrite(t, b, tp, "current")
		}
		fp, en = map[string]string{"source": sib, "parent": filepath.Dir(tp), "target": tp}[tc.where], true
		require.ErrorContains(t, st.rehomeRemainingSiblings(vid, nil), tc.want)
		en = false
		require.NoError(t, st.rehomeRemainingSiblings(vid, nil))
	}
	for _, op := range []string{"stat", "open"} {
		b, r, _, _, pt, _, m := pr260FencedFiles(t, "sw-"+op)
		d, cur, fp, en := filepath.Join(r, "pub"), op, "", false
		fs := g3OpFS(b, &cur, &fp, &en)
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "sw-" + op}, m, d)
		if op == "stat" {
			cmd.Organize.Skip, fp, en = false, pt, true
			_, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.ErrorContains(t, err, "artifact staging sibling")
		} else {
			st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			fp, en = st.root, true
			_, err = st.installTree("", "", nil, "", "", nil)
			require.ErrorContains(t, err, "walk staged artifacts")
			en = false
			st.cleanup()
		}
	}
	b, r, s, sb, _, o, m := pr260FencedFiles(t, "ir-dir")
	d, fRoot, fail := filepath.Join(r, "pub"), "", false
	fs := &hookFS{Fs: b, onStat: func(n string) (os.FileInfo, error) {
		if fail && n == fRoot {
			return nil, errors.New("denied")
		}
		return b.Stat(n)
	}}
	st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "ir"}, m, d))
	require.NoError(t, err)
	defer st.cleanup()
	st.inPlace, fRoot, fail = true, st.root, true
	_, err = st.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "inspect staged artifact root")
	fail, st.inPlace = false, false
	sp, tp := filepath.Join(st.root, "poster.jpg"), filepath.Join(d, "poster.jpg")
	wfWrite(t, b, sp, "replacement")
	wfWrite(t, b, tp, "current")
	pres, err := st.installTree("", "", []string{sp}, "", "", nil)
	require.True(t, err == nil && pres && wfRead(t, b, tp) == "current")
	st.original.OverwriteExistingMedia = true
	pres, err = st.installTree("", "", []string{sp}, "", "", nil)
	require.True(t, err == nil && !pres && wfRead(t, b, tp) == "replacement")
	wfWrite(t, b, filepath.Join(st.root, "art.jpg"), "rendered")
	require.NoError(t, b.MkdirAll(filepath.Join(d, "art.jpg"), 0o755))
	_, err = st.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "artifact destination is a directory")
	cmd2 := pr260ArtifactFailureCommand(&models.Movie{ContentID: "sel"}, m, filepath.Join(r, "pub2"))
	cmd2.Organize.Skip = false
	scFS := g3StaticOpFS(b, "staged create", sb)
	_, _, err = (&applyOrchImpl{fs: scFS, organizer: subtitleStagingOrganizer(scFS)}).prepareArtifact(context.Background(), cmd2)
	require.ErrorContains(t, err, "create staged source")
	link, lt := filepath.Join(filepath.Dir(s), "PR260-EXACT-SYMLINK.fr.srt"), filepath.Join(r, "lt")
	require.NoError(t, os.Mkdir(lt, 0o755))
	require.NoError(t, os.Symlink(lt, link))
	sSel, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), cmd2)
	require.NoError(t, err)
	for _, x := range sSel.siblings {
		require.True(t, x.sourcePath != o && x.sourcePath != link)
	}
	require.NoError(t, b.Remove(sSel.siblings[0].stagedPath))
	require.NoError(t, sSel.rehomeRemainingSiblings(filepath.Join(sSel.root, "renamed.mp4"), nil))
	sSel.cleanup()
}

func TestDeferredCopySidecarObserveAndPlainError(t *testing.T) {
	b, r, s, _, _, _, m := pr260FencedFiles(t, "bo-wrap")
	d, real, old, inj := r+"/library", g3VerifiedOrg(b, true), observeBoundSidecarPublish, errors.New("inj")
	t.Cleanup(func() { observeBoundSidecarPublish = old })
	observeBoundSidecarPublish = func(*downloader.ReplacementBatch, string, *fsutil.BoundInstallIdentity) error { return inj }
	st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: b, organizer: real}, real, b, r, s, d, m, g3VerifiedCmd("bo-wrap", m, d, false, organizer.LinkModeNone))
	defer st.cleanup()
	require.ErrorIs(t, err, inj)
	observeBoundSidecarPublish = old
	env := setupCopyIntentE2E(t, "copy-plain-error-rehome")
	pp, _ := env.org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, ForceUpdate: true, OperationMode: operationmode.OperationModeOrganize})
	subT, flag := env.org.PlanSubtitleMoves(pp)[0].NewPath, &atomic.Bool{}
	denyFS := &hookFS{Fs: env.fs, onOpen: func(n string) (afero.File, error) {
		if flag.Load() && filepath.Clean(n) == filepath.Clean(env.subtitle) {
			return nil, errors.New("deny-open")
		}
		return env.fs.Open(n)
	}}
	env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: g3NewOrg(t, denyFS, "<ACTRESS>", "<ID>", operationmode.OperationModeOrganize, true, false), preExecute: func(*organizer.OrganizePlan) { flag.Store(true) }}
	res, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false))
	require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Error != nil && !fsutil.PublishCompleted(res.OrganizeResult.Subtitles[0].Error))
	g3Gone(t, env.fs, subT, subT+fsutil.ReplacementBusySuffix)
	g3Unowned(t, env, subT)
	require.Equal(t, 1, g3Revert(t, env).Succeeded)
}
