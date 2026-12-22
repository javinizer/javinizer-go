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

func TestSubtitleHandler_FindSubtitles(t *testing.T) {
	cfg := &Config{
		SubtitleExtensions: []string{".srt", ".ass", ".ssa", ".smi", ".vtt"},
	}

	handler := newSubtitleHandler(afero.NewOsFs(), cfg.SubtitleExtensions)

	tmpDir := t.TempDir()

	videoPath := filepath.Join(tmpDir, "IPX-535.mp4")
	if err := os.WriteFile(videoPath, []byte("fake video"), 0644); err != nil {
		t.Fatalf("Failed to create video file: %v", err)
	}

	videoFile := models.FileMatchInfo{
		Name:      "IPX-535.mp4",
		Path:      videoPath,
		Extension: ".mp4",
		Size:      1000,
	}

	subtitleFiles := []string{
		"IPX-535.srt",
		"IPX-535.eng.srt",
		"IPX-535.japanese.srt",
		"IPX-535.chi.ass",
		"ABCD-123.srt",
		"not-a-subtitle.txt",
	}

	for _, filename := range subtitleFiles {
		path := filepath.Join(tmpDir, filename)
		if err := os.WriteFile(path, []byte("fake subtitle"), 0644); err != nil {
			t.Fatalf("Failed to create subtitle file %s: %v", filename, err)
		}
	}

	matches := handler.FindSubtitles(videoFile)

	if len(matches) != 4 {
		t.Errorf("Expected 4 subtitle matches, got %d", len(matches))
		for _, match := range matches {
			t.Logf("Found: %s (language: %s)", match.OriginalPath, match.Language)
		}
	}

	languages := make(map[string]string)
	for _, match := range matches {
		filename := filepath.Base(match.OriginalPath)
		languages[filename] = match.Language
	}

	expectedLanguages := map[string]string{
		"IPX-535.srt":          "",
		"IPX-535.eng.srt":      "english",
		"IPX-535.japanese.srt": "japanese",
		"IPX-535.chi.ass":      "chinese",
	}

	for filename, expectedLang := range expectedLanguages {
		if actualLang, exists := languages[filename]; !exists {
			t.Errorf("Expected subtitle file %s not found", filename)
		} else if actualLang != expectedLang {
			t.Errorf("Expected language %s for %s, got %s", expectedLang, filename, actualLang)
		}
	}
}

func TestSubtitleHandler_FindSubtitles_NonexistentDirectory(t *testing.T) {
	cfg := &Config{
		SubtitleExtensions: []string{".srt"},
	}
	handler := newSubtitleHandler(afero.NewOsFs(), cfg.SubtitleExtensions)

	videoFile := models.FileMatchInfo{
		Path:      "/nonexistent/path/video.mp4",
		Name:      "video.mp4",
		Extension: ".mp4",
	}

	matches := handler.FindSubtitles(videoFile)
	if len(matches) != 0 {
		t.Errorf("Expected 0 matches for nonexistent directory, got %d", len(matches))
	}
}

func TestOrganize_UsesHandleSubtitlesForCopyPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		MoveSubtitles:      true,
		SubtitleExtensions: []string{".srt"},
		FolderFormat:       "<ID>",
		FileFormat:         "<ID>",
		RenameFile:         true,
		OperationMode:      operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)

	_ = fs.MkdirAll("/source", 0777)
	_ = afero.WriteFile(fs, "/source/ABC-123.mp4", []byte("video"), 0644)
	_ = afero.WriteFile(fs, "/source/ABC-123.srt", []byte("subtitle"), 0644)

	match := models.FileMatchInfo{
		MovieID: "ABC-123",
		Path:    "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4",
	}

	result, err := org.Organize(context.Background(), OrganizeCmd{
		Match:     match,
		Movie:     &models.Movie{ID: "ABC-123"},
		DestDir:   "/dest",
		MoveFiles: false,
		LinkMode:  LinkModeNone,
	})
	require.NoError(t, err)
	assert.True(t, result.Moved)
	require.Len(t, result.Subtitles, 1, "Copy path via Organize should copy subtitles via handleSubtitles")
	assert.True(t, result.Subtitles[0].Copied, "Subtitle via copy entry point records Copied (#224 E mode distinction)")
	assert.False(t, result.Subtitles[0].Moved, "Copied subtitles are not moves")
}

func TestHandleSubtitles_DuplicateBlockedAfterWinnerRefusal(t *testing.T) {
	lanes := map[string]subtitleInstall{
		"move": subtitleMoveInstall,
		"copy": subtitleCopyInstall,
	}
	for name, lane := range lanes {
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			org := NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)
			srcDir := filepath.Join("/", "source")
			srcFirst := filepath.Join(srcDir, "ABC-123.en.srt")
			srcSecond := filepath.Join(srcDir, "ABC-123.eng.srt")
			destDir := filepath.Join("/", "dest", "ABC-123")
			dest := filepath.Join(destDir, "ABC-123.eng.srt")
			require.NoError(t, fs.MkdirAll(srcDir, 0o777))
			require.NoError(t, afero.WriteFile(fs, srcFirst, []byte("first english"), 0o644))
			require.NoError(t, afero.WriteFile(fs, srcSecond, []byte("second english"), 0o644))
			require.NoError(t, fs.MkdirAll(destDir, 0o777))

			plan := verifiedSubtitleTestPlan()
			plan.BindVerifiedSubtitleSources(map[string]fsutil.VerifiedSourceProof{
				filepath.Clean(srcFirst):  refusingSubtitleProof,
				filepath.Clean(srcSecond): acceptingSubtitleProof,
			})
			result := &OrganizeResult{}
			org.handleSubtitles(plan, result, lane)

			require.Len(t, result.Subtitles, 2)
			winner := result.Subtitles[0]
			require.Equal(t, srcFirst, winner.OriginalPath)
			require.Error(t, winner.Error)
			assert.True(t, errors.Is(winner.Error, errAdmissionProofRefused), "the proof error rides: %v", winner.Error)
			assert.True(t, errors.Is(winner.Error, fsutil.ErrTakeAsideForeign), "typed admission refusal: %v", winner.Error)
			assert.False(t, winner.Moved || winner.Copied || winner.Skipped, "a refusal is none of the consumption classes")

			dup := result.Subtitles[1]
			require.Equal(t, srcSecond, dup.OriginalPath)
			assert.True(t, dup.Skipped, "strict first-wins blocks the duplicate once the winner attempted the endpoint")
			assert.NoError(t, dup.Error)
			assert.False(t, dup.Moved || dup.Copied, "the duplicate NEVER installs after the winner failed before publishing")

			exists, err := afero.Exists(fs, dest)
			require.NoError(t, err)
			assert.False(t, exists, "the still-vacant endpoint stays vacant — no unjournaled install can become the winner")
			for path, want := range map[string]string{srcFirst: "first english", srcSecond: "second english"} {
				got, readErr := afero.ReadFile(fs, path)
				require.NoError(t, readErr)
				assert.Equal(t, want, string(got), "source retained byte-intact: %s", path)
			}
		})
	}
}

func TestSubtitleInstallRunVerifiedTwinArm(t *testing.T) {
	sentinel := errors.New("verified-twin-sentinel")
	calls := 0
	inst := subtitleInstall{
		op: func(afero.Fs, string, string) error {
			t.Fatal("unbound lane must not run for a proof-bound source")
			return nil
		},
		verified: func(fs afero.Fs, source, dest string, proof fsutil.VerifiedSourceProof) error {
			calls++
			assert.Equal(t, "/source.srt", source)
			assert.Equal(t, "/dest.srt", dest)
			require.NotNil(t, proof)
			return sentinel
		},
	}
	proof := fsutil.VerifiedSourceProof(func(string, os.FileInfo) error { return nil })
	gotID, err := inst.run(afero.NewMemMapFs(), "/source.srt", "/dest.srt", proof)
	assert.Equal(t, 1, calls)
	assert.Nil(t, gotID, "the legacy verified twin produces no publish identity")
	assert.ErrorIs(t, err, sentinel)
}

func TestPlanSubtitleMovesEnumeratesWithoutMutating(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "ABC-123.mkv")
	sub := filepath.Join(dir, "ABC-123.srt")
	require.NoError(t, os.WriteFile(src, []byte("video"), 0o600))
	require.NoError(t, os.WriteFile(sub, []byte("subtitle"), 0o600))
	org := NewOrganizer(afero.NewOsFs(), &Config{
		FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
		OperationMode: operationmode.OperationModeOrganize,
		MoveSubtitles: true, SubtitleExtensions: []string{".srt"},
	}, nil, nil)
	dest := filepath.Join(dir, "out")
	plan, planErr := org.PlanOrganize(context.Background(), OrganizeCmd{
		Match: models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: "ABC-123.mkv", Extension: ".mkv"},
		Movie: &models.Movie{ID: "ABC-123"}, DestDir: dest, MoveFiles: true, LinkMode: LinkModeNone,
	})
	require.NoError(t, planErr)

	moves := org.PlanSubtitleMoves(plan)
	require.Len(t, moves, 1)
	assert.Equal(t, sub, moves[0].OriginalPath)
	assert.Equal(t, filepath.Join(dest, "ABC-123", "ABC-123.srt"), moves[0].NewPath)
	assert.False(t, moves[0].Moved || moves[0].Copied, "planned entries carry no installation outcome")
	require.FileExists(t, sub, "probe never mutates the source")
	assert.Nil(t, org.PlanSubtitleMoves(nil))
}

func probeAdmittedFixture(t *testing.T) (*Organizer, string, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "ABC-123.mkv")
	sub := filepath.Join(dir, "ABC-123.srt")
	require.NoError(t, os.WriteFile(src, []byte("video"), 0o600))
	require.NoError(t, os.WriteFile(sub, []byte("subtitle"), 0o600))
	org := NewOrganizer(afero.NewOsFs(), &Config{
		FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
		OperationMode: operationmode.OperationModeOrganize,
		MoveSubtitles: true, SubtitleExtensions: []string{".srt"},
	}, nil, nil)
	dest := filepath.Join(dir, "out")
	return org, src, sub, dest, dir
}

func probeAdmittedPlan(t *testing.T, org *Organizer, src, dest string, move bool) *OrganizePlan {
	t.Helper()
	plan, err := org.PlanOrganize(context.Background(), OrganizeCmd{
		Match: models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: "ABC-123.mkv", Extension: ".mkv"},
		Movie: &models.Movie{ID: "ABC-123"}, DestDir: dest, MoveFiles: move, LinkMode: LinkModeNone,
	})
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

func TestSecondProbeKeepsFrozenEnumeration(t *testing.T) {
	org, src, sub, dest, dir := probeAdmittedFixture(t)
	plan := probeAdmittedPlan(t, org, src, dest, true)
	require.Len(t, org.PlanSubtitleMoves(plan), 1)

	late := filepath.Join(dir, "ABC-123.jpn.srt")
	require.NoError(t, os.WriteFile(late, []byte("late subtitle"), 0o600))
	moves := org.PlanSubtitleMoves(plan)
	require.Len(t, moves, 1, "the freeze survives a re-probe")
	assert.Equal(t, sub, moves[0].OriginalPath)

	result, err := org.ExecuteOrganizePlan(plan, true, LinkModeNone)
	require.NoError(t, err)
	frozen := subtitleResultFor(result, late)
	require.NotNil(t, frozen)
	assert.True(t, frozen.Skipped)
	require.FileExists(t, late)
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
		if admStrong && (!strong || dev != admDev || ino != admIno) {
			return fmt.Errorf("%s names a different object", path)
		}
		if info.Size() != admitted.Size() || !info.ModTime().Equal(admitted.ModTime()) {
			return fmt.Errorf("%s names a different object", path)
		}
		return nil
	}
}

func verifiedDispatchPlan(t *testing.T, org *Organizer, src, dest string, move bool, proof fsutil.VerifiedSourceProof) *OrganizePlan {
	t.Helper()
	plan := probeAdmittedPlan(t, org, src, dest, move)
	plan.BindVerifiedSource(proof)
	return plan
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
			plan := verifiedDispatchPlan(t, org, src, dest, move, proof)
			result, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.Error(t, err)
			require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
			require.NotNil(t, result)
			assert.False(t, result.Moved, "a refused publish never reports a clean move")
			target := filepath.Join(dest, "ABC-123", "ABC-123.mkv")
			require.NoFileExists(t, target, "nothing lands at the destination on refusal")
			got, rerr := os.ReadFile(src)
			require.NoError(t, rerr)
			assert.Equal(t, "replacement payload", string(got), "the foreign replacement is restored/retained byte-intact")
		})
	}
}

func TestProbeSkipsNonRegularSubtitleSource(t *testing.T) {
	for _, move := range []bool{true, false} {
		t.Run(map[bool]string{false: "copy", true: "move"}[move], func(t *testing.T) {
			org, src, sub, dest, dir := probeAdmittedFixture(t)
			aside := filepath.Join(dir, "detached-subtitle.srt")
			require.NoError(t, os.Rename(sub, aside))
			if err := os.Symlink(aside, sub); err != nil {
				t.Skipf("symlinks unsupported: %v", err)
			}

			plan := probeAdmittedPlan(t, org, src, dest, move)
			assert.Empty(t, org.PlanSubtitleMoves(plan), "the probe never returns a non-regular subtitle source")

			result, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.NoError(t, err)
			frozen := subtitleResultFor(result, sub)
			require.NotNil(t, frozen, "execute's rescan still enumerates the path…")
			assert.True(t, frozen.Skipped, "…but the frozen admission set refuses it as a skip")
			assert.False(t, frozen.Moved || frozen.Copied, "no install the probe never admitted")

			linkInfo, lerr := os.Lstat(sub)
			require.NoError(t, lerr)
			assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "the link object stays at the source, never moved or copied")
			require.NoFileExists(t, filepath.Join(dest, "ABC-123", "ABC-123.srt"), "nothing lands in the library under the subtitle name")
			got, rerr := os.ReadFile(aside)
			require.NoError(t, rerr)
			assert.Equal(t, "subtitle", string(got), "the link target's bytes are untouched")
			require.FileExists(t, result.NewPath, "the video leg is unaffected")
			_, statErr := os.Stat(src)
			assert.Equal(t, move, os.IsNotExist(statErr), "move consumes, copy retains the video source")
		})
	}
}

func TestProbeAdmissionSetExcludesPreProbeWindowSubtitle(t *testing.T) {
	for _, move := range []bool{true, false} {
		t.Run(map[bool]string{false: "copy", true: "move"}[move], func(t *testing.T) {
			org, src, sub, dest, dir := probeAdmittedFixture(t)
			plan := probeAdmittedPlan(t, org, src, dest, move)
			plan.BindSubtitleAdmissionSet([]string{sub})

			late := filepath.Join(dir, "ABC-123.jpn.srt")
			require.NoError(t, os.WriteFile(late, []byte("late subtitle"), 0o600))

			moves := org.PlanSubtitleMoves(plan)
			require.Len(t, moves, 1, "the pre-probe-window latecomer never enters the journal enumeration")
			assert.Equal(t, sub, moves[0].OriginalPath)

			aside := filepath.Join(dir, "swap-aside.srt")
			replacement := filepath.Join(dir, "replacement.srt")
			require.NoError(t, os.Rename(late, aside))
			require.NoError(t, os.WriteFile(replacement, []byte("swap payload"), 0o600))
			require.NoError(t, os.Rename(replacement, late))
			require.NoError(t, os.Remove(aside))

			result, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.NoError(t, err)
			require.Len(t, result.Subtitles, 2, "execute's rescan sees both sources; the gate classifies the latecomer")

			admitted := subtitleResultFor(result, sub)
			require.NotNil(t, admitted)
			assert.True(t, admitted.Moved || admitted.Copied, "the admitted subtitle still installs")
			assert.False(t, admitted.Skipped)

			frozen := subtitleResultFor(result, late)
			require.NotNil(t, frozen)
			assert.True(t, frozen.Skipped, "the un-admitted latecomer is refused as a skip")
			assert.False(t, frozen.Moved || frozen.Copied, "no install the admission never covered")

			targetStem := filepath.Join(dest, "ABC-123", "ABC-123")
			got, readErr := os.ReadFile(targetStem + ".srt")
			require.NoError(t, readErr)
			assert.Equal(t, "subtitle", string(got), "the admitted endpoint installed")
			require.NoFileExists(t, targetStem+".jpn.srt", "the swap payload never reaches the library")
			got, readErr = os.ReadFile(late)
			require.NoError(t, readErr)
			assert.Equal(t, "swap payload", string(got), "the latecomer's bytes stay put, never consumed")
			require.FileExists(t, result.NewPath, "the video leg is unaffected")
			_, statErr := os.Stat(src)
			assert.Equal(t, move, os.IsNotExist(statErr), "move consumes, copy retains the video source")
		})
	}
}

func TestOrganizePlanBindSubtitleAdmissionSetSetterSemantics(t *testing.T) {
	plan := &OrganizePlan{}
	plan.BindSubtitleAdmissionSet(nil)
	assert.Nil(t, plan.subtitleAdmissionSet, "a nil bind leaves the plan unbound")

	admittedA := filepath.Join("/", "a.srt")
	plan.BindSubtitleAdmissionSet([]string{admittedA})
	require.Len(t, plan.subtitleAdmissionSet, 1)
	assert.True(t, plan.subtitleAdmissionSet[admittedA], "the bound key is the host-cleaned source path")

	admittedB := filepath.Join("/", "b.srt")
	plan.BindSubtitleAdmissionSet([]string{admittedB})
	require.Len(t, plan.subtitleAdmissionSet, 1, "setter semantics mirror the proof bindings — a rebind REPLACES")
	assert.True(t, plan.subtitleAdmissionSet[admittedB])

	plan.BindSubtitleAdmissionSet([]string{})
	require.NotNil(t, plan.subtitleAdmissionSet, "an empty slice stays bound: nothing was admitted at preparation")
	assert.Empty(t, plan.subtitleAdmissionSet)
}

func TestProbeOmittedEndpointRefusesVacatedInstall(t *testing.T) {
	for _, move := range []bool{true, false} {
		t.Run(map[bool]string{false: "copy", true: "move"}[move], func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "ABC-123.mkv")
			sub := filepath.Join(dir, "ABC-123.srt")
			require.NoError(t, os.WriteFile(src, []byte("video"), 0o600))
			require.NoError(t, os.WriteFile(sub, []byte("subtitle"), 0o600))
			org := NewOrganizer(afero.NewOsFs(), &Config{
				FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
				OperationMode: operationmode.OperationModeOrganize,
				MoveSubtitles: true, SubtitleExtensions: []string{".srt"},
			}, nil, nil)
			dest := filepath.Join(dir, "out")
			subTarget := filepath.Join(dest, "ABC-123", "ABC-123.srt")
			require.NoError(t, os.MkdirAll(filepath.Dir(subTarget), 0o755))
			require.NoError(t, os.WriteFile(subTarget, []byte("foreign"), 0o644))

			plan, planErr := org.PlanOrganize(context.Background(), OrganizeCmd{
				Match: models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: "ABC-123.mkv", Extension: ".mkv"},
				Movie: &models.Movie{ID: "ABC-123"}, DestDir: dest, MoveFiles: move, LinkMode: LinkModeNone,
			})
			require.NoError(t, planErr)
			assert.Empty(t, org.PlanSubtitleMoves(plan), "occupied endpoint omitted from the intent plan")

			require.NoError(t, os.Remove(subTarget), "the occupant vacates before execution")
			result, err := org.ExecuteOrganizePlan(plan, move, LinkModeNone)
			require.NoError(t, err)
			require.Len(t, result.Subtitles, 1)
			sr := result.Subtitles[0]
			assert.True(t, sr.Skipped, "the probe-omitted endpoint refuses the vacated slot")
			assert.False(t, sr.Moved || sr.Copied, "no install the journal never armed")
			require.NoFileExists(t, subTarget, "nothing lands at the unjournaled endpoint")
			require.FileExists(t, sub, "the refused install never consumes the source")
			require.FileExists(t, result.NewPath, "the video leg is unaffected by the subtitle gate")
		})
	}
}

type nonLstaterFs struct{ afero.Fs }

func TestProbeSubtitleSourceRegularLookupFailureKeepsEntry(t *testing.T) {
	mem := afero.NewMemMapFs()
	assert.True(t, probeSubtitleSourceRegular(mem, "/does-not-exist.srt"),
		"lstat+stat lookup failure keeps the entry (advisory probe)")
	assert.True(t, probeSubtitleSourceRegular(nonLstaterFs{Fs: mem}, "/does-not-exist.srt"),
		"stat lookup failure on a non-Lstater fs keeps the entry")
}

func TestSubtitleSourceSelectionPolicy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enabled    bool
		extensions []string
		want       []string
	}{
		{name: "disabled", extensions: []string{".srt"}},
		{name: "empty extensions", enabled: true},
		{name: "excluded extension", enabled: true, extensions: []string{".ass"}},
		{name: "case insensitive and language suffix", enabled: true, extensions: []string{".SRT"}, want: []string{"ABC-123.srt", "abc-123.en.SRT"}},
		{name: "custom extension", enabled: true, extensions: []string{".ttml"}, want: []string{"ABC-123.ttml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			sourceDir := filepath.Join(t.TempDir(), "source")
			require.NoError(t, fs.MkdirAll(sourceDir, 0o755))
			for _, name := range []string{"ABC-123.mp4", "ABC-123.srt", "abc-123.en.SRT", "ABC-123.ttml", "ABC-1234.srt", "other.srt"} {
				require.NoError(t, afero.WriteFile(fs, filepath.Join(sourceDir, name), []byte(name), 0o644))
			}
			require.NoError(t, fs.MkdirAll(filepath.Join(sourceDir, "ABC-123.dir.srt"), 0o755))
			org := NewOrganizer(fs, &Config{MoveSubtitles: tc.enabled, SubtitleExtensions: tc.extensions}, nil, nil)
			match := models.FileMatchInfo{Path: filepath.Join(sourceDir, "ABC-123.mp4"), Name: "ABC-123.mp4", Extension: ".mp4"}
			want := make([]string, 0, len(tc.want))
			for _, name := range tc.want {
				want = append(want, filepath.Join(sourceDir, name))
			}
			assert.ElementsMatch(t, want, org.SubtitleSourcePaths(match))
			plan := &OrganizePlan{Match: match, SourcePath: match.Path, TargetDir: filepath.Join(sourceDir, "destination"), TargetFile: "movie.mp4"}
			moves := org.PlanSubtitleMoves(plan)
			got := make([]string, 0, len(moves))
			for _, move := range moves {
				got = append(got, move.OriginalPath)
			}
			assert.ElementsMatch(t, want, got, "admission and publication use the same configured selection")
			result, err := org.execute(plan)
			require.NoError(t, err)
			assert.Len(t, result.Subtitles, len(want), "no-op planning also respects the subtitle policy")
			for _, path := range want {
				body, err := afero.ReadFile(fs, path)
				require.NoError(t, err)
				assert.Equal(t, filepath.Base(path), string(body), "selection must not change source files")
			}
		})
	}
}

var errAdmissionProofRefused = errors.New("admission proof refused the object")

func refusingSubtitleProof(string, os.FileInfo) error { return errAdmissionProofRefused }

func acceptingSubtitleProof(string, os.FileInfo) error { return nil }

func verifiedSubtitleTestPlan() *OrganizePlan {
	return &OrganizePlan{
		Match:      models.FileMatchInfo{MovieID: "ABC-123", Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"},
		TargetDir:  "/dest/ABC-123",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
	}
}

func TestHandleSubtitles_BoundProofRefusalPreventsByNameConsumption(t *testing.T) {
	lanes := map[string]subtitleInstall{
		"move": subtitleMoveInstall,
		"copy": subtitleCopyInstall,
	}
	for name, lane := range lanes {
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			org := NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)
			source := "/source/ABC-123.srt"
			dest := "/dest/ABC-123/ABC-123.srt"
			require.NoError(t, fs.MkdirAll("/source", 0o777))
			require.NoError(t, afero.WriteFile(fs, source, []byte("admitted subtitle"), 0o644))
			require.NoError(t, fs.MkdirAll("/dest/ABC-123", 0o777))

			plan := verifiedSubtitleTestPlan()
			plan.BindVerifiedSubtitleSources(map[string]fsutil.VerifiedSourceProof{filepath.Clean(source): refusingSubtitleProof})
			result := &OrganizeResult{}
			org.handleSubtitles(plan, result, lane)

			require.Len(t, result.Subtitles, 1)
			seat := result.Subtitles[0]
			require.Error(t, seat.Error)
			assert.True(t, errors.Is(seat.Error, errAdmissionProofRefused), "the proof error rides: %v", seat.Error)
			assert.True(t, errors.Is(seat.Error, fsutil.ErrTakeAsideForeign), "typed admission refusal: %v", seat.Error)
			assert.False(t, seat.Moved || seat.Copied || seat.Skipped, "a refusal is none of the consumption classes")
			exists, err := afero.Exists(fs, dest)
			require.NoError(t, err)
			assert.False(t, exists, "nothing published under a refused proof")
			got, err := afero.ReadFile(fs, source)
			require.NoError(t, err)
			assert.Equal(t, "admitted subtitle", string(got), "the object rides back / is never consumed")

			legacy := verifiedSubtitleTestPlan()
			legacyResult := &OrganizeResult{}
			org.handleSubtitles(legacy, legacyResult, lane)
			require.Len(t, legacyResult.Subtitles, 1)
			require.NoError(t, legacyResult.Subtitles[0].Error)
			got, err = afero.ReadFile(fs, dest)
			require.NoError(t, err, "the unbound by-name lane consumes the same object")
			assert.Equal(t, "admitted subtitle", string(got))
			if lane.copied {
				assert.True(t, legacyResult.Subtitles[0].Copied)
				exists, err = afero.Exists(fs, source)
				require.NoError(t, err)
				assert.True(t, exists, "copy retains the source")
			} else {
				assert.True(t, legacyResult.Subtitles[0].Moved)
			}
		})
	}
}

func TestHandleSubtitles_BoundProofAcceptanceDeliversAdmittedBytes(t *testing.T) {
	lanes := map[string]subtitleInstall{
		"move": subtitleMoveInstall,
		"copy": subtitleCopyInstall,
	}
	for name, lane := range lanes {
		t.Run(name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			org := NewOrganizer(fs, &Config{MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, nil, nil)
			source := "/source/ABC-123.srt"
			dest := "/dest/ABC-123/ABC-123.srt"
			require.NoError(t, fs.MkdirAll("/source", 0o777))
			require.NoError(t, afero.WriteFile(fs, source, []byte("admitted subtitle"), 0o644))
			require.NoError(t, fs.MkdirAll("/dest/ABC-123", 0o777))

			plan := verifiedSubtitleTestPlan()
			plan.BindVerifiedSubtitleSources(map[string]fsutil.VerifiedSourceProof{filepath.Clean(source): acceptingSubtitleProof})
			result := &OrganizeResult{}
			org.handleSubtitles(plan, result, lane)

			require.Len(t, result.Subtitles, 1)
			require.NoError(t, result.Subtitles[0].Error)
			got, err := afero.ReadFile(fs, dest)
			require.NoError(t, err)
			assert.Equal(t, "admitted subtitle", string(got))
			if lane.copied {
				assert.True(t, result.Subtitles[0].Copied)
				exists, statErr := afero.Exists(fs, source)
				require.NoError(t, statErr)
				assert.True(t, exists, "copy retains the source")
			} else {
				assert.True(t, result.Subtitles[0].Moved)
				exists, statErr := afero.Exists(fs, source)
				require.NoError(t, statErr)
				assert.False(t, exists, "move consumes the source")
			}
		})
	}
}

func TestSubtitleMoveInstallReturnsBoundIdentity(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "movie.en.srt")
	dst := filepath.Join(dir, "library", "movie.en.srt")
	require.NoError(t, afero.WriteFile(fs, src, []byte("subtitle"), 0o640))

	identity, err := subtitleMoveInstall.run(fs, src, dst, acceptingSubtitleProof)
	require.NoError(t, err)
	require.NotNil(t, identity)
	info, statErr := os.Lstat(dst)
	require.NoError(t, statErr)
	observed, oerr := fsutil.ObserveVerifiedInstall(fs, dst, identity)
	require.NoError(t, oerr)
	require.NotNil(t, observed, "the moved subtitle proves back to the destination's current entry")
	obsInfo, obsErr := os.Lstat(dst)
	require.NoError(t, obsErr)
	assert.Equal(t, info.Size(), obsInfo.Size())
	assert.Equal(t, info.ModTime(), obsInfo.ModTime())
}
