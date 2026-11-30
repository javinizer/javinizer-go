package scrape

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	maxInputFileBytes int64 = 10 << 20
	statInputFile           = os.Stat
	openInputFile           = func(path string) (io.ReadCloser, error) { return os.Open(path) }
)

func resolveScrapeIDs(args []string) ([]string, error) {
	if len(args) == 1 && args[0] == "" {
		return []string{""}, nil
	}

	var ids []string
	seen := make(map[string]struct{})
	appendToken := func(token string) {
		key := token
		if !isURLInput(token) {
			key = strings.ToUpper(token)
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		ids = append(ids, token)
	}

	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		if trimmed == "" {
			continue
		}

		if strings.ContainsAny(trimmed, "\r\n") || isURLInput(trimmed) {
			for _, id := range parseInlineIDs(trimmed) {
				appendToken(id)
			}
			continue
		}

		info, err := statInputFile(trimmed)
		if err == nil {
			if info.IsDir() {
				return nil, fmt.Errorf("input path %q is a directory, expected a movie ID or file", trimmed)
			}
			fileIDs, readErr := readIDsFromFile(trimmed)
			if readErr != nil {
				return nil, readErr
			}
			for _, id := range fileIDs {
				appendToken(id)
			}
			continue
		}

		if !strings.Contains(trimmed, ",") {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("failed to inspect input path %q: %w", trimmed, err)
			}
			if looksLikeFilePath(trimmed) {
				return nil, fmt.Errorf("failed to read input file %q: %w", trimmed, err)
			}
		}

		for _, id := range parseInlineIDs(trimmed) {
			appendToken(id)
		}
	}

	if len(ids) == 0 {
		return nil, fmt.Errorf("no movie IDs found in input")
	}
	return ids, nil
}

func isURLInput(arg string) bool {
	lower := strings.ToLower(arg)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func looksLikeFilePath(arg string) bool {
	if strings.ContainsAny(arg, `/\`) {
		return true
	}
	switch strings.ToLower(filepath.Ext(arg)) {
	case ".txt", ".csv", ".list":
		return true
	default:
		return false
	}
}

func readIDsFromFile(path string) ([]string, error) {
	f, err := openInputFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read input file %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxInputFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read input file %q: %w", path, err)
	}
	if int64(len(data)) > maxInputFileBytes {
		return nil, fmt.Errorf("input file %q exceeds maximum size of %d bytes", path, maxInputFileBytes)
	}
	content := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	return parseIDLines(content), nil
}

func parseIDLines(content string) []string {
	var ids []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, part := range strings.Split(line, ",") {
			token := strings.TrimSpace(part)
			if token == "" {
				continue
			}
			if isURLInput(token) {
				if idx := findURLCommentStart(token); idx >= 0 {
					ids = append(ids, strings.TrimSpace(token[:idx]))
					break
				}
				ids = append(ids, token)
				continue
			}
			if idx := strings.Index(token, "#"); idx >= 0 {
				if before := strings.TrimSpace(token[:idx]); before != "" {
					ids = append(ids, before)
				}
				break
			}
			ids = append(ids, token)
		}
	}
	return ids
}

func findURLCommentStart(token string) int {
	for i := 1; i < len(token); i++ {
		if token[i] == '#' && (token[i-1] == ' ' || token[i-1] == '\t') {
			return i
		}
	}
	return -1
}

func parseInlineIDs(raw string) []string {
	var ids []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, part := range strings.Split(line, ",") {
			if token := strings.TrimSpace(part); token != "" {
				ids = append(ids, token)
			}
		}
	}
	return ids
}
