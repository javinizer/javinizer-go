package update

import (
	"os"
	"path/filepath"
)

func dataDir() string {
	if dir := os.Getenv("JAVINIZER_DATA_DIR"); dir != "" {
		return dir
	}
	return "data"
}

func updateStatePath() string {
	return filepath.Join(dataDir(), "update_cache.json")
}
