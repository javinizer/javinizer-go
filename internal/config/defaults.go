package config

import "github.com/javinizer/javinizer-go/internal/models"

var defaultScraperPriority = []string{
	"r18dev", "libredmm", "dmm", "javlibrary",
	"javdb", "javbus", "jav321", "mgstage", "tokyohot", "aventertainment",
	"caribbeancom", "dlgetchu", "fc2", "javstash", "xcity", "avchannel",
}

func getFirstScraperPriorityStatic() string {
	if len(defaultScraperPriority) > 0 {
		return defaultScraperPriority[0]
	}
	return ""
}

func defaultServerConfig() ServerConfig {
	return ServerConfig{
		Host: "localhost",
		Port: 8765,
	}
}

func defaultAPIConfig() APIConfig {
	return APIConfig{
		Security: SecurityConfig{
			AllowedDirectories: []string{},
			DeniedDirectories:  []string{},
			MaxFilesPerScan:    10000,
			ScanTimeoutSeconds: 30,
			AllowedOrigins: []string{
				"http://localhost:8765",
				"http://localhost:5173",
				"http://localhost:5174",
				"http://127.0.0.1:8765",
				"http://127.0.0.1:5173",
				"http://127.0.0.1:5174",
			},
			RateLimit: RateLimitConfig{
				RequestsPerMinute: 60,
			},
		},
	}
}

func defaultScraperConfig(priorities []string, defaults map[string]*models.ScraperSettings) ScrapersConfig {
	return ScrapersConfig{
		Referer:               dmmBaseURL,
		TimeoutSeconds:        30,
		RequestTimeoutSeconds: 180,
		Priority:              priorities,
		FlareSolverr: models.FlareSolverrConfig{
			URL:        "http://localhost:8191/v1",
			Timeout:    30,
			MaxRetries: 3,
			SessionTTL: 300,
		},
		ScrapeActress: true,
		Browser: models.BrowserConfig{
			Timeout:      30,
			MaxRetries:   3,
			Headless:     true,
			StealthMode:  true,
			WindowWidth:  1920,
			WindowHeight: 1080,
			BlockImages:  true,
		},
		Proxy: models.ProxyConfig{
			DefaultProfile: "main",
			Profiles: map[string]models.ProxyProfile{
				"main":   {},
				"backup": {},
			},
		},
		Overrides: defaults,
	}
}

func defaultTranslationConfig() TranslationConfig {
	thinkingDisabled := false
	return TranslationConfig{
		Provider:                translationProviderOpenAI,
		SourceLanguage:          "ja",
		TargetLanguage:          "en",
		TimeoutSeconds:          60,
		ApplyToPrimary:          true,
		OverwriteExistingTarget: true,
		Fields: TranslationFieldsConfig{
			Title:         true,
			OriginalTitle: true,
			Description:   true,
			Director:      true,
			Maker:         true,
			Label:         true,
			Series:        true,
			Genres:        true,
			Actresses:     true,
		},
		OpenAI:           OpenAITranslationConfig{BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini"},
		DeepL:            DeepLTranslationConfig{Mode: models.DeepLModeFree},
		Google:           GoogleTranslationConfig{Mode: models.GoogleModeFree},
		OpenAICompatible: OpenAICompatibleTranslationConfig{BaseURL: "http://localhost:11434/v1", EnableThinking: &thinkingDisabled},
		Anthropic:        AnthropicTranslationConfig{BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-20250514"},
	}
}

func defaultMetadataConfig() MetadataConfig {
	return MetadataConfig{
		OfflineScrapeEvidence: defaultOfflineScrapeEvidenceConfig(),
		ActressDatabase: ActressDatabaseConfig{
			Enabled:                true,
			AutoAdd:                true,
			CandidateRetentionDays: 30,
			OfflineNameSync:        defaultOfflineNameSyncConfig(),
		},
		GenreReplacement: GenreReplacementConfig{Enabled: true, AutoAdd: true},
		R18DevDump:       R18DevDumpConfig{Enabled: true, Path: "data/r18dev/r18dev_dump.db", LookupStrategy: "balanced"},
		Translation:      defaultTranslationConfig(),
		IgnoreGenres:     []string{},
		NFO:              defaultNFOConfig(),
		Completeness:     defaultCompletenessConfig(),
	}
}

func defaultNFOConfig() NFOConfig {
	return NFOConfig{
		Feature: NFOFeatureConfig{
			Enabled:              true,
			IncludeFanart:        true,
			IncludeTrailer:       true,
			IncludeActressImages: true,
		},
		Format: NFOFormatConfig{
			DisplayTitle:       "<TITLE>",
			FilenameTemplate:   "<ID>.nfo",
			FirstNameOrder:     true,
			RatingSource:       getFirstScraperPriorityStatic(),
			UnknownActressMode: models.UnknownActressModeSkip,
			UnknownActressText: "Unknown",
		},
	}
}

func defaultCompletenessConfig() completenessConfig {
	return completenessConfig{
		Tiers: completenessTierConfig{
			Essential:  completenessTierDefinition{Weight: 50, Fields: []string{"title", "poster_url", "cover_url", "actresses", "genres"}},
			Important:  completenessTierDefinition{Weight: 35, Fields: []string{"description", "maker", "release_date", "director", "runtime", "trailer_url", "screenshot_urls"}},
			NiceToHave: completenessTierDefinition{Weight: 15, Fields: []string{"label", "series", "rating_score", "original_title", "translations"}},
		},
	}
}

func defaultOutputConfig() OutputConfig {
	return OutputConfig{
		Template: OutputTemplateConfig{
			FolderFormat:     "<ID> [<STUDIO>] - <TITLE> (<YEAR>)",
			FileFormat:       "<ID><IF:MULTIPART>-pt<PART></IF>",
			SubfolderFormat:  []string{"<ID>"},
			ActressDelimiter: ", ",
			ActressSortOrder: "original",
			MaxTitleLength:   100,
			MaxPathLength:    240,
		},
		Operation: OutputOperationConfig{
			RenameFile:              true,
			GroupActressMin:         2,
			GroupActressName:        "@Group",
			GroupUnknownActressName: "@Unknown",
			SubtitleExtensions:      []string{".srt", ".ass", ".ssa", ".smi", ".vtt"},
		},
		MediaFormat: OutputMediaFormatConfig{
			PosterFormat:       "<ID><IF:MULTIPART>-pt<PART></IF>-poster.jpg",
			PosterFallbackMode: "legacy",
			ImageQuality:       85,
			FanartFormat:       "<ID><IF:MULTIPART>-pt<PART></IF>-fanart.jpg",
			TrailerFormat:      "<ID>-trailer.mp4",
			ScreenshotFormat:   "fanart<INDEX>.jpg",
			ScreenshotFolder:   "extrafanart",
			ScreenshotPadding:  1,
			ActressFolder:      ".actors",
			ActressFormat:      "<ACTORNAME>.jpg",
		},
		Download: OutputDownloadConfig{
			DownloadCover:       true,
			DownloadPoster:      true,
			DownloadExtrafanart: true,
			DownloadTrailer:     true,
			DownloadActress:     true,
			DownloadTimeout:     120,
		},
	}
}

func defaultLoggingConfig() LoggingConfig {
	return LoggingConfig{
		Level:      "info",
		Format:     "text",
		Output:     "stdout,data/logs/javinizer.log",
		MaxSizeMB:  10,
		MaxBackups: 5,
		Compress:   true,
	}
}

// DefaultConfig returns the default configuration.
func DefaultConfig(priorities []string, defaults map[string]*models.ScraperSettings) *Config {
	if len(priorities) == 0 {
		priorities = defaultScraperPriority
	}
	if defaults == nil {
		defaults = make(map[string]*models.ScraperSettings)
	}

	return &Config{
		ConfigVersion: CurrentConfigVersion,
		UI: UIConfig{
			Language: "auto",
		},
		Server:   defaultServerConfig(),
		API:      defaultAPIConfig(),
		Scrapers: defaultScraperConfig(priorities, defaults),
		Metadata: defaultMetadataConfig(),
		Matching: MatchingConfig{
			Extensions:      []string{".mp4", ".mkv", ".avi", ".wmv", ".flv"},
			MinSizeMB:       0,
			ExcludePatterns: []string{"*-trailer*", "*-sample*"},
			RegexEnabled:    false,
			RegexPattern:    `([a-zA-Z|tT28]+-\d+[zZ]?[eE]?)(?:-pt)?(\d{1,2})?`,
		},
		Output: defaultOutputConfig(),
		Database: DatabaseConfig{
			Type:     "sqlite",
			DSN:      "data/javinizer.db",
			LogLevel: "silent",
		},
		Logging: defaultLoggingConfig(),
		Performance: PerformanceConfig{
			MaxWorkers:     5,
			WorkerTimeout:  300,
			BufferSize:     100,
			UpdateInterval: 100,
		},
		MediaInfo: mediaInfoConfig{
			CLIEnabled: false,
			CLIPath:    "mediainfo",
			CLITimeout: 30,
		},
		System: SystemConfig{
			Umask:                     "002",
			VersionCheckEnabled:       true,
			VersionCheckIntervalHours: 24,
			TempDir:                   DefaultTempDir,
			ImageCacheEnabled:         true,
			ImageCacheTTLHours:        168,
			ImageCacheMaxSizeMB:       512,
		},
		WebUI: webUIConfig{
			DefaultReviewView: "grid-poster",
			Favorites:         FavoritesConfig{Genre: []string{}},
		},
	}
}
