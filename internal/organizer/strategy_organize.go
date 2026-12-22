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

func authorizedOverwriteWarning(targetPath string) string {
	return fmt.Sprintf("overwrite authorized: replaced existing destination %s", targetPath)
}

// AuthorizedOverwriteWarning exposes the canonical audit message to staged publishers that journal and vacate the destination before organizer execute.
func AuthorizedOverwriteWarning(targetPath string) string {
	return authorizedOverwriteWarning(targetPath)
}

var moveFileDestReplaced = fsutil.MoveFileFsDestReplaced

var filepathAbsFn = filepath.Abs

// SymlinkLinkTarget returns the symlink target installed by LinkModeSoft so callers pinning the target derive the exact same string.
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

func classifyTargetKind(fs afero.Fs, dst string, info os.FileInfo, followed bool) (ConflictKind, bool) {
	if info.Mode()&os.ModeSymlink != 0 || (followed && symlinkObjectExists(fs, dst)) {
		return ConflictSymlink, true
	}
	if info.IsDir() {
		return ConflictDirectory, true
	}
	return 0, false
}

func linkInstallOccupantIsSnapshotAlias(srcInfo, occupant os.FileInfo) bool {
	if occupant == nil || srcInfo == nil {
		return false
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return os.SameFile(srcInfo, occupant)
}

func withDestFileLock(path string, fn func() error) error {
	release := fsutil.SharedDestLocks().Acquire(path)
	defer release()
	return fn()
}

func withDestDirExclusiveLock(dir string, fn func() error) error {
	release := fsutil.SharedDestLocks().AcquireDirExclusive(dir)
	defer release()
	return fn()
}

func withDestDirSharedLock(dir string, fn func() error) error {
	release := fsutil.SharedDestLocks().AcquireDirShared(dir)
	defer release()
	return fn()
}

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
	if dstErr != nil && errors.Is(dstErr, os.ErrNotExist) && !dstLstat && symlinkObjectExists(fs, dst) {
		return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictSymlink}}
	}
	if dstErr == nil {
		if kind, ok := classifyTargetKind(fs, dst, lstatDst, !dstLstat); ok {
			return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: kind}}
		}
		if srcErr != nil || (srcLstat && lstatSrc.Mode()&os.ModeSymlink != 0) || !os.SameFile(lstatSrc, lstatDst) {
			return destinationClassification{Conflict: &PlanConflict{Path: dst, Kind: ConflictFile}}
		}
		return destinationClassification{Identical: sameDirectoryEntry(fs, src, dst), SameInode: true}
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

func destMaybeLstat(fs afero.Fs, dst string) (os.FileInfo, bool, error) {
	if lst, ok := fs.(afero.Lstater); ok {
		info, did, lerr := lst.LstatIfPossible(dst)
		return info, !did, lerr
	}
	info, err := fs.Stat(dst)
	return info, true, err
}

func mapNoReplaceRefusal(err error, dst string) error {
	switch {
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

func mapLinkInstallError(err error) error {
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("failed to create hard link (source and destination must be on the same filesystem): %w", err)
	}
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("failed to create hard link (permission denied): %w", err)
	}
	return fmt.Errorf("failed to create hard link: %w", err)
}

func symlinkObjectExists(fs afero.Fs, path string) bool {
	lr, ok := fs.(afero.LinkReader)
	if !ok {
		return false
	}
	_, err := lr.ReadlinkIfPossible(path)
	return err == nil
}

func pathExistsBestEffort(fs afero.Fs, path string) (bool, error) {
	if lst, ok := fs.(afero.Lstater); ok {
		_, didLstat, err := lst.LstatIfPossible(path)
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, os.ErrNotExist):
			return false, err
		case didLstat:
			return false, nil
		}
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

	if err := validateMaxPathLength(s.templateEngine, targetPath, s.config.MaxPathLength); err != nil {
		return nil, err
	}

	willMove := filepath.ToSlash(match.Path) != filepath.ToSlash(targetPath)

	conflicts := checkTargetConflict(s.fs, match.Path, targetPath, forceUpdate, willMove)
	if willMove {
		if fi, statErr := s.fs.Stat(targetDir); statErr == nil && !fi.IsDir() {
			conflicts = append(conflicts, PlanConflict{Path: targetDir, Kind: ConflictDirectory})
		}
	}

	var subfolderPath string
	if len(subfolderParts) > 0 {
		subfolderPath = filepath.Join(subfolderParts...)
	}

	plan := newBaseOrganizePlan(s.config, s.templateEngine, match, movie, targetDir, pc.FileName, targetPath, willMove, conflicts, "organize mode - always move to destination", strategyOrganize, s, forceUpdate)
	plan.FolderName = folderName
	plan.SubfolderPath = subfolderPath
	return plan, nil
}

func classifyPlanDestination(fs afero.Fs, src, dst string, overwriteAuthorized bool) (identical, sameInode bool, err error) {
	if overwriteAuthorized {
		return classifyAuthorizedDestination(fs, src, dst)
	}
	return refuseExistingDestination(fs, src, dst)
}

func classifyAndPublishMove(fs afero.Fs, plan *OrganizePlan, ensureDir bool) (bool, *fsutil.BoundInstallIdentity, error) {
	overwroteOccupiedDest := false
	var installedIdentity *fsutil.BoundInstallIdentity
	move := func() error {
		identical, sameIn, err := classifyPlanDestination(fs, plan.SourcePath, plan.TargetPath, plan.overwriteAuthorized)
		if err != nil || identical || sameIn {
			return err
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
		overwroteOccupiedDest = overwroteOccupiedDest || replaced
		return mErr
	}

	err := withDestDirSharedLock(plan.TargetDir, func() error {
		return withDestFileLock(plan.TargetPath, move)
	})
	return overwroteOccupiedDest, installedIdentity, err
}

func (s *organizeStrategy) Execute(plan *OrganizePlan) (*OrganizeResult, error) {
	result := newOrganizeResult(plan, true)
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
	return finishMoveResult(result, plan.TargetPath, overwroteOccupiedDest, err, "")
}

func (s *organizeStrategy) executeCopyOrLink(plan *OrganizePlan, result *OrganizeResult) (*OrganizeResult, error) {

	if len(plan.Conflicts) > 0 {
		result.Error = fmt.Errorf("conflicts detected: %s", joinPlanConflictPaths(plan.Conflicts))
		return result, result.Error
	}

	result.ShouldGenerateMetadata = true

	if !plan.LinkMode.IsValid() {
		result.Error = fmt.Errorf("unsupported link mode %q", plan.LinkMode)
		return result, result.Error
	}

	overwroteOccupiedDest := false
	copySHA256 := ""
	var installedIdentity *fsutil.BoundInstallIdentity
	err := withDestDirSharedLock(plan.TargetDir, func() error {
		return withDestFileLock(plan.TargetPath, func() error {
			dstSameInode := false
			dstLexicalSelf := false
			{
				self, sameIn, err := refuseExistingDestination(s.fs, plan.SourcePath, plan.TargetPath)
				if err != nil {
					if !plan.overwriteAuthorized {
						return err
					}
				} else {
					dstLexicalSelf = self
					dstSameInode = sameIn
				}
			}

			if err := s.fs.MkdirAll(plan.TargetDir, config.DirPerm); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}

			if plan.LinkMode != LinkModeNone && !dstLexicalSelf && plan.overwriteAuthorized {
				linfo, _, lerr := destMaybeLstat(s.fs, plan.TargetPath)
				if lerr != nil {
					if !os.IsNotExist(lerr) {
						return fmt.Errorf("failed to inspect target before link install: %w", lerr)
					}
				} else if !linfo.Mode().IsRegular() {
					return fmt.Errorf("destination is not a regular file (cannot authorize-over): %s", plan.TargetPath)
				}
				srcSnapshot, _, _ := destMaybeLstat(s.fs, plan.SourcePath)
				rmErr := s.fs.Remove(plan.TargetPath)
				if rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					return fmt.Errorf("failed to prepare target path for link: %w", rmErr)
				}
				overwroteOccupiedDest = rmErr == nil && !linkInstallOccupantIsSnapshotAlias(srcSnapshot, linfo)
			}

			if dstLexicalSelf || (dstSameInode && !plan.overwriteAuthorized && plan.LinkMode == LinkModeHard) {
				return nil
			}

			switch plan.LinkMode {
			case LinkModeHard:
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
					if plan.verifiedSourceProof != nil {
						var copyErr error
						if plan.copyDigestCapture {
							copySHA256, installedIdentity, copyErr = fsutil.CopyFileNoReplaceVerifiedDigestMode(s.fs, plan.SourcePath, plan.TargetPath, plan.verifiedSourceProof, plan.copyStagingMode())
						} else {
							installedIdentity, copyErr = fsutil.CopyFileNoReplaceVerifiedMode(s.fs, plan.SourcePath, plan.TargetPath, plan.verifiedSourceProof, plan.copyStagingMode())
						}
						if copyErr != nil {
							return mapNoReplaceRefusal(fmt.Errorf("failed to copy file: %w", copyErr), plan.TargetPath)
						}
						return nil
					}
					if err := fsutil.CopyFileNoReplace(s.fs, plan.SourcePath, plan.TargetPath); err != nil {
						return mapNoReplaceRefusal(fmt.Errorf("failed to copy file: %w", err), plan.TargetPath)
					}
					return nil
				}
				if !dstLexicalSelf {
					linfo, followed, lerr := destMaybeLstat(s.fs, plan.TargetPath)
					if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
						return fmt.Errorf("failed to inspect target before copy: %w", lerr)
					}
					if linfo != nil && ((followed && symlinkObjectExists(s.fs, plan.TargetPath)) || !linfo.Mode().IsRegular()) {
						return fmt.Errorf("destination is not a regular file (cannot authorize-over): %s", plan.TargetPath)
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
	result.PrimaryCopySHA256 = copySHA256
	result.InstalledIdentity = installedIdentity
	result.ShouldGenerateMetadata = true
	return finishMoveResult(result, plan.TargetPath, overwroteOccupiedDest, err, "")
}
