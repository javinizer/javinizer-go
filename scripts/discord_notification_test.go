package scripts_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type discordNotificationPayload struct {
	Embeds []struct {
		Description string `json:"description"`
	} `json:"embeds"`
}

func TestDiscordReleaseNotificationNoteBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", ""},
		{"short multiline", "First line\n\nSecond line"},
		{"below limit", strings.Repeat("a", 499)},
		{"at limit", strings.Repeat("a", 500)},
		{"above limit", strings.Repeat("a", 501)},
		{"multiline at limit", strings.Repeat("a", 249) + "\n" + strings.Repeat("b", 250)},
		{"long multiline", strings.Repeat("A release note with several short lines.\n", 140)},
		{"Unicode below limit", strings.Repeat("界😀é", 166)},
		{"Unicode at limit", strings.Repeat("界😀", 250)},
		{"Unicode above limit", strings.Repeat("界😀é", 170)},
		{"multiline Unicode", strings.Repeat("更新😀 café\n", 100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desc := runDiscordNotification(t, tc.body).Embeds[0].Description
			runes := []rune(tc.body)
			switch {
			case len(runes) > 500:
				require.True(t, strings.HasPrefix(desc, string(runes[:500])))
				require.Contains(t, desc, "[read full release notes](https://github.com/javinizer/javinizer-go/releases/tag/v1.6.2)")
				require.Less(t, utf8.RuneCountInString(desc), 700)
			case tc.body == "":
				require.Equal(t, "*(no release notes)*", desc)
			default:
				require.Equal(t, tc.body, desc)
			}
		})
	}
}

func runDiscordNotification(t *testing.T, body string) discordNotificationPayload {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Discord notification workflow runs in Bash on Ubuntu")
	}
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required", tool)
		}
	}
	workflowData, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "cli-release.yml"))
	require.NoError(t, err)
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(workflowData, &workflow))
	var script string
	for _, step := range workflow.Jobs["notify-discord"].Steps {
		if step.Name == "Post release to Discord webhook" {
			script = step.Run
			break
		}
	}
	require.NotEmpty(t, script)

	fixture, err := json.Marshal(map[string]any{
		"body":         body,
		"author":       map[string]string{"login": "release-bot", "avatar_url": "https://example.invalid/avatar.png"},
		"published_at": "2026-10-16T13:48:06Z",
	})
	require.NoError(t, err)
	dir := t.TempDir()
	payloadPath := filepath.Join(dir, "payload.json")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/usr/bin/env bash\nset -euo pipefail\ntest \"$#\" -eq 2 && test \"$1\" = api && test \"$2\" = repos/javinizer/javinizer-go/releases/tags/v1.6.2\nprintf '%s' \"$DISCORD_TEST_RELEASE_JSON\"\n"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "curl"), []byte("#!/usr/bin/env bash\nset -euo pipefail\npayload= webhook_seen=false\nwhile [ \"$#\" -gt 0 ]; do\n  case \"$1\" in\n    -d) payload=\"$2\"; shift 2 ;;\n    https://discord.invalid/test-webhook) webhook_seen=true; shift ;;\n    *) shift ;;\n  esac\ndone\ntest \"$webhook_seen\" = true && test -n \"$payload\"\nprintf '%s' \"$payload\" > \"$DISCORD_TEST_PAYLOAD_PATH\"\nprintf '%s' \"$payload\" | jq -e '(.embeds[0].description | length) <= 4096' >/dev/null || { printf 'embed exceeds 4096\\n' >&2; exit 22; }\n"), 0700))

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", script)
	cmd.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BASH_ENV=/dev/null", "ENV=/dev/null", "DISCORD_WEBHOOK_URL=https://discord.invalid/test-webhook",
		"DISCORD_TEST_RELEASE_JSON="+string(fixture), "DISCORD_TEST_PAYLOAD_PATH="+payloadPath,
		"TAG=v1.6.2", "NAME=Test release", "PRERELEASE=false", "REPO=javinizer/javinizer-go", "GH_TOKEN=unused-fixture-token",
	)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "notification workflow failed: %s", output)
	require.NotContains(t, string(output), "integer expression expected")

	payloadData, err := os.ReadFile(payloadPath)
	require.NoError(t, err)
	require.True(t, utf8.Valid(payloadData))
	var payload discordNotificationPayload
	require.NoError(t, json.Unmarshal(payloadData, &payload))
	require.Len(t, payload.Embeds, 1)
	return payload
}
