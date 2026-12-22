package organizer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errAdmissionProofRefused = errors.New("admission proof refused the object")

func refusingSubtitleProof(string, os.FileInfo) error  { return errAdmissionProofRefused }
func acceptingSubtitleProof(string, os.FileInfo) error { return nil }

func verifiedSubtitleTestPlan() *OrganizePlan {
	return &OrganizePlan{
		Match:      models.FileMatchInfo{MovieID: "ABC-123", Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"},
		TargetDir:  "/dest/ABC-123",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
	}
}

func probeAdmittedFixture(t *testing.T) (*Organizer, string, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	src, sub := filepath.Join(dir, "ABC-123.mkv"), filepath.Join(dir, "ABC-123.srt")
	seedOS(t, map[string]string{src: "video", sub: "subtitle"})
	org := NewOrganizer(afero.NewOsFs(), &Config{
		FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
		OperationMode: operationmode.OperationModeOrganize,
		MoveSubtitles: true, SubtitleExtensions: []string{".srt"},
	}, nil, nil)
	return org, src, sub, filepath.Join(dir, "out"), dir
}

func probeAdmittedPlan(t *testing.T, org *Organizer, src, dest string, move bool) *OrganizePlan {
	t.Helper()
	plan, err := org.PlanOrganize(context.Background(), newCmd("ABC-123", src, dest, move))
	require.NoError(t, err)
	return plan
}

func subtitleResultFor(result *OrganizeResult, original string) *SubtitleResult {
	for i := range result.Subtitles {
		if filepath.Clean(result.Subtitles[i].OriginalPath) == filepath.Clean(original) {
			return &result.Subtitles[i]
		}
	}
	return nil
}

func TestSubtitleHandler_FindSubtitles(t *testing.T) {
	handler := newSubtitleHandler(afero.NewOsFs(), []string{".srt", ".ass", ".ssa", ".smi", ".vtt"})
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "IPX-535.mp4")
	files := map[string]string{videoPath: "fake video"}
	for _, f := range []string{"IPX-535.srt", "IPX-535.eng.srt", "IPX-535.japanese.srt", "IPX-535.chi.ass", "ABCD-123.srt", "not-a-subtitle.txt"} {
		files[filepath.Join(dir, f)] = "fake subtitle"
	}
	seedOS(t, files)

	matches := handler.FindSubtitles(models.FileMatchInfo{Name: "IPX-535.mp4", Path: videoPath, Extension: ".mp4", Size: 1000})
	got := make(map[string]string, len(matches))
	for _, m := range matches {
		got[filepath.Base(m.OriginalPath)] = m.Language
	}
	assert.Equal(t, map[string]string{
		"IPX-535.srt": "", "IPX-535.eng.srt": "english",
		"IPX-535.japanese.srt": "japanese", "IPX-535.chi.ass": "chinese",
	}, got)
	assert.Empty(t, handler.FindSubtitles(models.FileMatchInfo{Path: "/nonexistent/path/video.mp4", Name: "video.mp4", Extension: ".mp4"}))
}

func TestOrganize_UsesHandleSubtitlesForCopyPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedMem(t, fs, map[string]string{"/source/ABC-123.mp4": "video", "/source/ABC-123.srt": "subtitle"})
	org := NewOrganizer(fs, &Config{
		MoveSubtitles: true, SubtitleExtensions: []string{".srt"},
		FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
	res, err := org.Organize(context.Background(), newCmd("ABC-123", "/source/ABC-123.mp4", "/dest", false))
	require.NoError(t, err)
	assert.True(t, res.Moved)
	require.Len(t, res.Subtitles, 1)
	assert.True(t, res.Subtitles[0].Copied)
	assert.False(t, res.Subtitles[0].Moved)
}

func TestHandleSubtitles_DuplicateBlockedAfterWinnerRefusal(t *testing.T) {
	for name, lane := range map[string]subtitleInstall{"move": subtitleMoveInstall, "copy": subtitleCopyInstall} {
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			srcFirst, srcSecond := filepath.Join("/", "source", "ABC-123.en.srt"), filepath.Join("/", "source", "ABC-123.eng.srt")
			dest := filepath.Join("/", "dest", "ABC-123", "ABC-123.eng.srt")
			seedMem(t, fs, map[string]string{srcFirst: "first english", srcSecond: "second english"})
			require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o777))

			plan := verifiedSubtitleTestPlan()
			plan.BindVerifiedSubtitleSources(map[string]fsutil.VerifiedSourceProof{
				filepath.Clean(srcFirst):  refusingSubtitleProof,
				filepath.Clean(srcSecond): acceptingSubtitleProof,
			})
			res := &OrganizeResult{}
			NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil).handleSubtitles(plan, res, lane)

			require.Len(t, res.Subtitles, 2)
			winner, dup := res.Subtitles[0], res.Subtitles[1]
			require.Equal(t, srcFirst, winner.OriginalPath)
			require.ErrorIs(t, winner.Error, errAdmissionProofRefused)
			require.ErrorIs(t, winner.Error, fsutil.ErrTakeAsideForeign)
			assert.False(t, winner.Moved || winner.Copied || winner.Skipped)
			require.Equal(t, srcSecond, dup.OriginalPath)
			assert.True(t, dup.Skipped)
			assert.NoError(t, dup.Error)
			assert.False(t, dup.Moved || dup.Copied)
			assertExists(t, fs, dest, false)
			assertFileContent(t, fs, srcFirst, "first english")
			assertFileContent(t, fs, srcSecond, "second english")
		})
	}
}

func TestSubtitleInstallRunVerifiedTwinArm(t *testing.T) {
	sentinel := errors.New("verified-twin-sentinel")
	calls := 0
	inst := subtitleInstall{
		op: func(afero.Fs, string, string) error { t.Fatal("unbound lane must not run"); return nil },
		verified: func(_ afero.Fs, src, dst string, proof fsutil.VerifiedSourceProof) error {
			calls++
			assert.Equal(t, "/source.srt", src)
			assert.Equal(t, "/dest.srt", dst)
			require.NotNil(t, proof)
			return sentinel
		},
	}
	gotID, err := inst.run(afero.NewMemMapFs(), "/source.srt", "/dest.srt", acceptingSubtitleProof)
	assert.Equal(t, 1, calls)
	assert.Nil(t, gotID)
	assert.ErrorIs(t, err, sentinel)
}

func TestPlanSubtitleMovesAndFreeze(t *testing.T) {
	t.Run("enumerates without mutating", func(t *testing.T) {
		org, src, sub, dest, _ := probeAdmittedFixture(t)
		plan := probeAdmittedPlan(t, org, src, dest, true)
		moves := org.PlanSubtitleMoves(plan)
		require.Len(t, moves, 1)
		assert.Equal(t, sub, moves[0].OriginalPath)
		assert.Equal(t, filepath.Join(dest, "ABC-123", "ABC-123.srt"), moves[0].NewPath)
		assert.False(t, moves[0].Moved || moves[0].Copied)
		require.FileExists(t, sub)
		assert.Nil(t, org.PlanSubtitleMoves(nil))
	})

	t.Run("second probe keeps frozen enumeration", func(t *testing.T) {
		org, src, sub, dest, dir := probeAdmittedFixture(t)
		plan := probeAdmittedPlan(t, org, src, dest, true)
		require.Len(t, org.PlanSubtitleMoves(plan), 1)
		late := filepath.Join(dir, "ABC-123.jpn.srt")
		require.NoError(t, os.WriteFile(late, []byte("late subtitle"), 0o600))
		moves := org.PlanSubtitleMoves(plan)
		require.Len(t, moves, 1)
		assert.Equal(t, sub, moves[0].OriginalPath)
		res, err := org.ExecuteOrganizePlan(plan, true, LinkModeNone)
		require.NoError(t, err)
		assert.True(t, subtitleResultFor(res, late).Skipped)
		require.FileExists(t, late)
	})
}

func admitSnapshotProof(t *testing.T, fs afero.Fs, path string) fsutil.VerifiedSourceProof {
	t.Helper()
	admitted, err := os.Lstat(path)
	require.NoError(t, err)
	admDev, admIno, admStrong := fsutil.BoundObjectIdentity(fs, path, admitted)
	return func(probed string, info os.FileInfo) error {
		if info == nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%s names a non-regular entry", path)
		}
		dev, ino, strong := fsutil.BoundObjectIdentity(fs, probed, info)
		if (admStrong && (!strong || dev != admDev || ino != admIno)) ||
			info.Size() != admitted.Size() || !info.ModTime().Equal(admitted.ModTime()) {
			return fmt.Errorf("%s names a different object", path)
		}
		return nil
	}
}

func TestVerifiedSourceProofDispatchRefusal(t *testing.T) {
	for _, move := range []bool{true, false} {
		t.Run(map[bool]string{false: "copy", true: "move"}[move], func(t *testing.T) {
			org, src, _, dest, dir := probeAdmittedFixture(t)
			proof := admitSnapshotProof(t, afero.NewOsFs(), src)
			aside := filepath.Join(dir, "swap.bin")
			require.NoError(t, os.WriteFile(aside, []byte("replacement payload"), 0o600))
			require.NoError(t, os.Remove(src))
			require.NoError(t, os.Rename(aside, src))
			plan := probeAdmittedPlan(t, org, src, dest, move)
			plan.BindVerifiedSource(proof)
			res, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
			require.NotNil(t, res)
			assert.False(t, res.Moved)
			require.NoFileExists(t, filepath.Join(dest, "ABC-123", "ABC-123.mkv"))
			assertFileContent(t, afero.NewOsFs(), src, "replacement payload")
		})
	}
}

func TestProbeSubtitleAdmissionGuards(t *testing.T) {
	for _, move := range []bool{true, false} {
		mode := map[bool]string{false: "copy", true: "move"}[move]

		t.Run("non-regular/"+mode, func(t *testing.T) {
			org, src, sub, dest, dir := probeAdmittedFixture(t)
			aside := filepath.Join(dir, "detached-subtitle.srt")
			require.NoError(t, os.Rename(sub, aside))
			if err := os.Symlink(aside, sub); err != nil {
				t.Skipf("symlinks unsupported: %v", err)
			}
			plan := probeAdmittedPlan(t, org, src, dest, move)
			assert.Empty(t, org.PlanSubtitleMoves(plan))
			res, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.NoError(t, err)
			frozen := subtitleResultFor(res, sub)
			require.NotNil(t, frozen)
			assert.True(t, frozen.Skipped)
			assert.False(t, frozen.Moved || frozen.Copied)
			assertSymlink(t, sub)
			require.NoFileExists(t, filepath.Join(dest, "ABC-123", "ABC-123.srt"))
			assertFileContent(t, afero.NewOsFs(), aside, "subtitle")
			require.FileExists(t, res.NewPath)
			assertExists(t, afero.NewOsFs(), src, !move)
		})

		t.Run("pre-probe-window/"+mode, func(t *testing.T) {
			org, src, sub, dest, dir := probeAdmittedFixture(t)
			plan := probeAdmittedPlan(t, org, src, dest, move)
			plan.BindSubtitleAdmissionSet([]string{sub})
			late := filepath.Join(dir, "ABC-123.jpn.srt")
			require.NoError(t, os.WriteFile(late, []byte("late subtitle"), 0o600))
			moves := org.PlanSubtitleMoves(plan)
			require.Len(t, moves, 1)
			assert.Equal(t, sub, moves[0].OriginalPath)
			require.NoError(t, os.WriteFile(late, []byte("swap payload"), 0o600))

			res, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.NoError(t, err)
			require.Len(t, res.Subtitles, 2)
			admitted, frozen := subtitleResultFor(res, sub), subtitleResultFor(res, late)
			assert.True(t, admitted.Moved || admitted.Copied)
			assert.False(t, admitted.Skipped)
			assert.True(t, frozen.Skipped)
			assert.False(t, frozen.Moved || frozen.Copied)
			targetStem := filepath.Join(dest, "ABC-123", "ABC-123")
			assertFileContent(t, afero.NewOsFs(), targetStem+".srt", "subtitle")
			require.NoFileExists(t, targetStem+".jpn.srt")
			assertFileContent(t, afero.NewOsFs(), late, "swap payload")
			require.FileExists(t, res.NewPath)
			assertExists(t, afero.NewOsFs(), src, !move)
		})

		t.Run("omitted-endpoint-vacated/"+mode, func(t *testing.T) {
			org, src, sub, dest, _ := probeAdmittedFixture(t)
			subTarget := filepath.Join(dest, "ABC-123", "ABC-123.srt")
			seedOS(t, map[string]string{subTarget: "foreign"})
			plan := probeAdmittedPlan(t, org, src, dest, move)
			assert.Empty(t, org.PlanSubtitleMoves(plan))
			require.NoError(t, os.Remove(subTarget))
			res, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.NoError(t, err)
			require.Len(t, res.Subtitles, 1)
			assert.True(t, res.Subtitles[0].Skipped)
			assert.False(t, res.Subtitles[0].Moved || res.Subtitles[0].Copied)
			require.NoFileExists(t, subTarget)
			require.FileExists(t, sub)
			require.FileExists(t, res.NewPath)
		})
	}
}

func TestOrganizePlanBindSubtitleAdmissionSetSetterSemantics(t *testing.T) {
	plan := &OrganizePlan{}
	plan.BindSubtitleAdmissionSet(nil)
	assert.Nil(t, plan.subtitleAdmissionSet)
	a, b := filepath.Join("/", "a.srt"), filepath.Join("/", "b.srt")
	plan.BindSubtitleAdmissionSet([]string{a})
	assert.Equal(t, map[string]bool{a: true}, plan.subtitleAdmissionSet)
	plan.BindSubtitleAdmissionSet([]string{b})
	assert.Equal(t, map[string]bool{b: true}, plan.subtitleAdmissionSet)
	plan.BindSubtitleAdmissionSet([]string{})
	require.NotNil(t, plan.subtitleAdmissionSet)
	assert.Empty(t, plan.subtitleAdmissionSet)
}

func TestProbeSubtitleSourceRegularLookupFailureKeepsEntry(t *testing.T) {
	mem := afero.NewMemMapFs()
	assert.True(t, probeSubtitleSourceRegular(mem, "/does-not-exist.srt"))
	assert.True(t, probeSubtitleSourceRegular(struct{ afero.Fs }{mem}, "/does-not-exist.srt"))
}

func TestSubtitleSourceSelectionPolicy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enabled    bool
		extensions []string
		want       []string
	}{
		{"disabled", false, []string{".srt"}, nil},
		{"empty extensions", true, nil, nil},
		{"excluded extension", true, []string{".ass"}, nil},
		{"case insensitive and language suffix", true, []string{".SRT"}, []string{"ABC-123.srt", "abc-123.en.SRT"}},
		{"custom extension", true, []string{".ttml"}, []string{"ABC-123.ttml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			sourceDir := filepath.Join(t.TempDir(), "source")
			files := map[string]string{}
			for _, n := range []string{"ABC-123.mp4", "ABC-123.srt", "abc-123.en.SRT", "ABC-123.ttml", "ABC-1234.srt", "other.srt"} {
				files[filepath.Join(sourceDir, n)] = n
			}
			seedMem(t, fs, files)
			require.NoError(t, fs.MkdirAll(filepath.Join(sourceDir, "ABC-123.dir.srt"), 0o755))
			org := NewOrganizer(fs, &Config{MoveSubtitles: tc.enabled, SubtitleExtensions: tc.extensions}, nil, nil)
			match := models.FileMatchInfo{Path: filepath.Join(sourceDir, "ABC-123.mp4"), Name: "ABC-123.mp4", Extension: ".mp4"}
			want := make([]string, len(tc.want))
			for i, n := range tc.want {
				want[i] = filepath.Join(sourceDir, n)
			}
			assert.ElementsMatch(t, want, org.SubtitleSourcePaths(match))
			plan := &OrganizePlan{Match: match, SourcePath: match.Path, TargetDir: filepath.Join(sourceDir, "destination"), TargetFile: "movie.mp4"}
			moves := org.PlanSubtitleMoves(plan)
			got := make([]string, len(moves))
			for i, m := range moves {
				got[i] = m.OriginalPath
			}
			assert.ElementsMatch(t, want, got)
			res, err := org.execute(plan)
			require.NoError(t, err)
			assert.Len(t, res.Subtitles, len(want))
			for _, p := range want {
				assertFileContent(t, fs, p, filepath.Base(p))
			}
		})
	}
}

func TestHandleSubtitles_BoundProof(t *testing.T) {
	for name, lane := range map[string]subtitleInstall{"move": subtitleMoveInstall, "copy": subtitleCopyInstall} {
		t.Run("refusal/"+name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			const src, dst = "/source/ABC-123.srt", "/dest/ABC-123/ABC-123.srt"
			seedMem(t, fs, map[string]string{src: "admitted subtitle"})
			require.NoError(t, fs.MkdirAll("/dest/ABC-123", 0o777))
			org := NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)

			plan := verifiedSubtitleTestPlan()
			plan.BindVerifiedSubtitleSources(map[string]fsutil.VerifiedSourceProof{filepath.Clean(src): refusingSubtitleProof})
			res := &OrganizeResult{}
			org.handleSubtitles(plan, res, lane)
			require.Len(t, res.Subtitles, 1)
			require.ErrorIs(t, res.Subtitles[0].Error, errAdmissionProofRefused)
			require.ErrorIs(t, res.Subtitles[0].Error, fsutil.ErrTakeAsideForeign)
			assert.False(t, res.Subtitles[0].Moved || res.Subtitles[0].Copied || res.Subtitles[0].Skipped)
			assertExists(t, fs, dst, false)
			assertFileContent(t, fs, src, "admitted subtitle")

			legacyRes := &OrganizeResult{}
			org.handleSubtitles(verifiedSubtitleTestPlan(), legacyRes, lane)
			require.Len(t, legacyRes.Subtitles, 1)
			require.NoError(t, legacyRes.Subtitles[0].Error)
			assertFileContent(t, fs, dst, "admitted subtitle")
			assert.Equal(t, lane.copied, legacyRes.Subtitles[0].Copied)
			assert.Equal(t, !lane.copied, legacyRes.Subtitles[0].Moved)
			if lane.copied {
				assertExists(t, fs, src, true)
			}
		})

		t.Run("acceptance/"+name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			const src, dst = "/source/ABC-123.srt", "/dest/ABC-123/ABC-123.srt"
			seedMem(t, fs, map[string]string{src: "admitted subtitle"})
			require.NoError(t, fs.MkdirAll("/dest/ABC-123", 0o777))
			plan := verifiedSubtitleTestPlan()
			plan.BindVerifiedSubtitleSources(map[string]fsutil.VerifiedSourceProof{filepath.Clean(src): acceptingSubtitleProof})
			res := &OrganizeResult{}
			NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil).handleSubtitles(plan, res, lane)
			require.Len(t, res.Subtitles, 1)
			require.NoError(t, res.Subtitles[0].Error)
			assertFileContent(t, fs, dst, "admitted subtitle")
			assert.Equal(t, lane.copied, res.Subtitles[0].Copied)
			assert.Equal(t, !lane.copied, res.Subtitles[0].Moved)
			assertExists(t, fs, src, lane.copied)
		})
	}
}

func TestSubtitleMoveInstallReturnsBoundIdentity(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "movie.en.srt"), filepath.Join(dir, "library", "movie.en.srt")
	require.NoError(t, afero.WriteFile(fs, src, []byte("subtitle"), 0o640))
	id, err := subtitleMoveInstall.run(fs, src, dst, acceptingSubtitleProof)
	require.NoError(t, err)
	require.NotNil(t, id)
	info, err := os.Lstat(dst)
	require.NoError(t, err)
	observed, err := fsutil.ObserveVerifiedInstall(fs, dst, id)
	require.NoError(t, err)
	require.NotNil(t, observed)
	obsInfo, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.Equal(t, info.Size(), obsInfo.Size())
	assert.Equal(t, info.ModTime(), obsInfo.ModTime())
}
