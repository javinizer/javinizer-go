package batch

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
)

type inputKey struct {
	movieID string
	input   string
}

type manualInputResult struct {
	overrides map[string]string
	allFiles  []string
}

func resolveManualInputOverride(
	submittedFiles []string,
	manualInputs map[string]string,
	fileMatchInfo map[string]models.FileMatchInfo,
	allFiles []string,
) manualInputResult {
	if len(manualInputs) == 0 {
		return manualInputResult{overrides: manualInputs, allFiles: allFiles}
	}

	submitted := make(map[string]bool, len(submittedFiles))
	for _, f := range submittedFiles {
		submitted[f] = true
	}

	movieInput := make(map[string]string)
	movieInputs := make(map[string]map[string]bool)
	inputCounts := make(map[inputKey]int)
	for path, input := range manualInputs {
		if !submitted[path] {
			continue
		}
		fmi, ok := fileMatchInfo[path]
		if !ok || fmi.MovieID == "" {
			continue
		}
		trimmed := strings.TrimSpace(input)
		if movieInputs[fmi.MovieID] == nil {
			movieInputs[fmi.MovieID] = make(map[string]bool)
		}
		movieInputs[fmi.MovieID][trimmed] = true
		if existing, ok := movieInput[fmi.MovieID]; !ok || input < existing {
			movieInput[fmi.MovieID] = input
		}
		inputCounts[inputKey{fmi.MovieID, trimmed}]++
	}

	result := make(map[string]string, len(manualInputs))
	for k, v := range manualInputs {
		result[k] = v
	}

	filteredFiles := make([]string, 0, len(allFiles))
	for _, path := range allFiles {
		if submitted[path] {
			filteredFiles = append(filteredFiles, path)
			continue
		}
		if _, has := result[path]; has {
			filteredFiles = append(filteredFiles, path)
			continue
		}
		fmi, ok := fileMatchInfo[path]
		if !ok || fmi.MovieID == "" {
			filteredFiles = append(filteredFiles, path)
			continue
		}
		if inputs := movieInputs[fmi.MovieID]; len(inputs) > 1 {
			continue
		}
		filteredFiles = append(filteredFiles, path)
		if input, ok := movieInput[fmi.MovieID]; ok {
			result[path] = input
		}
	}

	for path, input := range result {
		trimmed := strings.TrimSpace(input)
		if trimmed == "" {
			continue
		}
		fmi, ok := fileMatchInfo[path]
		if !ok {
			continue
		}
		redacted := scrape.RedactURLQuery(trimmed)
		count := inputCounts[inputKey{fmi.MovieID, trimmed}]
		isSplit := count <= 1 && len(movieInputs[fmi.MovieID]) > 1
		fmi.MovieID = redacted
		if isSplit {
			fmi.IsMultiPart = false
			fmi.PartNumber = 0
			fmi.PartSuffix = ""
		}
		fileMatchInfo[path] = fmi
	}

	return manualInputResult{
		overrides: result,
		allFiles:  filteredFiles,
	}
}
