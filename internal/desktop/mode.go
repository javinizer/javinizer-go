package desktop

// BuildDesktop is injected via -ldflags "-X internal/desktop.BuildDesktop=1" for desktop (clickable-app) builds.
var BuildDesktop = "0"

// IsDesktopBuild reports whether this binary was built as a desktop app.
func IsDesktopBuild() bool { return BuildDesktop == "1" }
