# Javinizer Go

A metadata scraper and file organizer for Japanese Adult Videos (JAV), with a command line, terminal UI, REST API, web UI, and desktop app. A Go recreation of the original [Javinizer](https://github.com/jvlflame/Javinizer).

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://go.dev)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Test & Coverage](https://github.com/javinizer/javinizer-go/actions/workflows/test.yml/badge.svg)](https://github.com/javinizer/javinizer-go/actions/workflows/test.yml)
[![codecov](https://codecov.io/gh/javinizer/javinizer-go/branch/main/graph/badge.svg)](https://codecov.io/gh/javinizer/javinizer-go)
[![Discord](https://img.shields.io/discord/608449512352120834?color=brightgreen&style=plastic&label=discord)](https://discord.gg/Pds7xCpzpc)
[![latest release](https://img.shields.io/github/v/release/javinizer/javinizer-go?label=latest%20release)](https://github.com/javinizer/javinizer-go/releases)

---

## Quick start

If you want a native window, install the [desktop app](#desktop-app-clickable-gui). If you want a browser or a scriptable command, install the [CLI](#installation). Both run the web UI locally.

### Start with the CLI

**Upgrading an existing installation?** Before starting the new binary, back up your config and run `javinizer config migrate --dry-run`. On normal startup, Javinizer backs up unversioned, v1, and v2 files and replaces them with v3 defaults. Reapply your settings manually. See [configuration migration](docs/02-configuration.md#configuration-file-location).

For a new installation, run these commands in a writable directory where you want to keep your configuration and database.

```bash
javinizer init
javinizer info
javinizer web
```

1. Open [http://localhost:8765](http://localhost:8765) on the server machine and create the administrator account.
2. In **Settings**, open **Security** and allow the folders you want Javinizer to read or write. A fresh CLI configuration allows no directories for web file operations.
3. Open **Scrape**, enter a source folder, and press **Enter**. Select a video and check the **Operation plan** before starting a job.
4. Review the metadata and destination before applying changes. To preview file operations from the terminal, use [`sort --dry-run`](#organize-a-folder).

The CLI defaults to `configs/config.yaml` and `data/javinizer.db` in the working directory. Run later commands there too. The desktop app manages its own data paths. See [Getting started](docs/01-getting-started.md) for platform-specific instructions.

### Start with Docker

Run this in a new directory. Replace `/path/to/your/media` with an existing absolute path on the host. The example publishes the service only on the host's loopback interface.

```bash
mkdir -p data
docker run --rm --name javinizer \
  --user "$(id -u):$(id -g)" \
  -p 127.0.0.1:8765:8765 \
  -e JAVINIZER_SETUP_TRUSTED_CIDRS=172.16.0.0/12 \
  -v "$PWD/data:/javinizer" \
  -v "/path/to/your/media:/media" \
  ghcr.io/javinizer/javinizer-go:latest
```

On first start, let the image create `data/config.yaml`. It sets `server.host` to `0.0.0.0` inside the container and allows `/media`. An existing file keeps its settings. Open [http://127.0.0.1:8765](http://127.0.0.1:8765) and use `/media` in **Scrape**, not the host path. Restrict setup access to your Docker gateway where possible. See [Docker deployment](docs/docker-deployment.md) if your network uses a different range.

## Features

- Match catalog IDs in filenames or fall back to the parent directory. Supply a movie ID or source URL manually when a file does not match.
- Combine metadata from enabled scrapers, choose sources per field, and edit the result before organizing files.
- Use profiles for different libraries. Preview naming templates, copy or move videos, or update metadata without moving videos.
- Write NFO files and download covers, posters, screenshots, trailers, and actress images. Choose NFO and media output independently.
- Review existing destinations before replacing videos. See [collision handling and recovery](docs/video-collision-policy.md) for the limits of Undo.

## Supported scrapers

A fresh configuration enables only `r18dev`. Check the active sources with `javinizer info`. Enable other sources in `scrapers` before selecting them with `--scrapers`.

| Scraper | Enabled by default | Languages | Notes |
|---|---|---|---|
| `r18dev` | Yes | `en`, `ja` | With a [local dump](docs/02-configuration.md#local-r18dev-dump-lookup), Balanced uses complete local metadata and falls back to the live API when needed. |
| `dmm` | No | N/A | Optional browser mode for JS-rendered pages. |
| `libredmm` | No | N/A | Aggregates Fanza, MGStage, SOD, and FC2. |
| `mgstage` | No | N/A | Usually requires age-verification cookie (`adc=1`). |
| `javlibrary` | No | `en`, `ja`, `cn`, `tw` | Can use FlareSolverr for Cloudflare challenges. |
| `javdb` | No | N/A | Can use FlareSolverr; proxy-friendly. |
| `javbus` | No | `ja`, `en`, `zh` | Multi-language support. |
| `jav321` | No | N/A | Alternative index source. |
| `tokyohot` | No | `ja`, `en`, `zh` | Tokyo-Hot specific source. |
| `aventertainment` | No | `en`, `ja` | Bonus screenshot scraping option. |
| `dlgetchu` | No | N/A | DLsite/Getchu-related source. |
| `caribbeancom` | No | `ja`, `en` | Caribbeancom-specific source. |
| `fc2` | No | N/A | FC2 source. |
| `javstash` | No | `en`, `ja` | Set `scrapers.javstash.api_key` before enabling this source. |
| `xcity` | No | N/A | Image-only: high-res package scans from xcity.jp; returns nothing when only thumbnails exist. |
| `avchannel` | No | N/A | Image-only: larger covers (about 1280px wide) from av-channel.com for some older titles. |

---

## Installation

### Docker

For a single container, use the [Docker quick start](#start-with-docker). For Compose, download these files into an empty directory so you do not overwrite an existing `.env`.

```bash
curl -fsSL -o .env https://raw.githubusercontent.com/javinizer/javinizer-go/main/.env.example
curl -fsSL -o docker-compose.yml https://raw.githubusercontent.com/javinizer/javinizer-go/main/docker-compose.yml
```

Set `MEDIA_PATH`, `PUID`, `PGID`, and `TZ` in `.env`. The Compose file publishes the host port on all interfaces by default. Restrict access before starting it on a shared network.

```bash
docker compose up -d javinizer
```

Start `flaresolverr` separately if you use it. Running `docker compose up -d` without a service name also starts FlareSolverr. Use `latest` for the current stable release or pin a version tag such as `v1.8.1`.

### Homebrew (macOS / Linux)

```bash
brew tap javinizer/homebrew-tap https://github.com/javinizer/homebrew-tap
brew trust --formula javinizer/tap/javinizer   # Homebrew 6 or later
brew install javinizer
```

The tap supplies prebuilt stable releases. To update, run `brew upgrade javinizer`.

### Scoop (Windows)

Install via the Scoop bucket (recommended for Windows):

```powershell
scoop bucket add javinizer https://github.com/javinizer/scoop-javinizer
scoop install javinizer

scoop update javinizer   # update to the latest stable release later
```

The bucket installs the stable Windows binary and exposes it as `javinizer`.

### Desktop app (clickable GUI)

The desktop package opens the embedded web UI in a native window. The CLI release includes `javinizer web`, but `javinizer app` requires a desktop build. You can install both packages.

The desktop installers verify the release checksum. On macOS, the installer uses `/Applications` or `~/Applications`. On Linux, it puts an AppImage in `~/Applications`. On Windows, it creates a Start menu shortcut.

```bash
curl -fsSL https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install-app.sh | bash
```

```powershell
irm https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install-app.ps1 | iex
```

For manual installation, download the [release asset](https://github.com/javinizer/javinizer-go/releases) for your platform. On Windows, choose `javinizer-desktop-windows-amd64.exe`.

**Prefer a package manager or manual download?**

```bash
brew tap javinizer/homebrew-tap https://github.com/javinizer/homebrew-tap
brew trust --cask javinizer/tap/javinizer-app   # Homebrew 6 or later
brew install --cask javinizer-app
```

```powershell
# Windows Scoop package with Start menu shortcut
scoop bucket add javinizer https://github.com/javinizer/scoop-javinizer
scoop install javinizer-app
```

```bash
# Linux x86_64 AppImage
curl -fsSL -o Javinizer.AppImage https://github.com/javinizer/javinizer-go/releases/latest/download/javinizer-desktop-linux-x86_64.AppImage
chmod +x Javinizer.AppImage
./Javinizer.AppImage

# For arm64 Linux, swap `x86_64` for `aarch64` in the asset name.
```

See the [desktop app guide](docs/17-desktop-app.md) for first-launch security prompts, prereleases, and updates.

### One-shot install (Linux / macOS / Windows)

The installers download the latest **stable** release, verify its SHA256 against `checksums.txt`, and put `javinizer` on your `PATH`. Prereleases are opt-in: pass `--pre-release` (Linux/macOS) or `-PreRelease` (Windows) to install the newest release including prereleases.

**Linux / macOS:**

```bash
curl -fsSL https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.sh | bash
# install the latest pre-release instead:
curl -fsSL https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.sh | bash -s -- --pre-release
```

The Windows installer for PowerShell writes to `%LOCALAPPDATA%\javinizer\bin` (no admin required):

```powershell
irm https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.ps1 | iex
# install the latest pre-release instead:
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.ps1))) -PreRelease
```

The Windows installer also runs `Unblock-File` on the downloaded binary, stripping the Mark-of-the-Web tag that can otherwise trigger an "Access is denied" error under Smart App Control.

### Prebuilt binaries (manual download)

Choose the [release](https://github.com/javinizer/javinizer-go/releases) for your platform. CLI binaries include the TUI, API server, and web UI. Verify the file against the release's `checksums.txt` before running it.

| Platform | Asset |
|---|---|
| Linux | `javinizer-linux-amd64` or `javinizer-linux-arm64` |
| macOS | `javinizer-darwin-universal`, `javinizer-darwin-amd64`, or `javinizer-darwin-arm64` |
| Windows | `javinizer-windows-amd64.exe` |

On Linux or macOS, substitute the downloaded filename in the first command. To run `javinizer` from another directory, put the renamed file on `PATH`.

```bash
mv javinizer-linux-amd64 javinizer
chmod +x javinizer
./javinizer version
```

On Windows, open PowerShell in the download directory.

```powershell
Rename-Item javinizer-windows-amd64.exe javinizer.exe
.\javinizer.exe version
.\javinizer.exe init
.\javinizer.exe web
```

### Self-upgrade

For a standalone CLI installation, run `javinizer upgrade --check` to check for updates. Run `javinizer upgrade` to install the latest stable release. Add `--prerelease` to include prereleases or `--force` to reinstall the current version.

`upgrade` checks `checksums.txt` before replacing a standalone CLI binary. Use your package manager for Homebrew or Scoop installations. For Docker, pull the new image and recreate the container. In the [desktop app](docs/17-desktop-app.md#updating), use **Update & restart**.

`javinizer upgrade` updates the program. `javinizer update` refreshes metadata for existing files.

### Build from source

Use Go 1.27 or later, a C compiler with CGO enabled for SQLite, Make, Node.js 22, and npm. The release build embeds the compiled frontend.

```bash
git clone https://github.com/javinizer/javinizer-go.git
cd javinizer-go
make build
./bin/javinizer version
./bin/javinizer web
```

For the CLI without the compiled frontend, run `go build -o bin/javinizer ./cmd/javinizer`. A plain Go build from a clean checkout embeds a placeholder page. Use `make build` if you need the web UI.

## Usage

### Start the web UI

```bash
javinizer web
```

To change the port for one run, use `javinizer web --host 127.0.0.1 --port 8081`. Open `http://127.0.0.1:8081` on the same machine. The server stores administrator credentials in `auth.credentials.json` beside the config file. Keep that directory private.

### Organize a folder

Preview the destination before writing files. A dry run can still contact scrapers. Use separate source and destination folders to keep the originals out of the organized library.

```bash
javinizer sort ~/Videos/Incoming --dest ~/Videos/Library --dry-run
```

When the preview looks right, remove `--dry-run` to apply the plan. `sort` copies by default. Use `--move` only if you want to remove the originals after transferring them.

### Scrape a single ID

```bash
javinizer scrape IPX-535
javinizer scrape IPX-535 --output json --scrapers r18dev
javinizer scrape IPX-535 --force
```

For [JSON output](docs/15-cli-json-output.md), select exactly one enabled scraper. Do not combine `--output json` with `--force`. The JSON result goes to standard output and logs go to standard error.

`--force` bypasses cached metadata. It preserves saved cast edits, including names, ordering, and suppressed credits. A failed refresh or a conflicting content ID leaves the saved movie intact. If a scraper returns no usable cast, the existing credits remain. Use the editor to remove credits explicitly.

You can also pass a supported source URL. Quote URLs that contain `&`. For DMM video pages without a title, Javinizer checks the exact content ID before using a fallback result.

### Update metadata in place

`update` refreshes NFO files and media without moving videos. Preview the merge before writing. Use `--preserve-nfo` to fill gaps without replacing existing NFO fields.

```bash
javinizer update ~/Videos/Library --preserve-nfo --dry-run
```

### Interactive TUI

```bash
javinizer tui ~/Videos
```

See the [TUI Guide](./docs/11-tui.md) for keyboard shortcuts and workflows.

### Manage your library

These are separate examples, not a setup script. Replace the sample movie and actress IDs with records you have verified. Save the token value when you create it. You cannot display it again.

```bash
# Tags (written to NFO files)
javinizer tag add IPX-535 "favorite" "4K"
javinizer tag search "favorite"

# Genre / word replacement rules
javinizer genre add "Creampie" "Cream Pie"
javinizer word add "censored" "original"

# Actress database
javinizer actress list                             # find verified database IDs
javinizer actress search "name"                    # search names and DMM IDs
javinizer actress credit add ABC-123 --actress-id 12 # add a persistent database credit
javinizer actress merge --target 12 --source 34 --dry-run
javinizer actress export

# History & logs
javinizer history list
javinizer logs list

# API tokens (for programmatic access)
javinizer token create --name automation
javinizer token list --json

# Config & version
javinizer config migrate --dry-run  # preview without replacing the config
javinizer info                # show config, scrapers, and DB status
javinizer version --check     # show version + check for updates
```

For command-specific flags, use `javinizer <command> --help` or the [CLI reference](docs/03-cli-reference.md).

## Web UI

[Open the web UI](http://localhost:8765) after starting `javinizer web`. In the desktop app, use the same controls in the app window.

| Where | What you can do |
|---|---|
| **Javinizer** | Return to the dashboard for recent activity and history statistics. |
| **Scrape** | Choose a profile, edit the source path, and browse in List, Columns, or Thumbnails view. Enter an ID or URL manually for files the matcher cannot identify. |
| **Operation plan** | Choose what to do with the videos, where to write output, whether to write NFO files, and whether to download media. |
| **Jobs** | Track batch progress and reopen a job for review. |
| **Review** | Edit metadata, crop posters, and confirm file operations before applying the job. |
| **Actresses**, **Genres**, **Words** | Manage cast records and replacement rules. |
| **Settings** menu | Open logs or configure profiles, scrapers, security, and output templates. |

See the [web user guide](docs/14-user-guide.md) for a walkthrough. The server also provides [Scalar](http://localhost:8765/docs), [Swagger UI](http://localhost:8765/swagger/index.html), and the [Swagger JSON document](http://localhost:8765/swagger/doc.json).

### Web development

Use `make build` and `./bin/javinizer web` for the embedded UI. For hot reload, keep the backend on port 8765 and run `make web-dev` in a second terminal. Open [http://localhost:5174](http://localhost:5174). See the [frontend README](web/frontend/README.md).

## Configuration

`javinizer init` writes a small version 3 YAML file. Missing keys use compiled defaults. The [example configuration](configs/config.yaml.example) shows the available sections. Merge settings into the existing YAML keys rather than adding duplicate sections.

| Key | Purpose |
|---|---|
| `api.security.allowed_directories` | Folders the web UI and API may access, as seen by the server. |
| `scrapers.priority` | Global order for enabled sources. |
| `metadata.priority` | Per-field scraper lists. Empty lists inherit the global order. A nonempty list is exclusive. Use `["__skip__"]` to skip a field. |
| `metadata.nfo.enabled` | Whether to write NFO files by default. In **Scrape**, **Write NFO** and **Skip NFO** override the profile choice. |
| `file_matching` | Extensions, minimum file size, and filename patterns. |
| `output` | File and folder templates, operation settings, and media downloads. |

Use `javinizer profile list` to see named profiles. Pass `--profile NAME` to `scrape`, `sort`, or `update`. For a separate organization profile, use `sort --organize-profile NAME`. See [configuration](docs/02-configuration.md).

### Multi-language template tags

Template tags can select a language for translated fields:

```yaml
output:
  folder_format: <ID> [<MAKER:JA>] - <TITLE:EN> (<YEAR>)
# → ROYD-191 [ROYD] - A Beautiful Day (2024)
```

`<TITLE:EN>` selects the English title. `<TITLE:JA|EN>` tries Japanese first, then English. See the [template reference](docs/04-template-system.md) for translatable fields and fallback rules.

## Environment variables

The Docker image sets these paths. For a native CLI install, `--config` selects the configuration file, and `JAVINIZER_DB` overrides the SQLite path.

| Variable | Docker value | Purpose |
|---|---|---|
| `JAVINIZER_HOME` | `/javinizer` | Persistent state, including the cache used to sign staged artifacts. |
| `JAVINIZER_CONFIG` | `/javinizer/config.yaml` | Configuration file. |
| `JAVINIZER_DB` | `/javinizer/javinizer.db` | SQLite database. |
| `JAVINIZER_LOG_DIR` | `/javinizer/logs` | Directory for configured file logs. |
| `JAVINIZER_TEMP_DIR` | `/javinizer/temp` | Temporary files. |

Use `PUID` and `PGID` to match the container process to the owner of the mounted folders. If you supply `docker run --user`, use a UID and GID that can already write to both mounts. See the [Compose environment example](.env.example) for host ports, paths, and first-run setup access.

See the [environment variable reference](docs/02-configuration.md#environment-variables) for browser paths, update checks, and credentials. `LOG_LEVEL` and `UMASK` override logging and file permissions. For translations, use `METADATA_TRANSLATION_PROVIDER`, `METADATA_TRANSLATION_SOURCE_LANGUAGE`, and `METADATA_TRANSLATION_TARGET_LANGUAGE`. The [translation guide](docs/18-translations.md) lists provider credentials and settings.

## Documentation

| Task | Guides |
|---|---|
| Install and upgrade | [Getting started](docs/01-getting-started.md), [Docker](docs/docker-deployment.md), [desktop app](docs/17-desktop-app.md), [migration](docs/08-migration-guide.md), [release notes](CHANGELOG.md) |
| Use the app | [Web UI](docs/14-user-guide.md), [CLI reference](docs/03-cli-reference.md), [TUI](docs/11-tui.md), [troubleshooting](docs/10-troubleshooting.md) |
| Configure a library | [Configuration](docs/02-configuration.md), [naming templates](docs/04-template-system.md), [genre rules](docs/05-genre-management.md), [translations](docs/18-translations.md) |
| Manage metadata and files | [Offline actress name sync](docs/19-offline-actress-name-sync.md), [existing video destinations and recovery](docs/video-collision-policy.md) |
| Automate tasks | [REST API](docs/07-api-reference.md), [CLI JSON output](docs/15-cli-json-output.md) |
| Understand the code | [Architecture](docs/16-architecture.md), [database schema](docs/06-database-schema.md), [API packages](docs/15-internal-api-organization.md), [offline scrape evidence](docs/architecture/offline-scrape-evidence.md) |
| Contribute | [Development](docs/09-development.md), [testing](docs/12-testing-guide.md), [local CI](docs/13-local-ci-testing.md), [SMB regression testing](docs/smb-regression-testing.md) |

## Support

- **Issues**: [github.com/javinizer/javinizer-go/issues](https://github.com/javinizer/javinizer-go/issues)
- **Discussions**: [github.com/javinizer/javinizer-go/discussions](https://github.com/javinizer/javinizer-go/discussions)
- **Discord**: [invite link](https://discord.gg/Pds7xCpzpc)

## License

[MIT License](LICENSE).
