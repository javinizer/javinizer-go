# API Reference

The web UI uses the REST API for scraping, file organization, and catalog management.

## Overview

- **Base URL**: `http://localhost:8765/api/v1`
- **Content Type**: `application/json`
- **Authentication**: A session or an `Authorization: Bearer <token>` header
- **WebSocket**: Real-time progress updates at `/ws/progress`

## Getting Started

### Start the API Server

Start the server with `javinizer web`. It uses `server.port`, which defaults to `8765`. For a single run on another port, use `javinizer web --port 9000` and change the port in the examples below.

For containers, follow the [Docker quick start](../README.md#start-with-docker). The server checks the connecting address on first setup, so publishing the port alone does not grant setup access.

### Interactive API documentation

[Scalar](http://localhost:8765/docs) and [Swagger UI](http://localhost:8765/swagger/index.html) both use the [generated specification](http://localhost:8765/swagger/doc.json). It does not include every route. For example, see [Profiles](#profiles) below for the profile endpoints. The [server route test](../internal/api/server/server_test.go) checks the registered paths and methods.

### First-run authentication setup

Before you create an administrator account, protected routes return `503`. Open [the web UI](http://localhost:8765/) on the server machine to set up the account, or use the API below. The web UI stores its cookie in your browser. To create a separate cookie for curl after browser setup, use `/api/v1/auth/login` instead of `/api/v1/auth/setup` and supply your existing username.

This Bash example uses `jq` to encode the password without putting it in shell history. Run it in a private directory. Choose a unique password of at least eight characters. If `JAVINIZER_SETUP_SECRET` is set, setup also requires the matching `X-Setup-Secret` header.

```bash
umask 077
read -rsp 'Password: ' password
printf '\n'
printf '%s' "$password" | jq -Rs '{username:"admin",password:.}' | \
  curl -fsS -c cookies.txt -H 'Content-Type: application/json' \
    --data-binary @- http://localhost:8765/api/v1/auth/setup
unset password
curl -fsS -b cookies.txt http://localhost:8765/api/v1/movies
```

Keep `cookies.txt` private. The examples below use `-b cookies.txt` to send the session cookie. Use the same hostname throughout so curl can match the cookie to the server.

**Reset credentials:** Keep the server private until setup is complete. Resetting the login does not revoke API tokens stored in the database.
1. Stop server
2. Move `auth.credentials.json` and any `auth.sessions.json` from the active config directory into a secure backup directory.
3. Restart server and run setup again

## API Endpoints

### Movies

Scrape, retrieve, and manage movie metadata.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `POST` | `/api/v1/scrape` | Scrape metadata for a JAV ID |
| `GET` | `/api/v1/movies` | List all movies in database |
| `GET` | `/api/v1/movies/:id` | Get movie metadata by ID |
| `POST` | `/api/v1/movies/:id/rescrape` | Force re-scrape movie metadata |
| `POST` | `/api/v1/movies/:id/compare-nfo` | Compare database metadata with NFO file |

**Example - Scrape movie:**
```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/scrape \
  -H "Content-Type: application/json" \
  -d '{"id": "IPX-535"}'
```

**Example - List movies:**
```bash
curl -b cookies.txt http://localhost:8765/api/v1/movies
```

### Confirmed offline actress-name jobs

The disabled-by-default `/api/v1/actress-name-sync` API supports offline source
discovery, complete batch review, explicit confirmation, bounded durable job and
task receipts, and cancellation. It does not infer actor identity or enable
recurring synchronization. See the [offline actress-name API guide](19-offline-actress-name-sync.md)
for provisioning, startup configuration, exact request schemas, authentication,
CSRF headers, retry semantics and limitations.

### Actresses

Manage actress database with images and metadata.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/actresses` | List all actresses in database |
| `GET` | `/api/v1/actresses/:id` | Get actress by ID |
| `GET` | `/api/v1/actresses/search` | Search actresses by name |
| `POST` | `/api/v1/actresses` | Create new actress entry |
| `PUT` | `/api/v1/actresses/:id` | Update actress metadata |
| `DELETE` | `/api/v1/actresses/:id` | Delete actress from database |
| `GET` | `/api/v1/actresses/alias-group` | Look up the alias group for `?name=...` |
| `GET` | `/api/v1/actresses/collisions` | List credit conflicts |
| `POST` | `/api/v1/actresses/collisions/:id/resolve` | Resolve a conflict |
| `POST` | `/api/v1/actresses/credits/:id/override` | Change a movie-specific credit override |
| `POST` | `/api/v1/actresses/credits/:id/suppress` | Change credit suppression |
| `POST` | `/api/v1/actresses/merge/preview` | Preview a target/source merge and field conflicts |
| `POST` | `/api/v1/actresses/merge` | Apply a target/source merge with conflict resolutions |
| `GET` | `/api/v1/actresses/export` | Export the full actress database as a JSON array (streamed) |
| `POST` | `/api/v1/actresses/import` | Import/update actresses from a JSON array |
| `GET` | `/api/v1/actresses/candidates` | List pending candidates; `?dismissed=true` lists dismissed candidates instead |
| `POST` | `/api/v1/actresses/candidates/:id/promote` | Confirm an unverified candidate as a shared actor identity |
| `POST` | `/api/v1/actresses/candidates/:id/dismiss` | Hide a candidate from the pending review queue only |
| `POST` | `/api/v1/actresses/candidates/:id/restore` | Restore a dismissed candidate to the pending review queue |

**Candidate review decisions:** Dismiss is reversible from the Dismissed filter. It does
not delete or change the actor, remove movie credits, resolve collisions, suppress
cast entries, or alter identity matching. Existing movie credits remain active.
Use movie-credit suppression for “this actor is not in this movie,” not dismissal.

Candidate lists retain the `{ candidates, total }` response shape and `limit`/`offset`
pagination; `total` is specific to the selected pending/dismissed list. Omitted
`dismissed` defaults to false. Invalid boolean values return 400. Both lists contain
only unverified identities and use deterministic newest-update-first ordering, then ID.
Dismiss/restore require no body and return `{ "ok": true }`; repeats are idempotent.
Invalid IDs return 400, missing identities 404, and verified identities 409.
Promotion of a dismissed candidate returns 409: restore it before promoting.

Dismissal is stored separately from the actor and retained through rescrapes that
resolve to that same identity. It is not a global name/source blacklist; a distinct
identity can still appear as a new candidate. Dismissed identities are protected
from stale-candidate garbage collection so they remain available for restoration.
Explicit global actor deletion remains destructive and removes its dismissal record;
merging an identity is likewise a separate catalog action, not a queue decision.

**Example - Search actresses:**
```bash
curl -b cookies.txt "http://localhost:8765/api/v1/actresses/search?q=Sakura"
```

**Example - Merge preview:**
Both merge endpoints accept optional `policy` (`fill_empty`, the backwards-compatible default, or `preserve_target`) and `resolutions` mapping scalar field names to `target` or `source`. Unknown policies/fields/decisions return 400. Explicit decisions override the policy, including intentional blank strings or DMM ID zero.

Preview adds `policy` and `fields` alongside the existing `conflicts`, `default_resolutions`, and `proposed_merged` contract. `fields` contains all five resolvable scalars (`dmm_id`, `first_name`, `last_name`, `japanese_name`, `thumb_url`), each with `field`, `target_value`, `source_value`, `default_resolution` (policy alone) and `result_value` (including explicit decisions). Blank and zero values are included. Legacy conflicts remain limited to differing nonempty values.

Execution recomputes decisions against transaction-current rows rather than persisting preview values. The source is deleted atomically with the merge; retaining target DMM ID zero may discard a positive source DMM ID. The policy does not freeze aliases, credits, actor identity, ownership, origin, quarantine or associations, whose existing protected semantics remain unchanged.

```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/actresses/merge/preview \
  -H "Content-Type: application/json" \
  -d '{"target_id": 12, "source_id": 34}'
```

**Example - Apply merge:**
```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/actresses/merge \
  -H "Content-Type: application/json" \
  -d '{
    "target_id": 12,
    "source_id": 34,
    "resolutions": {
      "first_name": "source",
      "thumb_url": "target"
    }
  }'
```

**Merge status codes:**
- `400`: Invalid IDs, same target/source IDs, or invalid `resolutions` payload.
- `404`: Target or source actress not found.
- `409`: Merge would violate uniqueness constraints (for example `dmm_id` collision).

**Example - Export actresses:**
```bash
curl -b cookies.txt http://localhost:8765/api/v1/actresses/export -o actresses.json
```

`GET /api/v1/actresses/export` streams the entire actress table as a JSON array with `Content-Type: application/json`. Rows are emitted in chunks of 1000 so large libraries (100k+ actresses) do not need to fit in memory. The output is a plain JSON array of actress objects, suitable for backup or migration.

The inline `aliases` field (for example, `Stage A|Stage B`) is stored metadata only. Importing it does not create trusted `actress_aliases` mappings, participate in identity matching or candidate quarantine, or move movie credits. Curated `actress_aliases` mappings are separate resolver evidence and must be managed deliberately. The field is preserved in actress records and exports; not every UI displays it.

**Example - Import actresses:**
```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/actresses/import \
  -H "Content-Type: application/json" \
  -d '{
    "actresses": [
      {
        "dmm_id": 12345,
        "first_name": "Sakura",
        "last_name": "Momo",
        "japanese_name": "\u685c\u7a7a\u3082\u3082",
        "thumb_url": "https://example.com/thumb.jpg",
        "aliases": "\u3055\u304f\u3089\u3082\u3082"
      }
    ]
  }'
```

`POST /api/v1/actresses/import` accepts `{"actresses": [...]}` (request body capped at 10 MB). Each item may carry `dmm_id`, `first_name`, `last_name`, `japanese_name`, `thumb_url`, and `aliases`. Matching uses positive DMM identity first, then exact canonical-name representations; ambiguous matches are errors. The default preserves existing protected names and thumbnails, filling missing fields rather than replacing them. Negative `dmm_id` values and items with both `first_name` and `japanese_name` empty are errors.

For managed import-owned identities, set top-level `"overwrite_names": true` to replace supplied nonempty names. Sparse/empty name fields never clear names. User-owned records remain protected. Verified imported thumbnails, stable IDs, credit ownership, original scraper evidence and manual credit choices are preserved. Canonical renames use the transactional alias/collision lifecycle and invalidate stale translations and affected rendered movie state.

New identities created by the importer are managed for later name overwrites. The upgrade marks no existing identity as managed: historical manual edits are ambiguous and remain protected. Ordinary/default reimports never enroll legacy records.

After backing up the database and reviewing selected records, add `"overwrite_legacy_names": true` alongside `"overwrite_names": true` to overwrite ambiguous import-owned records in this request only. Future imports remain protected unless they repeat this explicit legacy override. Using the legacy option without `overwrite_names` returns HTTP 400 before any row is imported. The override never bypasses user ownership, known revoked eligibility, or identity conflicts.

Catalog/review name edits and merges durably revoke eligibility. Other non-import canonical-name or origin changes revoke conservatively too, so revocation is not necessarily evidence of a manual edit. No-op/thumbnail-only edits preserve eligibility. Provenance is internal and cannot be supplied through JSON or ordinary model updates. Import writes preserve their transaction-local prior eligibility; failed writes roll back both identity and provenance.

Scrape candidates and unknown-origin identities without revoked eligibility retain normal import promotion: supplied metadata may be applied while the row becomes verified/import-owned. Overwrite mode retains omitted names/thumbnails. Promotion does not enroll a preexisting identity: absent legacy provenance remains ambiguous; known revocation stays protected. Default promotion and inline `aliases` replacement are unchanged.

With name overwrites enabled, user-owned identity fields remain protected, while inline `aliases` metadata keeps its existing replacement behavior (including clearing when omitted or empty). A row counted as `updated` may have only alias metadata changes; this does not mean protected names were overwritten.

In overwrite mode, each item may additionally specify `id`, an existing local identity reference. Unknown local IDs and contradictory local/DMM IDs are conflicts, not permission to create or redirect identity. A sparse item is accepted when it supplies a positive local or DMM ID; creation still requires a first or Japanese name. Omit `id` for portable catalogues. For compatibility, the default API continues to ignore `id`, whereas the default CLI retains its historical local-ID behavior. Both transports use the same strict identity and ownership rules when overwrite is enabled.

For example: `{"overwrite_names":true,"actresses":[{"dmm_id":12345,"first_name":"Updated"}]}`.

Each row commits independently. The response retains `imported` (created + updated), `skipped` (unchanged + protected), and `errors` (including conflicts), with detailed committed-outcome counts:

```json
{"imported":1,"skipped":0,"errors":0,"created":0,"updated":1,"unchanged":0,"protected":0,"conflicted":0}
```

### Batch Operations

Batch scraping workflow with job tracking and WebSocket progress updates.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/batch` | List batch jobs |
| `POST` | `/api/v1/batch/scrape` | Start a job with a list of file paths |
| `GET` | `/api/v1/batch/:id` | Get batch job status and results |
| `PATCH` | `/api/v1/batch/:id/profile` | Change the job's profile with `profile_id` |
| `GET` | `/api/v1/batch/:id/results/:resultId/sources` | Inspect scraper sources |
| `GET` | `/api/v1/batch/:id/results/:resultId/existing-nfo` | Read existing NFO data |
| `POST` | `/api/v1/batch/:id/results/:resultId/field-override` | Override a metadata field |
| `POST` | `/api/v1/batch/:id/results/:resultId/display-title-preview` | Preview a display title |
| `DELETE` | `/api/v1/batch/:id` | Delete a batch job |
| `POST` | `/api/v1/batch/:id/cancel` | Cancel a running batch job |
| `POST` | `/api/v1/batch/:id/video-collisions` | Review video destinations and issue snapshot-bound decision receipts |
| `POST` | `/api/v1/batch/:id/organize` | Organize files from a completed batch job; unresolved video collisions return 409 |
| `POST` | `/api/v1/batch/:id/update` | Update batch job files (write NFO + media in place) |
| `PATCH` | `/api/v1/batch/:id/results/:resultId` | Update movie metadata in a batch job |
| `POST` | `/api/v1/batch/:id/results/:resultId/poster-crop` | Update poster crop settings for a result |
| `POST` | `/api/v1/batch/:id/results/:resultId/poster-from-url` | Download a poster from a URL for a result |
| `POST` | `/api/v1/batch/:id/results/:resultId/exclude` | Exclude a movie from organization |
| `POST` | `/api/v1/batch/:id/results/:resultId/preview` | Preview the organization path for a movie |
| `POST` | `/api/v1/batch/:id/results/:resultId/rescrape` | Re-scrape a specific movie in the batch |
| `POST` | `/api/v1/batch/:id/movies/batch-exclude` | Bulk exclude movies from organization |
| `POST` | `/api/v1/batch/:id/movies/batch-rescrape` | Bulk re-scrape movies with merge strategies |

Use `result_id` from the job response for `:resultId`. This UUID stays stable when a movie ID changes. Bulk exclusion takes `result_ids`, while bulk rescrape takes `movie_ids`.

To reorder the cast, send the complete editable `movie` to the result `PATCH` endpoint. Set `movie.actress_order` to `manual` and put `movie.actresses` in the desired order. To restore the configured default, send `reset` with the current cast. Omit `actress_order` for ordinary metadata edits. The server ignores any edits to `movie.credits`.

Keep `movie.cast_version` and `movie.actress_order_version` from the latest full response. Send the result's `expected_result_revision` or the family's `expected_result_revisions` alongside `movie`. On HTTP 409, reload the job before retrying. Both preview endpoints accept the same movie ordering fields without saving them.

Video collision policy defaults to `fail`, independently of NFO/artwork overwrite. See [Existing Video Destinations](video-collision-policy.md) for `skip`/`replace`, exact per-endpoint review receipts, and stale-decision/recovery contracts.

Scan a directory with `POST /api/v1/scan` first. Pass the selected `files[].path` strings in `files`, not the directory or the scan result objects. Use `profile_id` to select a profile. The web UI sends a versioned `apply_plan` with the [Browse operation and output choices](14-user-guide.md#browse-browse). If you also supply legacy fields such as `update` or `operation_mode`, they must agree with the plan. Scraping creates a job for review. Call `update` for `leave-in-place` or `organize` for the other operations, including `metadata-artwork`.

**Example - Start batch scrape:**
```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/batch/scrape \
  -H "Content-Type: application/json" \
  -d '{"files":["/media/unsorted/IPX-535.mp4"],"apply_plan":{"version":1,"video_operation":"organize","destination":"/media/library","nfo_output":"write","media_policy":"missing"}}'
```

**Example - Get batch job status:** Replace the example ID with the returned `job_id`.
```bash
curl -b cookies.txt http://localhost:8765/api/v1/batch/550e8400-e29b-41d4-a716-446655440000
```

**`manual_inputs` (PR #68):** `POST /api/v1/batch/scrape` accepts a `manual_inputs` object keyed by file path. Each value is either a JAV ID (scrapes as that ID, bypassing the matcher) or a URL (scrapes with URL-compatible scrapers). This powers the web UI's Manual Scrape flow.

```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/batch/scrape \
  -H "Content-Type: application/json" \
  -d '{
    "files": ["/media/unsorted/vid1.mp4", "/media/unsorted/vid2.mp4"],
    "manual_inputs": {
      "/media/unsorted/vid1.mp4": "IPX-535",
      "/media/unsorted/vid2.mp4": "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ssis001/"
    }
  }'
```

**Rescrape merge strategies:** `POST /api/v1/batch/:id/results/:resultId/rescrape` and `POST /api/v1/batch/:id/movies/batch-rescrape` accept merge-strategy fields (`preset`, `scalar_strategy`, `array_strategy`) so re-scraped metadata can be merged with the previous batch result instead of replacing it. See the `update` command in the [CLI Reference](./03-cli-reference.md#update) for the strategy values.

### Jobs (History / Revert)

Read and revert organize batch jobs.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/jobs` | List batch jobs (organize-history view) |
| `GET` | `/api/v1/jobs/:id` | Get a single batch job |
| `GET` | `/api/v1/jobs/:id/operations` | List operations for a batch job |
| `GET` | `/api/v1/jobs/:id/revert-check` | Check for overlapping batches before revert |
| `POST` | `/api/v1/jobs/:id/revert` | Revert a batch job |
| `POST` | `/api/v1/jobs/:id/operations/:movieId/revert` | Revert a specific movie within a batch job |

Revert is gated by the `output.allow_revert` setting (default `false`); the `/revert-check` endpoint reports whether a revert is safe.

### File Operations

Browse filesystem, scan directories, and preview organization results.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/cwd` | Get current working directory |
| `POST` | `/api/v1/scan` | Scan directory for JAV files |
| `POST` | `/api/v1/browse` | Browse filesystem (directory listing) |
| `POST` | `/api/v1/browse/autocomplete` | Get path autocomplete suggestions |
| `GET` | `/api/v1/browse/thumbnail` | Thumbnail for an image or video file (video frames require ffmpeg) |

**Example - Scan directory:**
```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/scan \
  -H "Content-Type: application/json" \
  -d '{"path": "/media"}'
```

See [Directory Security](#directory-security) for the difference between browsing for configuration and scanning files.

### System

Configuration, proxy testing, and scraper management.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/auth/status` | Get auth initialization/login status |
| `POST` | `/api/v1/auth/setup` | First-run setup (create username/password) |
| `POST` | `/api/v1/auth/login` | Login and create session cookie |
| `POST` | `/api/v1/auth/logout` | Logout and clear session cookie |
| `GET` | `/api/v1/config` | Get current configuration |
| `PUT` | `/api/v1/config` | Update configuration (saves to file) |
| `PUT` | `/api/v1/config/security` | Update security settings |
| `GET` | `/api/v1/scrapers/javlibrary/name-overrides/:sourceID` | Read a JavLibrary name correction |
| `PUT` | `/api/v1/scrapers/javlibrary/name-overrides/:sourceID` | Save a JavLibrary name correction |
| `POST` | `/api/v1/desktop/upgrade` | Start a desktop upgrade on a supported install |
| `GET` | `/api/v1/desktop/upgrade/status` | Check desktop upgrade status |
| `GET` | `/api/v1/scrapers` | List available scrapers and status |
| `POST` | `/api/v1/proxy/test` | Test proxy connection |
| `POST` | `/api/v1/translation/models` | Get available translation models |
| `POST` | `/api/v1/translation/deepl/usage` | Get DeepL usage information |
| `GET` | `/api/v1/version` | Get version status |
| `POST` | `/api/v1/version/check` | Force a version check |

**Example - Get configuration:**
```bash
curl -b cookies.txt http://localhost:8765/api/v1/config
```

**Example - Test proxy:**
```bash
curl -b cookies.txt -X POST http://localhost:8765/api/v1/proxy/test \
  -H "Content-Type: application/json" \
  -d '{
    "mode": "direct",
    "proxy": {
      "enabled": true,
      "url": "http://proxy.example.com:8080"
    }
  }'
```

### Profiles

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/profiles` | List profiles |
| `POST` | `/api/v1/profiles` | Create a profile |
| `GET` | `/api/v1/profiles/:id` | Read a profile |
| `PUT` | `/api/v1/profiles/:id` | Update a profile |
| `DELETE` | `/api/v1/profiles/:id` | Delete a profile |
| `GET` | `/api/v1/profiles/:id/export` | Export a profile |
| `POST` | `/api/v1/profiles/import` | Import a profile |

### R18.dev dump

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/r18dev/dump/status` | Check local dump status |
| `GET` | `/api/v1/r18dev/dump/latest` | Get the download size and estimated installed size of the latest dump |
| `GET` | `/api/v1/r18dev/dump/search` | Search the local dump |
| `POST` | `/api/v1/r18dev/dump/download` | Start a download |
| `POST` | `/api/v1/r18dev/dump/update` | Start an update |
| `POST` | `/api/v1/r18dev/dump/upload` | Upload a dump |
| `DELETE` | `/api/v1/r18dev/dump` | Clear the dump |

### History

List and delete history records. To undo file operations, use the job revert endpoints.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/history` | List operation history |
| `GET` | `/api/v1/history/stats` | Get history statistics |
| `DELETE` | `/api/v1/history/:id` | Delete single history entry |
| `DELETE` | `/api/v1/history` | Bulk delete history entries |

**Example - List history:**
```bash
curl -b cookies.txt http://localhost:8765/api/v1/history
```

### Resources

Serve temporary and persistent image files.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET`/`HEAD` | `/api/v1/temp/posters/:jobId/:filename` | Serve temporary poster from batch job |
| `GET`/`HEAD` | `/api/v1/temp/image` | Serve temporary image with query params |
| `GET` | `/api/v1/posters/:filename` | Serve cropped poster from database |

**Example - Get temp poster:**
```bash
curl -b cookies.txt http://localhost:8765/api/v1/temp/posters/abc-123/IPX-535-poster.jpg -o poster.jpg
```

Temporary posters use the job's temp directory, normally `data/temp/posters/{jobID}/`. If organization fails, the server keeps them for retry.

### Genres & Words

Manage genre and word replacements applied during scraping.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/genres` | List all genres in the database |
| `GET`/`POST`/`PUT`/`DELETE` | `/api/v1/genres/ignored` | List, add, replace, or remove ignored genres |
| `GET`/`POST`/`PUT`/`DELETE` | `/api/v1/genres/favorites` | List, add, replace, or remove favorite genres |
| `GET` | `/api/v1/genres/replacements` | List genre replacements |
| `POST` | `/api/v1/genres/replacements` | Create a genre replacement |
| `PUT` | `/api/v1/genres/replacements` | Update a genre replacement |
| `DELETE` | `/api/v1/genres/replacements` | Delete a genre replacement |
| `GET` | `/api/v1/genres/replacements/export` | Export genre replacements |
| `POST` | `/api/v1/genres/replacements/import` | Import genre replacements |
| `GET` | `/api/v1/words/replacements` | List word replacements |
| `POST` | `/api/v1/words/replacements` | Create a word replacement |
| `PUT` | `/api/v1/words/replacements` | Update a word replacement |
| `DELETE` | `/api/v1/words/replacements` | Delete a word replacement |
| `GET` | `/api/v1/words/replacements/export` | Export word replacements |
| `POST` | `/api/v1/words/replacements/import` | Import word replacements |

Word replacement create/update/import payloads accept an optional `match_mode` (`literal` default, `wildcard` enables `?`/`？` censor-glyph runs). Update (PUT) preserves the stored mode when the field is omitted; import updates an entry when replacement text OR mode differs.

### Tokens

Manage API tokens for programmatic access.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/tokens` | List all active API tokens |
| `POST` | `/api/v1/tokens` | Create a new API token |
| `DELETE` | `/api/v1/tokens/:id` | Revoke an API token |
| `POST` | `/api/v1/tokens/:id/regenerate` | Regenerate an API token |

### Events

Structured event log access.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/events` | List recent events |
| `GET` | `/api/v1/events/stats` | Get event statistics |
| `DELETE` | `/api/v1/events` | Delete events |

### Other Endpoints

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/health` | Health check endpoint (returns `200 OK`) |
| `GET` | `/ws/progress` | WebSocket endpoint for real-time updates (session or bearer token) |
| `GET` | `/docs` | Scalar interactive API documentation |
| `GET` | `/swagger/*` | Swagger UI and OpenAPI spec |
| `GET`/`HEAD` | `/docs/openapi.json` | Raw OpenAPI spec (JSON) backing the docs UIs |

## WebSocket

The `/ws/progress` endpoint provides real-time progress updates for batch operations.
The browser example uses an authenticated session cookie. Non-browser clients can send a bearer token in the upgrade request. The server also checks the request origin.

**Connect to WebSocket:**
```javascript
const ws = new WebSocket('ws://localhost:8765/ws/progress');

ws.onmessage = (event) => {
  const update = JSON.parse(event.data);
  console.log('Progress:', update);
};
```

**Message Format:**
```json
{
  "job_id": "550e8400-e29b-41d4-a716-446655440000",
  "file_index": 0,
  "file_path": "/media/unsorted/IPX-535.mp4",
  "status": "success",
  "progress": 100,
  "message": "Scrape completed",
  "total_files": 2,
  "completed": 1,
  "failed": 0
}
```

Filter frames by `job_id`. A file can reach `progress: 100` before the job finishes. Use `completed`, `failed`, and `total_files` for counts. Apply sends `organization_completed` or `update_completed` in `status` when the phase ends. Read the job for per-file outcomes. Optional fields include `error`, `message_code`, `message_args`, `apply_generation`, and `recovery_warning`.

**Use Cases:**
- Real-time batch scrape progress
- Live download status
- Organization operation feedback
- Multi-client synchronization

## CORS Configuration

The API includes CORS middleware for browser-based frontends. Configure in `config.yaml`:

```yaml
api:
  security:
    allowed_origins: ["http://localhost:5174", "http://127.0.0.1:5174"]
```

Use exact origins, including the scheme and port. The server ignores `*`. An empty list permits same-origin browser access only.

## Directory Security

File operations (scan, browse, organize) are restricted by `allowed_directories` config:

```yaml
api:
  security:
    allowed_directories:
      - /media
      - ~/Videos
    denied_directories:
      - /etc
      - /root
```

**Behavior:**
- Without a usable allowed directory, scans and normal file operations are denied. The Docker image sets `JAVINIZER_INIT_ALLOWED_DIRECTORIES=/media` for new configurations. It does not add a mount to an existing allowlist.
- For directory selection in Settings, `/browse` and `/browse/autocomplete` accept `"scope":"configure"`. This permits directory discovery outside the allowlist. Denied paths and UNC restrictions still apply. This scope does not authorize scanning or thumbnail access.

## Error Responses

The shared error response has an `error` string. Handlers can include `code`, `params`, `errors`, or `video_collision_review`.

```json
{"error": "Movie not found"}
```

**Common HTTP Status Codes:**
- `200 OK` - Success
- `201 Created` - Resource created
- `400 Bad Request` - Invalid request body or parameters
- `401 Unauthorized` - Missing or invalid credentials
- `403 Forbidden` - Directory access denied
- `409 Conflict` - Conflicting or stale request
- `429 Too Many Requests` - Rate limit reached
- `503 Service Unavailable` - Authentication setup required or service unavailable
- `404 Not Found` - Resource not found
- `500 Internal Server Error` - Server error

## Complete Documentation

Use [Scalar](http://localhost:8765/docs) or [Swagger UI](http://localhost:8765/swagger/index.html) to try documented operations. For routes or fields missing from the generated spec, check the [route registration](../internal/api/server/routes.go), [domain handlers](../internal/api/), and [shared request and response types](../internal/api/contracts/).

---

**Next**: [Migration Guide](./08-migration-guide.md)
