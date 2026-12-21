package models

import (
	"encoding/json"
	"strings"
)

// ApplyTerminal closes Apply writers and identifies an exact terminal retry.
type ApplyTerminal struct {
	Outcome     string `json:"outcome"`
	Fingerprint string `json:"fingerprint"`
}

// GeneratedFilesJSON is the JSON schema stored in BatchFileOperation.GeneratedFiles.
type GeneratedFilesJSON struct {
	// UndoRetention is captured before mutation. Nil preserves legacy history;
	// false discards owned backups only after durable successful publication.
	UndoRetention *bool `json:"undo_retention,omitempty"`

	ApplyTerminal *ApplyTerminal `json:"apply_terminal,omitempty"`
	// PublicationPending blocks Undo until resident publication or its rollback
	// has been durably reconciled. A crash/write failure requires manual recovery.
	PublicationPending bool `json:"publication_pending,omitempty"`
	// UndoStarted permanently excludes new publication on this operation row.
	// Failed/skipped Undo can have changed files even when its status is unchanged.
	UndoStarted bool         `json:"undo_started,omitempty"`
	PrimaryUndo *PrimaryUndo `json:"primary_undo,omitempty"`
	// PrimaryResident excludes an admission-proven pre-existing primary from
	// Undo ownership, while preserving independently installed artifact inverses.
	DirectoryMove   *DirectoryMove     `json:"directory_move,omitempty"`
	PrimaryResident bool               `json:"primary_resident,omitempty"`
	Delete          []string           `json:"delete,omitempty"`       // Files to delete on revert (NFO, images, screenshots)
	MoveBack        []FileMove         `json:"move_back,omitempty"`    // Files to move back on revert (subtitles)
	Replacements    []ReplacementEntry `json:"replacements,omitempty"` // Overwritten byte pairs journaled before replace
	Roots           []string           `json:"roots,omitempty"`        // Destination roots seeded at Begin for sweeper discovery

	// PlannedDeletes journals artifacts before installation so revert deletes
	// only bytes this operation published.
	PlannedDeletes []DeleteEntry `json:"planned_deletes,omitempty"`
}

// DeleteEntry is a pending deletion pinned to the payload planned for Path:
//   - SHA256 (copy/move): destination must match the digest before removal.
//   - LinkTarget (soft link): destination symlink target must match.
//   - Identity* (hard link): destination must match the admitted object identity.
//   - CopySize/CopyPartialSHA256 (in-flight streaming copy): interim pin only;
//     recovery retains it until sealed to SHA256.
//
// Newer fields are omitempty so older rows fall back to the SHA256 path (empty hash retains).
type DeleteEntry struct {
	// RecoveryPublication requires strict retryable status checks on failed-publication proofs.
	RecoveryPublication bool `json:"recovery_publication,omitempty"`
	// RecoveryUnproven retains an output without a portable install identity until manual recovery.
	RecoveryUnproven bool   `json:"recovery_unproven,omitempty"`
	Path             string `json:"path"`
	SHA256           string `json:"sha256"`
	// LinkTarget pins a soft-link install to the expected readlink payload.
	LinkTarget string `json:"link_target,omitempty"`
	// Identity* pin a hard-link install to the admitted object's identity.
	// IdentityMode is a pointer to distinguish mode 0000 from pre-mode rows.
	IdentityMode    *uint32 `json:"identity_mode,omitempty"`
	IdentityStrong  bool    `json:"identity_strong,omitempty"`
	IdentityDev     uint64  `json:"identity_dev,omitempty"`
	IdentityIno     uint64  `json:"identity_ino,omitempty"`
	IdentitySize    int64   `json:"identity_size,omitempty"`
	IdentityModUnix int64   `json:"identity_mod_unix,omitempty"`
	// IdentityPinned marks a hard-link pin explicitly so epoch-dated files
	// (IdentityModUnix == 0) remain distinguishable from unpinned rows.
	IdentityPinned bool `json:"identity_pinned,omitempty"`
	// CopySize/CopyPartialSHA256 record an interim streaming-copy pin; only the
	// sealed SHA256 authorizes removal during recovery.
	CopySize          int64  `json:"copy_size,omitempty"`
	CopyPartialSHA256 string `json:"copy_partial_sha256,omitempty"`
}

// HasIdentityPin reports whether the entry carries a hard-link identity pin.
// Legacy rows without IdentityPinned fall back to IdentityModUnix != 0 or IdentityStrong.
func (e DeleteEntry) HasIdentityPin() bool {
	return e.IdentityPinned || e.IdentityModUnix != 0 || e.IdentityStrong
}

// ReplacementEntry journals a destructive media overwrite whose prior bytes
// were moved aside to Backup under the destination lock. Revert restores in
// reverse DestSeq order across operations.
type ReplacementEntry struct {
	Destination string `json:"destination"` // Where the new bytes landed
	Backup      string `json:"backup"`      // Where the pre-existing bytes were set aside
	DestSeq     int64  `json:"dest_seq"`    // Per-destination monotonic sequence (1-based)
	// Installed flips true once replacement is confirmed; only !Installed with
	// a missing destination proves the pre-install crash window.
	Installed bool `json:"installed,omitempty"`
	// Installed facts bind replay to the bytes this operation wrote.
	InstalledSize    int64  `json:"installed_size,omitempty"`
	InstalledModUnix int64  `json:"installed_mod_unix,omitempty"`
	InstalledSHA256  string `json:"installed_sha256,omitempty"`
	// RestorePending marks a restore whose destination is in place while backup
	// cleanup remains unfinished (distinct from Installed).
	RestorePending bool `json:"restore_pending,omitempty"`
	// RestorePendingKind selects retry semantics: ""/"clean" removes the owned
	// backup, "rearm_refused" consumes the entry without touching backup path,
	// and "prune" marks retention removal.
	RestorePendingKind string `json:"restore_pending_kind,omitempty"`
	// BackupSize/BackupModUnix bind backup removals to the owned object without
	// pinning inode (re-arms may allocate a new inode with identical size/mtime).
	// BackupModUnix == 0 marks unstamped legacy rows.
	BackupSize    int64 `json:"backup_size,omitempty"`
	BackupModUnix int64 `json:"backup_mod_unix,omitempty"`
	// BackupSHA256 binds restore copies to the exact set-aside bytes; empty
	// falls back to size+mtime+dev/ino checks.
	BackupSHA256 string `json:"backup_sha256,omitempty"`
}

// ReplacementBackupFacts captures backup identity metadata at set-aside time.
// ModUnix == 0 indicates facts were unavailable.
type ReplacementBackupFacts struct {
	Size    int64  // byte length of the set-aside backup file
	ModUnix int64  // backup mtime in Unix seconds
	SHA256  string // hex sha256 of the set-aside bytes; empty when unstamped
}

// BackupFactsStamped reports whether usable backup identity facts are present.
func (e ReplacementEntry) BackupFactsStamped() bool { return e.BackupModUnix != 0 }

// Restore-pending kinds for ReplacementEntry.RestorePendingKind.
// Clean stays serialized as "" for backward compatibility with older rows.
const (
	// RestorePendingKindClean indicates destination is restored and the owned backup awaits removal.
	RestorePendingKindClean = "clean"
	// RestorePendingKindRearmRefused indicates destination is restored and the backup name is unowned.
	RestorePendingKindRearmRefused = "rearm_refused"
	// RestorePendingKindPrune indicates backup removal is fenced for retention.
	RestorePendingKindPrune = "prune"
)

// PendingKind normalizes RestorePendingKind; empty defaults to clean and
// unrecognized values default conservatively to rearm_refused.
func (e ReplacementEntry) PendingKind() string {
	if !e.RestorePending {
		return ""
	}
	switch e.RestorePendingKind {
	case "", RestorePendingKindClean:
		return RestorePendingKindClean
	case RestorePendingKindPrune:
		return RestorePendingKindPrune
	default:
		return RestorePendingKindRearmRefused
	}
}

// SetRestorePending marks the entry restore-pending and reports whether it changed.
// Once marked rearm_refused or prune, it never downgrades back to clean.
func (e *ReplacementEntry) SetRestorePending(kind string) bool {
	if e.RestorePending {
		if e.PendingKind() == kind {
			return false
		}
		if kind == RestorePendingKindPrune {
			if e.PendingKind() != RestorePendingKindClean {
				return false
			}
			e.RestorePendingKind = RestorePendingKindPrune
			return true
		}
		if e.PendingKind() == RestorePendingKindPrune {
			return false
		}
		if kind != RestorePendingKindRearmRefused {
			return false
		}
		e.RestorePendingKind = RestorePendingKindRearmRefused
		return true
	}
	e.RestorePending = true
	if kind != RestorePendingKindClean {
		e.RestorePendingKind = kind
	}
	return true
}

// FileMove represents a file that was moved during organize and should be moved back on revert.
type FileMove struct {
	Proof        *DeleteEntry `json:"proof,omitempty"`
	OriginalPath string       `json:"original_path"` // Where the file was before organize
	NewPath      string       `json:"new_path"`      // Where the file is after organize
}

// ParseGeneratedFiles decodes the persisted ledger blob. Empty content decodes
// to the zero value (legacy rows created before the journal existed);
// malformed JSON surfaces as an error so callers can choose tolerance.
func ParseGeneratedFiles(raw string) (GeneratedFilesJSON, error) {
	var gf GeneratedFilesJSON
	if strings.TrimSpace(raw) == "" {
		return gf, nil
	}
	if err := json.Unmarshal([]byte(raw), &gf); err != nil {
		return GeneratedFilesJSON{}, err
	}
	return gf, nil
}

// DirectoryMove owns only a physical directory relocation, never a resident
// primary filename. Locations includes durable pre-publication scratch names.
type DirectoryMove struct {
	Original  string   `json:"original"`
	Locations []string `json:"locations"`
	Device    uint64   `json:"device"`
	Inode     uint64   `json:"inode"`
}
