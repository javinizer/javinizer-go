# Genre Management

Javinizer Go provides a database-backed genre replacement system to customize genre names from scrapers.

## Overview

Different scrapers may use different genre names for the same concept. Genre replacements allow you to normalize these into your preferred terminology.

### Why Use Genre Replacements?

- **Consistency**: Unify genre names across different scrapers
- **Clarity**: Replace abbreviated or unclear genre names
- **Preference**: Use terminology that makes sense to you
- **Organization**: Better filtering and searching in media libraries

## Configuration

Genre replacement is a SQLite-backed feature toggled under `metadata.genre_replacement` in `configs/config.yaml`:

```yaml
metadata:
  # Genre replacement/normalization database (SQLite-backed)
  genre_replacement:
    enabled: true
    auto_add: true  # Automatically add new genres with identity mapping (genre -> genre)
```

| Key | Default | Description |
|-----|---------|-------------|
| `enabled` | `true` | Master switch. When `false`, genres pass through unchanged even if replacements exist in the database. |
| `auto_add` | `true` | When a scraped genre has no explicit replacement, persist it as an identity mapping (`genre → genre`) so it is cached and ready to edit later via the CLI, API, or SQL. |

Both settings default to `true`. Disable `enabled` to bypass replacement without deleting your mappings. For one scrape, use `javinizer scrape IPX-535 --force --no-genre-replacement` or `--genre-replacement` to override the setting. Raw [JSON output](./15-cli-json-output.md) skips aggregation and genre replacement.

> **Note:** Genre replacement is distinct from word replacement. Word replacements (`metadata.word_replacement`, disabled by default) replace text across all text fields **and each genre token**, and run *before* genre replacement. Entries have a `match_mode`: `literal` (default) or `wildcard`. Literal entries without `*` match as plain substrings; literal entries containing `*` (the censor character) match as whole tokens; wildcard entries treat `?`/`？` as a one-or-more run of the censor-glyph class (`*`, `＊`, `○`, `◯`, `〇`, `●`, `×`, `✕`, `✖`), bounded as whole tokens like `*` entries (#228). Everything else in a wildcard pattern is literal — no regex/class syntax. Note a wildcard entry with no sentinel matches token-bounded (not substring), so flipping a literal entry to wildcard can TIGHTEN matching — a candidate match is rejected when immediately preceded or followed by `*` or a Latin-script letter (#106/#227) — see the [`word` command](./03-cli-reference.md#word) and [Metadata Management Defaults](./02-configuration.md#metadata-management-defaults). See [How It Works](#how-it-works) for the full pipeline.

## Commands

The `genre` command manages replacements stored in the database. Run `javinizer genre --help` to see all subcommands.

### Add Replacement

```bash
javinizer genre add <original> <replacement>
```

Upserts a mapping. Running `add` on an `original` that already exists updates its `replacement`.

**Examples:**
```bash
javinizer genre add "Blow" "Blowjob"
javinizer genre add "Creampie" "Cream Pie"
javinizer genre add "Beautiful Girl" "Beauty"
```

### List Replacements

```bash
javinizer genre list
```

**Output:**
```
=== Genre Replacements ===
Original                       → Replacement
-----------------------------------------------------------------
Blow                           → Blowjob
Creampie                       → Cream Pie
Beautiful Girl                 → Beauty

Total: 3 replacements
```

If no replacements are configured, it prints `No genre replacements configured`.

### Remove Replacement

```bash
javinizer genre remove <original>
```

**Example:**
```bash
javinizer genre remove "Blow"
```

### Export Replacements

```bash
javinizer genre export [output.json]
```

Writes all replacements as a JSON array sorted by `original`. With no file argument, the JSON is written to stdout; with an argument, it is written to that file.

```bash
# Print to stdout
javinizer genre export

# Save to a file (e.g. for backup or transfer)
javinizer genre export genre-replacements.json
```

The export format matches the import format — a JSON array of objects with `original` and `replacement` (plus `id`, `created_at`, `updated_at` metadata):

```json
[
  {
    "id": 1,
    "original": "Blow",
    "replacement": "Blowjob",
    "created_at": "2026-01-01T00:00:00Z",
    "updated_at": "2026-01-01T00:00:00Z"
  }
]
```

### Import Replacements

```bash
javinizer genre import <input.json>
```

For a portable import, supply only `original` and `replacement`. The CLI passes exported IDs and timestamps to the database. An ID from another installation can collide with a different row. To strip these fields from an export, run `jq 'map({original, replacement})' genre-replacements.json > portable.json`.

```json
[
  {"original": "Blow", "replacement": "Blowjob"},
  {"original": "Creampie", "replacement": "Cream Pie"}
]
```

Import is idempotent and merge-friendly:

- **Skipped** — an entry whose `original` *and* `replacement` already match an existing row (no-op).
- **Imported** — a new entry, or an existing `original` whose `replacement` differs (upsert updates the replacement).
- **Errors** counts rows that failed to save. The command continues and can exit successfully with a nonzero error count. Check the summary.

```bash
javinizer genre import genre-replacements.json
# Imported: 2, Skipped: 0, Errors: 0
```

An empty array (`[]`) is rejected with an error; invalid JSON fails with `failed to parse JSON`.

## How It Works

1. **Storage**: Replacements stored in the SQLite database (`genre_replacements` table).
2. **Caching**: Loaded into an in-memory map when the aggregator's genre processor initializes, and reloaded on demand (e.g. after API mutations invalidate the cache).
3. **Application**: Applied per genre token during metadata aggregation, **after** word replacement and **before** the ignore filter. Gated by `metadata.genre_replacement.enabled` — when disabled, tokens pass through unchanged.
4. **Auto-add**: When `auto_add: true`, any token without an explicit mapping is persisted as an identity mapping so it is available to edit later.
5. **Persistence**: Survives across restarts. No CSV files are involved.

### Processing Flow

```
Scraper → Original Genres → Apply Word Replacements → Apply Genre Replacements → Apply Ignore Filter → Final Genres
```

- **Word replacements** (optional, `metadata.word_replacement`) normalize each token first (substring for plain entries, whole-token for `*` entries — see above).
- **Genre replacements** then map the resulting token via an exact, case-sensitive lookup.
- **Ignore filter** (`metadata.ignore_genres`) drops matching tokens last.

Example (with `genre_replacement.enabled: true`):
```
R18.dev returns: ["Blow", "Creampie", "Solowork"]
                    ↓ (Apply word replacements — none here)
After word pass:  ["Blow", "Creampie", "Solowork"]
                    ↓ (Apply genre replacements)
After replacement: ["Blowjob", "Cream Pie", "Solowork"]
                    ↓ (Apply ignore filter — none here)
Final genres:     ["Blowjob", "Cream Pie", "Solowork"]
```

## Common Replacements

### Normalize Abbreviations

```bash
javinizer genre add "3P" "Threesome"
javinizer genre add "4P" "Foursome"
javinizer genre add "POV" "Point of View"
```

### Fix Inconsistent Names

```bash
javinizer genre add "Big Tits" "Big Breasts"
javinizer genre add "Busty" "Big Breasts"
javinizer genre add "Large Breasts" "Big Breasts"
```

### Simplify Long Names

```bash
javinizer genre add "Beautiful Girl" "Beauty"
javinizer genre add "Slender Figure" "Slender"
```

### Personal Preference

```bash
javinizer genre add "Solowork" "Solo"
javinizer genre add "Hi-Vision" "HD"
```

## Combining with Ignore Filter

You can combine genre replacements with the ignore filter in `configs/config.yaml`:

```yaml
metadata:
  ignore_genres:
    - "Uncensored"
    - "VR"
    - "Sample"
```

**Processing order:**
1. Apply word replacements (if enabled)
2. Apply genre replacements
3. Apply ignore filter

> The ignore filter is applied to the *replaced* name, so ignore a genre by the name it becomes after replacement, not the original scraper name.

### Regex Support

`ignore_genres` accepts both exact strings and regex patterns. A pattern is treated as regex when it contains regex metacharacters or `^`/`$` anchors; plain strings use exact, case-sensitive matching. Use `(?i)` for case-insensitive regex.

```yaml
metadata:
  ignore_genres:
    - "Sample"           # Exact match
    - "^Featured"        # Starts with "Featured"
    - ".*mosaic.*"       # Contains "mosaic"
    - "^(HD|4K|VR)"      # Starts with HD, 4K, or VR
    - "(?i)uncensored"   # Case-insensitive match for "uncensored"
```

An invalid regex produces a warning. The ignore filter still checks the pattern text for an exact match.

## HTTP API

Genre replacements can also be managed through the REST API (authentication required). All routes are prefixed with `/api/v1`:

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/genres` | List all genres in the database |
| `GET`, `POST`, `PUT`, `DELETE` | `/api/v1/genres/ignored` | List, add, replace, or remove ignore rules |
| `GET`, `POST`, `PUT`, `DELETE` | `/api/v1/genres/favorites` | List, add, replace, or remove favorite genres |
| `GET` | `/api/v1/genres/replacements` | List genre replacements |
| `POST` | `/api/v1/genres/replacements` | Create a genre replacement |
| `PUT` | `/api/v1/genres/replacements` | Update a genre replacement |
| `DELETE` | `/api/v1/genres/replacements` | Delete a genre replacement |
| `GET` | `/api/v1/genres/replacements/export` | Export genre replacements |
| `POST` | `/api/v1/genres/replacements/import` | Import genre replacements |

Replacement changes through the API invalidate the running server's cache. A new aggregation uses the updated mappings. Cached movies do not change retroactively. See [API Reference — Genres & Words](./07-api-reference.md#genres--words) for request/response details.

## Tips

1. **Case-sensitive**: "Blow" and "blow" are different — replacements use an exact, case-sensitive lookup.
2. **Exact match**: Partial matches don't work. Replace the full token, or use the regex-capable ignore filter to drop by pattern.
3. **Update existing**: Running `add` on an existing `original` updates the replacement.
4. **Batch setup**: Add all your preferences before processing large libraries, or bulk-load them with `genre import`.
5. **Backup/transfer**: Back up `data/javinizer.db`, or use `javinizer genre export replacements.json` to produce a portable JSON file you can version-control or `genre import` on another machine.

## Workflow Example

### Initial Setup

```bash
# Initialize
javinizer init

# Add preferred genre names
javinizer genre add "Blow" "Blowjob"
javinizer genre add "Creampie" "Cream Pie"
javinizer genre add "3P" "Threesome"
javinizer genre add "Beautiful Girl" "Beauty"

# Verify
javinizer genre list
```

### Bulk Load from JSON

```bash
# From a previously exported file or a hand-authored one
javinizer genre import my-genres.json
# Imported: 4, Skipped: 0, Errors: 0

javinizer genre list
```

### Test with Scraping

```bash
# Refresh metadata even if the movie is cached
javinizer scrape IPX-535 --force

# Check genres in output - should show replaced names
```

### Apply to Library

```bash
# Preview with fresh metadata instead of previously cached genres
javinizer sort ~/Videos --force-refresh --dry-run

# Apply the same settings
javinizer sort ~/Videos --force-refresh
```

## Migration from PowerShell Javinizer

The PowerShell version used CSV files (`jvGenres.csv`). Javinizer Go is database-only — there are no CSV settings in the config, so the CSV file is not read directly. Convert the CSV to a JSON array and load it with `genre import`.

### Convert and Import

If `jvGenres.csv` is a two-column `Original,Replacement` file (with a header row), convert it to the import format:

```bash
# Python 3 handles quoted commas, quotes, and Windows line endings.
python3 - <<'PY' > genres.json
import csv, json, sys

with open('jvGenres.csv', encoding='utf-8-sig', newline='') as csv_file:
    rows = csv.DictReader(csv_file)
    json.dump([{'original': r['Original'], 'replacement': r['Replacement']}
               for r in rows if r['Original']], sys.stdout, ensure_ascii=False)
PY

# Import into the database
javinizer genre import genres.json
```

### Manual Migration (Small Sets)

For a handful of entries, add them directly:

```bash
javinizer genre add "Original" "Replacement"
```

Either way, verify with `javinizer genre list` afterwards.

## Database Details

Genre replacements are stored in the `genre_replacements` table. The schema created by the baseline migration (`internal/database/migrations/000001_baseline.sql`):

```sql
CREATE TABLE IF NOT EXISTS genre_replacements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    original TEXT NOT NULL,
    replacement TEXT NOT NULL,
    created_at DATETIME,
    updated_at DATETIME
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_genre_replacements_original ON genre_replacements(original);
```

Uniqueness on `original` is enforced by the `idx_genre_replacements_original` index, which is why `add` upserts rather than duplicating rows.

### Manual Database Queries

```bash
# View all replacements (using sqlite3)
sqlite3 data/javinizer.db "SELECT original, replacement FROM genre_replacements;"

# Add via SQL
sqlite3 data/javinizer.db "INSERT INTO genre_replacements (original, replacement, created_at, updated_at) VALUES ('Test', 'TestReplacement', datetime('now'), datetime('now'));"
```

> Use the API to update a running server. CLI and SQL edits change the database but do not clear another process's in-memory cache. Restart the server to reload those changes.

## Troubleshooting

### Replacement Not Applied

1. **Check `enabled`**: Confirm `metadata.genre_replacement.enabled: true` in your config.
2. **Check spelling**: Ensure an exact, case-sensitive match.
3. **Verify added**: Run `javinizer genre list`.
4. **Re-scrape**: Run `javinizer scrape IPX-535 --force` with the movie ID you want to refresh.
5. **Check source**: Verify the scraper returns that genre token.

### Lost Replacements

- Replacements live in the database.
- If the database is deleted, replacements are lost.
- Back up `data/javinizer.db`, or run `javinizer genre export replacements.json` periodically.

### Too Many Replacements

- Set `metadata.genre_replacement.auto_add: false` to stop creating identity mappings.
- Remove unused entries with `javinizer genre remove <original>` or the API.

---

**Next**: [Database Schema](./06-database-schema.md)
