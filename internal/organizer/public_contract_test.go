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
				input := filepath.Join(root, "input")
				dest := filepath.Join(root, "library")
				require.NoError(t, os.Mkdir(input, 0700))
				sources := []string{filepath.Join(input, "A.mkv"), filepath.Join(input, "B.mkv"), filepath.Join(input, "C.mkv")}
				before := make(map[string]os.FileInfo)
				bytes := make(map[string]string)
				foreign := filepath.Join(root, "foreign.txt")
				for _, path := range append(append([]string{}, sources...), foreign) {
					bytes[path] = "original bytes for " + filepath.Base(path)
					require.NoError(t, os.WriteFile(path, []byte(bytes[path]), 0600))
					handle, err := os.Open(path)
					require.NoError(t, err)
					info, statErr := handle.Stat()
					closeErr := handle.Close()
					require.NoError(t, statErr)
					require.NoError(t, closeErr)
					before[path] = info
				}
				org := organizer.NewOrganizer(afero.NewOsFs(), &organizer.Config{
					FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
					OperationMode: operationmode.OperationModeOrganize,
				}, nil, nil)
				tracker := organizer.NewDuplicateTracker(false)
				command := func(source string) organizer.OrganizeCmd {
					return organizer.OrganizeCmd{
						Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mkv", MovieID: "ABC-123"},
						Movie: &models.Movie{ID: "ABC-123"}, DestDir: dest, MoveFiles: true,
						ForceUpdate: force, DuplicateTracker: tracker,
					}
				}
				var primings []organizer.DuplicatePriming
				var target string
				for _, source := range sources {
					plan, err := org.PlanOrganize(context.Background(), command(source))
					require.NoError(t, err)
					require.True(t, plan.WillMove)
					if target == "" {
						target = plan.TargetPath
					}
					require.Equal(t, target, plan.TargetPath)
					rel, err := filepath.Rel(dest, plan.TargetPath)
					require.NoError(t, err)
					require.False(t, filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
					primings = append(primings, organizer.DuplicatePriming{SourcePath: source, TargetPath: plan.TargetPath, WillMove: plan.WillMove})
				}
				tracker.PrimeBatch(primings[:2])
				waiterCtx, cancelWaiter := context.WithCancel(context.Background())
				done := make(chan struct{})
				var loser *organizer.OrganizeResult
				var loserErr error
				go func() {
					loser, loserErr = org.Organize(waiterCtx, command(sources[2]))
					close(done)
				}()
				defer func() { cancelWaiter(); <-done }()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("late claimant finished while original owner was pending")
				default:
				}
				require.NoFileExists(t, target)

				cancelled, cancelOwner := context.WithCancel(context.Background())
				cancelOwner()
				abandoned, err := org.Organize(cancelled, command(sources[0]))
				require.ErrorIs(t, err, context.Canceled)
				require.Nil(t, abandoned)
				tracker.ReleaseAbandonedBy(sources[0])
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("carried waiter overtook reserved standby after promotion")
				default:
				}
				require.NoFileExists(t, target)
				tracker.ReleaseAbandonedBy(sources[0])
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("repeated abandonment released another source's claim")
				default:
				}

				winner, err := org.Organize(context.Background(), command(sources[1]))
				require.NoError(t, err)
				require.NotNil(t, winner)
				require.True(t, winner.Moved)
				require.Equal(t, target, winner.NewPath)
				<-done
				if force {
					require.NoError(t, loserErr)
					require.NotNil(t, loser)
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
				require.True(t, os.SameFile(before[sources[1]], installed), "only B's admitted inode may become the winner")
				got, err := os.ReadFile(target)
				require.NoError(t, err)
				require.Equal(t, bytes[sources[1]], string(got))
				require.NoFileExists(t, sources[1])
				for _, path := range []string{sources[0], sources[2], foreign} {
					info, err := os.Stat(path)
					require.NoError(t, err)
					require.True(t, os.SameFile(before[path], info))
					got, err := os.ReadFile(path)
					require.NoError(t, err)
					require.Equal(t, bytes[path], string(got))
				}
				var published []string
				require.NoError(t, filepath.WalkDir(dest, func(path string, entry os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if !entry.IsDir() {
						published = append(published, path)
					}
					return nil
				}))
				require.Equal(t, []string{target}, published, "promotion publishes one winner without residual stages or competing copies")
			})
		})
	}
}

func TestOrganizePostSanitizePathBudgetPreservesSourceAndAllowsExactFit(t *testing.T) {
	for _, tc := range []struct {
		name, format, title, folder string
	}{
		{"missing studio uses whole movie ID", "<STUDIO>", "Title", "ABC-001"},
		{"sanitization expands colon", "<TITLE>", "A:B", "A -B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "a.mp4")
			dest := filepath.Join(root, "output")
			payload := []byte("owned video bytes must survive path-budget refusal")
			require.NoError(t, os.WriteFile(source, payload, 0600))
			before, err := os.Stat(source)
			require.NoError(t, err)

			overhead := len(filepath.Join(dest, "X", "a.mp4")) - 1
			limit := overhead + 3
			finalPath := filepath.Join(dest, tc.folder, "a.mp4")
			require.Greater(t, len(finalPath), limit)
			cfg := organizer.Config{
				FolderFormat:  tc.format,
				MaxPathLength: limit,
				OperationMode: operationmode.OperationModeOrganize,
			}
			cmd := organizer.OrganizeCmd{
				Match:     models.FileMatchInfo{Path: source, Name: "a.mp4", MovieID: "ABC-001"},
				Movie:     &models.Movie{ID: "ABC-001", Title: tc.title},
				DestDir:   dest,
				MoveFiles: false,
			}
			result, err := organizer.NewOrganizer(afero.NewOsFs(), &cfg, nil, nil).Organize(context.Background(), cmd)
			require.Nil(t, result)
			require.EqualError(t, err, fmt.Sprintf("path validation failed: path length %d exceeds limit %d", len(finalPath), limit))
			after, err := os.Stat(source)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after))
			require.Equal(t, before.Mode(), after.Mode())
			require.Equal(t, before.ModTime(), after.ModTime())
			got, err := os.ReadFile(source)
			require.NoError(t, err)
			require.Equal(t, payload, got)
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Len(t, entries, 1, "refused planning must not create output or staging artifacts")
			require.Equal(t, "a.mp4", entries[0].Name())

			cfg.MaxPathLength = len(finalPath)
			result, err = organizer.NewOrganizer(afero.NewOsFs(), &cfg, nil, nil).Organize(context.Background(), cmd)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, finalPath, result.NewPath)
			require.Equal(t, filepath.Dir(finalPath), result.FolderPath)
			got, err = os.ReadFile(finalPath)
			require.NoError(t, err)
			require.Equal(t, payload, got)
			got, err = os.ReadFile(source)
			require.NoError(t, err)
			require.Equal(t, payload, got)
			after, err = os.Stat(source)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after), "successful copy must preserve its source")
		})
	}
}

func TestPlanOrganizeSubfolderTemplateContract(t *testing.T) {
	for _, tc := range []struct {
		name, subfolder string
		invalid         bool
	}{
		{name: "unmatched closing conditional", subfolder: "</IF>", invalid: true},
		{name: "valid ID subfolder", subfolder: "<ID>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			root := t.TempDir()
			source := filepath.Join(root, "source", "FIX-001.mp4")
			destination := filepath.Join(root, "destination")
			original := []byte("owned source video bytes")
			require.NoError(t, fs.MkdirAll(filepath.Dir(source), 0755))
			require.NoError(t, afero.WriteFile(fs, source, original, 0644))
			cfg := &organizer.Config{
				OperationMode: operationmode.OperationModeOrganize,
				RenameFile:    true, FileFormat: "<ID>", FolderFormat: "<ID>",
				SubfolderFormat: []string{tc.subfolder},
			}
			org := organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
			plan, err := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{
				Match: models.FileMatchInfo{Path: source, Name: "FIX-001.mp4", Extension: ".mp4", MovieID: "FIX-001"},
				Movie: &models.Movie{ID: "FIX-001", Title: "Fixture"}, DestDir: destination,
			})
			if tc.invalid {
				require.Nil(t, plan)
				require.EqualError(t, err, "failed to generate subfolder from template '</IF>': invalid template conditionals: unexpected closing </IF>")
			} else {
				require.NoError(t, err)
				require.NotNil(t, plan)
				require.Equal(t, source, plan.SourcePath)
				require.Equal(t, filepath.Join(destination, "FIX-001", "FIX-001"), plan.TargetDir)
				require.Equal(t, filepath.Join(plan.TargetDir, "FIX-001.mp4"), plan.TargetPath)
				require.True(t, plan.WillMove)
				require.Empty(t, plan.Conflicts)
			}
			after, readErr := afero.ReadFile(fs, source)
			require.NoError(t, readErr)
			require.Equal(t, original, after, "planning must not alter the source")
			_, statErr := fs.Stat(destination)
			require.True(t, os.IsNotExist(statErr), "planning must not create output: %v", statErr)
		})
	}
}
