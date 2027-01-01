# Configuration Guide

Javinizer Go uses a YAML configuration file located at `configs/config.yaml`. This guide covers all configuration options in detail.

## Table of Contents

- [Configuration File Location](#configuration-file-location)
- [Server Settings](#server-settings)
- [Scraper Configuration](#scraper-configuration)
- [Metadata Priority](#metadata-priority)
- [File Matching](#file-matching)
- [Output Formatting](#output-formatting)
- [NFO Settings](#nfo-settings)
- [Database Configuration](#database-configuration)
- [Logging](#logging)

## Configuration File Location

The CLI uses `configs/config.yaml` unless you set `JAVINIZER_CONFIG`. An explicit `--config` takes precedence:

```bash
javinizer --config /path/to/custom/config.yaml scrape IPX-535
```

Generate a fresh config file:

```bash
javinizer init
```

Keep `config_version: 3` at the top of your file. `javinizer init` creates a short YAML file. Missing settings use [compiled defaults](../internal/config/defaults.go). See the [full sample](../configs/config.yaml.example) for examples. Merge the snippets below into your existing file.

**Back up older files before startup.** Javinizer treats an unversioned file as v0. For v0, v1, or v2, it backs up the file and replaces it with defaults. It does not copy custom values. Preview the migration with `javinizer config migrate --dry-run`.

### Configuration profiles

A profile stores overrides in the database, separate from the v3 config file and network proxy profiles. Profile YAML uses `name`, `slug`, optional directories (`source_dir`, `destination_dir`), and `overrides`. Only [supported fields](../internal/profile/overrides.go) under `scrapers`, `metadata`, `file_matching`, and `output` can override the base config.

Save this example as `library.yaml` to skip trailer downloads for one profile:

```yaml
name: Library
slug: library
overrides:
  output:
    download_trailer: false
```

```bash
javinizer profile import library.yaml
javinizer profile list
javinizer info --profile library
javinizer sort ~/Videos --profile library --dry-run
javinizer profile export library --output library-backup.yaml
```

Use a profile name, slug, or ID. To apply a different profile during organization, pass `--organize-profile` to `sort`.

## Server Settings

Configure the REST API server:

```yaml
server:
  host: localhost  # Bind address
  port: 8765       # Listen port
```

### API Security Settings

Configure path access control for the API:

```yaml
api:
  security:
    allowed_directories:
      - /media
      - ~/Videos
    denied_directories:
      - /etc
      - /root
    max_files_per_scan: 10000
    scan_timeout_seconds: 30
    allowed_origins:
      - "http://localhost:5173"
      - "http://localhost:5174"
    # Windows-specific UNC path settings
    allow_unc: false
    allowed_unc_servers: []
```

**allowed_directories**: Paths the API can access. Empty = deny all (secure by default).

**denied_directories**: Additional paths to block (built-in denylist includes `/proc`, `/sys`, `/dev`).

**max_files_per_scan**: Maximum files returned by scan endpoint.

**scan_timeout_seconds**: Timeout for scan operations.

**allowed_origins**: CORS allowed origins. `["*"]` allows all (development only).

**allow_unc**: (Windows only) Allow UNC paths. **Default: false** for security.

**allowed_unc_servers**: (Windows only) Whitelisted UNC servers when `allow_unc` is true.

#### UNC Path Security Warning

UNC paths like `\\server\share` can leak NTLM credentials to remote servers. Windows automatically sends authentication when accessing UNC paths. Only enable if you trust all servers in `allowed_unc_servers`.

## Scraper Configuration

### Overview

Javinizer supports multiple metadata scrapers that can be enabled/disabled and prioritized.

### Numeric per-scraper overrides

Omitting `rate_limit`, `retry_count`, or `timeout` inherits the scraper's registered
module default. An explicit zero is preserved through YAML/JSON configuration
edits and save/reload:

- `rate_limit: 0` disables the configured delay between requests.
- `retry_count: 0` disables configured retries, including R18.dev's rate-limit retry loop.
  The HTTP client retries a request only when its connection fails before a
  response arrives. A request that times out fails once and is not retried.
- `timeout: 0` makes the scraper use the global `scrapers.timeout_seconds`
  (default 30 seconds), the same as a scraper with no module timeout. Zero does
  not mean an unlimited request timeout.

A numeric `null` clears the override and inherits the module default. Deprecated
`request_delay` and `max_retries` remain accepted as aliases for `rate_limit` and
`retry_count`; a canonical key takes precedence even when it is zero or null.
Saved configuration uses the canonical names. Negative values remain invalid
for enabled scrapers.

### General Scraper Settings

```yaml
config_version: 3

scrapers:
  user_agent: ""  # Default: Chrome-like UA. r18dev uses the Javinizer UA automatically.
  priority:
    - r18dev
    - libredmm
    - dmm
    - javlibrary
    - javdb
    - javbus
    - jav321
    - mgstage
    - tokyohot
    - aventertainment
    - caribbeancom
    - dlgetchu
    - fc2
    - javstash
    - xcity
    - avchannel
  proxy:                  # Optional global proxy for all scrapers
    enabled: false
    default_profile: "main"   # Profile used by default when proxy is enabled
    profiles:
      main:
        url: ""           # Examples: "http://proxy.example.com:8080", "socks5://localhost:1080"
        username: ""      # Optional authentication
        password: ""      # Optional authentication
      backup:
        url: ""
        username: ""
        password: ""
```

**user_agent**: HTTP User-Agent header sent to scraper websites. Empty by default — Javinizer then sends a Chrome-like User-Agent, and the r18dev scraper automatically uses the `Javinizer (+https://github.com/javinizer/javinizer-go)` UA. Set this only to override the default.

**priority**: List at least one scraper. The list sets the default order for choosing metadata. Enabled scrapers normally run in parallel. The default order lists all 16 scrapers, but only `r18dev` is enabled by default.

**Image-only sources** (`xcity`, `avchannel`, both disabled by default) return only a cover/poster, and only when it is larger than the usual DMM package images (xcity: front scan at least 600x800 and spread at least 1000px wide; av-channel: cover at least 1000px wide). Otherwise they report "not found" and the next source is used. To prefer them, enable them and list them first in the per-field priorities:

```yaml
metadata:
  priority:
    cover_url: [xcity, avchannel, r18dev, dmm]
    poster_url: [xcity, avchannel, r18dev, dmm]
```

For dual-release titles whose www.dmm.co.jp search only lists the DVD, the `dmm` scraper also looks up the digital release on video.dmm.co.jp and uses its larger package images when one exists.

**proxy**: Global HTTP/SOCKS5 proxy used by all scrapers by default. Define reusable connection profiles under `profiles`, pick the global default with `default_profile`, and enable with `enabled: true`. A direct top-level `url`/`username`/`password` is **not** supported — the config loader rejects those legacy fields. Each scraper can override via `scrapers.<name>.proxy` with `profile: <name>` to reference a profile from `scrapers.proxy.profiles`. FlareSolverr is configured separately at `scrapers.flaresolverr` (global) or `scrapers.<name>.flaresolverr` (per-scraper) — it is **not** nested under `proxy`.

**fallback_only** (per scraper, default `false`): query the scraper only when every other scraper returned nothing for the title. Scrapers are normally all queried at once; fallback-only scrapers run in a second round, so they cost nothing for titles the others already find, at the price of a later answer for titles only they have. Useful for MGStage, which guesses several numeric prefixes (200, 259, 300, ...) for each ID it cannot find:

```yaml
scrapers:
  mgstage:
    enabled: true
    fallback_only: true
```

### R18.dev Scraper

R18.dev provides a fast JSON API for JAV metadata.

```yaml
scrapers:
  r18dev:
    enabled: true  # Enable/disable R18.dev scraper
```

**Pros**:
- Fast (JSON API)
- Reliable
- Complete metadata
- Actress information included

**Cons**:
- Requires internet connection
- May have rate limiting

### DMM/Fanza Scraper

DMM (Digital Media Mart) is the official source for many JAV releases.

```yaml
scrapers:
  dmm:
    enabled: false          # Enable/disable DMM scraper (default: false)
    use_browser: true       # Enable browser for DMM streaming pages
    # scrape_actress: true  # Optional: inherits global scrape_actress (default: true)
```

**scrape_actress**: Whether to scrape actress information from DMM. When unset, inherits the global `scrapers.scrape_actress` (default `true`). DMM actress scraping is slower due to HTML parsing.

When a DMM page has no actress thumbnail, DMM guesses `pics.dmm.co.jp/mono/actjpgs/<romaji>.jpg` names from the actress's reading. The guesses are probed concurrently and routed like downloads (`scrapers.dmm.download_proxy`, else `proxy`), and the result, including "no thumbnail", is remembered per actress until restart.

**actress_thumb_from_db** (default `false`): before guessing, reuse the thumbnail already stored for the actress (by DMM ID) in the local database. An empty stored thumbnail is still probed, because it may only mean no source had one when the actress was saved. Has no effect in `scrape --output json`, which runs without a database.

**Pros**:
- Official source
- Accurate release dates
- Detailed descriptions

**Cons**:
- Slower (HTML parsing)
- May require more requests

### JavLibrary Scraper

JavLibrary is useful as a supplemental source and often benefits from FlareSolverr.

```yaml
scrapers:
  javlibrary:
    enabled: false
    language: "ja"          # en, ja, cn, tw (default: ja)
    base_url: "http://www.javlibrary.com"
    # rate_limit: 1000      # Delay between requests in ms (0 = no delay)
    use_flaresolverr: false  # Enable to use global FlareSolverr for Cloudflare bypass
```

#### Optional catalog-name JSON output

To reuse first/last names already recorded in an existing actor catalog without
adding a separate rule for every performer:

```bash
javinizer scrape HJMO-732 --scrapers javlibrary --output json --catalog-names /path/to/javinizer.db
```

This explicit CLI-only option returns an envelope with `mode: "catalog_names"`,
`raw`, `enriched`, and per-actor `decisions`. Without `--catalog-names`, JSON output
and `QueryRaw` keep their existing raw-result contract. Normal text scraping,
the GUI, aggregation, sorting and persisted movie credits are unchanged.

The enriched copy can replace only `first_name` and `last_name`. Both complete
catalog components must reconstruct the displayed source label in either order
under the catalog's case/Unicode/whitespace normalization. Compound components
are copied intact. A result labeled `catalog_consistent` means agreement with
one eligible local catalog row, **not proof of identity or linguistic accuracy**.
Only verified, non-quarantined `user`/`import` records are eligible; those flags
are eligibility checks, not an assertion that an import's names are correct.
Unverified rows and every competing canonical/curated-alias owner still block
ambiguous matches. The ordinary pipe-separated `aliases` metadata is not trusted.
Curated aliases can expose conflicts but never authorize renaming a source label
to unrelated components.

Existing guarded JavLibrary overrides win. Native names, mononyms without two
complete catalog components, missing source evidence, ambiguous names and
unmatched names remain unchanged. Each decision includes a reason and confidence;
`applied` reports whether the copy changed. `catalog_id`, when present, is only
an explanation, not an identity binding. No DMM ID is assigned. The observed
JavLibrary `source_id` is retained for explanation, not treated as a catalog
crosswalk. There is currently no source-ID mapping database.

The supplied path must be an existing ordinary SQLite file with the current
actor and curated-alias schema; SQLite URI/DSN strings and in-memory databases
are not accepted. The command reads a consistent, read-only snapshot, honoring
committed WAL data. It does not migrate, repair indexes, create candidates,
change aliases, update catalog rows or rewrite old credits. SQLite may use its
normal WAL shared-memory sidecars. There is no persistent enrichment cache:
each invocation sees a new snapshot, so later catalog/alias edits take effect on
the next run. Config overrides are also evaluated anew. No performer-profile or
other additional network requests are introduced.

A missing, unreadable or incompatible catalog produces a JSON error rather than
silently falling back. This is opt-in catalog consistency, not universal automatic
English-name detection or historical identity repair.

#### Explicit cast-name splits

JavLibrary mixes name-order conventions in English cast labels. A label alone does
not reliably identify the given and family names, so Javinizer does not reverse
all English names. To correct a known performer, configure an explicit mapping
under that source's stable `vl_star.php?s=` performer ID:

```yaml
scrapers:
  javlibrary:
    language: en
    actress_name_overrides:
      aa6sc:
        source_name: "Yorimoto Shiori"
        first_name: "Shiori"
        last_name: "Yorimoto"
```

This example is opt-in, not a built-in mapping. Both the performer ID and displayed
`source_name` must match. Only whitespace is normalized; spelling and case must
match. The supplied first/last fields must reconstruct the source label in either
order. Explicit multi-word fields are supported without guessing their boundaries.
Get the ID from the performer's cast link, not a movie ID or a DMM ID.

The override applies to raw `scrape --output json` results as well as subsequent
scrape processing, whenever the displayed label matches (regardless of page language). It performs no additional requests and changes no other source.
Current relative links (`vl_star.php?s=...` or `/en/vl_star.php?s=...`, including
other supported languages) are recognized. Missing or unexpected links, changed
names, or unconfigured performers retain the existing parser behavior. Native
Han/kana names still go to `japanese_name`; single-word stage names are unchanged.
Mappings cannot rename a performer or supply identity identifiers.

There are no default mappings. Set `actress_name_overrides: {}` or remove the field
to clear them in a config file; an explicit empty object or null also clears them
when replacing settings. You can also save a per-performer correction through
**Correct for future scrapes** in the review source viewer; see
[JavLibrary source-name interpretation and corrections](#javlibrary-source-name-interpretation-and-corrections).
The UI stores the same guarded configuration and keeps it across restarts. It
applies to future scrapes, including CLI runs using that configuration, not the
current movie or historical credits. Settings saves preserve this option; it is
rejected on other scrapers.

This is not automatic name-order detection and does not repair historical rows.
Verified database identities are not overwritten or promoted by a scrape. The
existing resolver still prefers exact first/last matches, falling back to a unique
reversed match only when no exact match exists. If both orders already identify
different catalog entries, review those identities and any credit collisions
before rescraping. User-owned credits, suppression, and name/order overrides retain
their existing protections; this setting is not a request to merge or reassign them.


### JavDB Scraper

JavDB can be useful as a supplemental source. It may require both proxy routing and FlareSolverr depending on your network/location.

For an exact JavDB video-code lookup, pass the full detail URL (for example,
`https://javdb.com/v/5aB3h`) to the CLI or a manual URL input. The existing URL
dispatcher calls `ScrapeURL`, so the page's published catalog ID can differ
from its video slug. A bare code such as `5aB3h` also resembles a remaster
catalog ID. All bare inputs with a recognized H/HD/AI remaster tail, including
E/Z catalog suffixes and letter-led forms such as `RCT156H`, use the guarded
catalog-search path. Such ambiguous bare inputs may now return not found
where the old guessed direct-URL shortcut returned a page; use the full URL
to state which page you intend. This
deliberately favors avoiding a wrong-release result over that shortcut's
bare-code compatibility.

```yaml
scrapers:
  javdb:
    enabled: false
    base_url: "https://javdb.com"
    # rate_limit: 1000      # Delay between requests in ms (0 = no delay)
    use_flaresolverr: false  # Enable to use global FlareSolverr for Cloudflare bypass
    # Per-scraper proxy override: enable and reference a named profile.
    # FlareSolverr is a sibling key (scrapers.javdb.flaresolverr), NOT nested under proxy.
    # proxy:
    #   enabled: true
    #   profile: main        # References scrapers.proxy.profiles.main
    # flaresolverr:
    #   enabled: true
    #   url: "http://localhost:8191/v1"
```

## Metadata Priority

Control which scraper's data is used for each field when multiple scrapers return results.

### Priority System

The priority list determines data precedence:

```yaml
metadata:
  priority:
    title:
      - r18dev  # Use R18.dev title first
      - dmm     # Fall back to DMM if R18.dev missing
```

If R18.dev returns a title, use it. If not, use DMM's title.

### Per-Field Priority Semantics

A per-field priority list is **exclusive**: when a field lists specific scrapers,
only those scrapers contribute to that field — the global `scrapers.priority`
list is **not** merged in as a fallback. This matches the original PowerShell
Javinizer behavior.

- **Key present with scrapers** (e.g. `series: [tokyohot]`): only the listed
  scrapers populate the field. If none of them ran or lack the field, the field
  is left empty (no global fallback).
- **Key absent**: the field inherits the global `scrapers.priority` list.
- **Key present as an empty list** (`series: []`): inherits the global list
  (equivalent to omitting the key).
- **Skip a field entirely**: point it at a scraper that won't run or use the
  `__skip__` sentinel (e.g. `series: ["__skip__"]`), which matches no scraper
  and leaves the field empty.

This exclusivity applies consistently to both the default scrape path and the
`--scrapers` / selected-scrapers path.

### Field-by-Field Priority

The [sample configuration](../configs/config.yaml.example) leaves each field list empty. All fields inherit `scrapers.priority` by default. The example below overrides that order to favor DMM for most fields and R18.dev for `poster_url`. Enable the sources you want to use under `scrapers`.

Valid field keys are exactly the 18 resolved by the aggregator: `id`, `content_id`, `title`, `original_title`, `description`, `release_date`, `runtime`, `director`, `maker`, `label`, `series`, `poster_url`, `cover_url`, `screenshot_url`, `trailer_url`, `actress`, `genre`, `rating`. Other keys (e.g. the legacy `alternate_title`) are not recognized and are ignored.

```yaml
metadata:
  priority:
    # Basic Information
    id:
      - dmm
      - r18dev
      - libredmm

    content_id:
      - dmm
      - r18dev
      - libredmm

    title:
      - dmm
      - r18dev
      - libredmm

    original_title:
      - dmm
      - r18dev
      - libredmm

    # Descriptions favor DMM (more detailed)
    description:
      - dmm
      - r18dev
      - libredmm

    # Release Information
    release_date:
      - dmm
      - r18dev
      - libredmm

    runtime:
      - dmm
      - r18dev
      - libredmm

    # Studio/Production
    director:
      - dmm
      - r18dev
      - libredmm

    maker:
      - dmm
      - r18dev
      - libredmm

    label:
      - dmm
      - r18dev
      - libredmm

    series:
      - dmm
      - r18dev
      - libredmm

    # Media — vertical poster favors R18.dev; cover/screenshots favor DMM
    poster_url:
      - r18dev
      - libredmm
      - dmm

    cover_url:
      - dmm
      - r18dev
      - libredmm

    screenshot_url:
      - dmm
      - r18dev
      - libredmm

    trailer_url:
      - dmm
      - r18dev
      - libredmm

    # Categorical
    actress:
      - dmm
      - r18dev
      - libredmm

    genre:
      - dmm
      - r18dev
      - libredmm

    # Ratings favor DMM
    rating:
      - dmm
      - r18dev
      - libredmm
```

### Customization Examples

**Prefer DMM for all fields:**
```yaml
metadata:
  priority:
    title:
      - dmm
      - r18dev
    description:
      - dmm
      - r18dev
    # ... repeat for all fields
```

**Use only R18.dev (ignore DMM):**
```yaml
scrapers:
  dmm:
    enabled: false

metadata:
  priority:
    title:
      - r18dev
    # ... only list r18dev
```

### Genre and Actress Settings

```yaml
metadata:
  ignore_genres: []        # List of genres to filter out
  required_fields: []      # Fields that must be present
```

**ignore_genres**: Array of genre names to exclude. Useful for filtering unwanted categories:

```yaml
metadata:
  ignore_genres:
    - "Uncensored"
    - "Amateur"
```

**required_fields**: Aggregation fails if the scraped movie lacks a required field.

### Local R18.dev Dump Lookup

Javinizer can download a snapshot of the r18.dev database into a local SQLite
sidecar. The `r18dev` scraper can use this snapshot for both ID resolution and
movie metadata.

```yaml
metadata:
  r18dev_dump:
    enabled: true                                # Activates automatically once the dump is downloaded (default: true)
    path: data/r18dev/r18dev_dump.db             # Sidecar SQLite path (relative to working dir)
    lookup_strategy: balanced
    max_age_days: 0
```

**enabled**: Whether the scraper consults the local dump. Defaults to `true`
— it is a no-op until the dump file exists, so it is safe to leave on. When
the file is absent, the scraper silently falls back to HTTP probing, so this
flag never blocks scraping.

**path**: Where the SQLite sidecar lives. Defaults to
`data/r18dev/r18dev_dump.db` (relative to the working directory, like the main
DB). Point this at a shared location to reuse one dump across multiple
Javinizer installs.

Besides `javinizer dump download`, the WebUI settings page can upload a dump manually (`r18.dev Dump` section): either the raw `r18dotdev_dump_YYYY-MM-DD.sql.gz` (downloaded anywhere — browser, another machine) or an already-built `r18dev_dump.db` sidecar copied from another install. Uploads can be up to 8 GiB, and need free disk space for two temporary copies. Installing the raw dump takes about 2.8 GB of free space, and the finished sidecar uses about 1.5 GB. Both are validated and hot-swapped; provenance for raw uploads comes from the filename, and embedded provenance of copied sidecars is preserved.

Raw `.sql.gz` uploads reject duplicate logical keys and NULL required keys before replacing the working dump; download/CLI imports retain their existing first-duplicate-wins behavior. Nullable fields and ignored tables remain allowed, with the existing optional-table rules unchanged.

Content IDs retain their original source casing, including association keys and media paths. Exact content-ID lookups take priority; ASCII-case-insensitive aliases are used only when they identify one raw ID. Case-distinct IDs are never merged. Fresh imports include an additional lookup index; older sidecars remain compatible without migration, although folded probes may scan them.

`lookup_strategy` controls when the scraper uses local metadata:

- `balanced` (default, also used for an empty value) prefers a direct DVD ID match or a trusted canonical content ID candidate, even when `dvd_id` is null. The local row must have a nonempty title in the requested language after cleanup and all fields listed in `metadata.required_fields`. Otherwise, the scraper tries HTTP candidates in canonical order and checks each response's identity before accepting its metadata.
- `legacy` uses direct DVD ID matches locally without checking the title or required fields. It fetches candidate metadata over HTTP.

`max_age_days` applies to both strategies. The default `0` disables expiry. A positive limit skips local metadata if the dump's UTC source date is older than the limit, missing, invalid, or in the future. The import date does not count. Negative values are invalid.

Translation runs after retrieval when available. Do not rely on it to supply a missing title, especially in raw mode.

The dump is managed with the `javinizer dump` command group — see
[`dump` in the CLI Reference](./03-cli-reference.md#dump) for `download`,
`update`, `status`, and `search`. The dump URL can be overridden with the
`JAVINIZER_R18DEV_DUMP_URL` environment variable (e.g. to use a mirror or
cache).

### CSV Settings (Legacy — Removed)

Javinizer Go replaced the PowerShell version's CSV-based actress/genre thumbprints with a SQLite database. The legacy `metadata.thumb_csv` and `metadata.genre_csv` keys are **not part of the config schema** and are silently ignored — they are not "maintained for backward compatibility". Use the database-backed features instead:

- Actress images: `metadata.actress_database` and the `javinizer actress` commands.
- Genre normalization: `metadata.genre_replacement` and the `javinizer genre` commands (see [Genre Management](./05-genre-management.md)).
- Word/text replacement: `metadata.word_replacement` and the `javinizer word` commands.
- Per-movie tags: `metadata.tag_database` and the `javinizer tag` commands.

## NFO Settings

Configure Kodi/Plex-compatible NFO file generation.

```yaml
metadata:
  nfo:
    enabled: true                    # Generate NFO files
    display_title: <TITLE>           # Movie display name in NFO (was display_name)
    filename_template: <ID>.nfo      # NFO filename pattern
    first_name_order: true           # Actress name order (true = First Last)
    actress_language_ja: false       # Use Japanese actress names
    per_file: false                  # One NFO per multi-part file when true
    unknown_actress_mode: skip       # skip (default) or fallback
    unknown_actress_text: Unknown    # Placeholder used in fallback mode
    actress_as_tag: false            # Add actress names as tags
    add_generic_role: false          # Add generic "Actress" role to all actresses
    alt_name_role: false             # Use alternate (Japanese) name in role field
    use_credited_name: false          # Use each movie's credited actress name
    include_originalpath: false      # Include source filename in NFO
    include_stream_details: false    # Include video stream metadata
    include_fanart: true             # Include fanart URL
    include_trailer: true            # Include trailer URL
    include_actress_images: true     # Include actress image URLs in NFO actor thumbs
    rating_source: r18dev            # Rating source identifier
    tag: []                          # Additional custom tags
    tagline: ""                      # Custom tagline template
    credits: []                      # Additional credits
```

### NFO Field Details

**enabled**: Master switch for NFO generation.

**display_title**: Template for the `<title>` field in NFO. Uses template tags (see [Template System](./04-template-system.md)). (The legacy `display_name` key was renamed to `display_title` and is no longer recognized.)

**filename_template**: Pattern for NFO filename. Default `<ID>.nfo` creates files like `IPX-535.nfo`.

**per_file**: When `true`, generate one NFO per multi-part file instead of one per movie. Default `false`.

**first_name_order**:
- `true`: "Momo Sakura"
- `false`: "Sakura Momo"

**actress_language_ja**: Use Japanese names when available (e.g., "桜空もも" instead of "Momo Sakura").

**unknown_actress_mode**: How to handle a movie with no actress. `skip` (default) omits the actress block entirely; `fallback` inserts `unknown_actress_text` as a placeholder actress.

**unknown_actress_text**: Placeholder text used when `unknown_actress_mode: fallback` and no actress is found.

**actress_as_tag**: If true, adds each actress name as a `<tag>` in the NFO for better searchability.

**add_generic_role**: If true, adds a generic "Actress" `<role>` to every actress entry.

**alt_name_role**: If true, uses the alternate (Japanese) name in the actress `<role>` field.

**use_credited_name**: If true, uses each movie's credited actress name instead of the canonical database name when generating NFO files.

**include_originalpath**: If true, records the original source filename in the NFO. Note the spelling: `include_originalpath` (no underscore between `original` and `path`).

**include_stream_details**: Adds `<fileinfo><streamdetails>` when video analysis returns stream information. If the video path is missing or analysis fails, Javinizer omits the section.

**include_fanart**: Includes `<fanart>` URL in NFO.

**include_trailer**: Includes `<trailer>` URL in NFO.

**include_actress_images**: Includes actress image URLs in `<actor><thumb>` metadata. Independent of
`output.download_actress`, which saves actress image files to disk — disable this to stop media
servers such as Emby, Jellyfin, or Plex from fetching actress images out of the NFO.

**rating_source**: Source identifier for the rating. The default is `r18dev`. Set `metadata.nfo.rating_source` explicitly to change it.

**tag**: Array of custom tags to add to every NFO. Entries support template tags (e.g. `"<ID>"`); entries that fail to render are dropped. Example:

```yaml
metadata:
  nfo:
    tag:
      - "JAV"
      - "Japanese"
```

**tagline**: Custom tagline template. Supports template tags (see [Template System](./04-template-system.md)); static text without tags is written as-is. Render or validation errors drop the tagline (with a warning) instead of failing NFO generation; context cancellation still aborts NFO generation.

**credits**: Additional credits to include.

## File Matching

Configure how Javinizer identifies JAV files and extracts IDs.

```yaml
file_matching:
  extensions:
    - .mp4
    - .mkv
    - .avi
    - .wmv
    - .flv
  min_size_mb: 0
  exclude_patterns:
    - '*-trailer*'
    - '*-sample*'
  regex_enabled: false
  regex_pattern: ([a-zA-Z|tT28]+-\d+[zZ]?[eE]?)(?:-pt)?(\d{1,2})?
```

### Field Details

**extensions**: File extensions to scan. Only files with these extensions are processed.

**min_size_mb**: Minimum file size in MB. Files smaller than this are ignored. Use this to filter out trailers/samples based on size.

**exclude_patterns**: Glob patterns to exclude. Files matching these patterns are skipped:
- `*-trailer*`: Excludes "IPX-535-trailer.mp4"
- `*-sample*`: Excludes "sample-video.mp4"

**regex_enabled**: Enable custom regex for ID extraction.

**regex_pattern**: Custom regex pattern for extracting JAV IDs. The default pattern matches:
- Standard IDs: `IPX-535`, `SSIS-123`
- With suffixes: `IPX-535Z`, `SSIS-123E`
- Multi-part: `IPX-535-pt1`, `IPX-535-cd2`, `IPX-535-disc1`, `IPX-535-disk1`
- Special formats: `T28-123`

### Custom Regex Examples

**Only 3-letter studio codes:**
```yaml
file_matching:
  regex_enabled: true
  regex_pattern: ([A-Z]{3}-\d+)
```

**Include 4-letter codes:**
```yaml
file_matching:
  regex_enabled: true
  regex_pattern: ([A-Z]{3,4}-\d+)
```

## Output Formatting

This example keeps the default names and disables screenshot, trailer, and actress image downloads. All five download options default to `true`.

```yaml
output:
  folder_format: "<ID> [<STUDIO>] - <TITLE> (<YEAR>)"
  file_format: "<ID><IF:MULTIPART>-pt<PART></IF>"
  subfolder_format: ["<ID>"]  # Optional nested folder hierarchy
  actress_sort_order: original
  actress_delimiter: ", "    # Legacy alias: delimiter
  download_cover: true
  download_poster: true
  download_extrafanart: false  # Screenshots in extrafanart/ subfolder
  download_trailer: false
  download_actress: false
```

### Undo and transaction backups

```yaml
output:
  allow_revert: false  # Default: Undo is opt-in
```

Enable **Allow Revert** before starting operations you want to undo. Each operation records this setting when it starts. When enabled, Javinizer retains displaced originals as journaled backups (such as `.nfo.dlbak.…`) for Undo. When disabled, successfully completed operations clean up their owned transaction backups instead of keeping persistent Undo data.

Temporary backups may still be needed while an update is in progress. Failed or interrupted operations, and cleanup failures, retain recovery data until it can be handled safely. Changing this setting does not delete historical backups, change an in-progress operation's recorded policy, or recreate Undo data for operations that completed with Undo disabled. Do not delete files merely because their names contain `.dlbak`; a retained file may be needed for recovery.

### Naming Templates

**folder_format**: Template for folder names. Example result (title abbreviated — IPX-535's actual title is much longer, and special characters are sanitized for filesystem compatibility):
```
IPX-535 [Idea Pocket] - 3, 2, 1, GO! Sudden Follow-Up... (2020)/
```

**file_format**: Template for filenames (extension added automatically). Example:
```
IPX-535.mp4
```

**subfolder_format**: Array of templates for creating nested folder hierarchies. This allows you to organize files into multiple subfolder levels before the main movie folder.

The default is `["<ID>"]`. To omit the extra ID folder, use an empty array:
```yaml
subfolder_format: []
```
Results in:
```
dest/
  IPX-535 [Idea Pocket] - 3, 2, 1, GO! Sudden Follow-Up... (2020)/
    IPX-535.mp4
```

Example with year organization:
```yaml
subfolder_format: ["<YEAR>"]
```
Results in:
```
dest/
  2020/
    IPX-535 [Idea Pocket] - 3, 2, 1, GO! Sudden Follow-Up... (2020)/
      IPX-535.mp4
```

Example with year and studio organization:
```yaml
subfolder_format: ["<YEAR>", "<STUDIO>"]
```
Results in:
```
dest/
  2020/
    Idea Pocket/
      IPX-535 [Idea Pocket] - 3, 2, 1, GO! Sudden Follow-Up... (2020)/
        IPX-535.mp4
  2021/
    S1 NO.1 STYLE/
      SSIS-123 [S1 NO.1 STYLE] - Title (2021)/
        SSIS-123.mkv
```

**Notes:**
- Empty subfolder values are skipped
- All template tags are supported (see [Template System](./04-template-system.md))
- Folder names are automatically sanitized for filesystem compatibility
- Can be overridden per-command with CLI flags
- SMB/NAS note: on some servers/clients, folder names that end with `.` can be shown as mangled short names (for example, `ABC123~1`). Javinizer trims trailing dots/spaces in generated folder names to avoid this.

See [Template System](./04-template-system.md) for available tags and modifiers.

### Download Options

**download_cover**: Download the horizontal cover/fanart image (`<ID>-fanart.jpg`).

**download_poster**: Download the vertical poster image (`<ID>-poster.jpg`).

**download_extrafanart**: Download screenshot images to `extrafanart/` subfolder (`fanart1.jpg`, `fanart2.jpg`, etc.).

**Note**: In the original Javinizer, screenshots and extrafanart refer to the same thing. The screenshots are saved in the `extrafanart/` subfolder as `fanart<number>.jpg` files for Kodi/Plex compatibility.

**download_trailer**: Download trailer video (`<ID>-trailer.mp4`). Trailers that a site only streams (HLS, used by AV Entertainment) are saved as `<ID>-trailer.ts`.

**download_actress**: Download actress thumbnail images to `.actors/` subfolder.

**actress_format**: Template for actress image filenames (default: `<ACTORNAME>.jpg`). Supports template variables like `<ID>`, `<ACTORNAME>`, etc. Examples:
- `<ACTORNAME>.jpg` - Default, matches original Javinizer (e.g., `白上咲花.jpg`)
- `<ID>_<ACTORNAME>.jpg` - Include movie ID (e.g., `SONE-860_白上咲花.jpg`)
- `actress-<ACTORNAME>.jpg` - With prefix (e.g., `actress-白上咲花.jpg`)

### Delimiter

**actress_delimiter**: String used to join multiple values (e.g., actress names, genres) in templates. The legacy `delimiter` key is retained as a backward-compatible alias and is copied into `actress_delimiter` during config normalization.

Example with `actress_delimiter: ", "`:
```
Actresses: Sakura Momo, Mikami Yua, Anzai Rara
```

### Actress Organization

**group_actress**: When `true` and a movie has multiple actresses, the `<ACTRESSES>` template tag resolves to a group folder name instead of listing individual names. Only affects templates that contain `<ACTRESSES>`. Default: `false`.

**group_actress_min**: Minimum number of actresses required to trigger group substitution when `group_actress` is enabled. Grouping applies when the actress count is greater than or equal to this value. Default: `2` (preserves the original "more than 1" behaviour — any 2+ actresses group). Set to `4` to mirror the original PowerShell Javinizer `>3` rule, where 4+ actresses collapse to the group name but 1–3 are listed individually. A value of `0` or negative is treated as `2`.

**group_actress_name**: Folder name used when `group_actress` is enabled and multiple actresses are found. Default: `@Group`.

**group_unknown_actress_name**: Folder name used when `group_actress` is enabled and the actress list is empty or contains only an unknown actress. Default: `@Unknown`.

Example with `group_actress: true`:
```
Template: <ACTRESSES>/<ID> - <TITLE>
Multiple actresses: @Group/IPX-535 - 3, 2, 1, GO! Sudden Follow-Up.../
Single actress:     Sakura Momo/IPX-535 - 3, 2, 1, GO! Sudden Follow-Up.../
```

### Actress Name Ordering

**actress_sort_order**: Sets the order of actresses for movies without a manual order.

- `original` (default) or an empty string keeps the source order.
- `alphabetical_asc` sorts by English family name, then given name, A to Z.
- `alphabetical_desc` sorts by the same names, Z to A.

Both alphabetical modes ignore case and put actresses without English names last. Ties keep their source order. `first_name_order` changes how each name appears, not the sort order.

A manual order takes precedence. New actresses follow the manually ordered actresses in source order. Reset the manual order to use this setting again.

**first_name_order**: Controls actress name ordering in template tags. Default: `false`.

- `false`: LastName FirstName (Japanese convention, e.g., `Sakura Momo`)
- `true`: FirstName LastName (Western convention, e.g., `Momo Sakura`)

Affects `<ACTRESSES>`, `<ACTRESS>`, and `<ACTRESSNAME>` tags. Does not affect `<FIRSTNAME>` and `<LASTNAME>` which always return raw name components.

> **Note:** `metadata.nfo.first_name_order` controls name formatting inside NFO files and defaults to `true`.

## Database Configuration

Configure the metadata cache database.

```yaml
database:
  type: sqlite
  dsn: data/javinizer.db
```

**type**: Database type. Currently only `sqlite` is supported.

**dsn**: Database connection string. For SQLite, this is the file path.

### Database Files

The database is created in `data/javinizer.db` and contains:
- Movie metadata cache
- Actress information
- Genre replacements
- Operation history

See [Database Schema](./06-database-schema.md) for table structure.

## Logging

Configure logging output to track operations, debug issues, and maintain audit trails.

```yaml
logging:
  level: info        # Log level: debug, info, warn, error
  format: text       # Log format: text or json
  output: stdout     # Output: stdout, stderr, or file path
```

### Field Details

**level**: Minimum log level to display:
- `debug`: All messages including debug info (verbose)
- `info`: Informational messages and above (default)
- `warn`: Warnings and errors only
- `error`: Errors only

**format**:
- `text`: Human-readable format with timestamps (default)
- `json`: Structured JSON for log aggregation tools (Elasticsearch, Splunk, etc.)

**output**:
- `stdout`: Standard output (console)
- `stderr`: Standard error (console)
- `/path/to/file.log`: Write to file (creates directory if needed)
- Multiple outputs: `stdout,/path/to/file.log` (comma-separated for dual output)

When `JAVINIZER_LOG_DIR` is set, Javinizer rewrites file targets in `logging.output` to that directory.
If `logging.output` only contains `stdout`/`stderr`, `JAVINIZER_LOG_DIR` does not create a file output.

**`JAVINIZER_LOG_DIR` resolution examples:**
- `logging.output: stdout` + `JAVINIZER_LOG_DIR=/javinizer/logs` -> `stdout` (unchanged)
- `logging.output: data/logs/javinizer.log` + `JAVINIZER_LOG_DIR=/javinizer/logs` -> `/javinizer/logs/javinizer.log`
- `logging.output: "stdout,data/logs/javinizer.log"` + `JAVINIZER_LOG_DIR=/javinizer/logs` -> `"stdout,/javinizer/logs/javinizer.log"`

**Log Rotation** (applies to file outputs only):
- `max_size_mb`: Maximum file size in megabytes before rotation. Set to `0` to disable rotation (default: `10`)
- `max_backups`: Maximum number of old log files to retain (default: `5`)
- `max_age_days`: Maximum number of days to retain old log files. Set to `0` for no age limit (default: `0`)
- `compress`: Compress rotated log files with gzip (default: `true`)

When rotation is enabled, log files are automatically rotated when they exceed `max_size_mb`. Old files are renamed with a timestamp suffix (e.g., `javinizer-2026-04-06T01-00-00.000.log.gz`).

### Examples

**Console output only:**
```yaml
logging:
  level: info
  format: text
  output: stdout
```

**File logging for support:**
```yaml
logging:
  level: info
  format: text
  output: data/logs/javinizer.log
```

**Dual output (console + file):**
```yaml
logging:
  level: info
  format: text
  output: "stdout,data/logs/javinizer.log"
```

**Dual output with rotation:**
```yaml
logging:
  level: info
  format: text
  output: "stdout,data/logs/javinizer.log"
  max_size_mb: 10      # Rotate at 10MB
  max_backups: 5       # Keep 5 old files
  compress: true       # Compress rotated files
```

**JSON logs for analysis:**
```yaml
logging:
  level: debug
  format: json
  output: /var/log/javinizer/operations.json
```

**Debug mode:**
```yaml
logging:
  level: debug
  format: text
  output: stdout
```

### CLI Override

Use the `--verbose` or `-v` flag to enable debug logging regardless of config:

```bash
javinizer -v scrape IPX-535
javinizer --verbose sort ~/Videos
```

This temporarily sets the log level to `debug` for that command.

### Log Rotation

Javinizer supports built-in log rotation for file outputs. Configure rotation using the `max_size_mb`, `max_backups`, `max_age_days`, and `compress` settings.

**Built-in rotation (recommended):**
```yaml
logging:
  output: "stdout,data/logs/javinizer.log"
  max_size_mb: 10      # Rotate when file reaches 10MB
  max_backups: 5       # Keep up to 5 rotated files
  max_age_days: 30     # Delete files older than 30 days
  compress: true       # Compress rotated files (.gz)
```

**External rotation (alternative):**

If you prefer external tools or need time-based rotation, set `max_size_mb: 0` to disable built-in rotation and use tools like logrotate:

**Linux/macOS (logrotate):**
```
/path/to/data/logs/javinizer.log {
    daily
    rotate 7
    compress
    missingok
    notifempty
}
```

**Manual cleanup:**
```bash
# Keep last 30 days
find data/logs/ -name "*.log" -mtime +30 -delete
```

### Troubleshooting

**Logs not appearing in file:**
- Check file permissions
- Verify directory exists (Javinizer creates it automatically)
- Check disk space

**Too many logs:**
- Change level from `debug` to `info` or `warn`
- Implement log rotation

**Need logs for support:**
1. Set output to file: `output: data/logs/support.log`
2. Set level to `debug`
3. Reproduce issue
4. Share the log file

## Configuration Examples

### Minimal Setup (Fast, Cover Only)

```yaml
output:
  download_poster: false
  download_extrafanart: false
  download_trailer: false
  download_actress: false

file_matching:
  min_size_mb: 100  # Skip trailers/samples
```

### Complete Setup (Download Everything)

```yaml
output:
  download_cover: true
  download_poster: true
  download_extrafanart: true
  download_trailer: true
  download_actress: true
```

### DMM-Only Setup

```yaml
scrapers:
  r18dev:
    enabled: false
  dmm:
    enabled: true
    scrape_actress: true

metadata:
  priority:
    title: [dmm]
    description: [dmm]
    # ... only DMM in all priorities
```

### Custom Folder Structure

```yaml
output:
  subfolder_format: ["<STUDIO>", "<YEAR>"]
  folder_format: "<ID> - <TITLE>"
  file_format: "<ID> - <TITLE>"
```

Result:
```
Idea Pocket/
  2020/
    IPX-535 - Beautiful Day/
      IPX-535 - Beautiful Day.mp4
```

## Validation

Check your configuration:

```bash
javinizer info
```

This loads the configuration and shows selected settings, including scraper status and the folder and file formats.

## Advanced Tips

1. **Backup your config**: Keep a copy of `config.yaml` with your preferred settings
2. **Test changes with dry-run**: Use `--dry-run` (`sort -n`) to preview organize operations without making changes
3. **Genre filtering**: Use `ignore_genres` to filter unwanted categories
4. **Priority tuning**: Experiment with different scraper priorities for best results
5. **Template testing**: Test folder/file formats before processing large batches

## Docker Deployment

### Path Configuration for Containers

When running Javinizer in a Docker container, the paths in your configuration must match what the **container** sees, not the host.

#### Linux Containers

```yaml
api:
  security:
    allowed_directories:
      - /data/videos    # Container path, not host path
```

In the [Docker quick start](../README.md#start-with-docker), change the media mount to `-v /host/videos:/data/videos`. For a new configuration, add `-e JAVINIZER_INIT_ALLOWED_DIRECTORIES=/data/videos` to the same `docker run` command. For an existing configuration, edit `api.security.allowed_directories` as shown above and restart the container.

#### Windows Containers

On Windows, run the published Linux image in Docker Desktop. For a host directory such as `C:\host\videos`, use `-v "C:\host\videos:/media"` and allow `/media` inside the container. See [Docker deployment](docker-deployment.md) for the complete command.

### WSL2 Considerations

When running on WSL2:

1. **Windows drives** are mounted at `/mnt/c/`, `/mnt/d/`, etc.
2. **UNC paths** to WSL distros: `\\wsl$\Ubuntu\path`
3. **Performance**: Accessing Windows files from WSL2 is slower than native Linux files

**Recommended**: Use WSL2 filesystem paths (`/home/user/videos`) for best performance.

### UNC Paths and Security

UNC paths (`\\server\share`) are blocked by default because they can leak NTLM credentials to remote servers. If you need UNC access:

```yaml
api:
  security:
    allow_unc: true
    allowed_unc_servers:
      - fileserver.local
      - nas.example.com
```

**Only allow UNC servers you trust.** The server receives your Windows authentication credentials when accessed.

### Common Docker Issues

| Symptom | Cause | Solution |
|---------|-------|----------|
| "path outside allowed directories" | Host path in config, container sees different path | Use container paths in config |
| Slow file scanning on Windows | Using `/mnt/c/` paths in WSL2 | Move files to WSL2 filesystem |
| UNC path blocked | UNC paths disabled by default | Enable `api.security.allow_unc` |
| Paths with spaces fail | Improper quoting | Use quotes in volume mounts |

### Docker Compose Example

```yaml
services:
  javinizer:
    image: ghcr.io/javinizer/javinizer-go:latest
    ports:
      - "8765:8765"
    volumes:
      - ./data:/javinizer
      - /media/videos:/media:ro
```

## Environment Variables

Environment variables override configuration file settings and are particularly useful for Docker deployments and secrets management.

### Core Environment Variables

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `JAVINIZER_CONFIG` | Optional | `configs/config.yaml` | Override config file path |
| `JAVINIZER_DB` | Optional | `data/javinizer.db` | Override database path |
| `JAVINIZER_LOG_DIR` | Optional | - | Relocate log file outputs to this directory |
| `JAVINIZER_TEMP_DIR` | Optional | `data/temp` | Override temp directory for file processing |
| `JAVINIZER_DATA_DIR` | Optional | `data` | Directory for the update cache (`update_cache.json`) |
| `JAVINIZER_R18DEV_DUMP_PATH` | Optional | `data/r18dev/r18dev_dump.db` | Override the R18.dev sidecar path |
| `LOG_LEVEL` | Optional | `info` | Override log level (`debug`, `info`, `warn`, `error`) |
| `UMASK` | Optional | `002` | Override file creation mask (e.g., `002` for `rwxrwxr-x`) |

### Docker Deployment Variables

These variables are specific to Docker deployments and container orchestration:

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `PUID` | Optional | `1000` | User ID for file ownership in container |
| `PGID` | Optional | `1000` | Group ID for file ownership in container |
| `TZ` | Optional | `UTC` | Container timezone (IANA format: `America/New_York`) |
| `HOST_PORT` | Optional | `8765` | Host port to expose Javinizer web UI |
| `CONTAINER_PORT` | Optional | `8765` | Container port for Compose mapping and health checks. Match `server.port`. |
| `FLARESOLVERR_HOST_PORT` | Optional | `8191` | Host port to expose FlareSolverr API |
| `MEDIA_PATH` | Recommended | - | Absolute path to media library on host system |

### Scraper API Keys

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `CHROME_BIN` | Optional | - | Path to Chrome/Chromium binary (auto-detected if empty) |
| `CHROME_PATH` | Optional | - | Alternative path to Chrome/Chromium binary |

Set `scrapers.javstash.api_key` before enabling JAVStash. The scraper reads this setting, not `JAVSTASH_API_KEY`.

### Translation Provider Credentials

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `METADATA_TRANSLATION_PROVIDER` | Optional | `openai` | `openai`, `deepl`, `google`, `openai-compatible`, or `anthropic` |
| `METADATA_TRANSLATION_SOURCE_LANGUAGE` | Optional | `ja` | Source language |
| `METADATA_TRANSLATION_TARGET_LANGUAGE` | Optional | `en` | Target language |
| `METADATA_TRANSLATION_TIMEOUT_SECONDS` | Optional | `60` | Positive timeout in seconds |
| `METADATA_TRANSLATION_APPLY_TO_PRIMARY` | Optional | `true` | Apply translations to primary fields |
| `METADATA_TRANSLATION_OVERWRITE_EXISTING_TARGET` | Optional | `true` | Replace existing target translations |
| `OPENAI_API_KEY` | Optional* | - | OpenAI API key for translation |
| `OPENAI_BASE_URL` | Optional | `https://api.openai.com/v1` | OpenAI API base URL |
| `OPENAI_MODEL` | Optional | `gpt-4o-mini` | OpenAI model for translation |
| `DEEPL_API_KEY` | Optional* | - | DeepL API key for translation |
| `GOOGLE_TRANSLATE_API_KEY` | Optional | - | Required only for paid mode |
| `OPENAI_COMPATIBLE_API_KEY` | Optional | - | Set if the endpoint requires authentication |
| `ANTHROPIC_API_KEY` | Optional* | - | Anthropic API key for translation |

\* OpenAI, DeepL (including free mode), and Anthropic require a key when enabled. For an OpenAI-compatible server, use `provider: openai-compatible` but put the model and base URL under `metadata.translation.openai_compatible`.

`TRANSLATION_PROVIDER`, `TRANSLATION_SOURCE_LANGUAGE`, and `TRANSLATION_TARGET_LANGUAGE` still work. Their `METADATA_` equivalents take precedence. For boolean overrides, only the literal `true` enables the setting.

### Version Check Variables

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `GH_TOKEN` | Optional | - | GitHub token for version check (higher priority) |
| `GITHUB_TOKEN` | Optional | - | GitHub token for version check (fallback) |

### Development Variables

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `JAVINIZER_DEV_MODE` | Optional | `true` in `javinizer-dev` | Compose development variable. Start Vite with `make web-dev` for hot reload. |
| `JAVINIZER_RUN_FLARESOLVERR_TESTS` | Optional | - | Enable FlareSolverr integration tests (`1` to enable) |
| `VITE_API_URL` | Optional | - | Frontend API URL for development |

### API Initialization Variables

These variables are applied during first-time configuration initialization:

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `JAVINIZER_INIT_SERVER_HOST` | Optional | `localhost` | Initial server host |
| `JAVINIZER_INIT_ALLOWED_DIRECTORIES` | Optional | - | Comma-separated list of allowed directories |
| `JAVINIZER_INIT_ALLOWED_ORIGINS` | Optional | - | Comma-separated list of allowed CORS origins |

### Priority Order

Environment variables override configuration file values in the following order (highest priority first):

1. **Environment variables** (e.g., `LOG_LEVEL`, `JAVINIZER_DB`)
2. **Configuration file** (`configs/config.yaml`)
3. **Default values** (from `DefaultConfig()`)

### Docker Example

Create a `.env` file from the example:

```bash
cp .env.example .env
```

Example `.env` file for Docker:

```bash
# User/Group mapping
PUID=1000
PGID=1000

# Ports
HOST_PORT=8765
FLARESOLVERR_HOST_PORT=8191

# Timezone
TZ=America/New_York

# Media library path (REQUIRED for Docker)
MEDIA_PATH=/path/to/your/jav-library

# Optional overrides
LOG_LEVEL=debug
UMASK=002
```

Docker Compose automatically loads variables from `.env` file.

## Required vs Optional Settings

Javinizer is designed to work out-of-the-box with minimal configuration. Most settings have sensible defaults, and the application will start successfully without any configuration file (it will create one automatically).

### Settings That Cause Startup Failure

The following settings will cause the application to fail on startup if misconfigured:

| Setting | Failure Condition | Error Message |
|---------|------------------|---------------|
| Config file parsing | Invalid YAML syntax | `Failed to load config: <error>` |
| Config version | Newer version than supported | `config version X is newer than supported version Y; please update Javinizer` |
| Scraper priority | `scrapers.priority: []` | `scrapers.priority must list at least one scraper` |
| JAVStash scraper | Enabled without `scrapers.javstash.api_key` | `javstash: api_key is required (set in config)` |
| Scrapers proxy | `enabled: true` without `default_profile` | `scrapers.proxy.default_profile is required when scrapers.proxy.enabled is true` |
| Scrapers proxy | `default_profile` / per-scraper `profile` references an unknown profile | `scrapers.proxy.default_profile references unknown profile "X"` |

**Note:** Javinizer creates a default configuration file on first run if one doesn't exist. No settings are required to be set manually.

### Settings That Cause Scraping Failure

These settings don't prevent startup but may cause operations to fail:

| Setting | Failure Condition | Context |
|---------|------------------|---------|
| Proxy profile | Enabled proxy whose selected profile has an empty `url` | Requests go direct (no proxy); may fail on region-blocked sources |
| Translation provider | Missing required credentials | Check the [provider requirements](#translation-provider-credentials) before enabling translation |
| Required fields | Missing required field data | Aggregation fails if `metadata.required_fields` has missing data |

### Settings with Validation Warnings

The application logs warnings for misconfigured settings but continues to run:

| Setting | Warning Condition | Behavior |
|---------|------------------|----------|
| Umask | Invalid octal value | Error logged, umask not applied |

### Default Behavior Without Configuration

When no configuration file exists:

1. **Config creation**: Javinizer writes `config_version: 3` and applies first-run environment settings. Omitted keys use defaults.
2. **Database**: SQLite database created at `data/javinizer.db`
3. **Logs**: Output to `stdout` and `data/logs/javinizer.log`
4. **Scrapers**: Only `r18dev` is enabled.
5. **Server**: Binds to `localhost:8765`
6. **Security**: Empty allowed directories denies all API file access (secure by default). Configure `api.security.allowed_directories` to enable access.

### Minimal Configuration Required

For most use cases, you only need to customize:

```yaml
config_version: 3
# Required for API file operations (empty allowed_directories denies all access)
api:
  security:
    allowed_directories:
      - /path/to/media
```

All other settings have working defaults.

## Default Values

Javinizer provides sensible defaults for all configuration options. These defaults are defined in the `DefaultConfig()` function and ensure the application works immediately after installation.

### Server Defaults

```yaml
server:
  host: localhost
  port: 8765

api:
  security:
    allowed_directories: []  # Empty = deny all API file access (secure by default)
    denied_directories: []   # Only built-in system directories blocked
    max_files_per_scan: 10000
    scan_timeout_seconds: 30
    rate_limit:
      requests_per_minute: 60
    trusted_proxies: []
    force_secure_cookies: false
    allowed_origins:
      - "http://localhost:8765"
      - "http://localhost:5173"
      - "http://localhost:5174"
      - "http://127.0.0.1:8765"
      - "http://127.0.0.1:5173"
      - "http://127.0.0.1:5174"
```

### Scraper Defaults

```yaml
scrapers:
  user_agent: ""  # Default: Chrome-like UA. r18dev uses the Javinizer UA automatically.
  referer: "https://www.dmm.co.jp/"
  timeout_seconds: 30          # per-HTTP-request timeout for every scraper without its own `timeout` (1–300, default 30)
  request_timeout_seconds: 180 # time allowed for all scrapers to answer for one movie (1–600, default 180); a scraper still running then fails as timed out and the other scrapers' results are kept
  priority:
    - r18dev
    - libredmm
    - dmm
    - javlibrary
    - javdb
    - javbus
    - jav321
    - mgstage
    - tokyohot
    - aventertainment
    - caribbeancom
    - dlgetchu
    - fc2
    - javstash
    - xcity
    - avchannel
  scrape_actress: true
  flaresolverr:
    enabled: false
    url: "http://localhost:8191/v1"
    timeout: 30
    max_retries: 3
    session_ttl: 300
  browser:
    enabled: false
    timeout: 30
    max_retries: 3
    headless: true
    stealth_mode: true
  proxy:
    enabled: false
    default_profile: "main"
    profiles:
      main:
        url: ""
        username: ""
        password: ""
      backup:
        url: ""
        username: ""
        password: ""
```

### File Matching Defaults

```yaml
file_matching:
  extensions:
    - .mp4
    - .mkv
    - .avi
    - .wmv
    - .flv
  min_size_mb: 0
  exclude_patterns:
    - '*-trailer*'
    - '*-sample*'
  regex_enabled: false
  regex_pattern: '([a-zA-Z|tT28]+-\d+[zZ]?[eE]?)(?:-pt)?(\d{1,2})?'
```

### Automatic poster fallback

`output.poster_fallback_mode` controls only automatically generated posters when a native poster is unavailable or the source requires fallback. Native poster downloads and explicit manual crops are unchanged.

- `legacy` (default, also used for an empty value): preserve the existing crop behavior.
- `center`: crop centrally to an exact 2:3 portrait, discarding outer image content as needed.
- `fit`: preserve the whole image, centered on a dark neutral (RGB 32, 32, 32) 2:3 canvas without enlarging the image content.

For `center` and `fit`, `max_poster_height` must be 0 (uncapped) or at least 3. Output height is rounded down to a multiple of 3 when capped to preserve exact integer 2:3 dimensions. Minimum output is 2×3 pixels; tiny inputs may be enlarged by `center`. New modes reject outputs exceeding 16 Mi pixels to prevent excessive canvas allocation, including very tall or narrow sources. Set `max_poster_height: 1500` (or another cap at most 5016) if this limit is reached. Review source previews for these modes are not a generated-output guarantee: automatic fallback is applied during processing. Manual crop adjustments still take precedence.

`output.max_image_width` / `output.max_image_height` and `output.max_image_size_kb` limit downloaded cover, poster and extrafanart images (0, the default, disables each limit). An image larger than the width x height box is scaled down proportionally to fit it (with a 3000x3000 box, 4000x2000 becomes 3000x1500); an image larger than the size limit is re-encoded. In both cases, and when both apply, the image is decoded once and encoded once as JPEG at `output.image_quality` (1–100, default 85); the result is not re-checked, so choose a resolution cap that lands under the size cap at that quality. Images within all limits are left untouched, and so is an image whose size-only re-encode would not come out smaller. Posters cropped from a cover are fitted to the same limits after cropping; the cover itself is kept as downloaded for cropping, so manual crop bounds stay valid. Re-encoding is skipped for destinations without a `.jpg`/`.jpeg` name. This is useful with high-resolution sources such as `xcity`, whose spreads can exceed 5 MB.

### Output Defaults

```yaml
output:
  folder_format: "<ID> [<STUDIO>] - <TITLE> (<YEAR>)"
  file_format: "<ID><IF:MULTIPART>-pt<PART></IF>"
  subfolder_format: ["<ID>"]
  actress_sort_order: original
  actress_delimiter: ", "
  max_title_length: 100
  max_path_length: 240
  # Max height in pixels for cropped posters. 0 = no cap (preserve source resolution).
  # When a cropped poster exceeds this height, it is downscaled preserving aspect ratio.
  max_poster_height: 0
  # Limits for downloaded cover, poster and extrafanart images. 0 = no limit.
  max_image_width: 0
  max_image_height: 0
  max_image_size_kb: 0
  image_quality: 85
  # Automatic fallback only; native posters and manual crops are unchanged.
  # legacy: existing behavior; center: centered 2:3 crop; fit: full image with dark padding.
  poster_fallback_mode: legacy
  move_subtitles: false
  subtitle_extensions:
    - .srt
    - .ass
    - .ssa
    - .smi
    - .vtt
  # Move files instead of copying (default: false / copy). Persisted by the TUI Settings toggle.
  move_files: false
  rename_file: true
  rename_folder_in_place: false
  allow_revert: false
  group_actress: false
  # group_actress_name: "@Group"
  # group_unknown_actress_name: "@Unknown"
  # first_name_order: false
  poster_format: "<ID><IF:MULTIPART>-pt<PART></IF>-poster.jpg"
  fanart_format: "<ID><IF:MULTIPART>-pt<PART></IF>-fanart.jpg"
  trailer_format: "<ID>-trailer.mp4"
  screenshot_format: "fanart<INDEX>.jpg"
  screenshot_folder: "extrafanart"
  screenshot_padding: 1
  actress_folder: ".actors"
  actress_format: "<ACTORNAME>.jpg"
  download_cover: true
  download_poster: true
  download_extrafanart: true
  download_trailer: true
  download_actress: true
  download_timeout: 120
```

### Database Defaults

```yaml
database:
  type: sqlite
  dsn: data/javinizer.db
  log_level: silent
```

### Logging Defaults

```yaml
logging:
  level: info
  format: text
  output: "stdout,data/logs/javinizer.log"
  max_size_mb: 10
  max_backups: 5
  max_age_days: 0
  compress: true
```

### Performance Defaults

```yaml
performance:
  max_workers: 5
  worker_timeout: 300
  buffer_size: 100
  update_interval: 100
```

### System Defaults

```yaml
system:
  umask: "002"
  version_check_enabled: true
  version_check_interval_hours: 24
  version_check_stable_only: false
  temp_dir: data/temp
  image_cache_enabled: true
  image_cache_ttl_hours: 168
  image_cache_max_size_mb: 512
```

### NFO Defaults

```yaml
metadata:
  nfo:
    enabled: true
    display_title: "<TITLE>"
    filename_template: "<ID>.nfo"
    first_name_order: true
    actress_language_ja: false
    per_file: false
    unknown_actress_mode: "skip"
    unknown_actress_text: "Unknown"
    actress_as_tag: false
    add_generic_role: false
    alt_name_role: false
    use_credited_name: false
    include_originalpath: false
    include_stream_details: false
    include_fanart: true
    include_trailer: true
    include_actress_images: true
    rating_source: "r18dev"  # First scraper in default priority list
    tag: []
    tagline: ""
    credits: []
```

### Translation Defaults

```yaml
metadata:
  translation:
    enabled: false
    provider: openai
    source_language: ja
    target_language: en
    timeout_seconds: 60
    apply_to_primary: true
    overwrite_existing_target: true
    fields:
      title: true
      original_title: true
      description: true
      director: true
      maker: true
      label: true
      series: true
      genres: true
      actresses: true
    openai:
      base_url: "https://api.openai.com/v1"
      api_key: ""
      model: "gpt-4o-mini"
    deepl:
      mode: "free"
      base_url: ""
      api_key: ""
    google:
      mode: "free"
      base_url: ""
      api_key: ""
    openai_compatible:
      base_url: "http://localhost:11434/v1"
      api_key: ""
      model: ""
      enable_thinking: false
    anthropic:
      base_url: "https://api.anthropic.com"
      api_key: ""
      model: "claude-sonnet-4-20250514"
```

### Metadata Management Defaults

```yaml
metadata:
  actress_database:
    enabled: true
    auto_add: true
    convert_alias: false
  genre_replacement:
    enabled: true
    auto_add: true
  word_replacement:
    enabled: false  # Opt-in: rewrites all text fields from the replacement database
  tag_database:
    enabled: false
  ignore_genres: []
```

**word_replacement**: Opt-in (default `false`). When enabled, text fields are
rewritten using the word-replacement database. Because it rewrites all text
fields, it is off by default — enable it only if you maintain a replacement
database.

### How Defaults Are Applied

1. **First run**: Javinizer creates a minimal v3 file and reads omitted settings from defaults.
2. **Config migration**: Javinizer backs up v0 through v2 files and replaces their settings with defaults.
3. **Environment overrides**: Environment variables override both config and defaults
4. **CLI flags**: Command-line flags override all other sources

To view a summary of the active configuration:

```bash
javinizer info
```

## Per-Environment Configuration

Javinizer does not use separate configuration files for different environments (development, staging, production). Instead, use environment variables and Docker configurations for environment-specific settings.

### Environment Variable Strategy

Use environment variables to override settings per environment:

**Development:**
```bash
export LOG_LEVEL=debug
export JAVINIZER_DB=data/javinizer-dev.db
export JAVINIZER_TEMP_DIR=/tmp/javinizer-dev
javinizer web
```

**Production:**
```bash
export LOG_LEVEL=info
export JAVINIZER_DB=/var/lib/javinizer/javinizer.db
export UMASK=022
javinizer web
```

### Docker Environment Configuration

Docker deployments use `.env` files for per-environment settings:

**Development (`.env.dev`):**
```bash
LOG_LEVEL=debug
JAVINIZER_DEV_MODE=true
VITE_API_URL=http://localhost:8765
```

**Production (`.env.prod`):**
```bash
LOG_LEVEL=info
TZ=UTC
PUID=1000
PGID=1000
UMASK=022
```

The repository's `docker-compose.yml` loads `.env` into both Javinizer services. Keep that file in place. `--env-file` selects values for Compose variable substitution, not a replacement for the service's `env_file`. To pass a different file into the container, change the service's `env_file` too.

```bash
# Development
docker compose --env-file .env.dev up javinizer-dev

# Production
docker compose --env-file .env.prod up
```

### Config File Location Strategy

For different environments, maintain separate config directories:

```bash
# Directory structure
configs/
  ├── config.yaml           # Default/shared config
  ├── dev/
  │   └── config.yaml       # Development overrides
  └── prod/
      └── config.yaml       # Production overrides

# Development
export JAVINIZER_CONFIG=configs/dev/config.yaml
javinizer web

# Production
export JAVINIZER_CONFIG=configs/prod/config.yaml
javinizer web
```

### Docker Volume Strategy

Use Docker volumes to inject environment-specific configuration:

```yaml
# docker-compose.yml
services:
  javinizer:
    image: ghcr.io/javinizer/javinizer-go:latest
    volumes:
      - ./data/prod:/javinizer  # Writable config, database, logs, and temporary files
```

### Common Environment-Specific Settings

**Security (production only):**
```yaml
api:
  security:
    allowed_directories:
      - /media
    allowed_origins:
      - "https://javinizer.example.com"
```

**Logging (per environment):**
- Development: `LOG_LEVEL=debug`
- Staging: `LOG_LEVEL=info`
- Production: `LOG_LEVEL=warn`

**Database (per environment):**
- Development: `JAVINIZER_DB=data/javinizer-dev.db`
- Production: `JAVINIZER_DB=/var/lib/javinizer/javinizer.db`

**CORS origins (per environment):**
- Development: `http://localhost:5174`
- Production: `https://your-domain.com`

### Secrets Management

For production deployments, avoid storing sensitive values in config files:

**Using environment variables for secrets:**
```bash
# Translation API keys
export OPENAI_API_KEY=sk-...
export DEEPL_API_KEY=...

# GitHub token for version check
export GH_TOKEN=ghp_...
```

**Using Docker secrets:** Javinizer reads `OPENAI_API_KEY`, not `OPENAI_API_KEY_FILE`. If you mount a secret as a file, configure your launcher to read it and export `OPENAI_API_KEY` before starting Javinizer.

**Using Kubernetes secrets:**
```yaml
apiVersion: v1
kind: Secret
metadata:
  name: javinizer-secrets
type: Opaque
data:
  openai-api-key: <base64-encoded>
---
apiVersion: apps/v1
kind: Deployment
spec:
  template:
    spec:
      containers:
      - name: javinizer
        env:
        - name: OPENAI_API_KEY
          valueFrom:
            secretKeyRef:
              name: javinizer-secrets
              key: openai-api-key
```

---

**Next**: [CLI Reference](./03-cli-reference.md)

#### JavLibrary source-name interpretation and corrections

JavLibrary's English cast labels can use different name orders. A label such as
`Yorimoto Shiori` does not prove that all labels are family-name-first, and an
actor's nationality or Japanese alias is not evidence of a romanized split.

Raw JavLibrary scrape results now optionally include `cast_name_provenance`, an
array aligned with `actresses`. Each item carries `source`, `source_id`, the
HTML-decoded `display_name`, and one of these interpretation states:

- `unknown_order`: the source has not established given/family order. The
  existing `first_name` and `last_name` values remain compatibility fields, not
  verified components. Use `display_name` to show the source's original label.
- `user_corrected`: an explicit, valid source-ID-and-label-guarded correction
  supplied the components. This describes a user choice, not verified identity.
- `native_unsplit`: native-script text is preserved in `japanese_name`.
- `single_name`: the single displayed name is preserved without inventing a
  family name.

Missing provenance (including other sources and older cached results) does not
mean that a split is verified. Provenance is source metadata, not a canonical
actor ID, identity merge instruction, or historical credit edit. The optional
catalog-name output continues to report catalog consistency separately; it does
not promote a source's unknown name order to authoritative linguistic knowledge.

In the review source viewer, select the JavLibrary cast and choose **Correct for future
scrapes** for a multi-part label. The original displayed label remains visible.
Enter the given and family components or use the swap helper; together they must
reconstruct the same label in either order. Confirm that the correction is for
future scrapes, then save. Native-script and single names do not require a split.

Corrections reuse `scrapers.javlibrary.actress_name_overrides`, persist across
restart, and apply after a successful configuration reload. Saving does not edit
the current movie, catalog actors, existing NFOs, or historical credits. Rescrape
the movie when you want to review newly interpreted metadata. A changed source
label stops an old correction from applying. If someone else changed the saved
rule while the form was open, reload the current rule before saving again.

A successful correction refreshes the shared settings cache. If a separate tab
already has unsaved edits in the full Settings form, reload that form before
saving it: full-settings saves retain their existing whole-configuration behavior
and can replace a newer correction with the older rule shown in that tab. The
correction dialog itself detects conflicting edits to its rule and never submits
unrelated settings.

If saving cannot restore configuration after a reload failure, or saved
corrections disagree with the running configuration, the dialog stops rather
than guessing whether a retry is safe. Check and repair the saved configuration
before reopening the correction flow. It will not silently merge inconsistent
rules or treat an unapplied disk change as an active correction.
