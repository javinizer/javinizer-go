package template

import (
	"strings"
	"unicode"
)

// SanitizeFilename removes or replaces characters that are invalid in filenames
// This is a standalone function for use by callers
func SanitizeFilename(s string) string {
	// Replace invalid characters with safe alternatives
	replacements := map[rune]string{
		'/':  "-",
		'\\': "-",
		':':  " -",
		'*':  "",
		'?':  "",
		'"':  "'",
		'<':  "(",
		'>':  ")",
		'|':  "-",
	}

	var result strings.Builder
	for _, r := range s {
		if replacement, exists := replacements[r]; exists {
			result.WriteString(replacement)
		} else if unicode.IsPrint(r) {
			result.WriteRune(r)
		}
	}

	// Trim spaces and dots from ends (Windows doesn't like these)
	trimmed := strings.Trim(result.String(), " .")

	// Collapse multiple spaces
	for strings.Contains(trimmed, "  ") {
		trimmed = strings.ReplaceAll(trimmed, "  ", " ")
	}

	if isWindowsReservedName(trimmed) {
		trimmed = "_" + trimmed
	}

	return trimmed
}

// SanitizeFolderPath sanitizes a folder name by replacing invalid filesystem characters
func SanitizeFolderPath(s string) string {
	replacements := map[rune]string{
		'\\': "_",
		'/':  "_",
		':':  " -",
		'*':  "",
		'?':  "",
		'"':  "'",
		'<':  "(",
		'>':  ")",
		'|':  "-",
	}

	var result strings.Builder
	for _, r := range s {
		if replacement, exists := replacements[r]; exists {
			result.WriteString(replacement)
		} else if unicode.IsPrint(r) {
			result.WriteRune(r)
		}
	}

	sanitized := result.String()

	if strings.HasSuffix(sanitized, ".") || strings.HasSuffix(sanitized, " .") {
		sanitized = strings.TrimRight(sanitized, " .")
		sanitized += "~"
	} else {
		sanitized = strings.TrimRight(sanitized, " .")
	}

	if isWindowsReservedName(sanitized) {
		sanitized = "_" + sanitized
	}

	return sanitized
}

func isWindowsReservedName(name string) bool {
	if name == "" {
		return false
	}
	base := name
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}
