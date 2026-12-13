# CLI Reference

Complete command-line interface reference for Javinizer Go.

## Table of Contents

- [Global Flags](#global-flags)
- [Commands](#commands)
  - [init](#init)
  - [scrape](#scrape)
  - [sort](#sort)
  - [update](#update)
  - [dump](#dump)
  - [tui](#tui)
  - [actress](#actress)
  - [genre](#genre)
  - [tag](#tag)
  - [token](#token)
  - [word](#word)
  - [logs](#logs)
  - [history](#history)
  - [config](#config)
  - [profile](#profile)
  - [version](#version)
  - [upgrade](#upgrade)
  - [app](#app)
  - [web](#web)
  - [info](#info)
  - [completion](#completion)
- [Common Workflows](#common-workflows)
- [Examples](#examples)

## Global Flags

Run `javinizer <command> --help` or `javinizer help <command>` for command-specific flags. For nested commands, include the subcommand, for example `javinizer actress credit add --help`.

```bash
--config string   # Path to config file (default "configs/config.yaml")
--verbose, -v     # Enable debug logging
--help, -h        # Show help for any command
--version         # Print version and exit (root command only; not available on subcommands)
```

An explicit `--config` takes precedence over `JAVINIZER_CONFIG`.

### Custom Config Example

```bash
javinizer --config ~/my-config.yaml scrape IPX-535
```

### Verbose Logging

Enable debug-level logging to troubleshoot issues:

```bash
javinizer -v scrape IPX-535
javinizer --verbose sort ~/Videos
```

The `--verbose` flag overrides the `logging.level` setting in your config file and sets it to `debug` for that command only.

## Commands

### `init`

Initialize Javinizer configuration and database.

```bash
javinizer init
```

**What it does:**
1. Loads the selected configuration or defaults.
2. Creates the database directory and initializes the database, including migrations.
3. Saves a sparse configuration file. Settings that match the defaults can be absent from the YAML.

**Output:**
```
Initializing Javinizer...
✅ Created data directory: data
✅ Initialized database: data/javinizer.db
✅ Saved configuration: configs/config.yaml

🎉 Initialization complete!
```

**When to use:**
- First time setup
- Initializing the database with an existing configuration. `init` does not reset that file to defaults.
- After deleting database or config files

---

### `scrape`

Scrape metadata for one or more JAV IDs from arguments, a comma-separated list, or an input file.

```bash
javinizer scrape <ID|FILE>... [flags]
```

**Arguments:**
- `<ID|FILE>...`: One or more JAV IDs (e.g., `IPX-535`), comma-separated lists (e.g., `"IPZZ-123, SSIS-123, ABW-123"`), or paths to text files containing IDs (one per line and/or comma-separated; blank lines and `#` comments are ignored). Duplicate IDs are skipped in input order.

**Flags:**
```bash
-s, --scrapers strings       # Comma-separated subset of enabled scrapers to use (e.g., 'r18dev,dmm')
-f, --force                  # Force refresh metadata from scrapers (clear cache)
    --actress-db             # Enable actress database lookup (overrides config)
    --no-actress-db          # Disable actress database lookup (overrides config)
    --scrape-actress         # Enable actress scraping (overrides config)
    --no-scrape-actress      # Disable actress scraping (overrides config)
    --genre-replacement      # Enable genre replacement (overrides config)
    --no-genre-replacement   # Disable genre replacement (overrides config)
    --browser                # Enable browser mode for DMM video pages (overrides config)
    --no-browser             # Disable browser mode for DMM video pages (overrides config)
    --browser-timeout int    # Browser timeout in seconds (overrides config, 0=use config)
    --profile string         # Apply a profile by name, slug, or ID
    --output string          # text (default) or json
    --catalog-names string   # Existing SQLite name catalog for JavLibrary JSON output
```

**Examples:**

For [JSON output](./15-cli-json-output.md), specify one movie ID and one enabled scraper, for example `javinizer scrape IPX-535 --scrapers r18dev --output json`. Omit `--force`.

Scrape from all enabled scrapers:
```bash
javinizer scrape IPX-535
```

Scrape from specific scrapers. Enable `dmm` in the configuration before using any example that includes it:
```bash
javinizer scrape IPX-535 --scrapers r18dev,dmm
```

Force a cache refresh:
```bash
javinizer scrape IPX-535 --force
```

A source URL argument always fetches that page, even when the database already holds the movie. Use it to replace bad metadata from an earlier scrape.

Scrape multiple IDs from a comma-separated list or separate arguments:
```bash
javinizer scrape "IPZZ-123, SSIS-123, ABW-123"
javinizer scrape IPZZ-123 SSIS-123 ABW-123
```

Scrape IDs from a text file (one per line and/or comma-separated; `#` comments ignored):
```bash
javinizer scrape ids.txt
```

**Output:**

Only enabled scrapers run — by default just `r18dev`. The movie is printed as a table and cached in the database (title abbreviated here for readability):

```
--------------- ----------------------------------------------------------------------------------------------------
ID            : IPX-535
ContentID     : ipx00535
Title         : 3, 2, 1, GO! Sudden Follow-Up...
ReleaseDate   : 2020-09-13
Runtime       : 119 min
Director      : ZAMPA
Maker         : Idea Pocket
Label         : Dish
Series        : Instant Sex? You Mean, Here? Right Now?!
Actresses (1) :
              : [1] Sakura Momo (桜空もも) - ID: 1039157
              : Thumb: https://pics.dmm.co.jp/mono/actjpgs/sakura_momo4.jpg
Genres        : Older Sister, Big Tits, Quickie, Featured Actress, Blowjob, Digital Mosaic, Hi-Def, Exclusive
                Distribution, 4K
Translations  : English (r18dev), Japanese (r18dev)
Sources       : r18dev
--------------- ----------------------------------------------------------------------------------------------------

Source URLs:

  r18dev       : https://r18.dev/videos/vod/movies/detail/-/combined=ipx00535/json
--------------- ----------------------------------------------------------------------------------------------------
```

**Behavior:**
- Queries enabled scrapers in priority order
- Aggregates metadata from multiple sources
- Caches result in database
- Subsequent ID lookups can reuse cached metadata. Pass `--force` to refresh it.

---

### `sort`

Scan, scrape, and organize video files.

```bash
javinizer sort [path] [flags]
```

**Arguments:**
- `<path>`: Directory to scan for video files

**Flags:**
```bash
    --profile string     # Apply a profile by name, slug, or ID
    --organize-profile string # Use a separate profile for organization
-d, --dest string        # Destination directory (default: profile destination or source)
    --download           # Download media files (default true)
-n, --dry-run            # Preview without making changes
    --extrafanart        # Download extrafanart (screenshots)
    --force-refresh      # Force refresh metadata from scrapers (clear cache)
-f, --force-update       # Force update existing files
-h, --help               # Help for sort command
    --link-mode string   # Link mode for copy operations: none, hard, soft (default "none")
-m, --move               # Move files instead of copying
    --nfo                # Generate NFO files (default true)
-r, --recursive          # Scan subdirectories recursively (default true)
-p, --scrapers strings   # Scraper priority override — comma-separated subset of enabled scrapers (e.g., 'r18dev,dmm')
```

**Examples:**

**Dry run (preview only):**
```bash
javinizer sort ~/Videos --dry-run
```

**Organize files in place:**
```bash
javinizer sort ~/Videos
```

**Move to different location:**
```bash
javinizer sort ~/Downloads --dest ~/Organized --move
```

**Non-recursive scan:**
```bash
javinizer sort ~/Videos --recursive=false
```

**Skip NFO and downloads:**
```bash
javinizer sort ~/Videos --nfo=false --download=false
```

**Download extrafanart (screenshots):**
```bash
javinizer sort ~/Videos --extrafanart
```

**Force refresh from scrapers (clear cache):**
```bash
javinizer sort ~/Videos --force-refresh
```

**Force update existing files (legacy overwrite authorization):**

This CLI flag is separate from Web Review's snapshot-bound `video_collision_policy`. The web API does not enable `--force-update`; see [Existing Video Destinations](video-collision-policy.md).
```bash
javinizer sort ~/Videos --force-update
```

**Use custom scraper priority:**
```bash
# Use DMM as primary scraper
javinizer sort ~/Videos --scrapers dmm,r18dev

# Use only r18dev
javinizer sort ~/Videos --scrapers r18dev
```

**Complete example:**
```bash
javinizer sort ~/unsorted \
  --dest ~/library \
  --move \
  --recursive \
  --download \
  --nfo \
  --extrafanart \
  --scrapers r18dev,dmm
```

**Output:**
```
=== Summary ===
Files scanned: 3
IDs matched: 3
Metadata found: 3
NFOs generated: 3
Files organized: 3

✅ Sort complete!
```

**Dry Run Output:**
```
=== Summary ===
Files scanned: 3
IDs matched: 3
Metadata found: 3
NFOs generated: 3 (dry-run)
Files organized: 3 (dry-run)

💡 Run without --dry-run to apply changes
```

A dry run previews file operations. It can still contact scrapers. If an authorized duplicate is skipped, the summary counts it under `Skipped (authorized duplicates)`, not `Files organized`.

**What it does:**
1. Scans directory for video files
2. Extracts JAV IDs from filenames
3. Scrapes metadata (uses cache when available)
4. Applies genre replacements
5. Generates NFO files (if enabled)
6. Downloads media files (if enabled)
7. Organizes files into folders
8. Renames files according to template

---

### `update`

Re-scrape files and update NFO files and media **in place** — without moving or renaming the video files. Use this for files that already have an NFO you want to merge new scraper data into rather than replace.

```bash
javinizer update [path] [flags]
```

**Arguments:**
- `<path>`: Directory to scan for video files

**Flags:**
```bash
    --array-strategy string    # Array field merge strategy: merge or replace (default "merge")
    --download                 # Download media (covers, screenshots, etc.) (default true)
-n, --dry-run                  # Preview operations without making changes
    --extrafanart              # Download extrafanart (screenshots)
    --profile string           # Apply a profile by name, slug, or ID
    --overwrite-existing-media # Replace existing media (requires downloads)
    --force-overwrite          # Ignore existing NFO, use only scraper data (destructive)
    --force-refresh            # Force refresh metadata from scrapers (clear cache)
    --preserve-nfo             # Never overwrite NFO fields, only add missing data (conservative)
    --preset string            # Merge strategy preset: conservative, gap-fill, or aggressive (overrides scalar/array strategies)
    --scalar-strategy string   # Scalar field merge strategy: prefer-nfo, prefer-scraper, preserve-existing, or fill-missing-only (default "prefer-nfo")
-p, --scrapers strings         # Scraper priority (comma-separated, e.g., 'r18dev,dmm')
```

Do not combine `--force-overwrite` with `--preserve-nfo`. The merge preset controls metadata, not whether to replace existing artwork.

**Merge strategy presets:**
- `conservative` — `scalar=preserve-existing`, `array=merge` (keep existing NFO values)
- `gap-fill` — `scalar=fill-missing-only`, `array=merge` (only fill empty fields)
- `aggressive` — `scalar=prefer-scraper`, `array=replace` (prefer fresh scraper data)

**Examples:**

```bash
# Preview an in-place update (conservative merge)
javinizer update ~/Videos --dry-run --preset conservative

# Apply an aggressive refresh of metadata + artwork
javinizer update ~/Videos --preset aggressive --force-refresh --overwrite-existing-media

# Only fill in fields missing from the existing NFO
javinizer update ~/Videos --preset gap-fill
```

**What it does:**
1. Scans directory for video files and extracts JAV IDs
2. Scrapes metadata (uses cache unless `--force-refresh`)
3. Merges scraper data with the existing NFO using the selected strategy
4. Writes the updated NFO next to the source file
5. Downloads media (cover, poster, screenshots, etc.) — no file moves or renames

---

### `dump`

Manage the local r18.dev SQLite snapshot. Once you download it, the `r18dev`
scraper can resolve IDs and read movie metadata locally. If the file is absent,
the scraper uses HTTP.

```bash
javinizer dump download          # Fetch the latest dump and build the lookup database
javinizer dump update            # Re-download only if a newer dump is available
javinizer dump status            # Show row count, source date, and database size
javinizer dump search <id>       # Look up a dvd_id or content_id locally (for verification)
```

**Subcommands:**
- `download` — Fetch the latest dump from `https://r18.dev/dumps/latest`,
  gunzip it, and import it into the local SQLite sidecar.
- `update` — Like `download`, but skips the transfer when the remote dump is
  unchanged since your last import (compares the dated source URL).
- `status` — Print the sidecar path, row count, source date/URL, import time,
  and file size. Reports "No local dump found" when not yet downloaded.
- `search <id>` — Resolve a `dvd_id` to its `content_id` or vice versa
  against the local dump. Useful for verifying a lookup before scraping.

**Configuration** (`config.yaml`, under `metadata`):

```yaml
metadata:
  r18dev_dump:
    enabled: true                                      # Activates automatically once the dump is downloaded
    path: data/r18dev/r18dev_dump.db                   # Sidecar SQLite path (relative to working dir)
    lookup_strategy: balanced
    max_age_days: 0
```

`balanced` prefers complete local metadata for direct DVD ID matches and trusted
canonical content ID candidates, including rows with a null `dvd_id`. Otherwise,
the scraper checks candidate identities over HTTP in canonical order. `legacy`
uses direct matches locally and fetches candidates over HTTP. A positive
`max_age_days` limits local metadata by UTC source date. Use `dump status` to
check that date. See [Local R18.dev Dump Lookup](./02-configuration.md#local-r18dev-dump-lookup)
for title, required field, and age checks.

`enabled: true` is the default; the lookup is a no-op until the file exists,
so it is safe to leave on. Point `path` at a custom location to share one
dump across multiple Javinizer installs. The dump URL can be overridden with
the `JAVINIZER_R18DEV_DUMP_URL` environment variable (e.g. to use a mirror).

**Examples:**

```bash
# First-time setup: download and build the lookup database
javinizer dump download

# Check what version you have and how many rows
javinizer dump status

# Refresh only if a newer dump has been published
javinizer dump update

# Verify a lookup before scraping
javinizer dump search IPX-123
```

---

### `tui`

Launch the interactive Terminal User Interface for browsing, selecting, and organizing JAV files with real-time progress tracking. See [TUI Guide](./11-tui.md) for the full keyboard reference and workflow.

```bash
javinizer tui [path] [flags]
```

**Flags:**
```bash
    --profile string         # Apply a profile by name, slug, or ID
-s, --source string          # Source directory to scan (alternative to positional arg)
-d, --dest string            # Destination directory (default: profile destination or source)
-r, --recursive              # Scan subdirectories recursively (default true)
-m, --move                   # Move files instead of copying
    --link-mode string       # Link mode for copy operations: none, hard, soft (default "none")
-n, --dry-run                # Preview operations without making changes
    --extrafanart            # Download extrafanart (screenshots)
-p, --scrapers strings       # Scraper priority (comma-separated, e.g., 'r18dev,dmm')
    --update-mode            # Update mode: merge metadata with existing NFO and skip file organization
    --preset string          # Merge strategy preset: conservative, gap-fill, or aggressive (used in update mode)
    --scalar-strategy string # Scalar field merge strategy for update mode (default "prefer-nfo")
    --array-strategy string  # Array field merge strategy for update mode (default "merge")
```

**Examples:**

```bash
# Launch in a directory
javinizer tui ~/Videos

# Update mode (merge metadata into existing NFO, no file moves)
javinizer tui ~/Videos --update-mode --preset conservative
```

---

### `actress`

Manage actress records, credits, and offline evidence.

#### `actress provision-cache`

Convert a local PostgreSQL COPY dump into an offline evidence artifact on Linux or macOS. This command does not import actresses into the application database. See [required flags and publication outcomes](../cmd/javinizer/commands/actress/README.md#provision-an-offline-evidence-artifact).

#### `actress list` / `actress search`

Find verified actress database IDs without opening the GUI:

```bash
javinizer actress list --limit 50 --offset 0
javinizer actress search "name"
javinizer actress search "名前" --json
```

Both commands accept `--limit` (1–1000, default 50), `--offset` (default 0), and
`--json`. Search matches partial names, full names in either order, and partial DMM IDs. Unverified scraper candidates
are excluded. Use the **ID** column for `--actress-id`, not the external DMM ID.

#### `actress credit add`

Add a verified actress to an existing movie without replacing its other credits:

```bash
javinizer actress credit add ABC-123 --actress-id 12
```

The movie argument can be a movie ID or content ID. It must match exactly one
stored movie across both fields; ambiguous matches are rejected. Use a unique
content ID when several editions share a movie ID.

The operation is transactional and marks the credit as user-owned, preserving it
through later scrapes. Repeating the command does not duplicate the credit.
Existing per-credit display overrides and ordering are retained. A suppressed
credit is rejected rather than silently restored; restore it explicitly first using the credit-management API
(`POST /api/v1/actresses/credits/{credit-id}/suppress` with `{"suppressed":false}`). Unverified actresses cannot be attached with this command.

This changes the **database only**. Existing NFO files are not rewritten, and
media files are not renamed or moved. Review and apply the movie separately when
you want to regenerate its artifacts.

#### `actress merge`

Merge one actress record into another:

```bash
javinizer actress merge --target <id> --source <id> [flags]
```

**Required flags:**
```bash
--target uint   # Target actress ID to keep
--source uint   # Source actress ID to merge and delete
```

**Optional flags:**
```bash
--policy string       # fill_empty (default) or preserve_target, including blanks
--resolve stringToString # Explicit decisions, e.g. last_name=target,dmm_id=source
--dry-run             # Show all five scalar outcomes without merging/deleting
--non-interactive     # Do not prompt for per-field decisions
--prefer string       # Global conflict preference in non-interactive mode: target|source (default target)
-y, --yes             # Skip final confirmation prompt
```

**Examples:**

Interactive conflict resolution (default):
```bash
javinizer actress merge --target 12 --source 34
```

Preserve the target's scalar fields, including intentional blanks, and inspect the outcome before merging:
```bash
javinizer actress merge --target 12 --source 34 --policy preserve_target --dry-run
javinizer actress merge --target 12 --source 34 --policy preserve_target --resolve dmm_id=source --non-interactive
```

The policy covers only `dmm_id`, `first_name`, `last_name`, `japanese_name`, and `thumb_url`. The default `fill_empty` retains existing behavior: fill blank target strings and a zero DMM ID from the source, retaining other target values. `preserve_target` keeps those fields exactly, including blanks. Explicit `--resolve` choices override the policy, even for empty source/target values. `--prefer` still affects only nonempty conflicts in non-interactive mode; `--resolve` takes precedence.

The source record is deleted after merging. A source DMM ID not selected in the outcome is discarded, including when preserving target DMM ID zero. Actor identity, alias ownership, credits, quarantine, origin and associations retain their existing guarded merge semantics; this is not an undo system.

Non-interactive merge for scripts:
```bash
javinizer actress merge --target 12 --source 34 --non-interactive --prefer source --yes
```

**Interactive behavior:**
1. Loads merge preview for target/source actresses.
2. Shows all five scalar fields, including blanks, and prompts for explicit `target` or `source` decisions. Enter leaves the policy or supplied decision unchanged.
3. Asks for final confirmation.
4. Applies merge in one transaction: moves movie links, deduplicates associations, merges aliases, deletes source actress.

#### `actress export` / `actress import`

Export actresses to JSON, or import actresses from a JSON file:

```bash
javinizer actress export actresses.json
javinizer actress import actresses.json
```

Use `--overwrite-names` to update supplied nonempty `first_name`, `last_name`, and
`japanese_name` on import-owned records. Empty or omitted names do not clear stored
names. Without this flag, existing protected names retain the fill-empty policy.
User-owned records and verified imported thumbnails remain protected. Existing
DMM/local identity and credit ownership are not reassigned; previous canonical
names are retained as legitimate aliases without taking another identity's claims.

New identities created by the importer are managed for future `--overwrite-names`
requests. On upgrade, existing records are conservatively treated as ambiguous:
historical manual edits cannot be identified reliably. Ordinary reimports do not
make those records eligible for name overwrites.

After backing up the database and reviewing the selected records, use
`--overwrite-names --overwrite-legacy-names` to overwrite supplied nonempty names
on ambiguous import-owned records for this invocation only. This never enrolls
legacy records permanently; future imports still need the explicit legacy flag.
The legacy flag without `--overwrite-names` is rejected before importing any row.
It cannot bypass user ownership, known revoked eligibility, or identity conflicts.

Catalog/review name edits and merges revoke eligibility durably. Other non-import
writes that change canonical names or origin conservatively revoke it too, so a
revoked record is not necessarily proof of a manual edit. No-op and thumbnail-only
edits preserve eligibility. The importer preserves existing eligibility during its
own transactional writes; provenance is server-managed, not accepted from JSON.

Scrape candidates and unknown-origin records without revoked eligibility retain normal
promotion behavior, including supplied metadata; omitted names/thumbnails are
retained in overwrite mode. Existing candidates are not enrolled as newly managed:
a previously ambiguous candidate remains ambiguous after promotion, while known
revocation remains protected. Default promotion and alias replacement are unchanged.

With name overwrites enabled, user-owned identity fields remain protected, while inline `aliases` metadata keeps its existing replacement behavior (including clearing when omitted or empty). A row counted as `updated` may have only alias metadata changes; this does not mean protected names were overwritten.

With `--overwrite-names`, a nonzero JSON `id` must refer to an existing local row,
and a contradictory `id`/`dmm_id` pair is a conflict. Omit `id` (or use zero) when
importing a portable catalogue into another installation. The default CLI retains
its legacy local-ID import behavior. Each row is transactional; one failed row
does not roll back other rows. The summary reports committed `Created`, `Updated`,
`Unchanged`, `Protected`, and `Conflicted` counts, alongside the compatible totals
`Imported` (created + updated), `Skipped` (unchanged + protected), and `Errors`
(including conflicts).

The inline `aliases` field (for example, `Stage A|Stage B`) is stored metadata only. Importing it does not create trusted `actress_aliases` mappings, participate in identity matching or candidate quarantine, or move movie credits. Curated `actress_aliases` mappings are separate resolver evidence and must be managed deliberately. The field is preserved in actress records and exports; not every UI displays it.

---

### `genre`

Manage genre name replacements.

Genre replacements allow you to customize genre names from scrapers to match your preferences.

#### `genre add`

Add or update a genre replacement.

```bash
javinizer genre add <original> <replacement>
```

**Arguments:**
- `<original>`: Genre name as it appears from scrapers
- `<replacement>`: Your preferred genre name

**Examples:**

```bash
# Replace "Blow" with "Blowjob"
javinizer genre add "Blow" "Blowjob"

# Replace "Creampie" with "Cream Pie"
javinizer genre add "Creampie" "Cream Pie"

# Shorten long genre names
javinizer genre add "Beautiful Girl" "Beauty"
```

**Output:**
```
✅ Genre replacement added: 'Blow' → 'Blowjob'
```

**Notes:**
- If the original genre already has a replacement, it will be updated
- Replacements are case-sensitive
- Applied during metadata aggregation

#### `genre list`

List all configured genre replacements.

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

**Empty output:**
```
No genre replacements configured
```

#### `genre remove`

Remove a genre replacement.

```bash
javinizer genre remove <original>
```

**Arguments:**
- `<original>`: Original genre name to stop replacing

**Examples:**

```bash
javinizer genre remove "Blow"
```

**Output:**
```
✅ Genre replacement removed: 'Blow'
```

#### `genre export` / `genre import`

Export genre replacements to JSON, or import them from a JSON file:

```bash
javinizer genre export genres.json
javinizer genre import genres.json
```

---

### `tag`

Manage per-movie tags in the database. Generated NFO files can include these tags. An exact content ID takes precedence over a display ID. If several editions share a display ID, use the content ID to select one.

```bash
javinizer tag add <movie-id> <tag>...
javinizer tag remove <movie-id> [tag]
javinizer tag list [movie-id]
javinizer tag search <tag>
javinizer tag tags
```

**Examples:**

```bash
# Add tags to a movie
javinizer tag add IPX-535 favorite 4k

# List tags for a movie
javinizer tag list IPX-535

# Find every movie with a tag
javinizer tag search favorite

# List all unique tags in the database
javinizer tag tags

# Remove one tag. Omitting the tag removes every tag for this movie.
javinizer tag remove IPX-535 favorite
```

---

### `token`

Create, revoke, and list API tokens for programmatic access to the Javinizer API.

```bash
javinizer token create [flags]
javinizer token list [flags]
javinizer token revoke <id-or-prefix>
```

`--json` is a persistent flag on `token`, so it is inherited by `create`, `list`, and `revoke` for machine-readable output. `token create` also accepts `--name` to label the token.

**Flags:**
```bash
--json            # Output in JSON format (available on create, list, and revoke)
--name string     # Optional name for the token (create only)
```

**Examples:**

```bash
# Create a named token (the full token value is shown only once)
javinizer token create --name "media-server"

# List tokens as JSON
javinizer token list --json

# Revoke a token by ID or prefix (e.g., jv_abc12345)
javinizer token revoke jv_abc12345
```

---

### `word`

Enable `metadata.word_replacement.enabled` to apply word replacements during aggregation. It defaults to `false`. By default, `word import` skips seeded patterns. Pass `--include-defaults` to import them too.

```bash
javinizer word add <original> <replacement> [--mode literal|wildcard]
javinizer word list
javinizer word remove <original>
javinizer word export words.json
javinizer word import words.json [--include-defaults]
```

With `--mode wildcard`, `?` (or fullwidth `？`) in the pattern matches a run of one or more censor glyphs (`*`, `＊`, `○`, `◯`, `〇`, `●`, `×`, `✕`, `✖`) — one entry covers all censor variants of a word (e.g. `javinizer word add "チ?ポ" "チンポ" --mode wildcard`). Everything else in the pattern matches literally (a wildcard entry without `?` matches as a whole token, NOT as a substring — flipping an entry literal→wildcard tightens matching). Imports accept `match_mode` per entry; unknown modes abort with an error.

---

### `logs`

View and search structured event logs for debugging and bug reporting.

```bash
javinizer logs list [flags]     # List recent events
javinizer logs stats            # Show event statistics
```

Filter `logs list` with `--severity` (`debug`, `info`, `warn`, `error`), `--source`, or `--type` (`scraper`, `organize`, `system`). `--limit` defaults to 20.

```bash
javinizer logs list --severity error --limit 10
```

---

### `history`

View and manage the history of scrape, organize, download, and NFO operations.

```bash
javinizer history list          # List recent operations
javinizer history movie <id>    # Show history for a specific movie
javinizer history stats         # Show operation statistics
javinizer history clean         # Clean up old history records
javinizer history revert <batch-id> [--scrape-ids ABC-123,DEF-456]
```

`history list` accepts `--operation` (`scrape`, `organize`, `download`, `nfo`), `--status` (`success`, `failed`, `reverted`), and `--limit` (default 20). Use `--batch` to inspect the recorded operations before reverting. A revert can move files back and remove generated files. Omit `--scrape-ids` to revert the entire batch. `history clean --days 30` deletes records older than 30 days, the default.

```bash
javinizer history list --operation organize --status success
```

---

### `config`

Before starting Javinizer with an older configuration, back it up and run `javinizer config migrate --dry-run`. Add `--config PATH` if you use a nondefault file.

`javinizer config migrate` prompts before applying the migration. For unversioned, v1, or v2 files, it creates a timestamped `.bak-` backup and writes v3 defaults. It does not carry custom settings forward. A normal command such as `javinizer info` can trigger the same replacement automatically. Restore the settings you need from the backup. A current v3 file needs no migration.

---

### `profile`

Manage named overrides and default directories. Use a profile name, slug, or ID wherever a command accepts `<profile>`.

```bash
javinizer profile list
javinizer profile create Library --source-dir ~/Videos --dest-dir ~/Organized
javinizer profile show Library --effective
javinizer sort --profile Library --dry-run
javinizer profile export Library --output library.yaml
```

`create` also accepts `--description`, `--slug`, and `--clone-from <profile>`. `show --effective` prints the merged, redacted configuration. `export` writes YAML to stdout unless you supply `--output` (`-o`). Use `javinizer profile import <file>` to create a profile from YAML, or `-` to read stdin. `javinizer profile delete <profile>` deletes the profile without confirmation.

For `sort` and `update`, provide a source path unless `--profile` supplies `source_dir`. For `sort`, `--dest` takes precedence over the destination in `--organize-profile`, then `--profile`, then the source directory. A separate organization profile applies its own overrides to the base configuration.

---

### `version`

Show build and release version information.

```bash
javinizer version [flags]
```

**Flags:**
```bash
-s, --short   # Show only the short version
-c, --check   # Check for updates
```

---

### `upgrade`

Run `javinizer upgrade --check` (`-c`) to check without installing. `javinizer upgrade` updates the binary. Add `--prerelease` to consider prereleases or `--force` to reinstall the current release if already up to date.

---

### `app`

Run `javinizer app` in a desktop build to open the Web UI in a native window. CLI-only builds return an error. Use `javinizer web` for browser access.

---

### `info`

Display current configuration and system information.

```bash
javinizer info [--profile <name-or-slug-or-id>]
```

**Output:** (fresh `javinizer init`, default config)

```
=== Javinizer Configuration ===
Config file: configs/config.yaml
Database: data/javinizer.db (sqlite)
Server: localhost:8765

Scrapers:
  Priority: [r18dev libredmm dmm javlibrary javdb javbus jav321 mgstage tokyohot aventertainment caribbeancom dlgetchu fc2 javstash xcity avchannel]
  - R18.dev: true
  - LibreDMM (Fanza, MGStage, SOD, FC2): false
  - DMM/Fanza: false
  - JavLibrary: false
  - JavDB: false
  - JavBus: false
  - Jav321: false
  - MGStage: false
  - Tokyo-Hot: false
  - AV Entertainment: false
  - Caribbeancom: false
  - DLGetchu: false
  - FC2: false
  - JAVStash: false
  - XCITY (high-res images): false
  - AV Channel (high-res covers): false

Output:
  - Folder format: <ID> [<STUDIO>] - <TITLE> (<YEAR>)
  - File format: <ID><IF:MULTIPART>-pt<PART></IF>
  - Download cover: true
  - Download extrafanart: true

Update:
  - Current version: v1.8.1
  - Update enabled: true
  - Check interval: 24 hours
  - Last checked: never
  - Latest version: (unknown)
```

Only `r18dev` is enabled by default; the other scrapers are listed in priority order with their enabled state. Enable additional scrapers in `config.yaml` to aggregate more sources.

**When to use:**
- Verify configuration is loaded correctly
- Check which scrapers are enabled
- Review priority settings
- Troubleshoot issues

---

### `completion`

Generate shell completion scripts. Add `--no-descriptions` to omit completion descriptions.

```bash
javinizer completion [bash|zsh|fish|powershell]
```

**Bash:**
```bash
javinizer completion bash > /etc/bash_completion.d/javinizer
```

**Zsh:**
```bash
javinizer completion zsh > "${fpath[1]}/_javinizer"
```

**Fish:**
```bash
javinizer completion fish > ~/.config/fish/completions/javinizer.fish
```

**PowerShell:**
```powershell
javinizer completion powershell | Out-String | Invoke-Expression
```

---

## Common Workflows

### First Time Setup

```bash
# 1. Initialize
javinizer init

# 2. Verify config
javinizer info

# 3. Test scraping
javinizer scrape IPX-535

# 4. Test organization (dry run)
javinizer sort ~/test-folder --dry-run

# 5. Actually organize
javinizer sort ~/test-folder
```

### Adding Genre Replacements

```bash
# Add replacements
javinizer genre add "Blow" "Blowjob"
javinizer genre add "Creampie" "Cream Pie"
javinizer genre add "Cowgirl" "Riding"

# Verify
javinizer genre list

# Test with scraping
javinizer scrape IPX-535 --force  # Check genres after fresh aggregation
```

### Batch Processing

```bash
# Process multiple directories
javinizer sort ~/Downloads --dest ~/Library --move
javinizer sort ~/Unsorted --dest ~/Library --move

# Recursive processing of nested folders
javinizer sort ~/Videos --recursive --dest ~/Organized
```

### Minimal Processing (Fast)

```bash
# Only organize files, skip downloads
javinizer sort ~/Videos \
  --nfo=false \
  --download=false \
  --dry-run  # Preview first
```

### Complete Processing (Everything)

Edit `config.yaml`:
```yaml
output:
  download_cover: true
  download_poster: true
  download_extrafanart: true
  download_trailer: true
  download_actress: true
```

Then run:
```bash
javinizer sort ~/Videos --recursive
```

### Testing Configuration Changes

```bash
# 1. Edit config.yaml
vim configs/config.yaml

# 2. Verify changes
javinizer info

# 3. Test with dry run
javinizer sort ~/test --dry-run

# 4. Apply if satisfied
javinizer sort ~/test
```

---

## Examples

### Example 1: Organize Single Directory

```bash
javinizer sort ~/Downloads/JAV
```

**What happens:**
- Scans `~/Downloads/JAV` and subdirectories
- Identifies JAV files by ID in filename
- Scrapes metadata (caches for future use)
- Creates organized folders
- Generates NFO files
- Downloads cover and poster images
- Copies (not moves) files to new structure

### Example 2: Move Files to New Location

```bash
javinizer sort ~/Downloads/JAV \
  --dest ~/Videos/Library \
  --move
```

**What happens:**
- Same as Example 1
- But moves files instead of copying
- Target location is `~/Videos/Library`
- Unmatched and skipped files remain in `~/Downloads/JAV`

### Example 3: Quick Preview

```bash
javinizer sort ~/unsorted --dry-run
```

**What happens:**
- Shows what would be done
- No files are moved/copied
- No NFOs are created
- No downloads occur
- Perfect for testing

### Example 4: Metadata & Artwork

```bash
javinizer sort ~/Videos \
  --nfo=true \
  --download=false
```

**What happens:**
- Organizes files
- Generates NFO files
- Skips all media downloads
- Faster processing

### Example 5: Complete Library Rebuild

```bash
# Add genre preferences
javinizer genre add "Creampie" "Cream Pie"
javinizer genre add "Cowgirl" "Riding"

# Process everything
javinizer sort ~/old-library \
  --dest ~/new-library \
  --move \
  --recursive \
  --download \
  --nfo
```

### Example 6: Scrape Multiple IDs

```bash
# Scrape and cache metadata
javinizer scrape IPX-535
javinizer scrape SSIS-123
javinizer scrape ABW-001

# Sorting can reuse cached metadata
javinizer sort ~/Videos
```

### Example 7: Non-Recursive Scan

```bash
# Only scan top-level directory
javinizer sort ~/Videos --recursive=false
```

### Example 8: Custom Config

```bash
# Use different config for different scenarios
javinizer --config ~/configs/minimal.yaml sort ~/Videos
javinizer --config ~/configs/complete.yaml sort ~/Special
```

---

## API Server

### `web`

Start a REST API server for programmatic access to Javinizer functionality.

```bash
javinizer web [flags]
```

**Flags:**
- `--host string` - Server host address (default from config)
- `--port int` - Server port (default from config)
- `--verbose`, `-v` - Enable debug logging
- `--config string` - Custom config file path

**Examples:**

```bash
# Start with defaults (localhost:8765)
javinizer web

# Custom host and port
javinizer web --host 0.0.0.0 --port 9000

# With verbose logging
javinizer web --verbose
```

Open `http://localhost:8765/` when using the default port. For API access, follow the [first-run setup or login instructions](07-api-reference.md#first-run-authentication-setup) to create `cookies.txt`. The examples below use that file in the current directory.

```bash
# Health check
curl http://localhost:8765/health

# Scrape a movie
curl -X POST http://localhost:8765/api/v1/scrape \
  -b cookies.txt \
  -H "Content-Type: application/json" \
  -d '{"id": "IPX-535"}'

# Get a cached movie by JAV ID
curl -b cookies.txt http://localhost:8765/api/v1/movies/IPX-535
```

---

## Tips and Tricks

1. **Always dry-run first**: Use `--dry-run` to preview before making changes
2. **Cache metadata**: Run `javinizer scrape` beforehand for faster batch processing
3. **Genre customization**: Set up genre replacements before sorting
4. **Incremental processing**: Process folders one at a time to verify results
5. **Use move cautiously**: `--move` deletes original files, use after dry-run verification
6. **Check info**: Run `javinizer info` after config changes to verify
7. **Backup database**: The database contains your genre preferences and cache
8. **Shell completion**: Install completion for faster command typing

---

**Next**: [Template System](./04-template-system.md)
