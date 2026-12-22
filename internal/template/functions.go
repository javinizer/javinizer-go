package template

import (
	"strings"
	"unicode"
)

var (
	filenameReplacements = map[rune]string{'/': "-", '\\': "-", ':': " -", '*': "", '?': "", '"': "'", '<': "(", '>': ")", '|': "-"}
	folderReplacements   = map[rune]string{'/': "_", '\\': "_", ':': " -", '*': "", '?': "", '"': "'", '<': "(", '>': ")", '|': "-"}
	windowsReservedNames = map[string]bool{
		"CON": true, "PRN": true, "AUX": true, "NUL": true,
		"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
		"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	}
)

func replaceInvalidPathRunes(s string, replacements map[rune]string) string {
	var result strings.Builder
	for _, r := range s {
		if replacement, exists := replacements[r]; exists {
			result.WriteString(replacement)
		} else if unicode.IsPrint(r) {
			result.WriteRune(r)
		}
	}
	return result.String()
}

func prefixReservedName(name string) string {
	if isWindowsReservedName(name) {
		return "_" + name
	}
	return name
}

// SanitizeFilename removes or replaces characters that are invalid in filenames
func SanitizeFilename(s string) string {
	trimmed := strings.Trim(replaceInvalidPathRunes(s, filenameReplacements), " .")
	for strings.Contains(trimmed, "  ") {
		trimmed = strings.ReplaceAll(trimmed, "  ", " ")
	}
	return prefixReservedName(trimmed)
}

// SanitizeFolderPath sanitizes a folder name by replacing invalid filesystem characters
func SanitizeFolderPath(s string) string {
	sanitized := replaceInvalidPathRunes(s, folderReplacements)
	if strings.HasSuffix(sanitized, ".") || strings.HasSuffix(sanitized, " .") {
		sanitized = strings.TrimRight(sanitized, " .") + "~"
	} else {
		sanitized = strings.TrimRight(sanitized, " .")
	}
	return prefixReservedName(sanitized)
}

func isWindowsReservedName(name string) bool {
	if name == "" {
		return false
	}
	base, _, _ := strings.Cut(name, ".")
	return windowsReservedNames[strings.ToUpper(strings.TrimRight(base, " "))]
}
