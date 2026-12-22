package nfo

import (
	"path/filepath"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

const nfoExtension = ".nfo"

// ResolveNFOPath builds the expected NFO file path and a list of legacy paths to check for backward compatibility.
func ResolveNFOPath(baseDir string, movie *models.Movie, cfg NFONameConfig, videoFilePath string, engine template.EngineInterface) (nfoPath string, legacyPaths []string) {
	nfoFilename := ResolveNFOFilename(engine, movie, cfg)
	nfoPath = filepath.Join(baseDir, nfoFilename)

	if nfoFilename != movie.ID+".nfo" {
		legacyPaths = append(legacyPaths, filepath.Join(baseDir, movie.ID+".nfo"))
	}

	if cfg.PerFile && cfg.IsMultiPart && videoFilePath != "" {
		videoName := strings.TrimSuffix(filepath.Base(videoFilePath), filepath.Ext(videoFilePath))
		videoNFO := filepath.Join(baseDir, videoName+".nfo")
		if videoNFO != nfoPath {
			legacyPaths = append(legacyPaths, videoNFO)
		}
	}

	return nfoPath, legacyPaths
}

func findNFOFile(fs afero.Fs, baseDir string, movie *models.Movie, cfg NFONameConfig, videoFilePath string, engine template.EngineInterface) string {
	nfoPath, legacyPaths := ResolveNFOPath(baseDir, movie, cfg, videoFilePath, engine)

	if _, err := fs.Stat(nfoPath); err == nil {
		return nfoPath
	}

	for _, legacyPath := range legacyPaths {
		if _, err := fs.Stat(legacyPath); err == nil {
			return legacyPath
		}
	}

	if videoFilePath != "" {
		videoName := strings.TrimSuffix(filepath.Base(videoFilePath), filepath.Ext(videoFilePath))
		sidecarNFO := filepath.Join(baseDir, videoName+nfoExtension)
		if sidecarNFO != nfoPath {
			if _, err := fs.Stat(sidecarNFO); err == nil {
				return sidecarNFO
			}
		}
	}

	return ""
}
