package batch

import (
	"path/filepath"
	"strings"
)

func batchBrowseSourcePath(files []string, totalFiles int) string {
	if totalFiles <= 0 || len(files) != totalFiles {
		return ""
	}
	parent := ""
	for _, source := range files {
		if !filepath.IsAbs(source) || filepath.Clean(source) != source || strings.ContainsRune(source, '\x00') {
			return ""
		}
		dir := filepath.Dir(source)
		if filepath.Dir(dir) == dir || (parent != "" && dir != parent) {
			return ""
		}
		parent = dir
	}
	return parent
}
