package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

type copyIntentE2EEnv struct {
	db                                                  *database.DB
	fs                                                  afero.Fs
	repo                                                *database.BatchFileOperationRepository
	orch                                                *applyOrchImpl
	org                                                 *organizer.Organizer
	movie                                               models.Movie
	source, subtitle, multipart, unrelated, dest, jobID string
	match                                               models.FileMatchInfo
}

func setupCopyIntentE2E(t *testing.T, slug string) *copyIntentE2EEnv {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, slug, "")
	fs, root, src, sub, part, other, match := pr260FencedFiles(t, slug)
	eng, repo := template.NewEngine(), database.NewBatchFileOperationRepository(db)
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}}, eng, nil)
	orch := newApplyOrchestrator(fs, org, nil, nil, ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}}, eng, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), slug, fs, nil, nil), nil, nil)
	return &copyIntentE2EEnv{db: db, fs: fs, repo: repo, orch: orch, org: org, movie: mv, source: src, subtitle: sub, multipart: part, unrelated: other, match: match, dest: filepath.Join(root, "library"), jobID: slug}
}

type pr260FailureArtifactFencer struct{}

func (pr260FailureArtifactFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}
func (pr260FailureArtifactFencer) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}

func pr260ArtifactFailureCommand(movie *models.Movie, match models.FileMatchInfo, dest string) ApplyCmd {
	return ApplyCmd{Movie: movie, PublicationFence: pr260FailureArtifactFencer{}, Match: match, DestPath: dest, Organize: OrganizeOptions{Skip: true}, Download: true}
}

type pr260PublicationFaultOrganizer struct {
	*organizer.Organizer
	planCalls, failPlanAt                                              int
	failExecute, noResult, missingSource, emptyFolder, changeGuardPath bool
	preExecute                                                         func(*organizer.OrganizePlan)
	afterExecute                                                       func(*organizer.OrganizePlan, *organizer.OrganizeResult)
	planOverride                                                       *organizer.OrganizePlan
	planErr                                                            error
	targetDir                                                          string
	onPlan                                                             func(organizer.OrganizeCmd)
	onSubPlan                                                          func(*organizer.OrganizePlan)
	execCount                                                          int32
}

func (o *pr260PublicationFaultOrganizer) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	o.planCalls++
	if o.onPlan != nil {
		o.onPlan(cmd)
	}
	if o.planCalls == o.failPlanAt {
		return nil, errors.New("publication plan denied")
	}
	if o.planOverride != nil || o.planErr != nil || o.Organizer == nil {
		return o.planOverride, o.planErr
	}
	plan, err := o.Organizer.PlanOrganize(ctx, cmd)
	if err == nil && o.changeGuardPath && o.planCalls == 2 {
		plan.TargetPath += ".changed"
	}
	if err == nil && o.targetDir != "" {
		plan.TargetDir, plan.TargetPath, plan.RenameFolder = o.targetDir, filepath.Join(o.targetDir, filepath.Base(plan.TargetPath)), true
	}
	return plan, err
}
func (o *pr260PublicationFaultOrganizer) PlanSourceExists(p *organizer.OrganizePlan) bool {
	return !o.missingSource && o.Organizer.PlanSourceExists(p)
}
func (o *pr260PublicationFaultOrganizer) PlanSubtitleMoves(p *organizer.OrganizePlan) []models.SubtitleMove {
	moves := o.Organizer.PlanSubtitleMoves(p)
	if o.onSubPlan != nil {
		o.onSubPlan(p)
	}
	return moves
}
func (o *pr260PublicationFaultOrganizer) ExecuteOrganizePlan(p *organizer.OrganizePlan, move bool, link organizer.LinkMode) (*organizer.OrganizeResult, error) {
	atomic.AddInt32(&o.execCount, 1)
	if o.failExecute {
		return nil, errors.New("final execution denied")
	}
	if o.noResult {
		return nil, nil
	}
	if o.preExecute != nil {
		o.preExecute(p)
	}
	res, err := o.Organizer.ExecuteOrganizePlan(p, move, link)
	if res != nil && o.afterExecute != nil {
		o.afterExecute(p, res)
	}
	if res != nil && o.emptyFolder {
		res.FolderPath = ""
	}
	return res, err
}

func g3OpFS(base afero.Fs, op, path *string, en *bool) *hookLstaterFS {
	hit := func(want, n string, dir bool) error {
		if dir {
			n = filepath.Dir(n)
		}
		if *en && *op == want && filepath.Clean(n) == filepath.Clean(*path) {
			return errors.New("fault: " + want)
		}
		return nil
	}
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onMkdirAll: func(p string, m os.FileMode) error {
				if *en && *op == "staged mkdir" && strings.Contains(p, ".javinizer-apply-") && strings.HasSuffix(p, ".source") {
					return errors.New("staged directory denied")
				}
				if e := hit("mkdir", p, false); e != nil {
					return e
				}
				return base.MkdirAll(p, m)
			},
			onMkdir: func(p string, m os.FileMode) error {
				if e := hit("temp", p, true); e != nil {
					return e
				}
				return base.Mkdir(p, m)
			},
			onStat: func(p string) (os.FileInfo, error) {
				if e := hit("stat", p, false); e != nil {
					return nil, e
				}
				return base.Stat(p)
			},
			onOpen: func(p string) (afero.File, error) {
				if e := hit("open", p, false); e != nil {
					return nil, e
				}
				return base.Open(p)
			},
			onRemove: func(p string) error {
				if e := hit("remove", p, false); e != nil {
					return e
				}
				return base.Remove(p)
			},
			onRename: func(o, n string) error {
				if e := hit("rename", n, false); e != nil {
					return e
				}
				if e := hit("rename_old", o, false); e != nil {
					return e
				}
				return base.Rename(o, n)
			},
			onOpenFile: func(n string, fl int, perm os.FileMode) (afero.File, error) {
				if fl&(os.O_WRONLY|os.O_CREATE) != 0 {
					if e := hit("write", n, false); e != nil {
						return nil, e
					}
				}
				if *en && strings.Contains(n, ".javinizer-apply-") && strings.HasSuffix(n, filepath.Base(*path)) {
					if *op == "staged create" {
						return nil, errors.New("staged create denied")
					}
					f, err := base.OpenFile(n, fl, perm)
					if err != nil || (*op != "staged write" && *op != "staged close") {
						return f, err
					}
					return &hookFile{
						File: f,
						onWrite: func(b []byte) (int, error) {
							if *op == "staged write" {
								return 0, errors.New("staged write denied")
							}
							return f.Write(b)
						},
						onClose: func() error {
							e := f.Close()
							if *op == "staged close" {
								return errors.New("staged close denied")
							}
							return e
						},
					}, nil
				}
				return base.OpenFile(n, fl, perm)
			},
		},
		onLstat: func(p string) (os.FileInfo, bool, error) {
			if e := hit("stat", p, false); e != nil {
				return nil, false, e
			}
			if l, ok := base.(afero.Lstater); ok {
				return l.LstatIfPossible(p)
			}
			i, e := base.Stat(p)
			return i, false, e
		},
	}
}

func g3StaticOpFS(base afero.Fs, op, path string) *hookLstaterFS {
	en := true
	return g3OpFS(base, &op, &path, &en)
}

func copyIntentOrganizer(base afero.Fs) *organizer.Organizer { return g3VerifiedOrg(base, true) }
func copyIntentCommand(movie *models.Movie, match models.FileMatchInfo, dest string) ApplyCmd {
	cmd := pr260ArtifactFailureCommand(movie, match, dest)
	cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.Download = false, false, false
	return cmd
}
func copyIntentPlans(t *testing.T, real *organizer.Organizer, stage *artifactStage, match models.FileMatchInfo, src, dest string) (staged, final *organizer.OrganizePlan) {
	t.Helper()
	staged, err := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: stage.stagedSource, Name: filepath.Base(src)}, Movie: stage.original.Movie, DestDir: stage.root, OperationMode: stage.original.OperationMode})
	require.NoError(t, err)
	final, err = real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: stage.original.Movie, DestDir: dest, OperationMode: stage.original.OperationMode})
	require.NoError(t, err)
	return staged, final
}
func nativeCrossDeviceDestination(t *testing.T, srcRoot string) string {
	t.Helper()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	probe := filepath.Join(srcRoot, "cross-device-probe")
	require.NoError(t, os.WriteFile(probe, []byte("probe"), 0o600))
	for _, parent := range []string{os.Getenv("JAVINIZER_TEST_CROSS_DEVICE_DIR"), cwd, os.TempDir()} {
		if parent == "" {
			continue
		}
		dest, err := os.MkdirTemp(parent, ".javinizer-crossdev-test-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dest) })
		pt := filepath.Join(dest, "probe")
		if rErr := os.Rename(probe, pt); nativeArtifactCrossDeviceError(rErr) {
			require.NoError(t, os.Remove(probe))
			return dest
		} else if rErr == nil {
			require.NoError(t, os.Rename(pt, probe))
		}
	}
	t.Skip("no writable second filesystem")
	return ""
}
func newResidentConfirmationFaultFS(base afero.Fs) (afero.Fs, *string, *bool) {
	target, armed := "", false
	return &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(p string) (os.FileInfo, bool, error) {
		if armed && p == target {
			armed = false
			return nil, true, os.ErrPermission
		}
		return base.(afero.Lstater).LstatIfPossible(p)
	}}, &target, &armed
}

type g3UnavailNativeInfo struct{ os.FileInfo }

func (g3UnavailNativeInfo) Sys() any { return struct{}{} }

type g3LegacyFencer struct{}

func (g3LegacyFencer) WithApplyPublicationFence(context.Context, string, int64, func(*models.Movie) error) error {
	return nil
}

type g3CheckpointOnlyLog struct {
	RevertLog
	calls    int
	terminal *ApplyResult
}

func (l *g3CheckpointOnlyLog) Complete(ctx context.Context, id OperationID, res *ApplyResult) error {
	if res != nil && res.PublicationFinalized {
		l.terminal = res
	}
	l.calls++
	if l.calls > 1 || res.OrganizeResult == nil || !res.OrganizeResult.PrimaryResident || res.OrganizeResult.NewPath != "" || len(res.OrganizeResult.Subtitles) != 0 {
		return nil
	}
	return l.RevertLog.Complete(ctx, id, res)
}

func g3OutcomeFence(movie *models.Movie, outcome string) database.ApplyPublicationFencer {
	if outcome == "pre-reject" {
		return &pr260FiniteAuthorityFence{authoritative: movie, result: os.ErrPermission}
	}
	return g3Fence(movie, map[string]error{"post-reject": os.ErrPermission}[outcome])
}

func g3LateBefore(org *organizer.Organizer, fn func()) *pr260PublicationFaultOrganizer {
	fired := false
	return &pr260PublicationFaultOrganizer{Organizer: org, preExecute: func(*organizer.OrganizePlan) {
		if !fired {
			fired = true
			fn()
		}
	}}
}

func TestArtifactStageNativeCrossDeviceDestination(t *testing.T) {
	for _, tc := range []struct{ move, rb bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
		t.Run(fmt.Sprintf("move=%v/rb=%v", tc.move, tc.rb), func(t *testing.T) {
			root, fs := t.TempDir(), afero.NewOsFs()
			dest, lib := nativeCrossDeviceDestination(t, root), filepath.Join(root, "library")
			g3SymOrSkip(t, dest, lib)
			src := filepath.Join(root, "incoming", "ABC-123.mkv")
			sources := map[string]string{src: "video", filepath.Join(filepath.Dir(src), "ABC-123.srt"): "subtitle", filepath.Join(filepath.Dir(src), "ABC-123-cd2.mkv"): "part two"}
			for p, b := range sources {
				wfWrite(t, fs, p, b)
			}
			mv := models.Movie{ID: "ABC-123", ContentID: "cross-device", Title: "Cross-device", RenderGeneration: 1}
			orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
			orch.organizer = g3VerifiedOrg(fs, true)
			fErr := map[bool]error{true: errors.New("fence rejected")}[tc.rb]
			res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, fErr), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: tc.move}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
			if tc.rb {
				require.ErrorIs(t, err, fErr)
				g3Body(t, fs, sources)
				require.Zero(t, g3CountRegFiles(fs, dest))
			} else {
				require.NoError(t, err)
				g3Body(t, fs, map[string]string{filepath.Join(dest, "movie", "movie.mkv"): "video", filepath.Join(dest, "movie", "movie.srt"): "subtitle", filepath.Join(dest, "movie", "movie-cd2.mkv"): "part two"})
				require.Contains(t, wfRead(t, fs, res.NFOPath), mv.Title)
			}
			pr260AssertStageGone(t, fs, dest)
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestArtifactStageInPlaceCopyPreservesSiblingLayout(t *testing.T) {
	for _, xdev := range []bool{false, true} {
		t.Run(fmt.Sprint(xdev), func(t *testing.T) {
			fs, root := afero.NewOsFs(), t.TempDir()
			inc := filepath.Join(root, "incoming")
			if xdev {
				g3SymOrSkip(t, nativeCrossDeviceDestination(t, root), inc)
			} else {
				require.NoError(t, fs.Mkdir(inc, 0o755))
			}
			src := filepath.Join(inc, "ABC-123 original.mkv")
			wfWrite(t, fs, src, "video")
			mv := models.Movie{ID: "ABC-123", ContentID: "inplace-copy-layout", RenderGeneration: 1}
			orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
			orch.organizer = g3NewOrg(t, fs, "renamed", "<ID>", operationmode.OperationModeInPlace, false, true)
			res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: inc, GenerateNFO: true, OperationMode: operationmode.OperationModeInPlace})
			require.True(t, err == nil && res.OrganizeResult.NewPath == filepath.Join(root, "renamed", "ABC-123.mkv"))
			g3Eq(t, fs, src, "video")
			require.NoDirExists(t, filepath.Join(inc, "renamed"))
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestAdversarialPrimaryModeCrossProduct(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
				for _, resFlag := range []bool{false, true} {
					for _, out := range []string{"success", "pre-reject", "post-reject"} {
						fs, root := afero.NewOsFs(), t.TempDir()
						inc, lib := filepath.Join(root, "incoming"), filepath.Join(root, "library")
						dest, folder, leaf := lib, "movie", map[bool]string{false: "ABC-123 original.mkv", true: "ABC-123.mkv"}[resFlag]
						if mode == operationmode.OperationModeOrganize && resFlag {
							inc = filepath.Join(lib, folder)
						} else if mode != operationmode.OperationModeOrganize {
							dest, folder = inc, map[bool]string{false: "renamed", true: "incoming"}[resFlag]
						}
						src := filepath.Join(inc, leaf)
						wfOSWrite(t, src, "original primary")
						pin := g3Pin(t, fs, src)
						if mode == operationmode.OperationModeOrganize && !move && link != organizer.LinkModeNone && !resFlag && !pr260LinkSupported(t, link, src) {
							continue
						}
						mv := models.Movie{ID: "ABC-123", ContentID: "mode-cp", Title: "Mode", RenderGeneration: 1}
						org := g3NewOrg(t, fs, folder, "<ID>", mode, false, true)
						match := models.FileMatchInfo{Path: src, Name: leaf, Extension: ".mkv", MovieID: mv.ID}
						plan, _ := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: dest, MoveFiles: move, LinkMode: link, OperationMode: mode})
						orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, !resFlag)
						orch.organizer = org
						res, err := orch.Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3OutcomeFence(&mv, out), Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: move, LinkMode: link}, GenerateNFO: !resFlag, OperationMode: mode})
						require.Equal(t, out != "success", err != nil)
						if out != "success" || !move || resFlag {
							g3MatchPin(t, fs, src, pin)
						} else {
							assert.NoFileExists(t, src)
						}
						if out == "success" {
							assert.Equal(t, plan.TargetPath, res.OrganizeResult.NewPath)
							assert.Equal(t, "original primary", wfOSRead(t, plan.TargetPath))
						}
						pr260AssertStageGone(t, fs, root)
					}
				}
			}
		}
	}
}

func TestAdversarialSidecarModeCrossProduct(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, move := range []bool{false, true} {
			for _, link := range []organizer.LinkMode{organizer.LinkModeNone, organizer.LinkModeHard, organizer.LinkModeSoft} {
				for _, out := range []string{"success", "pre-reject", "post-reject"} {
					fs, root := afero.NewOsFs(), t.TempDir()
					dir := filepath.Join(root, "incoming")
					src, sub, part := filepath.Join(dir, "ABC-123 original.mkv"), filepath.Join(dir, "ABC-123 original.en.srt"), filepath.Join(dir, "ABC-123 original-cd2.mkv")
					pins := map[string]artifactSourceIdentity{}
					for p, c := range map[string]string{src: "video", sub: "subtitle", part: "multipart"} {
						wfOSWrite(t, p, c)
						pins[p] = g3Pin(t, fs, p)
					}
					if mode == operationmode.OperationModeOrganize && !move && link != organizer.LinkModeNone && !pr260LinkSupported(t, link, src) {
						continue
					}
					mv := models.Movie{ID: "ABC-123", ContentID: "sidecar-cp", RenderGeneration: 1}
					org := g3NewOrg(t, fs, "renamed", "<ID>", mode, true, true)
					dest := map[bool]string{true: filepath.Join(root, "library"), false: dir}[mode == operationmode.OperationModeOrganize]
					match := models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}
					plan, _ := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: dest, MoveFiles: move, LinkMode: link, OperationMode: mode})
					res, err := (&applyOrchImpl{fs: fs, organizer: org}).Execute(t.Context(), ApplyCmd{Movie: &mv, PublicationFence: g3OutcomeFence(&mv, out), Match: match, DestPath: dest, Organize: OrganizeOptions{MoveFiles: move, LinkMode: link}, OperationMode: mode})
					require.Equal(t, out != "success", err != nil)
					if out != "success" || !move {
						g3MatchPins(t, fs, pins)
					} else {
						g3Gone(t, fs, src, sub, part)
					}
					if out == "success" {
						assert.Equal(t, plan.TargetPath, res.OrganizeResult.NewPath)
						assert.Equal(t, "subtitle", wfOSRead(t, filepath.Join(plan.TargetDir, "ABC-123.eng.srt")))
					}
				}
			}
		}
	}
}

func TestAdversarialNonOrganizeModeCrossProduct(t *testing.T) {
	for _, kind := range []string{"metadata", "metadata-noop", "preview"} {
		for _, out := range []string{"success", "pre-reject", "post-reject"} {
			fs, root := afero.NewOsFs(), t.TempDir()
			src := filepath.Join(root, "ABC-123 original.mkv")
			wfOSWrite(t, src, "video")
			pin := g3Pin(t, fs, src)
			mv := models.Movie{ID: "ABC-123", ContentID: "non-org", Title: "metadata", RenderGeneration: 1}
			cmd := ApplyCmd{Movie: &mv, PublicationFence: g3OutcomeFence(&mv, out), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv", MovieID: mv.ID}, DestPath: root, Organize: OrganizeOptions{Skip: true}, OperationMode: operationmode.OperationModeMetadataArtwork, GenerateNFO: kind == "metadata"}
			if kind == "preview" {
				cmd.OperationMode, cmd.DryRun = operationmode.OperationModePreview, true
			}
			res, err := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, kind == "metadata").Execute(t.Context(), cmd)
			require.Equal(t, kind == "metadata" && out != "success", err != nil)
			g3MatchPin(t, fs, src, pin)
			if kind == "metadata" && out == "success" {
				assert.FileExists(t, res.NFOPath)
			} else {
				require.Equal(t, 1, g3CountRegFiles(fs, root))
			}
		}
	}
}

func TestArtifactStageParentPermissionFallback(t *testing.T) {
	fs, root, src, _, _, _, match := pr260FencedFiles(t, "permission-fallback")
	w := &hookFS{Fs: fs, onMkdir: func(p string, m os.FileMode) error {
		if filepath.Clean(filepath.Dir(p)) == filepath.Clean(root) && strings.HasPrefix(filepath.Base(p), artifactStageDirPrefix) {
			return fmt.Errorf("staging parent: %w", os.ErrPermission)
		}
		return fs.Mkdir(p, m)
	}}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "permission-fallback"}, match, filepath.Dir(src))
	cmd.OperationMode, cmd.Organize.MoveFiles, cmd.Organize.Skip, cmd.Download = operationmode.OperationModeInPlaceNoRenameFolder, true, false, false
	st, _, err := (&applyOrchImpl{fs: w}).prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	_, ok := readArtifactStageAuthenticatedManifest(w, st.root)
	require.True(t, filepath.Dir(st.root) == filepath.Dir(src) && ok)
	st.cleanup()
	pr260AssertStageGone(t, w, filepath.Dir(src))
}

func TestArtifactStageParentNativeReadonlyParent(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX")
	}
	fs, parent := afero.NewOsFs(), t.TempDir()
	folder := filepath.Join(parent, "writable-media")
	src := filepath.Join(folder, "MIRD-281.mkv")
	wfOSWrite(t, src, "video")
	require.NoError(t, os.Chmod(parent, 0o555))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	mv := models.Movie{ID: "MIRD-281", ContentID: "native-parent-perm", RenderGeneration: 1}
	cmd := pr260ArtifactFailureCommand(&mv, models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv"}, folder)
	cmd.OperationMode, cmd.Download, cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.PublicationFence = operationmode.OperationModeInPlaceNoRenameFolder, false, false, true, g3Fence(&mv, nil)
	orch := &applyOrchImpl{fs: fs, organizer: g3NewOrg(t, fs, "", "renamed-video", operationmode.OperationModeInPlaceNoRenameFolder, false, false)}
	before := g3Stat(t, fs, src)
	st, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.True(t, err == nil && filepath.Dir(st.root) == folder)
	wfWrite(t, fs, filepath.Join(st.root, "renamed-video.nfo"), "metadata")
	require.NoError(t, st.publish(context.Background(), orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: filepath.Join(st.root, "renamed-video.mkv"), FolderPath: st.root}}, nil))
	g3Same(t, fs, filepath.Join(folder, "renamed-video.mkv"), before)
	st.cleanup()
	require.NoFileExists(t, src)
}

func TestArtifactStageNativeReadonlyLibraryRoot(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX")
	}
	fs, parent := afero.NewOsFs(), t.TempDir()
	lib, src := filepath.Join(parent, "library"), filepath.Join(parent, "ABC-123.mkv")
	require.NoError(t, fs.MkdirAll(filepath.Join(lib, "movie"), 0o755))
	wfWrite(t, fs, src, "video")
	require.NoError(t, fs.Chmod(lib, 0o555))
	t.Cleanup(func() { _ = fs.Chmod(lib, 0o755) })
	mv := models.Movie{ID: "ABC-123", ContentID: "ro-lib", RenderGeneration: 1}
	orch := pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, true)
	orch.organizer = g3VerifiedOrg(fs, false)
	res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: g3Fence(&mv, nil), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mkv"}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
	require.NoError(t, err)
	g3Here(t, fs, res.OrganizeResult.NewPath, res.NFOPath)
	wfNoExist(t, fs, src)
}

func TestResidentPrimaryCaseAliasRepeatAndUndo(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, move := range []bool{false, true} {
			for _, subFlag := range []bool{false, true} {
				t.Run(fmt.Sprintf("native=%v/move=%v/subtitle=%v", native, move, subFlag), func(t *testing.T) {
					if native && runtime.GOOS != "windows" {
						t.Skip("native Windows counterpart")
					}
					root := t.TempDir()
					var fs afero.Fs = afero.NewOsFs()
					if !native {
						fs = &stagedCaseFoldFS{Fs: fs, root: root}
					}
					lib, dir := filepath.Join(root, "library"), filepath.Join(root, "library", "abc-123")
					src, sub, part := filepath.Join(dir, "abc-123.mp4"), filepath.Join(dir, "abc-123.en.srt"), filepath.Join(dir, "abc-123-cd2.mp4")
					wfWrite(t, fs, src, "resident video")
					wfWrite(t, fs, part, "resident multipart")
					if subFlag {
						wfWrite(t, fs, sub, "resident subtitle")
					}
					orig, partInfo := g3Stat(t, fs, src), g3Stat(t, fs, part)
					db, _ := pr260ArtifactDB(t)
					repo := database.NewBatchFileOperationRepository(db)
					mv, eng := models.Movie{ID: "ABC-123", ContentID: "resident-case-alias"}, template.NewEngine()
					orch := newApplyOrchestrator(fs, g3NewOrg(t, fs, "<ID>", "<ID>", operationmode.OperationModeOrganize, true, false), nil, nil, ApplyConfig{}, eng, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "resident-alias", fs, nil, nil), nil, nil)
					cmd := ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize, PublicationFence: g3Fence(&mv, nil)}
					for i := 0; i < 2; i++ {
						res, err := orch.Execute(context.Background(), cmd)
						require.True(t, err == nil && !res.OrganizeResult.Moved && p3Ledger(t, repo, res.OperationID).PrimaryResident)
						g3Same(t, fs, src, orig)
						g3Same(t, fs, part, partInfo)
					}
					rev := g3RevertRepo(t, fs, repo, "resident-alias")
					require.True(t, rev.Failed == 0 && rev.Succeeded == 2)
					g3Same(t, fs, src, orig)
					g3Same(t, fs, part, partInfo)
				})
			}
		}
	}
}

func TestResidentPrimaryAliasLateTargetSubstitution(t *testing.T) {
	for _, move := range []bool{false, true} {
		for _, kind := range []string{"removed", "foreign", "symlink"} {
			fs, root := afero.NewOsFs(), t.TempDir()
			lib, src := filepath.Join(root, "library"), filepath.Join(root, "source.mp4")
			target, foreign := filepath.Join(lib, "ABC-123", "ABC-123.mp4"), filepath.Join(root, "foreign.mp4")
			wfWrite(t, fs, src, "resident source")
			wfWrite(t, fs, foreign, "foreign bytes")
			require.NoError(t, fs.MkdirAll(filepath.Dir(target), 0755))
			if err := os.Link(src, target); err != nil {
				t.Skipf("hardlink unsupported: %v", err)
			}
			if kind == "symlink" && !pr260LinkSupported(t, organizer.LinkModeSoft, foreign) {
				continue
			}
			orig := g3Stat(t, fs, src)
			db, _ := pr260ArtifactDB(t)
			repo := database.NewBatchFileOperationRepository(db)
			mv, eng := models.Movie{ID: "ABC-123", ContentID: "resident-late-alias"}, template.NewEngine()
			late := g3LateBefore(g3NewOrg(t, fs, "<ID>", "<ID>", operationmode.OperationModeOrganize, false, false), func() {
				require.NoError(t, fs.Remove(target))
				if kind == "foreign" {
					wfWrite(t, fs, target, "foreign target")
				} else if kind == "symlink" {
					require.NoError(t, os.Symlink(foreign, target))
				}
			})
			orch := newApplyOrchestrator(fs, late, nil, nil, ApplyConfig{}, eng, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "resident-late", fs, nil, nil), nil, nil)
			res, err := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: move}, OperationMode: operationmode.OperationModeOrganize, PublicationFence: g3Fence(&mv, nil)})
			require.Error(t, err)
			g3NoOwnLedger(t, p3Ledger(t, repo, res.OperationID))
			g3Same(t, fs, src, orig)
		}
	}
}

func TestResidentPrimaryAliasAdmissionDrift(t *testing.T) {
	env := setupCopyIntentE2E(t, "resident-drift")
	cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false)
	plan, _ := env.org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest})
	require.NoError(t, env.fs.MkdirAll(filepath.Dir(plan.TargetPath), 0755))
	require.NoError(t, os.Link(env.source, plan.TargetPath))
	st, _, err := env.orch.prepareArtifact(t.Context(), cmd)
	require.NoError(t, err)
	defer st.cleanup()
	require.NoError(t, env.fs.Rename(env.source, env.source+".saved"))
	wfWrite(t, env.fs, env.source, "foreign source")
	require.ErrorIs(t, st.publish(t.Context(), env.orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: st.stagedSource, FolderPath: filepath.Dir(st.stagedSource)}}, nil), errArtifactSourceChanged)
}

func TestResidentPrimaryNonresidentConfirmFailure(t *testing.T) {
	env := setupCopyIntentE2E(t, "resident-nonresident-confirm")
	fs, tp, ap := newResidentConfirmationFaultFS(env.fs)
	env.orch.fs, env.orch.organizer = fs, g3NewOrg(t, fs, "<ID>", "<ID>", operationmode.OperationModeOrganize, false, false)
	orig := observeBoundPrimaryPublish
	t.Cleanup(func() { observeBoundPrimaryPublish = orig })
	observeBoundPrimaryPublish = func(b *downloader.ReplacementBatch, target string, id *fsutil.BoundInstallIdentity) error {
		e := orig(b, target, id)
		*tp, *ap = target, true
		return e
	}
	_, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false))
	require.True(t, err != nil && !*ap)
}

func TestArtifactRehomeLeavesDeferredSiblingUntouched(t *testing.T) {
	fs := wfMemFS(t, map[string]string{"/source/movie-pt2.mp4": "orig", "/stage/movie-pt2.mp4": "foreign"})
	require.NoError(t, (&artifactStage{fs: fs, stagedSource: "/stage/movie.mp4", siblings: []artifactSibling{{sourcePath: "/source/movie-pt2.mp4", stagedPath: "/stage/movie-pt2.mp4", deferred: true}}}).rehomeRemainingSiblings("/stage/renamed.mp4", nil))
	wfNoExist(t, fs, "/stage/renamed-pt2.mp4")
}

func TestArtifactInstallTreeExcludesExplicitVideoPath(t *testing.T) {
	fs, calls := wfMemFS(t, map[string]string{"/stage/movie.mp4": "v"}), 0
	p, err := (&artifactStage{fs: fs, root: "/stage", finalRoot: "/published"}).installTree("/stage/movie.mp4", "", nil, "", "", func([]models.DeleteEntry) error { calls++; return nil })
	require.True(t, err == nil && !p && calls == 0)
	wfNoExist(t, fs, "/published/movie.mp4")
}

func TestStationaryPrimaryMoveUndo(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, term := range []string{"complete", "failed", "checkpoint only"} {
			for _, mut := range []string{"none", "missing", "foreign", "symlink"} {
				fs, root := afero.NewOsFs(), t.TempDir()
				lib, dir := filepath.Join(root, "library"), filepath.Join(root, "library", "ABC-123")
				src := filepath.Join(dir, "ABC-123.mp4")
				wfWrite(t, fs, src, "primary")
				before := g3Stat(t, fs, src)
				wfWrite(t, fs, filepath.Join(dir, "ABC-123.en.srt"), "subtitle")
				wfWrite(t, fs, filepath.Join(dir, "ABC-123-cd2.mp4"), "part")
				db, path := pr260ArtifactDB(t)
				repo := database.NewBatchFileOperationRepository(db)
				mv, eng := models.Movie{ID: "ABC-123", ContentID: "stationary"}, template.NewEngine()
				orch := newApplyOrchestrator(fs, g3NewOrg(t, fs, "<ID>", "<ID>", mode, true, true), nil, nil, ApplyConfig{}, eng, NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "stationary", fs, nil, nil), nil, nil)
				cmd := ApplyCmd{Movie: &mv, Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}, DestPath: lib, Organize: OrganizeOptions{MoveFiles: true}, OperationMode: mode, PublicationFence: g3Fence(&mv, nil)}
				var termRes []*ApplyResult
				for i := 0; i < 2; i++ {
					if term == "checkpoint only" {
						orch.revertLog = &g3CheckpointOnlyLog{RevertLog: NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "stationary", fs, nil, nil)}
					}
					res, err := orch.Execute(context.Background(), cmd)
					require.True(t, err == nil && res.OrganizeResult.PrimaryResident && !res.OrganizeResult.Moved)
					if term == "failed" {
						seedFailedHistoryStatus(t, repo, res.OperationID)
					}
					if term == "checkpoint only" {
						termRes = append(termRes, orch.revertLog.(*g3CheckpointOnlyLog).terminal)
					}
				}
				switch mut {
				case "missing":
					require.NoError(t, fs.Remove(src))
				case "foreign":
					require.NoError(t, fs.Rename(src, src+".saved"))
					wfWrite(t, fs, src, "foreign")
				case "symlink":
					require.NoError(t, fs.Rename(src, src+".saved"))
					g3SymOrSkip(t, src+".saved", src)
				}
				recDB, err := database.New(&database.Config{Type: "sqlite", DSN: path, LogLevel: "error"})
				require.NoError(t, err)
				recRepo := database.NewBatchFileOperationRepository(recDB)
				if term == "checkpoint only" {
					unt := &publicationNoMutationFS{Fs: fs}
					h, e := history.NewReverter(unt, recRepo).RevertBatch(context.Background(), "stationary")
					require.True(t, e == nil && h.Failed == 2 && unt.writes == 0)
					log := NewDBRevertLog(recRepo, NewRevertLogConfig(true, nil), "stationary", fs, nil, nil)
					for _, c := range termRes {
						require.NoError(t, log.Complete(context.Background(), c.OperationID, c))
					}
				}
				rev := history.NewReverter(fs, recRepo)
				undo, err := rev.RevertBatch(context.Background(), "stationary")
				require.True(t, err == nil && undo.Failed == 0 && undo.Succeeded == 2)
				_ = recDB.Close()
				if mut == "none" {
					g3Same(t, fs, src, before)
				}
			}
		}
	}
}

func TestStationaryPrimaryOwnershipControls(t *testing.T) {
	for _, kind := range []string{"fresh move", "directory move", "legacy ledger", "late foreign", "late missing", "late symlink", "checkpoint failure", "cancelled"} {
		env := setupCopyIntentE2E(t, "stationary-control")
		mode := operationmode.OperationModeOrganize
		if kind == "directory move" {
			require.NoError(t, env.fs.Remove(env.multipart))
			require.NoError(t, env.fs.Remove(env.unrelated))
			mode = operationmode.OperationModeInPlace
		}
		org := g3NewOrg(t, env.fs, "<ID>", "<ID>", mode, false, true)
		cmd := pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), mode, false, true, organizer.LinkModeNone, false, false)
		cmd.Organize.ForceUpdate = false
		if kind != "fresh move" {
			dir := map[bool]string{true: filepath.Dir(env.source), false: filepath.Join(env.dest, env.movie.ID)}[kind == "directory move"]
			src := filepath.Join(dir, env.movie.ID+".mp4")
			require.NoError(t, env.fs.MkdirAll(dir, 0755))
			require.NoError(t, env.fs.Rename(env.source, src))
			env.source, cmd.Match.Path, cmd.Match.Name = src, src, filepath.Base(src)
		}
		env.orch.organizer = org
		if strings.HasPrefix(kind, "late ") {
			env.orch.organizer = g3LateBefore(org, func() {
				require.NoError(t, env.fs.Rename(env.source, env.source+".saved"))
				if kind == "late foreign" {
					wfWrite(t, env.fs, env.source, "foreign")
				} else if kind == "late symlink" {
					g3SymOrSkip(t, env.source+".saved", env.source)
				}
			})
		}
		ctx := context.Background()
		if kind == "cancelled" {
			var c context.CancelFunc
			ctx, c = context.WithCancel(ctx)
			c()
		}
		if kind == "checkpoint failure" {
			env.orch.revertLog = &completeCallFaultLog{RevertLog: env.orch.revertLog, failAt: 1}
		}
		before := g3Stat(t, env.fs, env.source)
		res, err := env.orch.Execute(ctx, cmd)
		if kind == "cancelled" || kind == "checkpoint failure" || strings.HasPrefix(kind, "late ") {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		if kind == "legacy ledger" {
			require.NoError(t, env.db.Model(&models.BatchFileOperation{}).Where("id = ?", res.OperationID).Updates(map[string]any{"generated_files": "", "new_path": env.source}).Error)
		}
		require.Equal(t, kind == "legacy ledger", g3Revert(t, env).Failed == 1)
		g3Same(t, env.fs, env.source, before)
	}
}

func TestCleanupRevalidationAndDeferredMultipartAndTreeRetry(t *testing.T) {
	for _, unavail := range []string{"lookup", "kernel"} {
		base := afero.NewMemMapFs()
		root := seedStagingRoot(t, base, "/library", nil)
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base}, onLstat: func(p string) (os.FileInfo, bool, error) {
			if filepath.Clean(p) == filepath.Clean(root) && unavail == "lookup" {
				return nil, false, errors.New("unavail")
			}
			i, e := base.Stat(p)
			if e == nil && unavail == "kernel" && filepath.Clean(p) == filepath.Clean(root) {
				i = g3UnavailNativeInfo{i}
			}
			return i, false, e
		}}
		(&artifactStage{fs: fs, root: root}).cleanup()
		_, ok := artifactStageReclaimableIdentity(fs, root)
		assert.False(t, ok)
	}
	for _, seam := range []string{"completion stamp", "proof write", "proof publication", "quarantine rename", "proof carry", "retry"} {
		base, parent := afero.NewOsFs(), t.TempDir()
		root := seedStagingRoot(t, base, parent, nil)
		fired, aside, swapErr := false, "", error(nil)
		plant := func(p string) error {
			st, err := base.Stat(p)
			if err != nil {
				return err
			}
			fired, aside = true, p+".retained"
			if err := base.Rename(p, aside); err != nil {
				swapErr = err
				return err
			}
			wfWrite(t, base, filepath.Join(p, "foreign.bin"), "foreign")
			return base.Chtimes(p, st.ModTime(), st.ModTime())
		}
		st := &artifactStage{root: root, fs: &hookLstaterFS{hookFS: hookFS{
			Fs: base,
			onOpen: func(p string) (afero.File, error) {
				f, e := base.Open(p)
				if e == nil && (!fired || swapErr != nil) && seam == "retry" && strings.Contains(p, artifactStageQuarantineMark) {
					if fi, se := f.Stat(); se == nil && fi.IsDir() {
						if pe := plant(p); pe != nil {
							_ = f.Close()
							return nil, pe
						}
					}
				}
				return f, e
			},
			onOpenFile: func(p string, fl int, m os.FileMode) (afero.File, error) {
				if !fired && ((seam == "completion stamp" && strings.HasPrefix(p, filepath.Join(root, artifactStageManifestName)+".jv-stage.")) || (seam == "proof write" && strings.HasPrefix(p, artifactStageProofPath(root)+".jv-stage."))) {
					if e := plant(root); e != nil {
						return nil, e
					}
				}
				return base.OpenFile(p, fl, m)
			},
			onRename: func(o, n string) error {
				if !fired && ((seam == "quarantine rename" && o == root) || (seam == "proof carry" && o == artifactStageProofPath(root))) {
					if e := plant(map[bool]string{true: strings.TrimSuffix(n, artifactStageProofSuffix), false: root}[seam == "proof carry"]); e != nil {
						return e
					}
				}
				e := base.Rename(o, n)
				if e == nil && !fired && seam == "proof publication" && n == artifactStageProofPath(root) {
					return plant(root)
				}
				return e
			},
			onRemoveAll: func(p string) error {
				if !fired && seam == "retry" {
					if e := plant(p); e != nil {
						return e
					}
					return errors.New("sharing")
				}
				return base.RemoveAll(p)
			},
		}}}
		st.cleanup()
		require.True(t, fired)
		if !(runtime.GOOS == "windows" && seam == "retry" && swapErr != nil) {
			sweepArtifactStaging(base, parent)
			g3Eq(t, base, filepath.Join(st.root, "foreign.bin"), "foreign")
		}
	}
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/stage", 0o755))
	id := captureArtifactStageDirIdentity(mem, "/stage", g3Stat(t, mem, "/stage"))
	require.NoError(t, removeArtifactTreeWithRetry(&hookFS{Fs: mem, onRemoveAll: func(string) error { return os.ErrNotExist }}, "/stage", id))
	require.NoError(t, mem.RemoveAll("/stage"))
	require.NoError(t, removeArtifactTreeWithRetry(mem, "/stage", id))
	newLateFS := func(base afero.Fs, kind string) (afero.Fs, *string, *bool, *bool) {
		target, pub, fired, ins := "", false, false, 0
		return &hookFS{
			Fs: base,
			onRename: func(o, n string) error {
				if kind == "compensation refusal" && fired && filepath.Clean(o) == filepath.Clean(target) {
					return errors.New("refused")
				}
				if strings.HasSuffix(n, "-cd2.mp4") && strings.Contains(n, string(filepath.Separator)+"library"+string(filepath.Separator)) {
					target = n
					if kind == "source cleanup" && !pub && strings.Contains(o, ".vac.") && !strings.Contains(o, ".nrstg.") {
						return fmt.Errorf("xdev: %w", syscall.EXDEV)
					}
					if e := base.Rename(o, n); e != nil {
						return e
					}
					pub = true
					return nil
				}
				return base.Rename(o, n)
			},
			onOpenFile: func(p string, fl int, m os.FileMode) (afero.File, error) {
				if (kind == "busy refusal" && strings.HasSuffix(p, "-cd2.mp4"+fsutil.ReplacementBusySuffix)) || (kind == "source cleanup" && pub && !fired && strings.Count(p, ".vac.") >= 2 && strings.Contains(p, "-cd2.mp4.vac.")) {
					fired = true
					return nil, errors.New("denied")
				}
				return base.OpenFile(p, fl, m)
			},
			onStat: func(p string) (os.FileInfo, error) {
				if pub && filepath.Clean(p) == filepath.Clean(target) {
					ins++
					if !fired && (((kind == "rollback arm" || kind == "compensation refusal") && ins == 1) || (kind == "confirmation" && ins == 2)) {
						fired = true
						return nil, errors.New("unavail")
					}
				}
				return base.Stat(p)
			},
		}, &target, &pub, &fired
	}
	for _, kind := range []string{"source cleanup", "rollback arm", "confirmation", "compensation refusal"} {
		var target *string
		var pub, fired *bool
		var under afero.Fs
		_, db, orch, mv, match, dest := g3BuildDefArmEnv(t, "mp-late-"+kind, func(b afero.Fs) afero.Fs {
			under = b
			var f afero.Fs
			f, target, pub, fired = newLateFS(b, kind)
			return f
		}, nil)
		_, err := orch.Execute(t.Context(), pr260FencedCommand(&mv, match, dest, pr260FencedCounter(t, db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
		require.True(t, err != nil && *pub && *fired)
		if kind == "compensation refusal" {
			g3Eq(t, under, *target, "part two")
		} else {
			wfNoExist(t, under, *target)
		}
	}
	for _, tc := range []struct {
		name     string
		policy   videocollision.Policy
		decision bool
	}{{"occupied", "", false}, {"occupied typed policy", videocollision.Fail, false}, {"occupied typed decision", "", true}, {"busy refusal", "", false}, {"source drift", "", false}, {"unknown admission", "", false}} {
		occ := strings.HasPrefix(tc.name, "occupied")
		var under afero.Fs
		_, db, orch, mv, match, dest := g3BuildDefArmEnv(t, "mp-adm-"+tc.name, func(b afero.Fs) afero.Fs { under = b; f, _, _, _ := newLateFS(b, tc.name); return f }, nil)
		mp := strings.TrimSuffix(match.Path, filepath.Ext(match.Path)) + "-cd2.mp4"
		cmd := pr260FencedCommand(&mv, match, dest, pr260FencedCounter(t, db), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
		cmd.Organize.VideoCollisionPolicy = tc.policy
		plan, _ := orch.organizer.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: dest, MoveFiles: true})
		target := filepath.Join(plan.TargetDir, stagedArtifactSiblingName(filepath.Base(match.Path), filepath.Base(plan.TargetPath), filepath.Base(mp)))
		if tc.decision {
			cmd.Organize.VideoCollisionDecisions = map[string]videocollision.Decision{match.Path: {Source: match.Path, Destination: plan.TargetPath, Policy: videocollision.Fail}}
		}
		if tc.name == "unknown admission" {
			st, sCmd, _ := orch.prepareArtifact(t.Context(), cmd)
			defer st.cleanup()
			for i := range st.siblings {
				if st.siblings[i].deferred {
					st.siblings[i].identity.known = false
				}
			}
			state := &applyPipelineState{movie: &mv, artifact: st}
			require.NoError(t, orch.stepOrganize(t.Context(), sCmd, state, &stepCompletion{}))
			require.ErrorContains(t, st.publish(t.Context(), orch, state, nil), "admission identity unavailable")
		} else {
			if occ || tc.name == "source drift" {
				orch.organizer = &pr260PublicationFaultOrganizer{Organizer: orch.organizer.(*organizer.Organizer), afterExecute: func(*organizer.OrganizePlan, *organizer.OrganizeResult) {
					wfWrite(t, under, map[bool]string{true: target, false: mp}[occ], "foreign")
				}}
			}
			_, err := orch.Execute(t.Context(), cmd)
			require.Equal(t, !occ || tc.policy != "" || tc.decision, err != nil)
		}
	}
}

func TestDeferredCopyMovePinsSuccessorsAndCrashReplay(t *testing.T) {
	const sidecarSucc, priSucc = "foreign successor — subtitle", "foreign successor — video"
	base, root, src, _, _, _, match := pr260FencedFiles(t, "copied-sidecar-successor")
	wfWrite(t, base, filepath.Join(root, "incoming", "PR260-COPIED-SIDECAR-SUCCESSOR.eng.srt"), "subtitle-eng")
	dest, real := filepath.Join(root, "library"), g3VerifiedOrg(base, true)
	var swapped string
	flt := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
		var copied []string
		for _, sr := range res.Subtitles {
			if sr.Copied && sr.NewPath != "" {
				copied = append(copied, sr.NewPath)
			}
		}
		sort.Strings(copied)
		swapped = copied[1]
		require.NoError(t, base.Remove(swapped))
		wfWrite(t, base, swapped, sidecarSucc)
	}}
	st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: base, organizer: flt, revertLog: &completeCallFaultLog{deleteReconcileErr: errors.New("reconcile fail")}}, real, base, root, src, dest, match, copyIntentCommand(&models.Movie{ContentID: "copied-sidecar-successor"}, match, dest))
	defer st.cleanup()
	require.ErrorContains(t, err, "reconcile copy-installed delete intents")
	g3Eq(t, base, swapped, sidecarSucc)
	for _, tc := range []struct {
		name, swapKind   string
		move, injectFail bool
		link             organizer.LinkMode
	}{{"copy_rec", "regular", false, true, organizer.LinkModeNone}, {"copy_ok", "regular", false, false, organizer.LinkModeNone}, {"move_ret", "regular", true, false, organizer.LinkModeNone}, {"soft_reg", "regular", false, true, organizer.LinkModeSoft}, {"soft_sym", "symlink", false, true, organizer.LinkModeSoft}} {
		b, r, s, _, _, _, m := pr260FencedFiles(t, "pri-succ-"+tc.name)
		if tc.link == organizer.LinkModeSoft && !pr260LinkSupported(t, organizer.LinkModeSoft, s) {
			continue
		}
		d, org, ft := filepath.Join(r, "library"), g3VerifiedOrg(b, true), filepath.Join(r, "foreign-target")
		wfWrite(t, b, ft, priSucc)
		vd, ledger := "", &completeCallFaultLog{}
		if tc.injectFail {
			ledger.deleteReconcileErr = errors.New("reconcile fail")
		}
		f := &pr260PublicationFaultOrganizer{Organizer: org, afterExecute: func(p *organizer.OrganizePlan, res *organizer.OrganizeResult) {
			if filepath.Clean(p.SourcePath) != filepath.Clean(s) || (tc.link == organizer.LinkModeNone && res.InstalledIdentity == nil) || (tc.link == organizer.LinkModeSoft && !res.Moved) {
				return
			}
			vd = p.TargetPath
			require.NoError(t, b.Remove(vd))
			if tc.swapKind == "symlink" {
				require.NoError(t, os.Symlink(ft, vd))
			} else {
				wfWrite(t, b, vd, priSucc)
			}
		}}
		stP, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: b, organizer: f, revertLog: ledger}, org, b, r, s, d, m, g3VerifiedCmd("pri-succ-"+tc.name, m, d, tc.move, tc.link))
		defer stP.cleanup()
		require.Equal(t, tc.injectFail, err != nil)
		g3Eq(t, b, vd, priSucc)
	}
	b, r, s, _, _, _, m := pr260FencedFiles(t, "pri-obs-wrap")
	d, org, oldObs, inj := filepath.Join(r, "library"), g3VerifiedOrg(b, false), observeBoundPrimaryPublish, errors.New("injected observe")
	t.Cleanup(func() { observeBoundPrimaryPublish = oldObs })
	observeBoundPrimaryPublish = func(*downloader.ReplacementBatch, string, *fsutil.BoundInstallIdentity) error { return inj }
	stO, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: b, organizer: org}, org, b, r, s, d, m, copyIntentCommand(&models.Movie{ContentID: "pri-obs-wrap"}, m, d))
	defer stO.cleanup()
	require.ErrorIs(t, err, inj)
	observeBoundPrimaryPublish = oldObs
	bh, rh, sh, _, _, _, mh := pr260FencedFiles(t, "hardlink-postlink")
	dh, tgt, armed, fired := filepath.Join(rh, "library"), "", false, false
	faultFS := &hookLstaterFS{hookFS: hookFS{Fs: bh}, onLstat: func(n string) (os.FileInfo, bool, error) {
		if armed && !fired && tgt != "" && filepath.Clean(n) == filepath.Clean(tgt) {
			if _, e := bh.Stat(n); e == nil {
				fired = true
				if bh.Remove(n) == nil {
					_ = afero.WriteFile(bh, n, []byte(priSucc), 0o644)
				}
			}
		}
		return bh.(afero.Lstater).LstatIfPossible(n)
	}}
	orgH := g3VerifiedOrg(faultFS, false)
	stH, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: faultFS, organizer: &pr260PublicationFaultOrganizer{Organizer: orgH, preExecute: func(p *organizer.OrganizePlan) {
		if filepath.Clean(p.SourcePath) == filepath.Clean(sh) {
			tgt, armed = p.TargetPath, true
		}
	}}}, orgH, faultFS, rh, sh, dh, mh, g3VerifiedCmd("hardlink-postlink", mh, dh, false, organizer.LinkModeHard))
	defer stH.cleanup()
	require.True(t, errors.Is(err, fsutil.ErrPublishSuccessorUnproven) && fired)
	for _, tc := range []struct {
		name                     string
		subs, failExec, denyOpen bool
		link                     organizer.LinkMode
		ledger                   *completeCallFaultLog
		doctor, wantErr          string
	}{
		{"order", true, true, false, organizer.LinkModeNone, &completeCallFaultLog{}, "", "final execution denied"},
		{"digest_fault", false, false, true, organizer.LinkModeNone, &completeCallFaultLog{}, "", "pin deferred primary copy digest"},
		{"journal_fault", false, false, false, organizer.LinkModeNone, &completeCallFaultLog{deleteErr: errors.New("down"), deleteFailAt: 1}, "", "record deferred primary copy intent"},
		{"reconcile_ok", true, false, false, organizer.LinkModeNone, &completeCallFaultLog{}, "", ""},
		{"reconcile_fault", true, false, false, organizer.LinkModeNone, &completeCallFaultLog{deleteReconcileErr: errors.New("down")}, "", "reconcile copy-installed delete intents"},
		{"seal_fault", true, false, false, organizer.LinkModeNone, &completeCallFaultLog{sealErr: errors.New("down")}, "", "seal deferred primary copy pin"},
		{"soft_link_pin", true, false, false, organizer.LinkModeSoft, &completeCallFaultLog{}, "", ""},
		{"hard_link_pin", true, false, false, organizer.LinkModeHard, &completeCallFaultLog{}, "", ""},
		{"sub_pub_completed", true, false, false, organizer.LinkModeNone, &completeCallFaultLog{}, "completed", ""},
		{"sub_plain_err", true, false, false, organizer.LinkModeNone, &completeCallFaultLog{}, "plain", ""},
	} {
		b, r, s, _, _, _, m := pr260FencedFiles(t, "pin-"+tc.name)
		d, real := filepath.Join(r, "library"), g3VerifiedOrg(b, tc.subs)
		var org organizer.OrganizerInterface = real
		if tc.failExec || tc.doctor != "" {
			org = &pr260PublicationFaultOrganizer{Organizer: real, failExecute: tc.failExec, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
				for i := range res.Subtitles {
					res.Subtitles[i].Copied = false
					res.Subtitles[i].Error = map[string]error{"completed": fmt.Errorf("kept (%w)", fsutil.ErrPublishCompleted), "plain": errors.New("plain err")}[tc.doctor]
				}
			}}
		}
		orch := &applyOrchImpl{fs: b, organizer: org, revertLog: tc.ledger}
		cmd := copyIntentCommand(&models.Movie{ContentID: "pin-" + tc.name}, m, d)
		cmd.Organize.LinkMode = tc.link
		st, _, err := orch.prepareArtifact(context.Background(), cmd)
		require.NoError(t, err)
		defer st.cleanup()
		sp, _ := copyIntentPlans(t, real, st, m, s, d)
		if tc.denyOpen {
			st.fs = &hookFS{Fs: b, onOpen: func(n string) (afero.File, error) {
				if n == s {
					return nil, errors.New("denied")
				}
				return b.Open(n)
			}}
		}
		err = st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: sp.TargetPath, FolderPath: sp.TargetDir}}, nil)
		require.Equal(t, tc.wantErr != "", err != nil)
	}
	b, _, s, _, _, _, _ = pr260FencedFiles(t, "pin-entry-shapes")
	si, target := g3Stat(t, b, s), filepath.Join(t.TempDir(), "out.mkv")
	plan := &organizer.OrganizePlan{SourcePath: s, TargetPath: target}
	stE := &artifactStage{fs: b, sourcePath: s, sourceIdentity: captureArtifactSourceIdentity(b, s, si)}
	for _, mode := range []organizer.LinkMode{organizer.LinkModeSoft, organizer.LinkModeNone, organizer.LinkModeHard} {
		stE.original.Organize.LinkMode = mode
		_, err := stE.deferredPrimaryDeleteEntry(plan)
		require.NoError(t, err)
	}
	_, err = stE.deferredPrimaryDeleteEntry(&organizer.OrganizePlan{SourcePath: target, TargetPath: target})
	require.Error(t, err)
	_, err = (&artifactStage{fs: b, sourcePath: s, original: ApplyCmd{Organize: OrganizeOptions{LinkMode: organizer.LinkModeHard}}}).deferredPrimaryDeleteEntry(plan)
	require.Error(t, err)
	stE.original.Organize.LinkMode, stE.fs = organizer.LinkModeNone, &hookFS{Fs: b, onOpen: func(string) (afero.File, error) { return nil, errors.New("denied") }}
	_, err = stE.deferredPrimaryDeleteEntry(plan)
	require.Error(t, err)
	prev, sent := symlinkLinkTargetFn, errors.New("symlink fail")
	symlinkLinkTargetFn = func(string) (string, error) { return "", sent }
	t.Cleanup(func() { symlinkLinkTargetFn = prev })
	stE.original.Organize.LinkMode = organizer.LinkModeSoft
	_, err = stE.deferredPrimaryDeleteEntry(plan)
	require.ErrorIs(t, err, sent)
	symlinkLinkTargetFn = prev
	for _, tc := range []struct{ norm, fail bool }{{false, false}, {false, true}, {true, false}} {
		bm, rm, _, sbm, _, _, mm := pr260FencedFiles(t, "mv-pc")
		if tc.norm {
			ns := filepath.Join(filepath.Dir(sbm), strings.TrimSuffix(filepath.Base(sbm), ".srt")+".en.srt")
			require.NoError(t, bm.Rename(sbm, ns))
			sbm = ns
		}
		dm, real, ledger := filepath.Join(rm, "library"), g3VerifiedOrg(bm, true), &completeCallFaultLog{}
		if tc.fail {
			ledger.reconcileErr = errors.New("down")
		}
		flt := &pr260PublicationFaultOrganizer{Organizer: real, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
			for i := range res.Subtitles {
				res.Subtitles[i].Moved, res.Subtitles[i].Error = false, fmt.Errorf("kept (%w)", fsutil.ErrPublishCompleted)
			}
		}}
		orch := &applyOrchImpl{fs: bm, organizer: flt, revertLog: ledger}
		stM, _, _ := orch.prepareArtifact(context.Background(), g3VerifiedCmd("mv-pc", mm, dm, true, organizer.LinkModeNone))
		defer stM.cleanup()
		pp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: mm, Movie: stM.original.Movie, DestDir: dm, MoveFiles: true, OperationMode: stM.original.OperationMode})
		subT := real.PlanSubtitleMoves(pp)[0].NewPath
		err = stM.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pp.TargetPath, FolderPath: pp.TargetDir}}, nil)
		require.Equal(t, tc.fail, err != nil)
		if !tc.fail {
			assert.Contains(t, ledger.keepCaptured, models.FileMove{OriginalPath: sbm, NewPath: subT})
		}
	}
	for _, kind := range []string{"installed", "foreign_link", "regular"} {
		db, _ := pr260ArtifactDB(t)
		mv := pr260FencedMovie(t, db, "soft-crash-"+kind, "")
		fs, r, s, _, _, _, m := pr260FencedFiles(t, "soft-crash-"+kind)
		d, repo := filepath.Join(r, "library"), database.NewBatchFileOperationRepository(db)
		log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "soft-crash-"+kind, fs, nil, nil)
		opID, _ := log.Begin(context.Background(), ApplyCmd{Movie: &mv, Match: m, DestPath: d, Organize: OrganizeOptions{LinkMode: organizer.LinkModeSoft}})
		vt := filepath.Join(d, "movie", filepath.Base(s))
		require.NoError(t, fs.MkdirAll(filepath.Dir(vt), 0o755))
		pinT, _ := organizer.SymlinkLinkTarget(s)
		require.NoError(t, log.RecordDeleteIntent(context.Background(), opID, []models.DeleteEntry{{Path: vt, LinkTarget: pinT}}))
		switch kind {
		case "installed":
			g3SymOrSkip(t, s, vt)
		case "foreign_link":
			fl := filepath.Join(r, "foreign.mkv")
			wfWrite(t, fs, fl, "foreign")
			g3SymOrSkip(t, fl, vt)
		case "regular":
			wfWrite(t, fs, vt, "foreign")
		}
		require.NoError(t, db.Model(&models.BatchFileOperation{}).Where("id = ?", mustParseOpID(t, opID)).Update("new_path", vt).Error)
		require.Equal(t, 1, g3RevertRepo(t, fs, repo, "soft-crash-"+kind).Succeeded)
	}
}

func TestPR260PublicationFaultsByteIdenticalAndBusyRelease(t *testing.T) {
	for _, tc := range []struct{ op, want string }{
		{"staged mkdir", "create staged source directory"}, {"staged create", "create staged source"},
		{"staged write", "stage artifact source"}, {"staged close", "close staged source"},
		{"open", "artifact staging source directory"}, {"stat", "artifact staging sibling"},
	} {
		base, root, src, sub, _, _, match := pr260FencedFiles(t, "copy-"+tc.op)
		p := map[bool]string{true: filepath.Dir(src), false: sub}[tc.op == "open"]
		fs := g3StaticOpFS(base, tc.op, p)
		_, _, err := (&applyOrchImpl{fs: fs, organizer: subtitleStagingOrganizer(fs)}).prepareArtifact(context.Background(), ApplyCmd{Movie: &models.Movie{ContentID: "pr260-copy"}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, DestPath: filepath.Join(root, "pub"), Organize: OrganizeOptions{MoveFiles: true}})
		require.ErrorContains(t, err, tc.want)
	}
	for _, tc := range []struct {
		name, want string
		mutate     func(*ApplyCmd, string)
	}{
		{"missing_dest", "requires a destination path", func(c *ApplyCmd, _ string) { c.DestPath = "" }},
		{"missing_src", "requires a source path", func(c *ApplyCmd, _ string) { c.Match.Path = "" }},
		{"nonregular", "non-regular source", func(c *ApplyCmd, s string) { c.Match.Path = filepath.Dir(s) }},
		{"missing_file", "artifact staging source", func(c *ApplyCmd, s string) { c.Match.Path = s + ".missing" }},
		{"legacy_fencer", "lacks artifact capability", func(c *ApplyCmd, _ string) {
			c.PublicationFence, c.Organize.Skip, c.Download = g3LegacyFencer{}, true, true
		}},
	} {
		fs, root, src, _, _, _, match := pr260FencedFiles(t, "pre-"+tc.name)
		cmd := ApplyCmd{Movie: &models.Movie{ContentID: "pre"}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, DestPath: filepath.Join(root, "pub"), Organize: OrganizeOptions{MoveFiles: true}}
		tc.mutate(&cmd, src)
		_, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
		require.ErrorContains(t, err, tc.want)
	}
	fs, root, _, _, _, _, match := pr260FencedFiles(t, "escaped")
	st, _, _ := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "esc"}, match, filepath.Join(root, "pub")))
	defer st.cleanup()
	outside := filepath.Join(root, "outside.nfo")
	_, err := st.finalPath(outside)
	require.ErrorContains(t, err, "escapes staging area")
	require.ErrorContains(t, st.publish(context.Background(), &applyOrchImpl{fs: fs}, &applyPipelineState{nfoPath: outside}, nil), "escapes staging area")
	_, err = (&previewOrchImpl{}).Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "ABC-001"}})
	require.ErrorContains(t, err, "filesystem not configured")
	for _, ow := range []bool{false, true} {
		e := setupCopyIntentE2E(t, fmt.Sprintf("id-%v", ow))
		cmd := copyIntentCommand(&e.movie, e.match, e.dest)
		cmd.OverwriteExistingMedia = ow
		st, _, _ := e.orch.prepareArtifact(context.Background(), cmd)
		defer st.cleanup()
		opID, _ := e.orch.revertLog.Begin(context.Background(), ApplyCmd{Movie: &e.movie, Match: e.match, DestPath: e.dest})
		sp, fp := copyIntentPlans(t, e.org, st, e.match, e.source, e.dest)
		sNfo, sIdP, sNewP, fDir := filepath.Join(sp.TargetDir, "movie.nfo"), filepath.Join(sp.TargetDir, "poster.jpg"), filepath.Join(sp.TargetDir, "new.jpg"), filepath.Dir(fp.TargetPath)
		for p, v := range map[string]string{sNfo: "m", sIdP: "p", sNewP: "n", filepath.Join(fDir, "movie.nfo"): "m", filepath.Join(fDir, "poster.jpg"): "p"} {
			wfWrite(t, e.fs, p, v)
		}
		state := &applyPipelineState{operationID: opID, organizeResult: &organizer.OrganizeResult{NewPath: sp.TargetPath, FolderPath: sp.TargetDir}, nfoPath: sNfo, downloadPaths: []string{sIdP, sNewP}}
		require.NoError(t, st.publish(context.Background(), e.orch, state, nil))
		require.NoError(t, e.orch.revertLog.Complete(context.Background(), opID, &ApplyResult{OrganizeResult: state.organizeResult, DownloadPaths: state.downloadPaths, OperationID: opID}))
		assert.Contains(t, p3Ledger(t, e.repo, opID).Delete, filepath.Join(fDir, "new.jpg"))
	}
	e := setupCopyIntentE2E(t, "empty-folder")
	realE := g3VerifiedOrg(e.fs, false)
	e.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: realE, emptyFolder: true}
	cmdE := pr260ArtifactFailureCommand(&e.movie, e.match, e.dest)
	cmdE.Organize.Skip, cmdE.Organize.MoveFiles, cmdE.PublicationFence = false, true, pr260FencedCounter(t, e.db)
	stE, scE, _ := e.orch.prepareArtifact(context.Background(), cmdE)
	defer stE.cleanup()
	planE, _ := realE.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: scE.Match, Movie: scE.Movie, DestDir: scE.DestPath, MoveFiles: true, OperationMode: scE.OperationMode})
	nfoP := filepath.Join(planE.TargetDir, "movie.nfo")
	wfWrite(t, e.fs, nfoP, "m")
	stateE := &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: planE.TargetPath, FolderPath: planE.TargetDir}, nfoPath: nfoP}
	require.NoError(t, stE.publish(context.Background(), e.orch, stateE, nil))
	require.Empty(t, stateE.organizeResult.FolderPath)
	for _, tc := range []struct {
		name, want                         string
		failPlanAt                         int
		failExec, noRes, missingSrc, claim bool
	}{
		{"plan_before", "plan artifact duplicate claim", 1, false, false, false, false},
		{"replan", "replan artifact publication", 2, false, false, false, true},
		{"missing", "staged source disappeared", 0, false, false, true, true},
		{"exec", "final execution denied", 0, true, false, false, true},
		{"nil_res", "returned no result", 0, false, true, false, true},
	} {
		e2 := setupCopyIntentE2E(t, "c-"+tc.name)
		tr := organizer.NewDuplicateTracker(false)
		e2.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: g3NewOrg(t, e2.fs, "shared", "shared", operationmode.OperationModeOrganize, false, false), failPlanAt: tc.failPlanAt, failExecute: tc.failExec, noResult: tc.noRes, missingSource: tc.missingSrc}
		c2 := pr260ArtifactFailureCommand(&e2.movie, e2.match, e2.dest)
		c2.Download, c2.Organize.Skip, c2.Organize.MoveFiles, c2.Organize.ForceUpdate, c2.Organize.DuplicateTracker, c2.PublicationFence = false, false, true, true, tr, pr260FencedCounter(t, e2.db)
		st2, _, err := e2.orch.prepareArtifact(context.Background(), c2)
		if !tc.claim {
			require.ErrorContains(t, err, tc.want)
		} else {
			require.ErrorContains(t, st2.publish(context.Background(), e2.orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: st2.stagedSource}}, nil), tc.want)
			st2.cleanup()
		}
	}
	for _, force := range []bool{true, false} {
		b3, r3, _, _, _, _, m3 := pr260FencedFiles(t, fmt.Sprintf("dup-%v", force))
		d3, mv3, tr := filepath.Join(r3, "library"), &models.Movie{ContentID: "dup", ID: "DUP"}, organizer.NewDuplicateTracker(false)
		orch3 := pr260RealApply(b3, mv3, organizer.MediaFormatConfig{}, nil, false)
		p3, _ := orch3.organizer.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: m3, Movie: mv3, DestDir: d3, MoveFiles: true, ForceUpdate: force})
		w := filepath.Join(r3, "incoming", "winner.mp4")
		tr.ObserveClaim(context.Background(), w, p3.TargetPath, true)
		tr.SettleClaim(w, p3.TargetPath)
		c3 := pr260ArtifactFailureCommand(mv3, m3, d3)
		c3.Download, c3.Organize.Skip, c3.Organize.MoveFiles, c3.Organize.ForceUpdate, c3.Organize.DuplicateTracker = false, false, true, force, tr
		st3, _, err := orch3.prepareArtifact(context.Background(), c3)
		require.True(t, st3 == nil && (err != nil) == !force)
	}
	for _, late := range []bool{false, true} {
		b4, r4, s4, _, _, _, m4 := pr260FencedFiles(t, "busy-res")
		d4, failReads := filepath.Join(r4, "library"), map[string]int{}
		f4 := &hookLstaterFS{hookFS: hookFS{Fs: b4, onOpen: func(p string) (afero.File, error) {
			if p = filepath.Clean(p); failReads[p] > 0 {
				failReads[p]--
				return nil, os.ErrPermission
			}
			return b4.Open(p)
		}}}
		real4 := g3NewOrg(t, f4, "movie.dlbusy.takeover-123-abcd", "movie.dlbusy", operationmode.OperationModeOrganize, false, false)
		orch4, c4 := &applyOrchImpl{fs: f4, organizer: real4}, g3VerifiedCmd("busy-res", m4, d4, true, organizer.LinkModeNone)
		if late {
			c4.PublicationFence = staleFinalizeFencer{}
		}
		st4, _, _ := orch4.prepareArtifact(context.Background(), c4)
		defer st4.cleanup()
		pl4, _ := real4.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: st4.stagedSource, Name: filepath.Base(s4)}, Movie: st4.original.Movie, DestDir: st4.root, MoveFiles: true, OperationMode: st4.original.OperationMode})
		fanart, nfoP := filepath.Join(pl4.TargetDir, "fanart.jpg"), filepath.Join(pl4.TargetDir, "movie.dlbusy.nfo")
		wfWrite(t, b4, fanart, "art")
		wfWrite(t, b4, nfoP, "meta")
		failReads[fsutil.ReplacementBusyPath(fanart)] = 1
		rel, _ := fsutil.AcquireReplacementBusy(f4, fanart)
		rel()
		finalDir := filepath.Join(d4, "movie.dlbusy.takeover-123-abcd")
		if late {
			for _, n := range []string{"movie.dlbusy.mp4", "movie.dlbusy.nfo", "fanart.jpg"} {
				failReads[fsutil.ReplacementBusyPath(filepath.Join(finalDir, n))] = 1
			}
		}
		err = st4.publish(context.Background(), orch4, &applyPipelineState{operationID: "busy-op", organizeResult: &organizer.OrganizeResult{NewPath: pl4.TargetPath, FolderPath: pl4.TargetDir}, downloadPaths: []string{fanart}, nfoPath: nfoP}, nil)
		require.Equal(t, late, errors.Is(err, database.ErrApplyPublicationStale))
	}
}
