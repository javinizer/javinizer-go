package worker

// JobPhase names the phase that owns a Running job's lifecycle (POSTER-WRITE-HARDENING D16).
type JobPhase string

// The two lifecycle-owning phases a Running job can be in (D16 persisted tags).
const (
	JobPhaseScrape JobPhase = "scrape"
	JobPhaseApply  JobPhase = "apply"
)
