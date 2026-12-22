package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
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
	"github.com/javinizer/javinizer-go/internal/matcher"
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

func mustParseOpID(t *testing.T, opID OperationID) uint {
	t.Helper()
	id, err := strconv.ParseUint(opID, 10, 64)
	require.NoError(t, err)
	return uint(id)
}

type staleFinalizeFencer struct{}

func (staleFinalizeFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}
func (staleFinalizeFencer) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	if err := fn(&models.Movie{}); err != nil {
		return err
	}
	return database.ErrApplyPublicationStale
}

type sealedCopyDigest struct{ path, sha256 string }

type completeCallFaultLog struct {
	RevertLog
	failAt, calls, intentFailAt, intents, deleteFailAt, deletes, reconciles, deleteReconciles, seals int32
	intentErr, deleteErr, reconcileErr, deleteReconcileErr, sealErr                                  error
	deletePaths                                                                                      []models.DeleteEntry
	keepCaptured, movesCaptured                                                                      []models.FileMove
	deleteKeepCaptured                                                                               []string
	sealsCaptured                                                                                    []sealedCopyDigest
	completed                                                                                        *ApplyResult
}

func (l *completeCallFaultLog) Complete(_ context.Context, _ OperationID, r *ApplyResult) error {
	l.completed = r
	if atomic.AddInt32(&l.calls, 1) == l.failAt {
		return errors.New("journal unavailable")
	}
	return nil
}
func (l *completeCallFaultLog) RecordMoveIntent(_ context.Context, _ OperationID, o, n string) error {
	if atomic.AddInt32(&l.intents, 1) == l.intentFailAt {
		return errors.New("intent unavailable")
	}
	l.movesCaptured = append(l.movesCaptured, models.FileMove{OriginalPath: o, NewPath: n})
	return l.intentErr
}
func (l *completeCallFaultLog) RecordDeleteIntent(_ context.Context, _ OperationID, es []models.DeleteEntry) error {
	c := atomic.AddInt32(&l.deletes, 1)
	l.deletePaths = append(l.deletePaths, es...)
	if l.deleteFailAt > 0 && c != l.deleteFailAt {
		return nil
	}
	return l.deleteErr
}
func (l *completeCallFaultLog) ReconcileMoveIntents(_ context.Context, _ OperationID, keep []models.FileMove) error {
	atomic.AddInt32(&l.reconciles, 1)
	l.keepCaptured = append([]models.FileMove(nil), keep...)
	return l.reconcileErr
}
func (l *completeCallFaultLog) ReconcileDeleteIntents(_ context.Context, _ OperationID, keep []string) error {
	atomic.AddInt32(&l.deleteReconciles, 1)
	l.deleteKeepCaptured = append([]string(nil), keep...)
	return l.deleteReconcileErr
}
func (l *completeCallFaultLog) FinalizeDeleteIntentCopyDigest(_ context.Context, _ OperationID, p, d string) error {
	atomic.AddInt32(&l.seals, 1)
	l.sealsCaptured = append(l.sealsCaptured, sealedCopyDigest{p, d})
	return l.sealErr
}

func g3CountRegFiles(fs afero.Fs, root string) int {
	n := 0
	_ = afero.Walk(fs, root, func(_ string, i os.FileInfo, e error) error {
		if e == nil && i.Mode().IsRegular() {
			n++
		}
		return e
	})
	return n
}

func g3SetupDefStage(t *testing.T, slug string, move, subs bool, log RevertLog, fence database.ApplyPublicationFencer, wrapOrg func(*organizer.Organizer, string, string) organizer.OrganizerInterface, wrapFS func(afero.Fs) afero.Fs) (afero.Fs, string, string, string, string, string, string, *organizer.Organizer, *applyOrchImpl, *artifactStage, *organizer.OrganizePlan) {
	t.Helper()
	base, root, src, sub, part, oth, match := pr260FencedFiles(t, slug)
	dest, fs := filepath.Join(root, "library"), base
	if wrapFS != nil {
		fs = wrapFS(base)
	}
	real := g3VerifiedOrg(fs, subs)
	var org organizer.OrganizerInterface = real
	if wrapOrg != nil {
		org = wrapOrg(real, root, sub)
	}
	orch := &applyOrchImpl{fs: fs, organizer: org, revertLog: log}
	cmd := g3VerifiedCmd(slug, match, dest, move, organizer.LinkModeNone)
	if fence != nil {
		cmd.PublicationFence = fence
	}
	st, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	t.Cleanup(st.cleanup)
	sp, err := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: models.FileMatchInfo{Path: st.stagedSource, Name: filepath.Base(src)}, Movie: st.original.Movie, DestDir: st.root, MoveFiles: move, OperationMode: st.original.OperationMode})
	require.NoError(t, err)
	return base, root, src, sub, part, oth, dest, real, orch, st, sp
}

func g3BuildDefArmEnv(t *testing.T, slug string, wrapFs func(afero.Fs) afero.Fs, wrapOrg func(*organizer.Organizer) organizer.OrganizerInterface) (afero.Fs, *database.DB, *applyOrchImpl, models.Movie, models.FileMatchInfo, string) {
	t.Helper()
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, slug, "")
	base, root, _, _, _, _, match := pr260FencedFiles(t, slug)
	if wrapFs != nil {
		base = wrapFs(base)
	}
	eng := template.NewEngine()
	real := g3NewOrg(t, base, "<ACTRESS>", "<ID>", operationmode.OperationModeOrganize, true, false)
	var org organizer.OrganizerInterface = real
	if wrapOrg != nil {
		org = wrapOrg(real)
	}
	log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), slug, base, nil, nil)
	return base, db, newApplyOrchestrator(base, org, nil, nil, ApplyConfig{NFONameCfg: nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}}, eng, log, nil, nil), mv, match, filepath.Join(root, "library")
}

func TestDeferredMovePublishAndRollbackFaults(t *testing.T) {
	base, _, src, _, _, _, match := pr260FencedFiles(t, "ip-copy-fault")
	_, _, err := (&applyOrchImpl{fs: g3StaticOpFS(base, "staged create", src)}).prepareArtifact(context.Background(), ApplyCmd{Movie: &models.Movie{ContentID: "ip-copy-fault"}, PublicationFence: pr260FailureArtifactFencer{}, Match: match, Download: true, OperationMode: operationmode.OperationModeInPlace})
	require.ErrorContains(t, err, "create staged source")
	for _, tc := range []struct {
		name, want    string
		subs, seedNFO bool
		fence         database.ApplyPublicationFencer
		log           *completeCallFaultLog
		wantErr       error
	}{
		{"stale", "", false, false, staleFinalizeFencer{}, nil, database.ErrApplyPublicationStale},
		{"intent", "persist inverse before direct video publication", false, false, nil, &completeCallFaultLog{intentErr: errors.New("down")}, nil},
		{"post_inv", "persist inverse after direct video publication", false, false, nil, &completeCallFaultLog{failAt: 1}, nil},
		{"sub_restore", "persist inverse after direct video publication", true, false, nil, &completeCallFaultLog{failAt: 1}, nil},
		{"art_intent", "journal artifact destination intent", false, true, nil, &completeCallFaultLog{deleteErr: errors.New("down")}, nil},
		{"sub_order", "persist inverse before subtitle publication", true, false, nil, &completeCallFaultLog{intentFailAt: 2}, nil},
		{"reconcile", "reconcile move intents", true, false, nil, &completeCallFaultLog{reconcileErr: errors.New("down")}, nil},
	} {
		var rl RevertLog
		if tc.log != nil {
			rl = tc.log
		}
		b, _, s, sb, pt, o, d, _, orch, st, pl := g3SetupDefStage(t, "def-"+tc.name, true, tc.subs, rl, tc.fence, nil, nil)
		if tc.seedNFO {
			wfWrite(t, b, filepath.Join(pl.TargetDir, "generated.nfo"), "metadata")
		}
		err := st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil)
		if tc.wantErr != nil {
			require.ErrorIs(t, err, tc.wantErr)
		} else {
			require.ErrorContains(t, err, tc.want)
		}
		pr260AssertRetained(t, b, s, sb, pt, o)
		assert.Zero(t, g3CountRegFiles(b, d))
	}
	for _, v := range []string{"arm", "intent", "skipped", "confirm", "sub_arm"} {
		var log RevertLog
		var wrap func(*organizer.Organizer, string, string) organizer.OrganizerInterface
		switch v {
		case "arm":
			wrap = func(r *organizer.Organizer, root, _ string) organizer.OrganizerInterface {
				return &pr260PublicationFaultOrganizer{Organizer: r, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
					for i := range res.Subtitles {
						res.Subtitles[i].NewPath = filepath.Join(root, "missing-parent", filepath.Base(res.Subtitles[i].NewPath))
					}
				}}
			}
		case "intent", "skipped":
			log = &completeCallFaultLog{failAt: 1}
			if v == "skipped" {
				wrap = func(r *organizer.Organizer, _, sb string) organizer.OrganizerInterface {
					return &pr260PublicationFaultOrganizer{Organizer: r, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
						res.Subtitles = append(res.Subtitles, organizer.SubtitleResult{SubtitleMove: models.SubtitleMove{OriginalPath: sb, Copied: true}})
					}}
				}
			}
		}
		b, _, s, sb, _, _, d, real, orch, st, pl := g3SetupDefStage(t, "ds-"+v, true, v != "confirm", log, nil, wrap, nil)
		fp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st.original.Match, Movie: st.original.Movie, DestDir: d, MoveFiles: true, OperationMode: st.original.OperationMode})
		if v == "confirm" {
			st.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == fp.TargetPath {
					return nil, false, errors.New("denied")
				}
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		} else if v == "sub_arm" {
			st.fs = g3StaticOpFS(b, "write", real.PlanSubtitleMoves(fp)[0].NewPath+fsutil.ReplacementBusySuffix)
		}
		require.Error(t, st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil))
		wfExist(t, b, s)
		if v != "arm" {
			wfExist(t, b, sb)
		}
	}
	ledger := &completeCallFaultLog{}
	b, _, s, sb, pt, o, d, real, orch, st, pl := g3SetupDefStage(t, "def-rec-ok", true, true, ledger, nil, nil, nil)
	fp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st.original.Match, Movie: st.original.Movie, DestDir: d, MoveFiles: true, OperationMode: st.original.OperationMode})
	sm := real.PlanSubtitleMoves(fp)
	require.NoError(t, st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil))
	assert.ElementsMatch(t, []models.FileMove{{OriginalPath: s, NewPath: fp.TargetPath}, {OriginalPath: sm[0].OriginalPath, NewPath: sm[0].NewPath}}, ledger.keepCaptured)
	g3Gone(t, b, sb, pt)
	wfExist(t, b, o)
	b2, _, s2, sb2, pt2, o2, d2, real2, orch2, st2, pl2 := g3SetupDefStage(t, "def-skip-sub", true, true, &completeCallFaultLog{}, nil, nil, nil)
	fp2, _ := real2.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st2.original.Match, Movie: st2.original.Movie, DestDir: d2, MoveFiles: true, OperationMode: st2.original.OperationMode})
	subT := filepath.Join(filepath.Dir(fp2.TargetPath), stagedArtifactSiblingName(filepath.Base(s2), filepath.Base(fp2.TargetPath), filepath.Base(sb2)))
	wfWrite(t, b2, subT, "foreign")
	require.NoError(t, st2.publish(context.Background(), orch2, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl2.TargetPath, FolderPath: pl2.TargetDir}}, nil))
	g3Eq(t, b2, subT, "foreign")
	g3Here(t, b2, sb2, o2)
	g3Gone(t, b2, pt2, s2)
}

func TestDeferredCopySidecarsAndRehomeAndHelpers(t *testing.T) {
	for _, tc := range []struct{ op, want string }{{"stat", "preflight staged artifacts"}, {"rename_old", "stage sidecar"}} {
		op, fp, en := tc.op, "", true
		b, _, s, sb, pt, o, _, _, orch, st, pl := g3SetupDefStage(t, "rh-"+tc.op, false, false, nil, nil, nil, func(u afero.Fs) afero.Fs { return g3OpFS(u, &op, &fp, &en) })
		fp = st.siblings[0].stagedPath
		require.ErrorContains(t, st.publish(context.Background(), orch, &applyPipelineState{organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil), tc.want)
		pr260AssertRetained(t, b, s, sb, pt, o)
	}
	for _, tc := range []string{"arm_stat", "confirm_lstat", "armed_ok", "dir_swap", "uncopied", "disabled", "intent_ok", "digest_fault", "intent_fault"} {
		subs := tc != "disabled"
		var log RevertLog
		var wrap func(*organizer.Organizer, string, string) organizer.OrganizerInterface
		switch tc {
		case "disabled", "intent_ok", "digest_fault":
			log = &completeCallFaultLog{}
		case "intent_fault":
			log = &completeCallFaultLog{deleteErr: errors.New("ledger down")}
		case "uncopied":
			wrap = func(r *organizer.Organizer, _, _ string) organizer.OrganizerInterface {
				return &pr260PublicationFaultOrganizer{Organizer: r, afterExecute: func(_ *organizer.OrganizePlan, res *organizer.OrganizeResult) {
					for i := range res.Subtitles {
						res.Subtitles[i].Copied = false
					}
				}}
			}
		}
		b, _, s, sb, pt, o, d, real, orch, st, pl := g3SetupDefStage(t, "dc-"+tc, false, subs, log, pr260FailureArtifactFencer{}, wrap, nil)
		fp, _ := real.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: st.original.Match, Movie: st.original.Movie, DestDir: d, OperationMode: st.original.OperationMode})
		subT := ""
		if subs {
			subT = real.PlanSubtitleMoves(fp)[0].NewPath
		}
		switch tc {
		case "arm_stat":
			f := g3StaticOpFS(b, "stat", subT)
			st.fs, orch.fs = f, f
		case "confirm_lstat":
			seen := false
			st.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == subT && seen {
					return nil, false, errors.New("denied")
				}
				seen = seen || n == subT
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		case "dir_swap":
			sw := false
			st.fs = &hookLstaterFS{hookFS: hookFS{Fs: b}, onLstat: func(n string) (os.FileInfo, bool, error) {
				if n == subT && !sw {
					if i, e := b.Stat(n); e == nil && i.Mode().IsRegular() {
						sw = true
						_ = b.Remove(n)
						_ = b.Mkdir(n, 0o755)
					}
				}
				return b.(afero.Lstater).LstatIfPossible(n)
			}}
		case "digest_fault":
			f := &hookFS{Fs: b, onOpen: func(n string) (afero.File, error) {
				if n == sb {
					return nil, errors.New("denied")
				}
				return b.Open(n)
			}}
			st.fs, orch.fs = f, f
		}
		err := st.publish(context.Background(), orch, &applyPipelineState{operationID: "op", organizeResult: &organizer.OrganizeResult{NewPath: pl.TargetPath, FolderPath: pl.TargetDir}}, nil)
		if want, ok := map[string]string{"arm_stat": "arm copy-installed sidecar", "confirm_lstat": "denied", "digest_fault": "digest", "intent_fault": "record copy-installed sidecar intent"}[tc]; ok {
			require.ErrorContains(t, err, want)
		} else {
			require.NoError(t, err)
		}
		pr260AssertRetained(t, b, s, sb, pt, o)
	}
	base, deny := wfMemFS(t, map[string]string{"/stage/new.txt": "new", "/x/a.txt": "same", "/x/b.txt": "same"}), "/stage/new.txt"
	fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
		if n == deny {
			return nil, errors.New("denied")
		}
		return base.Open(n)
	}}
	_, err := (&artifactStage{fs: fs, root: "/stage", finalRoot: "/final"}).installPaths([]string{"/stage/new.txt"}, nil, "", "", func([]models.DeleteEntry) error { return nil })
	require.ErrorContains(t, err, "digest")
	eq, err := sameBytes(base, "/x/a.txt", "/x/b.txt")
	require.True(t, err == nil && eq)
	for _, p := range []string{"/x/a.txt", "/x/b.txt"} {
		deny = p
		_, err = sameBytes(fs, "/x/a.txt", "/x/b.txt")
		require.Error(t, err)
	}
}

func TestMoveIntentJournalAndBoundArmAndSiblingRefusals(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	mv := pr260FencedMovie(t, db, "move-intent", "")
	fs, root, src, _, _, _, match := pr260FencedFiles(t, "move-intent")
	repo := database.NewBatchFileOperationRepository(db)
	log := NewDBRevertLog(repo, NewRevertLogConfig(true, nil), "move-intent", fs, nil, nil)
	dest := filepath.Join(root, "library")
	opID, _ := log.Begin(context.Background(), ApplyCmd{Movie: &mv, Match: match, DestPath: dest})
	v, sA, sB := models.FileMove{OriginalPath: src, NewPath: filepath.Join(dest, "m.mp4")}, models.FileMove{OriginalPath: src + ".srt", NewPath: filepath.Join(dest, "m.srt")}, models.FileMove{OriginalPath: src + "-2", NewPath: filepath.Join(dest, "m2.mp4")}
	for _, m := range []models.FileMove{v, sA, sB} {
		require.NoError(t, log.RecordMoveIntent(context.Background(), opID, m.OriginalPath, m.NewPath))
	}
	require.NoError(t, log.RecordMoveIntent(context.Background(), "", src, v.NewPath))
	for _, bad := range []struct{ id, s string }{{"abc", src}, {"99999999", src}, {opID, ""}} {
		require.Error(t, log.RecordMoveIntent(context.Background(), bad.id, bad.s, v.NewPath))
	}
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, []models.FileMove{v, sB}))
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), opID, []models.FileMove{v, sB}))
	row, _ := repo.FindByID(context.Background(), mustParseOpID(t, opID))
	gf, _ := models.ParseGeneratedFiles(row.GeneratedFiles)
	assert.ElementsMatch(t, []models.FileMove{v, sB}, gf.MoveBack)
	require.NoError(t, log.ReconcileMoveIntents(context.Background(), "", nil))
	require.Error(t, log.ReconcileMoveIntents(context.Background(), "abc", nil))
	require.Error(t, log.ReconcileMoveIntents(context.Background(), "99999999", nil))
	_, db1, o1, mv1, m1, d1 := g3BuildDefArmEnv(t, "arm-missing-pri", nil, func(o *organizer.Organizer) organizer.OrganizerInterface {
		return &pr260PublicationFaultOrganizer{Organizer: o, afterExecute: func(_ *organizer.OrganizePlan, r *organizer.OrganizeResult) { r.InstalledIdentity = nil }}
	})
	_, err := o1.Execute(t.Context(), pr260FencedCommand(&mv1, m1, d1, pr260FencedCounter(t, db1), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "missing bound installed identity")
	fs2, db2, o2, mv2, m2, d2 := g3BuildDefArmEnv(t, "arm-drift", nil, nil)
	oldObs := observeBoundPrimaryPublish
	t.Cleanup(func() { observeBoundPrimaryPublish = oldObs })
	observeBoundPrimaryPublish = func(b *downloader.ReplacementBatch, tgt string, id *fsutil.BoundInstallIdentity) error {
		if e := oldObs(b, tgt, id); e != nil {
			return e
		}
		return afero.WriteFile(fs2, tgt, []byte("drifted"), 0o644)
	}
	_, err = o2.Execute(t.Context(), pr260FencedCommand(&mv2, m2, d2, pr260FencedCounter(t, db2), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "no longer names its bound installed output")
	observeBoundPrimaryPublish = oldObs
	armed := false
	_, db3, o3, mv3, m3, d3 := g3BuildDefArmEnv(t, "sib-stat",
		func(base afero.Fs) afero.Fs {
			return &hookFS{Fs: base, onStat: func(n string) (os.FileInfo, error) {
				if armed && strings.HasSuffix(n, "-cd2.mp4") && strings.Contains(n, string(filepath.Separator)+"library"+string(filepath.Separator)) {
					return nil, errors.New("indeterminate")
				}
				return base.Stat(n)
			}}
		},
		func(o *organizer.Organizer) organizer.OrganizerInterface {
			return &pr260PublicationFaultOrganizer{Organizer: o, afterExecute: func(*organizer.OrganizePlan, *organizer.OrganizeResult) { armed = true }}
		})
	_, err = o3.Execute(t.Context(), pr260FencedCommand(&mv3, m3, d3, pr260FencedCounter(t, db3), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "inspect deferred publication sibling")
	_, db4, o4, mv4, m4, d4 := g3BuildDefArmEnv(t, "sib-intent", nil, nil)
	o4.revertLog = &completeCallFaultLog{RevertLog: o4.revertLog, intentFailAt: 3}
	_, err = o4.Execute(t.Context(), pr260FencedCommand(&mv4, m4, d4, pr260FencedCounter(t, db4), operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
	require.ErrorContains(t, err, "journal deferred sibling move intent")
}

type pr260FiniteAuthorityFence struct {
	pr260FailureArtifactFencer
	authoritative *models.Movie
	result        error
	callbacks     int
}

func (f *pr260FiniteAuthorityFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, cb func(*models.Movie) error) error {
	if f.result != nil {
		return f.result
	}
	f.callbacks++
	return cb(f.authoritative)
}

func TestPR260ClosurePrepareMappingAndValidation(t *testing.T) {
	for _, tc := range []struct{ op, want string }{{"mkdir", "create artifact staging parent"}, {"temp", "create artifact staging area"}} {
		base, root, _, _, _, _, match := pr260FencedFiles(t, "cl-"+tc.op)
		_, _, err := (&applyOrchImpl{fs: g3StaticOpFS(base, tc.op, root)}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl-" + tc.op}, match, filepath.Join(root, "pub")))
		require.ErrorContains(t, err, tc.want)
	}
	base, root, src, _, _, _, match := pr260FencedFiles(t, "cl-noop")
	orch, dest := &applyOrchImpl{fs: base}, filepath.Join(root, "pub")
	for _, mut := range []func(*ApplyCmd){
		func(c *ApplyCmd) { c.PublicationFence = nil },
		func(c *ApplyCmd) { c.Movie = nil },
		func(c *ApplyCmd) { c.Movie = &models.Movie{ContentID: "  "} },
		func(c *ApplyCmd) { c.DryRun = true },
		func(c *ApplyCmd) { c.Download, c.Organize.Skip = false, true },
	} {
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl"}, match, dest)
		mut(&cmd)
		st, _, err := orch.prepareArtifact(context.Background(), cmd)
		require.True(t, err == nil && st == nil)
	}
	require.True(t, stagedArtifactMultipartRoot("ABC-disc2") == "abc" && stagedArtifactMultipartRoot("ABC-discX") == "")
	markArtifactDirty(ApplyCmd{})
	markArtifactDirty(ApplyCmd{Movie: &models.Movie{ContentID: " ", RenderGeneration: 2}, PublicationFence: pr260FailureArtifactFencer{}})
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeMetadataArtwork, operationmode.OperationModeInPlaceNoRenameFolder} {
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl-mode"}, match, "")
		cmd.OperationMode, cmd.Organize.Skip, cmd.GenerateNFO, cmd.Download = mode, true, true, true
		st, sc, err := orch.prepareArtifact(context.Background(), cmd)
		require.True(t, err == nil && st.finalRoot == filepath.Dir(src) && sc.DestPath == st.root)
		st.cleanup()
	}
	cmdM := pr260ArtifactFailureCommand(&models.Movie{ContentID: "ms"}, match, "")
	cmdM.OperationMode, cmdM.Organize.Skip, cmdM.GenerateNFO, cmdM.Match.Path = operationmode.OperationModeMetadataArtwork, true, true, ""
	_, _, err := orch.prepareArtifact(context.Background(), cmdM)
	require.ErrorContains(t, err, "requires a source path")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "cl-map"}, match, dest)
	st, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	got, err := st.finalPath(st.root)
	require.True(t, err == nil && got == dest)
	_, err = st.finalPath("relative-path.nfo")
	require.ErrorContains(t, err, "escapes staging area")
	st.inPlace = true
	_, err = st.finalPath(filepath.Join(filepath.Dir(root), "outside.nfo"))
	require.ErrorContains(t, err, "escapes staging area")
	sib := filepath.Join(filepath.Dir(dest), "other.nfo")
	got, err = st.finalPath(sib)
	require.True(t, err == nil && got == sib)
	st.cleanup()
	st.cleanup()
	(*artifactStage)(nil).cleanup()
	cmd.OperationMode, cmd.Organize.Skip = operationmode.OperationModeInPlace, false
	st, _, err = orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	pp := filepath.Join(filepath.Dir(st.finalRoot), "existing.nfo")
	got, err = st.finalPath(pp)
	require.True(t, err == nil && got == pp)
	_, err = st.finalPath(filepath.Join(filepath.Dir(root), "outside.nfo"))
	require.ErrorContains(t, err, "escapes staging area")
	st.cleanup()
	pres, err := st.installTree("", "", nil, "", "", nil)
	require.True(t, err == nil && !pres)
	mem := wfMemFS(t, map[string]string{filepath.Join("in", "out.jpg"): "out", filepath.Join("in", "m.srt"): "sub"})
	_, err = (&artifactStage{fs: mem, root: filepath.Join("st", "o"), finalRoot: filepath.Join("lib", "m")}).installPaths([]string{filepath.Join("in", "out.jpg")}, nil, "", "", nil)
	require.ErrorContains(t, err, "staged path escapes staging area")
	subP := filepath.Join("in", "m.srt")
	pres, err = (&artifactStage{fs: mem, root: filepath.Join("st", "o"), finalRoot: filepath.Join("in", "m.mp4"), inPlace: true}).installPaths([]string{subP}, []string{subP}, "", "", nil)
	require.True(t, err == nil && pres)
	for _, tc := range []struct {
		name, want       string
		skip, claim, dup bool
		mut              func(*artifactStage, *applyPipelineState, string)
	}{
		{"movie_missing", "requires movie content id", true, false, false, func(s *artifactStage, _ *applyPipelineState, _ string) { s.original.Movie = nil }},
		{"dl_escapes", "escapes staging area", true, false, false, func(_ *artifactStage, st *applyPipelineState, r string) {
			st.downloadPaths = []string{filepath.Join(r, "out.jpg")}
		}},
		{"no_org_res", "has no organize result", false, false, false, nil},
		{"claim_seam", "planned execution seam", false, true, false, nil},
		{"pub_seam", "planned execution seam", false, false, false, nil},
		{"dup_skip", "", false, false, true, nil},
	} {
		b, r, _, _, _, _, m := pr260FencedFiles(t, "v-"+tc.name)
		d, o2 := filepath.Join(r, "pub"), &applyOrchImpl{fs: b}
		c := pr260ArtifactFailureCommand(&models.Movie{ContentID: "v-" + tc.name}, m, d)
		c.Organize.Skip = tc.skip
		if tc.claim {
			c.Organize.DuplicateTracker = organizer.NewDuplicateTracker(false)
		}
		st, _, err := o2.prepareArtifact(context.Background(), c)
		if tc.claim {
			require.ErrorContains(t, err, tc.want)
			continue
		}
		require.NoError(t, err)
		state := &applyPipelineState{}
		if tc.name == "pub_seam" || tc.dup {
			state.organizeResult = &organizer.OrganizeResult{DuplicateSkipped: tc.dup}
		}
		if tc.mut != nil {
			tc.mut(st, state, r)
		}
		err = st.publish(context.Background(), o2, state, nil)
		if tc.want == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, tc.want)
		}
		st.cleanup()
	}
	b, r, _, _, _, _, m := pr260FencedFiles(t, "pub-cancel")
	st, _, err = (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "pub-cancel"}, m, filepath.Join(r, "pub")))
	require.NoError(t, err)
	defer st.cleanup()
	sp := filepath.Join(st.root, "movie.nfo")
	wfWrite(t, b, sp, "rendered")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, st.publish(ctx, &applyOrchImpl{fs: b}, &applyPipelineState{nfoPath: sp}, nil), context.Canceled)
}

func TestPR260FiniteAuthorityAndPosterAndClaim(t *testing.T) {
	for _, tc := range []struct {
		name, want          string
		auth                *models.Movie
		fenceErr            error
		persisted, pub, rej bool
		cbs                 int
	}{
		{"nil", "authoritative movie changed", nil, nil, false, false, false, 1},
		{"gen", "authoritative movie changed", &models.Movie{RenderGeneration: 9}, nil, false, false, false, 1},
		{"stale", database.ErrApplyPublicationStale.Error(), nil, database.ErrApplyPublicationStale, false, false, true, 0},
		{"pmiss", "record not found", nil, database.ErrNotFound, true, false, false, 0},
		{"lmiss", "", nil, database.ErrNotFound, false, true, false, 0},
		{"match", "", &models.Movie{RenderGeneration: 3}, nil, false, true, false, 1},
		{"ferr", "fence denied", nil, errors.New("fence denied"), false, false, false, 0},
	} {
		b, r, _, _, _, _, m := pr260FencedFiles(t, "auth-"+tc.name)
		d, fencer := filepath.Join(r, "pub"), &pr260FiniteAuthorityFence{authoritative: tc.auth, result: tc.fenceErr}
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "auth", RenderGeneration: 3}, m, d)
		cmd.PublicationFence, cmd.PersistedMovie = fencer, tc.persisted
		st, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), cmd)
		require.NoError(t, err)
		sp := filepath.Join(st.root, "generated.nfo")
		wfWrite(t, b, sp, "rendered")
		err = st.publish(context.Background(), &applyOrchImpl{fs: b}, &applyPipelineState{nfoPath: sp, downloadPaths: []string{sp}}, nil)
		require.True(t, (err != nil) == (tc.want != "") && fencer.callbacks == tc.cbs && st.rejected == tc.rej)
		if tc.pub {
			g3Eq(t, b, filepath.Join(d, "generated.nfo"), "rendered")
		} else {
			pr260AssertNoFinals(t, b, d)
		}
		st.cleanup()
	}
	b, r, s, _, _, _, m := pr260FencedFiles(t, "exact-poster")
	d := filepath.Join(r, "pub")
	st, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "exact-poster"}, m, d))
	require.NoError(t, err)
	defer st.cleanup()
	sp, tp := filepath.Join(st.root, "poster.jpg"), filepath.Join(d, "poster.jpg")
	wfWrite(t, b, sp, "new")
	wfWrite(t, b, tp, "current")
	state, steps := &applyPipelineState{downloadPaths: []string{sp}}, &stepCompletion{PosterVerified: true}
	require.NoError(t, st.publish(context.Background(), &applyOrchImpl{fs: b}, state, steps))
	require.True(t, !steps.PosterVerified && wfRead(t, b, tp) == "current" && len(state.downloadPaths) == 0)
	tr, w, wt := organizer.NewDuplicateTracker(false), filepath.Join(r, "incoming", "winner.mp4"), filepath.Join(d, "winner.mp4")
	tr.ObserveClaim(context.Background(), w, wt, true)
	st.original.Organize.DuplicateTracker, st.duplicatePlan = tr, &organizer.OrganizePlan{SourcePath: w, TargetPath: wt}
	st.finishDuplicateClaim(nil)
	_, dup := tr.ObserveClaim(context.Background(), s, wt, true)
	require.True(t, st.duplicatePlan == nil && dup)
}

func TestPR260FiniteInstallRehomeAndSidecarFaults(t *testing.T) {
	for _, tc := range []struct {
		op, where, want string
		existing        bool
	}{{"mkdir", "parent", "create artifact destination", false}, {"stat", "target", "inspect artifact destination", false}, {"remove", "target", "replace artifact destination", true}, {"rename", "target", "publish staged artifact", false}} {
		b, r, _, _, _, _, m := pr260FencedFiles(t, "ins-"+tc.op)
		d, op, fp, en := filepath.Join(r, "pub"), tc.op, "", false
		fs := g3OpFS(b, &op, &fp, &en)
		st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "ins"}, m, d))
		require.NoError(t, err)
		defer st.cleanup()
		sp, tp := filepath.Join(st.root, "g.nfo"), filepath.Join(d, "g.nfo")
		wfWrite(t, b, sp, "new")
		if tc.existing {
			wfWrite(t, b, tp, "current")
		}
		fp, en = map[string]string{"parent": d, "target": tp}[tc.where], true
		require.ErrorContains(t, st.publish(context.Background(), &applyOrchImpl{fs: fs}, &applyPipelineState{}, nil), tc.want)
		en = false
		_, err = st.installTree("", "", nil, "", "", nil)
		require.True(t, err == nil && wfRead(t, b, tp) == "new")
	}
	for _, tc := range []struct {
		op, where, want string
		existing        bool
	}{{"stat", "source", "inspect staged sidecar", false}, {"mkdir", "parent", "create staged sidecar directory", false}, {"stat", "target", "inspect staged sidecar target", false}, {"remove", "target", "replace staged sidecar", true}, {"rename", "target", "stage sidecar", false}} {
		b, r, _, _, pt, _, m := pr260FencedFiles(t, "rh-"+tc.op+tc.where)
		op, fp, en := tc.op, "", false
		fs := g3OpFS(b, &op, &fp, &en)
		st, _, err := (&applyOrchImpl{fs: fs, organizer: subtitleStagingOrganizer(fs)}).prepareArtifact(context.Background(), ApplyCmd{Movie: &models.Movie{ContentID: "rh"}, PublicationFence: pr260FailureArtifactFencer{}, Match: m, DestPath: filepath.Join(r, "pub")})
		require.NoError(t, err)
		defer st.cleanup()
		vid, sib := filepath.Join(st.root, "renamed", "NEW.mp4"), ""
		for _, a := range st.siblings {
			if a.sourcePath == pt {
				sib = a.stagedPath
			}
		}
		tp := filepath.Join(filepath.Dir(vid), stagedArtifactSiblingName(filepath.Base(st.stagedSource), filepath.Base(vid), filepath.Base(sib)))
		require.NoError(t, b.MkdirAll(filepath.Dir(tp), 0o755))
		if tc.existing {
			wfWrite(t, b, tp, "current")
		}
		fp, en = map[string]string{"source": sib, "parent": filepath.Dir(tp), "target": tp}[tc.where], true
		require.ErrorContains(t, st.rehomeRemainingSiblings(vid, nil), tc.want)
		en = false
		require.NoError(t, st.rehomeRemainingSiblings(vid, nil))
	}
	for _, op := range []string{"stat", "open"} {
		b, r, _, _, pt, _, m := pr260FencedFiles(t, "sw-"+op)
		d, cur, fp, en := filepath.Join(r, "pub"), op, "", false
		fs := g3OpFS(b, &cur, &fp, &en)
		cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "sw-" + op}, m, d)
		if op == "stat" {
			cmd.Organize.Skip, fp, en = false, pt, true
			_, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.ErrorContains(t, err, "artifact staging sibling")
		} else {
			st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.NoError(t, err)
			fp, en = st.root, true
			_, err = st.installTree("", "", nil, "", "", nil)
			require.ErrorContains(t, err, "walk staged artifacts")
			en = false
			st.cleanup()
		}
	}
	b, r, s, sb, _, o, m := pr260FencedFiles(t, "ir-dir")
	d, fRoot, fail := filepath.Join(r, "pub"), "", false
	fs := &hookFS{Fs: b, onStat: func(n string) (os.FileInfo, error) {
		if fail && n == fRoot {
			return nil, errors.New("denied")
		}
		return b.Stat(n)
	}}
	st, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), pr260ArtifactFailureCommand(&models.Movie{ContentID: "ir"}, m, d))
	require.NoError(t, err)
	defer st.cleanup()
	st.inPlace, fRoot, fail = true, st.root, true
	_, err = st.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "inspect staged artifact root")
	fail, st.inPlace = false, false
	sp, tp := filepath.Join(st.root, "poster.jpg"), filepath.Join(d, "poster.jpg")
	wfWrite(t, b, sp, "replacement")
	wfWrite(t, b, tp, "current")
	pres, err := st.installTree("", "", []string{sp}, "", "", nil)
	require.True(t, err == nil && pres && wfRead(t, b, tp) == "current")
	st.original.OverwriteExistingMedia = true
	pres, err = st.installTree("", "", []string{sp}, "", "", nil)
	require.True(t, err == nil && !pres && wfRead(t, b, tp) == "replacement")
	wfWrite(t, b, filepath.Join(st.root, "art.jpg"), "rendered")
	require.NoError(t, b.MkdirAll(filepath.Join(d, "art.jpg"), 0o755))
	_, err = st.installTree("", "", nil, "", "", nil)
	require.ErrorContains(t, err, "artifact destination is a directory")
	cmd2 := pr260ArtifactFailureCommand(&models.Movie{ContentID: "sel"}, m, filepath.Join(r, "pub2"))
	cmd2.Organize.Skip = false
	scFS := g3StaticOpFS(b, "staged create", sb)
	_, _, err = (&applyOrchImpl{fs: scFS, organizer: subtitleStagingOrganizer(scFS)}).prepareArtifact(context.Background(), cmd2)
	require.ErrorContains(t, err, "create staged source")
	link, lt := filepath.Join(filepath.Dir(s), "PR260-EXACT-SYMLINK.fr.srt"), filepath.Join(r, "lt")
	require.NoError(t, os.Mkdir(lt, 0o755))
	require.NoError(t, os.Symlink(lt, link))
	sSel, _, err := (&applyOrchImpl{fs: b}).prepareArtifact(context.Background(), cmd2)
	require.NoError(t, err)
	for _, x := range sSel.siblings {
		require.True(t, x.sourcePath != o && x.sourcePath != link)
	}
	require.NoError(t, b.Remove(sSel.siblings[0].stagedPath))
	require.NoError(t, sSel.rehomeRemainingSiblings(filepath.Join(sSel.root, "renamed.mp4"), nil))
	sSel.cleanup()
}

func TestDeferredCopySidecarObserveAndPlainError(t *testing.T) {
	b, r, s, _, _, _, m := pr260FencedFiles(t, "bo-wrap")
	d, real, old, inj := r+"/library", g3VerifiedOrg(b, true), observeBoundSidecarPublish, errors.New("inj")
	t.Cleanup(func() { observeBoundSidecarPublish = old })
	observeBoundSidecarPublish = func(*downloader.ReplacementBatch, string, *fsutil.BoundInstallIdentity) error { return inj }
	st, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: b, organizer: real}, real, b, r, s, d, m, g3VerifiedCmd("bo-wrap", m, d, false, organizer.LinkModeNone))
	defer st.cleanup()
	require.ErrorIs(t, err, inj)
	observeBoundSidecarPublish = old
	env := setupCopyIntentE2E(t, "copy-plain-error-rehome")
	pp, _ := env.org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: env.match, Movie: &env.movie, DestDir: env.dest, ForceUpdate: true, OperationMode: operationmode.OperationModeOrganize})
	subT, flag := env.org.PlanSubtitleMoves(pp)[0].NewPath, &atomic.Bool{}
	denyFS := &hookFS{Fs: env.fs, onOpen: func(n string) (afero.File, error) {
		if flag.Load() && filepath.Clean(n) == filepath.Clean(env.subtitle) {
			return nil, errors.New("deny-open")
		}
		return env.fs.Open(n)
	}}
	env.orch.organizer = &pr260PublicationFaultOrganizer{Organizer: g3NewOrg(t, denyFS, "<ACTRESS>", "<ID>", operationmode.OperationModeOrganize, true, false), preExecute: func(*organizer.OrganizePlan) { flag.Store(true) }}
	res, err := env.orch.Execute(t.Context(), pr260FencedCommand(&env.movie, env.match, env.dest, pr260FencedCounter(t, env.db), operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone, false, false))
	require.True(t, err == nil && res.OrganizeResult.Subtitles[0].Error != nil && !fsutil.PublishCompleted(res.OrganizeResult.Subtitles[0].Error))
	g3Gone(t, env.fs, subT, subT+fsutil.ReplacementBusySuffix)
	g3Unowned(t, env, subT)
	require.Equal(t, 1, g3Revert(t, env).Succeeded)
}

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
