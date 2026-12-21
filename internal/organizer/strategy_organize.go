package organizer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

// authorizedOverwriteWarning formats the force-overwrite audit warning keyed
// to publish-bound occupancy displacement (never plan-time state).
func authorizedOverwriteWarning(targetPath string) string {
	return fmt.Sprintf("overwrite authorized: replaced existing destination %s", targetPath)
}

// AuthorizedOverwriteWarning exposes the canonical audit message to staged
// publishers that journal and vacate the destination before organizer execute.
func AuthorizedOverwriteWarning(targetPath string) string {
	return authorizedOverwriteWarning(targetPath)
}

// moveFileDestReplaced is a test seam for fsutil.MoveFileFsDestReplaced so
// tests can replay displacement-unioned error tuples without mixing OsFs and virtual fs.
var moveFileDestReplaced = fsutil.MoveFileFsDestReplaced

// filepathAbsFn is a test seam for filepath.Abs in SymlinkLinkTarget.
var filepathAbsFn = filepath.Abs

// SymlinkLinkTarget returns the symlink target installed by LinkModeSoft so
// callers pinning the target derive the exact same string.
func SymlinkLinkTarget(sourcePath string) (string, error) {
	linkTarget := sourcePath
	if !filepath.IsAbs(linkTarget) {
		abs, err := filepathAbsFn(linkTarget)
		if err != nil {
			return "", fmt.Errorf("failed to resolve source path for symlink: %w", err)
		}
		linkTarget = abs
	}
	return linkTarget, nil
}

// foldMovePublishCrumb unions publish-bound displacement into *crumb on both
// success and failure, including identity-break errors that do not wrap ErrPublishCompleted.
func foldMovePublishCrumb(crumb *bool, replaced bool) {
	*crumb = *crumb || replaced
}

// linkInstallOccupantIsSnapshotAlias compares pre-Remove source and occupant
// snapshots so a post-Remove source swap cannot change the alias verdict.
// Symlink sources or nil snapshots always return false.
func linkInstallOccupantIsSnapshotAlias(srcInfo, occupant os.FileInfo) bool {
	if occupant == nil || srcInfo == nil {
		return false
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return os.SameFile(srcInfo, occupant)
}

// withDestFileLock serializes destination writes on fsutil.SharedDestLocks.
// Always acquire the ancestor directory lock before the file lock.
func withDestFileLock(path string, fn func() error) error {
	release := fsutil.SharedDestLocks().Acquire(path)
	defer release()
	return fn()
}

// withDestDirExclusiveLock serializes a directory-rename operation against every
// child write already inside that directory and vice versa.
func withDestDirExclusiveLock(dir string, fn func() error) error {
	release := fsutil.SharedDestLocks().AcquireDirExclusive(dir)
	defer release()
	return fn()
}

// withDestDirSharedLock lets independent child writes into one directory run in
// parallel while excluding a concurrent rename of the directory itself.
func withDestDirSharedLock(dir string, fn func() error) error {
	release := fsutil.SharedDestLocks().AcquireDirShared(dir)
	defer release()
	return fn()
}

// destinationClassification distinguishes lexical/entry identity (Identical),
// hardlink alias (SameInode), Conflict, or unoccupied (all zero).
type destinationClassification struct {
	Identical bool
	SameInode bool
	Conflict  *PlanConflict
	Err       error
}

func classifyExistingDestination(fs afero.Fs, src, dst string) destinationClassification {
	if filepath.Clean(src) == filepath.Clean(dst) {
		return destinationClassification{Identical: true, SameInode: true}
	}
	var lstatDst, lstatSrc os.FileInfo
	var dstErr, srcErr error
	// dstLstat/srcLstat record whether the filesystem actually performed an Lstat.
	// Symlink checks are trustworthy only when true; when false the values are Stat-based.
	var dstLstat, srcLstat bool
	if lst, ok := fs.(afero.Lstater); ok {
		var didDst, didSrc bool
		lstatDst, didDst, dstErr = lst.LstatIfPossible(dst)
		lstatSrc, didSrc, srcErr = lst.LstatIfPossible(src)
		dstLstat, srcLstat = didDst, didSrc
	} else {
		lstatDst, dstErr = fs.Stat(dst)
		lstatSrc, srcErr = fs.Stat(src)
	}
	// A filesystem whose Stat follows links reports a DANGLING destination symlink as
	// absent. Whenever the destination came from a following lookup (no Lstater, or
	// LstatIfPossible reporting didLstat=false), probe ReadlinkIfPossible so an
	// unauthorized operation never silently replaces a symlink object.
	if dstErr != nil && errors.Is(dstErr, os.ErrNotExist) && !dstLstat && symlinkObjectExists(fs, dst) {
		return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictSymlink}}
	}
	if dstErr == nil {
		if lstatDst.Mode()&os.ModeSymlink != 0 {
			return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictSymlink}}
		}
		// When Stat followed links, probe readlink so a live symlink is never misclassified.
		if !dstLstat && symlinkObjectExists(fs, dst) {
			return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictSymlink}}
		}
		if lstatDst.IsDir() {
			return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictDirectory}}
		}
		if srcErr != nil || (srcLstat && lstatSrc.Mode()&os.ModeSymlink != 0) || !os.SameFile(lstatSrc, lstatDst) {
			return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictFile}}
		}
		if sameDirectoryEntry(fs, src, dst) {
			return destinationClassification{Identical: true, SameInode: true}
		}
		return destinationClassification{SameInode: true}
	}
	if !errors.Is(dstErr, os.ErrNotExist) {
		return destinationClassification{Err: fmt.Errorf("failed to check destination: %w", dstErr)}
	}
	return destinationClassification{}
}

func sameDirectoryEntry(fs afero.Fs, src, dst string) bool {
	srcDirInfo, err1 := fs.Stat(filepath.Dir(src))
	dstDirInfo, err2 := fs.Stat(filepath.Dir(dst))
	if err1 != nil || err2 != nil || !os.SameFile(srcDirInfo, dstDirInfo) {
		return false
	}
	srcBase := filepath.Base(src)
	dstBase := filepath.Base(dst)
	if srcBase == dstBase {
		return true
	}
	dstDir := filepath.Dir(dst)
	return fsutil.DestKeyForRoot(dstDir, srcBase) == fsutil.DestKeyForRoot(dstDir, dstBase)
}

// refuseExistingDestination wraps classifyExistingDestination for unauthorized flows.
func refuseExistingDestination(fs afero.Fs, src, dst string) (identical, sameInode bool, err error) {
	c := classifyExistingDestination(fs, src, dst)
	if c.Err != nil {
		return false, false, c.Err
	}
	if c.Conflict != nil {
		return false, false, fmt.Errorf("file already exists at destination (refusing to overwrite): %s", c.Conflict.Path)
	}
	return c.Identical, c.SameInode, nil
}

// destMaybeLstat probes dst without following links when supported.
// followed is true when info came from a link-following Stat.
func destMaybeLstat(fs afero.Fs, dst string) (os.FileInfo, bool, error) {
	if lst, ok := fs.(afero.Lstater); ok {
		info, did, lerr := lst.LstatIfPossible(dst)
		return info, !did, lerr
	}
	info, err := fs.Stat(dst)
	return info, true, err
}

// mapNoReplaceRefusal maps fsutil no-replace errors into organizer refusal messages.
func mapNoReplaceRefusal(err error, dst string) error {
	switch {
	// Check PublishCompleted first so a post-publish cleanup error is not
	// misreported as a pre-publish refusal.
	case fsutil.PublishCompleted(err):
		return fmt.Errorf("published to destination but source cleanup refused (both files preserved): %s: %w", dst, err)
	case errors.Is(err, fsutil.ErrPublishNoReplaceUnsupported):
		return fmt.Errorf("filesystem cannot express an atomic no-clobber write (no-replace unsupported): %s: %w", dst, err)
	case errors.Is(err, fsutil.ErrPublishCollision):
		return fmt.Errorf("file already exists at destination (refusing to overwrite): %s", dst)
	default:
		return err
	}
}

// mapLinkInstallError formats EXDEV/permission errors while keeping wrapped
// sentinel classes unwrap-reachable.
func mapLinkInstallError(err error) error {
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("failed to create hard link (source and destination must be on the same filesystem): %w", err)
	}
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("failed to create hard link (permission denied): %w", err)
	}
	return fmt.Errorf("failed to create hard link: %w", err)
}

// symlinkObjectExists probes path specifically for a symlink OBJECT (including dangling
// ones) on filesystems whose Stat follows links — where a dangling symlink otherwise
// masquerades as not-exists.
func symlinkObjectExists(fs afero.Fs, path string) bool {
	lr, ok := fs.(afero.LinkReader)
	if !ok {
		return false
	}
	_, err := lr.ReadlinkIfPossible(path)
	return err == nil
}

// pathExistsBestEffort reports whether path names any directory entry — file, directory,
// or symlink object (even dangling) — regardless of whether the filesystem supports a
// true Lstat; a Stat-following lookup alone would miss a dangling symlink.
func pathExistsBestEffort(fs afero.Fs, path string) (bool, error) {
	if lst, ok := fs.(afero.Lstater); ok {
		_, didLstat, err := lst.LstatIfPossible(path)
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, os.ErrNotExist):
			return false, err
		case didLstat:
			// true Lstat miss: genuinely absent — no fallback probe needed
			return false, nil
		}
		// didLstat=false: fs fell back to a link-following Stat; a dangling symlink
		// would hide here, so probe readlink below.
	} else if _, err := fs.Stat(path); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return symlinkObjectExists(fs, path), nil
}

type organizeStrategy struct {
	fs             afero.Fs
	config         *Config
	templateEngine template.EngineInterface
	linker         linker
}

var _ OperationStrategy = (*organizeStrategy)(nil)

func newOrganizeStrategy(fs afero.Fs, cfg *Config, engine template.EngineInterface, linker linker) *organizeStrategy {
	if engine == nil {
		engine = template.NewEngine()
	}
	if linker == nil {
		linker = OSLinker{}
	}
	return &organizeStrategy{
		fs:             fs,
		config:         cfg,
		templateEngine: engine,
		linker:         linker,
	}
}

func (s *organizeStrategy) Plan(match models.FileMatchInfo, movie *models.Movie, destDir string, forceUpdate bool) (*OrganizePlan, error) {
	pc := buildPlanContext(s.config, s.templateEngine, movie, match)
	if pc.Err != nil {
		return nil, pc.Err
	}

	subfolderParts := make([]string, 0, len(s.config.SubfolderFormat))
	for _, subfolderTemplate := range s.config.SubfolderFormat {
		subfolderName, err := s.templateEngine.Execute(subfolderTemplate, pc.Ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to generate subfolder from template '%s': %w", subfolderTemplate, err)
		}
		subfolderName = template.SanitizeFolderPath(subfolderName)
		if subfolderName != "" {
			subfolderParts = append(subfolderParts, subfolderName)
		}
	}

	pathParts := []string{destDir}
	pathParts = append(pathParts, subfolderParts...)
	overheadBase := filepath.Join(pathParts...)
	folderMaxBytes, overheadBytes := folderNameBudget(overheadBase, pc.FileName, s.config.MaxPathLength)
	if s.config.MaxPathLength > 0 && folderMaxBytes <= 0 {
		return nil, fmt.Errorf("path validation failed: destination directory and filename overhead (%d bytes) already exceeds max_path_length (%d); reduce the destination path or increase max_path_length", overheadBytes, s.config.MaxPathLength)
	}

	folderName, err := renderBudgetedFolderName(s.templateEngine, s.config.FolderFormat, pc, match.MovieID, folderMaxBytes)
	if err != nil {
		return nil, err
	}

	pathParts = append(pathParts, folderName)
	targetDir := filepath.Join(pathParts...)
	targetPath := filepath.Join(targetDir, pc.FileName)

	if s.config.MaxPathLength > 0 {
		if err := s.templateEngine.ValidatePathLength(targetPath, s.config.MaxPathLength); err != nil {
			return nil, fmt.Errorf("path validation failed: %w", err)
		}
	}

	willMove := filepath.ToSlash(match.Path) != filepath.ToSlash(targetPath)

	conflicts := checkTargetConflict(s.fs, match.Path, targetPath, forceUpdate, willMove)
	// Surface a regular file occupying targetDir as a plan conflict rather than a later MkdirAll error.
	if willMove {
		if fi, statErr := s.fs.Stat(targetDir); statErr == nil && !fi.IsDir() {
			conflicts = append(conflicts, PlanConflict{Path: targetDir, Kind: ConflictDirectory})
		}
	}

	var subfolderPath string
	if len(subfolderParts) > 0 {
		subfolderPath = filepath.Join(subfolderParts...)
	}

	return &OrganizePlan{
		Match:               match,
		Movie:               movie,
		SourcePath:          match.Path,
		TargetDir:           targetDir,
		TargetFile:          pc.FileName,
		TargetPath:          targetPath,
		WillMove:            willMove,
		Conflicts:           conflicts,
		InPlace:             false,
		OldDir:              "",
		IsDedicated:         false,
		SkipInPlaceReason:   "organize mode - always move to destination",
		FolderName:          folderName,
		SubfolderPath:       subfolderPath,
		BaseFileName:        resolveBaseFileName(s.config, s.templateEngine, movie, match),
		PreserveSourcePath:  false,
		RenameFolder:        false,
		strategy:            strategyOrganize,
		executeStrategy:     s,
		moveFiles:           true,
		overwriteAuthorized: forceUpdate,
	}, nil
}

func classifyAndPublishMove(fs afero.Fs, plan *OrganizePlan, ensureDir bool) (bool, *fsutil.BoundInstallIdentity, error) {
	overwroteOccupiedDest := false
	var installedIdentity *fsutil.BoundInstallIdentity
	move := func() error {
		if plan.overwriteAuthorized {
			identical, sameIn, err := classifyAuthorizedDestination(fs, plan.SourcePath, plan.TargetPath)
			if err != nil {
				return err
			}
			if identical || sameIn {
				return nil
			}
		} else {
			identical, sameIn, err := refuseExistingDestination(fs, plan.SourcePath, plan.TargetPath)
			if err != nil {
				return err
			}
			if identical || sameIn {
				return nil
			}
		}

		if ensureDir {
			if err := fs.MkdirAll(plan.TargetDir, config.DirPerm); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}
		}

		if !plan.overwriteAuthorized {
			if plan.verifiedSourceProof != nil {
				moved, moveErr := fsutil.MoveFileNoReplaceVerifiedMode(fs, plan.SourcePath, plan.TargetPath, plan.verifiedSourceProof, plan.copyStagingMode())
				installedIdentity = moved
				if moveErr != nil {
					return mapNoReplaceRefusal(moveErr, plan.TargetPath)
				}
				return nil
			}
			if err := fsutil.MoveFileNoReplace(fs, plan.SourcePath, plan.TargetPath); err != nil {
				return mapNoReplaceRefusal(err, plan.TargetPath)
			}
			return nil
		}

		replaced, mErr := moveFileDestReplaced(fs, plan.SourcePath, plan.TargetPath)
		foldMovePublishCrumb(&overwroteOccupiedDest, replaced)
		return mErr
	}

	err := withDestDirSharedLock(plan.TargetDir, func() error {
		return withDestFileLock(plan.TargetPath, move)
	})
	return overwroteOccupiedDest, installedIdentity, err
}

func (s *organizeStrategy) Execute(plan *OrganizePlan) (*OrganizeResult, error) {
	result := &OrganizeResult{
		OriginalPath:           plan.SourcePath,
		NewPath:                plan.TargetPath,
		FolderPath:             plan.TargetDir,
		FileName:               plan.TargetFile,
		Moved:                  false,
		ShouldGenerateMetadata: true,
	}

	if !plan.WillMove {
		return result, nil
	}

	if plan.moveFiles {
		return s.executeMove(plan, result)
	}
	return s.executeCopyOrLink(plan, result)
}

func (s *organizeStrategy) executeMove(plan *OrganizePlan, result *OrganizeResult) (*OrganizeResult, error) {
	overwroteOccupiedDest, installedIdentity, err := classifyAndPublishMove(s.fs, plan, true)
	result.InstalledIdentity = installedIdentity
	if err != nil {
		result.Error = err
		if overwroteOccupiedDest {
			result.Warnings = append(result.Warnings, authorizedOverwriteWarning(plan.TargetPath))
		}
		return result, result.Error
	}

	result.Moved = true
	if overwroteOccupiedDest {
		result.Warnings = append(result.Warnings, authorizedOverwriteWarning(plan.TargetPath))
	}
	return result, nil
}

func (s *organizeStrategy) executeCopyOrLink(plan *OrganizePlan, result *OrganizeResult) (*OrganizeResult, error) {

	// Copy/link path (absorbed from CopyWithLinkMode)
	if len(plan.Conflicts) > 0 {
		result.Error = fmt.Errorf("conflicts detected: %s", joinPlanConflictPaths(plan.Conflicts))
		return result, result.Error
	}

	result.ShouldGenerateMetadata = true

	if !plan.LinkMode.IsValid() {
		result.Error = fmt.Errorf("unsupported link mode %q", plan.LinkMode)
		return result, result.Error
	}

	// overwroteOccupiedDest binds to actual publish/Remove displacement, not plan-time state.
	overwroteOccupiedDest := false
	// copySHA256 is set only when the verified digest-capture copy actually streamed.
	copySHA256 := ""
	// installedIdentity records the object installed by verified legs so callers
	// do not re-stat a destination name that another writer could swap.
	var installedIdentity *fsutil.BoundInstallIdentity
	// Lock ancestor directory (shared) before file so concurrent copies proceed
	// in parallel while an exclusive directory rename drains them.
	err := withDestDirSharedLock(plan.TargetDir, func() error {
		return withDestFileLock(plan.TargetPath, func() error {
			dstSameInode := false
			dstLexicalSelf := false
			// Always classify: lexical-self aliases must never be removed (any authorization
			// mode), and unauthorized operations refuse any different-file destination.
			{
				self, sameIn, err := refuseExistingDestination(s.fs, plan.SourcePath, plan.TargetPath)
				if err != nil {
					if !plan.overwriteAuthorized {
						return err
					}
					// Authorized mode: classification failures are benign (overwrite intended).
				} else {
					dstLexicalSelf = self
					dstSameInode = sameIn
				}
			}

			if err := s.fs.MkdirAll(plan.TargetDir, config.DirPerm); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}

			// Remove an existing target only when authorizing replacement of a regular file.
			if plan.LinkMode != LinkModeNone && !dstLexicalSelf && plan.overwriteAuthorized {
				var linfo os.FileInfo
				var lerr error
				if lst, ok := s.fs.(afero.Lstater); ok {
					linfo, _, lerr = lst.LstatIfPossible(plan.TargetPath)
				} else {
					linfo, lerr = s.fs.Stat(plan.TargetPath)
				}
				if lerr != nil {
					if !os.IsNotExist(lerr) {
						return fmt.Errorf("failed to inspect target before link install: %w", lerr)
					}
				} else if !linfo.Mode().IsRegular() {
					return fmt.Errorf("destination is not a regular file (cannot authorize-over): %s", plan.TargetPath)
				}
				// Snapshot source before Remove so a later source swap cannot flip
				// alias exclusion.
				var srcSnapshot os.FileInfo
				if lst, ok := s.fs.(afero.Lstater); ok {
					srcSnapshot, _, _ = lst.LstatIfPossible(plan.SourcePath)
				} else {
					srcSnapshot, _ = s.fs.Stat(plan.SourcePath)
				}
				rmErr := s.fs.Remove(plan.TargetPath)
				if rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					return fmt.Errorf("failed to prepare target path for link: %w", rmErr)
				}
				linkInstallOccupant := rmErr == nil && !linkInstallOccupantIsSnapshotAlias(srcSnapshot, linfo)
				// Bind displacement at Remove so even a subsequent link failure reports it.
				overwroteOccupiedDest = linkInstallOccupant
			}

			if dstLexicalSelf || (dstSameInode && !plan.overwriteAuthorized && plan.LinkMode == LinkModeHard) {
				return nil // self-path or already-satisfied hardlink output — idempotent
			}

			switch plan.LinkMode {
			case LinkModeHard:
				// Verified hardlinks re-prove source identity before and after link(2)
				// and retain any divergent post-install entry intact.
				if plan.verifiedSourceProof != nil {
					linked, linkErr := fsutil.LinkFileNoReplaceVerifiedInstall(s.fs, plan.SourcePath, plan.TargetPath, s.linker.hardlink, plan.verifiedSourceProof)
					if linkErr != nil {
						return mapNoReplaceRefusal(mapLinkInstallError(linkErr), plan.TargetPath)
					}
					installedIdentity = linked
					return nil
				}
				if err := s.linker.hardlink(plan.SourcePath, plan.TargetPath); err != nil {
					return mapLinkInstallError(err)
				}
			case LinkModeSoft:
				linkTarget, err := SymlinkLinkTarget(plan.SourcePath)
				if err != nil {
					return err
				}
				if err := s.linker.symlink(linkTarget, plan.TargetPath); err != nil {
					if errors.Is(err, os.ErrPermission) {
						return fmt.Errorf("failed to create soft link%s: %w", softLinkPermDeniedHint, err)
					}
					return fmt.Errorf("failed to create soft link: %w", err)
				}
				installedIdentity = fsutil.NewBoundInstallLinkIdentity(nil, linkTarget)
			default:
				if dstSameInode && !plan.overwriteAuthorized {
					return nil
				}
				if !plan.overwriteAuthorized {
					// Verified copies bind the open source handle to the admission proof
					// and optionally capture the streamed SHA-256 in a single pass.
					if plan.verifiedSourceProof != nil {
						if plan.copyDigestCapture {
							digest, installed, copyErr := fsutil.CopyFileNoReplaceVerifiedDigestMode(s.fs, plan.SourcePath, plan.TargetPath, plan.verifiedSourceProof, plan.copyStagingMode())
							if copyErr != nil {
								return mapNoReplaceRefusal(fmt.Errorf("failed to copy file: %w", copyErr), plan.TargetPath)
							}
							copySHA256 = digest
							installedIdentity = installed
							return nil
						}
						installed, copyErr := fsutil.CopyFileNoReplaceVerifiedMode(s.fs, plan.SourcePath, plan.TargetPath, plan.verifiedSourceProof, plan.copyStagingMode())
						if copyErr != nil {
							return mapNoReplaceRefusal(fmt.Errorf("failed to copy file: %w", copyErr), plan.TargetPath)
						}
						installedIdentity = installed
						return nil
					}
					if err := fsutil.CopyFileNoReplace(s.fs, plan.SourcePath, plan.TargetPath); err != nil {
						return mapNoReplaceRefusal(fmt.Errorf("failed to copy file: %w", err), plan.TargetPath)
					}
					return nil
				}
				// Symlinks and directories refuse overwrite even when authorized.
				// Displacement warning comes from copyFile's publish-bound result below.
				if plan.overwriteAuthorized && !dstLexicalSelf {
					linfo, followed, lerr := destMaybeLstat(s.fs, plan.TargetPath)
					if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
						return fmt.Errorf("failed to inspect target before copy: %w", lerr)
					}
					if linfo != nil {
						// A link-following Stat on no-Lstat wrappers reads through a live
						// symlink as a regular file; when "followed" we probe via readlink,
						// and non-regular detectors just refuse.
						if followed && symlinkObjectExists(s.fs, plan.TargetPath) {
							return fmt.Errorf("destination is not a regular file (cannot authorize-over): %s", plan.TargetPath)
						}
						if !linfo.Mode().IsRegular() {
							return fmt.Errorf("destination is not a regular file (cannot authorize-over): %s", plan.TargetPath)
						}
					}
				}
				destReplaced, cerr := s.linker.copyFile(s.fs, plan.SourcePath, plan.TargetPath)
				if cerr != nil {
					if destReplaced {
						overwroteOccupiedDest = true
					}
					return fmt.Errorf("failed to copy file: %w", cerr)
				}
				overwroteOccupiedDest = destReplaced
			}
			return nil
		})
	})
	if err != nil {
		result.Error = err
		if overwroteOccupiedDest {
			result.Warnings = append(result.Warnings, authorizedOverwriteWarning(plan.TargetPath))
		}
		return result, result.Error
	}

	result.Moved = true
	result.PrimaryCopySHA256 = copySHA256
	result.InstalledIdentity = installedIdentity
	if overwroteOccupiedDest {
		result.Warnings = append(result.Warnings, authorizedOverwriteWarning(plan.TargetPath))
	}
	result.ShouldGenerateMetadata = true

	return result, nil
}
