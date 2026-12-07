# API Reference

The Javinizer REST API provides programmatic access to all metadata scraping, file organization, and database operations. The API powers the web UI and is fully documented with interactive examples.

## Overview

- **Base URL**: `http://localhost:8765/api/v1`
- **Content Type**: `application/json`
- **Authentication**: Built-in single-user session authentication
- **WebSocket**: Real-time progress updates at `/ws/progress`

## Getting Started

### Start the API Server

**Using Docker (recommended):**
```bash
docker run --rm -p 8765:8765 \
  -v "$(pwd)/data:/javinizer" \
  -v "/path/to/media:/media" \
  ghcr.io/javinizer/javinizer-go:latest
```

**Using CLI:**
```bash
javinizer web
```

**Custom port:**
```bash
javinizer web --port 9000
```
Or set `server.port` in `config.yaml` (default `8765`).

### Interactive API Documentation

The API server provides two interactive documentation interfaces:

- **Scalar UI**: [http://localhost:8765/docs](http://localhost:8765/docs) - Modern, user-friendly API explorer
- **Swagger UI**: [http://localhost:8765/swagger/index.html](http://localhost:8765/swagger/index.html) - Traditional OpenAPI spec viewer

These interfaces provide:
- Complete request/response schemas
- Try-it-now functionality
- Code generation for multiple languages
- Authentication testing

### First-Run Authentication Setup

On first startup, protected API routes return `503` until credentials are configured.

1. Start server: `javinizer web`
2. Open Web UI at `http://localhost:8765/`
3. Create default username/password in the setup screen
4. Session cookie is issued automatically after setup

**CLI setup example (cookie jar):**
```bash
curl -X POST http://localhost:8765/api/v1/auth/setup \
  -H "Content-Type: application/json" \
  -c cookies.txt \
  -d '{"username":"admin","password":"password123"}'
```

**Reset credentials:**
1. Stop server
2. Delete `auth.credentials.json` (next to `config.yaml`)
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
curl -X POST http://localhost:8765/api/v1/scrape \
  -H "Content-Type: application/json" \
  -d '{"id": "IPX-535"}'
```

**Example - List movies:**
```bash
curl http://localhost:8765/api/v1/movies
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
curl "http://localhost:8765/api/v1/actresses/search?q=Sakura"
```

**Example - Merge preview:**
Both merge endpoints accept optional `policy` (`fill_empty`, the backwards-compatible default, or `preserve_target`) and `resolutions` mapping scalar field names to `target` or `source`. Unknown policies/fields/decisions return 400. Explicit decisions override the policy, including intentional blank strings or DMM ID zero.

Preview adds `policy` and `fields` alongside the existing `conflicts`, `default_resolutions`, and `proposed_merged` contract. `fields` contains all five resolvable scalars (`dmm_id`, `first_name`, `last_name`, `japanese_name`, `thumb_url`), each with `field`, `target_value`, `source_value`, `default_resolution` (policy alone) and `result_value` (including explicit decisions). Blank and zero values are included. Legacy conflicts remain limited to differing nonempty values.

Execution recomputes decisions against transaction-current rows rather than persisting preview values. The source is deleted atomically with the merge; retaining target DMM ID zero may discard a positive source DMM ID. The policy does not freeze aliases, credits, actor identity, ownership, origin, quarantine or associations, whose existing protected semantics remain unchanged.

```bash
curl -X POST http://localhost:8765/api/v1/actresses/merge/preview \
  -H "Content-Type: application/json" \
  -d '{"target_id": 12, "source_id": 34}'
```

**Example - Apply merge:**
```bash
curl -X POST http://localhost:8765/api/v1/actresses/merge \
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
curl -X POST http://localhost:8765/api/v1/actresses/import \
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
| `POST` | `/api/v1/batch/scrape` | Start batch scrape job for a directory or file list |
| `GET` | `/api/v1/batch/:id` | Get batch job status and results |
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

Video collision policy defaults to `fail`, independently of NFO/artwork overwrite. See [Existing Video Destinations](video-collision-policy.md) for `skip`/`replace`, exact per-endpoint review receipts, and stale-decision/recovery contracts.

**Example - Start batch scrape:**
```bash
curl -X POST http://localhost:8765/api/v1/batch/scrape \
  -H "Content-Type: application/json" \
  -d '{"directory": "/media/unsorted"}'
```

**Example - Get batch job status:**
```bash
curl http://localhost:8765/api/v1/batch/abc-123-def
```

**`manual_inputs` (PR #68):** `POST /api/v1/batch/scrape` accepts a `manual_inputs` object keyed by file path. Each value is either a JAV ID (scrapes as that ID, bypassing the matcher) or a URL (scrapes with URL-compatible scrapers). This powers the web UI's Manual Scrape flow.

```bash
curl -X POST http://localhost:8765/api/v1/batch/scrape \
  -H "Content-Type: application/json" \
  -d '{
    "files": ["/media/unsorted/vid1.mp4", "/media/unsorted/vid2.mp4"],
    "manual_inputs": {
      "/media/unsorted/vid1.mp4": "IPX-535",
      "/media/unsorted/vid2.mp4": "https://www.dmm.co.jp/digital/videoa/-/detail/=/cid=ssis001/"
    }
  }'
```

**Rescrape merge strategies:** `POST /api/v1/batch/:id/results/:resultId/rescrape` and `POST /api/v1/batch/:id/movies/batch-rescrape` accept merge-strategy fields (`preset`, `scalar_strategy`, `array_strategy`) so re-scraped metadata can be merged with the existing NFO instead of replacing it. See the `update` command in the [CLI Reference](./03-cli-reference.md#update) for the strategy values.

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
curl -X POST http://localhost:8765/api/v1/scan \
  -H "Content-Type: application/json" \
  -d '{"path": "/media"}'
```

**Security Note:** File operations respect `allowed_directories` and `denied_directories` in `config.yaml`. Docker deployments auto-detect `/media` as allowed. Manual deployments must explicitly configure allowed paths.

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
curl -X POST http://localhost:8765/api/v1/proxy/test \
  -H "Content-Type: application/json" \
  -d '{
    "mode": "direct",
    "proxy": {
      "enabled": true,
      "url": "http://proxy.example.com:8080"
    }
  }'
```

### History

Track and rollback file organization operations.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/history` | List operation history |
| `GET` | `/api/v1/history/stats` | Get history statistics |
| `DELETE` | `/api/v1/history/:id` | Delete single history entry |
| `DELETE` | `/api/v1/history` | Bulk delete history entries |

**Example - List history:**
```bash
curl http://localhost:8765/api/v1/history
```

### Resources

Serve temporary and persistent image files.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/temp/posters/:jobId/:filename` | Serve temporary poster from batch job |
| `GET` | `/api/v1/temp/image` | Serve temporary image with query params |
| `GET` | `/api/v1/posters/:filename` | Serve cropped poster from database |

**Example - Get temp poster:**
```bash
curl http://localhost:8765/api/v1/temp/posters/abc-123/IPX-535-poster.jpg -o poster.jpg
```

**Note:** Temp posters are preserved in `data/temp/posters/{jobID}/` when organization fails, allowing retry without re-scraping.

### Genres & Words

Manage genre and word replacements applied during scraping.

| Method | Endpoint | Description |
|--------|----------|-------------|
| `GET` | `/api/v1/genres` | List all genres in the database |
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
| `GET` | `/ws/progress` | WebSocket endpoint for real-time updates (requires auth session) |
| `GET` | `/docs` | Scalar interactive API documentation |
| `GET` | `/swagger/*` | Swagger UI and OpenAPI spec |
| `GET`/`HEAD` | `/docs/openapi.json` | Raw OpenAPI spec (JSON) backing the docs UIs |

## WebSocket

The `/ws/progress` endpoint provides real-time progress updates for batch operations.
An authenticated session cookie is required.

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
  "job_id": "abc-123-def",
  "type": "progress",
  "file": "IPX-535.mp4",
  "progress": 0.75,
  "message": "Downloading poster...",
  "bytes_processed": 1024000
}
```

**Event Types:**
- `progress` - Task progress update (0.0 to 1.0)
- `complete` - Task completed successfully
- `error` - Task failed with error message
- `cancelled` - Job cancelled by user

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
    # Allow all origins (development only)
    allowed_origins: ["*"]

    # Specific origins (recommended for production)
    # allowed_origins: ["http://localhost:5173", "http://127.0.0.1:5173"]

    # Same-origin only (most secure)
    # allowed_origins: []
```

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
- Empty `allowed_directories` = deny all (secure by default)
- Docker auto-detects `/media` as allowed
- Attempts to access denied paths return `403 Forbidden`

## Error Responses

Standard error format:

```json
{
  "error": "Not Found",
  "message": "The requested resource does not exist",
  "path": "/api/v1/movies/INVALID-ID",
  "method": "GET"
}
```

**Common HTTP Status Codes:**
- `200 OK` - Success
- `201 Created` - Resource created
- `400 Bad Request` - Invalid request body or parameters
- `403 Forbidden` - Directory access denied
- `404 Not Found` - Resource not found
- `500 Internal Server Error` - Server error

## Complete Documentation

For full request/response schemas, examples, and interactive testing, visit:

- **Scalar UI**: [http://localhost:8765/docs](http://localhost:8765/docs) - Recommended for exploration
- **Swagger UI**: [http://localhost:8765/swagger/index.html](http://localhost:8765/swagger/index.html) - Full OpenAPI spec

These interfaces provide complete documentation including:
- Request body schemas
- Response models
- Query parameter validation
- Example requests for all endpoints
- Try-it-now functionality

---

**Next**: [Migration Guide](./08-migration-guide.md)
