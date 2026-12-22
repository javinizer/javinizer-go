package system

import (
	"strings"

	"github.com/spf13/afero"
)

// Environment classifies how javinizer is running so features can adapt: docker images cannot self-upgrade (read-only image layers), desktop apps are native bundles (.app/.exe/.AppImage) that need a whole-bundle swap, and CLI builds are plain binaries that self-replace in place.
type Environment string

const (
	// EnvironmentDocker means the process is inside a container.
	EnvironmentDocker Environment = "docker"
	// EnvironmentDesktop means the build is a clickable native app bundle.
	EnvironmentDesktop Environment = "desktop"
	// EnvironmentCLI means a plain binary install (manual/homebrew/scoop).
	EnvironmentCLI Environment = "cli"
)

const dockerImageRef = "ghcr.io/javinizer/javinizer-go"

// IsRunningInContainer reports whether the process is inside a container.
func IsRunningInContainer(fs afero.Fs) bool {
	if _, err := fs.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := fs.Stat("/run/.containerenv"); err == nil {
		return true
	}
	if data, err := afero.ReadFile(fs, "/proc/1/cgroup"); err == nil {
		content := string(data)
		if strings.Contains(content, "docker") ||
			strings.Contains(content, "containerd") ||
			strings.Contains(content, "kubepods") {
			return true
		}
	}
	return false
}

// DetectEnvironment classifies the running build into docker / desktop / cli.
func DetectEnvironment(fs afero.Fs, isDesktop bool) Environment {
	if isDesktop {
		return EnvironmentDesktop
	}
	if IsRunningInContainer(fs) {
		return EnvironmentDocker
	}
	return EnvironmentCLI
}

// UpgradeCommand is one copy-pasteable command line for upgrading, paired with a stable semantic Key ("cli_binary", "homebrew", "scoop", "docker_pull", "docker_compose") the Web UI maps to a localized label.
type UpgradeCommand struct {
	Key     string `json:"key"`
	Command string `json:"command"`
}

// UpgradeInstructions returns environment-specific guidance for getting the latest version.
func UpgradeInstructions(env Environment) string {
	switch env {
	case EnvironmentDocker:
		return "Running in Docker. Pull the latest image and recreate the container:\n" +
			"  docker pull " + dockerImageRef + ":latest\n" +
			"  # docker compose users: docker compose pull && docker compose up -d"
	case EnvironmentDesktop:
		return "Desktop app: click \"Update & restart\" in the app, or quit the app first, " +
			"then download the new bundle from https://github.com/javinizer/javinizer-go/releases " +
			"and replace your existing app."
	default:
		return "Run `javinizer upgrade` to update. " +
			"If installed via Homebrew or Scoop, use `brew upgrade javinizer` or `scoop update javinizer` instead."
	}
}

// UpgradeCommands returns the concrete upgrade actions for an environment as discrete, paste-ready commands — the structured counterpart to UpgradeInstructions' prose.
func UpgradeCommands(env Environment, goos string, prerelease bool, latest string, installMethod string) []UpgradeCommand {
	switch env {
	case EnvironmentDocker:
		tag := latest
		if tag == "" {
			tag = "latest"
		}
		pull := UpgradeCommand{Key: "docker_pull", Command: "docker pull " + dockerImageRef + ":" + tag}
		if prerelease {
			return []UpgradeCommand{pull}
		}
		return []UpgradeCommand{
			pull,
			{Key: "docker_compose", Command: "docker compose pull && docker compose up -d"},
		}
	case EnvironmentDesktop:
		return nil
	default:
		if prerelease {
			if installMethod == "homebrew" || installMethod == "scoop" {
				return nil
			}
			return []UpgradeCommand{{Key: "cli_binary", Command: "javinizer upgrade --prerelease"}}
		}
		cmds := []UpgradeCommand{{Key: "cli_binary", Command: "javinizer upgrade"}}
		switch goos {
		case "darwin", "linux":
			cmds = append(cmds, UpgradeCommand{Key: "homebrew", Command: "brew upgrade javinizer"})
		case "windows":
			cmds = append(cmds, UpgradeCommand{Key: "scoop", Command: "scoop update javinizer"})
		}
		return cmds
	}
}
