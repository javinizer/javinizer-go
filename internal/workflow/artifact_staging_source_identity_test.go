package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

type symlinkModeInfo struct{ os.FileInfo }

func (symlinkModeInfo) Mode() os.FileMode { return os.ModeSymlink | 0o777 }

type weakIdentityInfo struct{ os.FileInfo }

func (weakIdentityInfo) Sys() any { return nil }

type weakIdentityProbeFs struct {
	afero.Fs
	path string
}

func (f *weakIdentityProbeFs) weaken(n string, i os.FileInfo) os.FileInfo {
	if filepath.Clean(n) == filepath.Clean(f.path) && i != nil {
		return weakIdentityInfo{i}
	}
	return i
}
func (f *weakIdentityProbeFs) Stat(n string) (os.FileInfo, error) {
	i, e := f.Fs.Stat(n)
	return f.weaken(n, i), e
}
func (f *weakIdentityProbeFs) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	if l, ok := f.Fs.(afero.Lstater); ok {
		i, u, e := l.LstatIfPossible(n)
		return f.weaken(n, i), u, e
	}
	i, e := f.Fs.Stat(n)
	return f.weaken(n, i), false, e
}

func g3SwapReplace(t *testing.T, base afero.Fs, p string, body []byte, orig os.FileInfo) {
	t.Helper()
	aside := p + ".retained"
	require.NoError(t, base.Rename(p, aside))
	t.Cleanup(func() { _ = base.Remove(aside) })
	require.NoError(t, afero.WriteFile(base, p, body, 0o644))
	require.NoError(t, base.Chtimes(p, orig.ModTime(), orig.ModTime()))
}

func g3SymlinkSwapAside(t *testing.T, base afero.Fs, p string) string {
	t.Helper()
	aside := p + ".retained"
	require.NoError(t, base.Rename(p, aside))
	require.NoError(t, os.Symlink(aside, p))
	return aside
}

type g3IDEnv struct {
	base                              afero.Fs
	root, src, sub, part, other, dest string
	org                               *organizer.Organizer
	counting                          *pr260PublicationFaultOrganizer
	ledger                            *completeCallFaultLog
	orch                              *applyOrchImpl
	stage                             *artifactStage
}

func g3SetupIDStage(t *testing.T, slug string, move bool, pre func(afero.Fs, string, string, string)) *g3IDEnv {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, slug, "")
	base, root, src, sub, part, oth, match := pr260FencedFiles(t, slug)
	if pre != nil {
		pre(base, src, sub, part)
	}
	dest, org, ledger := filepath.Join(root, "library"), g3VerifiedOrg(base, true), &completeCallFaultLog{}
	cnt := &pr260PublicationFaultOrganizer{Organizer: org}
	orch := &applyOrchImpl{fs: base, organizer: cnt, revertLog: ledger}
	st, _, err := orch.prepareArtifact(context.Background(), g3VerifiedCmd(mv.ContentID, match, dest, move, organizer.LinkModeNone))
	require.NoError(t, err)
	st.original.Movie = &mv
	t.Cleanup(st.cleanup)
	return &g3IDEnv{base, root, src, sub, part, oth, dest, org, cnt, ledger, orch, st}
}

func TestArtifactSourceIdentityOsFsRenameSwapChangesInode(t *testing.T) {
	base, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "m.mp4")
	wfWrite(t, base, p, "video")
	info := g3Stat(t, base, p)
	id := captureArtifactSourceIdentity(base, p, info)
	if !id.hasDevIno {
		t.Skip("no dev/inode")
	}
	assert.True(t, id.matches(base, p, g3Stat(t, base, p)))
	g3SwapReplace(t, base, p, []byte("VIDEO"), info)
	assert.False(t, id.matches(base, p, g3Stat(t, base, p)))
}

func TestDeferredSourceIdentityReplacementAndUntouched(t *testing.T) {
	for _, tc := range []struct {
		name, target, foreign string
		move, devIno          bool
		mutate                func(*testing.T, *g3IDEnv, string, os.FileInfo)
	}{
		{"move_rename_swap", "src", "VIDEO", true, true, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			g3SwapReplace(t, e.base, p, []byte("VIDEO"), i)
		}},
		{"move_size_change", "src", "longer repl", true, false, func(t *testing.T, e *g3IDEnv, p string, _ os.FileInfo) { wfWrite(t, e.base, p, "longer repl") }},
		{"move_mtime_shift", "src", "VIDEO", true, false, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			wfWrite(t, e.base, p, "VIDEO")
			s := i.ModTime().Add(2 * time.Hour)
			require.NoError(t, e.base.Chtimes(p, s, s))
		}},
		{"copy_replaced", "src", "repl video", false, false, func(t *testing.T, e *g3IDEnv, p string, _ os.FileInfo) { wfWrite(t, e.base, p, "repl video") }},
		{"subtitle_replaced", "sub", "SUBTITLE", true, true, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			g3SwapReplace(t, e.base, p, []byte("SUBTITLE"), i)
		}},
		{"sibling_replaced", "part", "PART-TWO", true, true, func(t *testing.T, e *g3IDEnv, p string, i os.FileInfo) {
			g3SwapReplace(t, e.base, p, []byte("PART-TWO"), i)
		}},
	} {
		e := g3SetupIDStage(t, "id-"+tc.name, tc.move, nil)
		target := map[string]string{"src": e.src, "sub": e.sub, "part": e.part}[tc.target]
		adm := g3Stat(t, e.base, target)
		if tc.devIno && !captureArtifactSourceIdentity(e.base, target, adm).hasDevIno {
			t.Skip("no dev/inode")
		}
		tc.mutate(t, e, target, adm)
		_, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, tc.move)
		require.ErrorIs(t, err, errArtifactSourceChanged, tc.name)
		require.False(t, e.stage.sourceCleanupArmed || e.stage.directOriginArmed)
		pr260AssertNoFinals(t, e.base, e.dest)
		g3Eq(t, e.base, target, tc.foreign)
	}
	e := g3SetupIDStage(t, "untouched", true, nil)
	require.True(t, e.stage.sourceIdentity.known && len(e.stage.siblings) == 2)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		require.True(t, e.stage.sourceIdentity.hasDevIno)
	}
	_, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, true)
	require.NoError(t, err)
	g3Gone(t, e.base, e.src, e.sub, e.part)
	wfExist(t, e.base, e.other)
}

func TestDeferredSourceIdentitySymlinkAndProbeGuards(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		wantExec     int32
	}{{"symlink_source", "src", 0}, {"symlink_sibling", "part", 1}, {"probe_fail_source", "src", 0}, {"probe_fail_sibling", "part", 1}} {
		e := g3SetupIDStage(t, "id-"+tc.name, true, nil)
		target := map[string]string{"src": e.src, "part": e.part}[tc.target]
		if strings.HasPrefix(tc.name, "symlink_") {
			if !pr260LinkSupported(t, organizer.LinkModeSoft, target) {
				continue
			}
			g3SymlinkSwapAside(t, e.base, target)
		} else {
			e.stage.fs = &weakIdentityProbeFs{e.base, target}
		}
		_, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, true)
		require.True(t, errors.Is(err, errArtifactSourceChanged) && atomic.LoadInt32(&e.counting.execCount) == tc.wantExec)
		pr260AssertNoFinals(t, e.base, e.dest)
	}
	for _, sym := range []bool{true, false} {
		slug := map[bool]string{true: "ip-sym", false: "ip-probe"}[sym]
		db, _ := pr260ArtifactDB(t)
		mv := pr260FencedMovie(t, db, slug, "")
		base, root, _, _, _, _, match := pr260FencedFiles(t, slug)
		iso := filepath.Join(root, "only-video")
		sa := filepath.Join(iso, mv.ID+".mp4")
		wfWrite(t, base, sa, "isolated media")
		if sym && !pr260LinkSupported(t, organizer.LinkModeSoft, sa) {
			continue
		}
		match.Path, match.Name, match.MovieID = sa, filepath.Base(sa), mv.ID
		orch := pr260RealApply(base, &mv, organizer.MediaFormatConfig{}, nil, false)
		cnt := &pr260PublicationFaultOrganizer{Organizer: g3NewOrg(t, base, "renamed-folder", "<ID>", operationmode.OperationModeInPlace, false, true)}
		orch.organizer = cnt
		st, _, err := orch.prepareArtifact(context.Background(), pr260FencedCommand(&mv, match, iso, pr260FencedCounter(t, db), operationmode.OperationModeInPlace, false, true, organizer.LinkModeNone, false, false))
		require.NoError(t, err)
		defer st.cleanup()
		if sym {
			g3SymlinkSwapAside(t, base, sa)
		} else {
			st.fs = &weakIdentityProbeFs{base, sa}
		}
		require.ErrorIs(t, st.publish(context.Background(), orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: st.stagedSource, InPlaceRenamed: true}}, nil), errArtifactSourceChanged)
	}
	b, r, s, _, _, _, m := pr260FencedFiles(t, "admit-sym-src")
	if pr260LinkSupported(t, organizer.LinkModeSoft, s) {
		g3SymlinkSwapAside(t, b, s)
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "admit-sym-src"}, m, filepath.Join(r, "pub"))
		cmd.Organize.Skip = false
		_, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), cmd)
		require.ErrorContains(t, err, "non-regular source")
		b2, r2, _, sb2, _, _, m2 := pr260FencedFiles(t, "admit-sym-sib")
		g3SymlinkSwapAside(t, b2, sb2)
		cmd2 := pr260ArtifactFailureCommand(&models.Movie{ContentID: "admit-sym-sib"}, m2, filepath.Join(r2, "pub"))
		cmd2.Organize.Skip = false
		st2, _, err := (&applyOrchImpl{fs: b2, organizer: subtitleStagingOrganizer(b2)}).prepareArtifact(context.Background(), cmd2)
		require.True(t, err == nil && len(st2.siblings) == 1 && st2.siblings[0].sourcePath != sb2)
		st2.cleanup()
		e3 := g3SetupIDStage(t, "def-sub-sym", true, func(fs afero.Fs, _, sub, _ string) { g3SymlinkSwapAside(t, fs, sub) })
		_, err = g3PubStaged(t, e3.orch, e3.org, e3.stage, e3.src, true)
		require.NoError(t, err)
		g3Gone(t, e3.base, e3.src, e3.part)
	}
	osfs, p := afero.NewOsFs(), filepath.Join(t.TempDir(), "m.mp4")
	wfWrite(t, osfs, p, "video")
	strong := captureArtifactSourceIdentity(osfs, p, g3Stat(t, osfs, p))
	if strong.hasDevIno {
		require.ErrorIs(t, (&artifactStage{fs: &weakIdentityProbeFs{osfs, p}}).revalidateAdmittedSource(p, strong), errArtifactSourceChanged)
		require.NoError(t, (&artifactStage{fs: &weakIdentityProbeFs{osfs, p + ".other"}}).revalidateAdmittedSource(p, strong))
	}
	mem := wfMemFS(t, map[string]string{"/w.mp4": "video"})
	require.NoError(t, (&artifactStage{fs: &weakIdentityProbeFs{mem, "/w.mp4"}}).revalidateAdmittedSource("/w.mp4", captureArtifactSourceIdentity(mem, "/w.mp4", g3Stat(t, mem, "/w.mp4"))))
	for _, move := range []bool{true, false} {
		e := g3SetupIDStage(t, map[bool]string{true: "pre-m", false: "pre-c"}[move], move, func(fs afero.Fs, _, sub, _ string) { require.NoError(t, fs.Remove(sub)) })
		wfWrite(t, e.base, e.sub, "late subtitle")
		g3SwapReplace(t, e.base, e.sub, []byte("swap payload"), g3Stat(t, e.base, e.sub))
		state, err := g3PubStaged(t, e.orch, e.org, e.stage, e.src, move)
		require.True(t, err == nil && state.organizeResult.Subtitles[0].Skipped)
		g3Eq(t, e.base, e.sub, "swap payload")
	}
}
