package workflow

import (
	"context"
	"sync"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

// OrganizeOptions controls the file organization step within Apply.
type OrganizeOptions struct {
	videoReviewScope              string
	videoReviewTarget             string
	VideoCollisionSelectedSources map[string]bool
	VideoCollisionPolicy          videocollision.Policy
	VideoCollisionDecisions       map[string]videocollision.Decision
	VideoCollisionScope           string
	VideoCollisionGeneration      uint64
	Skip                          bool
	MoveFiles                     bool
	LinkMode                      organizer.LinkMode
	ForceUpdate                   bool
	ForceRenameFile               bool
	DuplicateTracker              *organizer.DuplicateTracker
}

// MergeOptions controls the NFO merge step within Apply.
type MergeOptions struct {
	ForceOverwrite bool
	PreserveNFO    bool
	ScalarStrategy nfo.MergeStrategy
	ArrayStrategy  bool
}

// ApplyCmd is the command struct that crosses the Apply seam.
type ApplyCmd struct {
	Movie                  *models.Movie
	PublicationFence       database.ApplyPublicationFencer
	PersistedMovie         bool
	Match                  models.FileMatchInfo
	DestPath               string
	DryRun                 bool
	Organize               OrganizeOptions
	Merge                  MergeOptions
	Download               bool
	GenerateNFO            bool
	DisplayTitleSrc        *models.Movie
	DownloadExtrafanart    *bool
	OverwriteExistingMedia bool
	Dedup                  *sync.Map
	DedupOwnerKey          string
	DedupLogicalKey        string
	ArtifactCoordinator    *SharedArtifactCoordinator
	ArtifactOwnerKey       string
	OperationMode          operationmode.OperationMode
}

type stepCompletion struct {
	Organized      bool
	Merged         bool
	DisplayTitle   bool
	Downloaded     bool
	NFOGenerated   bool
	PosterVerified bool
}

// ApplyResult is everything the caller gets back from the Apply seam.
type ApplyResult struct {
	RecoveryWarning string

	VideoOutcome         string
	PublicationPending   bool                        `json:"-"`
	PublicationFinalized bool                        `json:"-"`
	PublicationRecovery  *models.PublicationRecovery `json:"-"`

	OrganizeResult *organizer.OrganizeResult
	Movie          *models.Movie
	DownloadPaths  []string
	NFOPath        string
	FoundNFOPath   string
	Merged         bool
	OperationID    string
	Steps          stepCompletion

	FailedStep     string
	PrePublication bool
}

// PreviewCmd is the command struct that crosses the Preview seam (ADR-0004).
type PreviewCmd struct {
	VideoCollisionSelectedSources map[string]bool
	VideoCollisionScope           string
	VideoCollisionGeneration      uint64
	Movie                         *models.Movie
	FileResults                   []models.FileMatchInfo
	Destination                   string
	OperationMode                 operationmode.OperationMode
	SkipNFO                       bool
	SkipDownload                  bool
	ForceNFO                      bool
	ForceRenameFile               bool
}

// PreviewResult is the domain result from the Preview seam (ADR-0004).
type PreviewResult struct {
	VideoCollisions []videocollision.Collision
	FolderName      string
	FileName        string
	SubfolderPath   string
	FullPath        string
	VideoFiles      []string
	NFOPath         string
	NFOPaths        []string
	PosterPath      string
	FanartPath      string
	ExtrafanartPath string
	Screenshots     []string
	TrailerPath     string
	SourcePath      string
	OperationMode   operationmode.OperationMode
}

// DuplicatePrimingPlanner is the OPTIONAL workflow capability the apply phase discovers by type assertion to pre-assign deterministic intra-batch duplicate owners (#240 finding A): for each sorted batch item the phase calls PlanDuplicatePriming exactly once BEFORE worker fan-out and primes the run's duplicate tracker with the returned claims in that sorted order.
type DuplicatePrimingPlanner interface {
	PlanDuplicatePriming(ctx context.Context, cmd ApplyCmd) (organizer.DuplicatePriming, error)
}

// WorkflowInterface exposes the high-level scrape, apply, preview, compare, and scan workflows.
type WorkflowInterface interface {
	Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *OrchestrationMeta, error)
	Apply(ctx context.Context, cmd ApplyCmd) (*ApplyResult, error)
	Preview(ctx context.Context, cmd PreviewCmd) (*PreviewResult, error)
	Compare(ctx context.Context, cmd CompareCmd) (*CompareResult, error)
	ScanAndMatch(ctx context.Context, cmd ScanAndMatchCmd) (*ScanAndMatchResult, error)
}

// CompareCmd is the command struct that crosses the Compare seam.
type CompareCmd struct {
	MovieID          string
	NFOPath          string
	ScalarStrategy   nfo.MergeStrategy
	ArrayStrategy    bool
	SelectedScrapers []string
}

// FieldDifference represents a difference between NFO and scraped data for a single field.
type FieldDifference struct {
	Field        string
	NFOValue     any
	ScrapedValue any
	MergedValue  any
}

// CompareResult is everything the caller gets back from the Compare seam.
type CompareResult struct {
	Movie       *models.Movie
	NFOData     *models.Movie
	ScrapedData *models.Movie
	MergeStats  *nfo.MergeStats
	Differences []FieldDifference
	NFOExists   bool
	NFOPath     string
}

// ScanAndMatchCmd is the command struct that crosses the ScanAndMatch seam.
type ScanAndMatchCmd struct {
	Directory      string
	Recursive      bool
	Filter         string
	MaxFiles       int
	TimeoutSeconds int
}

// ScanAndMatchResult is everything the caller gets back from the ScanAndMatch seam.
type ScanAndMatchResult struct {
	Files        []models.FileMatchInfo
	Skipped      int
	SkippedPaths []string
	TimedOut     bool
}
