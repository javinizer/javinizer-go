#!/usr/bin/env bash
set -e

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; BLUE='\033[0;34m'; BOLD='\033[1m'; NC='\033[0m'
FAILED_JOBS=()

section() { echo -e "\n${BLUE}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n$1\n━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${NC}\n"; }
run_check() {
    local label="$1" ok="$2" fail="$3" name="$4"; shift 4
    echo -e "${YELLOW}→ ${label}...${NC}"
    if "$@"; then echo -e "${GREEN}✓ ${ok}${NC}"; else echo -e "${RED}✗ ${fail}${NC}"; FAILED_JOBS+=("$name"); fi
    echo ""
}

echo -e "\n${BOLD}========================================\n  Simulating GitHub Actions CI Locally\n========================================${NC}"

section "Job 1/7: Unit Tests & Coverage"
run_check "Downloading dependencies" "Dependencies downloaded" "Failed to download dependencies" "Unit Tests - Dependencies" go mod download
run_check "Running unit tests" "Unit tests passed" "Unit tests failed" "Unit Tests - Tests" go test -v ./...

echo -e "${YELLOW}→ Generating coverage report...${NC}"
COVERAGE_LOG=$(mktemp)
if make coverage > "$COVERAGE_LOG" 2>&1; then
    echo -e "${GREEN}✓ Coverage report generated${NC}"
else
    echo -e "${RED}✗ Failed to generate coverage${NC}"
    tail -20 "$COVERAGE_LOG"
    FAILED_JOBS+=("Unit Tests - Coverage")
fi
rm -f "$COVERAGE_LOG"; echo ""

echo -e "${YELLOW}→ Checking coverage threshold (75%)...${NC}"
./scripts/check_coverage.sh 75 coverage.out || FAILED_JOBS+=("Unit Tests - Coverage Threshold")
echo ""

section "Job 2/7: Race Detector Tests"
run_check "Running race detector on concurrent packages" "Race detector tests passed" "Race detector found issues" "Race Tests" make test-race

section "Job 3/7: Linting & Code Quality"
run_check "Running go vet" "go vet passed" "go vet found issues" "Lint - go vet" make vet
if command -v golangci-lint >/dev/null 2>&1; then
    run_check "Running golangci-lint" "golangci-lint passed" "golangci-lint found issues" "Lint - golangci-lint" make lint
else
    echo -e "${YELLOW}⚠ golangci-lint not installed (skipping: brew install golangci-lint)${NC}\n"
fi
echo -e "${YELLOW}→ Checking code formatting...${NC}"
UNFORMATTED=$(gofmt -l . 2>&1)
if [ -z "$UNFORMATTED" ]; then
    echo -e "${GREEN}✓ Code is properly formatted${NC}"
else
    echo -e "${RED}✗ Code is not formatted. Run 'make fmt'${NC}\n$UNFORMATTED"
    FAILED_JOBS+=("Lint - Formatting")
fi

section "Job 4/7: Vulnerability Scan"
echo -e "${YELLOW}→ Running govulncheck...${NC}"
if command -v govulncheck >/dev/null 2>&1; then
    govulncheck ./... && echo -e "${GREEN}✓ govulncheck passed — no known vulnerabilities${NC}" || { echo -e "${RED}✗ govulncheck found vulnerabilities${NC}"; FAILED_JOBS+=("Vulnerability Scan"); }
elif go run golang.org/x/vuln/cmd/govulncheck@latest ./...; then
    echo -e "${GREEN}✓ govulncheck passed — no known vulnerabilities${NC}"
else
    echo -e "${YELLOW}⚠ govulncheck unavailable (skipping)${NC}"
fi

section "Job 5/7: Frontend Tests"
if command -v node >/dev/null 2>&1; then
    run_check "Installing frontend dependencies" "Frontend dependencies installed" "Failed to install frontend dependencies" "Frontend Tests - Dependencies" bash -c "cd web/frontend && npm ci"
    run_check "Running frontend tests (vitest)" "Frontend tests passed" "Frontend tests failed" "Frontend Tests" bash -c "cd web/frontend && npm run test"
else
    echo -e "${YELLOW}⚠ Node.js unavailable (skipping frontend tests)${NC}"
fi

section "Job 6/7: Build Verification"
echo -e "${YELLOW}→ Building CLI binary...${NC}"
if make build > /dev/null 2>&1; then
    echo -e "${GREEN}✓ Build successful${NC}"
    [ -f bin/javinizer ] && echo -e "${GREEN}✓ Binary created: bin/javinizer${NC}" || { echo -e "${RED}✗ Binary not found at bin/javinizer${NC}"; FAILED_JOBS+=("Build - Binary Missing"); }
else
    echo -e "${RED}✗ Build failed${NC}"; FAILED_JOBS+=("Build")
fi

section "Job 7/7: Docker Build Verification"
if command -v docker >/dev/null 2>&1 && docker version >/dev/null 2>&1; then
    DOCKER_LOG=$(mktemp)
    echo -e "${YELLOW}→ Building Docker image...${NC}"
    if docker build --build-arg VERSION="$(./scripts/version.sh)" --build-arg COMMIT="local" --build-arg BUILD_DATE="$(date -u '+%Y-%m-%dT%H:%M:%SZ')" -t javinizer:ci-local . > "${DOCKER_LOG}" 2>&1; then
        echo -e "${GREEN}✓ Docker build passed${NC}"
    else
        echo -e "${RED}✗ Docker build failed${NC}"; tail -20 "${DOCKER_LOG}"; FAILED_JOBS+=("Docker Build")
    fi
    rm -f "${DOCKER_LOG}"
    if [ ${#FAILED_JOBS[@]} -eq 0 ]; then
        run_check "Verifying Docker image version output" "Docker image version output verified" "Docker image version verification failed" "Docker Version Verification" docker run --rm --entrypoint /usr/local/bin/javinizer javinizer:ci-local version --short
    fi
else
    echo -e "${YELLOW}⚠ Docker unavailable (skipping Docker build verification)${NC}"
fi

echo -e "\n${BOLD}========================================\n  CI Simulation Summary\n========================================${NC}\n"
if [ ${#FAILED_JOBS[@]} -eq 0 ]; then
    echo -e "${GREEN}${BOLD}✓ All checks passed!${NC}\n${GREEN}Your code is ready to push to GitHub${NC}\n"
    exit 0
fi
echo -e "${RED}${BOLD}✗ ${#FAILED_JOBS[@]} check(s) failed:${NC}"
for job in "${FAILED_JOBS[@]}"; do echo -e "${RED}  - ${job}${NC}"; done
echo -e "\n${YELLOW}Fix these issues before pushing to GitHub${NC}\n"
exit 1
