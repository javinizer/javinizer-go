# CLI JSON Output Mode

The `javinizer scrape` command supports machine-readable JSON output via the `--output json` flag. This is designed for automated tooling (e.g., [javinizer-go-tracker](https://github.com/javinizer/javinizer-go-tracker)) that needs raw per-scraper results without aggregation, caching, or database persistence.

## Usage

```bash
javinizer scrape ABF-153 --scrapers r18dev --output json
```

**Requirements:**
- Input must resolve to exactly one movie ID after deduplication.
- Pass exactly one enabled scraper in `--scrapers`. A profile does not replace this flag.
- Omit `--force`.
- Use `--config` for a custom YAML path and `--profile` to select a profile by name, slug, or ID.

## Output Schema

### Success (exit 0)

By default, stdout contains one [`models.ScraperResult`](../internal/models/scraper.go) object. This example shows a subset of its fields:

```json
{
  "source": "r18dev",
  "source_url": "https://...",
  "id": "ABF-153",
  "title": "...",
  "actresses": [],
  "genres": ["Drama"],
  "poster_url": "...",
  "screenshot_urls": []
}
```

### JavLibrary catalog names

Enable `javlibrary` and pass `--catalog-names` to check cast names against an existing Javinizer SQLite database:

```bash
javinizer scrape ABF-153 --scrapers javlibrary --output json --catalog-names data/javinizer.db
```

The catalog must have the current `actresses` and `actress_aliases` schema. Javinizer reads it without modifying it. This flag requires JSON output and the `javlibrary` scraper.

The success object changes shape:

- `mode` is `catalog_names`.
- `raw` contains the original scraper result.
- `enriched` contains a copy with resolved first and last names. Manual overrides and native names remain unchanged.
- `decisions` contains one entry per actress with `index` (zero-based), `applied`, `confidence`, and `reason`. Entries can also include `source_id`, `display_name`, and `catalog_id`.

### Error (exit 1)

Stdout contains an error envelope:

```json
{
  "error": {
    "kind": "not_found",
    "message": "movie not found",
    "status_code": 0,
    "retryable": false,
    "temporary": false
  }
}
```

**Error kinds:**

- `not_found` includes HTTP 404 and missing results without an HTTP status.
- `blocked` includes HTTP 401, 403, and 451, Cloudflare challenges, and access denial.
- `rate_limited` indicates HTTP 429.
- `unavailable` includes HTTP 5xx, timeouts, and context cancellation.
- `unknown` includes invalid flags, configuration errors, unknown scrapers, and unexpected failures.

`status_code` is `0` when no HTTP status is available. Diagnostics go to stderr and any configured log files, not stdout.
