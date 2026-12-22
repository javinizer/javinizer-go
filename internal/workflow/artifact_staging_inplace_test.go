package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestArtifactInPlaceCopyStaysInsideFence(t *testing.T) {
	for _, rejectAfterPublish := range []bool{false, true} {
		name := "before-publish"
		if rejectAfterPublish {
			name = "after-publish"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			incoming := filepath.Join(root, "incoming")
			require.NoError(t, os.Mkdir(incoming, 0755))
			source := filepath.Join(incoming, "ABC-123 original.mkv")
			subtitle := filepath.Join(incoming, "ABC-123 original.en.srt")
			require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
			require.NoError(t, os.WriteFile(subtitle, []byte("subtitle"), 0644))
			movie := models.Movie{ID: "ABC-123", ContentID: "inplace-copy-rejected", RenderGeneration: 1}
			m, err := matcher.NewMatcher(&matcher.Config{})
			require.NoError(t, err)
			org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlace}, template.NewEngine(), m)
			orch := &applyOrchImpl{fs: fs, organizer: org}
			cmd := ApplyCmd{Movie: &movie, PublicationFence: &pr260FiniteAuthorityFence{authoritative: &movie, result: os.ErrPermission}, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}, DestPath: incoming, Organize: OrganizeOptions{MoveFiles: false}, OperationMode: operationmode.OperationModeInPlace}
			if rejectAfterPublish {
				cmd.PublicationFence = postPublishFence{movie: &movie, err: os.ErrPermission}
			}
			_, err = orch.Execute(t.Context(), cmd)
			require.ErrorIs(t, err, os.ErrPermission)
			for path, want := range map[string]string{source: "video", subtitle: "subtitle"} {
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, want, string(body))
			}
			target := filepath.Join(root, "renamed")
			if rejectAfterPublish {
				// Generic publication may leave its empty mkdir after rollback;
				// it must never leave copied video or subtitle bytes behind.
				entries, err := os.ReadDir(target)
				if !os.IsNotExist(err) {
					require.NoError(t, err)
					require.Empty(t, entries)
				}
			} else {
				require.NoDirExists(t, target, "the stage must remain private before publication")
			}
		})
	}
}

type stagedInPlaceCopyPlanner struct {
	*organizer.Organizer
	plan    *organizer.OrganizePlan
	err     error
	command organizer.OrganizeCmd
}

func (p *stagedInPlaceCopyPlanner) PlanOrganize(_ context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	p.command = cmd
	return p.plan, p.err
}

func TestArtifactInPlaceCopyPlanningRefusals(t *testing.T) {
	for _, kind := range []string{"missing-seam", "plan-error", "escaping-root", "conflict"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "input", "ABC-123.mkv")
			staged := filepath.Join(root, ".stage", "ABC-123.mkv")
			target := filepath.Join(root, "renamed")
			stage := &artifactStage{inPlace: true, sourcePath: source, original: ApplyCmd{Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source)}, DestPath: filepath.Dir(source)}}
			state := &applyPipelineState{artifact: stage}
			cmd := ApplyCmd{Match: models.FileMatchInfo{Path: staged}, DestPath: filepath.Dir(staged), OperationMode: operationmode.OperationModeInPlace}
			planner := &stagedInPlaceCopyPlanner{plan: &organizer.OrganizePlan{TargetDir: target}}
			orch := &applyOrchImpl{organizer: planner}
			want := ""
			switch kind {
			case "missing-seam":
				orch.organizer = nil
				want = "organize requires an organizer"
			case "plan-error":
				planner.err = errors.New("original plan refused")
				want = planner.err.Error()
			case "escaping-root":
				planner.plan.TargetDir = filepath.Join(root, "..", "outside")
				want = "escapes staging area"
			case "conflict":
				planner.plan.Conflicts = []organizer.PlanConflict{{Path: filepath.Join(target, "ABC-123.mkv")}}
				want = "destination conflict"
			}
			steps := &stepCompletion{}
			err := orch.stepOrganize(t.Context(), cmd, state, steps)
			require.ErrorContains(t, err, want)
			require.False(t, steps.Organized)
			require.Nil(t, state.organizeResult)
			if kind != "missing-seam" {
				require.Equal(t, source, planner.command.Match.Path)
				require.Equal(t, stage.original.DestPath, planner.command.DestDir)
				require.Equal(t, operationmode.OperationModeInPlace, planner.command.OperationMode)
			}
		})
	}
}

func TestArtifactInPlaceCopyForeignPrimary(t *testing.T) {
	env := setupCopyIntentE2E(t, "adversarial-inplace-primary")
	incoming := filepath.Dir(env.source)
	target := filepath.Join(incoming, env.movie.ID+".mp4")
	require.NoError(t, os.WriteFile(target, []byte("foreign primary must survive"), 0644))
	env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
	cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	_, applyErr := env.orch.Execute(t.Context(), cmd)
	require.ErrorContains(t, applyErr, "destination conflict")
	b, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "foreign primary must survive", string(b))
	require.FileExists(t, env.source)
}

func TestArtifactInPlaceCopyPathBudgetWithSubtitles(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		t.Run(string(mode), func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			incoming := filepath.Join(root, "incoming")
			require.NoError(t, os.Mkdir(incoming, 0755))
			source := filepath.Join(incoming, "ABC-123 original.mkv")
			require.NoError(t, os.WriteFile(source, []byte("video"), 0644))
			require.NoError(t, os.WriteFile(filepath.Join(incoming, "ABC-123 original.en.srt"), []byte("subtitle"), 0644))
			movie := models.Movie{ID: "ABC-123", ContentID: "path-budget", RenderGeneration: 1}
			finalDir := incoming
			if mode == operationmode.OperationModeInPlace {
				finalDir = filepath.Join(root, "renamed")
			}
			expected := filepath.Join(finalDir, "ABC-123.mkv")
			budget := len(expected) + 8
			m, e := matcher.NewMatcher(&matcher.Config{})
			require.NoError(t, e)
			org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, MaxPathLength: budget, OperationMode: mode}, template.NewEngine(), m)
			match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}
			plan, e := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: incoming, MoveFiles: false, OperationMode: mode})
			require.NoError(t, e)
			require.Equal(t, expected, plan.TargetPath)
			orch := &applyOrchImpl{fs: fs, organizer: org}
			result, e := orch.Execute(t.Context(), ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: match, DestPath: incoming, Organize: OrganizeOptions{MoveFiles: false}, OperationMode: mode})
			require.NoError(t, e)
			require.Equal(t, expected, result.OrganizeResult.NewPath)
			require.FileExists(t, filepath.Join(finalDir, "ABC-123.eng.srt"))
			require.FileExists(t, source)
		})
	}
}

func TestArtifactInPlaceCopyPreservesTruncatedFinalLeaf(t *testing.T) {
	for _, inputName := range []string{"input", strings.Repeat("long", 16)} {
		t.Run(inputName, func(t *testing.T) {
			fs := afero.NewOsFs()
			incoming := filepath.Join(t.TempDir(), inputName)
			require.NoError(t, fs.MkdirAll(incoming, 0755))
			source := filepath.Join(incoming, "ABC-123 original.mkv")
			subtitle := filepath.Join(incoming, "ABC-123 original.en.srt")
			require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0644))
			require.NoError(t, afero.WriteFile(fs, subtitle, []byte("subtitle"), 0644))
			movie := models.Movie{ID: "ABC-123", Title: strings.Repeat("long title ", 10), ContentID: "truncated-path-budget", RenderGeneration: 1}
			cfg := &organizer.Config{FileFormat: "<ID> <TITLE>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, MaxPathLength: len(incoming) + 25, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
			org := organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
			match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: movie.ID}
			original, err := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: incoming, OperationMode: cfg.OperationMode})
			require.NoError(t, err)
			require.LessOrEqual(t, len(original.TargetPath), cfg.MaxPathLength)
			require.Less(t, len(original.TargetFile), len(movie.ID+" "+movie.Title+".mkv"))
			subs := org.PlanSubtitleMoves(original)
			require.Len(t, subs, 1)
			orch := &applyOrchImpl{fs: fs, organizer: org}
			result, err := orch.Execute(t.Context(), ApplyCmd{Movie: &movie, PublicationFence: postPublishFence{movie: &movie}, Match: match, DestPath: incoming, OperationMode: cfg.OperationMode})
			require.NoError(t, err)
			require.Equal(t, original.TargetPath, result.OrganizeResult.NewPath)
			require.Equal(t, original.TargetFile, result.OrganizeResult.FileName)
			require.FileExists(t, original.TargetPath)
			require.FileExists(t, subs[0].NewPath)
			require.FileExists(t, source)
			require.FileExists(t, subtitle)
			require.Equal(t, len(incoming)+25, cfg.MaxPathLength)
		})
	}
}

func TestInPlaceDedicatedDirectoryNativeLifecycle(t *testing.T) {
	for _, canonical := range []bool{false, true} {
		for _, failCommit := range []bool{false, true} {
			name := "renamed"
			if canonical {
				name = "unchanged"
			}
			if failCommit {
				name += "/rollback"
			} else {
				name += "/success"
			}
			t.Run(name, func(t *testing.T) {
				fs := afero.NewOsFs()
				input := filepath.Join(t.TempDir(), "incoming")
				targetDir := filepath.Join(filepath.Dir(input), "renamed-folder")
				require.NoError(t, fs.MkdirAll(filepath.Join(input, "extras"), 0o755))
				movie := models.Movie{ID: "IPX-123", ContentID: "dedicated-directory-lifecycle", RenderGeneration: 1}
				stem := movie.ID
				if !canonical {
					stem += " - original"
				}
				source := filepath.Join(input, stem+".mkv")
				part := filepath.Join(input, stem+"-pt2.mkv")
				subtitle := filepath.Join(input, stem+".en.srt")
				for path, body := range map[string]string{source: "primary", part: "part", subtitle: "subtitle", filepath.Join(input, "cover.jpg"): "existing artwork", filepath.Join(input, "movie.nfo"): "existing NFO", filepath.Join(input, "extras", "bonus.mkv"): "extra"} {
					require.NoError(t, afero.WriteFile(fs, path, []byte(body), 0o644))
				}
				pins := make(map[string]os.FileInfo)
				for key, path := range map[string]string{"directory": input, "primary": source, "part": part, "subtitle": subtitle} {
					info, err := fs.Stat(path)
					require.NoError(t, err)
					require.True(t, os.SameFile(info, info))
					pins[key] = info
				}
				m, err := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, err)
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed-folder", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, template.NewEngine(), m)
				orch := &applyOrchImpl{fs: fs, organizer: org}
				commitErr := errors.New("commit denied")
				fence := postPublishFence{movie: &movie}
				if failCommit {
					fence.err = commitErr
				}
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), MovieID: movie.ID, Extension: ".mkv"}, DestPath: input, OperationMode: operationmode.OperationModeInPlace, Organize: OrganizeOptions{MoveFiles: true}, PublicationFence: fence}
				stage, _, err := orch.prepareArtifact(context.Background(), cmd)
				require.NoError(t, err)
				defer stage.cleanup()
				require.NoError(t, afero.WriteFile(fs, filepath.Join(stage.root, movie.ID+".nfo"), []byte("new metadata"), 0o644))
				state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
				err = stage.publish(context.Background(), orch, state, nil)
				expectedDir := targetDir
				expected := map[string]string{"directory": targetDir, "primary": filepath.Join(targetDir, movie.ID+".mkv"), "part": filepath.Join(targetDir, movie.ID+"-pt2.mkv"), "subtitle": filepath.Join(targetDir, movie.ID+".en.srt")}
				if failCommit {
					require.ErrorIs(t, err, commitErr)
					require.Equal(t, commitErr, err, "the entire publication must compensate without an additional rollback error")
					expectedDir = input
					expected = map[string]string{"directory": input, "primary": source, "part": part, "subtitle": subtitle}
					require.NoDirExists(t, targetDir)
					require.NoFileExists(t, filepath.Join(input, movie.ID+".nfo"))
				} else {
					require.NoError(t, err)
					require.NoDirExists(t, input)
					require.FileExists(t, filepath.Join(targetDir, movie.ID+".nfo"))
					require.True(t, state.organizeResult.InPlaceRenamed)
					require.Equal(t, source, state.organizeResult.OriginalPath)
					require.Equal(t, input, state.organizeResult.OldDirectoryPath)
					require.Equal(t, targetDir, state.organizeResult.NewDirectoryPath)
					if !canonical {
						require.Len(t, state.organizeResult.Subtitles, 1)
						sr := state.organizeResult.Subtitles[0]
						require.True(t, sr.Moved)
						require.Equal(t, subtitle, sr.OriginalPath)
						require.Equal(t, targetDir, filepath.Dir(sr.NewPath))
						expected["subtitle"] = sr.NewPath
					}
				}
				for key, path := range expected {
					info, err := fs.Stat(path)
					require.NoError(t, err, key)
					require.True(t, os.SameFile(pins[key], info), key)
				}
				for name, body := range map[string]string{"cover.jpg": "existing artwork", "movie.nfo": "existing NFO", filepath.Join("extras", "bonus.mkv"): "extra"} {
					bytes, err := afero.ReadFile(fs, filepath.Join(expectedDir, name))
					require.NoError(t, err)
					require.Equal(t, body, string(bytes))
				}
			})
		}
	}
}

func TestInPlaceLegacyStagedPublicationCleanupFaults(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{"inverse persistence", "persist inverse before source cleanup"},
		{"source replacement after inverse", "source changed"},
		{"original removal", "remove original after artifact publication"},
		{"untracked rollback arm", "track staged publication destination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, root, source, subtitle, multipart, _, match := pr260FencedFiles(t, "inplace-cleanup-"+tc.name)
			require.NoError(t, base.Remove(subtitle))
			require.NoError(t, base.Remove(multipart))
			movie := models.Movie{ContentID: "inplace-cleanup-" + tc.name, RenderGeneration: 1}
			var fs afero.Fs = base
			cfg := &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
			var org organizer.OrganizerInterface = organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
			var log RevertLog
			switch tc.name {
			case "inverse persistence":
				log = &completionFaultLog{complete: func() error { return errors.New("inverse unavailable") }}
			case "source replacement after inverse":
				log = &completionFaultLog{complete: func() error {
					require.NoError(t, base.Rename(source, source+".retained"))
					return afero.WriteFile(base, source, []byte("foreign successor"), 0o644)
				}}
			case "original removal":
				fs = &pr260PublishFinalFS{Fs: base, op: "remove", path: source}
				org = organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
			case "untracked rollback arm":
				real := org.(*organizer.Organizer)
				org = &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
					result.NewPath = filepath.Join(root, "missing-parent", "untracked.mp4")
				}}
			}
			orch := &applyOrchImpl{fs: fs, organizer: org, revertLog: log}
			cmd := pr260ArtifactFailureCommand(&movie, match, filepath.Dir(source))
			cmd.OperationMode = operationmode.OperationModeInPlaceNoRenameFolder
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = false
			cmd.Download = false
			cmd.PublicationFence = postPublishFence{movie: &movie}
			stage, _, err := orch.prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			require.NotNil(t, stage)
			defer stage.cleanup()
			require.False(t, stage.videoStagingDeferred(), "legacy in-place stages retain their copied payload")
			stage.original.Organize.MoveFiles = true
			state := &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
			publishErr := stage.publish(context.Background(), orch, state, nil)
			require.ErrorContains(t, publishErr, tc.want)
			if tc.name == "source replacement after inverse" {
				require.ErrorIs(t, publishErr, errArtifactSourceChanged)
				require.False(t, stage.sourceCleanupArmed)
				for path, want := range map[string]string{source: "foreign successor", source + ".retained": "video"} {
					body, readErr := afero.ReadFile(base, path)
					require.NoError(t, readErr)
					require.Equal(t, want, string(body))
				}
			}
		})
	}
}

func TestInPlaceDeferredNativeLifecycle(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, canonical := range []bool{false, true} {
			for _, failCommit := range []bool{false, true} {
				name := string(mode)
				if canonical {
					name += "/unchanged"
				} else {
					name += "/renamed"
				}
				if failCommit {
					name += "/rollback"
				} else {
					name += "/success"
				}
				t.Run(name, func(t *testing.T) {
					fs := afero.NewOsFs()
					movie := models.Movie{ID: "IPX-123", ContentID: "native-lifecycle", RenderGeneration: 1}
					input := filepath.Join(t.TempDir(), "renamed-folder")
					require.NoError(t, fs.MkdirAll(input, 0o755))
					stem := movie.ID
					if !canonical {
						stem += " - original"
					}
					source := filepath.Join(input, stem+".mkv")
					part := filepath.Join(input, stem+"-pt2.mkv")
					subtitle := filepath.Join(input, stem+".en.srt")
					foreign := filepath.Join(input, "keep.txt")
					for path, body := range map[string]string{source: "primary media", part: "second media", subtitle: "subtitle", foreign: "foreign file"} {
						require.NoError(t, afero.WriteFile(fs, path, []byte(body), 0o644))
					}
					before, err := fs.Stat(source)
					require.NoError(t, err)
					require.True(t, os.SameFile(before, before))
					partBefore, err := fs.Stat(part)
					require.NoError(t, err)
					require.True(t, os.SameFile(partBefore, partBefore))
					m, err := matcher.NewMatcher(&matcher.Config{})
					require.NoError(t, err)
					org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed-folder", FileFormat: "<ID>", RenameFile: true, OperationMode: mode, MoveSubtitles: true}, template.NewEngine(), m)
					orch := &applyOrchImpl{fs: fs, organizer: org}
					fence := postPublishFence{movie: &movie}
					commitErr := errors.New("commit denied")
					if failCommit {
						fence.err = commitErr
					}
					cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), MovieID: movie.ID, Extension: ".mkv"}, DestPath: input, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, PublicationFence: fence}
					stage, _, err := orch.prepareArtifact(context.Background(), cmd)
					require.NoError(t, err)
					defer stage.cleanup()
					require.True(t, stage.videoStagingDeferred())
					require.NoError(t, afero.WriteFile(fs, filepath.Join(stage.root, movie.ID+".nfo"), []byte("new metadata"), 0o644))
					state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: filepath.Join(stage.root, movie.ID+".mkv"), FolderPath: stage.root}}
					err = stage.publish(context.Background(), orch, state, nil)
					primaryTarget := filepath.Join(input, movie.ID+".mkv")
					partTarget := filepath.Join(input, movie.ID+"-pt2.mkv")
					if failCommit {
						require.ErrorIs(t, err, commitErr)
						primaryTarget, partTarget = source, part
						require.NoFileExists(t, filepath.Join(input, movie.ID+".nfo"))
						require.FileExists(t, subtitle)
					} else {
						require.NoError(t, err)
						require.FileExists(t, filepath.Join(input, movie.ID+".nfo"))
					}
					after, err := fs.Stat(primaryTarget)
					require.NoError(t, err)
					require.True(t, os.SameFile(before, after))
					partAfter, err := fs.Stat(partTarget)
					require.NoError(t, err)
					require.True(t, os.SameFile(partBefore, partAfter))
					body, err := afero.ReadFile(fs, foreign)
					require.NoError(t, err)
					require.Equal(t, "foreign file", string(body))
				})
			}
		}
	}
}

func TestArtifactInPlaceIgnoresIrrelevantLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, link := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
			for _, move := range []bool{false, true} {
				for _, reject := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/move=%v/reject=%v", mode, link, move, reject), func(t *testing.T) {
						env := setupCopyIntentE2E(t, "inplace-link")
						incoming := filepath.Dir(env.source)
						foreign := map[string]string{env.unrelated: "unrelated", filepath.Join(incoming, "unrelated.nfo"): "existing metadata"}
						require.NoError(t, os.WriteFile(filepath.Join(incoming, "unrelated.nfo"), []byte("existing metadata"), 0644))
						checkForeign := func(dir string) {
							t.Helper()
							for path, want := range foreign {
								body, err := os.ReadFile(filepath.Join(dir, filepath.Base(path)))
								require.NoError(t, err)
								require.Equal(t, want, string(body), "unrelated files and metadata survive apply and Undo")
							}
						}
						sources := []struct{ old, new, body string }{
							{env.source, filepath.Join(incoming, env.movie.ID+" original.mkv"), "video"},
							{env.subtitle, filepath.Join(incoming, env.movie.ID+" original.en.srt"), "subtitle"},
							{env.multipart, filepath.Join(incoming, env.movie.ID+" original-cd2.mkv"), "part two"},
						}
						identities := map[string]artifactSourceIdentity{}
						for _, source := range sources {
							require.NoError(t, env.fs.Rename(source.old, source.new))
							info, err := lstatArtifactSource(env.fs, source.new)
							require.NoError(t, err)
							identities[source.new] = captureArtifactSourceIdentity(env.fs, source.new, info)
							require.True(t, identities[source.new].hasDevIno, "capture native identity before any publication")
						}
						m, err := matcher.NewMatcher(&matcher.Config{})
						require.NoError(t, err)
						env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, template.NewEngine(), m)
						match := models.FileMatchInfo{Path: sources[0].new, Name: filepath.Base(sources[0].new), Extension: ".mkv", MovieID: env.movie.ID}
						cmd := pr260FencedCommand(&env.movie, match, incoming, pr260FencedCounter(t, env.db), mode, false, move, link, false, false)
						if reject {
							cmd.PublicationFence = postPublishFence{movie: &env.movie, err: os.ErrPermission}
						}
						result, applyErr := env.orch.Execute(t.Context(), cmd)
						if reject {
							require.ErrorIs(t, applyErr, os.ErrPermission)
						} else {
							require.NoError(t, applyErr)
						}
						checkSources := func() {
							t.Helper()
							for _, source := range sources {
								body, err := os.ReadFile(source.new)
								require.NoError(t, err, "source preserved: %s", source.new)
								require.Equal(t, source.body, string(body))
								info, err := lstatArtifactSource(env.fs, source.new)
								require.NoError(t, err)
								require.True(t, identities[source.new].matches(env.fs, source.new, info), "original directory entry remains unchanged")
							}
						}
						if !move || reject {
							checkSources()
						} else {
							for _, source := range sources {
								require.NoFileExists(t, source.new)
							}
						}
						finalDir := incoming
						if mode == operationmode.OperationModeInPlace {
							finalDir = filepath.Join(filepath.Dir(incoming), "renamed")
						}
						outputs := []string{filepath.Join(finalDir, env.movie.ID+".mkv"), filepath.Join(finalDir, env.movie.ID+".eng.srt"), filepath.Join(finalDir, env.movie.ID+"-cd2.mkv")}
						if reject {
							for _, output := range outputs {
								_, err := os.Lstat(output)
								require.True(t, os.IsNotExist(err), "rejected publication leaves no copied output")
							}
						} else {
							require.Equal(t, outputs[0], result.OrganizeResult.NewPath)
							require.Len(t, result.OrganizeResult.Subtitles, 1)
							require.Equal(t, !move, result.OrganizeResult.Subtitles[0].Copied)
							require.Equal(t, move, result.OrganizeResult.Subtitles[0].Moved)
							for i, output := range outputs {
								body, err := os.ReadFile(output)
								require.NoError(t, err)
								require.Equal(t, sources[i].body, string(body))
								info, err := os.Lstat(output)
								require.NoError(t, err)
								require.True(t, info.Mode().IsRegular(), "in-place operations publish regular files")
								if !move {
									require.False(t, identities[sources[i].new].matches(env.fs, output, info), "copied output is not a hard link to the original")
								}
							}
						}
						foreignDir := incoming
						if move && !reject && mode == operationmode.OperationModeInPlace {
							// A successful in-place move renames the whole dedicated source folder.
							foreignDir = finalDir
						}
						checkForeign(foreignDir)
						records, err := env.repo.FindByBatchJobID(t.Context(), env.jobID)
						require.NoError(t, err)
						require.Len(t, records, 1)
						expectedOperation := models.OperationTypeCopy
						if move {
							expectedOperation = models.OperationTypeMove
						}
						require.Equal(t, expectedOperation, records[0].OperationType, "history records the effective in-place semantics")
						_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
						require.NoError(t, err)
						checkSources()
						checkForeign(incoming)
						for _, output := range outputs {
							_, err := os.Lstat(output)
							require.True(t, os.IsNotExist(err), "Undo removes only this apply's published output")
						}
					})
				}
			}
		}
	}
}

func TestArtifactResidentInPlaceCopyIgnoresIrrelevantLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, link := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
			t.Run(fmt.Sprintf("%s/%s", mode, link), func(t *testing.T) {
				env := setupCopyIntentE2E(t, "resident-link")
				incoming := filepath.Dir(env.source)
				foreign := map[string]string{env.unrelated: "unrelated", filepath.Join(incoming, "unrelated.nfo"): "existing metadata"}
				require.NoError(t, os.WriteFile(filepath.Join(incoming, "unrelated.nfo"), []byte("existing metadata"), 0644))
				checkForeign := func(dir string) {
					t.Helper()
					for path, want := range foreign {
						body, err := os.ReadFile(filepath.Join(dir, filepath.Base(path)))
						require.NoError(t, err)
						require.Equal(t, want, string(body), "unrelated files and metadata survive apply and Undo")
					}
				}
				sources := []struct{ old, new, body string }{
					{env.source, filepath.Join(incoming, env.movie.ID+".mkv"), "video"},
					{env.subtitle, filepath.Join(incoming, env.movie.ID+".eng.srt"), "subtitle"},
					{env.multipart, filepath.Join(incoming, env.movie.ID+"-cd2.mkv"), "part two"},
				}
				identities := map[string]artifactSourceIdentity{}
				for _, source := range sources {
					require.NoError(t, os.Rename(source.old, source.new))
					info, err := os.Lstat(source.new)
					require.NoError(t, err)
					identities[source.new] = captureArtifactSourceIdentity(env.fs, source.new, info)
					require.True(t, identities[source.new].hasDevIno)
				}
				m, err := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, err)
				env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: filepath.Base(incoming), FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, template.NewEngine(), m)
				match := models.FileMatchInfo{Path: sources[0].new, Name: filepath.Base(sources[0].new), Extension: ".mkv", MovieID: env.movie.ID}
				cmd := pr260FencedCommand(&env.movie, match, incoming, pr260FencedCounter(t, env.db), mode, false, false, link, false, false)
				cmd.Organize.ForceUpdate = false
				result, err := env.orch.Execute(t.Context(), cmd)
				require.NoError(t, err)
				require.Equal(t, sources[0].new, result.OrganizeResult.NewPath)
				require.Len(t, result.OrganizeResult.Subtitles, 1)
				require.True(t, result.OrganizeResult.Subtitles[0].Skipped)
				ledger := p3Ledger(t, env.repo, result.OperationID)
				require.Empty(t, ledger.Delete)
				require.Empty(t, ledger.PlannedDeletes)
				require.Empty(t, ledger.Replacements)
				require.Empty(t, ledger.MoveBack)
				checkForeign(incoming)
				checkSources := func() {
					t.Helper()
					for _, source := range sources {
						body, err := os.ReadFile(source.new)
						require.NoError(t, err)
						require.Equal(t, source.body, string(body))
						info, err := os.Lstat(source.new)
						require.NoError(t, err)
						require.True(t, identities[source.new].matches(env.fs, source.new, info), "resident source remains unowned")
					}
				}
				checkSources()
				_, err = history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
				require.NoError(t, err)
				checkSources()
				checkForeign(incoming)
			})
		}
	}
}

func TestInPlaceMovePreparationDefersVideoPayloads(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		t.Run(string(mode), func(t *testing.T) {
			fs, _, source, _, multipart, _, match := pr260FencedFiles(t, "inplace-native-defer")
			payload := bytes.Repeat([]byte("large-video"), 8192)
			require.NoError(t, afero.WriteFile(fs, source, payload, 0o644))
			require.NoError(t, afero.WriteFile(fs, multipart, payload, 0o644))
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "inplace-native-defer"}, match, filepath.Dir(source))
			cmd.OperationMode, cmd.Download = mode, false
			cmd.Organize.Skip, cmd.Organize.MoveFiles = false, true
			stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			require.NotNil(t, stage)
			t.Cleanup(stage.cleanup)
			require.True(t, stage.videoStagingDeferred())
			_, err = fs.Stat(stage.stagedSource)
			require.True(t, os.IsNotExist(err), "a move must not stage the primary payload")
			for _, sibling := range stage.siblings {
				if sibling.sourcePath == multipart {
					require.True(t, sibling.deferred)
					require.Empty(t, sibling.stagedPath)
				}
			}
		})
	}
}

type escapingInPlacePlanner struct {
	*organizer.Organizer
	targetDir string
	executes  int
}

func (o *escapingInPlacePlanner) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	plan, err := o.Organizer.PlanOrganize(ctx, cmd)
	if err == nil {
		plan.TargetDir = o.targetDir
		plan.TargetPath = filepath.Join(o.targetDir, filepath.Base(plan.TargetPath))
	}
	return plan, err
}

func (o *escapingInPlacePlanner) ExecuteOrganizePlan(plan *organizer.OrganizePlan, move bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	o.executes++
	return o.Organizer.ExecuteOrganizePlan(plan, move, link)
}

func TestInPlaceDeferredRejectsEscapingPlan(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, phase := range []string{"prepare", "publish"} {
			t.Run(string(mode)+"/"+phase, func(t *testing.T) {
				fs := afero.NewOsFs()
				input := filepath.Join(t.TempDir(), "input")
				require.NoError(t, fs.MkdirAll(input, 0o755))
				source := filepath.Join(input, "IPX-123-old.mkv")
				require.NoError(t, afero.WriteFile(fs, source, []byte("source bytes"), 0o644))
				movie := models.Movie{ID: "IPX-123", ContentID: "in-place-scope", RenderGeneration: 1}
				outside := filepath.Join(t.TempDir(), "outside")
				org := &escapingInPlacePlanner{Organizer: organizer.NewOrganizer(fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil), targetDir: outside}
				orch := &applyOrchImpl{fs: fs, organizer: org}
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), MovieID: movie.ID, Extension: ".mkv"}, DestPath: input, OperationMode: mode, Organize: OrganizeOptions{MoveFiles: true}, PublicationFence: postPublishFence{movie: &movie}}
				stage, stagedCmd, err := orch.prepareArtifact(context.Background(), cmd)
				require.NoError(t, err)
				defer stage.cleanup()
				state := &applyPipelineState{artifact: stage, movie: &movie, organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
				if phase == "prepare" {
					err = orch.stepOrganize(context.Background(), stagedCmd, state, &stepCompletion{})
				} else {
					err = stage.publish(context.Background(), orch, state, nil)
				}
				require.ErrorContains(t, err, "escapes staging area")
				require.Zero(t, org.executes)
				require.Equal(t, input, stage.finalRoot)
				body, err := afero.ReadFile(fs, source)
				require.NoError(t, err)
				require.Equal(t, "source bytes", string(body))
				require.NoDirExists(t, outside)
			})
		}
	}
}

func TestNormalizeInPlaceLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{"", operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder, operationmode.OperationModeMetadataArtwork, operationmode.OperationModePreview} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
				t.Run(fmt.Sprintf("%s/move=%v/link=%s", mode, move, link), func(t *testing.T) {
					cmd := ApplyCmd{Movie: &models.Movie{ID: "ABC-123"}, Match: models.FileMatchInfo{Path: "source.mkv"}, DestPath: "library", OperationMode: mode, GenerateNFO: true, Organize: OrganizeOptions{MoveFiles: move, LinkMode: link, ForceRenameFile: true, ForceUpdate: true}}
					original, want := cmd, cmd
					if mode == operationmode.OperationModeInPlace || mode == operationmode.OperationModeInPlaceNoRenameFolder {
						want.Organize.LinkMode = organizer.LinkModeNone
					}
					got := normalizeInPlaceLinkMode(cmd)
					require.Equal(t, want, got, "only the ignored in-place link option changes")
					require.Equal(t, original, cmd, "the caller's value is unchanged")
				})
			}
		}
	}
}

func TestPrepareArtifactNormalizesInPlaceLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
				t.Run(fmt.Sprintf("%s/move=%v/link=%s", mode, move, link), func(t *testing.T) {
					fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "prepare-effective-link")
					orch := &applyOrchImpl{fs: fs, organizer: copyIntentOrganizer(fs)}
					cmd := copyIntentCommand(&models.Movie{ContentID: "prepare-effective-link"}, match, filepath.Join(root, "library"))
					cmd.OperationMode, cmd.Organize.MoveFiles, cmd.Organize.LinkMode = mode, move, link
					stage, stagedCmd, err := orch.prepareArtifact(t.Context(), cmd)
					require.NoError(t, err)
					require.NotNil(t, stage)
					t.Cleanup(stage.cleanup)
					require.Equal(t, organizer.LinkModeNone, stagedCmd.Organize.LinkMode)
					require.Equal(t, organizer.LinkModeNone, stage.original.Organize.LinkMode)
					require.Equal(t, move, stagedCmd.Organize.MoveFiles)
					require.Equal(t, move, stage.original.Organize.MoveFiles)
					require.Equal(t, link, cmd.Organize.LinkMode)
					pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
				})
			}
		}
	}
}

type independentArtifactFence struct{ movie *models.Movie }

func (f independentArtifactFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f independentArtifactFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}

type independentArtifactDownloader struct{ fs afero.Fs }

func (d independentArtifactDownloader) Download(_ context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	p := filepath.Join(cmd.DestDir, "poster.jpg")
	if e := d.fs.MkdirAll(cmd.DestDir, 0755); e != nil {
		return nil, e
	}
	if e := afero.WriteFile(d.fs, p, []byte("new poster"), 0644); e != nil {
		return nil, e
	}
	return &downloader.DownloadOutcome{DownloadedPaths: []string{p}, CreatedPaths: []string{p}}, nil
}
func TestInPlaceResidentDirectoryArtifactUndo(t *testing.T) {
	for _, kind := range []string{"hardlink"} {
		for _, artifact := range []string{"nfo", "poster", "both"} {
			t.Run(kind+"/"+artifact, func(t *testing.T) {
				root := t.TempDir()
				fs := afero.NewOsFs()
				library := filepath.Join(root, "library")
				dir := filepath.Join(library, "incoming")
				require.NoError(t, fs.MkdirAll(dir, 0755))
				base := "abc-123-source"
				if kind == "exact" {
					base = "ABC-123"
				}
				source := filepath.Join(dir, base+".mp4")
				target := filepath.Join(dir, "ABC-123.mp4")
				require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0644))
				if kind == "hardlink" {
					require.NoError(t, os.Link(source, target))
				}
				before, e := fs.Stat(source)
				require.NoError(t, e)
				di, e := fs.Stat(dir)
				require.NoError(t, e)
				oldNFO := "<movie><title>before</title></movie>"
				require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "movie.nfo"), []byte(oldNFO), 0644))
				require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "poster.jpg"), []byte("old poster"), 0644))
				db, e := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "db.sqlite"), LogLevel: "error"})
				require.NoError(t, e)
				defer db.Close()
				require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
				repo := database.NewBatchFileOperationRepository(db)
				movie := models.Movie{ID: "ABC-123", ContentID: "artifact-provenance", Title: "after"}
				engine := template.NewEngine()
				mt, e := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, e)
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, engine, mt)
				gen := nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: engine})
				orch := newApplyOrchestrator(fs, org, independentArtifactDownloader{fs}, gen, ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "artifact-provenance", fs, nil, nil), nil, nil)
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeInPlace, GenerateNFO: artifact != "poster", Download: artifact != "nfo", OverwriteExistingMedia: true}
				cmd.PublicationFence = independentArtifactFence{&movie}
				result, e := orch.Execute(context.Background(), cmd)
				require.NoError(t, e)
				t.Logf("APPLY %+v", result.OrganizeResult)
				var id uint
				fmt.Sscanf(result.OperationID, "%d", &id)
				row, e := repo.FindByID(context.Background(), id)
				require.NoError(t, e)
				t.Logf("LEDGER %+v", row)
				undo, e := history.NewReverter(fs, repo).RevertBatch(context.Background(), "artifact-provenance")
				require.NoError(t, e)
				t.Logf("UNDO %+v", undo)
				for name, want := range map[string]string{"movie.nfo": oldNFO, "poster.jpg": "old poster"} {
					got, e := afero.ReadFile(fs, filepath.Join(dir, name))
					if e != nil {
						t.Errorf("original %s missing: %v", name, e)
					} else if string(got) != want {
						t.Errorf("original %s changed: %q", name, got)
					}
				}
				now, e := fs.Stat(source)
				require.NoError(t, e)
				require.True(t, os.SameFile(before, now))
				now, e = fs.Stat(dir)
				require.NoError(t, e)
				require.True(t, os.SameFile(di, now))
				require.Zero(t, undo.Failed)
			})
		}
	}
}

func TestInPlaceResidentAdmissionAndCheckpointFaults(t *testing.T) {
	for _, fault := range []string{"admission-probe", "weak-directory", "checkpoint", "late-target"} {
		t.Run(fault, func(t *testing.T) {
			stage, orch, state, old, target := directoryMoveFixture(t)
			alias := filepath.Join(old, "IPX-123.mkv")
			require.NoError(t, os.Link(stage.sourcePath, alias))
			base := stage.fs
			switch fault {
			case "admission-probe":
				stage.fs = &directoryFaultFS{Fs: base, probe: func(path string) error {
					if path == alias {
						return os.ErrPermission
					}
					return nil
				}}
			case "weak-directory":
				stage.sourceDirIdentity.hasDevIno = false
			case "checkpoint":
				orch.revertLog = &directoryFaultLog{completeFailAt: 1, failure: errors.New("durable checkpoint unavailable")}
			case "late-target":
				wrapped := &directoryFaultFS{Fs: base, afterRename: func(_, dst string) error {
					if dst == target {
						p := filepath.Join(target, filepath.Base(alias))
						if err := base.Remove(p); err != nil {
							return err
						}
						return afero.WriteFile(base, p, []byte("foreign alias"), 0644)
					}
					return nil
				}}
				stage.fs, orch.fs = wrapped, wrapped
			}
			if fault == "late-target" {
				require.ErrorContains(t, stage.publish(t.Context(), orch, state, nil), "resident primary changed")
			} else {
				require.Error(t, stage.relocateInPlaceDirectory(t.Context(), orch, "op", state))
			}
		})
	}
}

func TestInPlaceResidentForeignTargetsRemainUnowned(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, kind := range []string{"same-bytes", "symlink"} {
			t.Run(string(mode)+"/"+kind, func(t *testing.T) {
				env := setupCopyIntentE2E(t, "resident-foreign")
				incoming := filepath.Dir(env.source)
				target := filepath.Join(incoming, env.movie.ID+".mp4")
				if kind == "same-bytes" {
					body, err := afero.ReadFile(env.fs, env.source)
					require.NoError(t, err)
					require.NoError(t, afero.WriteFile(env.fs, target, body, 0644))
				} else {
					if err := os.Symlink(env.source, target); err != nil {
						t.Skipf("symlink fixture unsupported: %v", err)
					}
				}
				before, err := env.fs.Stat(env.source)
				require.NoError(t, err)
				env.orch.organizer = organizer.NewOrganizer(env.fs, &organizer.Config{FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, template.NewEngine(), nil)
				cmd := pr260FencedCommand(&env.movie, env.match, incoming, pr260FencedCounter(t, env.db), mode, false, true, organizer.LinkModeNone, false, false)
				cmd.Organize.ForceUpdate = false
				_, err = env.orch.Execute(t.Context(), cmd)
				require.Error(t, err)
				after, err := env.fs.Stat(env.source)
				require.NoError(t, err)
				require.True(t, os.SameFile(before, after))
				info, _, err := env.fs.(afero.Lstater).LstatIfPossible(target)
				require.NoError(t, err)
				if kind == "symlink" {
					require.NotZero(t, info.Mode()&os.ModeSymlink)
				} else {
					require.False(t, os.SameFile(before, info))
				}
			})
		}
	}
}

func TestResidentDirectoryLedgerRetainsCreatedReplacementOwnership(t *testing.T) {
	for _, planned := range []bool{false, true} {
		t.Run(fmt.Sprint(planned), func(t *testing.T) {
			prior := models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: &models.DirectoryMove{Original: "/old", Locations: []string{"/new"}}, Replacements: []models.ReplacementEntry{{Destination: "/new/created.jpg"}}}
			if planned {
				prior.PlannedDeletes = []models.DeleteEntry{{Path: "/new/created.jpg", SHA256: "created-proof"}}
			} else {
				prior.Delete = []string{"/new/created.jpg"}
			}
			next := models.GeneratedFilesJSON{Delete: []string{"/new/created.jpg"}}
			got, err := models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(prior), models.MarshalLedgerJSON(next), true))
			require.NoError(t, err)
			require.Equal(t, []string{"/new/created.jpg"}, got.Delete)
		})
	}
}

func TestInPlaceLateResidentTransitionRefused(t *testing.T) {
	stage, orch, state, old, target := directoryMoveFixture(t)
	original := stage.sourcePath
	before, err := os.Stat(original)
	require.NoError(t, err)
	base := stage.fs
	injected := false
	fs := &directoryFaultFS{Fs: base, afterRename: func(_, dst string) error {
		if dst == target && !injected {
			injected = true
			return os.Link(filepath.Join(target, filepath.Base(original)), filepath.Join(target, "IPX-123.mkv"))
		}
		return nil
	}}
	stage.fs, orch.fs = fs, fs
	require.ErrorContains(t, stage.publish(t.Context(), orch, state, nil), "resident primary changed after directory relocation")
	require.True(t, injected)
	require.False(t, stage.residentPrimary)
	require.False(t, stage.inPlaceResident)
	for _, path := range []string{original, filepath.Join(old, "IPX-123.mkv")} {
		after, err := os.Stat(path)
		require.NoError(t, err)
		require.True(t, os.SameFile(before, after))
	}
	_, err = os.Stat(target)
	require.True(t, os.IsNotExist(err))
}

func TestIndependentResidentCaseOnlyDirectoryNestedCleanup(t *testing.T) {
	root := t.TempDir()
	fs := &stagedCaseFoldFS{Fs: afero.NewOsFs(), root: root}
	dir := filepath.Join(root, "abc-123")
	source := filepath.Join(dir, "abc-123.mp4")
	require.NoError(t, fs.MkdirAll(dir, 0755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("primary"), 0644))
	before, e := statResidentTestIdentity(t, fs, source)
	require.NoError(t, e)
	db, dbPath := pr260ArtifactDB(t)
	repo := database.NewBatchFileOperationRepository(db)
	movie := models.Movie{ID: "ABC-123", ContentID: "case-nested"}
	engine := template.NewEngine()
	mt, e := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, e)
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, engine, mt)
	orch := newApplyOrchestrator(fs, org, residentNestedArtifactDownloader{fs}, nil, ApplyConfig{}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "case-nested", fs, nil, nil), nil, nil)
	cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: root, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeInPlace, Download: true, PublicationFence: independentArtifactFence{&movie}}
	result, e := orch.Execute(t.Context(), cmd)
	require.NoError(t, e)
	require.True(t, result.OrganizeResult.PrimaryResident)
	t.Logf("final %s", result.OrganizeResult.FolderPath)
	require.NoError(t, db.Close())
	db, e = database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "error"})
	require.NoError(t, e)
	defer db.Close()
	repo = database.NewBatchFileOperationRepository(db)
	undo, e := history.NewReverter(fs, repo).RevertBatch(t.Context(), "case-nested")
	require.NoError(t, e)
	require.Equal(t, 1, undo.Succeeded)
	_, e = fs.Stat(filepath.Join(dir, "owned"))
	require.True(t, os.IsNotExist(e), "case-only folder alias should prune generated nested empty dirs too")
	after, e := statResidentTestIdentity(t, fs, source)
	require.NoError(t, e)
	require.True(t, sameResidentTestIdentity(before, after))
}

// residentTestIdentity freezes the native key while the observed path still
// exists. os.SameFile can lazily reopen that path on Windows after a rename,
// losing the historical object or accidentally observing its replacement.
// FileInfo is retained only for existing metadata assertions and ledger setup.
type residentTestIdentity struct {
	os.FileInfo
	device, inode uint64
}

func statResidentTestIdentity(t *testing.T, fs afero.Fs, path string) (os.FileInfo, error) {
	t.Helper()
	info, err := fs.Stat(path)
	if err != nil {
		return nil, err
	}
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, path, info)
	require.True(t, strong, "native fixture must expose an eager strong identity: %s", path)
	return residentTestIdentity{info, dev, ino}, nil
}

func sameResidentTestIdentity(a, b os.FileInfo) bool {
	x, xok := a.(residentTestIdentity)
	y, yok := b.(residentTestIdentity)
	return xok && yok && x.device == y.device && x.inode == y.inode
}

func TestResidentNativeIdentitySnapshotRejectsSameByteSuccessor(t *testing.T) {
	for _, directory := range []bool{false, true} {
		name := "file"
		if directory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			fs := afero.NewOsFs()
			original := filepath.Join(t.TempDir(), "original")
			create := func(path string) {
				if directory {
					require.NoError(t, fs.Mkdir(path, 0755))
					path = filepath.Join(path, "payload")
				}
				require.NoError(t, afero.WriteFile(fs, path, []byte("identical payload"), 0644))
			}
			create(original)
			before, err := statResidentTestIdentity(t, fs, original)
			require.NoError(t, err)
			saved := original + ".saved"
			require.NoError(t, fs.Rename(original, saved))
			create(original)
			require.NoError(t, fs.Chtimes(original, before.ModTime(), before.ModTime()))
			replacement, err := statResidentTestIdentity(t, fs, original)
			require.NoError(t, err)
			require.False(t, sameResidentTestIdentity(before, replacement), "same bytes and timestamp must not replace the historical native key")
			moved, err := statResidentTestIdentity(t, fs, saved)
			require.NoError(t, err)
			require.True(t, sameResidentTestIdentity(before, moved), "identity must survive native rename")
			require.False(t, sameResidentTestIdentity(before.(residentTestIdentity).FileInfo, moved), "uncaptured metadata must never count as identity proof")
		})
	}
}

type residentNestedArtifactDownloader struct{ fs afero.Fs }

func (d residentNestedArtifactDownloader) Download(_ context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	var paths []string
	for _, rel := range []string{"owned/deep/poster.jpg", "shared/generated.jpg"} {
		p := filepath.Join(cmd.DestDir, rel)
		if err := d.fs.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return nil, err
		}
		if err := afero.WriteFile(d.fs, p, []byte("generated"), 0644); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return &downloader.DownloadOutcome{DownloadedPaths: paths, CreatedPaths: paths}, nil
}
func TestResidentNestedArtifactDirectoryUndo(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, mutation := range []string{"none", "missing-source", "missing-both", "empty-root", "occupied-original"} {
			if mutation == "occupied-original" && mode != operationmode.OperationModeInPlace {
				continue
			}
			t.Run(string(mode)+"/"+mutation, func(t *testing.T) {
				fs := afero.NewOsFs()
				root := t.TempDir()
				dir := filepath.Join(root, "incoming")
				require.NoError(t, fs.MkdirAll(filepath.Join(dir, "shared"), 0755))
				untouched := filepath.Join(dir, "untouched-empty")
				outside := filepath.Join(root, "outside-empty")
				require.NoError(t, fs.Mkdir(untouched, 0755))
				require.NoError(t, fs.Mkdir(outside, 0755))
				source := filepath.Join(dir, "abc-123-source.mp4")
				alias := filepath.Join(dir, "ABC-123.mp4")
				require.NoError(t, afero.WriteFile(fs, source, []byte("resident primary"), 0644))
				require.NoError(t, os.Link(source, alias))
				foreign := filepath.Join(dir, "shared", "foreign.jpg")
				require.NoError(t, afero.WriteFile(fs, foreign, []byte("foreign payload"), 0644))
				primaryBefore, err := statResidentTestIdentity(t, fs, source)
				require.NoError(t, err)
				dirBefore, err := statResidentTestIdentity(t, fs, dir)
				require.NoError(t, err)
				foreignBefore, err := statResidentTestIdentity(t, fs, foreign)
				require.NoError(t, err)
				dsn := filepath.Join(root, "ledger.sqlite")
				db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
				require.NoError(t, err)
				require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
				repo := database.NewBatchFileOperationRepository(db)
				movie := models.Movie{ID: "ABC-123", ContentID: "nested-resident"}
				engine := template.NewEngine()
				mt, err := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, err)
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: mode}, engine, mt)
				orch := newApplyOrchestrator(fs, org, residentNestedArtifactDownloader{fs}, nil, ApplyConfig{}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "nested-resident", fs, nil, nil), nil, nil)
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: root, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, Download: true, PublicationFence: independentArtifactFence{&movie}}
				result, err := orch.Execute(t.Context(), cmd)
				require.NoError(t, err)
				require.True(t, result.OrganizeResult.PrimaryResident)
				rows, err := repo.FindByBatchJobID(t.Context(), "nested-resident")
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Empty(t, rows[0].NewPath)
				t.Logf("source=%s final=%s newPath=%q ledger=%s", source, result.OrganizeResult.FolderPath, rows[0].NewPath, rows[0].GeneratedFiles)
				require.FileExists(t, filepath.Join(result.OrganizeResult.FolderPath, "owned", "deep", "poster.jpg"))
				publishedDir := result.OrganizeResult.FolderPath
				if mutation == "missing-source" || mutation == "missing-both" || mutation == "empty-root" {
					require.NoError(t, fs.Remove(filepath.Join(publishedDir, filepath.Base(source))))
				}
				if mutation == "missing-both" || mutation == "empty-root" {
					require.NoError(t, fs.Remove(filepath.Join(publishedDir, filepath.Base(alias))))
				}
				if mutation == "empty-root" {
					require.NoError(t, fs.Remove(filepath.Join(publishedDir, "shared", "foreign.jpg")))
					require.NoError(t, fs.Remove(filepath.Join(publishedDir, "untouched-empty")))
				}
				if mutation == "occupied-original" {
					require.NoError(t, fs.Mkdir(dir, 0755))
					require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "occupant"), []byte("foreign directory"), 0644))
				}
				require.NoError(t, db.Close())
				db, err = database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
				require.NoError(t, err)
				defer db.Close()
				repo = database.NewBatchFileOperationRepository(db)
				undo, err := history.NewReverter(fs, repo).RevertBatch(t.Context(), "nested-resident")
				require.NoError(t, err)
				if mutation == "occupied-original" {
					require.Zero(t, undo.Succeeded)
					require.Equal(t, 1, undo.Failed)
					require.FileExists(t, filepath.Join(publishedDir, "owned", "deep", "poster.jpg"))
					body, err := afero.ReadFile(fs, filepath.Join(dir, "occupant"))
					require.NoError(t, err)
					require.Equal(t, "foreign directory", string(body))
					return
				}
				require.Equal(t, 1, undo.Succeeded)
				require.Zero(t, undo.Failed)
				for path, before := range map[string]os.FileInfo{source: primaryBefore, alias: primaryBefore, dir: dirBefore, foreign: foreignBefore} {
					if (path == source && (mutation == "missing-source" || mutation == "missing-both" || mutation == "empty-root")) || (path == alias && (mutation == "missing-both" || mutation == "empty-root")) || (path == foreign && mutation == "empty-root") {
						_, err := fs.Stat(path)
						require.True(t, os.IsNotExist(err), "Undo must not recreate a missing resident primary")
						continue
					}
					now, err := statResidentTestIdentity(t, fs, path)
					require.NoError(t, err)
					require.True(t, sameResidentTestIdentity(before, now), path)
				}
				for _, rel := range []string{"owned/deep/poster.jpg", "shared/generated.jpg"} {
					_, err := fs.Stat(filepath.Join(dir, rel))
					require.True(t, os.IsNotExist(err), "generated artifact retained")
				}
				if mutation != "empty-root" {
					body, err := afero.ReadFile(fs, foreign)
					require.NoError(t, err)
					require.Equal(t, "foreign payload", string(body))
				}
				_, err = fs.Stat(filepath.Join(dir, "owned"))
				require.True(t, os.IsNotExist(err), "successful Undo must prune owned empty nested artifact directories")
				if mutation != "empty-root" {
					require.DirExists(t, untouched, "cleanup must not sweep unrelated empty trees")
				}
				require.DirExists(t, outside, "cleanup must not cross the resident directory boundary")
			})
		}
	}
}
