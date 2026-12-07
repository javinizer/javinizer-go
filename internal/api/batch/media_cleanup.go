package batch

import (
	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/poster"
)

func cleanupJobTempPosters(fs afero.Fs, jobID string, tempDir string) {
	if err := poster.ValidateJobID(jobID); err != nil {
		logging.Warnf("[Job] Refusing to clean temp poster dir with invalid job ID: %v", err)
		return
	}
	if err := poster.CleanJobTempDir(fs, tempDir, jobID); err != nil {
		logging.Warnf("[Job %s] Failed to clean temp poster dir: %v", jobID, err)
	} else {
		logging.Debugf("[Job %s] Cleaned up temporary poster directory: %s", jobID, poster.TempPosterDir(tempDir, jobID))
	}
}
