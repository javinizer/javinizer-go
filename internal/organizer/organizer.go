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

// resolveFileName generates the target filename from the template, falling back
// to the match ID (then original filename) when sanitization yields an empty string.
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

// checkTargetConflict classifies the destination with no-follow Lstat so
// dangling symlinks are detected. Force update suppresses only ConflictFile;
// directories, symlinks, and non-alias conflicts remain fatal.
// Execute-time occupancy (not plan-time classification) drives overwrite audit crumbs.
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
			// Without a true Lstat, Stat misses dangling symlinks; symlinkObjectExists closes that gap.
		}
	} else {
		target, targetErr = fs.Stat(targetPath)
	}
	if targetErr != nil {
		// Dangling symlinks are invisible to Stat and never safe to overwrite.
		if symlinkObjectExists(fs, targetPath) {
			conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictSymlink})
		}
		return conflicts
	}
	// Confirm via symlinkObjectExists when fallback Stat skipped Lstat.
	if target.Mode()&os.ModeSymlink != 0 || symlinkObjectExists(fs, targetPath) {
		conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictSymlink})
		return conflicts
	}
	if target.IsDir() {
		conflicts = append(conflicts, PlanConflict{Path: targetPath, Kind: ConflictDirectory})
		return conflicts
	}
	// Same-inode alias of the source is not a conflict (idempotent no-op).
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
	Match       models.FileMatchInfo
	Movie       *models.Movie
	DestDir     string
	ForceUpdate bool
	MoveFiles   bool     // true = move files, false = copy/link
	LinkMode    LinkMode // Only relevant when MoveFiles=false
	DryRun      bool
	// OperationMode overrides the organizer config's mode for this command when non-empty.
	OperationMode   operationmode.OperationMode
	ForceRenameFile bool
	// StagingFinalDir is the validated final directory for an in-place copy stage;
	// it preserves the final path-length budget while allowing staging overhead.
	StagingFinalDir string
	// DuplicateTracker enables intra-batch duplicate-destination preflight; nil disables it.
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
	// PrimaryResident marks an admission-proven pre-existing primary. NewPath
	// is for display/artifact placement only and grants no Undo ownership.
	DirectoryMove   *models.DirectoryMove
	PrimaryResident bool
	OriginalPath    string
	NewPath         string
	FolderPath      string
	FileName        string
	Moved           bool
	Error           error
	// InstalledIdentity is the destination object identity proved at publish time
	// (captured while holding the destination lock) so compensation binds that
	// object rather than re-resolving the name later. Nil on unverified/replace lanes.
	InstalledIdentity *fsutil.BoundInstallIdentity
	// Warnings carries non-fatal per-file advisories (e.g. authorized intra-batch duplicates).
	Warnings []string
	// DuplicateSkipped is true when an authorized intra-batch duplicate was skipped.
	// NewPath names the winner's destination for display only; revert journaling
	// must record no primary move for it.
	DuplicateSkipped bool
	// PrePublication marks a strategy failure without fsutil.PublishCompleted
	// (or an in-place failure with no surviving rename), so NewPath/FolderPath
	// are intended targets only and revert journaling must finalize it as a no-op.
	PrePublication         bool
	Subtitles              []SubtitleResult
	InPlaceRenamed         bool   // Whether an in-place directory rename SURVIVES on disk (rename happened and was never rolled back)
	OldDirectoryPath       string // Original directory path (for updating subsequent file paths)
	NewDirectoryPath       string // New directory path after in-place rename
	ShouldGenerateMetadata bool   // Whether NFO/media should be generated for this result
	// PrimaryCopySHA256 carries the sha256 teed off the verified copy stream
	// when copy-digest capture is bound, avoiding a second read of the payload.
	PrimaryCopySHA256 string
}

// SubtitleResult records the outcome for one matched subtitle file.
type SubtitleResult struct {
	models.SubtitleMove
	Skipped bool
	Planned bool
	Error   error
	// InstalledIdentity is the destination identity proved inside the install
	// lock so rollback binds that object instead of re-resolving the name.
	// Nil unless a verified install succeeded.
	InstalledIdentity *fsutil.BoundInstallIdentity
	// SuccessorRefused marks a copied seat whose destination was replaced by
	// another writer; omit it from revert deletions while keeping Copied set
	// so staging excludes the duplicate.
	SuccessorRefused bool
}

// strategyType is an internal enum identifying the operation strategy.
// It is unexported — external consumers use behavior flags on OrganizePlan instead.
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

	// Behavior flags for external consumers (replace direct strategyType checks).
	PreserveSourcePath bool // true = metadata-artwork or in-place-norenamefolder: keep files in original directory
	RenameFolder       bool // true = in-place with dedicated folder: rename the folder, not just the file

	strategy        strategyType
	executeStrategy OperationStrategy
	LinkMode        LinkMode
	moveFiles       bool // true = move (rename); false = copy/link — determines which branch strategy.Execute takes
	// overwriteAuthorized allows replacing an existing destination file (cmd.ForceUpdate).
	// When false, execution refuses late-appearing targets (TOCTOU guard).
	overwriteAuthorized bool
	// subtitleProbeOccupied pins destinations found occupied at PlanSubtitleMoves
	// time so execution refuses them even if vacated before execute (unjournaled).
	subtitleProbeOccupied map[string]bool
	// subtitleProbeAdmitted freezes every subtitle source enumerated by the first
	// PlanSubtitleMoves probe; latecomers are refused at execute as unjournaled.
	// Nil until the first probe (un-probed plans rescan at execute).
	subtitleProbeAdmitted map[string]bool
	// subtitleAdmissionSet pins the prepare-time admitted subtitle sources
	// (cleaned paths) so probe enumeration drops post-snapshot arrivals before
	// journaling. Nil disables filtering.
	subtitleAdmissionSet map[string]bool
	// verifiedSourceProof binds video-source consumption (move/copy/hard-link) to
	// the admitted object identity; nil keeps legacy by-name consumption.
	verifiedSourceProof fsutil.VerifiedSourceProof
	residentSourceProof fsutil.VerifiedSourceProof
	// verifiedSubtitleProofs maps cleaned admitted subtitle source paths to their
	// identity proofs so rename-swapped sources are refused at install time.
	verifiedSubtitleProofs map[string]fsutil.VerifiedSourceProof
	// copyDigestCapture tees the sha256 off the verified copy stream so callers
	// can seal partial hash pins without re-reading the payload.
	copyDigestCapture bool
	// copySourcePerm preserves the admitted source's mode bits on verified
	// streaming legs instead of using fsutil.StagingFileMode().
	copySourcePerm    os.FileMode
	copySourcePermSet bool
}

// BindVerifiedSource pins video-source consumption to the admission identity proof.
func (p *OrganizePlan) BindVerifiedSource(proof fsutil.VerifiedSourceProof) {
	p.verifiedSourceProof = proof
}

// BindResidentSource freezes an already-resident primary as a no-op. Both
// names must still pass the admission proof at execution; a vanished alias
// must never become an unjournaled install. Subtitles retain their normal lane.
func (p *OrganizePlan) BindResidentSource(proof fsutil.VerifiedSourceProof) {
	p.residentSourceProof = proof
}

// BindVerifiedSubtitleSources pins admitted subtitle sources to their identity proofs.
func (p *OrganizePlan) BindVerifiedSubtitleSources(proofs map[string]fsutil.VerifiedSourceProof) {
	p.verifiedSubtitleProofs = proofs
}

// BindSubtitleAdmissionSet pins the prepare-time admitted subtitle sources.
// A nil slice unbinds; an empty non-nil slice admits no subtitles.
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

// BindCopyDigestCapture tees the sha256 of streamed bytes onto the result
// for verified copy legs.
func (p *OrganizePlan) BindCopyDigestCapture() {
	p.copyDigestCapture = true
}

// BindCopySourcePerm pins the permission bits for verified streaming legs.
func (p *OrganizePlan) BindCopySourcePerm(perm os.FileMode) {
	p.copySourcePerm = perm
	p.copySourcePermSet = true
}

// copyStagingMode returns the bound source mode or fsutil.StagingFileMode().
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

// executionStrategy preserves the plan's strategy, including per-command
// configuration. A caller-constructed plan may only specify a strategy type.
func (o *Organizer) executionStrategy(plan *OrganizePlan) OperationStrategy {
	if plan.executeStrategy != nil {
		return plan.executeStrategy
	}
	return o.strategyFromType(plan.strategy)
}

func (o *Organizer) plan(match models.FileMatchInfo, movie *models.Movie, destDir string, forceUpdate bool, modeOverride operationmode.OperationMode) (*OrganizePlan, error) {
	strategy := o.resolveStrategy()
	// Shallow-copy config so per-command mode overrides reach ResolveStrategy and Plan().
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
		// Copy mode preserves sidecars only for organize-to-destination copies;
		// in-place renames move subtitles so they track the renamed video.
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
// Endpoints occupied at probe time are omitted and recorded on plan so execute
// refuses them even if vacated later (no durable intent covers them).
func (o *Organizer) PlanSubtitleMoves(plan *OrganizePlan) []models.SubtitleMove {
	if plan == nil {
		return nil
	}
	result := &OrganizeResult{}
	o.handleSubtitles(plan, result, subtitleInstall{})
	// Drop non-regular sources (e.g. symlinks) before freezing/journaling so
	// unverified move legs never relocate symlink objects. Failed lookups stay
	// advisory here and are re-proven at consumption if admission-bound.
	regular := make([]SubtitleResult, 0, len(result.Subtitles))
	for _, sr := range result.Subtitles {
		if !probeSubtitleSourceRegular(o.fs, sr.OriginalPath) {
			continue
		}
		regular = append(regular, sr)
	}
	result.Subtitles = regular
	// Drop regular sources that materialized after the admission snapshot
	// before freezing/journaling, since they carry no identity proof.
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
	// Freeze executed sources on the first probe so post-probe arrivals stay refused.
	if plan.subtitleProbeAdmitted == nil {
		plan.subtitleProbeAdmitted = make(map[string]bool, len(result.Subtitles))
		for _, sr := range result.Subtitles {
			plan.subtitleProbeAdmitted[filepath.Clean(sr.OriginalPath)] = true
		}
	}
	moves := make([]models.SubtitleMove, 0, len(result.Subtitles))
	for _, sr := range result.Subtitles {
		if !plan.subtitleProbeAdmitted[filepath.Clean(sr.OriginalPath)] {
			// Appeared after the probe freeze; execution will refuse it.
			continue
		}
		// Skip already-occupied destinations so no MoveBack intent targets foreign bytes.
		exists, statErr := pathExistsBestEffort(o.fs, sr.NewPath)
		if statErr == nil && exists {
			// Fail closed even if the occupant vacates before execute (unjournaled).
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

// probeSubtitleSourceRegular reports whether path is a regular file using
// no-follow lookup when supported. Lookup errors return true so the probe
// stays advisory and admission-bound consumption re-proves pinned entries.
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

// subtitleInstall selects how handleSubtitles delivers files; op == nil plans only.
type subtitleInstall struct {
	op       func(afero.Fs, string, string) error
	verified func(afero.Fs, string, string, fsutil.VerifiedSourceProof) error
	// install returns the publish-time destination identity when the lane proves it.
	install func(afero.Fs, string, string, fsutil.VerifiedSourceProof) (*fsutil.BoundInstallIdentity, error)
	copied  bool
}

// run delivers one subtitle, using the verified/identity-returning composite when proof != nil.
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
	// endpointAttempts enforces first-wins per normalized destination; true means
	// the winning attempt failed pre-publication (endpoint still vacant).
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

		// Shared parent-directory lock + per-subtitle file lock: child writes stay
		// parallel per file, but a directory rename elsewhere drains us before moving.
		err := withDestDirSharedLock(plan.TargetDir, func() error {
			return withDestFileLock(newPath, func() error {
				// Refuse sources created after the probe freeze (unjournaled).
				if plan.subtitleProbeAdmitted != nil && !plan.subtitleProbeAdmitted[filepath.Clean(subtitle.OriginalPath)] {
					sr.Skipped = true
					return nil
				}
				// First-wins per normalized destination: only the first planned source
				// is journaled/hash-pinned, so later duplicates skip even if it failed.
				if vacant, attempted := endpointAttempts[filepath.Clean(newPath)]; attempted {
					if vacant {
						logging.Warnf("[organizer] skipping duplicate subtitle %s → %s: the shared destination's first-planned source already attempted it and did not install", subtitle.OriginalPath, newPath)
					}
					sr.Skipped = true
					return nil
				}
				// pathExistsBestEffort also sees dangling symlink objects: a filesystem whose
				// Stat follows links (no true Lstat) would otherwise let this op replace one.
				exists, statErr := pathExistsBestEffort(o.fs, newPath)
				if statErr != nil {
					return fmt.Errorf("failed to check subtitle destination: %w", statErr)
				}
				// A probe-omitted endpoint is refused even when its occupant
				// vacated post-probe: no intent was journaled for it, so this
				// install would be invisible to crash recovery.
				if exists || plan.subtitleProbeOccupied[filepath.Clean(newPath)] {
					sr.Skipped = true
					return nil
				}
				// Claim endpoint as vacant until install completes or reports PublishCompleted.
				endpointKey := filepath.Clean(newPath)
				endpointAttempts[endpointKey] = true
				// Capture destination identity while still holding the destination lock.
				identity, err := install.run(o.fs, subtitle.OriginalPath, newPath, plan.verifiedSubtitleProofs[filepath.Clean(subtitle.OriginalPath)])
				if identity != nil {
					sr.InstalledIdentity = identity
				}
				if err == nil || fsutil.PublishCompleted(err) {
					endpointAttempts[endpointKey] = false
				}
				if err != nil && fsutil.PublishCompleted(err) {
					// Both copies exist: report error so revert never moves stale bytes over the retained source.
					return fmt.Errorf("subtitle published but source cleanup refused — both copies retained (%w)", err)
				}
				if err != nil && fsutil.PublishRefusal(err) {
					// Occupancy or unsupported no-replace leaves foreign bytes untouched; treat as skip.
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

// withForceRename returns a cloned planner with RenameFile enabled when forceRename
// is true. Shared by Organize and PlanOrganize so priming and execution agree.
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

// withStagingPathBudget preserves the final filename budget when a validated
// in-place copy plan is executed inside a longer (or shorter) private directory.
// Clone only the per-command planner; never relax the shared configuration.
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

// PlanOrganize computes cmd's organization plan without validating, registering
// duplicate claims, or executing. Shared planner selection keeps primed claims
// aligned with Organize.
func (o *Organizer) PlanOrganize(ctx context.Context, cmd OrganizeCmd) (*OrganizePlan, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	return o.withForceRename(cmd.ForceRenameFile).withStagingPathBudget(cmd).plan(cmd.Match, cmd.Movie, cmd.DestDir, cmd.ForceUpdate, cmd.OperationMode)
}

// PlanSourceExists reports whether plan's source file exists (IsNotExist-only,
// matching validatePlan) so priming avoids claiming keys for missing sources.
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

	// Release any owned claim on panic so waiters promote instead of deadlocking.
	defer func() {
		if r := recover(); r != nil {
			cmd.DuplicateTracker.release(plan)
			panic(r)
		}
	}()

	dupWarnings, dupSkip := applyDuplicatePreflight(ctx, plan, cmd.DuplicateTracker, cmd.ForceUpdate)

	// Recheck ctx after a possible preflight wait; release if cancelled as owner.
	if err := ctx.Err(); err != nil {
		cmd.DuplicateTracker.release(plan)
		return nil, err
	}

	// Release a parked resident whose source vanished before execute (covers
	// ForceUpdate, which skips validatePlan) so waiters can promote.
	if !plan.WillMove && plan.TargetPath != "" {
		if _, err := o.fs.Stat(plan.SourcePath); os.IsNotExist(err) {
			cmd.DuplicateTracker.release(plan)
			return nil, fmt.Errorf("organization validation failed: [source file does not exist: %s]", plan.SourcePath)
		}
	}

	if !cmd.ForceUpdate {
		if issues := o.validatePlan(plan); len(issues) > 0 {
			// Release only if this plan owns the claim so waiters can promote.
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

	// Dry runs settle the owner's claim and preserve DuplicateSkipped for summary counts.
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

	// Authorized intra-batch duplicate: skip so only the primed winner publishes.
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
			// Partial publish: bytes landed at destination; settle so no waiter overwrites them.
			cmd.DuplicateTracker.settle(plan)
			return strategyResult, err
		}
		// Surviving in-place rename is publication-equivalent: settle instead of releasing.
		// Otherwise nothing landed on disk, so mark PrePublication and release.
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

	// Settle before subtitle work so waiters do not block behind sidecars.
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

// validatePlan checks if a plan is valid and safe to execute
func (o *Organizer) validatePlan(plan *OrganizePlan) []string {
	issues := make([]string, 0)

	// Dedupe rendered conflict paths without altering plan.Conflicts.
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
