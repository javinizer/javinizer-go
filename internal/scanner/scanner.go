package scanner

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/models"
)

const (
	// MaxSkippedFiles is the maximum number of skipped file paths to store to prevent unbounded memory growth when scanning directories with millions of non-video files
	MaxSkippedFiles = 1000
)

// Scanner finds video files based on configuration
type Scanner struct {
	fs     afero.Fs
	config *Config
	extSet map[string]struct{}
}

// NewScanner returns a Scanner that selects files matching the configured extensions and exclude patterns.
func NewScanner(fs afero.Fs, cfg *Config) *Scanner {
	extSet := make(map[string]struct{}, len(cfg.Extensions))
	for _, ext := range cfg.Extensions {
		extSet[strings.ToLower(ext)] = struct{}{}
	}
	return &Scanner{
		fs:     fs,
		config: cfg,
		extSet: extSet,
	}
}

func (s *Scanner) lstatInfo(path string) (os.FileInfo, error) {
	if lstater, ok := s.fs.(afero.Lstater); ok {
		info, _, err := lstater.LstatIfPossible(path)
		return info, err
	}
	return s.fs.Stat(path)
}

func trackSkipped(result *ScanResult, path string) {
	result.SkippedCount++
	if len(result.Skipped) < MaxSkippedFiles {
		result.Skipped = append(result.Skipped, path)
	}
}

// ScanResult contains the results of a directory scan
type ScanResult struct {
	Files        []models.FileMatchInfo
	Skipped      []string
	SkippedCount int
	Errors       []error
	LimitReached bool
	TimedOut     bool
	TotalScanned int
}

// Scan recursively scans a directory for video files (no limits)
func (s *Scanner) Scan(rootPath string) (*ScanResult, error) {
	return s.ScanWithLimits(context.Background(), rootPath, 0)
}

// ScanWithLimits recursively scans a directory for video files with timeout and file count limits
func (s *Scanner) ScanWithLimits(ctx context.Context, rootPath string, maxFiles int) (*ScanResult, error) {
	return s.ScanWithFilter(ctx, rootPath, maxFiles, "")
}

// ScanWithFilter recursively scans a directory for video files with timeout, file count limits, and optional name filter
func (s *Scanner) ScanWithFilter(ctx context.Context, rootPath string, maxFiles int, filter string) (*ScanResult, error) {
	result := &ScanResult{
		Files:   make([]models.FileMatchInfo, 0),
		Skipped: make([]string, 0),
		Errors:  make([]error, 0),
	}

	absPath, err := filepath.Abs(rootPath)
	if err != nil {
		return nil, err
	}

	if _, err := s.fs.Stat(absPath); err != nil {
		return nil, err
	}

	rootInfo, err := s.lstatInfo(absPath)
	if err != nil {
		return nil, err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		trackSkipped(result, absPath)
		return result, nil
	}

	filterLower := strings.ToLower(filter)

	select {
	case <-ctx.Done():
		result.TimedOut = true
		return result, nil
	default:
	}

	fileCount := 0
	_ = s.walkDirEntry(absPath, rootInfo, func(path string, info os.FileInfo, err error) error {
		fileCount++
		if fileCount%100 == 0 {
			select {
			case <-ctx.Done():
				result.TimedOut = true
				return filepath.SkipAll
			default:
			}
		}

		if err != nil {
			result.Errors = append(result.Errors, err)
			return nil
		}

		if info.Mode()&os.ModeSymlink != 0 {
			trackSkipped(result, path)
			return nil
		}

		if info.IsDir() {
			return nil
		}

		if filterLower != "" {
			fileName := strings.ToLower(info.Name())
			if !strings.Contains(fileName, filterLower) {
				result.SkippedCount++
				return nil
			}
		}

		result.TotalScanned++

		if s.shouldIncludeFile(path, fs.FileInfoToDirEntry(info)) {
			fmi := models.FileMatchInfo{
				Path:      path,
				Name:      info.Name(),
				Extension: filepath.Ext(path),
				Size:      info.Size(),
				ModTime:   info.ModTime(),
			}

			result.Files = append(result.Files, fmi)

			if maxFiles > 0 && len(result.Files) >= maxFiles {
				result.LimitReached = true
				return filepath.SkipAll
			}
		} else {
			trackSkipped(result, path)
		}

		return nil
	})

	return result, nil
}

func (s *Scanner) walkDirEntry(path string, info os.FileInfo, fn func(path string, info os.FileInfo, err error) error) error {
	if err := fn(path, info, nil); err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	entries, err := afero.ReadDir(s.fs, path)
	if err != nil {
		return fn(path, info, err)
	}
	for _, entry := range entries {
		childPath := filepath.Join(path, entry.Name())
		childInfo, lstatErr := s.lstatInfo(childPath)
		if lstatErr != nil {
			_ = fn(childPath, nil, lstatErr)
			continue
		}
		if err := s.walkDirEntry(childPath, childInfo, fn); err != nil {
			return err
		}
	}
	return nil
}

// ScanSingle scans a single file or directory (non-recursive)
func (s *Scanner) ScanSingle(path string) (*ScanResult, error) {
	result := &ScanResult{
		Files:   make([]models.FileMatchInfo, 0),
		Skipped: make([]string, 0),
		Errors:  make([]error, 0),
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}

	lstatInfo, err := s.lstatInfo(absPath)
	if err != nil {
		return nil, err
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		trackSkipped(result, absPath)
		return result, nil
	}

	info, err := s.fs.Stat(absPath)
	if err != nil {
		return nil, err
	}

	if info.IsDir() {
		entries, err := afero.ReadDir(s.fs, absPath)
		if err != nil {
			return nil, err
		}

		for _, entry := range entries {
			fullPath := filepath.Join(absPath, entry.Name())

			entryInfo, err := s.lstatInfo(fullPath)
			if err != nil {
				result.Errors = append(result.Errors, err)
				continue
			}

			if entryInfo.IsDir() {
				continue
			}

			if entryInfo.Mode()&os.ModeSymlink != 0 {
				trackSkipped(result, fullPath)
				continue
			}

			if s.shouldIncludeFile(fullPath, nil) {
				fmi := models.FileMatchInfo{
					Path:      fullPath,
					Name:      entryInfo.Name(),
					Extension: filepath.Ext(fullPath),
					Size:      entryInfo.Size(),
					ModTime:   entryInfo.ModTime(),
				}

				result.Files = append(result.Files, fmi)
			} else {
				trackSkipped(result, fullPath)
			}
		}
	} else {
		if s.shouldIncludeFile(absPath, nil) {
			fmi := models.FileMatchInfo{
				Path:      absPath,
				Name:      info.Name(),
				Extension: filepath.Ext(absPath),
				Size:      info.Size(),
				ModTime:   info.ModTime(),
			}

			result.Files = append(result.Files, fmi)
		} else {
			trackSkipped(result, absPath)
		}
	}

	return result, nil
}

// ScanSingleFromHandle scans an open directory handle (non-recursive, TOCTOU-safe).
func (s *Scanner) ScanSingleFromHandle(dir *os.File, canonicalPath string) (*ScanResult, error) {
	result := &ScanResult{
		Files:   make([]models.FileMatchInfo, 0),
		Skipped: make([]string, 0),
		Errors:  make([]error, 0),
	}

	if dir == nil {
		return nil, errors.New("ScanSingleFromHandle: nil directory handle")
	}

	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		fullPath := filepath.Join(canonicalPath, entry.Name())

		info, err := entry.Info()
		if err != nil {
			result.Errors = append(result.Errors, err)
			continue
		}

		if info.IsDir() {
			continue
		}

		if info.Mode()&os.ModeSymlink != 0 {
			trackSkipped(result, fullPath)
			continue
		}

		if s.shouldIncludeFile(fullPath, entry) {
			fmi := models.FileMatchInfo{
				Path:      fullPath,
				Name:      info.Name(),
				Extension: filepath.Ext(fullPath),
				Size:      info.Size(),
				ModTime:   info.ModTime(),
			}
			result.Files = append(result.Files, fmi)
		} else {
			trackSkipped(result, fullPath)
		}
	}

	return result, nil
}

func (s *Scanner) shouldIncludeFile(path string, entry os.DirEntry) bool {
	ext := strings.ToLower(filepath.Ext(path))
	_, hasValidExt := s.extSet[ext]
	if !hasValidExt {
		return false
	}

	basename := filepath.Base(path)
	for _, pattern := range s.config.ExcludePatterns {
		matched, err := filepath.Match(pattern, basename)
		if err == nil && matched {
			return false
		}
	}

	if s.config.MinSizeMB > 0 {
		var size int64
		if entry != nil {
			info, err := entry.Info()
			if err == nil {
				size = info.Size()
			}
		} else {
			info, err := s.fs.Stat(path)
			if err == nil {
				size = info.Size()
			}
		}

		minBytes := int64(s.config.MinSizeMB) * 1024 * 1024
		if size < minBytes {
			return false
		}
	}

	return true
}

// Filter filters a list of files based on configuration
func (s *Scanner) Filter(files []string) []models.FileMatchInfo {
	result := make([]models.FileMatchInfo, 0)

	for _, path := range files {
		info, err := s.lstatInfo(path)
		if err != nil {
			continue
		}
		if info.IsDir() {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}

		if !s.shouldIncludeFile(path, nil) {
			continue
		}

		fmi := models.FileMatchInfo{
			Path:      path,
			Name:      info.Name(),
			Extension: filepath.Ext(path),
			Size:      info.Size(),
			ModTime:   info.ModTime(),
		}

		result = append(result, fmi)
	}

	return result
}
