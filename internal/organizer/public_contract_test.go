package organizer_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestOrganizeCarriedWaiterPreservesPromotedWinner(t *testing.T) {
	for _, force := range []bool{false, true} {
		name := "ordinary conflict"
		if force {
			name = "authorized duplicate skip"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := t.TempDir()
				input, dest := filepath.Join(root, "input"), filepath.Join(root, "library")
				require.NoError(t, os.Mkdir(input, 0o700))
				sources := []string{filepath.Join(input, "A.mkv"), filepath.Join(input, "B.mkv"), filepath.Join(input, "C.mkv")}
				foreign := filepath.Join(root, "foreign.txt")
				before := make(map[string]os.FileInfo, 4)
				bytes := make(map[string]string, 4)
				for _, p := range append(append([]string{}, sources...), foreign) {
					bytes[p] = "original bytes for " + filepath.Base(p)
					require.NoError(t, os.WriteFile(p, []byte(bytes[p]), 0o600))
					h, err := os.Open(p)
					require.NoError(t, err)
					info, statErr := h.Stat()
					require.NoError(t, h.Close())
					require.NoError(t, statErr)
					before[p] = info
				}
				org := organizer.NewOrganizer(afero.NewOsFs(), &organizer.Config{
					FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
					OperationMode: operationmode.OperationModeOrganize,
				}, nil, nil)
				tracker := organizer.NewDuplicateTracker(false)
				cmd := func(source string) organizer.OrganizeCmd {
					return organizer.OrganizeCmd{
						Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: "ABC-123"},
						Movie: &models.Movie{ID: "ABC-123"}, DestDir: dest, MoveFiles: true,
						ForceUpdate: force, DuplicateTracker: tracker,
					}
				}
				var primings []organizer.DuplicatePriming
				var target string
				for _, s := range sources {
					plan, err := org.PlanOrganize(context.Background(), cmd(s))
					require.NoError(t, err)
					require.True(t, plan.WillMove)
					if target == "" {
						target = plan.TargetPath
					}
					require.Equal(t, target, plan.TargetPath)
					rel, err := filepath.Rel(dest, plan.TargetPath)
					require.NoError(t, err)
					require.False(t, filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
					primings = append(primings, organizer.DuplicatePriming{SourcePath: s, TargetPath: plan.TargetPath, WillMove: plan.WillMove})
				}
				tracker.PrimeBatch(primings[:2])
				waiterCtx, cancelWaiter := context.WithCancel(context.Background())
				done := make(chan struct{})
				var loser *organizer.OrganizeResult
				var loserErr error
				go func() {
					loser, loserErr = org.Organize(waiterCtx, cmd(sources[2]))
					close(done)
				}()
				defer func() { cancelWaiter(); <-done }()
				assertPending := func(msg string) {
					t.Helper()
					synctest.Wait()
					select {
					case <-done:
						t.Fatal(msg)
					default:
					}
					require.NoFileExists(t, target)
				}
				assertPending("late claimant finished while original owner was pending")

				cancelled, cancelOwner := context.WithCancel(context.Background())
				cancelOwner()
				abandoned, err := org.Organize(cancelled, cmd(sources[0]))
				require.ErrorIs(t, err, context.Canceled)
				require.Nil(t, abandoned)
				tracker.ReleaseAbandonedBy(sources[0])
				assertPending("carried waiter overtook reserved standby after promotion")
				tracker.ReleaseAbandonedBy(sources[0])
				assertPending("repeated abandonment released another source's claim")

				winner, err := org.Organize(context.Background(), cmd(sources[1]))
				require.NoError(t, err)
				require.True(t, winner.Moved)
				require.Equal(t, target, winner.NewPath)
				<-done
				if force {
					require.NoError(t, loserErr)
					require.False(t, loser.Moved)
					require.True(t, loser.DuplicateSkipped)
					require.Len(t, loser.Warnings, 1)
					require.Contains(t, loser.Warnings[0], "already claimed by "+sources[1])
				} else {
					require.Error(t, loserErr)
					require.Contains(t, loserErr.Error(), target)
				}
				installed, err := os.Stat(target)
				require.NoError(t, err)
				require.True(t, os.SameFile(before[sources[1]], installed))
				got, err := os.ReadFile(target)
				require.NoError(t, err)
				require.Equal(t, bytes[sources[1]], string(got))
				require.NoFileExists(t, sources[1])
				for _, p := range []string{sources[0], sources[2], foreign} {
					info, err := os.Stat(p)
					require.NoError(t, err)
					require.True(t, os.SameFile(before[p], info))
					got, err := os.ReadFile(p)
					require.NoError(t, err)
					require.Equal(t, bytes[p], string(got))
				}
				var published []string
				require.NoError(t, filepath.WalkDir(dest, func(p string, e os.DirEntry, err error) error {
					if err == nil && !e.IsDir() {
						published = append(published, p)
					}
					return err
				}))
				require.Equal(t, []string{target}, published)
			})
		})
	}
}

func TestOrganizePostSanitizePathBudgetPreservesSourceAndAllowsExactFit(t *testing.T) {
	for _, tc := range []struct{ name, format, title, folder string }{
		{"missing studio uses whole movie ID", "<STUDIO>", "Title", "ABC-001"},
		{"sanitization expands colon", "<TITLE>", "A:B", "A -B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			source, dest := filepath.Join(root, "a.mp4"), filepath.Join(root, "output")
			payload := []byte("owned video bytes must survive path-budget refusal")
			require.NoError(t, os.WriteFile(source, payload, 0o600))
			before, err := os.Stat(source)
			require.NoError(t, err)

			limit := len(filepath.Join(dest, "X", "a.mp4")) - 1 + 3
			finalPath := filepath.Join(dest, tc.folder, "a.mp4")
			require.Greater(t, len(finalPath), limit)
			cfg := organizer.Config{FolderFormat: tc.format, MaxPathLength: limit, OperationMode: operationmode.OperationModeOrganize}
			cmd := organizer.OrganizeCmd{
				Match: models.FileMatchInfo{Path: source, Name: "a.mp4", MovieID: "ABC-001"},
				Movie: &models.Movie{ID: "ABC-001", Title: tc.title}, DestDir: dest,
			}
			res, err := organizer.NewOrganizer(afero.NewOsFs(), &cfg, nil, nil).Organize(context.Background(), cmd)
			require.Nil(t, res)
			require.EqualError(t, err, fmt.Sprintf("path validation failed: path length %d exceeds limit %d", len(finalPath), limit))
			assertSame := func() {
				after, statErr := os.Stat(source)
				require.NoError(t, statErr)
				require.True(t, os.SameFile(before, after))
				require.Equal(t, before.Mode(), after.Mode())
				require.Equal(t, before.ModTime(), after.ModTime())
				got, readErr := os.ReadFile(source)
				require.NoError(t, readErr)
				require.Equal(t, payload, got)
			}
			assertSame()
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			require.Equal(t, "a.mp4", entries[0].Name())

			cfg.MaxPathLength = len(finalPath)
			res, err = organizer.NewOrganizer(afero.NewOsFs(), &cfg, nil, nil).Organize(context.Background(), cmd)
			require.NoError(t, err)
			require.Equal(t, finalPath, res.NewPath)
			require.Equal(t, filepath.Dir(finalPath), res.FolderPath)
			got, err := os.ReadFile(finalPath)
			require.NoError(t, err)
			require.Equal(t, payload, got)
			assertSame()
		})
	}
}

func TestPlanOrganizeSubfolderTemplateContract(t *testing.T) {
	for _, tc := range []struct {
		name, subfolder string
		invalid         bool
	}{
		{"unmatched closing conditional", "</IF>", true},
		{"valid ID subfolder", "<ID>", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			root := t.TempDir()
			source := filepath.Join(root, "source", "FIX-001.mp4")
			dest := filepath.Join(root, "destination")
			original := []byte("owned source video bytes")
			require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0o755))
			require.NoError(t, afero.WriteFile(fs, source, original, 0o644))
			cfg := &organizer.Config{
				OperationMode: operationmode.OperationModeOrganize,
				RenameFile:    true, FileFormat: "<ID>", FolderFormat: "<ID>",
				SubfolderFormat: []string{tc.subfolder},
			}
			plan, err := organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil).PlanOrganize(context.Background(), organizer.OrganizeCmd{
				Match: models.FileMatchInfo{Path: source, Name: "FIX-001.mp4", Extension: ".mp4", MovieID: "FIX-001"},
				Movie: &models.Movie{ID: "FIX-001", Title: "Fixture"}, DestDir: dest,
			})
			if tc.invalid {
				require.Nil(t, plan)
				require.EqualError(t, err, "failed to generate subfolder from template '</IF>': invalid template conditionals: unexpected closing </IF>")
			} else {
				require.NoError(t, err)
				require.Equal(t, source, plan.SourcePath)
				require.Equal(t, filepath.Join(dest, "FIX-001", "FIX-001"), plan.TargetDir)
				require.Equal(t, filepath.Join(plan.TargetDir, "FIX-001.mp4"), plan.TargetPath)
				require.True(t, plan.WillMove)
				require.Empty(t, plan.Conflicts)
			}
			after, readErr := afero.ReadFile(fs, source)
			require.NoError(t, readErr)
			require.Equal(t, original, after)
			_, statErr := fs.Stat(dest)
			require.True(t, os.IsNotExist(statErr))
		})
	}
}
