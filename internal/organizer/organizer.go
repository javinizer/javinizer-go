package organizer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

var videoExtensions = map[string]bool{
	".mp4": true, ".mkv": true, ".avi": true, ".wmv": true,
	".flv": true, ".mov": true, ".m4v": true, ".webm": true,
	".mpg": true, ".mpeg": true, ".m2ts": true, ".ts": true,
}

func resolveFileName(cfg *Config, engine template.EngineInterface, ctx *template.Context, match models.FileMatchInfo) (string, error) {
	fileName, err := engine.Execute(cfg.FileFormat, ctx)
	if err != nil {
		return "", fmt.Errorf("failed to generate file name: %w", err)
	}

	fileName = template.SanitizeFilename(fileName)

	if fileName == "" {
		if match.MovieID != "" {
			fileName = template.SanitizeFilename(match.MovieID)
		}
		if fileName == "" {
			fileName = template.SanitizeFilename(strings.TrimSuffix(match.Name, match.Extension))
		}
		if fileName == "" && match.Path != "" {
			fileName = template.SanitizeFilename(strings.TrimSuffix(filepath.Base(match.Path), match.Extension))
		}
		if fileName == "" {
			fileName = "file"
		}
		logging.Warnf("[%s] Template produced empty filename after sanitization, falling back to %q", match.MovieID, fileName)
	}

	fileName = fileName + match.Extension
	return fileName, nil
}

func resolveBaseFileName(cfg *Config, engine template.EngineInterface, movie *models.Movie, match models.FileMatchInfo) string {
	if cfg.RenameFile {
		baseCtx := cfg.templateRenderOptions().NewContext(movie)
		applyTitleTruncation(engine, baseCtx, cfg.MaxTitleLength)

		rendered, err := engine.Execute(cfg.FileFormat, baseCtx)
		if err == nil {
			sanitized := template.SanitizeFilename(rendered)
			if sanitized != "" {
				return sanitized
			}
		}
		if match.MovieID != "" {
			if sanitized := template.SanitizeFilename(match.MovieID); sanitized != "" {
				return sanitized
			}
		}
		if name := template.SanitizeFilename(strings.TrimSuffix(match.Name, match.Extension)); name != "" {
			return name
		}
		if match.Path != "" {
			if name := template.SanitizeFilename(strings.TrimSuffix(filepath.Base(match.Path), match.Extension)); name != "" {
				return name
			}
		}
		return "file"
	}
	base := template.SanitizeFilename(strings.TrimSuffix(match.Name, match.Extension))
	if base != "" {
		return base
	}
	if match.Path != "" {
		if pathBase := template.SanitizeFilename(strings.TrimSuffix(filepath.Base(match.Path), match.Extension)); pathBase != "" {
			return pathBase
		}
	}
	if match.MovieID != "" {
		if sanitized := template.SanitizeFilename(match.MovieID); sanitized != "" {
			return sanitized
		}
	}
	return "file"
}

func applyTitleTruncation(engine template.EngineInterface, ctx *template.Context, maxLen int) {
	if maxLen <= 0 {
		return
	}
	ctx.Title = engine.TruncateTitle(ctx.Title, maxLen)
	ctx.OriginalTitle = engine.TruncateTitle(ctx.OriginalTitle, maxLen)
	for lang, tr := range ctx.Translations {
		tr.Title = engine.TruncateTitle(tr.Title, maxLen)
		tr.OriginalTitle = engine.TruncateTitle(tr.OriginalTitle, maxLen)
		ctx.Translations[lang] = tr
	}
}

func checkTargetConflict(fs afero.Fs, sourcePath, targetPath string, forceUpdate, willMove bool) []PlanConflict {
	conflicts := make([]PlanConflict, 0)
	if !willMove {
		return conflicts
	}
	var target os.FileInfo
	var targetErr error
	if lst, ok := fs.(afero.Lstater); ok {
		if info, did, e := lst.LstatIfPossible(targetPath); e == nil && did {
			target, targetErr = info, nil
		} else {
			target, targetErr = fs.Stat(targetPath)
		}
	} else {
		target, targetErr = fs.Stat(targetPath)
	}
	if targetErr != nil {
		if symlinkObjectExists(fs, targetPath) {
			conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictSymlink})
		}
		return conflicts
	}
	if target.Mode()&os.ModeSymlink != 0 || symlinkObjectExists(fs, targetPath) {
		conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictSymlink})
		return conflicts
	}
	if target.IsDir() {
		conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictDirectory})
		return conflicts
	}
	sourceStat, sourceErr := fs.Stat(sourcePath)
	if sourceErr == nil && os.SameFile(sourceStat, target) {
		return conflicts
	}
	if !forceUpdate {
		conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictFile})
	}
	return conflicts
}

type planContext struct {
	Ctx        *template.Context
	FileName   string
	FolderName string
	Err        error
}

func buildPlanContext(cfg *Config, engine template.EngineInterface, movie *models.Movie, match models.FileMatchInfo) planContext {
	ctx := cfg.templateRenderOptions().NewContext(movie)

	applyTitleTruncation(engine, ctx, cfg.MaxTitleLength)

	ctx.PartNumber = match.PartNumber
	ctx.PartSuffix = match.PartSuffix
	ctx.IsMultiPart = match.IsMultiPart

	var fileName string
	var err error
	if cfg.RenameFile {
		fileName, err = resolveFileName(cfg, engine, ctx, match)
		if err != nil {
			return planContext{Err: err}
		}
	} else {
		fileName = match.Name
		if fileName == "" && match.Path != "" {
			fileName = filepath.Base(match.Path)
		}
	}

	var folderName string
	folderName, err = engine.Execute(cfg.FolderFormat, ctx)
	if err != nil {
		return planContext{Err: fmt.Errorf("failed to generate folder name: %w", err)}
	}

	folderName = sanitizeFolderNameWithFallback(folderName, match.MovieID)

	return planContext{
		Ctx:        ctx,
		FileName:   fileName,
		FolderName: folderName,
	}
}

// OrganizeCmd carries all parameters for the single-method Organize seam.
type OrganizeCmd struct {
	Match            models.FileMatchInfo
	Movie            *models.Movie
	DestDir          string
	ForceUpdate      bool
	MoveFiles        bool
	LinkMode         LinkMode
	DryRun           bool
	OperationMode    operationmode.OperationMode
	ForceRenameFile  bool
	StagingFinalDir  string
	DuplicateTracker *DuplicateTracker
}

// OrganizerInterface defines the file organization and planning contract used by workflows.
type OrganizerInterface interface {
	Organize(ctx context.Context, cmd OrganizeCmd) (*OrganizeResult, error)
	PlanOrganize(ctx context.Context, cmd OrganizeCmd) (*OrganizePlan, error)
	PlanSourceExists(plan *OrganizePlan) bool
	ExecuteOrganizePlan(plan *OrganizePlan, moveFiles bool, linkMode LinkMode) (*OrganizeResult, error)
	PlanSubtitleMoves(plan *OrganizePlan) []models.SubtitleMove
	SubtitleSourcePaths(match models.FileMatchInfo) []string
}

var _ OrganizerInterface = (*Organizer)(nil)

// Organizer handles file organization (moving/renaming)
type Organizer struct {
	fs              afero.Fs
	config          *Config
	templateEngine  template.EngineInterface
	subtitleHandler *subtitleHandler
	matcher         matcher.MatcherInterface
	linker          linker
}

// NewOrganizer creates a new file organizer
func NewOrganizer(fs afero.Fs, cfg *Config, engine template.EngineInterface, m matcher.MatcherInterface) *Organizer {
	if engine == nil {
		engine = template.NewEngine()
	}
	return &Organizer{
		fs:              fs,
		config:          cfg,
		templateEngine:  engine,
		subtitleHandler: newSubtitleHandler(fs, cfg.SubtitleExtensions),
		matcher:         m,
		linker:          OSLinker{},
	}
}

// OrganizeResult represents the result of organizing a file
type OrganizeResult struct {
	DirectoryMove          *models.DirectoryMove
	PrimaryResident        bool
	OriginalPath           string
	NewPath                string
	FolderPath             string
	FileName               string
	Moved                  bool
	Error                  error
	InstalledIdentity      *fsutil.BoundInstallIdentity
	Warnings               []string
	DuplicateSkipped       bool
	PrePublication         bool
	Subtitles              []SubtitleResult
	InPlaceRenamed         bool
	OldDirectoryPath       string
	NewDirectoryPath       string
	ShouldGenerateMetadata bool
	PrimaryCopySHA256      string
}

// SubtitleResult records the outcome for one matched subtitle file.
type SubtitleResult struct {
	models.SubtitleMove
	Skipped           bool
	Planned           bool
	Error             error
	InstalledIdentity *fsutil.BoundInstallIdentity
	SuccessorRefused  bool
}

type strategyType int

const (
	strategyOrganize strategyType = iota
	strategyInPlace
	strategyInPlaceNoRenameFolder
	strategyMetadataArtwork
)

// OrganizePlan represents a planned file organization operation.
type OrganizePlan struct {
	Match             models.FileMatchInfo
	Movie             *models.Movie
	SourcePath        string
	TargetDir         string
	TargetFile        string
	TargetPath        string
	WillMove          bool
	Conflicts         []PlanConflict
	InPlace           bool
	OldDir            string
	IsDedicated       bool
	SkipInPlaceReason string
	FolderName        string
	SubfolderPath     string
	BaseFileName      string

	PreserveSourcePath bool
	RenameFolder       bool

	strategy               strategyType
	executeStrategy        OperationStrategy
	LinkMode               LinkMode
	moveFiles              bool
	overwriteAuthorized    bool
	subtitleProbeOccupied  map[string]bool
	subtitleProbeAdmitted  map[string]bool
	subtitleAdmissionSet   map[string]bool
	verifiedSourceProof    fsutil.VerifiedSourceProof
	residentSourceProof    fsutil.VerifiedSourceProof
	verifiedSubtitleProofs map[string]fsutil.VerifiedSourceProof
	copyDigestCapture      bool
	copySourcePerm         os.FileMode
	copySourcePermSet      bool
}

// BindVerifiedSource pins video-source consumption to the admission identity proof.
func (p *OrganizePlan) BindVerifiedSource(proof fsutil.VerifiedSourceProof) {
	p.verifiedSourceProof = proof
}

// BindResidentSource freezes an already-resident primary as a no-op.
func (p *OrganizePlan) BindResidentSource(proof fsutil.VerifiedSourceProof) {
	p.residentSourceProof = proof
}

// BindVerifiedSubtitleSources pins admitted subtitle sources to their identity proofs.
func (p *OrganizePlan) BindVerifiedSubtitleSources(proofs map[string]fsutil.VerifiedSourceProof) {
	p.verifiedSubtitleProofs = proofs
}

// BindSubtitleAdmissionSet pins the prepare-time admitted subtitle sources.
func (p *OrganizePlan) BindSubtitleAdmissionSet(sources []string) {
	if sources == nil {
		p.subtitleAdmissionSet = nil
		return
	}
	set := make(map[string]bool, len(sources))
	for _, source := range sources {
		set[filepath.Clean(source)] = true
	}
	p.subtitleAdmissionSet = set
}

// BindCopyDigestCapture tees the sha256 of streamed bytes onto the result for verified copy legs.
func (p *OrganizePlan) BindCopyDigestCapture() {
	p.copyDigestCapture = true
}

// BindCopySourcePerm pins the permission bits for verified streaming legs.
func (p *OrganizePlan) BindCopySourcePerm(perm os.FileMode) {
	p.copySourcePerm = perm
	p.copySourcePermSet = true
}

func (p *OrganizePlan) copyStagingMode() os.FileMode {
	if p.copySourcePermSet {
		return p.copySourcePerm
	}
	return fsutil.StagingFileMode()
}

func (o *Organizer) resolveStrategy() OperationStrategy {
	return ResolveStrategy(o.fs, o.config, o.matcher, o.templateEngine)
}

// ResolveStrategy returns the operation strategy selected by the configured operation mode.
func ResolveStrategy(fs afero.Fs, cfg *Config, m matcher.MatcherInterface, engine template.EngineInterface) OperationStrategy {
	switch cfg.OperationMode {
	case operationmode.OperationModeOrganize:
		return newOrganizeStrategy(fs, cfg, engine, OSLinker{})
	case operationmode.OperationModeInPlace:
		return newInPlaceStrategy(fs, cfg, m, engine)
	case operationmode.OperationModeInPlaceNoRenameFolder:
		return newInPlaceNoRenameFolderStrategy(fs, cfg, m, engine)
	case operationmode.OperationModeMetadataArtwork, operationmode.OperationModePreview:
		return newMetadataArtworkStrategy(fs, cfg)
	default:
		return newOrganizeStrategy(fs, cfg, engine, OSLinker{})
	}
}

func (o *Organizer) strategyFromType(st strategyType) OperationStrategy {
	switch st {
	case strategyInPlace:
		return newInPlaceStrategy(o.fs, o.config, o.matcher, o.templateEngine)
	case strategyInPlaceNoRenameFolder:
		return newInPlaceNoRenameFolderStrategy(o.fs, o.config, o.matcher, o.templateEngine)
	case strategyMetadataArtwork:
		return newMetadataArtworkStrategy(o.fs, o.config)
	default:
		return newOrganizeStrategy(o.fs, o.config, o.templateEngine, o.linker)
	}
}

func (o *Organizer) executionStrategy(plan *OrganizePlan) OperationStrategy {
	if plan.executeStrategy != nil {
		return plan.executeStrategy
	}
	return o.strategyFromType(plan.strategy)
}

func (o *Organizer) plan(match models.FileMatchInfo, movie *models.Movie, destDir string, forceUpdate bool, modeOverride operationmode.OperationMode) (*OrganizePlan, error) {
	strategy := o.resolveStrategy()
	if modeOverride != "" && modeOverride != o.config.OperationMode {
		overrideCfg := *o.config
		overrideCfg.OperationMode = modeOverride
		strategy = ResolveStrategy(o.fs, &overrideCfg, o.matcher, o.templateEngine)
	}
	return strategy.Plan(match, movie, destDir, forceUpdate)
}

// ExecuteOrganizePlan validates and executes a planned organization with the requested file mode.
func (o *Organizer) ExecuteOrganizePlan(plan *OrganizePlan, moveFiles bool, linkMode LinkMode) (*OrganizeResult, error) {
	if plan == nil {
		return nil, fmt.Errorf("organization plan is nil")
	}
	plan.moveFiles = moveFiles
	if !moveFiles {
		plan.LinkMode = linkMode
	} else if plan.verifiedSourceProof != nil && (plan.strategy == strategyInPlace || plan.strategy == strategyInPlaceNoRenameFolder) {
		plan.InPlace, plan.RenameFolder = false, false
		plan.executeStrategy = o.strategyFromType(strategyOrganize)
	}
	if !plan.overwriteAuthorized {
		if issues := o.validatePlan(plan); len(issues) > 0 {
			return nil, fmt.Errorf("organization validation failed: %v", issues)
		}
	}
	return o.execute(plan)
}

func (o *Organizer) execute(plan *OrganizePlan) (*OrganizeResult, error) {
	result := &OrganizeResult{
		OriginalPath:           plan.SourcePath,
		NewPath:                plan.TargetPath,
		FolderPath:             plan.TargetDir,
		FileName:               plan.TargetFile,
		Moved:                  false,
		ShouldGenerateMetadata: false,
	}

	if len(plan.Conflicts) > 0 {
		result.Error = fmt.Errorf("conflicts detected: %s", joinPlanConflictPaths(plan.Conflicts))
		return result, result.Error
	}

	if plan.residentSourceProof != nil {
		lst, ok := o.fs.(afero.Lstater)
		if !ok {
			return result, fmt.Errorf("resident source requires no-follow lookup")
		}
		for _, path := range []string{plan.SourcePath, plan.TargetPath} {
			info, noFollow, err := lst.LstatIfPossible(path)
			if err != nil {
				return result, err
			}
			if !noFollow || !info.Mode().IsRegular() {
				return result, fmt.Errorf("resident source is not a no-follow regular file: %s", path)
			}
			if err := plan.residentSourceProof(path, info); err != nil {
				return result, err
			}
		}
		result.ShouldGenerateMetadata = true
		result.PrimaryResident = true
	}

	if !plan.WillMove {
		result.ShouldGenerateMetadata = true
		o.handleSubtitles(plan, result, subtitleInstall{})
		return result, nil
	}

	strategy := o.executionStrategy(plan)

	strategyResult := result
	if plan.residentSourceProof == nil {
		var err error
		strategyResult, err = strategy.Execute(plan)
		if err != nil {
			return strategyResult, err
		}
	}

	if o.config.MoveSubtitles {
		install := subtitleMoveInstall
		if _, isOrganize := strategy.(*organizeStrategy); !plan.moveFiles && isOrganize {
			install = subtitleCopyInstall
		}
		o.handleSubtitles(plan, strategyResult, install)
	}

	return strategyResult, nil
}

func (o *Organizer) subtitleFileInfo(plan *OrganizePlan) models.FileMatchInfo {
	fileInfoForSubtitles := models.FileMatchInfo{
		Path:      plan.Match.Path,
		Name:      plan.Match.Name,
		Extension: plan.Match.Extension,
		Size:      plan.Match.Size,
		ModTime:   plan.Match.ModTime,
	}
	if plan.InPlace {
		fileInfoForSubtitles.Path = plan.TargetPath
		oldFileName := plan.Match.Name
		if oldFileName == "" && plan.Match.Path != "" {
			oldFileName = filepath.Base(plan.Match.Path)
		}
		if oldFileName != "" && oldFileName != plan.TargetFile {
			fileInfoForSubtitles.Path = filepath.Join(plan.TargetDir, oldFileName)
		}
	}
	return fileInfoForSubtitles
}

// PlanSubtitleMoves enumerates subtitle moves without modifying the filesystem.
func (o *Organizer) PlanSubtitleMoves(plan *OrganizePlan) []models.SubtitleMove {
	if plan == nil {
		return nil
	}
	result := &OrganizeResult{}
	o.handleSubtitles(plan, result, subtitleInstall{})
	regular := make([]SubtitleResult, 0, len(result.Subtitles))
	for _, sr := range result.Subtitles {
		if !probeSubtitleSourceRegular(o.fs, sr.OriginalPath) {
			continue
		}
		regular = append(regular, sr)
	}
	result.Subtitles = regular
	if plan.subtitleAdmissionSet != nil {
		admitted := make([]SubtitleResult, 0, len(result.Subtitles))
		for _, sr := range result.Subtitles {
			if !plan.subtitleAdmissionSet[filepath.Clean(sr.OriginalPath)] {
				continue
			}
			admitted = append(admitted, sr)
		}
		result.Subtitles = admitted
	}
	if plan.subtitleProbeAdmitted == nil {
		plan.subtitleProbeAdmitted = make(map[string]bool, len(result.Subtitles))
		for _, sr := range result.Subtitles {
			plan.subtitleProbeAdmitted[filepath.Clean(sr.OriginalPath)] = true
		}
	}
	moves := make([]models.SubtitleMove, 0, len(result.Subtitles))
	for _, sr := range result.Subtitles {
		if !plan.subtitleProbeAdmitted[filepath.Clean(sr.OriginalPath)] {
			continue
		}
		exists, statErr := pathExistsBestEffort(o.fs, sr.NewPath)
		if statErr == nil && exists {
			if plan.subtitleProbeOccupied == nil {
				plan.subtitleProbeOccupied = make(map[string]bool)
			}
			plan.subtitleProbeOccupied[filepath.Clean(sr.NewPath)] = true
			continue
		}
		moves = append(moves, sr.SubtitleMove)
	}
	return moves
}

func probeSubtitleSourceRegular(fs afero.Fs, path string) bool {
	var info os.FileInfo
	var err error
	if lst, ok := fs.(afero.Lstater); ok {
		if linfo, didLstat, lerr := lst.LstatIfPossible(path); lerr == nil && didLstat {
			info = linfo
		} else {
			info, err = fs.Stat(path)
		}
	} else {
		info, err = fs.Stat(path)
	}
	if err != nil {
		return true
	}
	return info.Mode().IsRegular()
}

type subtitleInstall struct {
	op       func(afero.Fs, string, string) error
	verified func(afero.Fs, string, string, fsutil.VerifiedSourceProof) error
	install  func(afero.Fs, string, string, fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error)
	copied   bool
}

func (install subtitleInstall) run(fs afero.Fs, source, dest string, proof fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error) {
	if proof != nil {
		if install.install != nil {
			return install.install(fs, source, dest, proof)
		}
		return nil, install.verified(fs, source, dest, proof)
	}
	return nil, install.op(fs, source, dest)
}

var (
	subtitleMoveInstall = subtitleInstall{op: fsutil.MoveFileNoReplace, verified: fsutil.MoveFileNoReplaceVerified, install: func(fs afero.Fs, source, dest string, proof fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error) {
		return fsutil.MoveFileNoReplaceVerifiedMode(fs, source, dest, proof, fsutil.StagingFileMode())
	}}
	subtitleCopyInstall = subtitleInstall{op: fsutil.CopyFileNoReplace, verified: fsutil.CopyFileNoReplaceVerified, install: fsutil.CopyFileNoReplaceVerifiedInstall, copied: true}
)

func (o *Organizer) handleSubtitles(plan *OrganizePlan, result *OrganizeResult, install subtitleInstall) {
	subtitles := o.selectedSubtitles(o.subtitleFileInfo(plan))
	if len(subtitles) == 0 {
		return
	}

	subtitleResults := make([]SubtitleResult, len(subtitles))
	endpointAttempts := map[string]bool{}
	for i, subtitle := range subtitles {
		videoNameWithoutExt := strings.TrimSuffix(plan.TargetFile, filepath.Ext(plan.TargetFile))
		newSubtitleName := o.subtitleHandler.generateSubtitleFileName(
			videoNameWithoutExt,
			subtitle.Language,
			subtitle.Extension,
		)
		newPath := filepath.Join(plan.TargetDir, newSubtitleName)

		if install.op == nil {
			subtitleResults[i] = SubtitleResult{
				SubtitleMove: models.SubtitleMove{
					OriginalPath: subtitle.OriginalPath,
					NewPath:      newPath,
				},
				Planned: true,
			}
			continue
		}

		sr := SubtitleResult{
			SubtitleMove: models.SubtitleMove{
				OriginalPath: subtitle.OriginalPath,
				NewPath:      newPath,
			},
		}

		err := withDestDirSharedLock(plan.TargetDir, func() error {
			return withDestFileLock(newPath, func() error {
				if plan.subtitleProbeAdmitted != nil && !plan.subtitleProbeAdmitted[filepath.Clean(subtitle.OriginalPath)] {
					sr.Skipped = true
					return nil
				}
				if vacant, attempted := endpointAttempts[filepath.Clean(newPath)]; attempted {
					if vacant {
						logging.Warnf("[organizer] skipping duplicate subtitle %s → %s: the shared destination's first-planned source already attempted it and did not install", subtitle.OriginalPath, newPath)
					}
					sr.Skipped = true
					return nil
				}
				exists, statErr := pathExistsBestEffort(o.fs, newPath)
				if statErr != nil {
					return fmt.Errorf("failed to check subtitle destination: %w", statErr)
				}
				if exists || plan.subtitleProbeOccupied[filepath.Clean(newPath)] {
					sr.Skipped = true
					return nil
				}
				endpointKey := filepath.Clean(newPath)
				endpointAttempts[endpointKey] = true
				identity, err := install.run(o.fs, subtitle.OriginalPath, newPath, plan.verifiedSubtitleProofs[filepath.Clean(subtitle.OriginalPath)])
				if identity != nil {
					sr.InstalledIdentity = identity
				}
				if err == nil || fsutil.PublishCompleted(err) {
					endpointAttempts[endpointKey] = false
				}
				if err != nil && fsutil.PublishCompleted(err) {
					return fmt.Errorf("subtitle published but source cleanup refused — both copies retained (%w)", err)
				}
				if err != nil && fsutil.PublishRefusal(err) {
					sr.Skipped = true
					return nil
				}
				return err
			})
		})
		if err != nil {
			sr.Error = fmt.Errorf("failed to handle subtitle: %w", err)
		} else if !sr.Skipped {
			if install.copied {
				sr.Copied = true
			} else {
				sr.Moved = true
			}
		}

		subtitleResults[i] = sr
	}
	result.Subtitles = subtitleResults
}

func (o *Organizer) withForceRename(forceRename bool) *Organizer {
	if forceRename && o.config != nil && !o.config.RenameFile {
		clone := *o
		cfg := *o.config
		cfg.RenameFile = true
		clone.config = &cfg
		return &clone
	}
	return o
}

func (o *Organizer) withStagingPathBudget(cmd OrganizeCmd) *Organizer {
	if cmd.StagingFinalDir == "" || cmd.OperationMode != operationmode.OperationModeInPlaceNoRenameFolder || o.config == nil || o.config.MaxPathLength <= 0 {
		return o
	}
	clone := *o
	cfg := *o.config
	cfg.MaxPathLength = max(1, cfg.MaxPathLength+len(filepath.Dir(cmd.Match.Path))-len(filepath.Clean(cmd.StagingFinalDir)))
	clone.config = &cfg
	return &clone
}

// PlanOrganize computes cmd's organization plan without validating, registering duplicate claims, or executing.
func (o *Organizer) PlanOrganize(ctx context.Context, cmd OrganizeCmd) (*OrganizePlan, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	return o.withForceRename(cmd.ForceRenameFile).withStagingPathBudget(cmd).plan(cmd.Match, cmd.Movie, cmd.DestDir, cmd.ForceUpdate, cmd.OperationMode)
}

// PlanSourceExists reports whether plan's source file exists (IsNotExist-only, matching validatePlan) so priming avoids claiming keys for missing sources.
func (o *Organizer) PlanSourceExists(plan *OrganizePlan) bool {
	_, err := o.fs.Stat(plan.SourcePath)
	return !os.IsNotExist(err)
}

// Organize plans, validates, and executes file organization in one call.
func (o *Organizer) Organize(ctx context.Context, cmd OrganizeCmd) (*OrganizeResult, error) {
	plan, err := o.PlanOrganize(ctx, cmd)
	if err != nil {
		return nil, err
	}

	defer func() {
		if r := recover(); r != nil {
			cmd.DuplicateTracker.release(plan)
			panic(r)
		}
	}()

	dupWarnings, dupSkip := applyDuplicatePreflight(ctx, plan, cmd.DuplicateTracker, cmd.ForceUpdate)

	if err := ctx.Err(); err != nil {
		cmd.DuplicateTracker.release(plan)
		return nil, err
	}

	if !plan.WillMove && plan.TargetPath != "" {
		if _, err := o.fs.Stat(plan.SourcePath); os.IsNotExist(err) {
			cmd.DuplicateTracker.release(plan)
			return nil, fmt.Errorf("organization validation failed: [source file does not exist: %s]", plan.SourcePath)
		}
	}

	if !cmd.ForceUpdate {
		if issues := o.validatePlan(plan); len(issues) > 0 {
			cmd.DuplicateTracker.release(plan)
			return nil, fmt.Errorf("organization validation failed: %v", issues)
		}
	}

	plan.moveFiles = cmd.MoveFiles
	if !cmd.MoveFiles {
		plan.LinkMode = cmd.LinkMode
	}

	if len(plan.Conflicts) > 0 {
		cmd.DuplicateTracker.release(plan)
		return nil, fmt.Errorf("conflicts detected: %s", joinPlanConflictPaths(plan.Conflicts))
	}

	if cmd.DryRun {
		cmd.DuplicateTracker.settle(plan)
		return &OrganizeResult{
			OriginalPath:           plan.SourcePath,
			NewPath:                plan.TargetPath,
			FolderPath:             plan.TargetDir,
			FileName:               plan.TargetFile,
			Moved:                  false,
			Warnings:               dupWarnings,
			DuplicateSkipped:       dupSkip,
			ShouldGenerateMetadata: true,
		}, nil
	}

	if dupSkip {
		return &OrganizeResult{
			OriginalPath:           plan.SourcePath,
			NewPath:                plan.TargetPath,
			FolderPath:             plan.TargetDir,
			FileName:               plan.TargetFile,
			Moved:                  false,
			Warnings:               dupWarnings,
			DuplicateSkipped:       true,
			ShouldGenerateMetadata: true,
		}, nil
	}

	strategy := o.executionStrategy(plan)
	strategyResult, err := strategy.Execute(plan)
	if err != nil {
		if fsutil.PublishCompleted(err) {
			cmd.DuplicateTracker.settle(plan)
			return strategyResult, err
		}
		if plan.InPlace && strategyResult != nil && strategyResult.InPlaceRenamed {
			cmd.DuplicateTracker.settle(plan)
			return strategyResult, err
		}
		if strategyResult != nil {
			strategyResult.PrePublication = true
		}
		cmd.DuplicateTracker.release(plan)
		return strategyResult, err
	}
	strategyResult.Warnings = append(strategyResult.Warnings, dupWarnings...)

	cmd.DuplicateTracker.settle(plan)

	if o.config.MoveSubtitles {
		install := subtitleMoveInstall
		_, isOrganize := strategy.(*organizeStrategy)
		if !cmd.MoveFiles && (isOrganize || cmd.StagingFinalDir != "") {
			install = subtitleCopyInstall
		}
		o.handleSubtitles(plan, strategyResult, install)
	}

	return strategyResult, nil
}

func (o *Organizer) validatePlan(plan *OrganizePlan) []string {
	issues := make([]string, 0)

	issues = append(issues, distinctConflictRenders(plan.Conflicts)...)

	if _, err := o.fs.Stat(plan.SourcePath); os.IsNotExist(err) {
		issues = append(issues, fmt.Sprintf("source file does not exist: %s", plan.SourcePath))
	}

	if plan.TargetDir == "" || plan.TargetFile == "" {
		issues = append(issues, "target directory or filename is empty")
	}

	if strings.Contains(plan.TargetPath, "//") {
		issues = append(issues, "target path contains double slashes")
	}

	return issues
}
