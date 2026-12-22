package workflow

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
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

type independentCopyFence struct{ movie *models.Movie }

func (f independentCopyFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f independentCopyFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func TestIndependentCopyIntentBoundary(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false} {
			for _, relocate := range []bool{false, true} {
				for _, kind := range []string{"hardlink"} {
					for _, secondary := range []bool{false, true} {
						t.Run(fmt.Sprintf("%s/move=%v/relocate=%v/%s/secondary=%v", mode, move, relocate, kind, secondary), func(t *testing.T) {
							fs := afero.NewOsFs()
							root := t.TempDir()
							library := filepath.Join(root, "library")
							name := "ABC-123"
							if relocate {
								name = "incoming"
							}
							dir := filepath.Join(library, name)
							require.NoError(t, fs.MkdirAll(dir, 0755))
							base := "ABC-123"
							if kind != "exact" {
								base = "abc-123-source"
							}
							source := filepath.Join(dir, base+".mp4")
							target := filepath.Join(dir, "ABC-123.mp4")
							require.NoError(t, afero.WriteFile(fs, source, []byte("primary"), 0644))
							sources := []string{source}
							if kind == "hardlink" {
								require.NoError(t, os.Link(source, target))
								sources = append(sources, target)
							}
							if secondary {
								for _, suffix := range []string{"-cd2.mp4", ".en.srt"} {
									p := filepath.Join(dir, base+suffix)
									require.NoError(t, afero.WriteFile(fs, p, []byte(suffix), 0644))
									sources = append(sources, p)
								}
							}
							before := map[string]os.FileInfo{}
							for _, p := range sources {
								before[p], _ = fs.Stat(p)
							}
							db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "ledger.sqlite"), LogLevel: "error"})
							require.NoError(t, err)
							defer db.Close()
							require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
							repo := database.NewBatchFileOperationRepository(db)
							movie := models.Movie{ID: "ABC-123", ContentID: "boundary"}
							engine := template.NewEngine()
							mt, err := matcher.NewMatcher(&matcher.Config{})
							require.NoError(t, err)
							org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, engine, mt)
							orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{}, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "boundary", fs, nil, nil), nil, nil)
							cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: mode}
							if f := reflect.ValueOf(&cmd).Elem().FieldByName("PublicationFence"); f.IsValid() {
								f.Set(reflect.ValueOf(independentCopyFence{&movie}))
							}
							result, applyErr := orch.Execute(context.Background(), cmd)
							t.Logf("APPLY err=%v result=%+v", applyErr, result)
							if result != nil {
								t.Logf("ORGANIZE %+v", result.OrganizeResult)
							}
							undo, e := history.NewReverter(fs, repo).RevertBatch(context.Background(), "boundary")
							t.Logf("UNDO err=%v result=%+v", e, undo)
							if undo != nil {
								for _, f := range undo.Outcomes {
									t.Logf("UNDOFILE %+v", f)
								}
							}
							for _, p := range sources {
								now, e := fs.Stat(p)
								same := e == nil && os.SameFile(before[p], now)
								t.Logf("IDENTITY %s exists=%v same=%v", filepath.Base(p), e == nil, same)
							}
							filepath.Walk(library, func(p string, info os.FileInfo, e error) error {
								if e == nil && !info.IsDir() {
									rel, _ := filepath.Rel(library, p)
									b, _ := os.ReadFile(p)
									t.Logf("FINAL %s body=%q", rel, b)
								}
								return nil
							})
							require.NoError(t, applyErr)
							require.NoError(t, e)
							require.Equal(t, 1, undo.Succeeded)
							require.Zero(t, undo.Failed)
							for _, p := range sources {
								now, e := fs.Stat(p)
								require.NoError(t, e)
								require.True(t, os.SameFile(before[p], now))
							}
						})
					}
				}
			}
		}
	}
}

type independentCrashDirectoryLog struct {
	RevertLog
	n       int
	at      int
	after   bool
	tripped bool
}

func (l *independentCrashDirectoryLog) Complete(ctx context.Context, id OperationID, r *ApplyResult) error {
	directory := r != nil && r.OrganizeResult != nil && r.OrganizeResult.DirectoryMove != nil
	if directory {
		l.n++
		if l.n == l.at && !l.after {
			l.tripped = true
			panic("synthetic crash before directory checkpoint")
		}
	}
	e := l.RevertLog.Complete(ctx, id, r)
	if directory && l.n == l.at && l.after && e == nil {
		l.tripped = true
		panic("synthetic crash after directory checkpoint")
	}
	return e
}
func TestIndependentResidentDirectoryCheckpointCrash(t *testing.T) {
	for at := 1; at <= 3; at++ {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("checkpoint=%d/after=%v", at, after), func(t *testing.T) {
				fs := afero.NewOsFs()
				root := t.TempDir()
				library := filepath.Join(root, "library")
				dir := filepath.Join(library, "incoming")
				require.NoError(t, fs.MkdirAll(dir, 0755))
				source := filepath.Join(dir, "abc-123-source.mp4")
				target := filepath.Join(dir, "ABC-123.mp4")
				require.NoError(t, afero.WriteFile(fs, source, []byte("resident"), 0644))
				require.NoError(t, os.Link(source, target))
				primary, e := fs.Stat(source)
				require.NoError(t, e)
				di, e := fs.Stat(dir)
				require.NoError(t, e)
				dsn := filepath.Join(root, "db.sqlite")
				open := func() *database.DB {
					db, e := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
					require.NoError(t, e)
					require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
					return db
				}
				db := open()
				repo := database.NewBatchFileOperationRepository(db)
				log := &independentCrashDirectoryLog{RevertLog: NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "independent-crash", fs, nil, nil), at: at, after: after}
				movie := models.Movie{ID: "ABC-123", ContentID: "independent-crash"}
				engine := template.NewEngine()
				mt, e := matcher.NewMatcher(&matcher.Config{})
				require.NoError(t, e)
				org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}, engine, mt)
				orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{}, engine, log, nil, nil)
				cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeInPlace, PublicationFence: inplaceReviewFence{&movie}}
				func() {
					defer func() {
						if p := recover(); p != nil {
							t.Logf("crash: %v", p)
						}
					}()
					_, e = orch.Execute(context.Background(), cmd)
				}()
				require.True(t, log.tripped)
				require.NoError(t, db.Close())
				db = open()
				defer db.Close()
				repo = database.NewBatchFileOperationRepository(db)
				result, e := history.NewReverter(fs, repo).RevertBatch(context.Background(), "independent-crash")
				require.NoError(t, e)
				t.Logf("Undo %+v", result)
				require.Zero(t, result.Failed)
				if at > 1 || after {
					require.Equal(t, 1, result.Succeeded)
				}
				now, e := fs.Stat(dir)
				require.NoError(t, e)
				require.True(t, os.SameFile(di, now))
				for _, p := range []string{source, target} {
					now, e := fs.Stat(p)
					require.NoError(t, e)
					require.True(t, os.SameFile(primary, now))
				}
			})
		}
	}
}

type independentNFOFence struct{ movie *models.Movie }

func (f independentNFOFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f independentNFOFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}

// Crosses durable DB close/reopen, so recovery cannot rely on the live stage.
// The primary's names are user owned; only the directory and separately moved
// companions can be undone. No expectations require planned-only seats to run.
func TestIndependentResidentDirectoryNFO(t *testing.T) { independentResidentDirectoryNFO(t, false) }
func independentResidentDirectoryNFO(t *testing.T, nativeCase bool) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace} {
		for _, relocate := range []bool{true} {
			for _, failedTerminal := range []bool{false} {
				for _, mutation := range []string{"none"} {
					t.Run(fmt.Sprintf("%s/relocate=%v/failed=%v/%s", mode, relocate, failedTerminal, mutation), func(t *testing.T) {
						if nativeCase && mutation != "none" && mutation != "replace-directory" && mutation != "occupy-original-directory" {
							t.Skip("case aliases are one directory entry; hardlink mutation expectations do not apply")
						}
						physicalMove := mode == operationmode.OperationModeInPlace && relocate
						if !physicalMove && (mutation == "replace-directory" || mutation == "occupy-original-directory") {
							t.Skip("directory-only boundary")
						}
						fs := afero.NewOsFs()
						root := t.TempDir()
						library := filepath.Join(root, "library")
						name := "ABC-123"
						if relocate {
							name = "incoming"
						}
						dir := filepath.Join(library, name)
						require.NoError(t, fs.MkdirAll(dir, 0755))
						oldNFO := []byte("<movie><title>before</title></movie>")
						require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "movie.nfo"), oldNFO, 0644))
						sourceBase := "abc-123-source"
						if nativeCase {
							sourceBase = "abc-123"
						}
						source := filepath.Join(dir, sourceBase+".mp4")
						target := filepath.Join(dir, "ABC-123.mp4")
						require.NoError(t, afero.WriteFile(fs, source, []byte("resident video"), 0644))
						if nativeCase {
							a, e := statResidentTestIdentity(t, fs, source)
							require.NoError(t, e)
							b, e := statResidentTestIdentity(t, fs, target)
							if e != nil || !sameResidentTestIdentity(a, b) {
								t.Skip("fixture volume is case-sensitive")
							}
						} else {
							require.NoError(t, os.Link(source, target))
						}
						primaryBefore, err := statResidentTestIdentity(t, fs, source)
						require.NoError(t, err)
						directoryBefore, err := statResidentTestIdentity(t, fs, dir)
						require.NoError(t, err)
						companions := map[string]string{sourceBase + "-cd2.mp4": "part two", sourceBase + ".en.srt": "subtitle"}
						companionBefore := map[string]os.FileInfo{}
						for name, body := range companions {
							p := filepath.Join(dir, name)
							require.NoError(t, afero.WriteFile(fs, p, []byte(body), 0644))
							companionBefore[name], err = statResidentTestIdentity(t, fs, p)
							require.NoError(t, err)
						}
						dsn := filepath.Join(root, "ledger.sqlite")
						openDB := func() *database.DB {
							db, e := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
							require.NoError(t, e)
							require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
							return db
						}
						db := openDB()
						repo := database.NewBatchFileOperationRepository(db)
						movie := models.Movie{ID: "ABC-123", ContentID: "independent-inplace"}
						engine := template.NewEngine()
						mt, err := matcher.NewMatcher(&matcher.Config{})
						require.NoError(t, err)
						org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, engine, mt)
						log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "independent-inplace", fs, nil, nil)
						gen := nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: engine})
						orch := newApplyOrchestrator(fs, org, nil, gen, ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}}, engine, log, nil, nil)
						cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, PublicationFence: independentNFOFence{&movie}}
						cmd.GenerateNFO = true
						cmd.OverwriteExistingMedia = true
						result, err := orch.Execute(context.Background(), cmd)
						require.NoError(t, err)
						require.NotNil(t, result.OrganizeResult)
						require.Equal(t, physicalMove, result.OrganizeResult.InPlaceRenamed)
						publishedDir := dir
						if physicalMove {
							publishedDir = filepath.Join(library, "ABC-123")
						}
						di, err := statResidentTestIdentity(t, fs, publishedDir)
						require.NoError(t, err)
						require.True(t, sameResidentTestIdentity(directoryBefore, di), "directory must physically relocate, not be recreated")
						for _, name := range []string{sourceBase + ".mp4", "ABC-123.mp4"} {
							now, e := statResidentTestIdentity(t, fs, filepath.Join(publishedDir, name))
							require.NoError(t, e)
							require.True(t, sameResidentTestIdentity(primaryBefore, now))
						}
						// The alias lane has a real renaming plan, so normal companions should run.
						require.FileExists(t, filepath.Join(publishedDir, "ABC-123-cd2.mp4"))
						require.FileExists(t, filepath.Join(publishedDir, "ABC-123.eng.srt"))
						if failedTerminal {
							require.NoError(t, log.CompleteFailed(context.Background(), result.OperationID, result))
						}
						deleted := map[string]bool{}
						foreign := map[string]os.FileInfo{}
						for _, name := range []string{sourceBase + ".mp4", "ABC-123.mp4"} {
							which := "source"
							if name == "ABC-123.mp4" {
								which = "target"
							}
							p := filepath.Join(publishedDir, name)
							if mutation == "delete-"+which || mutation == "delete-both" {
								require.NoError(t, fs.Remove(p))
								deleted[name] = true
							}
							if mutation == "replace-"+which {
								require.NoError(t, fs.Remove(p))
								require.NoError(t, afero.WriteFile(fs, p, []byte("foreign "+which), 0644))
								foreign[name], err = statResidentTestIdentity(t, fs, p)
								require.NoError(t, err)
							}
						}
						savedDir := publishedDir + ".saved"
						if mutation == "replace-directory" {
							require.NoError(t, fs.Rename(publishedDir, savedDir))
							require.NoError(t, fs.MkdirAll(publishedDir, 0755))
							require.NoError(t, afero.WriteFile(fs, filepath.Join(publishedDir, "foreign.txt"), []byte("foreign directory"), 0644))
						}
						if mutation == "occupy-original-directory" {
							require.NoError(t, fs.MkdirAll(dir, 0755))
							require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "foreign.txt"), []byte("old directory occupant"), 0644))
						}
						require.NoError(t, db.Close())
						db = openDB()
						defer db.Close()
						repo = database.NewBatchFileOperationRepository(db)
						undo, err := history.NewReverter(fs, repo).RevertBatch(context.Background(), "independent-inplace")
						require.NoError(t, err)
						require.NotNil(t, undo)
						if mutation == "replace-directory" || mutation == "occupy-original-directory" {
							require.Zero(t, undo.Succeeded)
							require.Greater(t, undo.Failed+undo.Skipped, 0)
							if mutation == "replace-directory" {
								b, e := afero.ReadFile(fs, filepath.Join(publishedDir, "foreign.txt"))
								require.NoError(t, e)
								require.Equal(t, "foreign directory", string(b))
								saved, e := statResidentTestIdentity(t, fs, savedDir)
								require.NoError(t, e)
								require.True(t, sameResidentTestIdentity(directoryBefore, saved))
							} else {
								b, e := afero.ReadFile(fs, filepath.Join(dir, "foreign.txt"))
								require.NoError(t, e)
								require.Equal(t, "old directory occupant", string(b))
								saved, e := statResidentTestIdentity(t, fs, publishedDir)
								require.NoError(t, e)
								require.True(t, sameResidentTestIdentity(directoryBefore, saved))
							}
							return
						}
						require.Equal(t, 1, undo.Succeeded)
						require.Zero(t, undo.Failed)
						di, err = statResidentTestIdentity(t, fs, dir)
						require.NoError(t, err)
						require.True(t, sameResidentTestIdentity(directoryBefore, di))
						for _, name := range []string{sourceBase + ".mp4", "ABC-123.mp4"} {
							p := filepath.Join(dir, name)
							now, e := statResidentTestIdentity(t, fs, p)
							if deleted[name] {
								require.True(t, os.IsNotExist(e), "Undo resurrected deleted alias %s", name)
								continue
							}
							require.NoError(t, e)
							want := primaryBefore
							if f, ok := foreign[name]; ok {
								want = f
							}
							require.True(t, sameResidentTestIdentity(want, now), "Undo touched user-owned primary %s", name)
						}
						for name, body := range companions {
							p := filepath.Join(dir, name)
							b, e := afero.ReadFile(fs, p)
							require.NoError(t, e)
							require.Equal(t, body, string(b))
							now, e := statResidentTestIdentity(t, fs, p)
							require.NoError(t, e)
							require.True(t, sameResidentTestIdentity(companionBefore[name], now))
						}
						b, e := afero.ReadFile(fs, filepath.Join(dir, "movie.nfo"))
						require.NoError(t, e)
						require.Equal(t, oldNFO, b)
						if physicalMove {
							_, e = statResidentTestIdentity(t, fs, publishedDir)
							require.True(t, os.IsNotExist(e), "Undo recreated moved directory for NFO")
						}
						_, err = history.NewReverter(fs, repo).RevertBatch(context.Background(), "independent-inplace")
						require.ErrorIs(t, err, history.ErrBatchAlreadyReverted)
					})
				}
			}
		}
	}
}

type inplaceReviewFence struct{ movie *models.Movie }

func (f inplaceReviewFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f inplaceReviewFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}

// Crosses durable DB close/reopen, so recovery cannot rely on the live stage.
// The primary's names are user owned; only the directory and separately moved
// companions can be undone. No expectations require planned-only seats to run.
func TestIndependentInPlaceResidentDirectoryUndo(t *testing.T) {
	independentInPlaceResidentDirectoryUndo(t, false)
}
func TestIndependentNativeWindowsCaseAliasDirectoryUndo(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("native Windows case-insensitive filesystem required")
	}
	independentInPlaceResidentDirectoryUndo(t, true)
}
func independentInPlaceResidentDirectoryUndo(t *testing.T, nativeCase bool) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, relocate := range []bool{false, true} {
			for _, failedTerminal := range []bool{false, true} {
				for _, mutation := range []string{"none", "delete-source", "delete-target", "delete-both", "replace-source", "replace-target", "replace-directory", "occupy-original-directory"} {
					t.Run(fmt.Sprintf("%s/relocate=%v/failed=%v/%s", mode, relocate, failedTerminal, mutation), func(t *testing.T) {
						if nativeCase && mutation != "none" && mutation != "replace-directory" && mutation != "occupy-original-directory" {
							t.Skip("case aliases are one directory entry; hardlink mutation expectations do not apply")
						}
						physicalMove := mode == operationmode.OperationModeInPlace && relocate
						if !physicalMove && (mutation == "replace-directory" || mutation == "occupy-original-directory") {
							t.Skip("directory-only boundary")
						}
						fs := afero.NewOsFs()
						root := t.TempDir()
						library := filepath.Join(root, "library")
						name := "ABC-123"
						if relocate {
							name = "incoming"
						}
						dir := filepath.Join(library, name)
						require.NoError(t, fs.MkdirAll(dir, 0755))
						sourceBase := "abc-123-source"
						if nativeCase {
							sourceBase = "abc-123"
						}
						source := filepath.Join(dir, sourceBase+".mp4")
						target := filepath.Join(dir, "ABC-123.mp4")
						require.NoError(t, afero.WriteFile(fs, source, []byte("resident video"), 0644))
						if nativeCase {
							a, e := statResidentTestIdentity(t, fs, source)
							require.NoError(t, e)
							b, e := statResidentTestIdentity(t, fs, target)
							if e != nil || !sameResidentTestIdentity(a, b) {
								t.Skip("fixture volume is case-sensitive")
							}
						} else {
							require.NoError(t, os.Link(source, target))
						}
						primaryBefore, err := statResidentTestIdentity(t, fs, source)
						require.NoError(t, err)
						directoryBefore, err := statResidentTestIdentity(t, fs, dir)
						require.NoError(t, err)
						companions := map[string]string{sourceBase + "-cd2.mp4": "part two", sourceBase + ".en.srt": "subtitle"}
						companionBefore := map[string]os.FileInfo{}
						for name, body := range companions {
							p := filepath.Join(dir, name)
							require.NoError(t, afero.WriteFile(fs, p, []byte(body), 0644))
							companionBefore[name], err = statResidentTestIdentity(t, fs, p)
							require.NoError(t, err)
						}
						dsn := filepath.Join(root, "ledger.sqlite")
						openDB := func() *database.DB {
							db, e := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
							require.NoError(t, e)
							require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
							return db
						}
						db := openDB()
						repo := database.NewBatchFileOperationRepository(db)
						movie := models.Movie{ID: "ABC-123", ContentID: "independent-inplace"}
						engine := template.NewEngine()
						mt, err := matcher.NewMatcher(&matcher.Config{})
						require.NoError(t, err)
						org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: mode}, engine, mt)
						log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "independent-inplace", fs, nil, nil)
						orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{}, engine, log, nil, nil)
						cmd := ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, PublicationFence: inplaceReviewFence{&movie}}
						result, err := orch.Execute(context.Background(), cmd)
						require.NoError(t, err)
						require.NotNil(t, result.OrganizeResult)
						require.Equal(t, physicalMove, result.OrganizeResult.InPlaceRenamed)
						publishedDir := dir
						if physicalMove {
							publishedDir = filepath.Join(library, "ABC-123")
						}
						di, err := statResidentTestIdentity(t, fs, publishedDir)
						require.NoError(t, err)
						require.True(t, sameResidentTestIdentity(directoryBefore, di), "directory must physically relocate, not be recreated")
						for _, name := range []string{sourceBase + ".mp4", "ABC-123.mp4"} {
							now, e := statResidentTestIdentity(t, fs, filepath.Join(publishedDir, name))
							require.NoError(t, e)
							require.True(t, sameResidentTestIdentity(primaryBefore, now))
						}
						// The alias lane has a real renaming plan, so normal companions should run.
						require.FileExists(t, filepath.Join(publishedDir, "ABC-123-cd2.mp4"))
						require.FileExists(t, filepath.Join(publishedDir, "ABC-123.eng.srt"))
						if failedTerminal {
							seedFailedHistoryStatus(t, repo, result.OperationID)
						}
						deleted := map[string]bool{}
						foreign := map[string]os.FileInfo{}
						for _, name := range []string{sourceBase + ".mp4", "ABC-123.mp4"} {
							which := "source"
							if name == "ABC-123.mp4" {
								which = "target"
							}
							p := filepath.Join(publishedDir, name)
							if mutation == "delete-"+which || mutation == "delete-both" {
								require.NoError(t, fs.Remove(p))
								deleted[name] = true
							}
							if mutation == "replace-"+which {
								require.NoError(t, fs.Remove(p))
								require.NoError(t, afero.WriteFile(fs, p, []byte("foreign "+which), 0644))
								foreign[name], err = statResidentTestIdentity(t, fs, p)
								require.NoError(t, err)
							}
						}
						savedDir := publishedDir + ".saved"
						if mutation == "replace-directory" {
							require.NoError(t, fs.Rename(publishedDir, savedDir))
							require.NoError(t, fs.MkdirAll(publishedDir, 0755))
							require.NoError(t, afero.WriteFile(fs, filepath.Join(publishedDir, "foreign.txt"), []byte("foreign directory"), 0644))
						}
						if mutation == "occupy-original-directory" {
							require.NoError(t, fs.MkdirAll(dir, 0755))
							require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "foreign.txt"), []byte("old directory occupant"), 0644))
						}
						require.NoError(t, db.Close())
						db = openDB()
						defer db.Close()
						repo = database.NewBatchFileOperationRepository(db)
						undo, err := history.NewReverter(fs, repo).RevertBatch(context.Background(), "independent-inplace")
						require.NoError(t, err)
						require.NotNil(t, undo)
						if mutation == "replace-directory" || mutation == "occupy-original-directory" {
							require.Zero(t, undo.Succeeded)
							require.Greater(t, undo.Failed+undo.Skipped, 0)
							if mutation == "replace-directory" {
								b, e := afero.ReadFile(fs, filepath.Join(publishedDir, "foreign.txt"))
								require.NoError(t, e)
								require.Equal(t, "foreign directory", string(b))
								saved, e := statResidentTestIdentity(t, fs, savedDir)
								require.NoError(t, e)
								require.True(t, sameResidentTestIdentity(directoryBefore, saved))
							} else {
								b, e := afero.ReadFile(fs, filepath.Join(dir, "foreign.txt"))
								require.NoError(t, e)
								require.Equal(t, "old directory occupant", string(b))
								saved, e := statResidentTestIdentity(t, fs, publishedDir)
								require.NoError(t, e)
								require.True(t, sameResidentTestIdentity(directoryBefore, saved))
							}
							return
						}
						require.Equal(t, 1, undo.Succeeded)
						require.Zero(t, undo.Failed)
						di, err = statResidentTestIdentity(t, fs, dir)
						require.NoError(t, err)
						require.True(t, sameResidentTestIdentity(directoryBefore, di))
						for _, name := range []string{sourceBase + ".mp4", "ABC-123.mp4"} {
							p := filepath.Join(dir, name)
							now, e := statResidentTestIdentity(t, fs, p)
							if deleted[name] {
								require.True(t, os.IsNotExist(e), "Undo resurrected deleted alias %s", name)
								continue
							}
							require.NoError(t, e)
							want := primaryBefore
							if f, ok := foreign[name]; ok {
								want = f
							}
							require.True(t, sameResidentTestIdentity(want, now), "Undo touched user-owned primary %s", name)
						}
						for name, body := range companions {
							p := filepath.Join(dir, name)
							b, e := afero.ReadFile(fs, p)
							require.NoError(t, e)
							require.Equal(t, body, string(b))
							now, e := statResidentTestIdentity(t, fs, p)
							require.NoError(t, e)
							require.True(t, sameResidentTestIdentity(companionBefore[name], now))
						}
						_, err = history.NewReverter(fs, repo).RevertBatch(context.Background(), "independent-inplace")
						require.ErrorIs(t, err, history.ErrBatchAlreadyReverted)
					})
				}
			}
		}
	}
}

func TestPrimaryUndoCompositionPreservesPublicationProofs(t *testing.T) {
	mode := uint32(0400)
	proof := models.DeleteEntry{Path: "/out/subtitle.srt", RecoveryPublication: true, IdentityStrong: true, IdentityMode: &mode, IdentityDev: 7, IdentityIno: 11, IdentitySize: 23, IdentityModUnix: 1700000000}
	undo := &models.PrimaryUndo{Token: "primary-attempt", State: "published", Source: "/out/video.mkv", Destination: "/in/video.mkv"}
	for _, resident := range []bool{false, true} {
		for _, payload := range []string{"", `{"delete":["/out/new.nfo"]}`} {
			prior := models.GeneratedFilesJSON{PrimaryUndo: undo, PrimaryResident: resident, MoveBack: []models.FileMove{{NewPath: proof.Path, OriginalPath: "/in/subtitle.srt", Proof: &proof}}, PlannedDeletes: []models.DeleteEntry{{Path: "/out/unproven.jpg", RecoveryUnproven: true}}}
			merged, err := models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(prior), payload, false))
			require.NoError(t, err)
			require.Equal(t, undo, merged.PrimaryUndo)
			require.Equal(t, resident, merged.PrimaryResident)
			require.Equal(t, prior.MoveBack, merged.MoveBack)
			require.Equal(t, prior.PlannedDeletes, merged.PlannedDeletes)
		}
	}
	prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: undo})
	recovery := &models.PublicationRecovery{Managed: []string{proof.Path}, Moves: []models.FileMove{{NewPath: proof.Path, OriginalPath: "/in/subtitle.srt", Proof: &proof}}}
	next, persist, _, err := completionLedgerMergeOpt(prior, "", "", false, recovery)
	require.NoError(t, err)
	require.True(t, persist)
	require.Equal(t, undo, next.PrimaryUndo)
	require.Equal(t, recovery.Moves, next.MoveBack)
	require.Equal(t, &mode, next.MoveBack[0].Proof.IdentityMode)
}

func TestPrimaryUndoDirectoryCompositionPreservesEveryClaim(t *testing.T) {
	mode := uint32(0400)
	proof := models.DeleteEntry{Path: "/current/published.srt", RecoveryPublication: true, IdentityStrong: true, IdentityMode: &mode, IdentityDev: 7, IdentityIno: 11}
	undo := &models.PrimaryUndo{Token: "synthetic-attempt", State: "published", Source: "/current/video.mkv", Destination: "/original/video.mkv"}
	directory := &models.DirectoryMove{Original: "/original", Locations: []string{"/current", "/scratch"}, Device: 3, Inode: 9}
	for _, primary := range []*models.PrimaryUndo{nil, undo} {
		for _, resident := range []bool{false, true} {
			for _, payload := range []string{"", `{"delete":["/current/new.nfo"]}`, `{"directory_move":{"original":"/original","locations":["/current","/next"],"device":3,"inode":9}}`} {
				prior := models.GeneratedFilesJSON{PrimaryUndo: primary, PrimaryResident: resident, DirectoryMove: directory, MoveBack: []models.FileMove{{OriginalPath: "/original/published.srt", NewPath: proof.Path, Proof: &proof}}, PlannedDeletes: []models.DeleteEntry{{Path: "/current/unknown.jpg", RecoveryUnproven: true}}}
				merged, err := models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(prior), payload, false))
				require.NoError(t, err)
				require.Equal(t, primary, merged.PrimaryUndo)
				require.Equal(t, resident, merged.PrimaryResident)
				require.Equal(t, directory.Original, merged.DirectoryMove.Original)
				require.Equal(t, directory.Device, merged.DirectoryMove.Device)
				require.Equal(t, directory.Inode, merged.DirectoryMove.Inode)
				require.Subset(t, merged.DirectoryMove.Locations, directory.Locations)
				require.Equal(t, prior.MoveBack, merged.MoveBack)
				require.Equal(t, prior.PlannedDeletes, merged.PlannedDeletes)
				// Contradictory rows are retained for history's refusal, never
				// normalized by silently dropping either ownership claim.
			}
		}
	}
	prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: undo, PrimaryResident: true, DirectoryMove: directory})
	recovery := &models.PublicationRecovery{Managed: []string{proof.Path}, Moves: []models.FileMove{{NewPath: proof.Path, OriginalPath: "/original/published.srt", Proof: &proof}}}
	next, persist, _, err := completionLedgerMergeOpt(prior, "", "", false, recovery)
	require.NoError(t, err)
	require.True(t, persist)
	require.Equal(t, undo, next.PrimaryUndo)
	require.True(t, next.PrimaryResident)
	require.Equal(t, directory, next.DirectoryMove)
	require.Equal(t, recovery.Moves, next.MoveBack)
	require.Equal(t, &mode, next.MoveBack[0].Proof.IdentityMode)
}

func TestPrimaryUndoJournalSurvivesCompletionMerge(t *testing.T) {
	proof := &models.PrimaryUndo{Token: "test-attempt", State: "published", Source: "/library/movie.mkv", Destination: "/incoming/movie.mkv"}
	for _, payload := range []string{"", `{"delete":["/library/new.nfo"]}`} {
		prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryUndo: proof})
		next, err := models.ParseGeneratedFiles(mergeReplacementLedgerIntents(prior, payload, false))
		require.NoError(t, err)
		require.Equal(t, proof, next.PrimaryUndo)
	}
}

// The publisher and Undo use independent SQLite pools. Undo admission does
// not acquire the publisher's workflow journal mutex; the barriers exercise
// their durable transaction ordering. No sleep, external service, or mocked
// durable journal is involved.
type durableAdmissionFixture struct {
	db                  *database.DB
	repo, publisherRepo *database.BatchFileOperationRepository
	fs                  afero.Fs
	log                 RevertLog
	row                 *models.BatchFileOperation
	id                  OperationID
	primary, artifact   string
	replaced, backup    string
}

func newDurableAdmissionFixture(t *testing.T, replacement bool) *durableAdmissionFixture {
	t.Helper()
	db, dsn := pr260ArtifactDB(t)
	publisherDB, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = publisherDB.Close() })
	f := &durableAdmissionFixture{db: db, repo: database.NewBatchFileOperationRepository(db), publisherRepo: database.NewBatchFileOperationRepository(publisherDB), fs: afero.NewOsFs()}
	root := t.TempDir()
	f.primary = filepath.Join(root, "resident.mp4")
	f.artifact = filepath.Join(root, "installed.srt")
	require.NoError(t, afero.WriteFile(f.fs, f.primary, []byte("resident primary"), 0644))
	require.NoError(t, afero.WriteFile(f.fs, f.artifact, []byte("installed subtitle"), 0644))
	info, err := f.fs.Stat(f.artifact)
	require.NoError(t, err)
	dev, ino, strong := fsutil.BoundObjectIdentity(f.fs, f.artifact, info)
	require.True(t, strong)
	ledger := models.GeneratedFilesJSON{PrimaryResident: true, PlannedDeletes: []models.DeleteEntry{{
		Path: f.artifact, RecoveryPublication: true, IdentityPinned: true, IdentityStrong: true,
		IdentityDev: dev, IdentityIno: ino, IdentitySize: info.Size(), IdentityModUnix: info.ModTime().Unix(),
	}}}
	if replacement {
		f.replaced = filepath.Join(root, "poster.jpg")
		// A legacy explicit backup path keeps the pre-revert directory sweep
		// read-only; recognizable .dlbak names get their own test below.
		f.backup = filepath.Join(root, "poster.prior")
		require.NoError(t, afero.WriteFile(f.fs, f.replaced, []byte("installed poster"), 0644))
		require.NoError(t, afero.WriteFile(f.fs, f.backup, []byte("prior poster"), 0644))
		installed, err := f.fs.Stat(f.replaced)
		require.NoError(t, err)
		backup, err := f.fs.Stat(f.backup)
		require.NoError(t, err)
		ledger.Replacements = []models.ReplacementEntry{{Destination: f.replaced, Backup: f.backup, DestSeq: 1, Installed: true,
			InstalledSize: installed.Size(), InstalledModUnix: installed.ModTime().Unix(), InstalledSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("installed poster"))),
			BackupSize: backup.Size(), BackupModUnix: backup.ModTime().Unix(), BackupSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("prior poster"))),
		}}
	}
	f.row = &models.BatchFileOperation{BatchJobID: "durable-admission", MovieID: "ADMISSION-001", OriginalPath: f.primary, OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(ledger)}
	require.NoError(t, f.repo.Create(t.Context(), f.row))
	f.id = strconv.FormatUint(uint64(f.row.ID), 10)
	f.log = NewDBRevertLog(f.publisherRepo, NewRevertLogConfig(true, nil), f.row.BatchJobID, f.fs, nil, nil)
	return f
}

func (f *durableAdmissionFixture) completion(pending, finalized bool) *ApplyResult {
	return &ApplyResult{PublicationPending: pending, PublicationFinalized: finalized, Movie: &models.Movie{ID: f.row.MovieID}, OrganizeResult: &organizer.OrganizeResult{PrimaryResident: true, OriginalPath: f.primary, NewPath: f.primary}}
}

func (f *durableAdmissionFixture) assertUntouched(t *testing.T) {
	t.Helper()
	require.Equal(t, "resident primary", string(mustReadStagedTxn(t, f.fs, f.primary)))
	require.Equal(t, "installed subtitle", string(mustReadStagedTxn(t, f.fs, f.artifact)))
	if f.backup != "" {
		require.Equal(t, "prior poster", string(mustReadStagedTxn(t, f.fs, f.backup)))
		require.Equal(t, "installed poster", string(mustReadStagedTxn(t, f.fs, f.replaced)))
	}
}

func (f *durableAdmissionFixture) assertReverted(t *testing.T) {
	t.Helper()
	require.Equal(t, "resident primary", string(mustReadStagedTxn(t, f.fs, f.primary)))
	_, err := f.fs.Stat(f.artifact)
	require.ErrorIs(t, err, os.ErrNotExist)
	if f.backup != "" {
		require.Equal(t, "prior poster", string(mustReadStagedTxn(t, f.fs, f.replaced)))
		_, err = f.fs.Stat(f.backup)
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Empty(t, p3Ledger(t, f.publisherRepo, f.id).Replacements)
	}
}

type durableAdmissionBarrierRepo struct {
	database.BatchFileOperationRepositoryInterface
	readReady chan *models.BatchFileOperation
	beforeTx  chan struct{}
	afterTx   chan struct{}
	resume    chan struct{}
	once      sync.Once
}

func (r *durableAdmissionBarrierRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	row, err := r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
	if err == nil && r.readReady != nil {
		r.once.Do(func() { r.readReady <- row; <-r.resume })
	}
	return row, err
}

func (r *durableAdmissionBarrierRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if r.beforeTx != nil {
		r.once.Do(func() { close(r.beforeTx); <-r.resume })
	}
	err := r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
	if err == nil && r.afterTx != nil {
		r.once.Do(func() { close(r.afterTx); <-r.resume })
	}
	return err
}

type durableAdmissionUndoResult struct {
	result *history.RevertBatchResult
	err    error
}

func runDurableAdmissionUndo(ctx context.Context, fs afero.Fs, repo database.BatchFileOperationRepositoryInterface, job string) <-chan durableAdmissionUndoResult {
	done := make(chan durableAdmissionUndoResult, 1)
	go func() {
		defer close(done)
		result, err := history.NewReverter(fs, repo).RevertBatch(ctx, job)
		done <- durableAdmissionUndoResult{result: result, err: err}
	}()
	return done
}

func TestDurableUndoAdmissionPublicationCommitsAfterStaleRead(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%v", replacement), func(t *testing.T) {
			f := newDurableAdmissionFixture(t, replacement)
			untouched := &publicationNoMutationFS{Fs: f.fs}
			repo := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, readReady: make(chan *models.BatchFileOperation, 1), resume: make(chan struct{})}
			var release sync.Once
			done := runDurableAdmissionUndo(t.Context(), untouched, repo, f.row.BatchJobID)
			defer func() {
				release.Do(func() { close(repo.resume) })
				for range done {
				}
			}()
			var stale *models.BatchFileOperation
			select {
			case stale = <-repo.readReady:
			case outcome := <-done:
				t.Fatalf("Undo returned before its stale-read barrier: %+v", outcome)
			}
			ledger, err := models.ParseGeneratedFiles(stale.GeneratedFiles)
			require.NoError(t, err)
			require.False(t, ledger.PublicationPending)
			require.False(t, ledger.UndoStarted)
			require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(true, false)))
			held := p3Ledger(t, f.publisherRepo, f.id)
			require.True(t, held.PublicationPending)
			require.False(t, held.UndoStarted)
			release.Do(func() { close(repo.resume) })
			outcome := <-done
			require.NoError(t, outcome.err)
			require.Equal(t, 1, outcome.result.Failed)
			require.Contains(t, outcome.result.Outcomes[0].Error, "publication reconciliation is pending")
			require.Zero(t, untouched.writes, "stale read must not authorize any filesystem mutation")
			f.assertUntouched(t)
			require.Equal(t, held, p3Ledger(t, f.publisherRepo, f.id))
			// Only a durable finalization reopens Undo after publication wins.
			require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(false, true)))
			retried, err := history.NewReverter(f.fs, f.repo).RevertBatch(t.Context(), f.row.BatchJobID)
			require.NoError(t, err)
			require.Equal(t, 1, retried.Succeeded)
			require.Zero(t, retried.Failed)
			f.assertReverted(t)
		})
	}
}

func TestDurableUndoAdmissionRejectsCheckpointWhileStatusApplied(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%v", replacement), func(t *testing.T) {
			f := newDurableAdmissionFixture(t, replacement)
			refusingFS := &publicationNoMutationFS{Fs: f.fs}
			repo := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, afterTx: make(chan struct{}), resume: make(chan struct{})}
			var release sync.Once
			done := runDurableAdmissionUndo(t.Context(), refusingFS, repo, f.row.BatchJobID)
			defer func() {
				release.Do(func() { close(repo.resume) })
				for range done {
				}
			}()
			select {
			case <-repo.afterTx: // the real SQLite transaction has already COMMITted
			case outcome := <-done:
				t.Fatalf("Undo returned before its admission-commit barrier: %+v", outcome)
			}
			admitted, err := f.publisherRepo.FindByID(t.Context(), f.row.ID)
			require.NoError(t, err)
			require.Equal(t, models.RevertStatusApplied, admitted.RevertStatus)
			require.True(t, p3Ledger(t, f.publisherRepo, f.id).UndoStarted)
			require.Zero(t, refusingFS.writes, "Undo admission commits before its first filesystem write")
			checkpoint := f.completion(true, false)
			require.ErrorContains(t, f.log.Complete(t.Context(), f.id, checkpoint), "admitted to Undo")
			// The rejected checkpoint's failure path must not resurrect a stale
			// Delete contribution, including when Pending is false on that call.
			late := f.completion(false, false)
			late.DownloadPaths = []string{f.artifact}
			require.ErrorContains(t, f.log.CompleteFailed(t.Context(), f.id, late), "admitted to Undo")
			unchanged, err := f.publisherRepo.FindByID(t.Context(), f.row.ID)
			require.NoError(t, err)
			require.Equal(t, admitted.GeneratedFiles, unchanged.GeneratedFiles)
			require.Equal(t, models.RevertStatusApplied, unchanged.RevertStatus)
			release.Do(func() { close(repo.resume) })
			outcome := <-done
			require.NoError(t, outcome.err)
			require.Equal(t, 1, outcome.result.Failed)
			require.Positive(t, refusingFS.writes, "the admitted Undo reached the injected filesystem refusal")
			f.assertUntouched(t)
			require.True(t, p3Ledger(t, f.publisherRepo, f.id).UndoStarted)
			// A newly constructed Reverter on the other connection can retry
			// an admitted but failed Undo without reopening publication.
			retried, err := history.NewReverter(f.fs, f.publisherRepo).RevertBatch(t.Context(), f.row.BatchJobID)
			require.NoError(t, err)
			require.Equal(t, 1, retried.Succeeded)
			require.Zero(t, retried.Failed)
			f.assertReverted(t)
			terminal, err := f.publisherRepo.FindByID(t.Context(), f.row.ID)
			require.NoError(t, err)
			require.True(t, p3Ledger(t, f.publisherRepo, f.id).UndoStarted)
			require.ErrorContains(t, f.log.Complete(t.Context(), f.id, late), "admitted to Undo")
			require.ErrorContains(t, f.log.CompleteFailed(t.Context(), f.id, late), "admitted to Undo")
			after, err := f.publisherRepo.FindByID(t.Context(), f.row.ID)
			require.NoError(t, err)
			require.Equal(t, terminal.GeneratedFiles, after.GeneratedFiles, "completed Undo claims cannot be resurrected")
			require.Equal(t, models.RevertStatusReverted, after.RevertStatus)
		})
	}
}

func TestDurableUndoAdmissionFailurePrecedesFilesystemMutation(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		for _, failure := range []string{"callback", "commit"} {
			t.Run(fmt.Sprintf("replacement=%v/%s", replacement, failure), func(t *testing.T) {
				f := newDurableAdmissionFixture(t, replacement)
				var repo database.BatchFileOperationRepositoryInterface = f.repo
				callbackErr := errors.New("injected Undo admission callback failure")
				attempted := false
				callback := &hookJournalRepo{
					BatchFileOperationRepositoryInterface: f.repo,
					onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
						return f.repo.UpdateJournalInTx(ctx, id, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
							next, persist, err := fn(current)
							if err != nil {
								return next, persist, err
							}
							attempted = persist && next.UndoStarted
							return next, persist, callbackErr
						})
					},
				}
				var commits atomic.Int32
				clearHook := func() {}
				if failure == "callback" {
					repo = callback
				} else {
					// Reject the native SQLite COMMIT itself, after its UPDATE
					// succeeds. A single-connection pool pins the installed hook
					// to the same connection used by UpdateJournalInTx.
					sqlDB, err := f.db.DB.DB()
					require.NoError(t, err)
					sqlDB.SetMaxOpenConns(1)
					sqlDB.SetMaxIdleConns(1)
					setHook := func(hook func() int) {
						conn, err := sqlDB.Conn(context.Background())
						require.NoError(t, err)
						require.NoError(t, conn.Raw(func(raw any) error { raw.(*sqlite3.SQLiteConn).RegisterCommitHook(hook); return nil }))
						require.NoError(t, conn.Close())
					}
					setHook(func() int { commits.Add(1); return 1 })
					clearHook = func() { setHook(nil) }
					defer clearHook()
				}
				untouched := &publicationNoMutationFS{Fs: f.fs}
				result, err := history.NewReverter(untouched, repo).RevertBatch(t.Context(), f.row.BatchJobID)
				require.NoError(t, err)
				require.Equal(t, 1, result.Failed)
				require.Zero(t, untouched.writes)
				if failure == "callback" {
					require.True(t, attempted, "failure follows the real admission callback")
					require.Contains(t, result.Outcomes[0].Error, callbackErr.Error())
				} else {
					require.Equal(t, int32(1), commits.Load(), "native SQLite commit hook rejected the admission write")
				}
				stored, err := f.publisherRepo.FindByID(t.Context(), f.row.ID)
				require.NoError(t, err)
				require.Equal(t, f.row.GeneratedFiles, stored.GeneratedFiles)
				require.Equal(t, models.RevertStatusApplied, stored.RevertStatus)
				f.assertUntouched(t)
				clearHook()
				retried, err := history.NewReverter(f.fs, f.repo).RevertBatch(t.Context(), f.row.BatchJobID)
				require.NoError(t, err)
				require.Equal(t, 1, retried.Succeeded)
				require.Zero(t, retried.Failed)
				f.assertReverted(t)
			})
		}
	}
}

func TestDurableUndoAdmissionPreSweepCannotRestoreAfterCheckpoint(t *testing.T) {
	f := newDurableAdmissionFixture(t, true)
	recognizable := f.replaced + ".dlbak.0123456789abcdef"
	require.NoError(t, f.fs.Rename(f.backup, recognizable))
	f.backup = recognizable
	require.NoError(t, f.fs.Remove(f.replaced))
	require.NoError(t, f.repo.UpdateJournalInTx(t.Context(), f.row.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		ledger, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		ledger.Replacements[0].Backup = recognizable
		ledger.Replacements[0].Installed = false // provable pre-install crash window
		return ledger, true, err
	}))
	repo := &durableAdmissionBarrierRepo{BatchFileOperationRepositoryInterface: f.repo, beforeTx: make(chan struct{}), resume: make(chan struct{})}
	var release sync.Once
	done := runDurableAdmissionUndo(t.Context(), f.fs, repo, f.row.BatchJobID)
	defer func() {
		release.Do(func() { close(repo.resume) })
		for range done {
		}
	}()
	select {
	case <-repo.beforeTx: // pre-sweep classified the old row, but has not admitted recovery
	case outcome := <-done:
		t.Fatalf("Undo returned before its sweep-admission barrier: %+v", outcome)
	}
	require.NoError(t, f.log.Complete(t.Context(), f.id, f.completion(true, false)))
	held := p3Ledger(t, f.publisherRepo, f.id)
	require.True(t, held.PublicationPending)
	require.False(t, held.UndoStarted)
	release.Do(func() { close(repo.resume) })
	outcome := <-done
	require.NoError(t, outcome.err)
	require.Equal(t, 1, outcome.result.Failed)
	require.Equal(t, "resident primary", string(mustReadStagedTxn(t, f.fs, f.primary)))
	require.Equal(t, "installed subtitle", string(mustReadStagedTxn(t, f.fs, f.artifact)))
	require.Equal(t, "prior poster", string(mustReadStagedTxn(t, f.fs, f.backup)))
	_, err := f.fs.Stat(f.replaced)
	require.ErrorIs(t, err, os.ErrNotExist, "pre-sweep may coordinate with .dlbusy markers but must not restore held bytes")
	require.Equal(t, held, p3Ledger(t, f.publisherRepo, f.id))
}

func TestUndoAdmissionMixedBatchPreservesHeldAncestor(t *testing.T) {
	for _, scrape := range []bool{false, true} {
		t.Run(map[bool]string{false: "batch", true: "scrape"}[scrape], func(t *testing.T) {
			env := setupCopyIntentE2E(t, "held-ancestor")
			ancestor := filepath.Join(t.TempDir(), "empty-library")
			require.NoError(t, env.fs.MkdirAll(ancestor, 0755))
			for _, held := range []bool{false, true} {
				row := &models.BatchFileOperation{BatchJobID: env.jobID, MovieID: env.movie.ID, OriginalPath: env.source, NewPath: filepath.Join(ancestor, "movie", "movie.mp4"), OperationType: models.OperationTypeMove, RevertStatus: models.RevertStatusApplied, GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{PrimaryResident: true, PublicationPending: held})}
				require.NoError(t, env.repo.Create(t.Context(), row))
			}
			reverter := history.NewReverter(env.fs, env.repo)
			var result *history.RevertBatchResult
			var err error
			if scrape {
				result, err = reverter.RevertScrape(t.Context(), env.jobID, env.movie.ID)
			} else {
				result, err = reverter.RevertBatch(t.Context(), env.jobID)
			}
			require.NoError(t, err)
			require.Equal(t, 1, result.Succeeded)
			require.Equal(t, 1, result.Failed)
			require.DirExists(t, ancestor, "a successful sibling must not authorize cleanup of a held row's ancestor")
		})
	}
}

func TestUndoAdmissionMergePreservesExclusion(t *testing.T) {
	prior := models.MarshalLedgerJSON(models.GeneratedFilesJSON{UndoStarted: true})
	for _, fresh := range []string{"", `{}`, `{"delete":["owned"]}`, `{"undo_started":false,"move_back":[{"original_path":"a","new_path":"b"}]}`} {
		for _, promote := range []bool{false, true} {
			ledger, err := models.ParseGeneratedFiles(mergeReplacementLedgerIntents(prior, fresh, promote))
			require.NoError(t, err)
			require.True(t, ledger.UndoStarted, "completion must never reopen publication")
		}
	}
	legacy, err := models.ParseGeneratedFiles(`{"delete":["legacy"]}`)
	require.NoError(t, err)
	require.False(t, legacy.UndoStarted)
}

// Undo wins after the proof-bound directory relocation but before the resident
// sidecar checkpoint. Apply must stop and must not resurrect the consumed inverse.
func TestUndoAdmissionInPlaceStopsSidecarPublication(t *testing.T) {
	env := setupCopyIntentE2E(t, "undo-before-inplace-checkpoint")
	env.dest = t.TempDir()
	dir := filepath.Join(env.dest, "incoming")
	require.NoError(t, env.fs.MkdirAll(dir, 0755))
	env.movie.ID = "ABC-123"
	env.source = filepath.Join(dir, "abc-123-source.mp4")
	env.subtitle = filepath.Join(dir, "abc-123-source.srt")
	require.NoError(t, afero.WriteFile(env.fs, env.source, []byte("video"), 0644))
	require.NoError(t, afero.WriteFile(env.fs, env.subtitle, []byte("subtitle"), 0644))
	require.NoError(t, os.Link(env.source, filepath.Join(dir, env.movie.ID+".mp4")))
	originalIdentity, err := env.fs.Stat(env.source)
	require.NoError(t, err)
	beforeDev, beforeIno, beforeStrong := fsutil.BoundObjectIdentity(env.fs, env.source, originalIdentity)
	require.True(t, beforeStrong)
	env.match = models.FileMatchInfo{Path: env.source, Name: filepath.Base(env.source), Extension: ".mp4", MovieID: env.movie.ID}
	mt, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	org := organizer.NewOrganizer(env.fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeInPlace}, template.NewEngine(), mt)
	var afterUndo string
	log := &undoBeforeResidentCheckpointLog{RevertLog: NewDBRevertLog(env.repo, NewRevertLogConfig(true, nil), env.jobID, env.fs, nil, nil), before: func() {
		result, e := history.NewReverter(env.fs, env.repo).RevertBatch(t.Context(), env.jobID)
		require.NoError(t, e)
		require.Equal(t, 1, result.Succeeded)
		rows, e := env.repo.FindByBatchJobID(t.Context(), env.jobID)
		require.NoError(t, e)
		require.Len(t, rows, 1)
		afterUndo = rows[0].GeneratedFiles
	}}
	orch := newApplyOrchestrator(env.fs, org, nil, nil, ApplyConfig{}, template.NewEngine(), log, nil, nil)
	result, err := orch.Execute(t.Context(), ApplyCmd{Movie: &env.movie, Match: env.match, DestPath: env.dest, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: operationmode.OperationModeInPlace, PublicationFence: postPublishFence{movie: &env.movie}})
	require.ErrorContains(t, err, "admitted to Undo")
	require.True(t, log.called)
	ledger := p3Ledger(t, env.repo, result.OperationID)
	require.True(t, ledger.UndoStarted)
	require.False(t, ledger.PublicationPending)
	require.Empty(t, ledger.Delete)
	require.Empty(t, ledger.MoveBack)
	require.Empty(t, ledger.PlannedDeletes)
	require.NotNil(t, ledger.DirectoryMove)
	require.Equal(t, dir, ledger.DirectoryMove.Original)
	rows, e := env.repo.FindByBatchJobID(t.Context(), env.jobID)
	require.NoError(t, e)
	require.Len(t, rows, 1)
	require.Equal(t, models.RevertStatusReverted, rows[0].RevertStatus)
	require.JSONEq(t, afterUndo, rows[0].GeneratedFiles, "rejected completion must preserve the exact post-Undo ledger")
	for path, body := range map[string]string{env.source: "video", env.subtitle: "subtitle", filepath.Join(dir, env.movie.ID+".mp4"): "video"} {
		got, e := afero.ReadFile(env.fs, path)
		require.NoError(t, e)
		require.Equal(t, body, string(got))
	}
	for _, path := range []string{env.source, filepath.Join(dir, env.movie.ID+".mp4")} {
		after, e := env.fs.Stat(path)
		require.NoError(t, e)
		afterDev, afterIno, afterStrong := fsutil.BoundObjectIdentity(env.fs, path, after)
		require.True(t, afterStrong)
		require.Equal(t, beforeDev, afterDev)
		require.Equal(t, beforeIno, afterIno, "resident native identity must survive Undo-first arbitration")
	}
	require.NoDirExists(t, filepath.Join(env.dest, env.movie.ID))
}

type undoBeforeResidentCheckpointLog struct {
	RevertLog
	before func()
	called bool
}

func (l *undoBeforeResidentCheckpointLog) Complete(ctx context.Context, id OperationID, result *ApplyResult) error {
	if result != nil && result.PublicationPending {
		l.called = true
		l.before()
	}
	return l.RevertLog.Complete(ctx, id, result)
}

func TestUndoAdmissionPublicationRejectsMalformedJournal(t *testing.T) {
	f := newDurableAdmissionFixture(t, false)
	f.row.GeneratedFiles = "{invalid"
	require.NoError(t, f.repo.Update(t.Context(), f.row))
	err := f.log.Complete(t.Context(), f.id, &ApplyResult{PublicationPending: true, OrganizeResult: &organizer.OrganizeResult{PrimaryResident: true, OriginalPath: f.primary}})
	require.Error(t, err)
	row, e := f.repo.FindByID(t.Context(), f.row.ID)
	require.NoError(t, e)
	require.Equal(t, "{invalid", row.GeneratedFiles)
	body, e := afero.ReadFile(f.fs, f.artifact)
	require.NoError(t, e)
	require.Equal(t, "installed subtitle", string(body))
}

type undoPolicyFixture struct {
	fs                afero.Fs
	db                *database.DB
	repo              database.BatchFileOperationRepositoryInterface
	orch              *applyOrchImpl
	log               *dbRevertLog
	cfg               *RevertLogConfig
	cmd               ApplyCmd
	source, dest, dsn string
	before            os.FileInfo
}

func newUndoPolicyFixture(t *testing.T, enabled bool) *undoPolicyFixture {
	t.Helper()
	root := t.TempDir()
	fs := afero.NewOsFs()
	dir := filepath.Join(root, "library")
	require.NoError(t, fs.MkdirAll(dir, 0755))
	source := filepath.Join(dir, "TEST-001.mp4")
	dest := filepath.Join(dir, "TEST-001.nfo")
	require.NoError(t, afero.WriteFile(fs, source, []byte("synthetic video placeholder"), 0644))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("<movie><title>Before</title></movie>"), 0644))
	before, err := fs.Stat(source)
	require.NoError(t, err)
	dsn := filepath.Join(root, "test.sqlite")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	t.Cleanup(func() { _ = db.Close() })
	repo := database.NewBatchFileOperationRepository(db)
	movie := &models.Movie{ID: "TEST-001", ContentID: "synthetic-policy", Title: "After"}
	engine := template.NewEngine()
	mt, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>"}, engine, mt)
	ncfg := &nfo.Config{FilenameTemplate: "<ID>.nfo", TemplateEngine: engine}
	cfg := NewRevertLogConfig(enabled, nil)
	log := NewDBRevertLog(repo, cfg, "policy-job", fs, nil, nil).(*dbRevertLog)
	orch := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, ncfg), ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "<ID>.nfo"}}, engine, log, nil, nil)
	cmd := ApplyCmd{Movie: movie, Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: dir, Organize: OrganizeOptions{Skip: true}, OperationMode: operationmode.OperationModeMetadataArtwork, GenerateNFO: true, Merge: MergeOptions{ScalarStrategy: nfo.PreferScraper}, OverwriteExistingMedia: true, PublicationFence: replacedArtifactFence{movie}}
	return &undoPolicyFixture{fs, db, repo, orch, log, cfg, cmd, source, dest, dsn, before}
}

func (f *undoPolicyFixture) ledger(t *testing.T, result *ApplyResult) models.GeneratedFilesJSON {
	t.Helper()
	var id uint
	_, err := fmt.Sscanf(result.OperationID, "%d", &id)
	require.NoError(t, err)
	row, err := f.repo.FindByID(t.Context(), id)
	require.NoError(t, err)
	ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
	require.NoError(t, err)
	return ledger
}
func (f *undoPolicyFixture) assertVideo(t *testing.T) {
	t.Helper()
	now, err := f.fs.Stat(f.source)
	require.NoError(t, err)
	require.True(t, os.SameFile(f.before, now))
	data, err := afero.ReadFile(f.fs, f.source)
	require.NoError(t, err)
	require.Equal(t, "synthetic video placeholder", string(data))
}

func TestUndoPolicyRestartAfterCommitBeforeCleanup(t *testing.T) {
	f := newUndoPolicyFixture(t, false)
	f.log.repo = &hookJournalRepo{
		BatchFileOperationRepositoryInterface: f.repo,
		onFindByID: func(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
			row, err := f.repo.FindByID(ctx, id)
			if err != nil || row == nil {
				return row, err
			}
			ledger, err := models.ParseGeneratedFiles(row.GeneratedFiles)
			if err == nil && ledger.ApplyTerminal != nil && ledger.ApplyTerminal.Outcome == "success" {
				return nil, errors.New("synthetic crash-window read failure after durable commit")
			}
			return row, nil
		},
	}
	result, err := f.orch.Execute(t.Context(), f.cmd)
	require.NoError(t, err)
	require.Contains(t, result.RecoveryWarning, ErrBackupCleanupPending.Error())
	require.True(t, result.PublicationFinalized)
	ledger := f.ledger(t, result)
	require.Len(t, ledger.Replacements, 1)
	backup := ledger.Replacements[0].Backup
	// New configuration does not alter persisted operation policy.
	f.cfg.AllowRevert = true
	require.NoError(t, f.db.Close())
	db, err := database.New(&database.Config{Type: "sqlite", DSN: f.dsn, LogLevel: "error"})
	require.NoError(t, err)
	defer db.Close()
	repo := database.NewBatchFileOperationRepository(db)
	_, err = history.NewReplacementSweeper(f.fs, repo).Sweep(t.Context())
	require.NoError(t, err)
	_, err = f.fs.Stat(backup)
	require.True(t, os.IsNotExist(err))
	data, err := afero.ReadFile(f.fs, f.dest)
	require.NoError(t, err)
	require.Contains(t, string(data), "After")
	f.assertVideo(t)
}

type publicationBranchFS struct {
	afero.Fs
	statPath, mkdirPath, removePath, lstatPath, enableLstatAfterRename, plantOnMissingPath string
	activateStatFaultPath, activateStatFaultTarget                                         string
}

func (f *publicationBranchFS) Stat(name string) (os.FileInfo, error) {
	if f.activateStatFaultPath != "" && filepath.Clean(name) == filepath.Clean(f.activateStatFaultPath) {
		f.activateStatFaultPath = ""
		_ = f.Fs.Remove(name)
		f.statPath = f.activateStatFaultTarget
		return nil, os.ErrNotExist
	}
	if f.plantOnMissingPath != "" && filepath.Clean(name) == filepath.Clean(f.plantOnMissingPath) {
		f.plantOnMissingPath = ""
		if err := afero.WriteFile(f.Fs, name, []byte("late foreign"), 0o644); err != nil {
			return nil, err
		}
		return nil, os.ErrNotExist
	}
	if filepath.Clean(name) == filepath.Clean(f.statPath) {
		return nil, errors.New("publication stat fault")
	}
	return f.Fs.Stat(name)
}
func (f *publicationBranchFS) MkdirAll(name string, perm os.FileMode) error {
	if filepath.Clean(name) == filepath.Clean(f.mkdirPath) {
		return errors.New("publication mkdir fault")
	}
	return f.Fs.MkdirAll(name, perm)
}
func (f *publicationBranchFS) Remove(name string) error {
	if filepath.Clean(name) == filepath.Clean(f.removePath) {
		return errors.New("publication remove fault")
	}
	return f.Fs.Remove(name)
}
func (f *publicationBranchFS) Rename(oldname, newname string) error {
	if err := f.Fs.Rename(oldname, newname); err != nil {
		return err
	}
	if filepath.Clean(newname) == filepath.Clean(f.enableLstatAfterRename) {
		f.lstatPath = newname
	}
	return nil
}
func (f *publicationBranchFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if filepath.Clean(name) == filepath.Clean(f.lstatPath) {
		if _, err := f.Fs.Stat(name); err == nil {
			return nil, false, errors.New("publication lstat fault")
		}
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

type postPublishFence struct {
	movie *models.Movie
	after func()
	err   error
}

func (f postPublishFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f postPublishFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	if err := fn(f.movie); err != nil {
		return err
	}
	if f.after != nil {
		f.after()
	}
	return f.err
}

type completionFaultLog struct {
	RevertLog
	complete func() error
}

func (l *completionFaultLog) Complete(context.Context, OperationID, *ApplyResult) error {
	if l.complete != nil {
		return l.complete()
	}
	return nil
}

func (l *completionFaultLog) RecordMoveIntent(context.Context, OperationID, string, string) error {
	return nil
}

func (l *completionFaultLog) RecordDeleteIntent(context.Context, OperationID, []models.DeleteEntry) error {
	return nil
}

func (l *completionFaultLog) FinalizeDeleteIntentCopyDigest(context.Context, OperationID, string, string) error {
	return nil
}

func (l *completionFaultLog) ReconcileMoveIntents(context.Context, OperationID, []models.FileMove) error {
	return nil
}

func (l *completionFaultLog) ReconcileDeleteIntents(context.Context, OperationID, []string) error {
	return nil
}

func stagedPublicationTarget(t *testing.T, real *organizer.Organizer, stage *artifactStage, cmd ApplyCmd) *organizer.OrganizePlan {
	t.Helper()
	match := cmd.Match
	match.Path = stage.stagedSource
	match.Name = filepath.Base(match.Path)
	plan, err := real.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: cmd.Movie, DestDir: stage.finalRoot, ForceUpdate: cmd.Organize.ForceUpdate, MoveFiles: cmd.Organize.MoveFiles, LinkMode: cmd.Organize.LinkMode, OperationMode: cmd.OperationMode})
	require.NoError(t, err)
	return plan
}

func TestFenceFailureRollbackPreservesForeignFinalSubstitution(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "fence-rollback")
	dest := filepath.Join(root, "library")
	movie := models.Movie{ContentID: "fence-rollback", RenderGeneration: 3}
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: base, organizer: real}
	cmd := pr260ArtifactFailureCommand(&movie, match, dest)
	cmd.Download = false
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = false
	cmd.PublicationFence = postPublishFence{movie: &movie}
	stage, _, err := orch.prepareArtifact(t.Context(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	plan := stagedPublicationTarget(t, real, stage, cmd)
	cmd.PublicationFence = postPublishFence{movie: &movie, err: database.ErrApplyPublicationStale, after: func() {
		require.NoError(t, base.Remove(plan.TargetPath))
		require.NoError(t, afero.WriteFile(base, plan.TargetPath, []byte("foreign"), 0o644))
	}}
	stage.fencer = artifactFencer(cmd)
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
	err = stage.publish(t.Context(), orch, state, nil)
	require.ErrorContains(t, err, "rollback staged publication after fence failure")
	got, readErr := afero.ReadFile(base, plan.TargetPath)
	require.NoError(t, readErr)
	require.Equal(t, "foreign", string(got))
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

func TestPublishUnderFenceRejectsMissingFilesystem(t *testing.T) {
	stage := &artifactStage{original: ApplyCmd{Organize: OrganizeOptions{Skip: true}}}
	err := stage.publishUnderFence(t.Context(), &applyOrchImpl{}, "op", &applyPipelineState{}, nil)
	require.ErrorContains(t, err, "requires a filesystem")
}

func TestVideoPublicationFailsClosedAtEachGuard(t *testing.T) {
	for _, mode := range []string{"nonregular target", "parent create", "occupied target", "guard plan", "guard path", "confirm inspect"} {
		t.Run(mode, func(t *testing.T) {
			base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "video-"+mode)
			fs := &publicationBranchFS{Fs: base}
			dest := filepath.Join(root, "library")
			movie := models.Movie{ContentID: "video-" + mode, RenderGeneration: 1}
			real := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
			fault := &pr260PublicationFaultOrganizer{Organizer: real}
			orch := &applyOrchImpl{fs: fs, organizer: fault}
			cmd := pr260ArtifactFailureCommand(&movie, match, dest)
			cmd.Download = false
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = false
			cmd.PublicationFence = postPublishFence{movie: &movie}
			stage, _, err := orch.prepareArtifact(t.Context(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			plan := stagedPublicationTarget(t, real, stage, cmd)
			switch mode {
			case "nonregular target":
				require.NoError(t, base.MkdirAll(plan.TargetPath, 0o755))
				cmd.Organize.ForceUpdate = true
				stage.original.Organize.ForceUpdate = true
			case "parent create":
				fs.mkdirPath = filepath.Dir(plan.TargetPath)
			case "occupied target":
				require.NoError(t, base.MkdirAll(filepath.Dir(plan.TargetPath), 0o755))
				require.NoError(t, afero.WriteFile(base, plan.TargetPath, []byte("occupied"), 0o644))
			case "guard plan":
				fault.failPlanAt = 2
			case "guard path":
				fault.changeGuardPath = true
			case "confirm inspect":
				fault.afterExecute = func(plan *organizer.OrganizePlan, _ *organizer.OrganizeResult) { fs.lstatPath = plan.TargetPath }
			}
			state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
			err = stage.publish(t.Context(), orch, state, nil)
			require.Error(t, err)
			pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
		})
	}
}

func TestArtifactTreeInspectionAndLegacyReplacementFailures(t *testing.T) {
	base, root, _, _, _, _, match := pr260FencedFiles(t, "tree-faults")
	fs := &publicationBranchFS{Fs: base}
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(t.Context(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "tree-faults"}, match, filepath.Join(root, "library")))
	require.NoError(t, err)
	defer stage.cleanup()
	fs.statPath = stage.root
	_, err = stage.treeDestinations("", "", "", "")
	require.ErrorContains(t, err, "inspect staged artifact root")
	fs.statPath = ""
	staged := filepath.Join(stage.root, "poster.jpg")
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
	target := filepath.Join(stage.finalRoot, "poster.jpg")
	require.NoError(t, base.MkdirAll(stage.finalRoot, 0o755))
	require.NoError(t, afero.WriteFile(base, target, []byte("old"), 0o644))
	stage.original.OverwriteExistingMedia = true
	fs.removePath = target
	_, err = stage.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "replace artifact destination")
}

func TestArtifactTreeConfirmFailureRetainsRecoverableStage(t *testing.T) {
	base, root, _, _, _, _, match := pr260FencedFiles(t, "tree-confirm")
	fs := &publicationBranchFS{Fs: base}
	stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(t.Context(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "tree-confirm"}, match, filepath.Join(root, "library")))
	require.NoError(t, err)
	defer stage.cleanup()
	staged := filepath.Join(stage.root, "poster.jpg")
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
	target := filepath.Join(stage.finalRoot, "poster.jpg")
	batch, err := downloader.NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	stage.publishBatch, stage.publishCtx = batch, t.Context()
	fs.enableLstatAfterRename = target
	_, err = stage.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "inspect staged publication result")
	require.NoError(t, batch.Rollback(t.Context()))
}

type escapingDirectoryFS struct {
	afero.Fs
	root string
}

type escapingDirectoryFile struct {
	afero.File
	sent    bool
	outside os.FileInfo
}

type escapingFileInfo struct{ os.FileInfo }

func (escapingFileInfo) Name() string { return "../outside.nfo" }

func (f *escapingDirectoryFile) Readdir(int) ([]os.FileInfo, error) {
	if f.sent {
		return nil, io.EOF
	}
	f.sent = true
	return []os.FileInfo{escapingFileInfo{FileInfo: f.outside}}, nil
}

func (f *escapingDirectoryFile) Readdirnames(int) ([]string, error) {
	if f.sent {
		return nil, io.EOF
	}
	f.sent = true
	return []string{"../outside.nfo"}, nil
}

func (f *escapingDirectoryFS) Open(name string) (afero.File, error) {
	file, err := f.Fs.Open(name)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(name) == filepath.Clean(f.root) {
		outside, statErr := f.Fs.Stat(filepath.Join(filepath.Dir(f.root), "outside.nfo"))
		if statErr != nil {
			_ = file.Close()
			return nil, statErr
		}
		return &escapingDirectoryFile{File: file, outside: outside}, nil
	}
	return file, nil
}

func TestInPlaceOrganizerResultCannotEscapeOwnedStage(t *testing.T) {
	for _, field := range []string{"new path", "folder path"} {
		t.Run(field, func(t *testing.T) {
			base, _, _, subtitle, multipart, _, match := pr260FencedFiles(t, "inplace-result-"+field)
			require.NoError(t, base.Remove(subtitle))
			require.NoError(t, base.Remove(multipart))
			movie := models.Movie{ContentID: "inplace-result-" + field, RenderGeneration: 1}
			real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}, template.NewEngine(), nil)
			fault := &pr260PublicationFaultOrganizer{Organizer: real}
			orch := &applyOrchImpl{fs: base, organizer: fault}
			cmd := pr260ArtifactFailureCommand(&movie, match, filepath.Dir(match.Path))
			cmd.Download = false
			cmd.Organize.Skip = false
			cmd.Organize.MoveFiles = true
			cmd.OperationMode = operationmode.OperationModeInPlaceNoRenameFolder
			cmd.PublicationFence = postPublishFence{movie: &movie}
			stage, _, err := orch.prepareArtifact(t.Context(), cmd)
			require.NoError(t, err)
			defer stage.cleanup()
			outside := filepath.Join(t.TempDir(), "outside")
			fault.afterExecute = func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
				if field == "new path" {
					result.NewPath = outside + ".mp4"
				} else {
					result.FolderPath = outside
				}
			}
			state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
			err = stage.publish(t.Context(), orch, state, nil)
			if field == "new path" {
				require.ErrorContains(t, err, "no longer names its bound installed output")
			} else {
				require.ErrorContains(t, err, "escapes staging area")
			}
			require.FileExists(t, match.Path)
			require.NoFileExists(t, outside+".mp4")
		})
	}
}

func TestMoveCleanupRejectsUntrackedOrganizerResult(t *testing.T) {
	base, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "untracked-result")
	movie := models.Movie{ContentID: "untracked-result", RenderGeneration: 1}
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		result.NewPath = filepath.Join(root, "missing-parent", "untracked.mp4")
	}}
	orch := &applyOrchImpl{fs: base, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&movie, match, filepath.Join(root, "library"))
	cmd.Download = false
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.PublicationFence = postPublishFence{movie: &movie}
	stage, _, err := orch.prepareArtifact(t.Context(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
	err = stage.publish(t.Context(), orch, state, nil)
	// The reported NewPath is untracked: arming rollback against it fails
	// closed; the fallback arms the tracked planned leg so rollback still
	// restores the consumed source.
	require.ErrorContains(t, err, "track staged publication destination")
	pr260AssertRetained(t, base, source, subtitle, multipart, unrelated)
}

func TestTreeDestinationWalkRejectsEscapingEntry(t *testing.T) {
	base := afero.NewMemMapFs()
	root := "/stage/root"
	require.NoError(t, base.MkdirAll(root, 0o755))
	require.NoError(t, afero.WriteFile(base, "/stage/outside.nfo", []byte("outside"), 0o644))
	fs := &escapingDirectoryFS{Fs: base, root: root}
	stage := &artifactStage{fs: fs, root: root, finalRoot: "/other/base/final", inPlace: true}
	_, err := stage.treeDestinations("", "", "", "")
	require.ErrorContains(t, err, "escapes staging area")
}

var _ database.ApplyArtifactPublicationFencer = postPublishFence{}

// Fail-closed even when BOTH the reported destination and the tracked planned
// leg are hostile: the join surfaces, nothing is touched, the source is
// restored (or never consumed).
// Fail-closed even when the reported destination is hostile and the tracked
// planned leg lost its installed proof (its destination was consumed): the
// joined error surfaces; untouched inputs stay where they were.
func TestMoveCleanupFailsClosedOnDualUntrackedArms(t *testing.T) {
	base, root, _, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "untracked-dual")
	movie := models.Movie{ContentID: "untracked-dual", RenderGeneration: 1}
	real := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	fault := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(plan *organizer.OrganizePlan, result *organizer.OrganizeResult) {
		// The real destination stays intact: under the fail-closed bound
		// observation (codex P1, PRRT_kwDORn9KaM6qJY2i) removing it would be
		// refused at the observation, masking the arm-failure join this case
		// pins — the bogus NewPath alone drives the tracked-leg failure.
		result.NewPath = filepath.Join(root, "missing-parent", "untracked.mp4")
		_ = base.RemoveAll(filepath.Join(root, "missing-parent"))
	}}
	orch := &applyOrchImpl{fs: base, organizer: fault}
	cmd := pr260ArtifactFailureCommand(&movie, match, filepath.Join(root, "library"))
	cmd.Download = false
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	cmd.PublicationFence = postPublishFence{movie: &movie}
	stage, _, err := orch.prepareArtifact(t.Context(), cmd)
	require.NoError(t, err)
	defer stage.cleanup()
	state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: stage.stagedSource}}
	publishErr := stage.publish(t.Context(), orch, state, nil)
	require.Error(t, publishErr)
	require.ErrorContains(t, publishErr, "track staged publication destination", "joined double-fail keeps the tracked-leg error visible")
	existsSub, _ := afero.Exists(base, subtitle)
	assert.True(t, existsSub)
	existsMulti, _ := afero.Exists(base, multipart)
	assert.True(t, existsMulti)
	existsUnrelated, _ := afero.Exists(base, unrelated)
	assert.True(t, existsUnrelated)
}

func TestStagedFinalVideoReplacementApplyRevertModes(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode operationmode.OperationMode
		move bool
		link organizer.LinkMode
	}{
		{name: "move", mode: operationmode.OperationModeOrganize, move: true},
		{name: "copy", mode: operationmode.OperationModeOrganize},
		{name: "hardlink", mode: operationmode.OperationModeOrganize, link: organizer.LinkModeHard},
		{name: "symlink", mode: operationmode.OperationModeOrganize, link: organizer.LinkModeSoft},
		{name: "in-place", mode: operationmode.OperationModeInPlaceNoRenameFolder, move: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			movie := pr260FencedMovie(t, db, "replace-"+tc.name, "")
			fs, root, source, _, _, _, match := pr260FencedFiles(t, "replace-"+tc.name)
			if tc.link != organizer.LinkModeNone && !pr260LinkSupported(t, tc.link, source) {
				return
			}
			destRoot := filepath.Join(root, "library")
			if tc.mode == operationmode.OperationModeInPlaceNoRenameFolder {
				destRoot = filepath.Dir(source)
			}
			orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, false)
			plan, err := orch.organizer.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: destRoot, ForceUpdate: true, MoveFiles: tc.move, LinkMode: tc.link, OperationMode: tc.mode})
			require.NoError(t, err)
			require.NoError(t, fs.MkdirAll(filepath.Dir(plan.TargetPath), 0o755))
			require.NoError(t, afero.WriteFile(fs, plan.TargetPath, []byte("prior final video"), 0o640))
			repo := database.NewBatchFileOperationRepository(db)
			orch.revertLog = NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "replace-"+tc.name, fs, nil, nil)
			cmd := pr260FencedCommand(&movie, match, destRoot, pr260FencedCounter(t, db), tc.mode, false, tc.move, tc.link, false, false)

			result, err := orch.Execute(t.Context(), cmd)
			require.NoError(t, err)
			require.Equal(t, []byte("video"), mustReadStagedTxn(t, fs, result.OrganizeResult.NewPath))
			ledger := p3Ledger(t, repo, result.OperationID)
			require.Len(t, ledger.Replacements, 1)
			require.Equal(t, plan.TargetPath, ledger.Replacements[0].Destination)
			require.True(t, ledger.Replacements[0].Installed)

			_, err = history.NewReverter(fs, repo).RevertBatch(t.Context(), "replace-"+tc.name)
			require.NoError(t, err)
			require.Equal(t, []byte("prior final video"), mustReadStagedTxn(t, fs, plan.TargetPath))
			require.Equal(t, []byte("video"), mustReadStagedTxn(t, fs, source))
		})
	}
}

func mustReadStagedTxn(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return data
}
