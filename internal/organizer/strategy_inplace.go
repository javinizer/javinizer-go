package organizer

import (
	"errors"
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

type inPlaceStrategy struct {
	fs             afero.Fs
	config         *Config
	templateEngine template.EngineInterface
	matcher        matcher.MatcherInterface
}

var _ OperationStrategy = (*inPlaceStrategy)(nil)

func newInPlaceStrategy(fs afero.Fs, cfg *Config, m matcher.MatcherInterface, engine template.EngineInterface) *inPlaceStrategy {
	if engine == nil {
		engine = template.NewEngine()
	}
	return &inPlaceStrategy{
		fs:             fs,
		config:         cfg,
		templateEngine: engine,
		matcher:        m,
	}
}

func (s *inPlaceStrategy) isDedicatedFolder(dir string, id string, m matcher.MatcherInterface) (bool, error) {
	entries, err := afero.ReadDir(s.fs, dir)
	if err != nil {
		return false, fmt.Errorf("failed to read source directory %q: %w", dir, err)
	}

	videoCount := 0
	matchingCount := 0

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		ext := strings.ToLower(filepath.Ext(entry.Name()))

		if !videoExtensions[ext] {
			continue
		}

		videoCount++

		matchedID := m.MatchString(entry.Name())
		if matchedID == id || strings.Contains(strings.ToUpper(entry.Name()), strings.ToUpper(id)) {
			matchingCount++
		}
	}

	return videoCount > 0 && videoCount == matchingCount, nil
}

func (s *inPlaceStrategy) Plan(match models.FileMatchInfo, movie *models.Movie, destDir string, forceUpdate bool) (*OrganizePlan, error) {
	pc := buildPlanContext(s.config, s.templateEngine, movie, match)
	if pc.Err != nil {
		return nil, pc.Err
	}

	sourceDir := filepath.Dir(match.Path)
	parentDir := filepath.Dir(sourceDir)

	var targetDir string
	targetPath := ""
	willMove := false

	inPlace := false
	oldDir := ""
	isDedicated := false
	skipInPlaceReason := ""

	if s.matcher != nil {
		var err error
		isDedicated, err = s.isDedicatedFolder(sourceDir, match.MovieID, s.matcher)
		if err != nil {
			return nil, err
		}
		_ = isDedicated
	} else {
		skipInPlaceReason = "matcher not set"
	}

	folderName := pc.FolderName
	folderWillRename := s.config.OperationMode == operationmode.OperationModeOrganize || isDedicated
	if folderWillRename {
		baseDir := parentDir
		if s.config.OperationMode == operationmode.OperationModeOrganize && !isDedicated {
			baseDir = destDir
		}
		folderMaxBytes, overheadBytes := folderNameBudget(baseDir, pc.FileName, s.config.MaxPathLength)
		if s.config.MaxPathLength > 0 && folderMaxBytes <= 0 {
			return nil, fmt.Errorf("path validation failed: directory and filename overhead (%d bytes) already exceeds max_path_length (%d); reduce the path or increase max_path_length", overheadBytes, s.config.MaxPathLength)
		}
		var err error
		folderName, err = renderBudgetedFolderName(s.templateEngine, s.config.FolderFormat, pc, match.MovieID, folderMaxBytes)
		if err != nil {
			return nil, err
		}
	}

	if s.matcher != nil && isDedicated {
		currentFolderName := filepath.Base(sourceDir)
		if currentFolderName != folderName {
			inPlace = true
			oldDir = sourceDir
			targetDir = filepath.Join(filepath.Dir(sourceDir), folderName)
			targetPath = filepath.Join(targetDir, pc.FileName)
			willMove = true
		} else {
			skipInPlaceReason = "folder already has correct name"
		}
	} else if s.matcher == nil {
		skipInPlaceReason = "matcher not set"
	} else {
		skipInPlaceReason = "folder contains mixed IDs"
	}

	if !inPlace {
		if s.config.OperationMode == operationmode.OperationModeOrganize {
			targetDir = destDir
			if folderName != "" {
				targetDir = filepath.Join(destDir, folderName)
			}
		} else {
			targetDir = sourceDir
		}
		targetPath = filepath.Join(targetDir, pc.FileName)
		willMove = filepath.ToSlash(match.Path) != filepath.ToSlash(targetPath)
	}

	if err := validateMaxPathLength(s.templateEngine, targetPath, s.config.MaxPathLength); err != nil {
		return nil, err
	}

	conflicts := checkTargetConflict(s.fs, match.Path, targetPath, forceUpdate, willMove)
	if inPlace {
		if symlinkObjectExists(s.fs, targetDir) {
			conflicts = append(conflicts, PlanConflict{Path: targetDir, Kind: ConflictSymlink})
		} else if stat, err := s.fs.Stat(targetDir); err == nil {
			if oldStat, oldErr := s.fs.Stat(oldDir); oldErr != nil || !os.SameFile(oldStat, stat) {
				conflicts = append(conflicts, PlanConflict{Path: targetDir, Kind: ConflictDirectory})
			}
		}
	}

	plan := newBaseOrganizePlan(s.config, s.templateEngine, match, movie, targetDir, pc.FileName, targetPath, willMove, conflicts, skipInPlaceReason, strategyInPlace, s, forceUpdate)
	plan.InPlace = inPlace
	plan.OldDir = oldDir
	plan.IsDedicated = isDedicated
	plan.FolderName = folderName
	plan.RenameFolder = inPlace
	return plan, nil
}

func (s *inPlaceStrategy) Execute(plan *OrganizePlan) (*OrganizeResult, error) {
	result := newOrganizeResult(plan, true)

	if plan.InPlace {
		innerFileReplacedOccupant := false
		err := withDestDirExclusiveLock(plan.TargetDir, func() error {
			return withDestFileLock(plan.TargetPath, func() error {
				info, err := s.fs.Stat(plan.OldDir)
				if err != nil {
					return fmt.Errorf("failed to stat old directory: %w", err)
				}
				if !info.IsDir() {
					return fmt.Errorf("old path is not a directory: %s", plan.OldDir)
				}

				dirExists := false
				targetInfo, followed, statErr := destMaybeLstat(s.fs, plan.TargetDir)
				switch {
				case statErr == nil:
					dirExists = true
					if targetInfo.Mode()&os.ModeSymlink != 0 || (followed && symlinkObjectExists(s.fs, plan.TargetDir)) {
						return fmt.Errorf("target directory is a symlink: %s", plan.TargetDir)
					}
				case !errors.Is(statErr, os.ErrNotExist):
					return fmt.Errorf("failed to check target directory: %w", statErr)
				case followed && symlinkObjectExists(s.fs, plan.TargetDir):
					return fmt.Errorf("target directory is a symlink: %s", plan.TargetDir)
				}
				if dirExists {
					oldInfo, oldErr := s.fs.Stat(plan.OldDir)
					sameDir := false
					if oldErr == nil {
						newInfo, newErr := s.fs.Stat(plan.TargetDir)
						sameDir = newErr == nil && os.SameFile(oldInfo, newInfo)
					}
					if !sameDir {
						return fmt.Errorf("target directory already exists: %s", plan.TargetDir)
					}
				}

				if err := s.fs.Rename(plan.OldDir, plan.TargetDir); err != nil {
					return fmt.Errorf("failed to rename directory: %w", err)
				}

				result.InPlaceRenamed = true
				result.OldDirectoryPath = plan.OldDir
				result.NewDirectoryPath = plan.TargetDir

				oldFileName := plan.Match.Name
				if oldFileName == "" {
					oldFileName = filepath.Base(plan.SourcePath)
				}
				currentFilePath := filepath.Join(plan.TargetDir, oldFileName)
				if currentFilePath != plan.TargetPath {
					identical, sameIn, lerr := classifyPlanDestination(s.fs, currentFilePath, plan.TargetPath, plan.overwriteAuthorized)
					if lerr != nil {
						_ = s.rollbackInPlaceDirRename(plan, result, oldFileName)
						return lerr
					}
					if identical || sameIn {
						return nil
					}
					innerOp := fsutil.PublishNoReplace
					if plan.overwriteAuthorized {
						innerOp = func(fs afero.Fs, a, b string) error {
							replaced, err := fsutil.RenameDestReplaced(fs, a, b)
							innerFileReplacedOccupant = err == nil && replaced
							return err
						}
					}
					if err := innerOp(s.fs, currentFilePath, plan.TargetPath); err != nil {
						return s.finishInPlaceInnerRename(plan, result, err)
					}
					if innerFileReplacedOccupant {
						result.Warnings = append(result.Warnings, authorizedOverwriteWarning(plan.TargetPath))
					}
				}
				return nil
			})
		})
		if err != nil {
			result.Error = err
			return result, result.Error
		}
		result.Moved = true
		return result, nil
	}
	overwroteOccupiedDest, _, err := classifyAndPublishMove(s.fs, plan, true)
	return finishMoveResult(result, plan.TargetPath, overwroteOccupiedDest, err, "failed to move file")
}

func (s *inPlaceStrategy) rollbackInPlaceDirRename(plan *OrganizePlan, result *OrganizeResult, oldFileName string) error {
	if rerr := s.fs.Rename(plan.TargetDir, plan.OldDir); rerr != nil {
		logging.Errorf("[in-place] Failed to rollback directory rename %s → %s: %v", plan.TargetDir, plan.OldDir, rerr)
		result.NewPath = filepath.Join(plan.TargetDir, oldFileName)
		result.FileName = oldFileName
		return rerr
	}
	result.InPlaceRenamed = false
	result.OldDirectoryPath = ""
	result.NewDirectoryPath = ""
	return nil
}

func (s *inPlaceStrategy) finishInPlaceInnerRename(plan *OrganizePlan, result *OrganizeResult, err error) error {
	if fsutil.PublishCompleted(err) {
		return fmt.Errorf("in-place inner rename published to %s but finished ambiguously (directory left at %s): %w", plan.TargetPath, plan.TargetDir, err)
	}
	oldFileName := plan.Match.Name
	if oldFileName == "" {
		oldFileName = filepath.Base(plan.SourcePath)
	}
	if s.rollbackInPlaceDirRename(plan, result, oldFileName) != nil {
		return fmt.Errorf("failed to rename file after directory rename (directory rename survived — rollback refused): %w", mapNoReplaceRefusal(err, plan.TargetPath))
	}
	return fmt.Errorf("failed to rename file after directory rename: %w", mapNoReplaceRefusal(err, plan.TargetPath))
}
