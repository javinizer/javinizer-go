package models

import (
	"strings"
	"time"
)

const (
	// CreditOriginScrape implements the credit identity lifecycle contract.
	CreditOriginScrape CreditOrigin = "scrape"
	// CreditOriginUser implements the credit identity lifecycle contract.
	CreditOriginUser CreditOrigin = "user"
)

// CreditOrigin implements the credit identity lifecycle contract.
type CreditOrigin string

// Credit fields identify the conflicting attribution.
const (
	CreditFieldCreditedName = "credited_name"
	// CreditFieldReportedThumb implements the credit identity lifecycle contract.
	CreditFieldReportedThumb = "reported_thumb_url"
	CreditFieldIdentityLink  = "identity_link"
)

const (
	// CollisionStatusOpen implements the credit identity lifecycle contract.
	CollisionStatusOpen = "open"
	// CollisionStatusResolved implements the credit identity lifecycle contract.
	CollisionStatusResolved = "resolved"
)

// Collision resolutions record how a conflict was settled.
const (
	CollisionResolutionKeepIdentity = "keep_identity"
	// CollisionResolutionAdoptCanonical implements the credit identity lifecycle contract.
	CollisionResolutionAdoptCanonical = "adopt_canonical"
	CollisionResolutionAdoptAlias     = "adopt_alias"
	CollisionResolutionReassign       = "reassign"
	CollisionResolutionAutoKeep       = "auto_keep"
	CollisionResolutionAutoAlias      = "auto_alias"
	CollisionResolutionByRemoval      = "resolved_by_removal"
	CollisionResolutionBySuppression  = "resolved_by_suppression"
)

// MovieCredit implements the credit identity lifecycle contract.
type MovieCredit struct {
	ID                    uint      `json:"id" gorm:"primaryKey"`
	MovieContentID        string    `json:"movie_content_id" gorm:"not null;uniqueIndex:idx_movie_credits_pair;index"`
	ActressID             uint      `json:"actress_id" gorm:"not null;uniqueIndex:idx_movie_credits_pair;index"`
	CreditedName          string    `json:"credited_name"`
	CreditedJapaneseName  string    `json:"credited_japanese_name"`
	ReportedThumbURL      string    `json:"reported_thumb_url"`
	Source                string    `json:"source"`
	Origin                string    `json:"origin"`
	OrderIndex            int       `json:"order_index"`
	ManualOrder           *int      `json:"manual_order,omitempty"`
	OrderPinned           bool      `json:"order_pinned"`
	OverrideName          string    `json:"override_name"`
	UserOverride          bool      `json:"user_override"`
	Suppressed            bool      `json:"suppressed"`
	LegacyInferred        bool      `json:"legacy_inferred"`
	DisplayForceCanonical bool      `json:"display_force_canonical"`
	Actress               *Actress  `json:"actress,omitempty" gorm:"foreignKey:ActressID"`
	Scraped               Actress   `json:"-" gorm:"-"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// TableName returns the credit table name.
func (MovieCredit) TableName() string {
	return "movie_credits"
}

// RenderVisible reports whether the credit contributes names to rendered
// output (display titles, folder/file names, NFO actors). A credit renders
// unless it is suppressed, has no resolved actress, or its actress is both
// unverified and ambiguity-quarantined.
func (c *MovieCredit) RenderVisible() bool {
	if c == nil || c.Suppressed || c.Actress == nil {
		return false
	}
	return c.Actress.Verified || !c.Actress.AmbiguityQuarantined
}

// EffectiveOrigin defaults unspecified origins to scrape ownership.
func (c *MovieCredit) EffectiveOrigin() string {
	if c.Origin == string(CreditOriginUser) {
		return string(CreditOriginUser)
	}
	return string(CreditOriginScrape)
}

// IsScrapeOwned reports whether scraping may manage this credit.
func (c *MovieCredit) IsScrapeOwned() bool {
	return c.Origin != string(CreditOriginUser) && !c.UserOverride && !c.Suppressed
}

// RenderName selects an override, credited name, or canonical name according to display settings.
func (c MovieCredit) RenderName(useCredited bool, canonical string) string {
	name, _ := c.RenderNameWithSelection(useCredited, canonical)
	return name
}

// RenderNameWithSelection reports whether the result came from a credit-level
// name rather than the canonical fallback.
func (c MovieCredit) RenderNameWithSelection(useCredited bool, canonical string) (string, bool) {
	if c.UserOverride && strings.TrimSpace(c.OverrideName) != "" {
		return strings.TrimSpace(c.OverrideName), true
	}
	if useCredited && !c.DisplayForceCanonical && strings.TrimSpace(c.CreditedName) != "" {
		return strings.TrimSpace(c.CreditedName), true
	}
	if canonical != "" {
		return canonical, false
	}
	name := strings.TrimSpace(c.CreditedName)
	return name, name != ""
}

// DisplayName resolves the override, canonical, or credited name.
func (c *MovieCredit) DisplayName(actress *Actress) string {
	if c.UserOverride && strings.TrimSpace(c.OverrideName) != "" {
		return c.OverrideName
	}
	if actress == nil {
		return c.CreditedName
	}
	if actress.Verified {
		return actress.FullName()
	}
	if strings.TrimSpace(c.CreditedName) != "" {
		return c.CreditedName
	}
	return actress.FullName()
}

// MovieCreditReassignment records a user-selected source-to-target credit link.
type MovieCreditReassignment struct {
	ID              uint      `json:"id" gorm:"primaryKey"`
	MovieContentID  string    `json:"movie_content_id" gorm:"not null;uniqueIndex:idx_movie_credit_reassignments_source"`
	SourceActressID uint      `json:"source_actress_id" gorm:"not null;uniqueIndex:idx_movie_credit_reassignments_source"`
	TargetActressID uint      `json:"target_actress_id" gorm:"not null"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// TableName returns the reassignment table name.
func (MovieCreditReassignment) TableName() string {
	return "movie_credit_reassignments"
}

// CreditCollision implements the credit identity lifecycle contract.
type CreditCollision struct {
	ID             uint      `json:"id" gorm:"primaryKey"`
	CreditID       uint      `json:"credit_id" gorm:"index;not null"`
	MovieContentID string    `json:"movie_content_id" gorm:"index;not null"`
	Field          string    `json:"field"`
	ReportedValue  string    `json:"reported_value"`
	CanonicalValue string    `json:"canonical_value"`
	Status         string    `json:"status"`
	Resolution     string    `json:"resolution"`
	Occurrences    int       `json:"occurrences"`
	SourcesSeen    string    `json:"sources_seen"`
	UserPinned     bool      `json:"user_pinned"`
	LastSeenAt     time.Time `json:"last_seen_at"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TableName returns the collision table name.
func (CreditCollision) TableName() string {
	return "credit_collisions"
}

// IsOpen reports whether the collision awaits resolution.
func (c *CreditCollision) IsOpen() bool {
	return c.Status == CollisionStatusOpen
}

// AddSource records a distinct nonempty source.
func (c *CreditCollision) AddSource(source string) {
	source = strings.TrimSpace(source)
	if source == "" {
		return
	}
	for _, s := range strings.Split(c.SourcesSeen, ",") {
		if strings.TrimSpace(s) == source {
			return
		}
	}
	if c.SourcesSeen == "" {
		c.SourcesSeen = source
		return
	}
	c.SourcesSeen = c.SourcesSeen + "," + source
}

// DistinctSourceCount returns the number of recorded sources.
func (c *CreditCollision) DistinctSourceCount() int {
	if c.SourcesSeen == "" {
		return 0
	}
	return len(strings.Split(c.SourcesSeen, ","))
}
