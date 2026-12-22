package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
)

func (o *applyOrchImpl) allocateArtifactStageForApply(ctx context.Context, finalRoot string, cmd ApplyCmd, plan *organizer.OrganizePlan) (string, error) {
	inPlace := cmd.OperationMode == operationmode.OperationModeInPlace || cmd.OperationMode == operationmode.OperationModeInPlaceNoRenameFolder
	if cmd.Organize.Skip || (cmd.OperationMode != "" && cmd.OperationMode != operationmode.OperationModeOrganize && !inPlace) {
		return allocateArtifactStage(o.fs, finalRoot)
	}
	if plan == nil {
		if o.organizer == nil {
			return allocateArtifactStage(o.fs, finalRoot)
		}
		var err error
		plan, err = o.organizer.PlanOrganize(ctx, organizer.OrganizeCmd{Match: cmd.Match, Movie: cmd.Movie, DestDir: finalRoot, ForceUpdate: cmd.Organize.ForceUpdate, MoveFiles: cmd.Organize.MoveFiles, LinkMode: cmd.Organize.LinkMode, OperationMode: cmd.OperationMode, ForceRenameFile: cmd.Organize.ForceRenameFile})
		if err != nil {
			return "", fmt.Errorf("plan artifact staging destination: %w", err)
		}
	}
	if plan == nil || plan.TargetDir == "" {
		return "", fmt.Errorf("artifact staging destination is empty")
	}
	rel, relErr := filepath.Rel(finalRoot, plan.TargetDir)
	if !inPlace && (relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", fmt.Errorf("artifact staging destination is outside library: %s", plan.TargetDir)
	}
	if !cmd.Download && !cmd.GenerateNFO && plan.SourcePath != "" &&
		(filepath.Clean(plan.SourcePath) == filepath.Clean(plan.TargetPath) ||
			(inPlace && !cmd.Organize.MoveFiles && artifactSameRegularFile(o.fs, plan.SourcePath, plan.TargetPath))) {
		entries, err := afero.ReadDir(o.fs, filepath.Dir(plan.SourcePath))
		if err != nil {
			return "", fmt.Errorf("inspect stationary artifact source: %w", err)
		}
		hasSiblings := o.organizer != nil && len(o.organizer.PlanSubtitleMoves(plan)) != 0
		for _, entry := range entries {
			if !entry.IsDir() && isStagedArtifactVideoSibling(filepath.Base(plan.SourcePath), entry.Name()) {
				source := filepath.Join(filepath.Dir(plan.SourcePath), entry.Name())
				target := filepath.Join(plan.TargetDir, stagedArtifactSiblingName(filepath.Base(plan.SourcePath), filepath.Base(plan.TargetPath), entry.Name()))
				if !inPlace || (filepath.Clean(source) != filepath.Clean(target) &&
					(cmd.Organize.MoveFiles || !artifactSameRegularFile(o.fs, source, target))) {
					hasSiblings = true
				}
			}
		}
		if !hasSiblings {
			if inPlace {
				return allocateArtifactStage(o.fs, filepath.Dir(plan.TargetDir))
			}
			return allocateArtifactStage(o.fs, finalRoot)
		}
	}
	if inPlace {
		return allocateArtifactStage(o.fs, plan.TargetDir)
	}
	for parent := filepath.Join(finalRoot, rel); parent != filepath.Clean(finalRoot); parent = filepath.Dir(parent) {
		info, statErr := o.fs.Stat(parent)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return "", fmt.Errorf("inspect artifact staging destination: %w", statErr)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("artifact staging destination is not a directory: %s", parent)
		}
		sweepArtifactStaging(o.fs, filepath.Dir(finalRoot))
		sweepArtifactStaging(o.fs, finalRoot)
		return allocateArtifactStageAt(o.fs, parent, "")
	}
	return allocateArtifactStage(o.fs, finalRoot)
}

func allocateArtifactStage(fs afero.Fs, finalRoot string) (string, error) {
	parent := filepath.Dir(finalRoot)
	sweepArtifactStaging(fs, parent)
	fallback := finalRoot
	if info, err := fs.Stat(finalRoot); err == nil && info.IsDir() {
		fallback = ""
		parent = finalRoot
	}
	return allocateArtifactStageAt(fs, parent, fallback)
}

func allocateArtifactStageAt(fs afero.Fs, parent, fallback string) (string, error) {
	sweepArtifactStaging(fs, parent)
	var root string
	var err error
	if err = fs.MkdirAll(parent, config.DirPerm); err != nil {
		err = fmt.Errorf("create artifact staging parent: %w", err)
	} else if root, err = afero.TempDir(fs, parent, artifactStageDirPrefix); err != nil {
		err = fmt.Errorf("create artifact staging area: %w", err)
	}
	if err == nil {
		return root, nil
	}
	if (!errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS)) || fallback == "" || filepath.Clean(fallback) == filepath.Clean(parent) {
		return "", err
	}
	if mkdirErr := fs.MkdirAll(fallback, config.DirPerm); mkdirErr != nil {
		return "", errors.Join(err, fmt.Errorf("create artifact staging fallback parent: %w", mkdirErr))
	}
	sweepArtifactStaging(fs, fallback)
	root, fallbackErr := afero.TempDir(fs, fallback, artifactStageDirPrefix)
	if fallbackErr != nil {
		return "", errors.Join(err, fmt.Errorf("create artifact staging area within fallback parent: %w", fallbackErr))
	}
	return root, nil
}
