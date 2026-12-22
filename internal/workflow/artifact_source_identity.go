package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

var errArtifactSourceChanged = errors.New("artifact source changed since admission")

type artifactSourceIdentity struct {
	known     bool
	hasDevIno bool
	dev       uint64
	ino       uint64
	size      int64
	modTime   time.Time
	perm      os.FileMode
}

func captureArtifactSourceIdentity(fs afero.Fs, path string, info os.FileInfo) artifactSourceIdentity {
	if info == nil || !info.Mode().IsRegular() {
		return artifactSourceIdentity{}
	}
	id := artifactSourceIdentity{known: true, size: info.Size(), modTime: info.ModTime(), perm: info.Mode().Perm()}
	if dev, ino, ok := fsutil.BoundObjectIdentity(fs, path, info); ok {
		id.hasDevIno = true
		id.dev, id.ino = dev, ino
	}
	return id
}

func (id artifactSourceIdentity) matches(fs afero.Fs, path string, info os.FileInfo) bool {
	if !id.known || info == nil || !info.Mode().IsRegular() {
		return false
	}
	if id.hasDevIno {
		dev, ino, ok := fsutil.BoundObjectIdentity(fs, path, info)
		if !ok {
			return false
		}
		if dev != id.dev || ino != id.ino {
			return false
		}
	}
	return info.Size() == id.size && info.ModTime().Equal(id.modTime)
}

func lstatArtifactSource(fs afero.Fs, path string) (os.FileInfo, error) {
	if lst, ok := fs.(afero.Lstater); ok {
		info, _, err := lst.LstatIfPossible(path)
		return info, err
	}
	return fs.Stat(path)
}

func (s *artifactStage) revalidateAdmittedSource(path string, admitted artifactSourceIdentity) error {
	if !admitted.known {
		return nil
	}
	info, err := lstatArtifactSource(s.fs, path)
	if err != nil {
		return fmt.Errorf("%w: revalidate %s: %v", errArtifactSourceChanged, path, err)
	}
	if !admitted.matches(s.fs, path, info) {
		return fmt.Errorf("%w: %s", errArtifactSourceChanged, path)
	}
	return nil
}

func (s *artifactStage) deferredSourceProof() fsutil.VerifiedSourceProof {
	if s == nil || !s.sourceIdentity.known {
		return nil
	}
	admitted := s.sourceIdentity
	fs := s.fs
	return func(path string, info os.FileInfo) error {
		if !admitted.matches(fs, path, info) {
			return fmt.Errorf("%w: %s", errArtifactSourceChanged, path)
		}
		return s.verifyReviewedPayload(path, info)
	}
}

func (s *artifactStage) siblingSourceProofs() map[string]fsutil.VerifiedSourceProof {
	if s == nil {
		return nil
	}
	var proofs map[string]fsutil.VerifiedSourceProof
	for _, sibling := range s.siblings {
		if !sibling.identity.known {
			continue
		}
		admitted := sibling.identity
		fs := s.fs
		if proofs == nil {
			proofs = make(map[string]fsutil.VerifiedSourceProof, len(s.siblings))
		}
		proofs[filepath.Clean(sibling.sourcePath)] = func(path string, info os.FileInfo) error {
			if !admitted.matches(fs, path, info) {
				return fmt.Errorf("%w: %s", errArtifactSourceChanged, path)
			}
			return nil
		}
	}
	return proofs
}

func (s *artifactStage) admittedSubtitleSources() []string {
	sources := make([]string, 0, len(s.siblings))
	for _, sibling := range s.siblings {
		sources = append(sources, sibling.sourcePath)
	}
	return sources
}

func (s *artifactStage) revalidateDirectSources(executor organizer.OrganizerInterface, plan *organizer.OrganizePlan) error {
	if filepath.Clean(plan.SourcePath) == filepath.Clean(s.sourcePath) {
		if err := s.revalidateAdmittedSource(s.sourcePath, s.sourceIdentity); err != nil {
			return err
		}
	}
	admitted := make(map[string]artifactSourceIdentity, len(s.siblings))
	for _, sibling := range s.siblings {
		admitted[filepath.Clean(sibling.sourcePath)] = sibling.identity
	}
	for _, mv := range executor.PlanSubtitleMoves(plan) {
		identity, ok := admitted[filepath.Clean(mv.OriginalPath)]
		if !ok {
			continue
		}
		if err := s.revalidateAdmittedSource(mv.OriginalPath, identity); err != nil {
			return err
		}
	}
	return nil
}
