package workflow

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
)

const (
	artifactStageDirPrefix      = ".javinizer-apply-"
	artifactStageQuarantineMark = ".rm."
	artifactStageManifestName   = ".javinizer-apply-manifest.json"
	artifactStageManifestVer    = 1

	artifactRemoveAttempts = 6
)

type artifactStageManifest struct {
	Version              int                          `json:"version"`
	Token                string                       `json:"token"`
	PID                  int                          `json:"pid"`
	Hostname             string                       `json:"hostname"`
	ProcessStartUnixNano int64                        `json:"process_start_unix_nano,omitempty"`
	CreatedAt            time.Time                    `json:"created_at"`
	CompletedUnixNano    int64                        `json:"completed_unix_nano,omitempty"`
	Directory            *artifactStageDirectoryProof `json:"directory,omitempty"`
	Seal                 string                       `json:"seal,omitempty"`
}

var (
	artifactSweepHostname  = os.Hostname
	artifactSweepLiveness  = fsutil.ProbeProcessLiveness
	artifactSweepStartTime = fsutil.ProbeProcessStartTime
	artifactSweepSleep     = time.Sleep
	artifactSweepRand      = rand.Read
	artifactSweepMarshal   = json.Marshal
)

func artifactStageManifestToken(root string) string {
	name := filepath.Base(root)
	token := strings.TrimPrefix(name, artifactStageDirPrefix)
	if i := strings.Index(token, artifactStageQuarantineMark); i >= 0 {
		token = token[:i]
	}
	return token
}

func writeArtifactStageManifest(fs afero.Fs, root string) {
	writeArtifactStageManifestState(fs, root, 0)
}

func markArtifactStageCompleted(fs afero.Fs, root string, identity ...artifactStageDirIdentity) {
	writeArtifactStageManifestState(fs, root, time.Now().UTC().UnixNano(), identity...)
}

func writeArtifactStageManifestState(fs afero.Fs, root string, completedUnixNano int64, expected ...artifactStageDirIdentity) {
	var identity artifactStageDirIdentity
	if len(expected) > 0 {
		identity = expected[0]
	} else {
		identity = artifactStageDirectoryIdentity(fs, root)
	}
	hostname, _ := artifactSweepHostname()
	manifest := artifactStageManifest{
		Version:           artifactStageManifestVer,
		Token:             artifactStageManifestToken(root),
		PID:               os.Getpid(),
		Hostname:          hostname,
		CreatedAt:         time.Now().UTC(),
		CompletedUnixNano: completedUnixNano,
		Directory:         artifactStageDirectoryProofFromIdentity(identity),
	}
	if completedUnixNano != 0 {
		existing, authenticated := readArtifactStageAuthenticatedManifest(fs, root)
		if !authenticated || !existing.Directory.matchesIdentity(identity) {
			logging.Warnf("artifact staging completion retained %s: authenticated directory ownership unavailable", root)
			return
		}
		manifest = existing
		manifest.CompletedUnixNano = completedUnixNano
	}
	if completedUnixNano == 0 {
		if start := artifactSweepStartTime(manifest.PID); start != nil {
			manifest.ProcessStartUnixNano = start.UnixNano()
		}
	}
	sealArtifactStageManifestBestEffort(root, &manifest)
	body, err := artifactSweepMarshal(manifest)
	if err != nil {
		logging.Warnf("artifact staging manifest encode failed for %s: %v", root, err)
		return
	}
	if err := writeArtifactStageBoundMarker(fs, root, filepath.Join(root, artifactStageManifestName), body, identity); err != nil {
		logging.Warnf("artifact staging manifest write failed for %s: %v", root, err)
	}
}

func artifactStageReclaimable(fs afero.Fs, path string) bool {
	_, ok := artifactStageReclaimableIdentity(fs, path)
	return ok
}

type artifactStageDirIdentity struct {
	known     bool
	hasDevIno bool
	dev       uint64
	ino       uint64
	size      int64
	modTime   time.Time
}

func isRegularStageDir(info os.FileInfo) bool {
	return info != nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func artifactStageReclaimableIdentity(fs afero.Fs, path string) (artifactStageDirIdentity, bool) {
	preInfo, preErr := lstatArtifactStageDir(fs, path)
	if preErr != nil || !isRegularStageDir(preInfo) {
		return artifactStageDirIdentity{}, false
	}
	captured := captureArtifactStageDirIdentity(fs, path, preInfo)
	if !captured.known {
		return artifactStageDirIdentity{}, false
	}
	if !artifactStageManifestReclaimable(fs, path) && !readArtifactStageProof(fs, path) {
		return artifactStageDirIdentity{}, false
	}
	if !artifactStageDirMatches(fs, path, captured) {
		return artifactStageDirIdentity{}, false
	}
	return captured, true
}

func lstatArtifactStageDir(fs afero.Fs, path string) (os.FileInfo, error) {
	return fsutil.LstatIfPossible(fs, path)
}

func captureArtifactStageDirIdentity(fs afero.Fs, path string, info os.FileInfo) artifactStageDirIdentity {
	id := artifactStageDirIdentity{known: info.Sys() == nil, size: info.Size(), modTime: info.ModTime()}
	if dev, ino, ok := fsutil.BoundObjectIdentity(fs, path, info); ok {
		id.known, id.hasDevIno = true, true
		id.dev, id.ino = dev, ino
	}
	return id
}

func (id artifactStageDirIdentity) matches(fs afero.Fs, path string, info os.FileInfo) bool {
	if !id.known || !isRegularStageDir(info) {
		return false
	}
	if id.hasDevIno {
		dev, ino, ok := fsutil.BoundObjectIdentity(fs, path, info)
		return ok && dev == id.dev && ino == id.ino
	}
	return info.Size() == id.size && info.ModTime().Equal(id.modTime)
}

func artifactStageDirMatches(fs afero.Fs, path string, id artifactStageDirIdentity) bool {
	info, err := lstatArtifactStageDir(fs, path)
	return err == nil && id.matches(fs, path, info)
}

func artifactStageDirStillNamed(fs afero.Fs, path string) bool {
	info, err := lstatArtifactStageDir(fs, path)
	return err == nil && isRegularStageDir(info)
}

func loadVerifiedArtifactStageManifest(fs afero.Fs, manifestPath, stagePath string) (artifactStageManifest, bool) {
	body, err := afero.ReadFile(fs, manifestPath)
	if err != nil {
		return artifactStageManifest{}, false
	}
	var manifest artifactStageManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return artifactStageManifest{}, false
	}
	if !artifactStageSealed(&manifest) || !manifest.Directory.matchesPath(fs, stagePath) {
		return artifactStageManifest{}, false
	}
	if manifest.Version != artifactStageManifestVer || manifest.PID <= 0 {
		return artifactStageManifest{}, false
	}
	if manifest.Token == "" || manifest.Token != artifactStageManifestToken(stagePath) {
		return artifactStageManifest{}, false
	}
	hostname, herr := artifactSweepHostname()
	if herr != nil || manifest.Hostname == "" || manifest.Hostname != hostname {
		return artifactStageManifest{}, false
	}
	return manifest, true
}

func artifactStageManifestReclaimable(fs afero.Fs, path string) bool {
	manifest, ok := loadVerifiedArtifactStageManifest(fs, filepath.Join(path, artifactStageManifestName), path)
	if !ok {
		return false
	}
	if manifest.CompletedUnixNano != 0 {
		return true
	}
	switch artifactSweepLiveness(manifest.PID) {
	case fsutil.ProcessAlive:
		if manifest.ProcessStartUnixNano == 0 {
			return false
		}
		start := artifactSweepStartTime(manifest.PID)
		return start != nil && start.UnixNano() != manifest.ProcessStartUnixNano
	case fsutil.ProcessDead:
		return true
	default:
		return false
	}
}

func artifactStageQuarantineName(path string) string {
	b := make([]byte, 4)
	if _, err := artifactSweepRand(b); err != nil {
		return path + artifactStageQuarantineMark + "0"
	}
	return path + artifactStageQuarantineMark + hex.EncodeToString(b)
}

const artifactStageProofSuffix = ".proof"

func artifactStageProofPath(path string) string { return path + artifactStageProofSuffix }

func writeArtifactStageProof(fs afero.Fs, path string) {
	body, err := afero.ReadFile(fs, filepath.Join(path, artifactStageManifestName))
	if err != nil {
		return
	}
	var manifest artifactStageManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return
	}
	encoded, err := artifactSweepMarshal(manifest)
	if err != nil {
		return
	}
	if err := writeArtifactStageBoundMarker(fs, path, artifactStageProofPath(path), encoded, manifest.Directory.identity()); err != nil {
		logging.Warnf("artifact staging proof write failed for %s: %v", path, err)
	}
}

func readArtifactStageProof(fs afero.Fs, path string) bool {
	manifest, ok := loadVerifiedArtifactStageManifest(fs, artifactStageProofPath(path), path)
	return ok && manifest.CompletedUnixNano != 0
}

func removeArtifactTreeWithRetry(fs afero.Fs, path string, identity artifactStageDirIdentity) error {
	var err error
	delay := 50 * time.Millisecond
	for attempt := 0; attempt < artifactRemoveAttempts; attempt++ {
		info, inspectErr := lstatArtifactStageDir(fs, path)
		if os.IsNotExist(inspectErr) {
			return nil
		}
		if inspectErr != nil || !identity.matches(fs, path, info) {
			_ = fs.Remove(artifactStageProofPath(path))
			return fmt.Errorf("staging root identity unavailable or changed before removal %s: %v", path, inspectErr)
		}
		if identity.hasDevIno {
			err = fsutil.AferoRemoveAll(fs, path, [2]uint64{identity.dev, identity.ino})
		} else {
			err = fs.RemoveAll(path)
		}
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if attempt+1 < artifactRemoveAttempts {
			artifactSweepSleep(delay)
			delay *= 2
		}
	}
	return err
}

func removeQuarantinedStage(fs afero.Fs, quarantine string, identity artifactStageDirIdentity, label string) bool {
	if !readArtifactStageProof(fs, quarantine) {
		logging.Warnf("%s retention %s: ownership proof unavailable beside the quarantined root, retained for the next organize sweep", label, quarantine)
		return false
	}
	if err := removeArtifactTreeWithRetry(fs, quarantine, identity); err != nil {
		logging.Warnf("%s retained %s: %v", label, quarantine, err)
		return false
	}
	removeArtifactStageProofAfterTree(fs, artifactStageProofPath(quarantine))
	return true
}

func quarantineStageRoot(fs afero.Fs, root string, identity artifactStageDirIdentity, label string) (quarantine, proofSrc string, ok bool) {
	proofSrc = artifactStageProofPath(root)
	candidate := artifactStageQuarantineName(root)
	proofDst := artifactStageProofPath(candidate)
	if err := fs.Rename(root, candidate); err != nil {
		logging.Warnf("%s retention %s: quarantine rename failed, retained for the next organize sweep: %v", label, root, err)
		return root, proofSrc, false
	}
	quarantine = candidate
	if !artifactStageDirMatches(fs, quarantine, identity) || artifactStageDirStillNamed(fs, root) {
		logging.Warnf("%s retained %s: directory identity changed during the rename (path-derived inode; remount the filesystem with inodecalc=devino-hash to allow cleanup)", label, quarantine)
		return quarantine, proofSrc, false
	}
	if _, statErr := fs.Stat(proofSrc); statErr == nil {
		if err := fs.Rename(proofSrc, proofDst); err != nil {
			logging.Warnf("%s proof carry %s denied; restating beside the quarantined root: %v", label, proofSrc, err)
			writeArtifactStageProof(fs, quarantine)
		}
	} else {
		writeArtifactStageProof(fs, quarantine)
	}
	return quarantine, proofSrc, removeQuarantinedStage(fs, quarantine, identity, label)
}

func sweepArtifactStaging(fs afero.Fs, parent string) {
	if fs == nil || strings.TrimSpace(parent) == "" {
		return
	}
	entries, err := afero.ReadDir(fs, parent)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !strings.HasPrefix(name, artifactStageDirPrefix) {
			continue
		}
		candidate := filepath.Join(parent, name)
		if !artifactStageReclaimable(fs, candidate) {
			continue
		}
		identity, reclaimable := artifactStageReclaimableIdentity(fs, candidate)
		if !reclaimable {
			continue
		}
		if !strings.Contains(name, artifactStageQuarantineMark) {
			target := artifactStageQuarantineName(candidate)
			if err := fs.Rename(candidate, target); err != nil {
				continue
			}
			if !artifactStageDirMatches(fs, target, identity) || artifactStageDirStillNamed(fs, candidate) {
				continue
			}
			if _, statErr := fs.Stat(artifactStageProofPath(candidate)); statErr == nil {
				_ = fs.Rename(artifactStageProofPath(candidate), artifactStageProofPath(target))
			}
			candidate = target
		} else if !artifactStageDirMatches(fs, candidate, identity) {
			continue
		}
		markArtifactStageCompleted(fs, candidate, identity)
		writeArtifactStageProof(fs, candidate)
		if !readArtifactStageProof(fs, candidate) {
			logging.Warnf("artifact staging sweep retained %s: completed ownership proof unavailable beside the staging root", candidate)
			continue
		}
		if identity.hasDevIno && !artifactStageDirMatches(fs, candidate, identity) {
			logging.Warnf("artifact staging sweep retained %s: staging root identity changed before removal", candidate)
			continue
		}
		if err := removeArtifactTreeWithRetry(fs, candidate, identity); err != nil {
			logging.Warnf("artifact staging sweep retained %s: %v", candidate, err)
		} else {
			removeArtifactStageProofAfterTree(fs, artifactStageProofPath(candidate))
		}
	}
}

func removeArtifactStageProofAfterTree(fs afero.Fs, path string) {
	if err := fs.Remove(path); err != nil && !os.IsNotExist(err) {
		logging.Warnf("artifact staging proof cleanup retained %s (staging tree removed): %v; preserve this sidecar for inspection", path, err)
	}
}
