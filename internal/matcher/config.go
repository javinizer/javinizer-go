package matcher

import "github.com/javinizer/javinizer-go/internal/config"

const (
	// StrategyRegex selects the built-in pattern matcher (with optional custom regex override).
	StrategyRegex = "regex"
	// StrategyCanine selects the optional pure-Go CANINE-C INT8 CPU matcher.
	StrategyCanine = "canine"
)

// Config holds the subset of application configuration needed by the Matcher.
type Config struct {
	RegexEnabled    bool
	RegexPattern    string
	Strategy        string
	CanineModelPath string
}

// ConfigFromAppConfig extracts Matcher-relevant fields from the application config.
//
// Config-bridge reads: cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern, cfg.Matching.Strategy, cfg.Matching.CanineModelPath
func ConfigFromAppConfig(cfg *config.Config) *Config {
	if cfg == nil {
		return nil
	}
	return &Config{
		RegexEnabled:    cfg.Matching.RegexEnabled,
		RegexPattern:    cfg.Matching.RegexPattern,
		Strategy:        cfg.Matching.Strategy,
		CanineModelPath: cfg.Matching.CanineModelPath,
	}
}
