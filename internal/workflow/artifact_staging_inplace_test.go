package workflow

import (
	"bytes"
	"context"
	"errors"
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
	require.True(t, strong, path)
	return residentTestIdentity{info, dev, ino}, nil
}

func sameResidentTestIdentity(a, b os.FileInfo) bool {
	x, xok := a.(residentTestIdentity)
	y, yok := b.(residentTestIdentity)
	return xok && yok && x.device == y.device && x.inode == y.inode
}

type g3InPlaceDL struct {
	fs    afero.Fs
	files map[string]string
}

func (d g3InPlaceDL) Download(_ context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	var paths []string
	for rel, body := range d.files {
		p := filepath.Join(cmd.DestDir, rel)
		if err := d.fs.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return nil, err
		}
		if err := afero.WriteFile(d.fs, p, []byte(body), 0644); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return &downloader.DownloadOutcome{DownloadedPaths: paths, CreatedPaths: paths}, nil
}

func g3MustMatcher(t *testing.T) *matcher.Matcher {
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	return m
}

func g3InPlaceApply(t *testing.T, fs afero.Fs, dest, src, jobID string, mode operationmode.OperationMode, dlFiles map[string]string, genNFO, overwrite bool) (*ApplyResult, database.BatchFileOperationRepositoryInterface, string, *database.DB) {
	t.Helper()
	db, dsn := pr260ArtifactDB(t)
	repo := database.NewBatchFileOperationRepository(db)
	movie, engine := models.Movie{ID: "ABC-123", ContentID: jobID, Title: "after"}, template.NewEngine()
	var gen *nfo.Generator
	cfg := ApplyConfig{}
	if genNFO {
		gen = nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: engine})
		cfg.NFONameCfg = nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}
	}
	orch := newApplyOrchestrator(fs, g3NewOrg(t, fs, "<ID>", "<ID>", mode, false, true), g3InPlaceDL{fs, dlFiles}, gen, cfg, engine, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), jobID, fs, nil, nil), nil, nil)
	res, err := orch.Execute(t.Context(), ApplyCmd{Movie: &movie, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: movie.ID}, DestPath: dest, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, GenerateNFO: genNFO, Download: len(dlFiles) > 0, OverwriteExistingMedia: overwrite, PublicationFence: g3Fence(&movie, nil)})
	require.NoError(t, err)
	return res, repo, dsn, db
}

func g3ReopenAndRevert(t *testing.T, fs afero.Fs, db *database.DB, dsn, jobID string) *history.RevertBatchResult {
	require.NoError(t, db.Close())
	fresh, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = fresh.Close() })
	return g3RevertRepo(t, fs, database.NewBatchFileOperationRepository(fresh), jobID)
}

func TestArtifactInPlaceCopyStaysInsideFence(t *testing.T) {
	for _, after := range []bool{false, true} {
		fs, root := afero.NewOsFs(), t.TempDir()
		inc := filepath.Join(root, "incoming")
		src, sub := filepath.Join(inc, "ABC-123 original.mkv"), filepath.Join(inc, "ABC-123 original.en.srt")
		wfOSWrite(t, src, "video")
		wfOSWrite(t, sub, "sub")
		mv := models.Movie{ID: "ABC-123", ContentID: "ip-fence", RenderGeneration: 1}
		var fence database.ApplyPublicationFencer = &pr260FiniteAuthorityFence{authoritative: &mv, result: os.ErrPermission}
		if after {
			fence = g3Fence(&mv, os.ErrPermission)
		}
		_, err := (&applyOrchImpl{fs: fs, organizer: g3NewOrg(t, fs, "renamed", "<ID>", operationmode.OperationModeInPlace, true, true)}).Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: fence, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: inc, OperationMode: operationmode.OperationModeInPlace})
		require.ErrorIs(t, err, os.ErrPermission)
		g3Body(t, fs, map[string]string{src: "video", sub: "sub"})
	}
}

func TestArtifactInPlaceCopyPlanningRefusals(t *testing.T) {
	for _, kind := range []string{"missing-seam", "plan-error", "escaping-root", "conflict"} {
		root := t.TempDir()
		src, staged, target := filepath.Join(root, "input", "ABC-123.mkv"), filepath.Join(root, ".stage", "ABC-123.mkv"), filepath.Join(root, "renamed")
		stage := &artifactStage{inPlace: true, sourcePath: src, original: ApplyCmd{Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src)}, DestPath: filepath.Dir(src)}}
		planner := &pr260PublicationFaultOrganizer{planOverride: &organizer.OrganizePlan{TargetDir: target}}
		orch, want := &applyOrchImpl{organizer: planner}, ""
		switch kind {
		case "missing-seam":
			orch.organizer, want = nil, "organize requires an organizer"
		case "plan-error":
			planner.planErr, want = errors.New("plan refused"), "plan refused"
		case "escaping-root":
			planner.planOverride.TargetDir, want = filepath.Join(root, "..", "outside"), "escapes staging area"
		case "conflict":
			planner.planOverride.Conflicts, want = []organizer.PlanConflict{{Path: filepath.Join(target, "ABC-123.mkv")}}, "destination conflict"
		}
		require.ErrorContains(t, orch.stepOrganize(t.Context(), ApplyCmd{Match: models.FileMatchInfo{Path: staged}, DestPath: filepath.Dir(staged), OperationMode: operationmode.OperationModeInPlace}, &applyPipelineState{artifact: stage}, &stepCompletion{}), want)
	}
}

func TestArtifactInPlaceCopyForeignPrimary(t *testing.T) {
	env := setupCopyIntentE2E(t, "adversarial-inplace-primary")
	inc := filepath.Dir(env.source)
	target := filepath.Join(inc, env.movie.ID+".mp4")
	wfOSWrite(t, target, "foreign")
	env.orch.organizer = g3NewOrg(t, env.fs, "", "<ID>", operationmode.OperationModeInPlaceNoRenameFolder, true, false)
	cmd := pr260FencedCommand(&env.movie, env.match, inc, pr260FencedCounter(t, env.db), operationmode.OperationModeInPlaceNoRenameFolder, false, false, organizer.LinkModeNone, false, false)
	cmd.Organize.ForceUpdate = false
	_, err := env.orch.Execute(t.Context(), cmd)
	require.True(t, err != nil && wfOSRead(t, target) == "foreign")
}

func TestArtifactInPlaceCopyPathBudgetWithSubtitles(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		fs, root := afero.NewOsFs(), t.TempDir()
		inc := filepath.Join(root, "incoming")
		src := filepath.Join(inc, "ABC-123 original.mkv")
		wfOSWrite(t, src, "video")
		wfOSWrite(t, filepath.Join(inc, "ABC-123 original.en.srt"), "sub")
		mv, finalDir := models.Movie{ID: "ABC-123", ContentID: "budget", RenderGeneration: 1}, map[bool]string{true: filepath.Join(root, "renamed"), false: inc}[mode == operationmode.OperationModeInPlace]
		exp := filepath.Join(finalDir, "ABC-123.mkv")
		org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "renamed", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, MaxPathLength: len(exp) + 8, OperationMode: mode}, template.NewEngine(), g3MustMatcher(t))
		res, err := (&applyOrchImpl{fs: fs, organizer: org}).Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: inc, OperationMode: mode})
		require.True(t, err == nil && res.OrganizeResult.NewPath == exp)
		require.FileExists(t, filepath.Join(finalDir, "ABC-123.eng.srt"))
	}
}

func TestArtifactInPlaceCopyPreservesTruncatedFinalLeaf(t *testing.T) {
	for _, inputName := range []string{"input", strings.Repeat("long", 16)} {
		fs, inc := afero.NewOsFs(), filepath.Join(t.TempDir(), inputName)
		src, sub := filepath.Join(inc, "ABC-123 original.mkv"), filepath.Join(inc, "ABC-123 original.en.srt")
		wfWrite(t, fs, src, "video")
		wfWrite(t, fs, sub, "sub")
		mv := models.Movie{ID: "ABC-123", Title: strings.Repeat("long title ", 10), ContentID: "trunc", RenderGeneration: 1}
		cfg := &organizer.Config{FileFormat: "<ID> <TITLE>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, MaxPathLength: len(inc) + 25, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
		org := organizer.NewOrganizer(fs, cfg, template.NewEngine(), nil)
		match := models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}
		orig, _ := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: inc, OperationMode: cfg.OperationMode})
		res, err := (&applyOrchImpl{fs: fs, organizer: org}).Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: match, DestPath: inc, OperationMode: cfg.OperationMode})
		require.True(t, err == nil && res.OrganizeResult.NewPath == orig.TargetPath && cfg.MaxPathLength == len(inc)+25)
	}
}

func g3PinSources(t *testing.T, env *copyIntentE2EEnv, incoming string, names [3]string) ([]struct{ path, body string }, map[string]artifactSourceIdentity) {
	raw := [3]struct{ old, body string }{{env.source, "video"}, {env.subtitle, "subtitle"}, {env.multipart, "part two"}}
	out, ids := make([]struct{ path, body string }, 3), map[string]artifactSourceIdentity{}
	for i, r := range raw {
		dst := filepath.Join(incoming, names[i])
		require.NoError(t, env.fs.Rename(r.old, dst))
		out[i], ids[dst] = struct{ path, body string }{dst, r.body}, g3Pin(t, env.fs, dst)
	}
	return out, ids
}

func TestArtifactInPlaceIgnoresIrrelevantLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, link := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
			for _, move := range []bool{false, true} {
				for _, reject := range []bool{false, true} {
					env := setupCopyIntentE2E(t, "inplace-link")
					inc := filepath.Dir(env.source)
					sources, ids := g3PinSources(t, env, inc, [3]string{env.movie.ID + " original.mkv", env.movie.ID + " original.en.srt", env.movie.ID + " original-cd2.mkv"})
					env.orch.organizer = g3NewOrg(t, env.fs, "renamed", "<ID>", mode, true, true)
					match := models.FileMatchInfo{Path: sources[0].path, Name: filepath.Base(sources[0].path), Extension: ".mkv", MovieID: env.movie.ID}
					cmd := pr260FencedCommand(&env.movie, match, inc, pr260FencedCounter(t, env.db), mode, false, move, link, false, false)
					if reject {
						cmd.PublicationFence = g3Fence(&env.movie, os.ErrPermission)
					}
					res, err := env.orch.Execute(t.Context(), cmd)
					require.Equal(t, reject, errors.Is(err, os.ErrPermission))
					finalDir := map[bool]string{true: filepath.Join(filepath.Dir(inc), "renamed"), false: inc}[mode == operationmode.OperationModeInPlace]
					outputs := []string{filepath.Join(finalDir, env.movie.ID+".mkv"), filepath.Join(finalDir, env.movie.ID+".eng.srt"), filepath.Join(finalDir, env.movie.ID+"-cd2.mkv")}
					if !reject {
						require.Equal(t, outputs[0], res.OrganizeResult.NewPath)
						for i, o := range outputs {
							require.True(t, wfOSRead(t, o) == sources[i].body && g3Lstat(t, o).Mode().IsRegular())
						}
					}
					g3Revert(t, env)
					g3MatchPins(t, env.fs, ids)
					g3Gone(t, env.fs, outputs...)
				}
			}
		}
	}
}

func TestArtifactResidentInPlaceCopyIgnoresIrrelevantLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, link := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
			env := setupCopyIntentE2E(t, "resident-link")
			inc := filepath.Dir(env.source)
			sources, ids := g3PinSources(t, env, inc, [3]string{env.movie.ID + ".mkv", env.movie.ID + ".eng.srt", env.movie.ID + "-cd2.mkv"})
			env.orch.organizer = g3NewOrg(t, env.fs, filepath.Base(inc), "<ID>", mode, true, true)
			match := models.FileMatchInfo{Path: sources[0].path, Name: filepath.Base(sources[0].path), Extension: ".mkv", MovieID: env.movie.ID}
			cmd := pr260FencedCommand(&env.movie, match, inc, pr260FencedCounter(t, env.db), mode, false, false, link, false, false)
			cmd.Organize.ForceUpdate = false
			res, err := env.orch.Execute(t.Context(), cmd)
			require.True(t, err == nil && res.OrganizeResult.NewPath == sources[0].path && res.OrganizeResult.Subtitles[0].Skipped)
			g3NoOwnLedger(t, p3Ledger(t, env.repo, res.OperationID))
			g3Revert(t, env)
			g3MatchPins(t, env.fs, ids)
		}
	}
}

func TestNormalizeInPlaceLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{"", operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder, operationmode.OperationModeMetadataArtwork, operationmode.OperationModePreview} {
		for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
			cmd := ApplyCmd{Movie: &models.Movie{ID: "ABC-123"}, OperationMode: mode, Organize: OrganizeOptions{LinkMode: link}}
			want := cmd
			if mode == operationmode.OperationModeInPlace || mode == operationmode.OperationModeInPlaceNoRenameFolder {
				want.Organize.LinkMode = organizer.LinkModeNone
			}
			require.Equal(t, want, normalizeInPlaceLinkMode(cmd))
		}
	}
}

func TestPrepareArtifactNormalizesInPlaceLinkMode(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeHard, organizer.LinkModeSoft} {
				fs, root, _, _, _, _, match := pr260FencedFiles(t, "prep-link")
				cmd := copyIntentCommand(&models.Movie{ContentID: "prep-link"}, match, filepath.Join(root, "library"))
				cmd.OperationMode, cmd.Organize.MoveFiles, cmd.Organize.LinkMode = mode, move, link
				stage, stagedCmd, err := (&applyOrchImpl{fs: fs, organizer: copyIntentOrganizer(fs)}).prepareArtifact(t.Context(), cmd)
				require.True(t, err == nil && stagedCmd.Organize.LinkMode == organizer.LinkModeNone && stage.original.Organize.LinkMode == organizer.LinkModeNone && cmd.Organize.LinkMode == link)
				stage.cleanup()
			}
		}
	}
}

func TestInPlaceResidentDirectoryArtifactUndo(t *testing.T) {
	for _, artifact := range []string{"nfo", "poster", "both"} {
		root, fs := t.TempDir(), afero.NewOsFs()
		lib, dir := filepath.Join(root, "library"), filepath.Join(root, "library", "incoming")
		src, target := filepath.Join(dir, "abc-123-source.mp4"), filepath.Join(dir, "ABC-123.mp4")
		wfWrite(t, fs, src, "video")
		require.NoError(t, os.Link(src, target))
		before, di := g3Stat(t, fs, src), g3Stat(t, fs, dir)
		oldNFO := "<movie><title>before</title></movie>"
		wfWrite(t, fs, filepath.Join(dir, "movie.nfo"), oldNFO)
		wfWrite(t, fs, filepath.Join(dir, "poster.jpg"), "old poster")
		dl := map[string]string(nil)
		if artifact != "nfo" {
			dl = map[string]string{"poster.jpg": "new poster"}
		}
		_, repo, _, _ := g3InPlaceApply(t, fs, lib, src, "art-prov", operationmode.OperationModeInPlace, dl, artifact != "poster", true)
		require.Zero(t, g3RevertRepo(t, fs, repo, "art-prov").Failed)
		g3Body(t, fs, map[string]string{filepath.Join(dir, "movie.nfo"): oldNFO, filepath.Join(dir, "poster.jpg"): "old poster"})
		g3Same(t, fs, src, before)
		g3Same(t, fs, dir, di)
	}
}

func TestInPlaceResidentAdmissionAndCheckpointFaults(t *testing.T) {
	for _, fault := range []string{"admission-probe", "weak-directory", "checkpoint", "late-target"} {
		stage, orch, state, old, target := directoryMoveFixture(t)
		alias, base := filepath.Join(old, "IPX-123.mkv"), stage.fs
		require.NoError(t, os.Link(stage.sourcePath, alias))
		switch fault {
		case "admission-probe":
			stage.fs = &directoryFaultFS{Fs: base, probe: func(p string) error { return map[bool]error{true: os.ErrPermission}[p == alias] }}
		case "weak-directory":
			stage.sourceDirIdentity.hasDevIno = false
		case "checkpoint":
			orch.revertLog = &directoryFaultLog{completeFailAt: 1, failure: errors.New("cp")}
		case "late-target":
			w := &directoryFaultFS{Fs: base, afterRename: func(_, dst string) error {
				if dst == target {
					p := filepath.Join(target, filepath.Base(alias))
					_ = base.Remove(p)
					return afero.WriteFile(base, p, []byte("foreign"), 0644)
				}
				return nil
			}}
			stage.fs, orch.fs = w, w
		}
		if fault == "late-target" {
			require.ErrorContains(t, stage.publish(t.Context(), orch, state, nil), "resident primary changed")
		} else {
			require.Error(t, stage.relocateInPlaceDirectory(t.Context(), orch, "op", state))
		}
	}
}

func TestInPlaceResidentForeignTargetsRemainUnowned(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, sym := range []bool{false, true} {
			env := setupCopyIntentE2E(t, "resident-foreign")
			inc := filepath.Dir(env.source)
			target := filepath.Join(inc, env.movie.ID+".mp4")
			if sym {
				g3SymOrSkip(t, env.source, target)
			} else {
				wfWrite(t, env.fs, target, wfRead(t, env.fs, env.source))
			}
			before := g3Stat(t, env.fs, env.source)
			env.orch.organizer = g3NewOrg(t, env.fs, "", "<ID>", mode, false, false)
			cmd := pr260FencedCommand(&env.movie, env.match, inc, pr260FencedCounter(t, env.db), mode, false, true, organizer.LinkModeNone, false, false)
			cmd.Organize.ForceUpdate = false
			_, err := env.orch.Execute(t.Context(), cmd)
			require.Error(t, err)
			g3Same(t, env.fs, env.source, before)
		}
	}
}

func TestResidentDirectoryLedgerRetainsCreatedReplacementOwnership(t *testing.T) {
	for _, planned := range []bool{false, true} {
		prior := models.GeneratedFilesJSON{PrimaryResident: true, DirectoryMove: &models.DirectoryMove{Original: "/old", Locations: []string{"/new"}}, Replacements: []models.ReplacementEntry{{Destination: "/new/created.jpg"}}}
		if planned {
			prior.PlannedDeletes = []models.DeleteEntry{{Path: "/new/created.jpg", SHA256: "p"}}
		} else {
			prior.Delete = []string{"/new/created.jpg"}
		}
		got, err := models.ParseGeneratedFiles(mergeReplacementLedgerIntents(models.MarshalLedgerJSON(prior), models.MarshalLedgerJSON(models.GeneratedFilesJSON{Delete: []string{"/new/created.jpg"}}), true))
		require.True(t, err == nil && len(got.Delete) == 1 && got.Delete[0] == "/new/created.jpg")
	}
}

func TestIndependentResidentCaseOnlyDirectoryNestedCleanup(t *testing.T) {
	root := t.TempDir()
	fs := &stagedCaseFoldFS{Fs: afero.NewOsFs(), root: root}
	dir := filepath.Join(root, "abc-123")
	src := filepath.Join(dir, "abc-123.mp4")
	wfWrite(t, fs, src, "primary")
	before, _ := statResidentTestIdentity(t, fs, src)
	res, _, dsn, db := g3InPlaceApply(t, fs, root, src, "case-nested", operationmode.OperationModeInPlace, map[string]string{"owned/deep/poster.jpg": "g", "shared/generated.jpg": "g"}, false, false)
	require.True(t, res.OrganizeResult.PrimaryResident && g3ReopenAndRevert(t, fs, db, dsn, "case-nested").Succeeded == 1)
	wfNoExist(t, fs, filepath.Join(dir, "owned"))
	after, _ := statResidentTestIdentity(t, fs, src)
	require.True(t, sameResidentTestIdentity(before, after))
}

func TestResidentNativeIdentitySnapshotRejectsSameByteSuccessor(t *testing.T) {
	for _, directory := range []bool{false, true} {
		fs, orig := afero.NewOsFs(), filepath.Join(t.TempDir(), "original")
		create := func(p string) {
			if directory {
				_ = fs.Mkdir(p, 0755)
				p = filepath.Join(p, "payload")
			}
			_ = afero.WriteFile(fs, p, []byte("identical"), 0644)
		}
		create(orig)
		before, _ := statResidentTestIdentity(t, fs, orig)
		saved := orig + ".saved"
		_ = fs.Rename(orig, saved)
		create(orig)
		_ = fs.Chtimes(orig, before.ModTime(), before.ModTime())
		repl, _ := statResidentTestIdentity(t, fs, orig)
		moved, _ := statResidentTestIdentity(t, fs, saved)
		require.True(t, !sameResidentTestIdentity(before, repl) && sameResidentTestIdentity(before, moved) && !sameResidentTestIdentity(before.(residentTestIdentity).FileInfo, moved))
	}
}

func TestResidentNestedArtifactDirectoryUndo(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, mut := range []string{"none", "missing-source", "missing-both", "empty-root", "occupied-original"} {
			if mut == "occupied-original" && mode != operationmode.OperationModeInPlace {
				continue
			}
			fs, root := afero.NewOsFs(), t.TempDir()
			dir := filepath.Join(root, "incoming")
			untouched, outside := filepath.Join(dir, "untouched-empty"), filepath.Join(root, "outside-empty")
			_ = fs.MkdirAll(untouched, 0755)
			_ = fs.Mkdir(outside, 0755)
			src, alias, foreign := filepath.Join(dir, "abc-123-source.mp4"), filepath.Join(dir, "ABC-123.mp4"), filepath.Join(dir, "shared", "foreign.jpg")
			wfWrite(t, fs, src, "primary")
			require.NoError(t, os.Link(src, alias))
			wfWrite(t, fs, foreign, "foreign")
			pBefore, _ := statResidentTestIdentity(t, fs, src)
			dBefore, _ := statResidentTestIdentity(t, fs, dir)
			res, _, dsn, db := g3InPlaceApply(t, fs, root, src, "nested-resident", mode, map[string]string{"owned/deep/poster.jpg": "g", "shared/generated.jpg": "g"}, false, false)
			pubDir := res.OrganizeResult.FolderPath
			switch mut {
			case "missing-source":
				_ = fs.Remove(filepath.Join(pubDir, filepath.Base(src)))
			case "missing-both":
				_ = fs.Remove(filepath.Join(pubDir, filepath.Base(src)))
				_ = fs.Remove(filepath.Join(pubDir, filepath.Base(alias)))
			case "empty-root":
				for _, p := range []string{filepath.Base(src), filepath.Base(alias), filepath.Join("shared", "foreign.jpg"), "untouched-empty"} {
					_ = fs.Remove(filepath.Join(pubDir, p))
				}
			case "occupied-original":
				wfWrite(t, fs, filepath.Join(dir, "occupant"), "foreign")
			}
			undo := g3ReopenAndRevert(t, fs, db, dsn, "nested-resident")
			if mut == "occupied-original" {
				require.Equal(t, 1, undo.Failed)
				continue
			}
			require.Equal(t, 1, undo.Succeeded)
			dNow, _ := statResidentTestIdentity(t, fs, dir)
			require.True(t, sameResidentTestIdentity(dBefore, dNow))
			if mut == "none" {
				pNow, _ := statResidentTestIdentity(t, fs, src)
				require.True(t, sameResidentTestIdentity(pBefore, pNow))
			}
			g3Gone(t, fs, filepath.Join(dir, "owned"), filepath.Join(dir, "shared", "generated.jpg"))
			require.DirExists(t, outside)
		}
	}
}

func TestInPlaceNativeLifecycleAndFaults(t *testing.T) {
	for _, tc := range []struct {
		ded, can, fail bool
		mode           operationmode.OperationMode
	}{
		{true, false, false, operationmode.OperationModeInPlace}, {true, false, true, operationmode.OperationModeInPlace},
		{true, true, false, operationmode.OperationModeInPlace}, {true, true, true, operationmode.OperationModeInPlace},
		{false, false, false, operationmode.OperationModeInPlace}, {false, false, true, operationmode.OperationModeInPlace},
		{false, true, false, operationmode.OperationModeInPlaceNoRenameFolder}, {false, false, true, operationmode.OperationModeInPlaceNoRenameFolder},
	} {
		fs, mv := afero.NewOsFs(), models.Movie{ID: "IPX-123", ContentID: "nlc", RenderGeneration: 1}
		input := filepath.Join(t.TempDir(), map[bool]string{true: "incoming", false: "renamed-folder"}[tc.ded])
		stem := map[bool]string{true: mv.ID, false: mv.ID + " - original"}[tc.can]
		src, part, sub := filepath.Join(input, stem+".mkv"), filepath.Join(input, stem+"-pt2.mkv"), filepath.Join(input, stem+".en.srt")
		wfWrite(t, fs, src, "p")
		wfWrite(t, fs, part, "pt")
		wfWrite(t, fs, sub, "s")
		pPin := g3Stat(t, fs, src)
		orch := &applyOrchImpl{fs: fs, organizer: g3NewOrg(t, fs, "renamed-folder", "<ID>", tc.mode, true, true)}
		cErr := map[bool]error{true: errors.New("denied")}[tc.fail]
		st, _, err := orch.prepareArtifact(context.Background(), ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), MovieID: mv.ID, Extension: ".mkv"}, DestPath: input, OperationMode: tc.mode, Organize: OrganizeOptions{MoveFiles: true}, PublicationFence: g3Fence(&mv, cErr)})
		require.True(t, err == nil && st.videoStagingDeferred())
		wfWrite(t, fs, filepath.Join(st.root, mv.ID+".nfo"), "meta")
		state := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: map[bool]string{true: st.stagedSource, false: filepath.Join(st.root, mv.ID+".mkv")}[tc.ded], FolderPath: st.root}}
		err = st.publish(context.Background(), orch, state, nil)
		require.True(t, (!tc.fail && err == nil) || (tc.fail && errors.Is(err, cErr)))
		expDir := map[bool]string{true: filepath.Join(filepath.Dir(input), "renamed-folder"), false: input}[tc.ded && !tc.fail]
		g3Same(t, fs, filepath.Join(expDir, map[bool]string{true: filepath.Base(src), false: mv.ID + ".mkv"}[tc.fail]), pPin)
		st.cleanup()
	}
	for _, tc := range []struct{ name, want string }{
		{"inverse", "persist inverse before source cleanup"}, {"replace", "source changed"},
		{"remove", "remove original after artifact publication"}, {"arm", "track staged publication destination"},
	} {
		base, root, src, sub, part, _, match := pr260FencedFiles(t, "ipc-"+tc.name)
		_ = base.Remove(sub)
		_ = base.Remove(part)
		mv := models.Movie{ContentID: "ipc-" + tc.name, RenderGeneration: 1}
		var fs afero.Fs = base
		var org organizer.OrganizerInterface = g3NewOrg(t, fs, "movie", "movie", operationmode.OperationModeInPlaceNoRenameFolder, false, false)
		var log RevertLog
		switch tc.name {
		case "inverse":
			log = &completionFaultLog{complete: func() error { return errors.New("inv") }}
		case "replace":
			log = &completionFaultLog{complete: func() error {
				_ = base.Rename(src, src+".retained")
				return afero.WriteFile(base, src, []byte("foreign"), 0o644)
			}}
		case "remove":
			fs = g3StaticOpFS(base, "remove", src)
			org = g3NewOrg(t, fs, "movie", "movie", operationmode.OperationModeInPlaceNoRenameFolder, false, false)
		case "arm":
			org = &pr260PublicationFaultOrganizer{Organizer: org.(*organizer.Organizer), afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
				res.NewPath = filepath.Join(root, "missing-parent", "u.mp4")
			}}
		}
		orch := &applyOrchImpl{fs: fs, organizer: org, revertLog: log}
		cmd := pr260ArtifactFailureCommand(&mv, match, filepath.Dir(src))
		cmd.OperationMode, cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.Download, cmd.PublicationFence = operationmode.OperationModeInPlaceNoRenameFolder, false, false, false, g3Fence(&mv, nil)
		st, _, _ := orch.prepareArtifact(context.Background(), cmd)
		st.original.Organize.MoveFiles = true
		require.ErrorContains(t, st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: st.stagedSource}}, nil), tc.want)
		st.cleanup()
	}
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		fs, _, src, _, part, _, match := pr260FencedFiles(t, "ip-defer")
		payload := bytes.Repeat([]byte("v"), 4096)
		_ = afero.WriteFile(fs, src, payload, 0o644)
		_ = afero.WriteFile(fs, part, payload, 0o644)
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "ip-defer"}, match, filepath.Dir(src))
		cmd.OperationMode, cmd.Download, cmd.Organize.Skip, cmd.Organize.MoveFiles = mode, false, false, true
		st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
		require.True(t, err == nil && st.videoStagingDeferred())
		st.cleanup()
		for _, phase := range []string{"prepare", "publish"} {
			osfs, input, outside := afero.NewOsFs(), filepath.Join(t.TempDir(), "input"), filepath.Join(t.TempDir(), "outside")
			s := filepath.Join(input, "IPX-123-old.mkv")
			wfWrite(t, osfs, s, "src")
			mv := models.Movie{ID: "IPX-123", ContentID: "scope", RenderGeneration: 1}
			org := &pr260PublicationFaultOrganizer{Organizer: g3NewOrg(t, osfs, "", "<ID>", mode, false, false), targetDir: outside}
			orch := &applyOrchImpl{fs: osfs, organizer: org}
			st2, sCmd, _ := orch.prepareArtifact(context.Background(), ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: s, Name: filepath.Base(s), MovieID: mv.ID, Extension: ".mkv"}, DestPath: input, OperationMode: mode, Organize: OrganizeOptions{MoveFiles: true}, PublicationFence: g3Fence(&mv, nil)})
			state := &applyPipelineState{artifact: st2, movie: &mv, organizeResult: &organizer.OrganizeResult{NewPath: st2.stagedSource}}
			if phase == "prepare" {
				err = orch.stepOrganize(context.Background(), sCmd, state, &stepCompletion{})
			} else {
				err = st2.publish(context.Background(), orch, state, nil)
			}
			require.True(t, err != nil && strings.Contains(err.Error(), "escapes staging area") && org.execCount == 0)
			st2.cleanup()
		}
	}
	stage, orch, state, old, target := directoryMoveFixture(t)
	orig := stage.sourcePath
	before := g3Stat(t, stage.fs, orig)
	wrapped := &directoryFaultFS{Fs: stage.fs, afterRename: func(_, dst string) error {
		if dst == target {
			return os.Link(filepath.Join(target, filepath.Base(orig)), filepath.Join(target, "IPX-123.mkv"))
		}
		return nil
	}}
	stage.fs, orch.fs = wrapped, wrapped
	require.ErrorContains(t, stage.publish(t.Context(), orch, state, nil), "resident primary changed after directory relocation")
	g3Same(t, stage.fs, filepath.Join(old, "IPX-123.mkv"), before)
	g3Gone(t, stage.fs, target)
}
