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
	UndoRetention *bool `json:"undo_retention,omitempty"`

	ApplyTerminal      *ApplyTerminal     `json:"apply_terminal,omitempty"`
	PublicationPending bool               `json:"publication_pending,omitempty"`
	UndoStarted        bool               `json:"undo_started,omitempty"`
	PrimaryUndo        *PrimaryUndo       `json:"primary_undo,omitempty"`
	DirectoryMove      *DirectoryMove     `json:"directory_move,omitempty"`
	PrimaryResident    bool               `json:"primary_resident,omitempty"`
	Delete             []string           `json:"delete,omitempty"`
	MoveBack           []FileMove         `json:"move_back,omitempty"`
	Replacements       []ReplacementEntry `json:"replacements,omitempty"`
	Roots              []string           `json:"roots,omitempty"`

	PlannedDeletes []DeleteEntry `json:"planned_deletes,omitempty"`
}

// DeleteEntry is a pending deletion pinned to the payload planned for Path.
type DeleteEntry struct {
	RecoveryPublication bool    `json:"recovery_publication,omitempty"`
	RecoveryUnproven    bool    `json:"recovery_unproven,omitempty"`
	Path                string  `json:"path"`
	SHA256              string  `json:"sha256"`
	LinkTarget          string  `json:"link_target,omitempty"`
	IdentityMode        *uint32 `json:"identity_mode,omitempty"`
	IdentityStrong      bool    `json:"identity_strong,omitempty"`
	IdentityDev         uint64  `json:"identity_dev,omitempty"`
	IdentityIno         uint64  `json:"identity_ino,omitempty"`
	IdentitySize        int64   `json:"identity_size,omitempty"`
	IdentityModUnix     int64   `json:"identity_mod_unix,omitempty"`
	IdentityPinned      bool    `json:"identity_pinned,omitempty"`
	CopySize            int64   `json:"copy_size,omitempty"`
	CopyPartialSHA256   string  `json:"copy_partial_sha256,omitempty"`
}

// HasIdentityPin reports whether the entry carries a hard-link identity pin.
func (e DeleteEntry) HasIdentityPin() bool {
	return e.IdentityPinned || e.IdentityModUnix != 0 || e.IdentityStrong
}

// ReplacementEntry journals a destructive media overwrite whose prior bytes were moved aside to Backup under the destination lock.
type ReplacementEntry struct {
	Destination        string `json:"destination"`
	Backup             string `json:"backup"`
	DestSeq            int64  `json:"dest_seq"`
	Installed          bool   `json:"installed,omitempty"`
	InstalledSize      int64  `json:"installed_size,omitempty"`
	InstalledModUnix   int64  `json:"installed_mod_unix,omitempty"`
	InstalledSHA256    string `json:"installed_sha256,omitempty"`
	RestorePending     bool   `json:"restore_pending,omitempty"`
	RestorePendingKind string `json:"restore_pending_kind,omitempty"`
	BackupSize         int64  `json:"backup_size,omitempty"`
	BackupModUnix      int64  `json:"backup_mod_unix,omitempty"`
	BackupSHA256       string `json:"backup_sha256,omitempty"`
}

// ReplacementBackupFacts captures backup identity metadata at set-aside time.
type ReplacementBackupFacts struct {
	Size    int64
	ModUnix int64
	SHA256  string
}

// BackupFactsStamped reports whether usable backup identity facts are present.
func (e ReplacementEntry) BackupFactsStamped() bool { return e.BackupModUnix != 0 }

// Restore-pending kinds for ReplacementEntry.RestorePendingKind.
const (
	RestorePendingKindClean        = "clean"
	RestorePendingKindRearmRefused = "rearm_refused"
	RestorePendingKindPrune        = "prune"
)

// PendingKind normalizes RestorePendingKind; empty defaults to clean and unrecognized values default conservatively to rearm_refused.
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
	OriginalPath string       `json:"original_path"`
	NewPath      string       `json:"new_path"`
}

// ParseGeneratedFiles decodes the persisted ledger blob.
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

// DirectoryMove owns only a physical directory relocation, never a resident primary filename.
type DirectoryMove struct {
	Original  string   `json:"original"`
	Locations []string `json:"locations"`
	Device    uint64   `json:"device"`
	Inode     uint64   `json:"inode"`
}
