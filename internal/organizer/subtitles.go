package organizer

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
)

var (
	langNameByCode = map[string]string{
		"eng": "english",
		"en":  "english",
		"jpn": "japanese",
		"ja":  "japanese",
		"chi": "chinese",
		"zh":  "chinese",
		"kor": "korean",
		"ko":  "korean",
		"fre": "french",
		"fr":  "french",
		"ger": "german",
		"de":  "german",
		"spa": "spanish",
		"es":  "spanish",
		"ita": "italian",
		"it":  "italian",
		"por": "portuguese",
		"pt":  "portuguese",
		"rus": "russian",
		"ru":  "russian",
		"ara": "arabic",
		"ar":  "arabic",
	}

	langCodeByName = func() map[string]string {
		m := make(map[string]string, len(langNameByCode))
		for code, name := range langNameByCode {
			if len(code) == 3 {
				m[name] = code
			}
		}
		return m
	}()
)

type subtitleHandler struct {
	fs         afero.Fs
	extensions []string
}

func newSubtitleHandler(fs afero.Fs, subtitleExtensions []string) *subtitleHandler {
	return &subtitleHandler{
		fs:         fs,
		extensions: subtitleExtensions,
	}
}

type subtitleMatch struct {
	OriginalPath string
	NewPath      string
	Language     string
	Extension    string
}

func (sh *subtitleHandler) FindSubtitles(videoFile models.FileMatchInfo) []subtitleMatch {
	if len(sh.extensions) == 0 {
		return nil
	}

	videoDir := filepath.Dir(videoFile.Path)
	videoName := filepath.Base(videoFile.Path)
	videoNameWithoutExt := strings.TrimSuffix(videoName, videoFile.Extension)

	matches := make([]subtitleMatch, 0)

	files, err := afero.ReadDir(sh.fs, videoDir)
	if err != nil {
		logging.Errorf("Failed to read subtitle directory %s: %v", videoDir, err)
		return matches
	}

	for _, file := range files {
		if file.IsDir() {
			continue
		}

		subtitlePath := filepath.Join(videoDir, file.Name())
		subtitleName := file.Name()

		if !sh.isSubtitleFile(subtitleName) {
			continue
		}

		subtitleNameWithoutExt := strings.TrimSuffix(subtitleName, filepath.Ext(subtitleName))
		base := strings.ToLower(videoNameWithoutExt)
		cand := strings.ToLower(subtitleNameWithoutExt)

		isMatch := cand == base ||
			(strings.HasPrefix(cand, base) && len(cand) > len(base) &&
				strings.ContainsRune("._-", rune(cand[len(base)])))

		if !isMatch {
			continue
		}

		language := sh.extractLanguageCode(subtitleName, videoNameWithoutExt)

		matches = append(matches, subtitleMatch{
			OriginalPath: subtitlePath,
			Language:     language,
			Extension:    filepath.Ext(subtitleName),
		})
	}

	return matches
}

// SubtitleSourcePaths returns the configured subtitle candidates for a video.
func (o *Organizer) SubtitleSourcePaths(videoFile models.FileMatchInfo) []string {
	matches := o.selectedSubtitles(videoFile)
	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		paths = append(paths, match.OriginalPath)
	}
	return paths
}

func (o *Organizer) selectedSubtitles(videoFile models.FileMatchInfo) []subtitleMatch {
	if !o.config.MoveSubtitles {
		return nil
	}
	return o.subtitleHandler.FindSubtitles(videoFile)
}

func (sh *subtitleHandler) isSubtitleFile(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	for _, allowedExt := range sh.extensions {
		if ext == strings.ToLower(allowedExt) {
			return true
		}
	}
	return false
}

func (sh *subtitleHandler) extractLanguageCode(subtitleName, videoNameWithoutExt string) string {
	subtitleNameWithoutExt := strings.TrimSuffix(subtitleName, filepath.Ext(subtitleName))

	if len(subtitleNameWithoutExt) >= len(videoNameWithoutExt) &&
		strings.EqualFold(subtitleNameWithoutExt[:len(videoNameWithoutExt)], videoNameWithoutExt) {
		remaining := subtitleNameWithoutExt[len(videoNameWithoutExt):]

		remaining = strings.TrimLeft(remaining, "._-")

		remaining = strings.ToLower(remaining)

		if lang, exists := langNameByCode[remaining]; exists {
			return lang
		}

		for _, name := range langNameByCode {
			if remaining == name {
				return name
			}
		}

		if remaining != "" {
			return remaining
		}
	}

	return ""
}

func (sh *subtitleHandler) generateSubtitleFileName(videoNameWithoutExt, language, extension string) string {
	if language == "" {
		return videoNameWithoutExt + extension
	}

	code := language
	if langCode, exists := langCodeByName[strings.ToLower(language)]; exists {
		code = langCode
	}

	return fmt.Sprintf("%s.%s%s", videoNameWithoutExt, code, extension)
}
