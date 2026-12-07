package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
)

// POSTER-WRITE-HARDENING P3 — revert-ledger move-back for journalized media
// replacements. The downloader journals every destructive overwrite on the
// operation row (models.ReplacementEntry) BEFORE the new bytes land; reverting
// an operation restores the set-aside backups to their destinations with
// replace-aware rename semantics.

// ErrRestoreSourceRefused identifies a restore refusal caused by an unsafe
// backup object. Callers can classify this through errors.Is without losing
// the path-specific reason wrapped around it.
var ErrRestoreSourceRefused = fsutil.ErrRestoreSourceRefused

// RestoreSourceRefusedError is returned when a journaled backup is not a
// regular, non-symlink file that can safely be used as a restore source.
type RestoreSourceRefusedError = fsutil.RestoreSourceRefusedError

func refuseRestoreSource(backup, reason string) error {
	logging.Warnf("replacement restore refused for backup %s: %s; backup and journal retained", backup, reason)
	return &RestoreSourceRefusedError{Backup: backup, Reason: reason}
}

// NewerAppliedDestError rejects an operation revert whose destinations would
// climb above a newer journalized replacement owned by an operation that is
// not part of the current revert run and has not itself been reverted.
type NewerAppliedDestError struct {
	Destination  string
	NewerOpID    uint
	NewerMovieID string
}

func (e *NewerAppliedDestError) Error() string {
	return fmt.Sprintf("destination %s carries a newer journalized replacement from operation %d (movie %s); revert that operation first", e.Destination, e.NewerOpID, e.NewerMovieID)
}

// rejectedRevert reports a failed revert whose cause is a refusal —
// the operation row's status stays Applied so a retry in the right order
// resolves the rejection. A `NewerAppliedDestError` marks it as an
// ordering-only rejection (R20-2); everything else (I/O, persistence)
// is reported as unexpected path state.
func rejectedRevert(op *models.BatchFileOperation, err error) *RevertFileResult {
	var chainErr *NewerAppliedDestError
	reason := models.RevertReasonUnexpectedPathState
	if errors.As(err, &chainErr) {
		reason = models.RevertReasonDestinationConflict
	}
	return &RevertFileResult{
		OperationID:  op.ID,
		MovieID:      op.MovieID,
		OriginalPath: op.OriginalPath,
		NewPath:      op.NewPath,
		Outcome:      models.RevertOutcomeFailed,
		Reason:       reason,
		Error:        err.Error(),
	}
}

// withRetryable tags the rejection as resolvable by sibling progress within
// the same run (codex P3 R6-1): a newer-APPLIED rejection is retried after
// its blocker is consumed. Hardware/restore failures are not retryable
// within the run.
func (r *RevertFileResult) withRetryable(cause error) *RevertFileResult {
	var nerr *NewerAppliedDestError
	if errors.As(cause, &nerr) {
		r.orderRetryable = true
	}
	return r
}

func replacementJournalContainsDestination(op *models.BatchFileOperation, destination string) bool {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return false
	}
	want := filepath.Clean(destination)
	for _, entry := range gf.Replacements {
		if filepath.Clean(entry.Destination) == want {
			return true
		}
	}
	return false
}

// restoreReplacementJournal replays an operation's replacement journal in
// true reverse destination-sequence order (per destination, highest DestSeq
// first — the sequence is assigned inside the downloader's destination lock,
// so it captures the actual replace order regardless of op begin order or row
// ids).
//
// The newer-applied rejection consults the LIVE journal only: an operation
// reverted earlier in this run has already consumed its entries (invisible
// here), while an operation whose revert failed or got skipped KEEPS its
// entries and correctly blocks older operations from climbing over it — the
// blanket "same run" exclusion could otherwise corrupt the replacement chain
// (codex P3 round 1).
//
// Returns the restored paths (destinations AND consumed backups) for the
// delete-list subtraction: restored content must never be swept by the
// generated-files cleanup that follows.
//
// Consumption: every successfully restored entry has its backup removed
// before the row is consumed. A failed backup removal leaves the entry armed
// and retryable; any later journal failure re-arms the backup before
// returning — and when that re-arm FAILS with ANY class (wave-20, codex P2,
// PR#215), the entry is instead marked RestorePending with the kind
// rearmPendingKind derives: the occupied-name refusal classes (fsutil
// .ErrPublishCollision / ErrPublishNoReplaceUnsupported, rounds 18+19) and
// every pre-publish failure leave the backup name foreign or absent and map
// to the rearm-refused kind — the pending retry consumes the entry WITHOUT
// any path operation against the unowned name — while a failure after the
// staged copy definitely published keeps this operation's bytes at the name
// and maps to the clean kind. An entry left armed against an unproven name
// must never be reachable from here: foreign occupants corrupt restores,
// and absent names wedge the retry's source stat forever.
//
//nolint:unused // retained as the direct all-destinations test seam
func (r *Reverter) restoreReplacementJournal(ctx context.Context, op *models.BatchFileOperation) (map[string]bool, error) {
	return r.restoreReplacementJournalWhere(ctx, op, nil)
}

func (r *Reverter) restoreReplacementJournalWhere(ctx context.Context, op *models.BatchFileOperation, include func(string) bool) (map[string]bool, error) {
	restored := map[string]bool{}
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return restored, fmt.Errorf("failed to parse replacement journal for op %d: %w", op.ID, err)
	}
	if len(gf.Replacements) == 0 {
		return restored, nil
	}

	// Group entries by destination — probe-aware key, not the raw string:
	// backslash separator variants match only under the Windows separator seam;
	// on POSIX a backslash remains part of the filename. Case variants match
	// only when the destination root is insensitive/tolerant. On a
	// case-sensitive root, `Poster.jpg` and `poster.jpg` remain independent
	// chains. The restore target keeps each group's recorded spelling.
	// Audit: POSIX journals carry `/` path spellings, so history correctness
	// never depended on translating a literal `\\`; Windows legacy journals
	// retain cross-form matching.
	byDest, destSpelling, destOrder := groupReplacementEntries(gf.Replacements)
	if include != nil {
		filtered := destOrder[:0]
		for _, key := range destOrder {
			if include(destSpelling[key]) {
				filtered = append(filtered, key)
			}
		}
		destOrder = filtered
	}

	// codex P3 R20-1: phase-split preflight from restore. Preflight iterates
	// byDest WITHOUT locks so rejected ops halt BEFORE any bytes move — a
	// multi-destination op can then refuse while its secondary destinations
	// are still untouched (the interleaved minus hit). The per-destination
	// lock-gated phase still revisits the journal under the dest lock for
	// in-lock freshness. Wave-45: both phases walk destOrder — the
	// deterministic group order — never Go map iteration.
	for _, key := range destOrder {
		dest := destSpelling[key]
		entries := byDest[key]
		minOwn := entries[0].DestSeq
		for _, e := range entries {
			if e.DestSeq < minOwn {
				minOwn = e.DestSeq
			}
		}
		if rjErr := r.checkDestBlocking(ctx, op, dest, minOwn); rjErr != nil {
			return restored, rjErr
		}
	}

	// Phase 2 — per-destination restore under its process-local lock. The
	// durable marker is claimed before the fresh journal check or any backup /
	// destination read, then retained through every restore and consumption
	// leg. The closure keeps each destination's marker lifetime scoped to that
	// destination instead of deferring all releases until this method returns.
	// Wave-45: deterministic destOrder walk (same order as the preflight).
	// Wave-57: a wedged sweep claim skips its dest (busy-class) without
	// overhanging the loop — other dests still process; the op fails busy at
	// loop end so a later retry restores the wedged dest once it self-releases.
	var wedgedDest string
	for _, key := range destOrder {
		dest := destSpelling[key]
		entries := byDest[key]
		restoreErr := func() error {
			// Wave-50 (codex P2, PR#215 finding F1): consult the abandoned-sweep
			// claim ledger BEFORE the blocking dest-lock acquisition. A sweep
			// stranded past the wave-8 deadline parks on its wedged fs call while
			// holding this dest lock (bound to its claim at record time), so
			// blocking first would hang this revert behind the stranding forever
			// — ahead of the marker-reclaim consult below. A ctx-done record
			// reclaims BOTH holds through the claim's once-guarded releases (dest
			// lock first — pure in-process work that cannot wedge on the stranded
			// filesystem — then the marker) and the acquisition retried below
			// proceeds against the freed arbitration. A live record (a sweep
			// someone still waits on) refuses, and the acquire keeps its ordinary
			// blocking posture.
			// Wave-51 (codex P1, PR#215) — ORDERING CONTRACT between the stranded
			// worker's journal commit and this restore loop's mutations. The
			// reclaim below flips the abandoned claim's revocation flag BEFORE
			// releasing its arbitration holds, and every sweep mutation surface
			// then refuses to start (the gates in restoreAndConsume/
			// retryPendingRemovalClaimed/sweepOne). But a worker whose wedged fs
			// call resumed BEFORE the flag was set may still COMMIT its journal
			// consumption afterwards — the "last recorded mutation already
			// succeeded" case — and a revert that mutated on a stale journal
			// would fork a second restore of the same backup. This path therefore
			// holds a fixed order: (1) consult + revoke abandoned claims BEFORE
			// the dest-lock acquisition, (2) arbitrate (dest lock + busy marker),
			// (3) fresh journal re-read per entry under that row's journal lock
			// (replacementEntryIsLive — serialized against the worker's
			// consumption transaction through SharedJournalLocks), and only then
			// (4) any restore mutation. A worker commit landing anywhere in
			// (1)–(3) is observed by (3), the entry is SKIPPED, and the reclaim
			// flops to the completed-consume posture: nothing re-publishes onto
			// the destination the worker just restored and nothing wipes or
			// re-removes its backup-side state. No restore leg below may touch
			// the destination, the backup, or the journal ahead of its (3).
			// Wave-52 (codex local review round 7, PR#215 finding F1): the order
			// is pinned end-to-end by
			// TestReverterW52_ConsumeBetweenReclaimAndFreshReadSkips — a worker
			// consume committing between the reclaim's return and the fresh read
			// at (3) reads back as not-live there and is skipped, never
			// re-restored.
			reclaimAbandonedSweepBusyMarker(dest)
			if sweepClaimIsWedged(dest) {
				logging.Warnf("replacement restore %s: sweep claim wedged (in-flight mutation, holds retained) — skipping destination for retry", dest)
				wedgedDest = dest
				return nil
			}
			preDestLockConsultHook(dest)
			release := fsutil.SharedDestLocks().Acquire(dest)
			defer release()

			// SharedDestLocks only arbitrates goroutines in this process. Claim
			// the durable marker before checking/restoring so a downloader in
			// another process cannot be between rename-to-backup and journaling
			// while this revert consumes an older backup. Acquire is deliberately
			// non-blocking for a live marker, including one owned by this process;
			// that preserves W14a's same-process liveness contract.
			busyRelease, busyErr := fsutil.AcquireReplacementBusy(r.fs, dest)
			if errors.Is(busyErr, fsutil.ErrReplacementBusy) && reclaimAbandonedSweepBusyMarker(dest) {
				// Wave-49 (codex P2): the blocker is a marker this process's own
				// abandoned pre-revert sweep claimed before its ctx died (the
				// wave-8 deadline proceed). The reclaim revoked it through the
				// claim's own once-guarded, token-bound release — retry the
				// acquisition once against the freed name. A marker owned by
				// anything still waited on (or another process entirely) is
				// never touched and keeps the ordinary busy refusal below. Wave-50
				// (finding F1): a claim recorded AFTER the consult above still
				// reclaims here — both consults share the frozen-key ledger.
				// Wave-55 (finding 1): the reclaim takes the marker aside directly
				// (no tombstone/grace) — the worker's mutations are ownership-
				// attested at every stage gate, so the reverter re-acquires the
				// freed marker under its own token and never bypasses a
				// still-owned one.
				busyRelease, busyErr = fsutil.AcquireReplacementBusy(r.fs, dest)
			}
			if errors.Is(busyErr, fsutil.ErrReplacementBusy) {
				return fmt.Errorf("replacement destination %s is busy: %w", dest, busyErr)
			}
			if busyErr != nil {
				return fmt.Errorf("failed to arm replacement busy marker for %s: %w", dest, busyErr)
			}
			defer busyRelease()

			minOwn := entries[0].DestSeq
			for _, e := range entries {
				if e.DestSeq < minOwn {
					minOwn = e.DestSeq
				}
			}
			if rjErr := r.checkDestBlocking(ctx, op, dest, minOwn); rjErr != nil {
				return rjErr
			}
			for _, e := range entries {
				// The operation snapshot can predate another revert loop's
				// consumption. Re-read before touching the backup: a consumed entry
				// means the other loop already restored these bytes, so reopening
				// (and restoring) it would turn a harmless duplicate revert into a
				// missing-backup failure or a double restore.
				armed, pendingKind, freshErr := r.replacementEntryIsLive(ctx, op, e)
				if freshErr != nil {
					return freshErr
				}
				if !armed {
					continue
				}
				restorePending := pendingKind != ""

				// Capture the destination state before replacing it. A clean
				// missing result is the R9-2 crash-window state; an existing (or
				// indeterminate) destination must never be deleted as compensation.
				//
				// codex PR#215 w12: classify with Lstat, NOT Stat/afero.Exists —
				// exactly the wave-11 sweep classifier (restoreAndConsume,
				// sweepOne): Stat FOLLOWS a dangling symlink and reports it ENOENT,
				// so the retention rule read a pre-existing link object as
				// "absent"; when backup removal then failed AND RestorePending
				// persistence failed too, the compensation deleted the restored
				// destination even though a directory entry predated the restore,
				// vacuuming bytes that entry's presence must protect. Any
				// Lstat-success object — symlink included — is PRESENT; only a
				// genuine Lstat ENOENT is missing; every other Lstat error stays
				// conservatively present.
				destInfo, destLstatErr := lstatRestoreSource(r.fs, dest)
				destMissingBeforeRestore := errors.Is(destLstatErr, afero.ErrFileNotFound)
				if !restorePending && !destMissingBeforeRestore && e.InstalledSHA256 != "" {
					matches, verifyErr := installedDestinationMatches(r.fs, dest, destInfo, e)
					if verifyErr != nil {
						return fmt.Errorf("verify installed replacement destination %s: %w", dest, verifyErr)
					}
					if !matches {
						return fmt.Errorf("replacement destination %s no longer contains this operation's installed output; foreign bytes preserved", dest)
					}
				}

				// Wave-19 (codex P2): a rearm-refused pending entry's backup name
				// is UNOWNED — a refused no-replace re-arm left it foreign-
				// occupied or absent. The retry therefore runs NO backup-path
				// operation at all: neither the source stat (an absent name would
				// fail every explicit revert forever) nor the removal below (a
				// foreign occupant must never be deleted). The destination
				// certified in place when the marker was written must still be
				// present before the only journal record of the restore is
				// consumed.
				//
				// Wave-32 (codex local review round 2, PR#215 finding R1 — pending
				// legs): destination PRESENCE is deliberately the whole gate here.
				// The wave-25 backup-facts binding cannot apply: this kind exists
				// precisely because the backup name is UNOWNED — the recorded facts
				// describe the operation's own set-aside, which no longer owns the
				// name (a refusal left it foreign or absent), so any facts verdict
				// against that name measures foreign bytes. Legacy-unstamped
				// entries keep the same presence posture (documented residual).
				if restorePending && pendingKind == models.RestorePendingKindPrune {
					return fmt.Errorf("journaled prune-pending entry for destination %s is owned by retention cleanup", dest)
				}

				if restorePending && pendingKind == models.RestorePendingKindRearmRefused {
					if destLstatErr != nil {
						return fmt.Errorf("journaled rearm-refused pending entry for destination %s cannot be consumed: destination unreadable: %w", dest, destLstatErr)
					}
					restored[dest] = true
					if cErr := r.consumeReplacementEntry(ctx, op, e); cErr != nil {
						absoluteBackup, _ := filepath.Abs(e.Backup)
						logging.Warnf("replacement restore %s: consumption of a rearm-refused pending entry failed: %v — unowned backup name untouched, durable marker retained for retry", absoluteBackup, cErr)
						return cErr
					}
					continue
				}

				// Capture the original backup metadata before removal so a failed
				// journal consumption can re-arm the same permission bits and mtime.
				backupInfo, statErr := lstatRestoreSource(r.fs, e.Backup)
				if statErr != nil {
					return fmt.Errorf("journaled backup %s for destination %s is unreadable: %w", e.Backup, dest, statErr)
				}
				// Wave-62 (codex P2, PR#215 finding F1): the entry's arm-time facts
				// bind the copy's opened backup to the OWNED set-aside BEFORE any
				// bytes reach dest. copyRestoreBytesIdentityFacts authenticates the
				// opened backup against the wave-25-stamped facts (dev/ino + size/
				// mtime) and refuses up front on a mismatch — dest untouched, entry
				// live, foreign bytes preserved — instead of landing a substituted
				// backup's bytes at dest and stopping only the cleanup. The same
				// entryFacts pointer feeds the removal-side quarantine below.
				entryFacts := e
				// Wave-31: the identity the wave-31 recheck binds to is declared
				// here so the armed leg's copy can fill it; the pending legs copy
				// nothing (their dest was certified when the marker was written)
				// and skip the recheck entirely.
				var restoredID restoredDestIdentity
				// A live entry carrying the durable RestorePending marker has its
				// destination bytes certified in place already: only the backup
				// cleanup and the journal consumption remain. NEVER copy from the
				// backup path for a pending entry (codex P2, PR#215 round 18):
				// the marker certifies the destination carries the restored
				// bytes, and restoring anything onto it would destroy them. Skip
				// the copy and land dest in the delete-subtraction map; the
				// cleanup/consumption legs below run unchanged for the legacy
				// clean kind. (The rearm-refused kind never reaches this
				// copy-or-remove region: it consumed above without touching the
				// backup path.)
				if !restorePending {
					var repErr error
					restoredID, repErr = copyRestoreBytesIdentityFacts(r.fs, e.Backup, dest, &entryFacts)
					if repErr != nil {
						return fmt.Errorf("failed to restore %s → %s: %w", e.Backup, dest, repErr)
					}
				}
				restored[dest] = true
				// Wave-31 (codex local round 1, PR#215 finding L1): an armed leg just
				// PUBLISHED the restored bytes at dest — before the backup removal +
				// journal consumption below, dest must STILL name that exact object.
				// A foreign writer swapping or deleting dest in the publish→remove
				// window no longer gets the backup (the sole remaining copy of the
				// pre-replacement bytes) unlinked or the only journal record of the
				// restore consumed: the entry stays ARMED (never marked pending —
				// that marker certifies dest carries restored bytes, unproven now),
				// the backup and destination stay untouched, and the op surfaces
				// unexpected-path-state for an explicit retry.
				if !restorePending && !restoredDestStillOurs(r.fs, dest, restoredID) {
					return fmt.Errorf("restored %s → %s but the destination no longer names the restored object (foreign swap or deletion in the restore window) — backup retained, journal entry left armed, destination untouched", e.Backup, dest)
				}
				// Wave-25 (codex P3 PR#215 finding 2): the removal must bind to the
				// OWNED object — the entry's arm-time facts (downloader-stamped
				// size/mtime) plus the identity of the object this leg just classed
				// (backupInfo; for the armed leg, the exact object the restore
				// streamed) — never to the backup pathname alone: a foreign file
				// swapped onto the name must be retained, never deleted-then-
				// consumed.
				// Wave-32 (codex local review round 2, PR#215 finding R1): the
				// wave-31 destination identity check above ran BEFORE the removal;
				// a foreign swap or deletion landing between the two used to get
				// the backup — the sole remaining copy of the pre-replacement
				// bytes — unlinked with consumption going through. The removal
				// therefore runs through the split quarantine: the verified backup
				// object moves aside first, then the destination is re-gated, and
				// only then is the QUARANTINED object unlinked. The re-gate is the
				// finding's pending-retry requirement made explicit — never mere
				// presence alone on the armed leg:
				//   - the armed leg re-proves that dest still names the object
				//     THIS pass just published (the wave-31 identity);
				//   - the pending-clean leg re-proves destination PRESENCE (the
				//     durable marker certified the restored bytes there; any
				//     Lstat-success object is present, wave-12 posture), with the
				//     removal side bound by the recorded backup-facts identity
				//     (wave-25) applied inside the quarantine above.
				//
				// On divergence the verified object moves back onto the journaled
				// name (NO-REPLACE — never clobbering a racer), the entry keeps its
				// armed/pending posture (never newly marked restore-pending against
				// an unproven destination), and the op surfaces unexpected-path-
				// state for an explicit retry. Any wedge step removes nothing and
				// leaves the entry live.
				hold, rmErr := quarantineReplacementBackupForRemoval(r.fs, e.Backup, "replacement restore", &entryFacts, backupInfo)
				if rmErr == nil {
					diverged := false
					if restorePending {
						// Pending-clean retry: destination presence re-gate. The
						// rearm-refused kind never reaches this leg — its backup
						// name is unowned (wave-19) and its consumption above is
						// journal-only by design.
						if _, derr := lstatRestoreSource(r.fs, dest); derr != nil {
							diverged = true
						}
					} else if !restoredDestStillOurs(r.fs, dest, restoredID) {
						diverged = true
					}
					if diverged {
						if rerr := hold.Restore(); rerr != nil {
							// Wave-36 (codex local review round 6, PR#215 finding F3):
							// the move-back failed — the journaled backup name is
							// unowned (a foreign claimant holds it or the publish
							// wedged) while the verified bytes sit at the quarantine
							// name. Propagate to the caller through the error AND disarm
							// the entry: left armed (or clean-pending) it would later
							// stat/copy/remove the foreign occupant at that name, so the
							// rearm-refused pending kind persists instead (journal-only
							// retry; the quarantined bytes stay recoverable manually).
							absoluteBackupPath, _ := filepath.Abs(e.Backup)
							if markErr := markReplacementEntryRestorePendingKind(ctx, r.batchFileOpRepo, op.ID, sweepSlash(e.Backup), models.RestorePendingKindRearmRefused); markErr != nil {
								logging.Warnf("replacement restore %s: destination diverged after the backup was quarantined, the verified move-back failed (%v), AND the rearm-refused marker could not be persisted (%v) — entry left as-is, destination untouched, verified bytes recoverable at the quarantine name %s", absoluteBackupPath, rerr, markErr, hold.QuarantinePath())
							}
							return fmt.Errorf("restored %s → %s but the destination diverged after the backup was quarantined and the verified move-back failed: %v — the journaled name is unowned; entry marked restore-pending (rearm-refused), verified bytes recoverable at the quarantine name %s", e.Backup, dest, rerr, hold.QuarantinePath())
						}
						return fmt.Errorf("restored %s → %s but the destination diverged after the backup was quarantined (foreign swap or deletion inside the check-to-delete window); backup restored to its journaled name, journal entry left live, destination untouched", e.Backup, dest)
					}
					rmErr = hold.RemoveVerified()
				}
				if rmErr != nil {
					// Wave-32 (finding R4): the vanished class marked the
					// rearm-refused (journal-only) kind — the journaled name is
					// absent by construction, so no retry may touch it — while
					// every other class keeps the clean marker for the
					// file-driven retry.
					if markErr := markReplacementEntryRestorePendingKind(ctx, r.batchFileOpRepo, op.ID, sweepSlash(e.Backup), pendingKindForRemovalError(rmErr)); markErr != nil {
						absoluteBackup, _ := filepath.Abs(e.Backup)
						logging.Warnf("replacement restore failed to retain cleanup marker for backup %s: %v", absoluteBackup, markErr)
						// Without a durable marker, only undo a restore whose
						// destination was proven missing before the copy. That is the
						// armed-entry + intact-backup R9-2 compensation state.
						// Wave-34 (codex local review round 4, PR#215 finding F2):
						// destMissingBeforeRestore is the PRE-COPY Lstat — it says
						// nothing about the object answering at dest NOW. The undo
						// unlink is bound to the identity THIS pass published
						// (restoredID, the wave-31 publish identity): the seam
						// re-derives the no-follow identity + SameFile, and a foreign
						// create/swap landing inside the classify→undo window is
						// RETAINED byte-intact (never deleted), the entry left in its
						// armed live state like the retained neighbor legs. A PENDING
						// leg published nothing on this pass (restoredID is empty by
						// construction), so an occupant at a destination classified
						// missing pre-copy is necessarily foreign — retain it without
						// an unlink. An indeterminate verdict fails closed exactly
						// like the wave-31 publish-time recheck.
						// Wave-35 (codex local review round 5, PR#215): the undo unlink
						// runs through the destination quarantine
						// (restore_dest_quarantine_w35) — the seam verdict's
						// check→Remove window closes (a foreign substitute inside it
						// is refused byte-intact), and a wedge puts the verified
						// object back NO-REPLACE.
						if destMissingBeforeRestore {
							switch {
							case restorePending:
								logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restored destination retained for retry: this pending leg published nothing, so the occupant at a destination classified missing pre-copy is foreign and never deleted", absoluteBackup, markErr)
							case !restoredDestStillOurs(r.fs, dest, restoredID):
								logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restored destination retained for retry: it no longer names the published restore object (foreign swap or creation in the undo window)", absoluteBackup, markErr)
							default:
								if undoErr := removeRestoredDestQuarantined(r.fs, dest, "replacement restore", restoredID); undoErr != nil {
									logging.Warnf("replacement restore %s: cleanup marker persistence failed AND restore-undo failed (%v after %v)", absoluteBackup, undoErr, markErr)
								} else {
									logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restore undone, will retry", absoluteBackup, markErr)
								}
							}
						} else {
							// The destination was not proven missing before this restore.
							// Keep the backup bytes in place and leave the armed entry
							// for an explicit retry; removing them would create a hole.
							logging.Warnf("replacement restore %s: cleanup marker persistence failed (%v) — restored destination retained for retry", absoluteBackup, markErr)
						}
					}
					return fmt.Errorf("restored %s → %s but backup cleanup failed: %w", e.Backup, dest, rmErr)
				}
				if cErr := r.consumeReplacementEntry(ctx, op, e); cErr != nil {
					if rearmErr := rearmReplacementBackup(r.fs, dest, e.Backup, backupInfo); rearmErr != nil {
						absoluteBackup, _ := filepath.Abs(e.Backup)
						// codex P2 (PR#215 rounds 18+19+20): the re-arm could not
						// re-establish the armed, backup-present retry posture, so
						// the entry must NOT stay ARMED regardless of the failure
						// class — a foreign occupant would be restored over the
						// destination and then deleted (rounds 18+19), and wave-20
						// closes the NON-refusal hole: a plain re-arm failure left
						// the entry armed against an ABSENT backup, so every later
						// explicit revert failed at the backup source stat forever
						// while sweeps saw an ordinary armed row with a present
						// destination and found nothing to repair. Persist the
						// durable RestorePending marker for EVERY re-arm failure
						// class; only the KIND routes on name ownership
						// (rearmPendingKind): refusal classes and pre-publish
						// failures leave the name foreign or absent (rearm-refused —
						// every retry runs only the consumption leg, journal-only),
						// while a failure after the staged copy definitely published
						// (fsutil's ErrPublishCompleted hard-link fallback leg —
						// wave-21 applies metadata pre-publish, so no other
						// post-publish class remains) leaves THIS operation's bytes at the
						// name (clean — the retry removes it). The marker certifies
						// the destination already carries the restored bytes; the
						// original consumption failure surfaces through cErr exactly
						// like the neighboring consumption legs, and the marker
						// outcome is logged via the logger seam only.
						pendingKind := rearmPendingKind(rearmErr)
						if markErr := markReplacementEntryRestorePendingKind(ctx, r.batchFileOpRepo, op.ID, sweepSlash(e.Backup), pendingKind); markErr != nil {
							if rearmOccupiedClass(rearmErr) {
								logging.Warnf("replacement restore %s: consumption failed (%v), re-arm refused (%v), and restore-pending persistence failed (%v) — restored destination retained, backup occupant untouched", absoluteBackup, cErr, rearmErr, markErr)
							} else {
								logging.Warnf("replacement restore %s: consumption failed (%v), re-arm failed (%v), and restore-pending persistence failed (%v) — restored destination retained, entry stays armed (intended pending kind %s)", absoluteBackup, cErr, rearmErr, markErr, pendingKind)
							}
						} else if rearmOccupiedClass(rearmErr) {
							logging.Warnf("replacement restore %s: consumption failed (%v) and re-arm refused (%v) — restored destination retained, entry marked restore-pending", absoluteBackup, cErr, rearmErr)
						} else {
							logging.Warnf("replacement restore %s: consumption failed (%v) and re-arm failed (%v) — restored destination retained, entry marked restore-pending (%s)", absoluteBackup, cErr, rearmErr, pendingKind)
						}
					}
					return cErr
				}
			}
			return nil
		}()
		if restoreErr != nil {
			return restored, restoreErr
		}
	}
	if wedgedDest != "" {
		// Wave-57: a wedged dest was skipped — the op fails busy (stays Applied) so
		// a later sweep/RevertBatch retries it once the wedge self-releases.
		return restored, fmt.Errorf("replacement destination %s is wedged by an in-flight sweep mutation: %w", wedgedDest, fsutil.ErrReplacementBusy)
	}
	return restored, nil
}

func installedDestinationMatches(fs afero.Fs, path string, info os.FileInfo, entry models.ReplacementEntry) (bool, error) {
	var sum [sha256.Size]byte
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		lr, ok := fs.(afero.LinkReader)
		if !ok {
			return false, fmt.Errorf("filesystem cannot read symlink")
		}
		target, err := lr.ReadlinkIfPossible(path)
		if err != nil {
			return false, err
		}
		sum = sha256.Sum256([]byte(target))
		return int64(len(target)) == entry.InstalledSize && hex.EncodeToString(sum[:]) == entry.InstalledSHA256, nil
	}
	f, err := fs.Open(path)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	closeErr := f.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return info != nil && info.Size() == entry.InstalledSize && hex.EncodeToString(h.Sum(nil)) == entry.InstalledSHA256, nil
}

// groupReplacementEntries buckets one invocation's replacement journal by
// destination key and hands back the DETERMINISTIC group iteration order
// (wave-45, codex P2, PR#215 finding F2):
//
//   - Posture freeze: fsutil.DestKey resolves the case/normalization probe
//     postures PER CALL, and a transient probe error is deliberately never
//     cached (wave-25) — so entries of ONE journal used to derive under
//     successively different postures (first entry: probe error → conserved
//     case; second entry: probe success → folded). One file's case-variant
//     cousins then sorted into SEPARATE destination groups, and the restore
//     loops' Go map iteration interleaved the stacked chains in an arbitrary
//     order, leaving intermediate bytes on the last restore. The
//     fsutil.DestKeyResolver resolves each present root exactly once per
//     invocation; every key of the invocation derives from that frozen
//     posture set (one probe per root per restoreReplacementJournal call on
//     an uncached, erroring root at most).
//   - Order: entries within a group sort by DestSeq descending as before
//     (true reverse replace order per destination); the GROUPS walk highest
//     journaled DestSeq first (reverse replace order across destinations),
//     destination key ascending on ties — Go map iteration order can never
//     pick the interleave.
func groupReplacementEntries(reps []models.ReplacementEntry) (map[string][]models.ReplacementEntry, map[string]string, []string) {
	resolver := fsutil.NewDestKeyResolver()
	byDest := make(map[string][]models.ReplacementEntry)
	destSpelling := make(map[string]string)
	for _, e := range reps {
		key := resolver.Key(e.Destination)
		byDest[key] = append(byDest[key], e)
		if destSpelling[key] == "" {
			destSpelling[key] = e.Destination
		}
	}
	for key := range byDest {
		sort.SliceStable(byDest[key], func(i, j int) bool { return byDest[key][i].DestSeq > byDest[key][j].DestSeq })
	}
	maxSeq := make(map[string]int64, len(byDest))
	destOrder := make([]string, 0, len(byDest))
	for key, entries := range byDest {
		destOrder = append(destOrder, key)
		for _, e := range entries {
			if e.DestSeq > maxSeq[key] {
				maxSeq[key] = e.DestSeq
			}
		}
	}
	sort.Slice(destOrder, func(i, j int) bool {
		if maxSeq[destOrder[i]] != maxSeq[destOrder[j]] {
			return maxSeq[destOrder[i]] > maxSeq[destOrder[j]]
		}
		return destOrder[i] < destOrder[j]
	})
	return byDest, destSpelling, destOrder
}

// replacementEntryIsLive re-reads the operation row before a restore leg
// opens its backup. A false first result is a successful no-op: another revert
// or sweep already restored and consumed this exact entry, so the caller must
// not touch the destination again. The second result is the FRESH entry's
// normalized restore-pending kind ("" when not pending): the destination
// bytes are certified in place and only cleanup/consumption pend, so the
// caller must never use the backup path as a restore source for that entry —
// the occupant can be a foreign file after a collided consumption-failure
// re-arm (codex P2, PR#215 round 18). Wave-19: the kind tells the caller
// whether the cleanup retry may touch the backup path at all — the
// rearm-refused kind forbids every path operation against the unowned name.
func (r *Reverter) replacementEntryIsLive(ctx context.Context, op *models.BatchFileOperation, entry models.ReplacementEntry) (bool, string, error) {
	release := fsutil.SharedJournalLocks().Acquire(fmt.Sprintf("%d", op.ID))
	defer release()

	fresh, frErr := r.batchFileOpRepo.FindByID(ctx, op.ID)
	if frErr != nil {
		return false, "", fmt.Errorf("failed to re-read row before restoring on op %d: %w", op.ID, frErr)
	}
	if fresh == nil {
		return false, "", fmt.Errorf("failed to re-read row before restoring on op %d: row not found", op.ID)
	}
	gf, parseErr := models.ParseGeneratedFiles(fresh.GeneratedFiles)
	if parseErr != nil {
		return false, "", fmt.Errorf("failed to re-parse journal before restoring on op %d: %w", op.ID, parseErr)
	}

	// Keep all later cleanup/consumption decisions on the same fresh ledger
	// even when this particular snapshot entry has already disappeared. The
	// status matters too: the primary revert must not follow a stale snapshot
	// after another request has already completed the operation.
	op.GeneratedFiles = fresh.GeneratedFiles
	op.RevertStatus = fresh.RevertStatus
	for _, cur := range gf.Replacements {
		if cur.Destination == entry.Destination && cur.Backup == entry.Backup && cur.DestSeq == entry.DestSeq {
			return true, cur.PendingKind(), nil
		}
	}
	return false, "", nil
}

// consumeReplacementEntry removes one journaled entry from the operation
// row's ledger and persists it. The in-memory op is updated too so the
// cleanup that follows sees the post-restore journal.
func (r *Reverter) consumeReplacementEntry(ctx context.Context, op *models.BatchFileOperation, entry models.ReplacementEntry) error {
	// R15-1: serialize with every other row mutator and consume from the
	// FRESH row — never from a possibly-stale snapshot. Review 4960250562: the
	// merge additionally runs inside a BEGIN IMMEDIATE transaction so an apply
	// in ANOTHER process (which neither this process lock nor the distinct
	// per-destination .dlbusy marker orders against) records or retracts its
	// entries against the same committed ledger instead of a divergent Save.
	release := fsutil.SharedJournalLocks().Acquire(fmt.Sprintf("%d", op.ID))
	defer release()
	var finalBlob string
	var fnErr error
	txErr := r.batchFileOpRepo.UpdateJournalInTx(ctx, op.ID, func(current *models.BatchFileOperation) (models.GeneratedFilesJSON, bool, error) {
		gf, err := models.ParseGeneratedFiles(current.GeneratedFiles)
		if err != nil {
			fnErr = fmt.Errorf("failed to re-parse journal for consumption on op %d: %w", op.ID, err)
			return models.GeneratedFilesJSON{}, false, fnErr
		}
		kept := gf.Replacements[:0]
		removed := false
		for _, e := range gf.Replacements {
			if !removed && e.Destination == entry.Destination && e.Backup == entry.Backup && e.DestSeq == entry.DestSeq {
				removed = true
				continue
			}
			kept = append(kept, e)
		}
		if !removed {
			// Another consumer committed first. Its restore leg already installed
			// the bytes; persist nothing and adopt its ledger as the fresh view.
			finalBlob = current.GeneratedFiles
			return gf, false, nil
		}
		gf.Replacements = kept
		finalBlob = models.MarshalLedgerJSON(gf)
		return gf, true, nil
	})
	switch {
	case fnErr != nil:
		return fnErr
	case errors.Is(txErr, database.ErrNotFound):
		// Row vanished after the restore leg re-read it: the restore is retried
		// through the caller's re-arm path as before.
		return fmt.Errorf("failed to re-read row for consumption on op %d: row not found", op.ID)
	case txErr != nil:
		return fmt.Errorf("backup %s restored to %s but journal consumption failed for op %d: %w", entry.Backup, entry.Destination, op.ID, txErr)
	}
	// Sync the caller's in-memory view — partial restores must be visible to
	// this op's later passes or the consumed entry is retried against a
	// vanished backup (count-N flake).
	op.GeneratedFiles = finalBlob
	return nil
}

// NOTE: revert order drives safety, not exclusion: batch/scrape sorts ops
// by max journaled DestSeq descending, so a newer owner is always attempted
// first; if it succeeds its entries are consumed and the older op proceeds,
// and if it fails the entries remain visible and the older op is rejected.

// reverterSweepTimeout bounds the reverter's pre-revert targeted sweep
// (codex P2, PR#215 #discussion_r3808360868): the CLI's wave-8 pre-sweep
// already ran under its own 30s cap, but the IMMEDIATELY following
// RevertBatch/RevertScrape drove this sweep with the caller's UNBOUNDED ctx,
// so one stalled network filesystem hung the whole revert right after the
// bounded pre-sweep passed. Package-level (not const) so tests can shrink it.
var reverterSweepTimeout = 30 * time.Second

// reverterSweepDestinations is the targeted-sweep invocation seam:
// production wires the concrete sweeper method; tests substitute
// capture/blocking doubles to force the deadline and error legs
// deterministically (a wedged afero.ReadDir that never observes its context
// cannot be staged otherwise).
var reverterSweepDestinations = func(ctx context.Context, sweeper *ReplacementSweeper, dests []string) (int, error) {
	return sweeper.SweepDestinations(ctx, dests)
}

// preDestLockConsultHook is a coverage/test seam fired in the window
// BETWEEN the wave-50 pre-acquisition claim-ledger consult and the blocking
// dest-lock acquisition (wave-50, codex P2, PR#215 finding F1): with the
// consult running first, the wave-49 busy-retry leg below is reachable in
// tests only by recording an abandoned claim inside exactly that window.
// Production wires a no-op.
var preDestLockConsultHook = func(string) {}

// reverterSweepRoots is the root-directory invocation seam (wave-34, codex
// local review round 4, PR#215 finding F4): the direct-revert pre-sweep also
// scans the operations' Begin-persisted roots, exactly where a process dying
// between the destination move-aside and RecordReplacement strands the
// destination-adjacent backup its never-written journal entry cannot name
// for the destination-only sweep set. Production wires the concrete sweeper
// method; SwapReverterSweepForTest substitutes it together with the
// destinations seam so the whole pre-sweep surface shares one wedge/timeout
// discipline.
var reverterSweepRoots = func(ctx context.Context, sweeper *ReplacementSweeper, dirs []string) (int, error) {
	return sweeper.SweepDirs(ctx, dirs)
}

// opSweepRoots computes the pre-sweep DIRECTORY scope of one operation
// (wave-34, codex local review round 4, PR#215 finding F4): the
// Begin-persisted destination roots (gf.Roots) ∪ the journaled replacement
// destination directories. The destination-only sweep set (gf.Replacements
// dests) misses the crash window between the destination move-aside and
// RecordReplacement entirely: that window leaves NO journaled entry, so the
// stranded backup sits under a Begin root its sweep never scanned and the
// original bytes were never recovered, even though gf.Roots covers the
// window. An unparseable ledger contributes nothing — the pre-sweep's
// destination collection skips the op the same way.
func opSweepRoots(op *models.BatchFileOperation) []string {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var dirs []string
	add := func(d string) {
		if strings.TrimSpace(d) == "" {
			return
		}
		cleaned := filepath.ToSlash(filepath.Clean(d))
		if seen[cleaned] {
			return
		}
		seen[cleaned] = true
		dirs = append(dirs, cleaned)
	}
	for _, root := range gf.Roots {
		add(root)
	}
	for _, rep := range gf.Replacements {
		add(filepath.Dir(rep.Destination))
	}
	return dirs
}

// sweepJournaledDestinations runs the pre-revert targeted sweep over every
// destination journaled by the operations about to revert: crash-window
// restores land before the rejection/restore checks read destination state.
// Wave-34 (codex local review round 4, PR#215 finding F4): the sweep scope
// unions the operations' Begin-persisted roots (+ replacement destination
// dirs, opSweepRoots) through SweepDirs AFTER the unchanged destination set,
// so a stranded backup left by a process dying between the move-aside and
// RecordReplacement (no journaled entry at all) is seen by the orphan
// arbitration legs and healed instead of leaking past the revert.
// Best-effort — a sweeper failure never blocks the revert path.
//
// The sweep runs under the wave-8 bounded discipline (the same shape the
// CLI's runPreRevertReplacementSweep uses): SweepDestinations observes its
// context only BETWEEN directory scans — a stalled network filesystem blocks
// forever INSIDE afero.ReadDir where no context check can reach it — so the
// sweep runs in a goroutine behind a derived deadline and the caller selects
// on it. A sweep that outlives the budget is abandoned mid-flight: its
// goroutine stays parked on the wedged ReadDir until the filesystem answers
// (one goroutine per stuck revert — the accepted, bounded-leak tradeoff so
// the revert itself never wedges). The overrun is logged and the revert
// proceeds either way. On fast filesystems the sweep still completes fully
// before the revert reads destination state: external behavior is unchanged.
func (r *Reverter) sweepJournaledDestinations(ctx context.Context, ops []models.BatchFileOperation) {
	if r.sweeper == nil {
		return
	}
	dests := make([]string, 0, len(ops))
	var roots []string
	rootsSeen := map[string]bool{}
	for i := range ops {
		gf, err := models.ParseGeneratedFiles(ops[i].GeneratedFiles)
		if err != nil {
			continue
		}
		for _, rep := range gf.Replacements {
			dests = append(dests, rep.Destination)
		}
		// Wave-34 (finding F4): the operations' roots (Begin-persisted,
		// covering the pre-RecordReplacement crash window) join the sweep
		// scope alongside the journaled destinations.
		for _, dir := range opSweepRoots(&ops[i]) {
			if rootsSeen[dir] {
				continue
			}
			rootsSeen[dir] = true
			roots = append(roots, dir)
		}
	}
	if len(dests) == 0 && len(roots) == 0 {
		return
	}

	sweepCtx, cancel := context.WithTimeout(ctx, reverterSweepTimeout)
	// Buffered so an abandoned sweep (deadline leg below) never parks on the
	// send after the caller has moved on.
	sweepDests := reverterSweepDestinations
	sweepRoots := reverterSweepRoots
	done := make(chan error, 1)
	go func() {
		// The destination sweep runs FIRST (its arbitration set and ordering
		// are the pre-wave-34 contract — unchanged); the roots sweep then
		// heals the roots-only leftovers (finding F4). Each leg is
		// best-effort; the FIRST error surfacing keeps the caller's failure
		// log exactly as before.
		var firstErr error
		if len(dests) > 0 {
			if _, err := sweepDests(sweepCtx, r.sweeper, dests); err != nil {
				firstErr = err
			}
		}
		if len(roots) > 0 {
			if _, err := sweepRoots(sweepCtx, r.sweeper, roots); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		done <- firstErr
	}()
	select {
	case err := <-done:
		// Happy path: the sweep answered inside its budget.
		if err != nil {
			logging.Warnf("pre-revert replacement sweep failed: %v (continuing with revert)", err)
		}
	case <-sweepCtx.Done():
		logging.Warnf("pre-revert replacement sweep over %d destination(s) exceeded %s budget; continuing with revert", len(dests), reverterSweepTimeout)
	}
	// Called on EVERY path: the happy path releases the timer immediately; on
	// the deadline leg the context is already spent and cancel is a no-op.
	cancel()
}

// checkDestBlocking applies the newcomer/interleave rule against the LIVE
// journal for one destination. Caller holds the destination lock. Its
// DestKey comparisons inherit the same POSIX-literal/Windows-separator policy;
// POSIX journals use `/` spellings and do not rely on `\\` translation.
func (r *Reverter) checkDestBlocking(ctx context.Context, op *models.BatchFileOperation, dest string, minOwn int64) error {
	rows, qErr := r.batchFileOpRepo.FindOperationsByDestination(ctx, dest)
	if qErr != nil {
		return fmt.Errorf("failed to inspect destination journal for %s: %w", dest, qErr)
	}
	for i := range rows {
		row := &rows[i]
		if row.ID == op.ID || row.RevertStatus == models.RevertStatusReverted {
			continue
		}
		rowGf, pErr := models.ParseGeneratedFiles(row.GeneratedFiles)
		if pErr != nil {
			continue
		}
		for _, e := range rowGf.Replacements {
			if fsutil.DestKey(e.Destination) != fsutil.DestKey(dest) {
				continue
			}
			// Newer owner above the op's chain, or a foreign entry INTERLEAVED
			// strictly inside (minOwn, ...) — either way an op-granular restore
			// would cross that operation's still-applied bytes (R3-1).
			if e.DestSeq > minOwn {
				return &NewerAppliedDestError{Destination: dest, NewerOpID: row.ID, NewerMovieID: row.MovieID}
			}
		}
	}
	return nil
}

// restoreCopyNonce uniquifies the staged copy path for a destination restore.
var restoreCopyNonce atomic.Uint64

// rearmNextOrdinal supplies strictly-increasing ordinals to restaged re-arm
// names (a named func so the coverage gate sees the pin test).
var rearmNextOrdinal = func() uint64 { return rearmCopyNonce.Add(1) }

// rearmCopyNonce uniquifies the exclusively-staged copy path for the backup
// re-arm (journal-consumption compensation).
var rearmCopyNonce atomic.Uint64

// rearmStagingSuffix names the transient staged re-arm copy next to its
// backup — destination-adjacent like the `.rstr` restore staging, but a
// distinct marker: it must never match the sweeper's `.dlbak.<16hex>`
// ownership grammar (the suffix's non-hex letters keep it out).
const rearmStagingSuffix = ".dlrarm"

// rearmPublishFn is the publish seam behind copyRearmSourceBytes (same
// discipline as restoreStagingOwnershipFn): production publishes through
// fsutil.PublishNoReplace; tests record invocation order against the
// pre-publish metadata seams and replay the typed publish error classes
// (the ErrPublishCompleted compensation leg included).
var rearmPublishFn = fsutil.PublishNoReplace

// publishStagedBoundInfoFn is the bound-publish seam behind
// copyRestoreBytesPublish (same discipline as rearmPublishFn): production
// publishes through fsutil.PublishStagedBoundInfo; tests replay wave-61's
// completed-with-identity outcome (the ENOSYS-times-skipped leg on
// AIX/Solaris/illumos, where stagedHandleChtimes answers ENOSYS and r12
// refuses the name-based fallback) without the cross-package fd-times
// plumbing.
var publishStagedBoundInfoFn = fsutil.PublishStagedBoundInfo

// restoreOpenReplacementSource opens a journaled restore backup for reading
// with each platform's strongest protection against a final-component
// symlink swap between the Lstat gate and the open. The default passes the
// platform's no-follow flag through afero.OsFs to os.OpenFile (see
// restore_source_nofollow_unix.go / restore_source_nofollow_other.go); the
// Windows build replaces this at init with a reparse-point handle open (see
// restore_source_nofollow_windows.go), mirroring the downloader's wave-7
// rollback restore open.
var restoreOpenReplacementSource = openRestoreSourceNoFollow

// openRestoreSourceNoFollow is the POSIX/default restore source open: OsFs
// forwards restoreSourceNoFollow to os.OpenFile, while MemMapFs ignores the
// unknown flag bit and relies on the caller's Lstat gate.
func openRestoreSourceNoFollow(fsys afero.Fs, backup string) (afero.File, error) {
	return fsutil.OpenRestoreSourceNoFollow(fsys, backup, refuseRestoreSource)
}

// restoreStagingOwnershipFn forwards the history restore path to the wave-7
// fsutil ownership helper behind a package seam (same discipline as the
// downloader's rollback restore): POSIX tests record the requested uid/gid
// hand-off without kernel privileges. wave-29 (codex P1, PR#215): the helper
// and this seam take the OPEN STAGING HANDLE — the ownership hand-off is
// fchown-scoped, never a path operation on the staged name. The helper itself
// is NOT duplicated here — this is only the observation point.
var restoreStagingOwnershipFn = fsutil.RestoreStagingOwnership

// lstatRestoreSource describes a restore source without following its final
// path component when the injected filesystem supports afero.Lstater. Afero's
// MemMapFs has no symlink model; its regularity check still runs before
// opening, while production OsFs delegates to os.Lstat. The sweeper also uses
// it to classify a DESTINATION without following: a dangling symlink is an
// existing directory entry, never the restore-able absent state Stat reports.
func lstatRestoreSource(fs afero.Fs, backup string) (info os.FileInfo, err error) {
	return fsutil.LstatIfPossible(fs, backup)
}

// restoreOSPath converts a possibly slash-normalized absolute path (journal
// spellings, sweepSlash/DestKey-derived keys, filepath.ToSlash'd sweep
// enumeration paths) into OS-native separator form BEFORE it reaches an OS
// call. Windows legacy journals retain either separator spelling, and the
// separator forms diverge downstream: afero's MemMapFs indexes filepath.Clean'd
// names while its Chmod performs a RAW map lookup, so a slash-form path misses
// the just-installed entry on the Windows runner ("chmod <path>: file does not
// exist"), and fsutil.ReplaceFile's native MoveFileEx receives the path
// verbatim. The leg follows the same fsutil.PathBackslashesAreSeparators seam
// DestKey/foldKeyedLock use, instead of a build tag, so the Windows posture is
// decidable in tests on any host; on POSIX the default posture is a no-op so
// literal-backslash filenames stay byte-exact. The conversion leg is
// filepath.FromSlash's Windows expansion spelled as strings.ReplaceAll —
// FromSlash itself is a compile-time no-op on POSIX builds and could never
// expose the Windows branch to a cross-host unit test.
func restoreOSPath(p string) string {
	if fsutil.PathBackslashesAreSeparators {
		return strings.ReplaceAll(p, "/", "\\")
	}
	return p
}

// copyRestoreBytes restores the backup bytes onto dest WITHOUT consuming the
// backup file: bytes are staged adjacent and swapped in with replace-aware
// rename; the caller removes the backup before consuming its journal entry.
// Replace semantics are the reverter's: undo puts old bytes over whatever the
// destination currently holds (a chained restore replaces the newer link).
//
//nolint:unused // test-facing error-only shape pinned across waves 7–30; production restore legs ride the wave-31 identity variant.
func copyRestoreBytes(fs afero.Fs, backup, dest string) error {
	_, err := copyRestoreBytesIdentity(fs, backup, dest)
	return err
}

// copyRestoreBytesIdentity is copyRestoreBytes with the restored object's
// publish-time identity handed back (wave-31, codex local round 1, PR#215
// finding L1): the caller revalidates that dest still names THAT object
// before any backup deletion or journal consumption runs.
//
//nolint:unused // test-facing identity shape; production restore legs ride the wave-62 facts variant (copyRestoreBytesIdentityFacts) which authenticates the opened backup against the journaled arm-time facts before any bytes reach dest.
func copyRestoreBytesIdentity(fs afero.Fs, backup, dest string) (restoredDestIdentity, error) {
	return copyRestoreBytesPublish(fs, backup, dest, fsutil.ReplaceFile, false, nil)
}

// copyRestoreBytesNoReplace is copyRestoreBytes whose staged publish NEVER
// replaces an occupied destination — the sweep's MISSING-destination restore
// (its Lstat-ENOENT classification proved dest absent). Wave-16 (codex P2):
// the pre-wave-16 plain replace destroyed a foreign writer's bytes when it
// claimed the destination in the classify→publish window, then the sweep
// removed the backup and consumed the journal entry — the racer's bytes
// ended up backed up NOWHERE and unrecoverable. A collision drops the staged
// copy and returns the typed fsutil.ErrPublishCollision through the "swap
// staged restore" wrap; every sweep caller lands errors on its kept/warn leg
// (backup retained, journal entry unconsumed), exactly the conservative
// posture the window demands.
//
// Wave-17 (codex P2): a no-replace-UNSUPPORTED volume (typed
// fsutil.ErrPublishNoReplaceUnsupported — FAT/exFAT, where neither
// renameat2 nor hard links exist) maps onto the SAME kept/warn leg: the
// restore refuses rather than falling back to replacing semantics, the
// backup stays retained, and the journal entry stays unconsumed.
func copyRestoreBytesNoReplace(fs afero.Fs, backup, dest string) error {
	_, err := copyRestoreBytesNoReplaceIdentity(fs, backup, dest)
	return err
}

// copyRestoreBytesNoReplaceIdentity is copyRestoreBytesNoReplace with the
// restored object's publish-time identity handed back (wave-31): the sweep's
// restore-and-consume leg revalidates dest against it before the backup
// removals and journal consumptions below ever run.
// copyRestoreBytesNoReplaceIdentityFacts is copyRestoreBytesNoReplaceIdentity
// with the journaled entry's arm-time facts threaded in (wave-62, finding F1):
// the sweep's armed restore-and-consume leg authenticates the opened backup
// against the wave-25-stamped facts BEFORE any bytes reach dest. See
// copyRestoreBytesIdentityFacts for the refusal posture.
func copyRestoreBytesNoReplaceIdentityFacts(fs afero.Fs, backup, dest string, entry *models.ReplacementEntry) (restoredDestIdentity, error) {
	return copyRestoreBytesPublish(fs, backup, dest, fsutil.PublishNoReplace, true, entry)
}

func copyRestoreBytesNoReplaceIdentity(fs afero.Fs, backup, dest string) (restoredDestIdentity, error) {
	return copyRestoreBytesPublish(fs, backup, dest, fsutil.PublishNoReplace, true, nil)
}

// copyRestoreBytesIdentityFacts is copyRestoreBytesIdentity with the
// journaled entry's arm-time facts threaded in (wave-62, codex P2, PR#215
// finding F1): the opened backup is authenticated AGAINST the wave-25-
// stamped facts (dev/ino consistency + size/mtime) BEFORE any bytes reach
// dest — a foreign file swapped onto the backup name after the journal
// write used to land at dest (the removal-side quarantine refused only the
// unlink). Mismatch refuses up front: dest untouched, entry live, foreign
// bytes preserved. A nil entry keeps the legacy pathname posture.
func copyRestoreBytesIdentityFacts(fs afero.Fs, backup, dest string, entry *models.ReplacementEntry) (restoredDestIdentity, error) {
	return copyRestoreBytesPublish(fs, backup, dest, fsutil.ReplaceFile, false, entry)
}

func copyRestoreBytesPublish(fs afero.Fs, backup, dest string, publish func(afero.Fs, string, string) error, noReplace bool, entry *models.ReplacementEntry) (restoredDestIdentity, error) {
	dest = restoreOSPath(dest)
	src, _, openedInfo, err := fsutil.OpenVerifiedRegularFile(fsutil.OpenVerifiedRegularFileSpec{
		FS:            fs,
		Path:          backup,
		OpenFn:        restoreOpenReplacementSource,
		KindLabel:     "backup",
		OpenErrPrefix: "read backup",
		StatErrPrefix: "stat opened backup",
		Refuse:        refuseRestoreSource,
	})
	if err != nil {
		return restoredDestIdentity{}, err
	}
	defer func() { _ = src.Close() }()

	if entry != nil && entry.BackupFactsStamped() {
		if openedInfo.Size() != entry.BackupSize || openedInfo.ModTime().Unix() != entry.BackupModUnix {
			return restoredDestIdentity{}, refuseRestoreSource(backup, fmt.Sprintf("occupant identity mismatch — journaled %d bytes @ %d, found %d bytes @ %d", entry.BackupSize, entry.BackupModUnix, openedInfo.Size(), openedInfo.ModTime().Unix()))
		}
	}

	var verifySHA func(string) error
	if entry != nil && entry.BackupSHA256 != "" {
		verifySHA = func(streamed string) error {
			if streamed != entry.BackupSHA256 {
				return refuseRestoreSource(backup, fmt.Sprintf("backup sha256 mismatch — journaled %s, streamed %s", entry.BackupSHA256, streamed))
			}
			return nil
		}
	}

	published, publishedSum, err := fsutil.StreamVerifiedStaged(fsutil.StreamVerifiedStagedSpec{
		FS:                      fs,
		Src:                     src,
		Dest:                    dest,
		Suffix:                  ".rstr",
		Mode:                    openedInfo.Mode().Perm(),
		NextOrdinal:             func() uint64 { return restoreCopyNonce.Add(1) },
		BufferSize:              256 * 1024,
		ComputeSHA256:           true,
		VerifySHA256:            verifySHA,
		ApplyMetadataFrom:       openedInfo,
		RestoreOwnershipFn:      restoreStagingOwnershipFn,
		Publish:                 publish,
		NoReplace:               noReplace,
		PublishBoundInfoFn:      publishStagedBoundInfoFn,
		AcceptCompletedWithInfo: true,
		Labels: fsutil.StagedStreamErrorLabels{
			StageOpen: "stage restore open",
			Copy:      "stage restore copy",
			Identity:  "stage restore identity",
			Times:     "stage restore times",
			Close:     "stage restore close",
			Swap:      "swap staged restore",
			LogPrefix: "replacement restore: ",
		},
	})
	if err != nil {
		return restoredDestIdentity{}, err
	}
	return restoredDestIdentityFromContent(published, publishedSum), nil
}

func openRearmSource(fs afero.Fs, dest string) (afero.File, error) {
	src, _, _, err := fsutil.OpenVerifiedRegularFile(fsutil.OpenVerifiedRegularFileSpec{
		FS:            fs,
		Path:          dest,
		OpenFn:        restoreOpenReplacementSource,
		KindLabel:     "destination",
		OpenErrPrefix: fmt.Sprintf("re-arm source %s", dest),
		StatErrPrefix: fmt.Sprintf("stat opened re-arm source %s", dest),
		Refuse:        refuseRestoreSource,
	})
	return src, err
}

func copyRearmSourceBytes(fs afero.Fs, src io.Reader, backup string, info os.FileInfo) error {
	if err := fs.MkdirAll(filepath.Dir(backup), config.DirPerm); err != nil {
		return fmt.Errorf("re-arm create backup directory: %w", err)
	}
	mode := os.FileMode(config.FilePerm)
	if info != nil {
		mode = info.Mode().Perm()
	}
	_, _, err := fsutil.StreamVerifiedStaged(fsutil.StreamVerifiedStagedSpec{
		FS:                 fs,
		Src:                src,
		Dest:               backup,
		Suffix:             rearmStagingSuffix,
		Mode:               mode,
		NextOrdinal:        rearmNextOrdinal,
		ApplyMetadataFrom:  info,
		RestoreOwnershipFn: restoreStagingOwnershipFn,
		Publish:            func(fsys afero.Fs, s, d string) error { return rearmPublishFn(fsys, s, d) },
		NoReplace:          true,
		PublishBoundInfoFn: func(sp fsutil.StagedPublish) (os.FileInfo, error) {
			return nil, fsutil.PublishStagedBound(sp)
		},
		Labels: fsutil.StagedStreamErrorLabels{
			StageOpen: fmt.Sprintf("re-arm staging backup %s", backup),
			Copy:      fmt.Sprintf("re-arm copy bytes for %s", backup),
			Identity:  fmt.Sprintf("re-arm stage backup identity %s", backup),
			Times:     fmt.Sprintf("re-arm stage backup times %s", backup),
			Close:     fmt.Sprintf("re-arm close backup %s", backup),
			Swap:      fmt.Sprintf("re-arm install backup %s", backup),
			LogPrefix: "replacement re-arm: ",
		},
	})
	if err != nil {
		return err
	}
	fsutil.SetHiddenAttribute(fs, backup)
	return nil
}

// maxJournalSeq reports the highest journaled destination sequence on an
// operation (0 when it carries no journal), used to order batch reverts in
// true reverse replace order.
func maxJournalSeq(op *models.BatchFileOperation) int64 {
	gf, err := models.ParseGeneratedFiles(op.GeneratedFiles)
	if err != nil {
		return 0
	}
	var max int64
	for _, e := range gf.Replacements {
		if e.DestSeq > max {
			max = e.DestSeq
		}
	}
	return max
}
