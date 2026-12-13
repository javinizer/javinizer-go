# Getting Started with Javinizer Go

Javinizer Go scrapes metadata and organizes Japanese Adult Videos (JAV).

## Table of Contents

- [Feature Overview](#feature-overview)
- [Prerequisites](#prerequisites)
- [Installation](#installation)
  - [Pre-built Binary (Linux / macOS)](#pre-built-binary-linux--macos)
  - [Pre-built Binary (Windows)](#pre-built-binary-windows)
  - [Docker](#docker)
  - [Build from Source](#build-from-source)
- [Initial Setup](#initial-setup)
- [Your First Scrape](#your-first-scrape)
- [Your First Sort Operation](#your-first-sort-operation)
  - [Linux / macOS](#linux--macos)
  - [Windows (PowerShell)](#windows-powershell)
- [Next Steps](#next-steps)
- [Quick Tips](#quick-tips)
- [Common Setup Issues](#common-setup-issues)
- [Getting Help](#getting-help)

## Feature Overview

### Multi-Source Scraping

- R18.dev scraper (fast JSON API)
- DMM/Fanza scraper (HTML parsing + browser mode)
- Additional optional scrapers (JavDB, JavLibrary, LibreDMM, and more)
- Configurable metadata priority and aggregation
- Database caching for fast repeat lookups

### File Organization

- Automatic JAV ID detection from filenames
- Template-based folder/file naming
- Nested subfolder hierarchies
- Move/copy operations with conflict handling
- Dry-run preview mode

### Metadata and Media

- Kodi/Plex-compatible NFO generation
- Actress database support (including Japanese names)
- Genre replacement system
- Download support for cover, poster, fanart, trailer, and actress images

### Interfaces

- CLI commands
- Interactive TUI workflow
- API server + web frontend

## Prerequisites

### System Requirements

- **Operating System**: Linux, macOS, or Windows
- To build from source, use Go 1.27 or later and a C compiler for CGO and SQLite. For the embedded web UI, install Make, Node.js and npm. The release workflow uses Node.js 22.
- Reserve space for the binary, database, logs, and downloaded media.

### Optional

- **Internet Connection**: Required for scraping metadata
- **Video Files**: JAV files with recognizable IDs in the filename (e.g., `IPX-535.mp4`)

## Installation

### Homebrew (macOS / Linux)

Install the stable CLI from the Homebrew tap:

```bash
brew tap javinizer/homebrew-tap https://github.com/javinizer/homebrew-tap
brew trust --formula javinizer/tap/javinizer   # required once on Homebrew 6.0+
brew install javinizer
brew upgrade javinizer   # update to the latest stable release later
```

Check the [formula template](../scripts/homebrew/javinizer.rb.tmpl) before trusting the tap. The release workflow updates the formula for stable releases only.

### Scoop (Windows)

Install the stable CLI from the Scoop bucket:

```powershell
scoop bucket add javinizer https://github.com/javinizer/scoop-javinizer
scoop install javinizer
scoop update javinizer   # update to the latest stable release later
```

The manifest installs the prebuilt `javinizer-windows-amd64.exe` and shims it as `javinizer`. The bucket is updated automatically on each **stable** release; prereleases never reach it. This is the recommended Windows install path until release binaries are Authenticode-signed (issue [#72](https://github.com/javinizer/javinizer-go/issues/72)).

### Desktop app (clickable GUI)

The [desktop app](17-desktop-app.md) opens the embedded web UI in a native window. Its package includes the CLI and TUI commands. You can install it alongside the standalone CLI.

```bash
# macOS — Homebrew Cask (installs Javinizer.app to /Applications)
brew tap javinizer/homebrew-tap https://github.com/javinizer/homebrew-tap
# If Homebrew requires tap trust, review the cask first.
brew trust --cask javinizer/tap/javinizer-app
brew install --cask javinizer-app
```

```powershell
# Windows — Scoop (shim: javinizer-app; Start Menu shortcut: Javinizer)
scoop bucket add javinizer https://github.com/javinizer/scoop-javinizer
scoop install javinizer-app
```

```bash
# Linux x86_64
curl -fL -o Javinizer.AppImage https://github.com/javinizer/javinizer-go/releases/latest/download/javinizer-desktop-linux-x86_64.AppImage
chmod +x Javinizer.AppImage
./Javinizer.AppImage

# For arm64 Linux, swap `x86_64` for `aarch64` in the asset name.
```

The app is **unsigned** — expect a one-time Gatekeeper (macOS) or Smart App Control (Windows) prompt on first launch; see [the desktop-app docs](17-desktop-app.md#the-app-is-unsigned). The cask and bucket are updated automatically on each **stable** release; prereleases never reach them.

### One-shot installer

The installers verify the binary against `checksums.txt`. The [shell installer](../scripts/install.sh) uses `/usr/local/bin` or falls back to `$HOME/bin`. Add `$HOME/bin` to `PATH` if needed. The [PowerShell installer](../scripts/install.ps1) adds `%LOCALAPPDATA%\javinizer\bin` to your user `Path`. Open a new terminal afterward.

Review the installer before running it. Choose the stable command or the prerelease alternative, not both. Both can replace an existing binary.

```bash
# Linux / macOS, stable
curl -fsSL https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.sh | bash
# To include prereleases instead:
# curl -fsSL https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.sh | bash -s -- --pre-release
```

```powershell
# Windows (PowerShell) — installs to %LOCALAPPDATA%\javinizer\bin, no admin required
irm https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.ps1 | iex
# To include prereleases instead:
# & ([scriptblock]::Create((irm https://raw.githubusercontent.com/javinizer/javinizer-go/main/scripts/install.ps1))) -PreRelease
```

The Windows installer runs `Unblock-File` to strip the Mark-of-the-Web tag that can otherwise cause an "Access is denied" error under Smart App Control (issue [#72](https://github.com/javinizer/javinizer-go/issues/72)).

### Self-upgrade

After a binary install, update in place without re-downloading by hand:

```bash
javinizer upgrade --check   # report whether an update is available
# After backing up configuration and state, run javinizer upgrade to install it.
```

If javinizer was installed via Homebrew (or Scoop), `upgrade` detects that and tells you to use `brew upgrade javinizer` / `scoop update javinizer` instead.

In Docker, [update the container image](docker-deployment.md#updating-the-application). For a desktop install, update the app package rather than replacing its internal executable.

> `javinizer upgrade` updates the **program**; `javinizer update` refreshes **metadata** for your files. They are different commands.

### Pre-built Binary (Linux / macOS)

Download the matching executable and `checksums.txt` from the same [release](https://github.com/javinizer/javinizer-go/releases). Compare the SHA256 digest before installing. The example uses Apple Silicon. Substitute the asset name for your platform.

```bash
shasum -a 256 javinizer-darwin-arm64  # or use sha256sum on Linux
```

If the digest matches, install under your account. Keep any existing installation until you have verified the new one.

```bash
mkdir -p "$HOME/bin"
cp -i javinizer-darwin-arm64 "$HOME/bin/javinizer"
chmod +x "$HOME/bin/javinizer"
export PATH="$HOME/bin:$PATH"
javinizer --help
```

| Platform | Asset |
|----------|-------|
| macOS Intel | `javinizer-darwin-amd64` |
| macOS Apple Silicon | `javinizer-darwin-arm64` (or `javinizer-darwin-universal`) |
| Linux x86_64 | `javinizer-linux-amd64` |
| Linux arm64 | `javinizer-linux-arm64` |

If macOS blocks the download, review the [unsigned build guidance](17-desktop-app.md#the-app-is-unsigned).

### Pre-built Binary (Windows)

Download `javinizer-windows-amd64.exe` and `checksums.txt` from the same [release](https://github.com/javinizer/javinizer-go/releases). In the download directory, check the hash against the entry for that file:

```powershell
Get-FileHash .\javinizer-windows-amd64.exe -Algorithm SHA256
```

If the digest matches, copy the executable to a dedicated folder and verify it by full path:

```powershell
$bin = Join-Path $env:LOCALAPPDATA 'javinizer\bin'
New-Item -ItemType Directory -Force -Path $bin | Out-Null
Copy-Item .\javinizer-windows-amd64.exe "$bin\javinizer.exe" -Confirm
& "$bin\javinizer.exe" --help
```

To run `javinizer` from any directory, add the folder containing `javinizer.exe` to your `PATH`:

1. Press `Win` + `R`, type `sysdm.cpl`, press Enter
2. Go to *Advanced* → *Environment Variables* → edit `Path` (under User variables)
3. Add the folder containing `javinizer.exe` (`%LOCALAPPDATA%\javinizer\bin`), then restart your terminal

Alternatively, place `javinizer.exe` in a folder that's already on your `PATH`.

The Windows build includes the CLI/TUI/API plus the embedded web UI, with a statically-linked CGO/SQLite database — no separate runtime or dependencies required.

### Docker

Javinizer ships a pre-built multi-arch image on GitHub Container Registry, so you can run it without building anything. The supported path uses the bundled `docker-compose.yml` and `.env.example`:

```bash
# 1. Clone the repository (for docker-compose.yml and .env.example)
git clone https://github.com/javinizer/javinizer-go.git
cd javinizer-go

# 2. Configure environment
cp .env.example .env
# Edit .env: set MEDIA_PATH to your JAV library, and PUID/PGID to your host user
```

Before startup, check the [mount ownership and port bindings](docker-deployment.md#quick-start). Start only Javinizer with `docker compose up -d javinizer`. Open [http://localhost:8765](http://localhost:8765) and complete setup.

Essential `.env` values:

| Variable | Purpose |
|----------|---------|
| `MEDIA_PATH` | Absolute host path to your JAV library (mounted at `/media` in the container) |
| `PUID` / `PGID` | Match your host user (`id -u` / `id -g`) to avoid volume permission issues |
| `HOST_PORT` | Host port for the web UI/API (default `8765`) |
| `TZ` | Container timezone, e.g. `America/New_York` (default `UTC`) |

State (config, database, logs) persists in the `./data` volume; your media library is mounted read-write at `/media` for organize operations. To build the image locally instead of pulling, uncomment the `build:` block in `docker-compose.yml` (and comment out `image:`).

For the full guide — volume structure, FlareSolverr, Unraid `PUID`/`PGID` notes, setup-endpoint protection, and updates — see the [Docker Deployment Guide](./docker-deployment.md).

### Build from Source

1. Clone the repository:
   ```bash
   git clone https://github.com/javinizer/javinizer-go.git
   cd javinizer-go
   ```

2. Build the binary:
   ```bash
   # Skip the frontend build. Go embeds the current web/dist, initially a placeholder.
   go build -o bin/javinizer ./cmd/javinizer

   # Full build (CLI + embedded web UI). Requires Node.js for the frontend.
   make build
   ```
   `make build` runs `make web-build` first to compile the SvelteKit frontend into `web/dist`, then embeds it into the binary. Run `make web-dev` during frontend development instead.

3. Run the binary:
   ```bash
   ./bin/javinizer --help
   ```

   The following examples assume `javinizer` is on `PATH`. For a source build, use the absolute path to `bin/javinizer` instead.

## Initial Setup

If you already have a configuration file, back it up before startup. Run `javinizer config migrate --dry-run` first. Javinizer replaces legacy configurations with v3 defaults rather than carrying over custom values. See [configuration file location and migration](02-configuration.md#configuration-file-location).

### 1. Initialize Javinizer

For the standalone CLI, choose a writable working directory and run the commands in this guide from there. The default paths are relative to that directory, not the binary. `--config` takes precedence over `JAVINIZER_CONFIG`. Set `JAVINIZER_DB` or an absolute `database.dsn` if you need a fixed database path across directories. Docker and desktop installs manage their own paths.

```bash
javinizer init
```

On a fresh install with no path overrides, `init` will:
- Create `configs/config.yaml`. The file can omit settings that use built-in defaults.
- Create `data/` directory for the database
- Initialize SQLite database at `data/javinizer.db`

Expected output:
```
Initializing Javinizer...
✅ Created data directory: data
✅ Initialized database: data/javinizer.db
✅ Saved configuration: configs/config.yaml

🎉 Initialization complete!

Next steps:
  - Run 'javinizer scrape IPX-535' to test scraping
  - Run 'javinizer info' to view configuration
```

### 2. Verify Configuration

Check that everything is set up correctly:

```bash
javinizer info
```

You should see output showing:
- Config file location
- Database type and location
- Enabled scrapers
- Priority settings

### 3. Complete First-Run Web Authentication

Use a release binary or `make build` for this step. Start the web server:

```bash
javinizer web
```

Open [http://localhost:8765](http://localhost:8765) and choose a username and password. Javinizer stores `auth.credentials.json` beside the configuration file. Sign in to use protected API and WebSocket endpoints. Before browsing files in the standalone web UI, allow specific library directories in `api.security.allowed_directories`. The standalone default is empty.

Stop the server with `Ctrl+C` before continuing in the same terminal.

## Your First Scrape

Let's test the scraper by fetching metadata for a movie:

```bash
javinizer scrape IPX-535
```

On success, the text output includes the movie ID, available metadata, and sources. Subsequent lookups can reuse cached results. Use `javinizer scrape IPX-535 --force` to request fresh metadata.

### Understanding What Happened

1. **Multi-Source Scraping**: Javinizer queried R18.dev (the default-enabled scraper) for metadata. Enable additional scrapers like DMM, JavDB, or JavLibrary in `config.yaml` to aggregate data from multiple sources.
2. **Aggregation**: When multiple scrapers are enabled, data from all sources is combined based on your priority settings (see [Configuration](./02-configuration.md#metadata-priority)).
3. **Database Caching**: Results were saved to SQLite for fast future access.
4. **Genre Replacement**: Any configured genre replacements were applied.

## Your First Sort Operation

Use a new test directory with a copy of one video. Keep your originals outside it. The preview can fetch metadata and update local state, but it does not organize your files. The default folder format is `<ID> [<STUDIO>] - <TITLE> (<YEAR>)`. See [Template System](./04-template-system.md).

### Linux / macOS

```bash
testdir=$(mktemp -d)
mkdir "$testdir/input" "$testdir/output"
```

Copy a test video such as `IPX-535.mp4` into `"$testdir/input"`.

#### Dry Run (Preview Only)

```bash
javinizer sort "$testdir/input" --dest "$testdir/output" --dry-run
```

#### Apply Changes

Check the matched ID and destination. If the preview looks correct, copy the file and generate the configured NFO and media files:

```bash
javinizer sort "$testdir/input" --dest "$testdir/output"
```

#### Sort Options

Use `--recursive=false` for the top level only. To skip NFO generation or downloads, use `--nfo=false` or `--download=false`. `--move` removes the source after a successful move. Use `--link-mode hard` or `--link-mode soft` only with copy operations.

### Windows (PowerShell)

```powershell
$testdir = Join-Path $env:TEMP ([guid]::NewGuid().ToString())
New-Item -ItemType Directory -Path "$testdir\input", "$testdir\output"
```

Copy a test video such as `IPX-535.mp4` into `"$testdir\input"`.

#### Dry Run (Preview Only)

```powershell
javinizer sort "$testdir\input" --dest "$testdir\output" --dry-run
```

#### Apply Changes

Check the matched ID and destination before you apply the plan:

```powershell
javinizer sort "$testdir\input" --dest "$testdir\output"
```

#### Sort Options

The [same options](#sort-options) apply on Windows. See `javinizer sort --help` for all flags.

## Next Steps

Now that you have the basics working, explore these topics:

### Customize Your Setup

1. **[Configure Priority](./02-configuration.md#metadata-priority)**: Choose which scraper to prefer for each field
2. **[Template System](./04-template-system.md)**: Customize folder and file naming formats
3. **[Genre Management](./05-genre-management.md)**: Replace genre names to match your preferences

### Advanced Usage

- **[CLI Reference](./03-cli-reference.md)**: Complete command documentation
- **[Database Schema](./06-database-schema.md)**: Direct database queries and management
- **[Troubleshooting](./10-troubleshooting.md)**: Common issues and solutions

## Quick Tips

1. **Always use `--dry-run` first** to preview changes before applying them
2. Back up the database. It contains history and recovery records as well as cached metadata.
3. Keep a private backup of your configuration and authentication files.
4. **Use descriptive filenames** - Include the JAV ID for accurate matching
5. **Check genre replacements** - Run `javinizer genre list` to see active replacements

## Common Setup Issues

### Port 8765 Already in Use

**Problem**: Default API server port (8765) conflicts with another service.

**Solution**:
```bash
javinizer web --port 3000
```

To persist the change, set `server.port` to `3000` in `config.yaml`. For Docker, change `HOST_PORT` in `.env` instead and recreate the service. See [Port Mapping](docker-deployment.md#port-mapping).

### Permission Denied When Running Binary

**Problem**: Binary lacks execute permission.

**Solution**:
```bash
chmod +x javinizer
```

### Permission Denied During File Operations

**Problem**: Insufficient permissions to read/write files.

**Solutions**:
- Check directory permissions: `ls -la /path/to/videos`
- Check that your account can read the source and write to the destination.
- For Docker: Ensure `PUID`/`PGID` match your host user (check with `id -u` and `id -g`)

### Missing Configuration or Database

**Problem**: "Config file not found" or "Database not initialized" errors.

Check the working directory, `--config`, `JAVINIZER_CONFIG`, `database.dsn`, and `JAVINIZER_DB` before starting another instance. A wrong path can create an empty installation. Preserve existing files and see [Database Issues](10-troubleshooting.md#database-issues) before recovery.

### Docker Container Permission Issues

**Problem**: Container cannot access mounted volumes.

**Solution**:
```bash
# Get your host user IDs
id -u   # Shows your UID
id -g   # Shows your GID

# Set in .env file
PUID=1000  # Replace with your UID
PGID=1000  # Replace with your GID
```

On Unraid, common values are `PUID=99` and `PGID=100`.

### Scraper Fails with Cookie Error

**Problem**: Cloudflare-protected scrapers (e.g., JavLibrary) reject requests without valid session cookies.

**Solution**:

JavLibrary sits behind Cloudflare. The recommended fix is to run [FlareSolverr](https://github.com/FlareSolverr/FlareSolverr) and point Javinizer at it:

```yaml
scrapers:
  flaresolverr:
    enabled: true
    url: "http://localhost:8191/v1"
  javlibrary:
    enabled: true
    language: ja          # en, ja, cn, tw
    use_flaresolverr: true
```

In Compose, use `http://flaresolverr:8191/v1` instead of `localhost` and [start the FlareSolverr service](docker-deployment.md#configuration-file). Keep session cookies and credentials private.

For detailed troubleshooting, see the [Troubleshooting Guide](./10-troubleshooting.md).

## Getting Help

- **Built-in Help**: `javinizer <command> --help`
- **Configuration Info**: `javinizer info`
- **Troubleshooting Guide**: [10-troubleshooting.md](./10-troubleshooting.md)
- **GitHub Issues**: [Report bugs or request features](https://github.com/javinizer/javinizer-go/issues)

---

**Next**: [Configuration Guide](./02-configuration.md)
