# Docker Deployment Guide

This guide explains how to deploy Javinizer using Docker and Docker Compose.

## Table of Contents

- [Quick Start](#quick-start)
- [Prerequisites](#prerequisites)
- [Building the Image](#building-the-image)
- [Running with Docker Compose](#running-with-docker-compose)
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

The fastest way to get Javinizer running:

```bash
# 1. Clone the repository
git clone https://github.com/javinizer/javinizer-go.git
cd javinizer-go

# 2. Configure environment variables
cp .env.example .env
# Edit .env to set your PUID, PGID, and MEDIA_PATH

# 3. Run with Docker Compose (pulls the pre-built image from GHCR)
docker compose up -d

# 4. Access the web UI
open http://localhost:8765
```

To build the image locally instead of pulling the pre-built one, see [Building the Image](#building-the-image).

---

## Prerequisites

- **Docker**: 20.10+ ([Install Docker](https://docs.docker.com/get-docker/))
- **Docker Compose**: 2.0+ (included with Docker Desktop)
- **Disk Space**: ~1 GB free for the runtime image (it bundles Chromium for browser automation) plus space for your JAV library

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
2. **Stage 2 (go-builder)**: Compiles the Go binary with CGO SQLite support (`golang:1.26-alpine`)
3. **Stage 3 (runtime)**: `alpine:3.21` runtime image bundling Chromium (for browser automation), its font libraries (`nss`, `freetype`, `harfbuzz`, `ttf-freefont`), SQLite, and `su-exec`. Chromium and its supporting libraries are the largest dependencies, so the runtime image is several hundred MB uncompressed — allocate disk accordingly.

**Build time**: ~2-3 minutes on modern hardware

---

## Running with Docker Compose

### Basic Usage

The `docker-compose.yml` provides a production-ready setup:

```bash
# Start the container
docker compose up -d

# View logs
docker compose logs -f

# Stop the container
docker compose down

# Restart the container
docker compose restart
```

### Updating the Application

```bash
# Pull the latest image from GHCR
docker compose pull

# Restart with the new image
docker compose up -d
```

If you build locally (the `build:` section enabled in `docker-compose.yml`), use `docker compose build` instead of `docker compose pull`.

---

## Configuration with .env File

Javinizer uses a `.env` file to configure Docker Compose variables. This makes it easy to customize your deployment without editing `docker-compose.yml`.

### Setup

1. **Copy the example env file**:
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
   docker compose up -d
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
| `TZ` | Timezone (IANA format) | UTC | No |
| `UMASK` | File creation mask (e.g. `002`, `022`); overrides `config.yaml` | `002` | No |
| `LOG_LEVEL` | Log verbosity (`debug`, `info`, `warn`, `error`); overrides `config.yaml` | `info` | No |
| `JAVINIZER_TEMP_DIR` | Temp directory for file processing | `/javinizer/temp` | No |
| `JAVINIZER_SETUP_TRUSTED_CIDRS` | Trusted CIDRs for the first-run `/auth/setup` endpoint (Docker bridge gateway) | `172.16.0.0/12` | No |
| `JAVINIZER_PROXY_TRUSTED_CIDRS` | Trusted CIDRs or IPs allowed for private/LAN proxy endpoints during Web UI proxy tests (e.g. `192.168.1.0/24,172.16.0.0/12`) | _(unset)_ | No |
| `JAVINIZER_SETUP_SECRET` | Bootstrap secret sent as `X-Setup-Secret` header for `/auth/setup` (takes precedence over the CIDR check) | _(unset)_ | No |
| `FLARESOLVERR_HOST_PORT` | Host port for the optional FlareSolverr service | 8191 | No |
| `FLARESOLVERR_LOG_LEVEL` | FlareSolverr log verbosity | `info` | No |
| `FLARESOLVERR_LOG_HTML` | Log FlareSolverr HTML responses | `false` | No |
| `FLARESOLVERR_CAPTCHA_SOLVER` | FlareSolverr captcha solver | `none` | No |

### Alternative: Command-Line Variables

You can also set variables on the command line (overrides `.env`):

```bash
PUID=$(id -u) PGID=$(id -g) docker compose up -d
```

---

## Volume Structure

Javinizer uses a **2-volume architecture**:

### Volume 1: Application State (`/javinizer`)

Contains all application data:
- `config.yaml` - Configuration file
- `javinizer.db` - SQLite database (cached metadata)
- `logs/` - Application logs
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

Configure via the `.env` file (recommended) or directly in `docker-compose.yml`:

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

  # Trusted CIDRs for the first-run /auth/setup endpoint. In Docker the host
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

**Note**: The media directory mounted at `/media` is automatically detected and added to allowed directories. No additional configuration needed.

### Configuration File

Edit `./data/config.yaml` on the host:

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
  # (e.g. `javinizer sort --dest /media/organized` or via the Web UI/API),
  # not in config.yaml.
  folder_format: "<ID> [<STUDIO>] - <TITLE> (<YEAR>)"
  file_format: "<ID><IF:MULTIPART>-pt<PART></IF>"
```

**Changes take effect** after restarting the container:
```bash
docker compose restart
```

### Port Mapping

To use a different port, set `HOST_PORT` in `.env`:

```bash
HOST_PORT=9090
```

Or edit `docker-compose.yml` directly:

```yaml
ports:
  - "9090:8765"  # Access at http://localhost:9090
```

---

## Development Mode

For frontend development with live reload:

```bash
# Start development container
docker compose --profile dev up

# Changes to web/frontend/ will trigger hot reload
```

This mounts the frontend source directory into the container for live development.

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

The health check endpoint is `/health`. Test manually:
```bash
curl http://localhost:8765/health
```

### Database Locked

If SQLite database is locked:
```bash
# Stop container
docker compose down

# Remove lock file
rm ./data/javinizer.db-shm ./data/javinizer.db-wal

# Restart
docker compose up -d
```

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

To start fresh (⚠️ **deletes all cached metadata**):
```bash
# Stop container
docker compose down

# Remove application state
rm -rf ./data

# Restart (will create fresh state)
docker compose up -d
```

---

## Docker Commands Reference

### Image Management

```bash
# List images
docker images javinizer

# Remove old images
docker rmi javinizer:old-tag

# Prune unused images
docker image prune
```

### Container Management

```bash
# List running containers
docker ps

# View container resource usage
docker stats javinizer

# View container filesystem changes
docker diff javinizer

# Export container filesystem
docker export javinizer > javinizer-backup.tar
```

### Logs and Debugging

```bash
# Follow logs in real-time
docker compose logs -f --tail=100

# View logs for specific timeframe
docker compose logs --since 30m

# View resource usage
docker compose stats

# Inspect container
docker inspect javinizer
```

---

## Security Considerations

### Running as Non-Root User

The container runs as user `javinizer` for security. By default, the user is created with UID 1000 and GID 1000, but this can be customized to match your host user.

**Recommended method**: Use the `.env` file (see [Configuration with .env File](#configuration-with-env-file)):
```bash
# In .env file:
PUID=1000      # Get with: id -u
PGID=1000      # Get with: id -g
```

**Alternative**: Set via command line:
```bash
PUID=$(id -u) PGID=$(id -g) docker compose up -d
```

**Why this matters**: Matching the container UID/GID to your host user prevents permission issues when the container writes to mounted volumes (`./data` and `/media`). Without this, you may see "permission denied" errors or files owned by the wrong user.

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
   in `.env` (default `172.16.0.0/12`) so the `/auth/setup` endpoint accepts the
   request, or set `JAVINIZER_SETUP_SECRET` and send it as the `X-Setup-Secret`
   header. See [Available Variables](#available-variables).

---

## Production Deployment

### Recommended Setup

```yaml
services:
  javinizer:
    build:
      context: .
      dockerfile: Dockerfile
      args:
        - USER_ID=${PUID:-${USER_ID:-1000}}   # Match host user for permissions
        - GROUP_ID=${PGID:-${GROUP_ID:-1000}}
    image: javinizer:latest
    container_name: javinizer
    restart: unless-stopped

    ports:
      - "127.0.0.1:8765:8765"  # Localhost only

    volumes:
      - ./data:/javinizer
      - /mnt/media/jav:/media  # Read-write for organize operations

    environment:
      - TZ=UTC
      - LOG_LEVEL=info  # Reduce log verbosity (overrides config.yaml)

    healthcheck:
      interval: 30s
      timeout: 3s
      retries: 3
      start_period: 10s

    # Resource limits
    deploy:
      resources:
        limits:
          cpus: '2.0'
          memory: 1G
        reservations:
          cpus: '0.5'
          memory: 256M
```

**Usage**:
```bash
# Set user/group to match your host user
PUID=$(id -u) PGID=$(id -g) docker compose up -d
```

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
- Requires manual dependency management (SQLite libraries)
- User must manage permissions manually
- No automatic health checks
- Configuration and database paths must be configured explicitly

For standalone binary deployment, see the [Getting Started Guide](./01-getting-started.md).

---

## Build Pipeline

Javinizer uses GitHub Actions for automated builds and releases.

### CI/CD Workflow

The build pipeline is defined in `.github/workflows/cli-release.yml`:

**Triggers**:
- **Tag push**: Creates stable releases when tags matching `v*` are pushed (e.g., `v1.2.3`)
- **Scheduled**: Builds nightly snapshots daily at midnight UTC
- **Manual**: Supports manual releases via workflow dispatch (stable, prerelease, or snapshot)

**Build Steps**:

1. **Prepare release metadata**:
   - Resolves version from `git describe --tags` via `scripts/version.sh`
   - Generates build metadata (version, commit SHA, build date)
   - Validates version format and matches tracked version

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
   - Tags: version-specific, `latest` (stable releases), `nightly` (nightly builds)

5. **Create GitHub release**:
   - Uploads all binary artifacts
   - Generates checksums (SHA256)
   - Auto-generates release notes from commit history

### Test Workflow

The test workflow (`.github/workflows/test.yml`) runs on every push and pull request:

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

| Type | Trigger | Version Format | Latest Tag | Prerelease |
|------|---------|----------------|------------|------------|
| Stable | Tag push `v*` (e.g., `v1.2.3`) or manual dispatch | `vX.Y.Z` | ✅ | No |
| Prerelease | Manual dispatch | `vX.Y.Z-rc.N` (e.g., `v1.2.3-rc.1`) | ✅ | Yes |
| Nightly | Scheduled (midnight UTC) | `0.0.0-nightly.<7-char-commit>` (e.g., `0.0.0-nightly.abc1234`) | No | Yes |
| Snapshot | Manual dispatch | User-supplied (e.g., `v1.2.3-snapshot.1`); if no version is given, a nightly is produced | No | Yes |

---

## Rollback Procedure

If a deployment encounters issues, you can revert to a previous version:

### Docker Rollback

1. **Stop the current container**:
   ```bash
   docker compose down
   ```

2. **Identify the previous image version**:
   ```bash
   # List available images
   docker images | grep javinizer
   
   # Or check GitHub releases for previous versions
   # https://github.com/javinizer/javinizer-go/releases
   ```

3. **Redeploy the previous version**:
   ```bash
   # Option 1: Pin a specific version tag in docker-compose.yml
   # Edit the `image:` line to the desired version, e.g.:
   #   image: ghcr.io/javinizer/javinizer-go:v1.2.3
   docker compose pull
   docker compose up -d
   
   # Option 2: Build from a previous Git tag
   # Enable the `build:` section in docker-compose.yml (comment out `image:`), then:
   git checkout v1.2.3
   docker compose build
   docker compose up -d
   git checkout main  # Return to the main branch
   ```

4. **Verify the rollback**:
   ```bash
   # Check container version
   docker compose exec javinizer javinizer --version
   
   # Verify web UI is accessible
   curl http://localhost:8765/health
   ```

### Standalone Binary Rollback

1. **Download the previous binary** from [GitHub Releases](https://github.com/javinizer/javinizer-go/releases)

2. **Stop the current service**:
   ```bash
   # If running as a service
   sudo systemctl stop javinizer
   
   # Or kill the process directly
   pkill javinizer
   ```

3. **Replace the binary**:
   ```bash
   # Backup current binary
   cp /usr/local/bin/javinizer /usr/local/bin/javinizer.backup
   
   # Replace with a previous version (release assets are bare binaries,
   # downloaded ready-to-run — just make it executable before moving).
   # Pin a specific tag in the URL, e.g.:
   #   curl -L -o javinizer-linux-amd64 https://github.com/javinizer/javinizer-go/releases/download/v1.2.3/javinizer-linux-amd64
   chmod +x javinizer-linux-amd64
   sudo mv javinizer-linux-amd64 /usr/local/bin/javinizer
   sudo chmod +x /usr/local/bin/javinizer
   ```

4. **Restart the service**:
   ```bash
   sudo systemctl start javinizer
   ```

### Database Compatibility

**Note**: Database and configuration files are typically backward-compatible across minor versions. However:
- Major version jumps may require database migration
- Always backup `./data/` directory before rollback
- Check release notes for breaking changes
- **Port change (v1.2+)**: The default server port changed from 8080 → 8765. If you have a persisted `config.yaml` in `./data/` from an older release, it still contains `port: 8080` and the container will bind 8080 (not 8765). Update the port mapping in `docker-compose.yml` to match, or edit `./data/config.yaml` to set `port: 8765` and restart.

### Rollback Decision Matrix

| Issue Type | Rollback Action | Alternative |
|------------|-----------------|-------------|
| Application crash | Rollback binary/image | Fix forward if simple bug |
| Database corruption | Restore from backup | Export/import metadata |
| Performance regression | Rollback to previous version | Tune configuration |
| Security vulnerability | Upgrade to patched version | Apply workaround config |

---

## Monitoring

Javinizer does not currently include built-in monitoring or observability integrations (e.g., Sentry, Datadog, Prometheus, OpenTelemetry).

### Current Observability Features

**Health Checks**:
- HTTP endpoint: `/health`
- Returns `200 OK` when the API server is running
- Integrated with Docker health check in `docker-compose.yml`

**Logging**:
- Structured JSON logging to stdout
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

**Future Enhancements**:
Monitoring capabilities may be added in future releases. Track progress on GitHub issues labeled with `monitoring` or `observability`.

---

## Next Steps

- [Configuration Guide](./02-configuration.md) - Detailed configuration options
- [CLI Usage](./03-cli-reference.md) - Command-line interface reference
- [API Documentation](http://localhost:8765/docs) - REST API reference (when running)

---

## Support

- **Issues**: [GitHub Issues](https://github.com/javinizer/javinizer-go/issues)
- **Discussions**: [GitHub Discussions](https://github.com/javinizer/javinizer-go/discussions)
