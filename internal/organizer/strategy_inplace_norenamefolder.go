package organizer

import (
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

type inPlaceNoRenameFolderStrategy struct {
	fs             afero.Fs
	config         *Config
	templateEngine template.EngineInterface
}

var _ OperationStrategy = (*inPlaceNoRenameFolderStrategy)(nil)

func newInPlaceNoRenameFolderStrategy(fs afero.Fs, cfg *Config, _ matcher.MatcherInterface, engine template.EngineInterface) *inPlaceNoRenameFolderStrategy {
	if engine == nil {
		engine = template.NewEngine()
	}
	return &inPlaceNoRenameFolderStrategy{
		fs:             fs,
		config:         cfg,
		templateEngine: engine,
	}
}

func (s *inPlaceNoRenameFolderStrategy) Plan(match models.FileMatchInfo, movie *models.Movie, destDir string, forceUpdate bool) (*OrganizePlan, error) {
	pc := buildPlanContext(s.config, s.templateEngine, movie, match)
	if pc.Err != nil {
		return nil, pc.Err
	}

	targetDir := filepath.Dir(match.Path)
	targetPath := filepath.Join(targetDir, pc.FileName)
	willMove := filepath.ToSlash(match.Path) != filepath.ToSlash(targetPath)

	if s.config.MaxPathLength > 0 && len(targetPath) > s.config.MaxPathLength {
		excess := len(targetPath) - s.config.MaxPathLength
		ext := match.Extension
		currentNameLen := len(pc.FileName) - len(ext)
		if currentNameLen > excess && currentNameLen-excess > 0 {
			baseName := s.templateEngine.TruncateTitleBytes(strings.TrimSuffix(pc.FileName, ext), currentNameLen-excess)
			if baseName != "" {
				pc.FileName = template.SanitizeFilename(baseName) + ext
				targetPath = filepath.Join(targetDir, pc.FileName)
				willMove = filepath.ToSlash(match.Path) != filepath.ToSlash(targetPath)
			}
		}
	}

	if err := validateMaxPathLength(s.templateEngine, targetPath, s.config.MaxPathLength); err != nil {
		return nil, err
	}

	plan := newBaseOrganizePlan(s.config, s.templateEngine, match, movie, targetDir, pc.FileName, targetPath, willMove, checkTargetConflict(s.fs, match.Path, targetPath, forceUpdate, willMove), "in-place-norenamefolder mode - file rename only", strategyInPlaceNoRenameFolder, s, forceUpdate)
	plan.PreserveSourcePath = true
	return plan, nil
}

func (s *inPlaceNoRenameFolderStrategy) Execute(plan *OrganizePlan) (*OrganizeResult, error) {
	result := newOrganizeResult(plan, true)
	overwroteOccupiedDest, _, err := classifyAndPublishMove(s.fs, plan, false)
	return finishMoveResult(result, plan.TargetPath, overwroteOccupiedDest, err, "failed to rename file")
}
