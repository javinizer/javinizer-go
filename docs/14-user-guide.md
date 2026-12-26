# User Guide

This guide covers common workflows and explains the behavior of Javinizer's key features.

## Table of Contents

- [Operation Modes](#operation-modes)
- [Metadata & Artwork vs Update Metadata](#metadata--artwork-vs-update-metadata)
- [Scrape & Organize Workflow](#scrape--organize-workflow)
- [Update Metadata Workflow](#update-metadata-workflow)
- [Web UI Flows](#web-ui-flows)

## Operation Modes

`output.operation_mode` sets the default file operation. When unset, it defaults to `organize`. [Browse](#browse-browse) uses a separate Apply plan with an explicit video operation, NFO output, and media policy. The table below describes the operation modes, not the Browse controls.

| Mode | Behavior |
|------|----------|
| `organize` | Organizes files at the destination using the configured naming templates |
| `in-place` | Renames eligible dedicated folders and, if enabled, video files under the same parent |
| `in-place-norenamefolder` | Renames the file only, keeps the original folder name |
| `metadata-artwork` | Saves metadata to DB, writes NFO, downloads artwork — no file moves or renames |
| `preview` | Dry run: shows what would happen without making any changes |

## Metadata & Artwork vs Update Metadata

Both operations keep the video in place. Choose **Metadata and artwork only** for fresh metadata without an NFO merge. Choose **Leave video files in place** to merge existing NFO fields or replace downloaded media. In the web UI, both operations start with a scrape and require Apply on Review.

| | Metadata & Artwork | Update Metadata |
|---|---|---|
| Browse `video_operation` | `metadata-artwork` | `leave-in-place` |
| Apply endpoint | `POST /api/v1/batch/:id/organize` | `POST /api/v1/batch/:id/update` |
| NFO content | Reviewed metadata without an existing NFO merge | Configurable merge with existing NFO |
| Media | Download missing or skip | Download missing, replace existing, or skip |

### Merge strategies (Update Metadata only)

Update Metadata merges scraped data into the existing NFO on disk. The merge options — also exposed as flags on `javinizer update` and as JSON fields on the batch API — are:

| Option | Values | Effect |
|--------|--------|--------|
| `scalar_strategy` | `prefer-nfo` (default), `prefer-scraper`, `preserve-existing`, `fill-missing-only` | How single-value fields (title, maker, release date, …) are merged |
| `array_strategy` | `merge` (default), `replace` | `merge` combines and deduplicates arrays (genres, actresses, …); `replace` uses the scraper's array |
| `preset` | `conservative`, `gap-fill`, `aggressive` | Convenience preset that overrides `scalar_strategy`/`array_strategy`. `conservative` = preserve-existing + merge; `gap-fill` = fill-missing-only + merge; `aggressive` = prefer-scraper + replace |
| `preserve_nfo` | `true` / `false` | Never overwrite existing NFO fields, only add missing data (most conservative) |
| `force_overwrite` | `true` / `false` | Ignore the existing NFO and use only scraper data (destructive) |
| `overwrite_existing_media` | `true` / `false` | Re-download and atomically replace existing enabled media using freshly scraped URLs; default `false` |

### Actor-credit choices during NFO merge

Movie-only actor names, `use_credited_name`, forced canonical names, and suppressed credits take priority over old NFO cast, including with `prefer-nfo`. Other matched presentation fields still follow the selected merge strategy. For credit-aware movies, NFO-only actors are presentation data: importing their names does not create or verify database identities. The durable movie content ID and publication checks remain authoritative.

Newly generated actors with durable credits carry an optional `javinizer-credit` XML extension linking their presentation to the same movie credit. This lets a later update recognize an old movie-only name after it changes or is cleared. The link is not an identity assertion or permission to bypass suppression, unresolved identities, or publication checks. Other XML readers can ignore the extension; tools that remove it leave a legacy name-only NFO.

For a legacy NFO, an unknown actor name can be either a genuinely new actor or an obsolete movie-only alias. If a movie has explicit actor choices or retained user-edit history, merging such an unlinked name stops with **NFO cast requires review**, before publishing output. Back up and review the NFO: remove stale rows, or add genuinely new actors through the movie editor before retrying. Alternatively, deliberately use `force_overwrite`, or `prefer-scraper` with array replacement and an authoritative source cast, accepting replacement of the old NFO cast. Existing NFO and artwork are retained when this check fails. Unfenced Apply validates this before organizing, so an ambiguous duplicate can report a per-file error instead of reaching the usual duplicate no-op; other files can still proceed. Edited-movie detection covers normal override clearing; imported databases with missing edit history cannot be distinguished reliably.

Read-only Compare shows legacy field differences without validating presentation links against the database. Its preview is not publication approval: Apply reparses the NFO and validates the authoritative cast. Render-only NFO cast and links are not saved as database credits or identities.

### What each mode writes to disk

The following examples use the default naming templates. Actual files depend on the Apply plan, `metadata.nfo.enabled`, the `output.download_*` settings, and available sources.

- **NFO file** — `<ID>.nfo`, metadata in XML format for media managers
- **Poster image** — `<ID>-poster.jpg` (vertical poster)
- **Cover/fanart** — `<ID>-fanart.jpg` (horizontal cover/background)
- **Extrafanart** — screenshot images in the `extrafanart/` subfolder, named `fanart<INDEX>.jpg` (`fanart1.jpg`, `fanart2.jpg`, …)
- **Trailer** — `<ID>-trailer.mp4`, or `<ID>-trailer.ts` when the source only offers a stream (AV Entertainment)
- **Actress images** — thumbnails in the `.actors/` subfolder, named `<ACTORNAME>.jpg`

For multipart movies, the default poster and fanart templates include `-pt<N>`, as in `IPX-535-pt1-poster.jpg`. The default trailer template uses `<ID>-trailer.mp4` without a part suffix.

For example, scraping `IPX-535.mp4` (Idea Pocket, 2020, starring Sakura Momo / 桜空もも) writes alongside the untouched source video:

```
IPX-535.mp4                <- source video (not moved or renamed)
IPX-535.nfo
IPX-535-poster.jpg
IPX-535-fanart.jpg
extrafanart/
  fanart1.jpg
  fanart2.jpg
  ...
IPX-535-trailer.mp4
.actors/
  Sakura Momo.jpg
```

## Scrape & Organize Workflow

1. On **Scrape**, select files, choose the video operation, and set the output policies. Start the scrape.
2. Review the results and preview the paths. For **Organize into another location**, confirm the destination and whether to move, copy, or link files.
3. Apply the reviewed plan to the included files.

Before Apply, **Video destination review** lists occupied video paths and sizes. Resolve each collision with **Skip entire Apply for this file** or **Replace reviewed video**, or exclude unresolved work. The default is to refuse collisions; NFO/artwork overwrite settings do not authorize video replacement. See [Existing Video Destinations](video-collision-policy.md) for reload/retry, multipart, recovery, and Undo behavior.

## Update Metadata Workflow

In Browse, select **Leave video files in place** and choose the merge and output policies. Start the scrape, review the results, then apply the update. The CLI command `javinizer update <path>` performs the scrape and update in one run.

By default, the update skips existing media. To refresh artwork, select **Replace existing**. The CLI equivalent is `--overwrite-existing-media`. For the batch update endpoint, send `"overwrite_existing_media": true`. This re-downloads all enabled media types (covers, posters, screenshots, trailers, and actress images) from the freshly scraped URLs. Replacement is staged and performed atomically; if the download or replacement fails, the existing artwork is preserved.

`overwrite_existing_media` defaults to `false` when no replacement policy is selected. It is distinct from `force_overwrite`, which controls NFO merging, and `--force-refresh`, which controls the scraper cache. Media downloads use freshly scraped URLs regardless of the NFO merge strategy.

This is designed for files that already have an NFO you want to update rather than replace. The merge strategies let you control how existing field values are preserved or overwritten.

## Web UI Flows

The web UI (`javinizer web`) drives the batch workflows through a few routes:

### Browse (`/browse`)

Open **Scrape** from the dashboard. Keep **Default (Global Config)** or choose a **Profile** before selecting files. A profile can supply source and destination folders, scraper order, and a default plan. Browse checks for a remembered plan for that profile first. Use **Manage profiles** or **Edit profile** to open Settings.

In **Edit path**, type a folder path and press **Enter** to open it. To choose a suggestion, use the arrow keys and press **Tab** or **Enter**. Scroll or press **Down** near the end of the list to load more matching folders. Switch between **List**, **Columns**, and **Thumbnails** without changing the operation plan.

Select videos or tick a folder to add matching files. **Add all JAV files** respects the current filter and subfolder selection. Check the operation plan before starting. A destination that matches the source folder does not switch the operation to an in-place rename.

| Video operation | Destination | NFO | Media | Existing metadata |
|---|---|---|---|---|
| **Organize into another location** | Required | Write or skip | Missing or skip | Scraper result |
| **Rename in place** | Not used | Write or skip | Missing or skip | Scraper result |
| **Rename video file only** | Not used | Write or skip | Missing or skip | Scraper result |
| **Metadata and artwork only** | Not used | Write or skip | Missing or skip | No NFO merge |
| **Leave video files in place** | Not used | Write or skip | Missing, replace, or skip | Preset or custom scalar/array merge |

**NFO output** uses your last explicit **Write NFO** or **Skip NFO** choice for the selected profile in this browser. Without a saved choice, Browse uses the profile's default plan, then the profile's `metadata.nfo.enabled`, then the global setting. Switching video operations does not reset that choice.

The expanded and compact summaries show the same plan. Both operations that keep the video unchanged require at least one output. Rename operations can skip both NFO and media.

- **Provide IDs or URLs manually** carries the complete read-only plan to `/manual`.
- **Force Refresh** controls scraper cache usage and does not change output policy.
- **Manual Scraper Selection** controls scrape sources and does not change the Apply plan.
- **Show offline R18 source evidence for this operation** requests read-only evidence from a configured local dump. It does not edit names, credits, aliases, or NFO output.

Starting a scrape opens a progress dialog. When the job completes, the dialog counts down to Review. If you leave the dialog, open the job from **Jobs**.

### Manual Scrape (`/manual`)

Select **Provide IDs or URLs manually** on Browse. Enter a JAV ID or URL per file, or leave the field blank to use the filename matcher. The badges distinguish **ID**, **URL**, and **Auto**. You can remove files and change scraper selection, order, or force refresh. Return to Browse to change the plan.

**Start manual scrape** submits the plan and a `manual_inputs` map keyed by file path to [`POST /api/v1/batch/scrape`](07-api-reference.md#batch-operations). The same progress dialog leads to `/review/[jobId]`.

### Review (`/review/[jobId]`)

The post-scrape review screen for a batch job. Tabs:

- **Movies** — edit metadata per result (title, actresses, genres, poster crop, poster-from-URL), exclude individual movies, preview the organize path, and re-scrape a single movie (with merge strategies).
- **Failed** — files that could not be matched or scraped, with re-scrape options.

In **Movies**, open **Detail** and find **Actresses**. Drag a name by its numbered handle or use the up and down buttons. **A–Z** and **Z–A** sort the current movie by English family name, then given name. For example, **A–Z** changes `Sakamoto Rio, Minami Kozue` to `Minami Kozue, Sakamoto Rio`.

Review saves the order for this movie only. It takes precedence over the [output setting](02-configuration.md#actress-name-ordering) and survives a rescrape. New cast members follow the manually ordered names. **Reset order** removes the override and restores the configured default, which is scraper order unless you selected alphabetical sorting.

You can switch **Profile** before Apply when the job is not running, organized, or reverted. A different profile destination is a suggestion. Choose **Use destination** to accept it or **Dismiss** to keep the current path. Check the preview and review video destinations again after switching.

The operation selected on Browse is read-only on Review. Destination, NFO, media, and supported merge policies can be adjusted before applying. Preview and apply resolve the same persisted plan and Review overrides, so the displayed paths and output policies are the ones executed. The action bar runs the organize or update endpoint for the plan family, with real-time progress streamed over `/ws/progress`.

Replacing existing media is destructive and is intentionally available only for **Leave video files in place**. Review shows it as a safety-gated option. Replacement is atomic, but media overwrites are not covered by normal organize rollback and should be treated as non-revertible.

### Typical paths

```
/browse  ──choose operation──▶  /review/[jobId]  ──preview/apply──▶  done
/browse  ──provide IDs or URLs──▶  /manual  ──submit same plan──▶  /review/[jobId]  ──apply──▶  done
```
