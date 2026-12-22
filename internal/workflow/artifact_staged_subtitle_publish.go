package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
)

var stagedSubtitleCopy = fsutil.CopyFileNoReplaceVerifiedDigestMode
var stagedSubtitlePartialDigest = fsutil.PartialCopyDigest
var stagedSubtitleBeforePublish = (*downloader.ReplacementBatch).BeforePublish
var stagedSubtitleConfirmPublish = (*downloader.ReplacementBatch).ConfirmPublish
var stagedSubtitleBindPublish = func(batch *downloader.ReplacementBatch, target string, installed *fsutil.BoundInstallIdentity) error {
	return batch.SetRollbackOriginBound(target, "", installed)
}

func (s *artifactStage) collectStagedSubtitleOutputs(result *organizer.OrganizeResult) error {
	if !s.inPlace || s.videoDeferred || result == nil {
		return nil
	}
	for _, sibling := range s.siblings {
		if sibling.subtitle && sibling.stagedPath != "" {
			if s.excludedStagedSubtitleInputs == nil {
				s.excludedStagedSubtitleInputs = map[string]bool{}
			}
			s.excludedStagedSubtitleInputs[filepath.Clean(sibling.stagedPath)] = true
		}
	}
	s.stagedSubtitleResults = append([]organizer.SubtitleResult{}, result.Subtitles...)
	s.stagedSubtitleOutputs = map[string]int{}
	for i := range s.stagedSubtitleResults {
		sr := &s.stagedSubtitleResults[i]
		selfPath := sr.OriginalPath != "" && filepath.Clean(sr.OriginalPath) == filepath.Clean(sr.NewPath)
		source, stagedInput := "", ""
		for _, sibling := range s.siblings {
			if sibling.subtitle && filepath.Clean(sibling.stagedPath) == filepath.Clean(sr.OriginalPath) {
				source, stagedInput = sibling.sourcePath, sibling.stagedPath
				break
			}
		}
		if source != "" {
			sr.OriginalPath = source
		}
		if sr.NewPath == "" {
			continue
		}
		staged := filepath.Clean(sr.NewPath)
		rel, ok := relWithinRoot(s.root, staged)
		if !ok {
			return fmt.Errorf("staged subtitle output escapes staging area: %s", staged)
		}
		sr.NewPath = filepath.Join(s.finalRoot, rel)
		if !selfPath && stagedInput != "" && sr.Skipped && sr.Error == nil {
			selfPath = artifactSameRegularFile(s.fs, stagedInput, staged)
		}
		if sr.Copied || sr.Moved || sr.Planned || fsutil.PublishCompleted(sr.Error) || (selfPath && sr.Error == nil) {
			if source == "" {
				return fmt.Errorf("staged subtitle output has no admitted source: %s", staged)
			}
			s.stagedSubtitleOutputs[staged] = i
			sr.Copied, sr.Moved, sr.Planned = false, false, false
			sr.Skipped = true
			sr.InstalledIdentity = nil
		}
	}
	return nil
}

func (s *artifactStage) isStagedSubtitleOutput(path string) bool {
	path = filepath.Clean(path)
	if _, ok := s.stagedSubtitleOutputs[path]; ok {
		return true
	}
	for output := range s.stagedSubtitleOutputs {
		if strings.EqualFold(path, output) {
			return true
		}
	}
	return false
}

func (s *artifactStage) publishStagedSubtitles(ctx context.Context, o *applyOrchImpl, opID OperationID, result *organizer.OrganizeResult) error {
	if result != nil && s.stagedSubtitleResults != nil {
		result.Subtitles = s.stagedSubtitleResults
	}
	if len(s.stagedSubtitleOutputs) == 0 {
		return nil
	}
	if s.publishBatch == nil || result == nil {
		return fmt.Errorf("staged subtitle publication requires an armed batch and organize result")
	}
	sources := make([]string, 0, len(s.stagedSubtitleOutputs))
	for source := range s.stagedSubtitleOutputs {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	result.Subtitles = s.stagedSubtitleResults
	for _, source := range sources {
		sr := &result.Subtitles[s.stagedSubtitleOutputs[source]]
		if err := s.publishStagedSubtitle(ctx, o, opID, source, sr); err != nil {
			return err
		}
	}
	return nil
}

func inspectStagedRegularFile(fs afero.Fs, source, kind string) (os.FileInfo, artifactSourceIdentity, error) {
	info, err := lstatArtifactSource(fs, source)
	if err != nil {
		return nil, artifactSourceIdentity{}, fmt.Errorf("inspect staged %s %s: %w", kind, source, err)
	}
	if !info.Mode().IsRegular() {
		return nil, artifactSourceIdentity{}, fmt.Errorf("staged %s is not a regular file: %s", kind, source)
	}
	return info, captureArtifactSourceIdentity(fs, source, info), nil
}

func observeAndSealStagedPublish(ctx context.Context, fs afero.Fs, log RevertLog, opID OperationID, target, kind string, installed *fsutil.BoundInstallIdentity, durable bool, digest string) error {
	observed, observeErr := fsutil.ObserveVerifiedInstall(fs, target, installed)
	if observed == nil || observeErr != nil {
		return errors.Join(fmt.Errorf("confirm bound staged %s %s", kind, target), observeErr)
	}
	if durable {
		if err := log.FinalizeDeleteIntentCopyDigest(ctx, opID, target, digest); err != nil {
			return fmt.Errorf("seal staged %s intent: %w", kind, err)
		}
	}
	return nil
}

func pinAndJournalStagedIntent(ctx context.Context, fs afero.Fs, log RevertLog, opID OperationID, source, target, kind string, admitted artifactSourceIdentity, partialFn func(afero.Fs, string) (os.FileInfo, string, error), record bool) error {
	pinned, partial, err := partialFn(fs, source)
	if err != nil {
		return fmt.Errorf("pin staged %s: %w", kind, err)
	}
	if !admitted.matches(fs, source, pinned) {
		return fmt.Errorf("%w: staged %s %s", errArtifactSourceChanged, kind, source)
	}
	if record {
		if err := log.RecordDeleteIntent(ctx, opID, []models.DeleteEntry{{Path: target, CopySize: pinned.Size(), CopyPartialSHA256: partial}}); err != nil {
			return fmt.Errorf("journal staged %s intent: %w", kind, err)
		}
	}
	return nil
}

func (s *artifactStage) publishStagedSubtitle(ctx context.Context, o *applyOrchImpl, opID OperationID, source string, sr *organizer.SubtitleResult) error {
	target := sr.NewPath
	if _, err := lstatArtifactSource(s.fs, target); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect final subtitle %s: %w", target, err)
	}
	info, admitted, err := inspectStagedRegularFile(s.fs, source, "subtitle")
	if err != nil {
		return err
	}
	if err := s.fs.MkdirAll(filepath.Dir(target), config.DirPerm); err != nil {
		return fmt.Errorf("create final subtitle directory: %w", err)
	}
	if _, err := stagedSubtitleBeforePublish(s.publishBatch, ctx, target, false); err != nil {
		if _, occupiedErr := lstatArtifactSource(s.fs, target); occupiedErr == nil {
			return nil
		}
		return err
	}
	durable := o.revertLog != nil && opID != ""
	if err := pinAndJournalStagedIntent(ctx, s.fs, o.revertLog, opID, source, target, "subtitle", admitted, stagedSubtitlePartialDigest, durable); err != nil {
		return err
	}
	proof := func(path string, current os.FileInfo) error {
		if !admitted.matches(s.fs, path, current) {
			return fmt.Errorf("%w: staged subtitle %s", errArtifactSourceChanged, path)
		}
		return nil
	}
	digest, installed, copyErr := stagedSubtitleCopy(s.fs, source, target, proof, info.Mode().Perm())
	if fsutil.PublishRefusal(copyErr) || fsutil.PublishSuccessorUnproven(copyErr) {
		sr.SuccessorRefused = fsutil.PublishSuccessorUnproven(copyErr)
		return s.publishBatch.ReleaseUninstalled(target)
	}
	if copyErr != nil && installed == nil {
		return fmt.Errorf("publish staged subtitle %s: %w", target, copyErr)
	}
	if err := stagedSubtitleBindPublish(s.publishBatch, target, installed); err != nil {
		if fsutil.PublishSuccessorUnproven(err) {
			sr.SuccessorRefused = true
			return s.publishBatch.ReleaseUninstalled(target)
		}
		return fmt.Errorf("bind staged subtitle %s: %w", target, err)
	}
	if copyErr != nil {
		return fmt.Errorf("publish staged subtitle %s: %w", target, copyErr)
	}
	if err := stagedSubtitleConfirmPublish(s.publishBatch, ctx, target); err != nil {
		return err
	}
	if err := observeAndSealStagedPublish(ctx, s.fs, o.revertLog, opID, target, "subtitle", installed, durable, digest); err != nil {
		return err
	}
	sr.Copied, sr.Skipped = true, false
	sr.InstalledIdentity = installed
	sr.Error = nil
	return nil
}
