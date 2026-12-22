#!/usr/bin/env bash
set -e

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; BLUE='\033[0;34m'; NC='\033[0m'
echo -e "${BLUE}Validating config synchronization...${NC}\n"

[[ -f "configs/config.yaml.example" ]] || { echo -e "${RED}✗ configs/config.yaml.example not found${NC}"; exit 1; }
[[ -f "internal/config/defaults.go" ]] || { echo -e "${RED}✗ internal/config/defaults.go not found${NC}"; exit 1; }

echo -e "${BLUE}[1/3] Running drift detection test...${NC}"
if ! go test -short -run TestDefaultConfigMatchesExample ./internal/config/... 2>&1; then
    echo -e "${RED}✗ Drift detection test failed${NC}\n${YELLOW}Run 'go test -v -run TestDefaultConfigMatchesExample ./internal/config/...' for details.${NC}"
    exit 1
fi
echo -e "${GREEN}✓ Drift detection test passed${NC}\n"

echo -e "${BLUE}[2/3] Validating config.yaml.example YAML syntax...${NC}"
if command -v python3 &> /dev/null; then
    python3 -c "import yaml; yaml.safe_load(open('configs/config.yaml.example'))" 2>&1 || { echo -e "${RED}✗ config.yaml.example is not valid YAML${NC}"; exit 1; }
    echo -e "${GREEN}✓ YAML syntax OK${NC}\n"
else
    echo -e "${YELLOW}⚠ Skipping YAML validation (python3 not available)${NC}\n"
fi

echo -e "${BLUE}[3/3] Checking for hardcoded config values in scrapers...${NC}"
DRIFT_ISSUES=""
detect_hardcoded_in_struct() {
    awk -v field="$1" '
    BEGIN { in_struct = 0; brace_depth = 0 }
    /ScraperSettings\s*\{/ || /\&models\.ScraperSettings\s*\{/ { in_struct = 1; brace_depth = 1; next }
    in_struct && /\{/ { brace_depth++ }
    in_struct && /\}/ { if (--brace_depth == 0) in_struct = 0 }
    in_struct {
        pattern = field ":[[:space:]]*[0-9]+"
        if ($0 ~ pattern && $0 !~ /settings\./ && $0 !~ /resolved/ && $0 !~ /cfg\./) print FILENAME ":" NR ":" $0
    }' "$2"
}

for file in $(find internal/scraper -name "*.go" ! -name "*_test.go" ! -name "module.go" 2>/dev/null); do
    for field in Timeout RetryCount RateLimit; do
        result=$(detect_hardcoded_in_struct "$field" "$file" 2>/dev/null)
        [[ -n "$result" ]] && DRIFT_ISSUES+="${result}\n"
    done
done

TIME_DURATION_ISSUES=$(grep -rn --include="*.go" --exclude="*_test.go" --exclude="module.go" \
    -E 'Timeout:\s*[0-9]+\s*\*\s*time\.' internal/scraper/ 2>/dev/null | grep -v 'settings\.Timeout' | grep -v 'resolvedTimeout' || true)
[[ -n "$TIME_DURATION_ISSUES" ]] && DRIFT_ISSUES+="Time.Duration hardcoded Timeout:\n${TIME_DURATION_ISSUES}\n"

if [[ -n "$DRIFT_ISSUES" ]]; then
    echo -e "${RED}✗ Runtime config drift detected!${NC}\n$DRIFT_ISSUES"
    echo -e "${YELLOW}Fix: Pass settings.Timeout, settings.RetryCount, settings.RateLimit instead of hardcoding.${NC}"
    exit 1
fi
echo -e "${GREEN}✓ No hardcoded config values detected${NC}\n"
echo -e "${GREEN}========================================\nConfig synchronization validation passed!\n========================================${NC}"
exit 0
