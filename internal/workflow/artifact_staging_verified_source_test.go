package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func verifiedStagePublish(t *testing.T, orch *applyOrchImpl, org organizer.OrganizerInterface, _ afero.Fs, _, source, _ string, _ models.FileMatchInfo, cmd ApplyCmd) (*artifactStage, *applyPipelineState, error) {
	t.Helper()
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	state, err := g3PubStaged(t, orch, org, stage, source, true)
	return stage, state, err
}

func assertNoVacResidue(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.Contains(e.Name(), ".vac."), e.Name())
	}
}

func g3VerifiedMemFixture(t *testing.T, slug string) (afero.Fs, string, string, string, string, string, models.FileMatchInfo) {
	t.Helper()
	root := filepath.FromSlash("/" + slug)
	d := filepath.Join(root, "incoming")
	src, sub, part, oth := filepath.Join(d, "movie.mp4"), filepath.Join(d, "movie.srt"), filepath.Join(d, "movie-cd2.mp4"), filepath.Join(d, "do-not-touch.txt")
	return wfMemFS(t, map[string]string{src: "video", sub: "subtitle", part: "part two", oth: "unrelated"}), root, src, sub, part, oth, models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4"}
}

func g3VerifiedOrg(fs afero.Fs, subs bool) *organizer.Organizer {
	cfg := &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}
	if subs {
		cfg.MoveSubtitles, cfg.SubtitleExtensions = true, []string{".srt"}
	}
	return organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
}

func g3VerifiedCmd(id string, match models.FileMatchInfo, dest string, move bool, link organizer.LinkMode) ApplyCmd {
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: id}, match, dest)
	cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.Organize.LinkMode, cmd.Download = false, move, link, false
	return cmd
}

func TestDeferredVerifiedPrimarySourceGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		move bool
		link organizer.LinkMode
	}{{"move", true, organizer.LinkModeNone}, {"copy", false, organizer.LinkModeNone}, {"hardlink", false, organizer.LinkModeHard}} {
		base, root, src, _, _, _, match := pr260FencedFiles(t, "v-"+tc.name)
		dest, aside, real := filepath.Join(root, "library"), filepath.Join(root, "incoming", "aside.mp4"), g3VerifiedOrg(base, false)
		flt := &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) {
			_ = base.Rename(src, aside)
			_ = afero.WriteFile(base, src, []byte("repl"), 0o644)
		}}
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: base, organizer: flt}, real, base, root, src, dest, match, g3VerifiedCmd("v-"+tc.name, match, dest, tc.move, tc.link))
		defer st.cleanup()
		require.True(t, errors.Is(err, fsutil.ErrTakeAsideForeign) && errors.Is(err, errArtifactSourceChanged))
		g3Body(t, base, map[string]string{aside: "video", src: "repl"})
		pr260AssertNoFinals(t, base, dest)
	}
	for _, move := range []bool{true, false} {
		base, root, src, _, _, _, match := g3VerifiedMemFixture(t, map[bool]string{true: "plant-m", false: "swap-c"}[move])
		dest, fired := filepath.Join(root, "library"), false
		fs := &hookFS{
			Fs: base,
			onRename: func(o, n string) error {
				e := base.Rename(o, n)
				if move && e == nil && !fired && filepath.Clean(o) == filepath.Clean(src) {
					fired = true
					_ = afero.WriteFile(base, src, []byte("planted"), 0o644)
				}
				return e
			},
			onOpenFile: func(n string, fl int, perm os.FileMode) (afero.File, error) {
				if !move && !fired && strings.Contains(n, ".nrstg.") {
					fired = true
					_ = base.Remove(src)
					_ = afero.WriteFile(base, src, []byte("repl-diff-len"), 0o644)
				}
				return base.OpenFile(n, fl, perm)
			},
		}
		org := g3VerifiedOrg(fs, move)
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: org}, org, fs, root, src, dest, match, g3VerifiedCmd("v-mid", match, dest, move, organizer.LinkModeNone))
		defer st.cleanup()
		require.True(t, err == nil && fired)
		g3Body(t, base, map[string]string{filepath.Join(dest, "movie", "movie.mp4"): "video", src: map[bool]string{true: "planted", false: "repl-diff-len"}[move]})
	}
}

func TestDeferredVerifiedSubtitleGuards(t *testing.T) {
	for _, move := range []bool{true, false} {
		base, root, src, _, _, _, match := g3VerifiedMemFixture(t, map[bool]string{true: "frz-m", false: "frz-c"}[move])
		dest, late, org, ledger := filepath.Join(root, "library"), filepath.Join(filepath.Dir(src), "movie.jpn.srt"), g3VerifiedOrg(base, true), &completeCallFaultLog{}
		calls := 0
		flt := &pr260PublicationFaultOrganizer{Organizer: org, onSubPlan: func(*organizer.OrganizePlan) {
			if calls++; calls == 1 {
				_ = afero.WriteFile(base, late, []byte("late subtitle"), 0o644)
			}
		}}
		st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: base, organizer: flt, revertLog: ledger}, org, base, root, src, dest, match, g3VerifiedCmd("frz", match, dest, move, organizer.LinkModeNone))
		defer st.cleanup()
		require.NoError(t, err)
		wfNoExist(t, base, filepath.Join(dest, "movie", "movie.jpn.srt"))
		g3Body(t, base, map[string]string{late: "late subtitle", filepath.Join(dest, "movie", "movie.srt"): "subtitle"})
		b2, r2, s2, sb2, _, _, m2 := pr260FencedFiles(t, map[bool]string{true: "sw-m", false: "sw-c"}[move])
		d2, aside, real := filepath.Join(r2, "library"), filepath.Join(r2, "incoming", "aside.srt"), g3VerifiedOrg(b2, true)
		f2 := &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) {
			_ = b2.Rename(sb2, aside)
			_ = afero.WriteFile(b2, sb2, []byte("repl sub"), 0o644)
		}}
		st2, stState, err := verifiedStagePublish(t, &applyOrchImpl{fs: b2, organizer: f2}, real, b2, r2, s2, d2, m2, g3VerifiedCmd("sw", m2, d2, move, organizer.LinkModeNone))
		defer st2.cleanup()
		if move {
			require.ErrorIs(t, err, errArtifactSourceChanged)
			pr260AssertNoFinals(t, b2, d2)
		} else {
			require.True(t, err == nil && errors.Is(stState.organizeResult.Subtitles[0].Error, errArtifactSourceChanged))
		}
		g3Body(t, b2, map[string]string{sb2: "repl sub", aside: "subtitle"})
	}
	for _, kind := range []string{"plant", "claim_stat", "open_fault"} {
		base, root, src, sub, _, _, match := g3VerifiedMemFixture(t, "sub-"+kind)
		dest, armed, taken, fired := filepath.Join(root, "library"), false, false, false
		fs := &hookLstaterFS{
			hookFS: hookFS{
				Fs: base,
				onRename: func(o, n string) error {
					e := base.Rename(o, n)
					if e == nil && filepath.Clean(o) == filepath.Clean(sub) {
						taken = true
						if kind == "plant" && !fired {
							fired = true
							_ = afero.WriteFile(base, sub, []byte("planted sub"), 0o644)
						}
					}
					return e
				},
				onOpen: func(n string) (afero.File, error) {
					if kind == "open_fault" && armed && !fired && filepath.Clean(n) == filepath.Clean(sub) {
						fired = true
						return nil, errors.New("source open fault")
					}
					return base.Open(n)
				},
			},
			onLstat: func(n string) (os.FileInfo, bool, error) {
				if kind == "claim_stat" && taken && !fired && strings.HasPrefix(filepath.Clean(n), filepath.Clean(sub)+".vac.") {
					fired = true
					return nil, false, errors.New("claim stat fault")
				}
				i, e := base.Stat(n)
				return i, false, e
			},
		}
		real := g3VerifiedOrg(fs, true)
		var org organizer.OrganizerInterface = real
		if kind == "open_fault" {
			org = &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) { armed = true }}
		}
		st, state, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: org}, real, fs, root, src, dest, match, g3VerifiedCmd("sub-"+kind, match, dest, kind != "open_fault", organizer.LinkModeNone))
		defer st.cleanup()
		require.True(t, err == nil && fired)
		seat := state.organizeResult.Subtitles[0]
		if kind == "plant" {
			assert.True(t, seat.Moved)
		} else {
			require.ErrorContains(t, seat.Error, map[string]string{"claim_stat": "inspect the taken claim", "open_fault": "open source"}[kind])
		}
	}
}

func TestDeferredCopyPublishesAdmittedSubtitleDespitePostOpenSwap(t *testing.T) {
	base, root, src, sub, _, _, match := pr260FencedFiles(t, "verified-sub-open-swap")
	dest, aside, armed, fired := filepath.Join(root, "library"), filepath.Join(root, "incoming", "swapped-aside.srt"), false, false
	fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
		f, e := openSwapPinnedSource(base, n)
		if e == nil && armed && !fired && filepath.Clean(n) == filepath.Clean(sub) {
			fired = true
			_ = base.Rename(sub, aside)
			_ = afero.WriteFile(base, sub, []byte("replacement subtitle"), 0o644)
		}
		return f, e
	}}
	real := g3VerifiedOrg(fs, true)
	st, state, err := verifiedStagePublish(t, &applyOrchImpl{fs: fs, organizer: &pr260PublicationFaultOrganizer{Organizer: real, preExecute: func(*organizer.OrganizePlan) { armed = true }}}, real, fs, root, src, dest, match, g3VerifiedCmd("verified-sub-open-swap", match, dest, false, organizer.LinkModeNone))
	defer st.cleanup()
	require.True(t, err == nil && fired)
	seat, target := state.organizeResult.Subtitles[0], filepath.Join(dest, "movie", "movie.srt")
	if runtime.GOOS == "windows" {
		require.ErrorIs(t, seat.Error, errArtifactSourceChanged)
	} else {
		require.True(t, seat.Copied && wfRead(t, base, target) == "subtitle")
	}
	g3Body(t, base, map[string]string{sub: "replacement subtitle", aside: "subtitle"})
}

func TestDeferredSourceProofUnits(t *testing.T) {
	assert.True(t, (*artifactStage)(nil).siblingSourceProofs() == nil && (&artifactStage{}).siblingSourceProofs() == nil && (*artifactStage)(nil).deferredSourceProof() == nil && (&artifactStage{}).deferredSourceProof() == nil)
	base := wfMemFS(t, map[string]string{"/src/m.srt": "admitted sub", "/src/other.srt": "other sub", "/src/m.mp4": "mm", "/src/other.mp4": "other"})
	sI, sO, mI, mO := g3Stat(t, base, "/src/m.srt"), g3Stat(t, base, "/src/other.srt"), g3Stat(t, base, "/src/m.mp4"), g3Stat(t, base, "/src/other.mp4")
	st := &artifactStage{fs: base, sourcePath: "/src/m.mp4", sourceIdentity: captureArtifactSourceIdentity(base, "/src/m.mp4", mI), siblings: []artifactSibling{{sourcePath: "/src/m.srt", identity: captureArtifactSourceIdentity(base, "/src/m.srt", sI)}, {sourcePath: "/src/unpinned.srt"}}}
	proofs := st.siblingSourceProofs()
	require.Len(t, proofs, 1)
	assert.NoError(t, proofs[filepath.Clean("/src/m.srt")]("/src/m.srt", sI))
	require.ErrorIs(t, proofs[filepath.Clean("/src/m.srt")]("/src/other.srt", sO), errArtifactSourceChanged)
	proof := st.deferredSourceProof()
	assert.NoError(t, proof("/src/m.mp4", mI))
	require.ErrorIs(t, proof("/src/other.mp4", mO), errArtifactSourceChanged)
}
