package models

import "time"

// FileMatchInfo is the canonical type that crosses all seam boundaries.
type FileMatchInfo struct {
	Path        string    `json:"path"`
	MovieID     string    `json:"movie_id"`
	IsMultiPart bool      `json:"is_multi_part"`
	PartNumber  int       `json:"part_number"`
	PartSuffix  string    `json:"part_suffix"`
	Name        string    `json:"name"`
	Extension   string    `json:"extension"`
	Size        int64     `json:"size"`
	ModTime     time.Time `json:"mod_time"`
}

// FirstValidFileResult returns the first FileMatchInfo with a non-empty Path, or nil if none found.
func FirstValidFileResult(fileResults []FileMatchInfo) *FileMatchInfo {
	for i := range fileResults {
		if fileResults[i].Path != "" {
			return &fileResults[i]
		}
	}
	return nil
}
