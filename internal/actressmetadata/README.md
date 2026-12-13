# Offline metadata providers

`SnapshotProvider` reads one immutable [evidence snapshot](../actresscache/README.md)
for one source namespace. `NewSnapshotProvider` validates the namespace.
`NewR18DevSnapshotProvider` fixes it to `r18dev`. Both [name sync](../actressnamesync/README.md)
and [scrape review](../scrapeevidence/README.md) use the R18 provider. Create a
new provider to read a different snapshot. Existing readers keep the old one.

`Provider.LookupEvidence` takes a context and a `Query`. Set exactly one field:

- `Reference` identifies a record by its exact source namespace and opaque ID.
- `Claim` identifies an external ID by its exact namespace and value. The lookup
  checks all owners in the snapshot before it filters by provider source. A
  conflict across sources remains ambiguous.

Invalid queries return an error. A successful lookup returns a `Result`:

| `Outcome` | Meaning |
| --- | --- |
| `no_snapshot` | The provider has no snapshot. |
| `unmatched` | No record matches within the provider source. This includes an empty snapshot. |
| `ambiguous` | Multiple source keys claim the external ID. The result omits competing records. |
| `evidence_available` | The result contains an owned copy of the matching evidence. |

Every result with a snapshot includes its `SnapshotDigest`. The provider does
not verify the importer's claims, judge freshness, or fetch live metadata.
Matching names or digits do not establish equivalence between R18 and DMM IDs.
Evidence alone cannot authorize a change to a local actor.
