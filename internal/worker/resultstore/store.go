package resultstore

import (
	"github.com/javinizer/javinizer-go/internal/models"
)

// FileLookupResult holds the output of looking up a movie ID in job results.
type FileLookupResult struct {
	FilePath         string
	OldMovieID       string
	CapturedRevision uint64
}

// Store is the single seam for batch job result state.
type Store interface {
	UpdateFileResult(filePath string, result *MovieResult)
	UpsertFileResultWithProvenance(filePath string, result *MovieResult, prov *ProvenanceData)
	SetProvenance(filePath string, prov *ProvenanceData)
	MarkPersistedMovie(filePath, resultID string, revision uint64)
	AtomicUpdateFileResult(filePath string, updateFn func(*MovieResult) (*MovieResult, error)) error
	AtomicUpdateFileResultWithProvenance(filePath string, updateFn func(*MovieResult, *ProvenanceData) (*MovieResult, *ProvenanceData, error)) error
	AtomicUpdateFileResultWithProvenanceAfter(filePath string, transaction func(prepare func() error) error, updateFn func(*MovieResult, *ProvenanceData) (*MovieResult, *ProvenanceData, error)) error
	UpdateMovie(filePath string, movie *models.Movie) error
	MarkExcluded(filePath string)

	IsGone() bool
	GetFileMatchInfo(filePath string) (models.FileMatchInfo, bool)
	GetCurrentMovieID(filePath string) string
	CommitResult(filePath string, result *MovieResult, expectedRevision uint64) error
	CommitResultAndProvenance(filePath string, result *MovieResult, expectedRevision uint64, prov *ProvenanceData) error
	CommitFamilyAndProvenance(filePath string, result *MovieResult, expectedRevision uint64, siblings map[string]uint64, prov *ProvenanceData, beforeCommit func()) error
	OtherResultUsesMovieID(excludePath string, movieID string) bool
	GetMovieResult(filePath string) (*MovieResult, error)
	CloneFileMatchInfo() map[string]models.FileMatchInfo
	SnapshotData() ResultSnapshot
	IsAllExcluded() bool

	FindFileForMovieID(movieID string) (*FileLookupResult, error)
	GetRevision(filePath string) uint64

	FindFilePathsForMovieID(movieID string) []string
	FindMovieResultForMovieID(movieID string) (*MovieResult, error)
	GetMovieResultsForMovieID(movieID string) []*MovieResult
	GetFileMatchInfosForMovieID(movieID string) []models.FileMatchInfo
	GetFileResultByResultID(resultID string) (*MovieResult, string, bool)
	GetProvenance(filePath string) *ProvenanceData

	GetResults() []MovieResult
	GetFiles() []string
	CloneResults() map[string]*MovieResult
	SnapshotForStatus() (ResultSnapshot, ProgressSnapshot)
	ProgressSnapshot() ProgressSnapshot
	SetFileMatchInfo(path string, info models.FileMatchInfo)
	SetFileMatchInfoMap(info map[string]models.FileMatchInfo)
	SetFileResultRevision(filePath string, revision uint64) error

	SetGoneChecker(fn func() bool)
	ForceCompleteProgress()
	ReplaceResultRaw(filePath string, result *MovieResult)
	RawResults() map[string]*MovieResult
	RebuildIndexes()
	RecalculateProgress()
	LoadResultsRaw(results map[string]*MovieResult, fileMatchInfo map[string]models.FileMatchInfo)
}

var _ Store = (*ResultTracker)(nil)
