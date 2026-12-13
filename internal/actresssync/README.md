# Offline actress sync selection

`actresssync.Options.ValidateSelection` checks local actress IDs before the
repository reads actor rows. It returns an error for an invalid selection.
It does not load evidence, select source records, or authorize a name change.

## Identity and ownership boundary

Pass a nonempty slice of unique, positive local actor IDs. An empty slice never
means all actors. IDs identify local rows, not DMM or R18 source records.

`ActressRepository.ReviewOfflineNameSync` pairs each local ID with an explicit
source key. The repository rejects empty, duplicate, or oversized source keys.
It checks actor eligibility and fresh evidence before it returns proposals.
The [confirmed batch repository](../database/ACTRESS_NAME_SYNC.md) revalidates
those proposals on submission. A valid selection is not a confirmation.

## Where authoritative references will come from

The [R18 dump adapter](../actresscache/sources/r18dump/README.md) emits `r18dev`
source IDs, not DMM claims. Neither matching digits nor matching names prove
that a source record belongs to a local actor. The [catalog workflow](../../docs/19-offline-actress-name-sync.md)
requires the user to select and confirm the exact association for one update.

## Bounded, deterministic, offline behavior

Set `Now` to a nonzero time, `MaxAge` to a positive duration, and `MaxActors`
to a value between 1 and `MaxSelection` (500). `ValidateSelection` rejects a
larger limit rather than reducing it. The number of IDs cannot exceed `MaxActors`.

The repository evaluates freshness against the source observation time. It
accepts the exact age limit and rejects older or future observations. The
selection validator itself checks only the options and IDs.
