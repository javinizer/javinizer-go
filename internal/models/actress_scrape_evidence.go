package models

type actressScrapeEvidence struct {
	source   string
	priority int
	info     ActressInfo
}

// SetScrapeEvidence records an aggregation-selected source actor before rename.
func (a *Actress) SetScrapeEvidence(source string, info ActressInfo, priority int) {
	a.scrapeEvidence = actressScrapeEvidence{source: source, info: info, priority: priority}
}

// ScrapeEvidence returns the selected raw record, if this actress came directly from aggregation.
func (a Actress) ScrapeEvidence() (string, ActressInfo, int) {
	return a.scrapeEvidence.source, a.scrapeEvidence.info, a.scrapeEvidence.priority
}
