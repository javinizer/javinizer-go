# Docker Deployment Guide

This guide explains how to deploy Javinizer using Docker and Docker Compose.

## Table of Contents

- [Quick Start](#quick-start)
- [Prerequisites](#prerequisites)
- [Building the Image](#building-the-image)
- [Running with Docker Compose](#running-with-docker-compose)
- [Configuration with .env File](#configuration-with-env-file)
- [Volume Structure](#volume-structure)
- [Configuration](#configuration)
- [Development Mode](#development-mode)
- [Troubleshooting](#troubleshooting)
- [Docker Commands Reference](#docker-commands-reference)
- [Security Considerations](#security-considerations)
- [Production Deployment](#production-deployment)
- [Deployment Targets](#deployment-targets)
- [Build Pipeline](#build-pipeline)
- [Rollback Procedure](#rollback-procedure)
- [Monitoring](#monitoring)
- [Next Steps](#next-steps)
- [Support](#support)

---

## Quick Start

Use the [Compose file](../docker-compose.yml) and [example environment](../.env.example) in a fresh checkout. Keep application state separate from standalone CLI installations.

```bash
# 1. Clone the repository
git clone https://github.com/javinizer/javinizer-go.git
cd javinizer-go

# 2. Configure environment variables
cp .env.example .env
# Edit .env to set your PUID, PGID, and MEDIA_PATH
```

Before starting the service:

1. Set `MEDIA_PATH` to an existing host directory. Set `PUID` and `PGID` to its owner's numeric IDs. The [entrypoint](../scripts/docker-entrypoint.sh) starts as root by default. It attempts to change ownership recursively under `./data` and on the root of the `/media` bind mount. For scan-only access, append `:ro` to the media mapping.
2. The supplied ports publish on all host interfaces. For local access, replace the `javinizer` port mapping with `"127.0.0.1:${HOST_PORT:-8765}:${CONTAINER_PORT:-8765}"`. Keep setup private until you create the account.
3. The supplied image uses `latest`. To stay on v1.8.1, set `image: ghcr.io/javinizer/javinizer-go:v1.8.1`.

```bash
docker compose config --quiet
docker compose up -d javinizer
docker compose ps
```

Open [http://localhost:8765](http://localhost:8765) and create the account. If setup returns 403, check [Network Security](#network-security). Naming `javinizer` starts only that service. Unqualified `docker compose up` also starts FlareSolverr and publishes its port, by default `8191`.

To build the image locally instead of pulling the pre-built one, see [Building the Image](#building-the-image).

---

## Prerequisites

- [Docker](https://docs.docker.com/get-docker/) with Compose v2. Local builds require BuildKit for cache mounts.
- Disk space for the image, state, media, backups, and any local build cache.

---

## Building the Image

### Local Build

Build the image locally with version information:

```bash
docker build \
  --build-arg VERSION=$(git describe --tags --always) \
  --build-arg COMMIT=$(git rev-parse --short HEAD) \
  --build-arg BUILD_DATE=$(date -u '+%Y-%m-%d_%H:%M:%S') \
  -t javinizer:latest \
  .
```

> **Note:** The default `docker-compose.yml` pulls the pre-built image `ghcr.io/javinizer/javinizer-go:latest` and has its `build:` section commented out. To run a locally-built image with Compose, edit `docker-compose.yml`: comment out the `image:` line and uncomment the `build:` section.

### Build Process

The Dockerfile uses a multi-stage build:

1. **Stage 1 (frontend-builder)**: Builds the SvelteKit frontend with Node.js 20 (`node:20-alpine`)
2. **Stage 2 (go-builder)**: Compiles the Go binary with CGO SQLite support (`golang:1.27-alpine`)
3. **Stage 3 (runtime)**: `alpine:3.21` runtime image bundling Chromium (for browser automation), its font libraries (`nss`, `freetype`, `harfbuzz`, `ttf-freefont`), SQLite, FFmpeg, `wget`, and `su-exec`.

---

## Running with Docker Compose

### Basic Usage

Run these commands from the directory containing `docker-compose.yml`:

```bash
docker compose up -d javinizer
docker compose logs -f javinizer
docker compose stop javinizer
docker compose start javinizer
```

Use `docker compose up -d javinizer` to apply changes to `.env` or Compose settings. A restart alone retains the old environment.

### Updating the Application

Finish active jobs and stop all writers. Back up the entire stopped `./data` directory, `.env`, and Compose file. Keep a matching media backup and record the current image version. See [Database Compatibility](#database-compatibility).

```bash
docker compose stop javinizer
# Take the backup now. If pinned, update the image tag before pulling.
docker compose pull javinizer
docker compose up -d javinizer
docker compose logs --tail=100 javinizer
```

For local builds, use `docker compose build javinizer` instead of `docker compose pull javinizer`.

---

## Configuration with .env File

Javinizer uses a `.env` file to configure Docker Compose variables. This makes it easy to customize your deployment without editing `docker-compose.yml`.

### Setup

1. If `.env` does not exist, copy the example:
   ```bash
   cp .env.example .env
   ```

2. **Edit `.env` with your settings**:
   ```bash
   # Required: Match container user to your host user (prevents permission issues)
   # Unraid commonly uses PUID=99 and PGID=100
   PUID=1000        # Run: id -u
   PGID=1000       # Run: id -g

   # Required: Set your JAV library path
   MEDIA_PATH=/Users/you/JAV

   # Optional: Change port if 8765 is in use
   HOST_PORT=8765

   # Optional: Set your timezone
   TZ=America/New_York
   ```

3. **Start the container**:
   ```bash
   docker compose up -d javinizer
   ```

### Available Variables

| Variable | Description | Default | Required |
|----------|-------------|---------|----------|
| `PUID` | User ID for container (run `id -u`) | 1000 | Recommended |
| `PGID` | Group ID for container (run `id -g`) | 1000 | Recommended |
| `USER_ID` | Legacy alias for `PUID` | 1000 | Optional |
| `GROUP_ID` | Legacy alias for `PGID` | 1000 | Optional |
| `MEDIA_PATH` | Path to your JAV library on host | `/path/to/your/jav-library` | Yes |
| `HOST_PORT` | Port to expose on host | 8765 | No |
| `CONTAINER_PORT` | Port for mapping and Compose health check. Match `server.port`. | 8765 | No |
| `TZ` | Timezone (IANA format) | UTC | No |
| `UMASK` | File creation mask (e.g. `002`, `022`); overrides `config.yaml` | `002` | No |
| `LOG_LEVEL` | Log verbosity (`debug`, `info`, `warn`, `error`); overrides `config.yaml` | `info` | No |
| `JAVINIZER_TEMP_DIR` | Fixed by the service's `environment` block, not overridable in `.env` alone | `/javinizer/temp` | No |
| `JAVINIZER_SETUP_TRUSTED_CIDRS` | Trusted CIDRs for the first-run `/api/v1/auth/setup` endpoint (Docker bridge gateway) | `172.16.0.0/12` | No |
| `JAVINIZER_PROXY_TRUSTED_CIDRS` | Trusted CIDRs or IPs allowed for private/LAN proxy endpoints during Web UI proxy tests (e.g. `192.168.1.0/24,172.16.0.0/12`) | _(unset)_ | No |
| `JAVINIZER_SETUP_SECRET` | Bootstrap secret sent as `X-Setup-Secret` header for `/api/v1/auth/setup` (takes precedence over the CIDR check) | _(unset)_ | No |
| `FLARESOLVERR_HOST_PORT` | Host port for the optional FlareSolverr service | 8191 | No |
| `FLARESOLVERR_LOG_LEVEL` | FlareSolverr log verbosity | `info` | No |
| `FLARESOLVERR_LOG_HTML` | Log FlareSolverr HTML responses | `false` | No |
| `FLARESOLVERR_CAPTCHA_SOLVER` | FlareSolverr captcha solver | `none` | No |

### Alternative: Command-Line Variables

Shell variables override `.env` for Compose interpolation, for example `HOST_PORT=9090 docker compose up -d javinizer`. The prebuilt service reads `PUID` and `PGID` through `env_file`. Set them in `.env`, not just in the shell. The entrypoint prefers them over `USER_ID` and `GROUP_ID`.

---

## Volume Structure

Javinizer uses a **2-volume architecture**:

### Volume 1: Application State (`/javinizer`)

The default state includes:
- `config.yaml` and authentication files such as `auth.credentials.json` and `auth.sessions.json`
- `javinizer.db` with metadata, mappings, history, and recovery journals. Keep its SQLite sidecars with it.
- `logs/` - Application logs
- `data/r18dev/r18dev_dump.db` - Optional local dump at its default path, relative to `/javinizer`
- `cache/` - Cached data and the private staging-sweep signing key (`Javinizer/artifact-stage-sweep.key`)
- `temp/` - Temporary files (poster processing, etc.)

**Host mount**: `./data:/javinizer`

Keep this volume across container updates. With `JAVINIZER_HOME=/javinizer`, staging ownership is signed using the private key under `/javinizer/cache/Javinizer`, not Chromium's ephemeral `/tmp/.chromium` cache. Do not delete this key while recoverable staging roots remain; roots whose signing key is lost are retained rather than automatically deleted. Ownership seals also bind the staging directory identity: copied markers cannot authorize deleting a replacement tree. Older sealed markers without this directory binding are retained for manual cleanup, never upgraded into cleanup authority by a pathname-only completion stamp.

The supplied Compose services also set stable hostnames so a recreated instance can recognize its own staging roots. For `docker run`, use a stable, instance-specific `--hostname` (for example, `--hostname javinizer`). Give independent instances distinct application-state volumes and hostnames; roots from another host or an unverifiable owner remain untouched.

### Volume 2: Media Files (`/media`)

Your JAV library for scanning and organizing:
- Read-write access required for organize operations
- Can be any directory on your host

**Host mount**: `/path/to/your/jav-library:/media`

### Example Directory Structure

```
/Users/you/
├── javinizer-go/          # Project root
│   └── data/              # Application state (created by Docker)
│       ├── config.yaml
│       ├── javinizer.db
│       └── logs/
└── JAV/                   # Your media library
    ├── IPX-123.mp4
    └── ABW-456.mkv
```

**docker-compose.yml**:
```yaml
volumes:
  - ./data:/javinizer                         # Application state (relative path)
  - /Users/you/JAV:/media                     # Media files (absolute path)
```

---

## Configuration

### Environment Variables

The `environment` block in `docker-compose.yml` overrides values from `env_file`. The service sets these paths explicitly:

```yaml
environment:
  # Application home directory
  - JAVINIZER_HOME=/javinizer

  # Configuration file location
  - JAVINIZER_CONFIG=/javinizer/config.yaml

  # Database location
  - JAVINIZER_DB=/javinizer/javinizer.db

  # Log directory (applies only when logging.output includes a file target)
  - JAVINIZER_LOG_DIR=/javinizer/logs

  # Temp directory for file processing
  - JAVINIZER_TEMP_DIR=/javinizer/temp

  # Trusted CIDRs for the first-run /api/v1/auth/setup endpoint. In Docker the host
  # reaches the container via the bridge gateway, which is not localhost from
  # the container's view; without this, setup is only reachable from inside.
  - JAVINIZER_SETUP_TRUSTED_CIDRS=172.16.0.0/12

  # Timezone (affects log timestamps)
  - TZ=America/New_York
```

`JAVINIZER_LOG_DIR` only rewrites file paths already configured in `logging.output`.
If `logging.output` is only `stdout`/`stderr`, no log file will be created.

Examples:
- `logging.output: stdout` + `JAVINIZER_LOG_DIR=/javinizer/logs` -> container logs only
- `logging.output: "stdout,data/logs/javinizer.log"` + `JAVINIZER_LOG_DIR=/javinizer/logs` -> container logs + `/javinizer/logs/javinizer.log`

The [Dockerfile](../Dockerfile) sets `JAVINIZER_INIT_SERVER_HOST=0.0.0.0` and `JAVINIZER_INIT_ALLOWED_DIRECTORIES=/media` for new configurations. For existing configurations, check `server.host` and `api.security.allowed_directories` in `./data/config.yaml`. Use container paths, not host paths. A new bind mount does not grant API access by itself.

### Configuration File

Stop the service before editing `./data/config.yaml` on the host. Merge only the settings you need. Do not enable the example proxy without replacing its URL. `scrapers.priority` orders sources but does not enable a disabled scraper.

```yaml
server:
  host: "0.0.0.0"
  port: 8765

scrapers:
  priority: ["r18dev", "dmm"]

  # HTTP/SOCKS5 proxy configuration (optional).
  # Connection settings live under named profiles; a scraper selects one
  # with `profile:`. A top-level `url:` is rejected as a legacy field.
  proxy:
    enabled: true
    default_profile: "main"
    profiles:
      main:
        url: "http://proxy.example.com:8080"
        # username: ""   # Optional authentication
        # password: ""   # Optional authentication

output:
  # Destination for organize operations is configured at runtime
  # (e.g. `javinizer sort /media/input --dest /media/organized --dry-run` or via the Web UI/API),
  # not in config.yaml.
  folder_format: "<ID> [<STUDIO>] - <TITLE> (<YEAR>)"
  file_format: "<ID><IF:MULTIPART>-pt<PART></IF>"
```

For optional FlareSolverr support, remove the `ports` block from the `flaresolverr` service if only Javinizer needs access. Start it with `docker compose up -d flaresolverr`. Merge these settings into the existing `scrapers` section:

```yaml
scrapers:
  flaresolverr:
    enabled: true
    url: http://flaresolverr:8191/v1
  javlibrary:
    enabled: true
    use_flaresolverr: true
```

Start Javinizer again with `docker compose up -d javinizer`.

### Port Mapping

To use a different port, set `HOST_PORT` in `.env`:

```bash
HOST_PORT=9090
```

Recreate the service with `docker compose up -d javinizer`. Open `http://localhost:9090`. If the browser origin needs explicit access, add the exact origin to `api.security.allowed_origins`.

The container port must match `server.port`. If a persisted configuration still uses `8080`, set `CONTAINER_PORT=8080` in `.env` to update both the mapping and the Compose health check. This variable does not change the server itself.

---

## Development Mode

The `dev` profile adds `javinizer-dev`. Both services share the host port, media directory, and state mount by default. Do not run them together. Use an isolated checkout with test data and name the service explicitly:

```bash
docker compose --profile dev up --build javinizer-dev
```

The runtime image runs `javinizer web`. Mounting `web/frontend` alone does not enable hot reload. For live changes, run `make web-install` and `make web-dev` on the host. Open `http://localhost:5174` with the API on port `8765`.

---

## Troubleshooting

### Container Won't Start

Check logs:
```bash
docker compose logs
```

Common issues:
- **Port 8765 in use**: Set `HOST_PORT=9090` in `.env` file
- **Permission denied**: Ensure the `./data` directory is writable and check `PUID`/`PGID` (or legacy `USER_ID`/`GROUP_ID`) in `.env`
- **Volume mount failed**: Check that `MEDIA_PATH` in `.env` points to an existing directory

### Health Check Failing

Check the mapping with `docker compose ps`. Use the host port in the URL and verify that `CONTAINER_PORT` matches `server.port` inside the container:
```bash
curl -f http://localhost:8765/health
```

### Database Locked

Wait for active work to finish. Stop other processes that use this database, including the dev service or standalone CLI. If the lock persists, stop Javinizer and preserve the entire state directory. Never delete `javinizer.db-wal` or `javinizer.db-shm` to clear a lock. See [Database Issues](10-troubleshooting.md#database-issues).

### Viewing Container Internals

```bash
# Enter the running container
docker compose exec javinizer sh

# Check binary version
javinizer --version

# Check file permissions
ls -la /javinizer

# Check running processes
ps aux
```

### Reset Application State

For a clean diagnostic instance, stop the original service and use a separate checkout with an empty state directory and a test media folder. Keep the original state intact. A fresh database cannot restore authentication, saved mappings, history, or pending recovery records.

---

## Docker Commands Reference

### Image Management

```bash
# Show images used by this project
docker compose images
```

### Container Management

```bash
# List running containers
docker ps

# View container resource usage
docker stats javinizer

# View container filesystem changes
docker diff javinizer

# Show the current image ID
docker inspect --format '{{.Image}}' javinizer
```

### Logs and Debugging

```bash
# Follow logs in real-time
docker compose logs -f --tail=100

# View logs for specific timeframe
docker compose logs --since 30m

# View resource usage
docker compose stats

# Inspect health without displaying environment secrets
docker inspect --format '{{.State.Health.Status}}' javinizer
```

---

## Security Considerations

### Running as Non-Root User

The entrypoint normally starts as root, prepares the mounts, and runs the application via `su-exec` with the requested numeric IDs. The defaults are `1000:1000`. Choose a non-root account with access to the mounted files. Set `PUID` and `PGID` in `.env` and recreate the service.

An explicit Compose `user:` bypasses root setup when it specifies a non-root UID. Prepare the mount permissions on the host first. The entrypoint requires write access to `/javinizer` and warns if `/media` is read-only.

### Network Security

The default configuration binds to `0.0.0.0:8765` (all interfaces). For production:

1. **Use a reverse proxy** (nginx, Caddy) with HTTPS
2. **Restrict binding** to localhost:
   ```yaml
   ports:
     - "127.0.0.1:8765:8765"
   ```
3. **Complete first-run authentication setup** in Web UI (built-in single-user auth)

   In Docker the host connects through the bridge gateway, which is not
   localhost from the container's perspective. Set `JAVINIZER_SETUP_TRUSTED_CIDRS`
   in `.env` (default `172.16.0.0/12`) so the `/api/v1/auth/setup` endpoint accepts the
   request, or set `JAVINIZER_SETUP_SECRET` and send it as the `X-Setup-Secret`
   header on `POST /api/v1/auth/setup`. The secret overrides the IP check. The browser setup form does not send that header. Use an API client for secret-based setup. Limit trusted CIDRs to the actual gateway or trusted network. See [Available Variables](#available-variables).

---

## Production Deployment

### Recommended Setup

Start with the supplied service so you keep its hostname, state mount, environment, and health check. Replace its `image` and `ports` entries in place. For example, to pin this release behind a reverse proxy on the same host:

```yaml
services:
  javinizer:
    image: ghcr.io/javinizer/javinizer-go:v1.8.1
    ports:
      - "127.0.0.1:${HOST_PORT:-8765}:${CONTAINER_PORT:-8765}"
```

Keep `.env` and backups private. Validate the merged configuration with `docker compose config --quiet`. Start only the services you use.

---

## Deployment Targets

Javinizer supports multiple deployment methods:

### Docker (Recommended)

Docker deployment is the recommended approach for most users. Benefits:
- Isolated environment with all dependencies
- Consistent behavior across platforms
- Easy setup and teardown
- Volume management for persistent data
- Built-in health checks

**Docker Compose** is the primary deployment method documented in this guide.

### Standalone Binary

Javinizer can also run as a standalone binary without Docker. Pre-built binaries are available for:
- **Linux**: `amd64`, `arm64`
- **macOS**: `amd64`, `arm64` (Apple Silicon), `universal`
- **Windows**: `amd64`

Download from [GitHub Releases](https://github.com/javinizer/javinizer-go/releases).

**Advantages**:
- No Docker runtime required
- Lower resource overhead
- Direct filesystem access
- Faster startup time

**Considerations**:
- Release binaries include SQLite. Install external tools separately if needed.
- Your account needs permission to access application state and media.
- The CLI defaults to working-directory-relative paths. Use absolute paths for services.

For standalone binary deployment, see the [Getting Started Guide](./01-getting-started.md).

---

## Build Pipeline

Javinizer uses GitHub Actions for automated builds and releases.

### CI/CD Workflow

See the [release workflow](../.github/workflows/cli-release.yml).

**Triggers**:
- **Tag push**: Validates tags matching `v*`. A hyphenated suffix marks a prerelease.
- **Scheduled**: Checks at midnight UTC for release-related changes in the previous 24 hours. Skips the build if none qualify.
- **Manual**: Supports manual releases via workflow dispatch (stable, prerelease, or snapshot)

**Build Steps**:

1. **Prepare release metadata**:
   - Resolves version from `git describe --tags` via `scripts/version.sh`
   - Generates build metadata (version, commit SHA, build date)
   - Validates the version format. Tag pushes and manual non-snapshot builds must match the tracked version.

2. **Build web assets**:
   - Compiles SvelteKit frontend with Node.js 22
   - Bundles static assets for embedding in the binary

3. **Build binaries** (parallel jobs):
   - **Linux**: `amd64`, `arm64` (with cross-compilation toolchain)
   - **macOS**: `amd64`, `arm64`, and universal binary (lipo merge)
   - **Windows**: `amd64` with CGO support

4. **Build Docker images**:
   - Multi-architecture builds (`linux/amd64`, `linux/arm64`)
   - Pushes to GitHub Container Registry (`ghcr.io`)
   - Published images use a version tag. Stable releases also get `latest`, major, and minor tags. Nightly builds get `nightly` and `nightly-<commit>`.

5. **Create a GitHub release when enabled**:
   - Uploads all binary artifacts
   - Generates checksums (SHA256)
   - Auto-generates release notes from commit history

### Test Workflow

The [test workflow](../.github/workflows/test.yml) runs on pushes and pull requests targeting `master`, `main`, or `develop`. Changed paths determine which jobs run.

**Jobs**:
- **Unit Tests & Coverage**: Runs `go test ./...` with coverage reporting to Codecov
- **Race Detector**: Tests concurrent code with race detection enabled
- **Linting & Code Quality**: Runs `golangci-lint`, `go vet`, format checks, and an internal API file-size guardrail
- **Vulnerability Scan**: Runs `govulncheck` against the Go dependency graph
- **Unit Tests (Windows)**: Runs the unit test suite on Windows to catch platform-specific issues
- **Frontend Tests**: Runs the Vitest suite for the SvelteKit frontend
- **Build Verification**: Compiles binary and verifies embedded web UI
- **Docker Build**: Builds Docker image and verifies metadata
- **Fullstack E2E Tests** (`fullstack-e2e`): Runs a real browser → SvelteKit → Go API → worker pipeline (`make test-e2e-fullstack`)

**Coverage Threshold**: 75% minimum line coverage enforced (via `scripts/check_coverage.sh`)

### Release Types

| Type | Trigger | Example version | GHCR `latest` | GitHub release |
|------|---------|-----------------|---------------|----------------|
| Stable | Tag push or manual | `v1.8.1` | Yes, when published | Stable if enabled |
| Prerelease | Tag push or manual | `v1.8.1-rc.1` | No | Prerelease if enabled |
| Nightly | Scheduled or unversioned manual snapshot | `0.0.0-nightly.abc1234` | No | None |
| Versioned snapshot | Manual | `v1.8.1-snapshot.1` | No image push | None |

---

## Rollback Procedure

Stop writers and preserve the failed deployment, logs, database, and affected files. Do not start an older binary against newer state. If you cannot verify a compatible recovery point, keep the service stopped and investigate the failure.

### Docker Rollback

1. Stop the service with `docker compose stop javinizer`. Keep the current state intact.
2. In a separate location, restore the pre-upgrade Compose file, `.env`, and complete `./data` backup. Check that the media still matches that backup. Use an isolated copy for verification.
3. Pin the image to the matching release or recorded digest. Check the mount paths, hostname, and ports before starting.
4. Run `docker compose up -d javinizer`. Verify `docker compose exec javinizer javinizer version --short`, `docker compose logs javinizer`, and `curl -f http://localhost:8765/health` with the configured host port. Confirm the expected library and history before allowing writes.

### Standalone Binary Rollback

Stop the service normally. Verify the matching [release binary](01-getting-started.md#installation) in a separate location. Use only the corresponding pre-upgrade configuration, database, and media snapshot. Check `JAVINIZER_CONFIG`, `JAVINIZER_DB`, and the working directory before startup.

### Database Compatibility

Startup migrations can change the database. Older versions may ignore safety records for pending publication or Undo. Do not mix versions, clear recovery markers, or substitute an older database for a newer media tree. See [resident publication reconciliation](10-troubleshooting.md#resident-publication-reconciliation-is-pending).

### Rollback Decision Matrix

| Issue | First action |
|-------|--------------|
| Startup failure | Inspect logs, mount access, and port mapping before changing versions. |
| Database corruption or incomplete publication | Preserve state and affected files. Follow [database troubleshooting](10-troubleshooting.md#database-issues). |
| Performance regression | Check resource use and configuration before considering a matched restore. |
| Security vulnerability | Check for a patched release before selecting a version. |

---

## Monitoring

Javinizer does not currently include built-in monitoring or observability integrations (e.g., Sentry, Datadog, Prometheus, OpenTelemetry).

### Current Observability Features

**Health Checks**:
- HTTP endpoint: `/health`
- Returns `200 OK` when the API server is running
- Integrated with Docker health check in `docker-compose.yml`

**Logging**:
- Text logs by default to stdout and `/javinizer/logs/javinizer.log`. Set `logging.format: json` for JSON output.
- Configurable log levels: `debug`, `info`, `warn`, `error`
- Log file output via `logging.output` configuration
- Container logs accessible via `docker compose logs`

**Metrics**:
- No built-in metrics collection
- No Prometheus endpoint
- No performance counters exposed

### Recommended Monitoring Setup

For production deployments, consider adding external monitoring:

**Application Performance Monitoring (APM)**:
- Integrate a Go APM library (e.g., OpenTelemetry, Datadog) for tracing
- Add instrumentation to key functions (scraper execution, database queries)
- Export traces to an observability platform

**Log Aggregation**:
- Forward container logs to a centralized logging platform (ELK, Loki, CloudWatch)
- Use log forwarding agents (Promtail, Fluentd, Filebeat)
- Configure structured logging for better parsing

**Uptime Monitoring**:
- Monitor the `/health` endpoint with external tools
- Set up alerts for service unavailability
- Consider Uptime Kuma, Pingdom, or cloud provider health checks

**Resource Monitoring**:
- Use Docker stats: `docker stats javinizer`
- Monitor container resource usage (CPU, memory, disk I/O)
- Set up resource alerts for abnormal usage patterns

---

## Next Steps

- [Configuration Guide](./02-configuration.md) - Detailed configuration options
- [CLI Usage](./03-cli-reference.md) - Command-line interface reference
- [API Documentation](http://localhost:8765/docs) - REST API reference (when running)

---

## Support

- **Issues**: [GitHub Issues](https://github.com/javinizer/javinizer-go/issues)
- **Discussions**: [GitHub Discussions](https://github.com/javinizer/javinizer-go/discussions)
