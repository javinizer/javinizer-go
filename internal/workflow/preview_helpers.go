package workflow

import (
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func generateNFOPaths(movie *models.Movie, fileResults []models.FileMatchInfo, nfoNameCfg nfo.NFONameConfig, perFile bool, nfoEnabled bool, engine template.EngineInterface, folderPath string) (string, []string) {
	if !nfoEnabled {
		return "", nil
	}
	isMultiPart := false
	for _, result := range fileResults {
		if result.IsMultiPart {
			isMultiPart = true
			break
		}
	}
	resolve := func(multiPart bool, suffix string) string {
		nfCfg := nfoNameCfg
		nfCfg.IsMultiPart, nfCfg.PartSuffix = multiPart, suffix
		return organizer.JoinPath(folderPath, nfo.ResolveNFOFilename(engine, movie, nfCfg))
	}
	if perFile && isMultiPart {
		nfoPaths := make([]string, 0, len(fileResults))
		for _, result := range fileResults {
			if result.Path != "" {
				nfoPaths = append(nfoPaths, resolve(result.IsMultiPart, result.PartSuffix))
			}
		}
		var nfoPath string
		if len(nfoPaths) > 0 {
			nfoPath = nfoPaths[0]
		}
		return nfoPath, nfoPaths
	}
	return resolve(isMultiPart, ""), nil
}

func validatePathLengths(logger logging.Logger, maxPathLength int, templateEngine template.EngineInterface, videoFiles []string, nfoPath string, nfoPaths []string, posterPath string, fanartPath string, extrafanartPath string, screenshots []string) {
	if maxPathLength <= 0 {
		return
	}
	warn := func(kind, path string) {
		if err := templateEngine.ValidatePathLength(path, maxPathLength); err != nil {
			logger.Warnf("Preview: %s path exceeds max length: %s (length: %d, max: %d)", kind, path, len(path), maxPathLength)
		}
	}
	for _, videoPath := range videoFiles {
		warn("video", videoPath)
	}
	if nfoPath != "" {
		warn("NFO", nfoPath)
	}
	for _, nfoFilePath := range nfoPaths {
		warn("NFO", nfoFilePath)
	}
	warn("poster", posterPath)
	warn("fanart", fanartPath)
	for _, screenshot := range screenshots {
		warn("screenshot", organizer.JoinPath(extrafanartPath, screenshot))
	}
}
