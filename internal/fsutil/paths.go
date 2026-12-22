package fsutil

import "path/filepath"

// NormalizePath converts a file path to a canonical slash-separated form.
func NormalizePath(p string) string {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '/' || p[2] == '\\') {
		p = p[2:]
	}
	p = filepath.ToSlash(p)
	return p
}
