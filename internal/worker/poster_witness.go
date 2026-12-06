package worker

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"
)

// Poster witness filename prefixes shared between API staging handlers and
// worker reconciliation/fences.
const (
	PromoteWitnessPrefix = ".promote-"
	CropWitnessPrefix    = ".crop-"
	RekeyWitnessPrefix   = ".rekey-"
	EvictWitnessPrefix   = ".evict-"

	rekeyWitnessPrefix   = RekeyWitnessPrefix
	promoteWitnessPrefix = PromoteWitnessPrefix
	cropWitnessPrefix    = CropWitnessPrefix
	evictWitnessPrefix   = EvictWitnessPrefix

	witnessJSONExt      = ".json"
	witnessSweepRetries = 3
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

type (
	promoteWitness = PromoteWitness
	cropWitness    = CropWitness
	rekeyWitness   = RekeyWitness
	evictWitness   = EvictWitness
)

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

func hexLowerHexTail(s string) bool {
	return HexLowerHexTail(s)
}

func markerAnchored(name string) bool {
	return strings.HasPrefix(name, ".inflight-") && HexLowerHexTail(name)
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
	loFull := strings.ToLower(posterID + "-full.jpg.rsbak.")
	loCrop := strings.ToLower(posterID + ".jpg.rsbak.")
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
