# Desktop App (macOS / Windows / Linux)

Javinizer can be packaged as a single clickable desktop application that opens
a native window over the embedded API server and Web UI. All CLI and TUI
subcommands remain available inside the same binary.

## Installation

You can install the desktop build alongside the CLI-only package. The Homebrew tap and Scoop bucket receive stable releases only.

```bash
# macOS Homebrew Cask
brew tap javinizer/homebrew-tap https://github.com/javinizer/homebrew-tap
brew trust --cask javinizer/tap/javinizer-app   # Homebrew 6 or later
brew install --cask javinizer-app
```

```powershell
# Windows — Scoop (shim: javinizer-app; Start Menu shortcut: Javinizer)
scoop bucket add javinizer https://github.com/javinizer/scoop-javinizer
scoop install javinizer-app
```

```bash
# Linux — AppImage (direct download; self-contained, no package manager needed)
curl -fsSL -o Javinizer.AppImage \
  https://github.com/javinizer/javinizer-go/releases/latest/download/javinizer-desktop-linux-x86_64.AppImage
chmod +x Javinizer.AppImage
./Javinizer.AppImage
```

Linux has no Homebrew/Scoop package because AppImages are self-contained and
need no package manager — and Homebrew casks are macOS-only. For arm64 Linux,
swap `x86_64` for `aarch64` in the asset name.

To build from source instead, see [Build](#build) below.

## Updating

Desktop builds self-update in place. When a new release is available, the Web
UI's update banner shows an **"Update & restart"** button — click it and the
app downloads the new bundle, verifies it, swaps the old bundle out, and
relaunches itself. No terminal, package manager, or manual download required.
The button appears only for genuine desktop installs
(`install_environment === desktop`) that have an update pending, so if you're
running the CLI server instead of the desktop app you won't see it.

### How the in-app update works

1. **Download** — the backend fetches the new bundle for your platform (macOS
   `.zip`, Windows `.exe`, Linux `.AppImage`) to a temporary file next to the
   current one.
2. **Verify** — the bundle's SHA256 is checked against the published
   `checksums.txt` before anything is swapped.
3. **Swap** — the current bundle is renamed aside and the new one takes its
   place. On Windows the app does this itself while it is still running, so a
   failed swap shows an error and leaves the current version in use. On macOS
   and Linux a detached helper does it once the app has exited.
4. **Relaunch** — the new app starts, reopens its window, and reconnects to its
   local server automatically. On Windows the old app starts it as its last
   step; on macOS and Linux the helper does.

The app quits to finish the update, and the new window opens on its own when the
relaunch finishes — you don't need to relaunch anything by hand. The swapped
bundle is still unsigned (see [The app is unsigned](#the-app-is-unsigned)), but
the swap avoids re-triggering first-launch friction: on **macOS** the new
`.app` has its `com.apple.quarantine` attribute stripped, so Gatekeeper does
not re-prompt the relaunched copy; on **Windows** the old `.exe` is renamed to
`.old`, and the new version deletes it when it starts; on **Linux** the AppImage is renamed
in place (located via the AppImage runtime's `APPIMAGE` path).

### Alternative: package managers

If you installed via a package manager, or prefer not to use the in-app
button, the same taps republish on each **stable** release (prereleases never
reach them):

| Install method | Update command |
|----------------|-----------------|
| macOS Cask | `brew upgrade --cask javinizer-app` |
| Windows Scoop | `scoop update javinizer-app` |
| Linux AppImage | Download the latest `javinizer-desktop-linux-x86_64.AppImage` from the [releases page](https://github.com/javinizer/javinizer-go/releases) and replace the old file |

For arm64 Linux, swap `x86_64` for `aarch64` in the asset name. Quit the
running app before replacing the bundle manually.

### `javinizer upgrade` (CLI)

The `javinizer upgrade` command still **hands off** for desktop installs: a
separate CLI process can't quit the running GUI or swap its own bundle, so it
points you to the in-app button (or the package-manager commands above) rather
than replacing the app in place. It continues to self-update CLI-only installs
normally.

## How it works

The desktop app binds the API server to `127.0.0.1`. It tries `server.port` first. If the port is busy or set to zero, the operating system chooses a free port. The app tries to save the chosen port in the active config for the next launch.

The [Wails v2](https://wails.io) webview stays on its internal origin. The [desktop proxy](../internal/desktop/proxy.go) forwards web UI and REST requests to the loopback server. It handles `POST /desktop/save-file` with a native save dialog, and `POST /desktop/upload-dump` with a native open dialog that streams the chosen r18.dev dump from disk to the API. The dump never passes through the webview, because WebKit drops uploaded files on macOS and crashes the app on Linux. The frontend reads `ws_url` from `GET /desktop/runtime` and connects directly to `/ws/progress` because the Wails asset server cannot upgrade WebSocket connections. The app saves window size and maximized state on close.

- **macOS** — WKWebView (WebKit)
- **Windows** — WebView2
- **Linux** — WebKitGTK (via the `webkit2_41` build tag, which selects
  libwebkit2gtk-4.1)

The `desktop` Go build tag isolates the Wails dependency so it never enters the
normal CLI/test build. A second tag, `production`, is required by Wails to
enable its real frontend. An ldflags-injected flag (`-X
.../internal/desktop.BuildDesktop=1`) makes a no-arg launch open the GUI
instead of printing help; CLI release builds keep the default (`0`) so no-args
still prints help.

## Build

```bash
make build-app-local     # macOS host architecture only
make build-app-darwin    # → bin/Javinizer.app (universal: x86_64 + arm64)
make build-app-windows   # → bin/Javinizer.exe
make build-app-linux     # → bin/Javinizer-linux-<arch>.AppImage (host arch only)
make build-app-all       # → darwin + windows (Linux must be built on Linux)
```

The targets build the frontend and stage it for embedding with `scripts/with_embedded_web.sh`. Run `build-app-all` on macOS with a Windows cross-compiler. Build the Linux AppImage on Linux because its
packaging step (`scripts/package-app-linux.sh`) runs `linuxdeploy` with AppImage output on the host architecture.

### Prerequisites

- **macOS**: Xcode Command Line Tools (for the WebKit/Obj-C toolchain). The
  `build-app-darwin` target passes `CGO_LDFLAGS="-framework UniformTypeIdentifiers"`,
  which Wails v2.12.0 needs on macOS 15+ SDKs (it references `UTType` without
  linking the framework).
- **Windows**: the `build-app-windows` target uses `CGO_ENABLED=1` (Wails v2
  requires CGO for `go-webview2`). Cross-compiling from macOS needs a mingw
  cross-compiler as `CC` (e.g. `x86_64-w64-mingw32-gcc`); for releases, build on
  a `windows-latest` runner instead (see `.github/workflows/cli-release.yml`).
- **Linux**: the WebKitGTK development headers and GTK 3. On Ubuntu/Debian:
  ```bash
  sudo apt-get install -y libwebkit2gtk-4.1-dev libgtk-3-dev
  ```
  The `build-app-linux` target selects the `webkit2_41` build tag (libwebkit2gtk-4.1,
  Ubuntu 24.04's version). The AppImage packaging bundles `libwebkit2gtk` +
  `gtk3` to reduce the libraries required on the host.

## Launch

```bash
# macOS — double-click in Finder, or:
open bin/Javinizer.app
# or run the binary directly:
bin/Javinizer.app/Contents/MacOS/Javinizer

# Windows
bin\Javinizer.exe

# Linux — make it executable, then double-click or:
chmod +x bin/Javinizer-linux-x86_64.AppImage
./bin/Javinizer-linux-x86_64.AppImage
```

On first launch the app creates a per-user data directory for config, the
database, and logs, so it works regardless of the current working directory:

- **macOS**: `~/Library/Application Support/Javinizer/`
- **Windows**: `%APPDATA%\Javinizer\`
- **Linux**: `$XDG_CONFIG_HOME/Javinizer/` or `~/.config/Javinizer/`

CLI and TUI subcommands are still available inside the desktop binary:

```bash
bin/Javinizer.app/Contents/MacOS/Javinizer tui ~/Videos
bin/Javinizer.app/Contents/MacOS/Javinizer scrape IPX-123
```

On macOS you must invoke the inner binary path — `Javinizer.app` is a
directory bundle, so `./Javinizer.app --help` fails with "permission denied"
(or "is a directory"), and `open Javinizer.app` launches the GUI and does not
attach stdout to your terminal. Add a shell alias for convenience:

```bash
# ~/.zshrc or ~/.bashrc
alias javinizer="/Applications/Javinizer.app/Contents/MacOS/Javinizer"
```

Then `javinizer --help`, `javinizer scrape IPX-123`, etc. work as normal CLI
commands, and a bare `javinizer` (no args) opens the GUI window. On Windows
and Linux the executable itself (`Javinizer.exe` / the AppImage) is invoked
directly.

For development, you can point the desktop binary at the worktree's config and
database instead of the portable location:

```bash
JAVINIZER_CONFIG=configs/config.yaml JAVINIZER_DB=data/javinizer.db \
  bin/Javinizer.app/Contents/MacOS/Javinizer
```

## Migrating from CLI to Desktop

The desktop app uses a **portable user-data directory** for config, database,
logs, and temp files — independent of the current working directory. This is
the key difference from the CLI, which stores everything relative to CWD
(`configs/config.yaml`, `data/javinizer.db`, `data/logs/`, `data/temp/`).

### Data directory locations

| What | CLI (relative to CWD) | Desktop (portable) |
|------|----------------------|--------------------|
| Config | `configs/config.yaml` | `%APPDATA%\Javinizer\config.yaml` |
| Database | `data/javinizer.db` | `%APPDATA%\Javinizer\data\javinizer.db` |
| Logs | `data/logs/` | `%APPDATA%\Javinizer\data\logs\` |
| Temp | `data/temp/` | `%APPDATA%\Javinizer\data\temp\` |

The portable paths resolve as:

- **Windows**: `%APPDATA%\Javinizer\` (typically `C:\Users\<username>\AppData\Roaming\Javinizer\`)
- **macOS**: `~/Library/Application Support/Javinizer/`
- **Linux**: `$XDG_CONFIG_HOME/Javinizer/` or `~/.config/Javinizer/`

### Migration steps (Windows)

Stop all instances before migrating. Back up any existing desktop config and database first. Use a [consistent SQLite backup](06-database-schema.md#backup) for the database copy. The commands below assume the backup is `data/javinizer-backup.db`. Copying only the config and database does not transfer web credentials or saved sessions.

1. **Install the desktop app** — download the `.exe` from the
   [releases page](https://github.com/javinizer/javinizer-go/releases), or:
   ```powershell
   scoop bucket add javinizer https://github.com/javinizer/scoop-javinizer
   scoop install javinizer-app
   ```

2. **Copy your config**:
   ```powershell
   # Create the data directory if it doesn't exist
   mkdir "$env:APPDATA\Javinizer" -Force
   # Copy your CLI config
   copy configs\config.yaml "$env:APPDATA\Javinizer\config.yaml"
   ```

3. **Copy your database** (optional — preserves job history, scraped metadata,
   genre replacements, actress records):
   ```powershell
   mkdir "$env:APPDATA\Javinizer\data" -Force
   copy data\javinizer-backup.db "$env:APPDATA\Javinizer\data\javinizer.db"
   ```

4. Set `api.security.allowed_directories` to absolute paths. The launch directory varies by platform and launcher. A relative `.` that resolves to the filesystem root is not a usable allowed directory.
   ```yaml
   api:
     security:
       allowed_directories:
         - C:\Users\example\Videos
         - D:\Media
   ```

5. **Launch the desktop app** — double-click `Javinizer.exe` or run from Start
   Menu. It will read `%APPDATA%\Javinizer\config.yaml` automatically.

### Using CLI subcommands with the desktop binary

The desktop binary supports all CLI subcommands. The portable paths apply
automatically unless you pass `--config` or set `JAVINIZER_CONFIG`:

```powershell
# The desktop binary uses %APPDATA%\Javinizer\config.yaml automatically
.\Javinizer.exe scrape IPX-123
.\Javinizer.exe sort "$env:USERPROFILE\Videos" --dry-run
.\Javinizer.exe web   # uses the configured server host and port
```

An explicit `--config` or `JAVINIZER_CONFIG` skips portable path setup. Check the paths in that config and any environment overrides, including `JAVINIZER_DB`, `JAVINIZER_LOG_DIR`, `JAVINIZER_TEMP_DIR`, `JAVINIZER_DATA_DIR`, and `JAVINIZER_R18DEV_DUMP_PATH`.

### Migration steps (macOS / Linux)

Stop Javinizer and back up existing desktop data. Create the same [SQLite backup](06-database-schema.md#backup) as on Windows. Run only the block for your platform:

```bash
# macOS
mkdir -p ~/Library/Application\ Support/Javinizer
cp configs/config.yaml ~/Library/Application\ Support/Javinizer/config.yaml
mkdir -p ~/Library/Application\ Support/Javinizer/data
cp data/javinizer-backup.db ~/Library/Application\ Support/Javinizer/data/javinizer.db

# Linux
dir="${XDG_CONFIG_HOME:-$HOME/.config}/Javinizer"
mkdir -p "$dir/data"
cp configs/config.yaml "$dir/config.yaml"
cp data/javinizer-backup.db "$dir/data/javinizer.db"
```

Update `allowed_directories` to absolute paths (e.g. `~/Videos`,
`/media/nas/movies`) for the same reason as Windows.

## The app is unsigned

The `.app` / `.exe` produced by `make build-app-*` is **not code-signed or
notarized**. This is intentional for now.

### What this means

- **No functional impact.** The app runs identically to a signed build once it
  is open. No features are disabled.
- **First-launch Gatekeeper prompt (macOS only).** When a copy carries a
  quarantine attribute — anything downloaded or copied from another machine —
  macOS Gatekeeper shows: *"Javinizer" cannot be opened because the developer
  cannot be verified.* This is expected for unsigned software.
- **Locally-built copies** (no quarantine attribute) open with no prompt.
- **Linux AppImages** have no equivalent signature friction — `chmod +x` and
  run. Some desktop environments may warn the first time an untrusted AppImage
  is opened; this is a per-distro prompt, not a code-signing requirement.

### Opening an unsigned build

Use any one of these the first time you launch a quarantined copy:

- **Right-click** the app → **Open** → confirm in the dialog (one-time), or
- **System Settings** → **Privacy & Security** → scroll down → **Open Anyway**, or
- Strip the quarantine attribute from the terminal:

  ```bash
  xattr -dr com.apple.quarantine /path/to/Javinizer.app
  ```

### Distribution

For public distribution, the bundle should be signed with a Developer ID
certificate and notarized through Apple's notary service so other users do not
see the Gatekeeper warning. Notarization requires an Apple Developer account
and is out of scope for the current build; see Apple's
[Notarizing macOS software before distribution](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution).
