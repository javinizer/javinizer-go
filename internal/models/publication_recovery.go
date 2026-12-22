package models

// PublicationRecovery is the authoritative result of an attempted staged rollback.
type PublicationRecovery struct {
	Managed    []string
	Deletes    []DeleteEntry
	Moves      []FileMove
	Unresolved bool
}
