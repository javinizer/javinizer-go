package core

import (
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/history"

	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/spf13/afero"
)

// ScraperLister is the narrow interface the API layer requires from the scraper registry.
type ScraperLister = scraperutil.ScraperListerInterface

// APIDeps holds the dependency graph for the API layer.
type APIDeps struct {
	CoreDeps *commandutil.CoreDeps

	ConfigFile   string
	Repos        database.Repositories
	EventEmitter eventlog.EventEmitter
	Reverter     history.BatchReverter
	JobStore     worker.JobStoreInterface
	Auth         commandutil.AuthProvider
	TokenStore   TokenStoreInterface
	Fs           afero.Fs
}

// GetFs returns the filesystem used by API dependencies.
func (d *APIDeps) GetFs() afero.Fs {
	if d.Fs == nil {
		return afero.NewOsFs()
	}
	return d.Fs
}

// GetScraperLister returns the narrow ScraperLister interface for the current scraper registry.
func (d *APIDeps) GetScraperLister() ScraperLister {
	return d.CoreDeps.GetRegistry()
}

// GetBatchFileOpRepo returns the batch file operation repository for counting operations.
func (d *APIDeps) GetBatchFileOpRepo() database.BatchFileOperationRepositoryInterface {
	return d.Repos.BatchFileOpRepo
}

// GetJobRepo returns the job repository for persisted-job queries (list, lookup, upsert).
func (d *APIDeps) GetJobRepo() database.JobRepositoryInterface {
	return d.Repos.JobRepo
}

// GetJobStore returns the in-memory batch job store.
func (d *APIDeps) GetJobStore() worker.JobStoreInterface {
	return d.JobStore
}
