package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// Build information.
var (
	Version   = "dev"
	Commit    = unknown
	BuildDate = unknown
	goVersion = runtime.Version()
)

const unknown = "unknown"

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		applyBuildInfo(info)
	}
	applyDevVersion()
}

func applyBuildInfo(info *debug.BuildInfo) {
	if info == nil {
		return
	}

	if (Version == "" || Version == "dev") &&
		info.Main.Version != "" &&
		info.Main.Version != "(devel)" &&
		!isPseudoVersion(info.Main.Version) {
		Version = info.Main.Version
	}

	settings := make(map[string]string, len(info.Settings))
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}

	if (Commit == "" || Commit == "unknown") && settings["vcs.revision"] != "" {
		Commit = settings["vcs.revision"]
	}
	if (BuildDate == "" || BuildDate == "unknown") && settings["vcs.time"] != "" {
		BuildDate = settings["vcs.time"]
	}
	if settings["vcs.modified"] == "true" &&
		Commit != "" &&
		Commit != "unknown" &&
		!strings.HasSuffix(Commit, "-dirty") {
		Commit += "-dirty"
	}
}

func isPseudoVersion(v string) bool {
	return strings.HasPrefix(v, "v0.0.0-") || strings.Contains(v, "+dirty")
}

func applyDevVersion() {
	if Version != "dev" {
		return
	}

	Version = "v0.0.0"
	if Commit != "" && Commit != unknown {
		commit := strings.TrimSuffix(Commit, "-dirty")
		if len(commit) > 12 {
			commit = commit[:12]
		}
		Version = "v0.0.0-" + commit
		if strings.HasSuffix(Commit, "-dirty") {
			Version += "-dirty"
		}
	}
}

// Info returns formatted version information
func Info() string {
	return fmt.Sprintf("javinizer %s (commit: %s, built: %s, go: %s)",
		Version, Commit, BuildDate, goVersion)
}

// Short returns just the version number
func Short() string {
	return Version
}
