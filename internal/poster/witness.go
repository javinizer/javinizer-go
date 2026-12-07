package poster

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

// Witness filename prefixes shared between staging, worker fencing, and startup reconciliation.
const (
	PromoteWitnessPrefix = ".promote-"
	CropWitnessPrefix    = ".crop-"
	RekeyWitnessPrefix   = ".rekey-"
	EvictWitnessPrefix   = ".evict-"

	witnessJSONExt      = ".json"
	witnessSweepRetries = 3
	tempPostersSubdir   = "posters"
	fullPosterSuffix    = "-full.jpg"
	croppedPosterSuffix = ".jpg"
)

// PromoteWitness records a staged poster promotion for crash reconciliation.
type PromoteWitness struct {
	PosterID     string            `json:"poster_id"`
	URL          string            `json:"url"`
	ResultID     string            `json:"result_id"`
	PrevRevision uint64            `json:"prev_revision"`
	OldSHA       map[string]string `json:"old_sha,omitempty"`
}

// CropWitness records a staged manual poster crop for crash reconciliation.
type CropWitness struct {
	PosterID     string `json:"poster_id"`
	ResultID     string `json:"result_id"`
	StageID      string `json:"stage_id"`
	CroppedURL   string `json:"cropped_url"`
	PrevRevision uint64 `json:"prev_revision"`
}

// RekeyWitness records a whole-movie rekey poster relocation for crash reconciliation.
type RekeyWitness struct {
	OldID        string `json:"old_id"`
	NewID        string `json:"new_id"`
	PrevRevision uint64 `json:"prev_revision"`
	ResultID     string `json:"result_id,omitempty"`
}

// EvictWitness records a committed poster eviction for crash reconciliation.
type EvictWitness struct {
	OldID        string `json:"old_id"`
	NewSourceURL string `json:"new_source_url,omitempty"`
	FilePath     string `json:"file_path,omitempty"`
}

// WitnessConflictKind classifies an unresolved poster witness or in-flight rescrape conflict.
type WitnessConflictKind int

// Supported conflict kinds returned by CheckWitnessConflict.
const (
	ConflictNone WitnessConflictKind = iota
	ConflictPromote
	ConflictRekey
	ConflictCrop
	ConflictEvict
	ConflictParkedRescrape
)

// WitnessConflict describes a blocking witness or in-flight rescrape conflict for PosterID.
type WitnessConflict struct {
	Kind     WitnessConflictKind
	PosterID string
	Detail   string
}

// IsSafePosterFileID reports whether id is a bare single-component file stem.
func IsSafePosterFileID(id string) bool {
	return id != "" && id != "." && id != ".." &&
		filepath.Base(id) == id && !strings.ContainsAny(id, "/\\")
}

// TempPosterDir returns the temporary poster directory path for a job.
func TempPosterDir(tempDir, jobID string) string {
	return filepath.Join(tempDir, tempPostersSubdir, jobID)
}

// CleanJobTempDir validates jobID and removes its temporary poster directory.
func CleanJobTempDir(fs afero.Fs, tempDir, jobID string) error {
	if err := ValidateJobID(jobID); err != nil {
		return err
	}
	if fs == nil {
		return nil
	}
	return fsutil.AferoRemoveAll(fs, TempPosterDir(tempDir, jobID))
}

// SHA256Hex returns the lowercase hexadecimal SHA-256 digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// RewriteTempPosterURL rewrites the final /<jobID>/<oldID>.jpg segment of a temp poster URL.
func RewriteTempPosterURL(rawURL, jobID, oldID, newID string) string {
	if rawURL == "" {
		return rawURL
	}
	path, suffix := rawURL, ""
	if i := strings.Index(rawURL, "?"); i >= 0 {
		path, suffix = rawURL[:i], rawURL[i:]
	}
	oldSegment := "/" + url.PathEscape(jobID) + "/" + url.PathEscape(oldID) + croppedPosterSuffix
	if !strings.HasSuffix(path, oldSegment) {
		return rawURL
	}
	return path[:len(path)-len(oldSegment)] + "/" + url.PathEscape(jobID) + "/" + url.PathEscape(newID) + croppedPosterSuffix + suffix
}

// PromoteWitnessName returns the escaped witness filename for posterID.
func PromoteWitnessName(posterID string) string {
	return PromoteWitnessPrefix + url.PathEscape(posterID) + witnessJSONExt
}

// CropWitnessName returns the escaped witness filename for stageID.
func CropWitnessName(stageID string) string {
	return CropWitnessPrefix + url.PathEscape(stageID) + witnessJSONExt
}

// RemoveWitnessWithRetry retries transient witness removal failures.
func RemoveWitnessWithRetry(fs afero.Fs, path string) error {
	var err error
	for i := 0; i < witnessSweepRetries; i++ {
		if err = fs.Remove(path); err == nil || os.IsNotExist(err) {
			return nil
		}
	}
	return err
}

// WriteWitnessAtomic marshals v and atomically installs it at path via temp+rename.
func WriteWitnessAtomic(fs afero.Fs, path, label string, v any) error {
	payload, _ := json.Marshal(v)
	tmp := path + ".tmp"
	if err := afero.WriteFile(fs, tmp, payload, 0o644); err != nil {
		return fmt.Errorf("%s write %s: %w", label, tmp, err)
	}
	if err := fs.Rename(tmp, path); err != nil {
		_ = fs.Remove(tmp)
		return fmt.Errorf("%s rename %s: %w", label, path, err)
	}
	return nil
}

func isHexLowerRun(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

// HexLowerHexTail reports whether s ends in ".<lowhex>.<lowhex>".
func HexLowerHexTail(s string) bool {
	i1 := strings.LastIndexByte(s, '.')
	if i1 < 2 || i1 == len(s)-1 {
		return false
	}
	i0 := strings.LastIndexByte(s[:i1], '.')
	if i0 < 1 {
		return false
	}
	return isHexLowerRun(s[i0+1:i1]) && isHexLowerRun(s[i1+1:])
}

// IsBackupNonce reports whether s is exactly "<lowhex>.<lowhex>".
func IsBackupNonce(s string) bool {
	i := strings.IndexByte(s, '.')
	if i <= 0 || i == len(s)-1 || strings.IndexByte(s[i+1:], '.') >= 0 {
		return false
	}
	return isHexLowerRun(s[:i]) && isHexLowerRun(s[i+1:])
}

func scanJSONWitnessDir(fs afero.Fs, dir, prefix, label string, match func(name string, data []byte) (string, bool)) (string, error) {
	entries, err := afero.ReadDir(fs, dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("%s %s: %w", label, dir, err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, witnessJSONExt) {
			continue
		}
		data, rerr := afero.ReadFile(fs, filepath.Join(dir, name))
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			return "", fmt.Errorf("%s %s: %w", label, name, rerr)
		}
		if res, ok := match(name, data); ok {
			return res, nil
		}
	}
	return "", nil
}

func matchWitnessIDOrFilename(name, prefix, payloadID, want string) bool {
	if payloadID != "" {
		return strings.EqualFold(strings.TrimSpace(payloadID), want)
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(name, prefix), witnessJSONExt)
	if id, uerr := url.PathUnescape(raw); uerr == nil {
		raw = id
	}
	return strings.EqualFold(strings.TrimSpace(raw), want)
}

// HasPendingPromoteWitness reports whether dir holds a promote witness naming posterID.
func HasPendingPromoteWitness(fs afero.Fs, dir, posterID string) (bool, error) {
	want := strings.TrimSpace(posterID)
	hit, err := scanJSONWitnessDir(fs, dir, PromoteWitnessPrefix, "promote witness scan", func(name string, data []byte) (string, bool) {
		var w PromoteWitness
		payloadID := ""
		if json.Unmarshal(data, &w) == nil {
			payloadID = w.PosterID
		}
		if matchWitnessIDOrFilename(name, PromoteWitnessPrefix, payloadID, want) {
			return name, true
		}
		return "", false
	})
	return hit != "", err
}

// HasPendingEvictWitness reports whether dir holds an eviction witness naming posterID.
func HasPendingEvictWitness(fs afero.Fs, dir, posterID string) (bool, error) {
	want := strings.TrimSpace(posterID)
	hit, err := scanJSONWitnessDir(fs, dir, EvictWitnessPrefix, "eviction witness scan", func(name string, data []byte) (string, bool) {
		var w EvictWitness
		payloadID := ""
		if json.Unmarshal(data, &w) == nil {
			payloadID = w.OldID
		}
		if matchWitnessIDOrFilename(name, EvictWitnessPrefix, payloadID, want) {
			return name, true
		}
		return "", false
	})
	return hit != "", err
}

// HasPendingRekeyWitness reports whether dir holds a rekey witness referencing posterID as old or new ID.
func HasPendingRekeyWitness(fs afero.Fs, dir, posterID string) (bool, error) {
	hit, err := scanJSONWitnessDir(fs, dir, RekeyWitnessPrefix, "rekey witness scan", func(name string, data []byte) (string, bool) {
		var w RekeyWitness
		if json.Unmarshal(data, &w) != nil {
			return "", false
		}
		if strings.EqualFold(w.OldID, posterID) || strings.EqualFold(w.NewID, posterID) {
			return name, true
		}
		return "", false
	})
	return hit != "", err
}

// FindPendingCropWitness returns the filename of any crop witness in dir naming posterID.
func FindPendingCropWitness(fs afero.Fs, dir, posterID string) (string, error) {
	want := strings.TrimSpace(posterID)
	return scanJSONWitnessDir(fs, dir, CropWitnessPrefix, "crop witness scan", func(name string, data []byte) (string, bool) {
		var w CropWitness
		if json.Unmarshal(data, &w) != nil {
			return "", false
		}
		if strings.EqualFold(strings.TrimSpace(w.PosterID), want) {
			return name, true
		}
		return "", false
	})
}

// HasParkedRescrapeConflict reports whether dir holds parked rescrape backups or an in-flight sentinel for posterID.
func HasParkedRescrapeConflict(fs afero.Fs, dir, posterID string) (bool, error) {
	entries, err := afero.ReadDir(fs, dir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("rescrape backup scan %s: %w", dir, err)
	}
	inflightPrefix := ".inflight-" + url.PathEscape(posterID) + "."
	loFull := strings.ToLower(posterID + fullPosterSuffix + ".rsbak.")
	loCrop := strings.ToLower(posterID + croppedPosterSuffix + ".rsbak.")
	loMark := strings.ToLower(inflightPrefix)
	for _, e := range entries {
		n := e.Name()
		nl := strings.ToLower(n)
		if strings.HasPrefix(nl, loCrop) || strings.HasPrefix(nl, loFull) {
			return true, nil
		}
		if strings.HasPrefix(nl, loMark) && len(n) > len(inflightPrefix) && HexLowerHexTail(n) {
			return true, nil
		}
	}
	return false, nil
}

// CheckWitnessConflict inspects dir for any pending witness or optional parked rescrape blocking posterID.
func CheckWitnessConflict(fs afero.Fs, dir, posterID string, includeParkedRescrape bool) (*WitnessConflict, error) {
	if hit, err := HasPendingPromoteWitness(fs, dir, posterID); err != nil {
		return nil, fmt.Errorf("promote witness check: %w", err)
	} else if hit {
		return &WitnessConflict{Kind: ConflictPromote, PosterID: posterID}, nil
	}
	if hit, err := HasPendingRekeyWitness(fs, dir, posterID); err != nil {
		return nil, fmt.Errorf("rekey witness check: %w", err)
	} else if hit {
		return &WitnessConflict{Kind: ConflictRekey, PosterID: posterID}, nil
	}
	if cropName, err := FindPendingCropWitness(fs, dir, posterID); err != nil {
		return nil, err
	} else if cropName != "" {
		return &WitnessConflict{Kind: ConflictCrop, PosterID: posterID, Detail: cropName}, nil
	}
	if hit, err := HasPendingEvictWitness(fs, dir, posterID); err != nil {
		return nil, fmt.Errorf("eviction witness check: %w", err)
	} else if hit {
		return &WitnessConflict{Kind: ConflictEvict, PosterID: posterID}, nil
	}
	if includeParkedRescrape {
		if parked, err := HasParkedRescrapeConflict(fs, dir, posterID); err != nil {
			return nil, fmt.Errorf("rekey backup-scan: %w", err)
		} else if parked {
			return &WitnessConflict{Kind: ConflictParkedRescrape, PosterID: posterID}, nil
		}
	}
	return nil, nil
}
