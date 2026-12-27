//go:build live

package live_e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var binaryPath string

func TestMain(m *testing.M) {
	if os.Getenv("JAVINIZER_LIVE_E2E") != "true" {
		fmt.Fprintln(os.Stderr, "live_e2e: skipping (set JAVINIZER_LIVE_E2E=true)")
		os.Exit(0)
	}
	tmp, err := os.MkdirTemp("", "javinizer-live-e2e-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "live_e2e: mkdir temp: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmp)
	if binaryPath = os.Getenv("JAVINIZER_E2E_BIN"); binaryPath == "" {
		binaryPath = filepath.Join(tmp, "javinizer")
		cmd := exec.Command("go", "build", "-o", binaryPath, "./cmd/javinizer")
		cmd.Dir = repoRoot()
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "live_e2e: go build failed: %v\n%s\n", err, out)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

func repoRoot() string {
	src, err := filepath.Abs(".")
	if err != nil {
		panic(err)
	}
	return filepath.Join(src, "..", "..", "..")
}

var scraperFixtures = map[string]string{
	"r18dev": "SSIS-123", "javlibrary": "IPX-535", "javbus": "ABW-013", "javdb": "SONE-267",
	"mgstage": "ABW-102", "jav321": "STARS-136", "javstash": "DASS-643", "libredmm": "ROYD-191",
	"dmm": "SONE-267", "caribbeancom": "120614-753", "fc2": "FC2-PPV-4761557", "tokyohot": "n0814",
	"dlgetchu": "4039134", "aventertainment": "1PON-020326-001", "libredmm_fc2": "FC2-PPV-4761557",
}

var pendingFixtures = map[string]bool{"libredmm_fc2": true}

type invariant struct {
	desc  string
	check func(string) bool
}

func rowMatches(label, pattern, desc string) invariant {
	re := regexp.MustCompile(pattern)
	return invariant{desc, func(out string) bool { return re.MatchString(extractRow(out, label)) }}
}

func rowPresent(label, desc string) invariant {
	return invariant{desc, func(out string) bool { return extractRow(out, label) != "" }}
}

func screenshotsMatch(pattern, desc string) invariant {
	re := regexp.MustCompile(pattern)
	return invariant{desc, func(out string) bool {
		urls := extractScreenshotURLs(out)
		return len(urls) > 0 && !slices.ContainsFunc(urls, func(u string) bool { return !re.MatchString(u) })
	}}
}

var scraperInvariants = map[string][]invariant{
	"r18dev": {
		rowPresent("Cover URL", "Cover URL present (#75/#18)"),
		rowMatches("Cover URL", `^https://(pics\.dmm\.co\.jp|awsimgsrc\.dmm\.com|r18\.dev)/.*\.(jpg|jpeg)`, "Cover URL is DMM/r18 image (#75/#18)"),
		rowMatches("Sources", `r18dev`, "Sources includes r18dev (#75/#18)"),
		rowMatches("Translations", `Japanese`, "Translations includes Japanese (#1)"),
	},
	"dmm": {
		rowMatches("Cover URL", `^https://pics\.dmm\.co\.jp/.*(pl|ps)\.jpg$`, "Cover URL is DMM jacket (#37/#31)"),
		rowMatches("Poster URL", `ps\.jpg$`, "Poster URL is ps.jpg (#37/#31)"),
		screenshotsMatch(`jp-\d+\.jpg$`, "Screenshots use jp-N.jpg (#23)"),
		rowMatches("Sources", `dmm`, "Sources includes dmm"),
	},
	"caribbeancom": {
		rowMatches("ID", `^120614-753$`, "ID matches input (#20)"),
		rowMatches("Cover URL", `caribbeancom\.com/moviepages/120614-753/images/l`, "Cover URL is canonical cover (#20)"),
		rowMatches("Sources", `caribbeancom`, "Sources includes caribbeancom (#20)"),
	},
	"libredmm": {rowPresent("Cover URL", "Cover URL present (#22)"), rowMatches("Sources", `libredmm`, "Sources includes libredmm (#22)")},
}

type scraperResult struct {
	Scraper string        `json:"scraper"`
	ID      string        `json:"id"`
	Pass    bool          `json:"pass"`
	Latency time.Duration `json:"latency_ms"`
	Error   string        `json:"error,omitempty"`
	Title   string        `json:"title,omitempty"`
}

func TestLive_Scrapers(t *testing.T) {
	configPath := os.Getenv("JAVINIZER_CONFIG")
	if configPath == "" {
		configPath = filepath.Join(repoRoot(), "configs", "config.yaml")
	}
	dbPath := filepath.Join(t.TempDir(), "live-e2e.db")
	var results []scraperResult
	names := make([]string, 0, len(scraperFixtures))
	for name := range scraperFixtures {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		id := scraperFixtures[name]
		t.Run(name, func(t *testing.T) {
			if pendingFixtures[name] {
				t.Skipf("%s: no verified fixture ID", name)
			}
			start := time.Now()
			out, code := runBin(t, 90*time.Second, map[string]string{"JAVINIZER_CONFIG": configPath, "JAVINIZER_DB": dbPath}, "scrape", "--scrapers", name, "--force", id)
			latency := time.Since(start)
			title, pass := extractRow(out, "Title"), code == 0
			var invFailures []string
			if pass {
				for _, inv := range scraperInvariants[name] {
					if !inv.check(out) {
						invFailures = append(invFailures, inv.desc)
					}
				}
				pass = len(invFailures) == 0
			}
			res := scraperResult{Scraper: name, ID: id, Pass: pass, Latency: latency, Title: title}
			switch {
			case len(invFailures) > 0:
				res.Error = fmt.Sprintf("%d invariant(s) failed: %s", len(invFailures), strings.Join(invFailures, "; "))
				t.Errorf("%s invariant failures:\n  - %s\n%s", name, strings.Join(invFailures, "\n  - "), out)
			case !pass:
				res.Error = diagnoseFailure(code, out)
				t.Errorf("%s scrape failed (exit %d): %s\n%s", name, code, res.Error, out)
			default:
				t.Logf("%s ✓  %s  (%.1fs)", name, truncate(title, 60), latency.Seconds())
			}
			results = append(results, res)
		})
	}
	if os.Getenv("JAVINIZER_LIVE_E2E_JSON") == "true" {
		t.Run("Summary_JSON", func(t *testing.T) { data, _ := json.MarshalIndent(results, "", "  "); fmt.Println(string(data)) })
		return
	}
	t.Run("Summary", func(t *testing.T) {
		passed := 0
		for _, r := range results {
			if r.Pass {
				passed++
			}
		}
		fmt.Printf("\n=== Live E2E Summary: %d/%d scrapers passed ===\n", passed, len(results))
		for _, r := range results {
			fmt.Printf("  %s %-16s %6.1fs  %s %s\n", map[bool]string{true: "✓", false: "✗"}[r.Pass], r.Scraper, r.Latency.Seconds(), r.Title, r.Error)
		}
	})
}

func runBin(t *testing.T, timeout time.Duration, overrides map[string]string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); overrides[k] == "" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for k, v := range overrides {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return buf.String(), ee.ExitCode()
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			fmt.Fprintf(&buf, "\n[timeout: exceeded %s]", timeout)
		}
		return buf.String(), 124
	}
	return buf.String(), 0
}

func extractRow(out, label string) string {
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.TrimSpace(k) == label {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func extractScreenshotURLs(out string) []string {
	var urls []string
	in := false
	for _, line := range strings.Split(out, "\n") {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "Screenshots") {
			in = true
			continue
		}
		if in && !strings.HasPrefix(s, "[") {
			break
		}
		if in {
			if _, rest, ok := strings.Cut(s, "]"); ok {
				urls = append(urls, strings.TrimSpace(rest))
			}
		}
	}
	return urls
}

func diagnoseFailure(code int, out string) string {
	if code == 124 {
		return "timeout"
	}
	for lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) > 0; lines = lines[:len(lines)-1] {
		if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
			return fmt.Sprintf("exit %d: %s", code, truncate(l, 200))
		}
	}
	return fmt.Sprintf("exit %d (no output)", code)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func TestLive_UpgradeCheck_RealGitHubAPI(t *testing.T) {
	out, code := runBin(t, 30*time.Second, map[string]string{"JAVINIZER_DB": filepath.Join(t.TempDir(), "upgrade-check.db")}, "upgrade", "--check")
	low := strings.ToLower(out)
	if code != 0 && (strings.Contains(low, "rate limit") || (strings.Contains(low, "403") && strings.Contains(low, "github"))) {
		t.Skip("GitHub API rate-limited")
	}
	if code != 0 {
		t.Fatalf("upgrade --check failed (exit %d): %s\n%s", code, diagnoseFailure(code, out), out)
	}
	if !strings.Contains(out, "Checking for") && !strings.Contains(out, "latest") {
		t.Errorf("upgrade --check output missing release-check signal:\n%s", out)
	}
	if strings.Contains(out, "javinizer/Javinizer") && !strings.Contains(out, "javinizer-go") {
		t.Errorf("upgrade --check referenced legacy repo:\n%s", out)
	}
	t.Logf("upgrade --check ✓  %s", truncate(strings.TrimSpace(out), 80))
}
