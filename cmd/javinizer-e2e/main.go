package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	apiauth "github.com/javinizer/javinizer-go/internal/api/auth"
	apicore "github.com/javinizer/javinizer-go/internal/api/core"
	apiserver "github.com/javinizer/javinizer-go/internal/api/server"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraper/e2emock"
	"github.com/javinizer/javinizer-go/internal/scraperutil"

	_ "github.com/javinizer/javinizer-go/docs/swagger"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("javinizer-e2e: %v", err)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "javinizer-e2e-")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	db, err := database.New(&database.Config{
		Type:     "sqlite",
		DSN:      "file:" + tmpDir + "/e2e.db?_journal_mode=WAL&_busy_timeout=10000",
		LogLevel: "error",
	})
	if err != nil {
		return fmt.Errorf("open DB: %w", err)
	}
	defer func() { _ = db.Close() }()

	if err := db.RunMigrationsOnStartup(context.Background()); err != nil {
		return fmt.Errorf("migrate DB: %w", err)
	}

	database.SeedDefaultWordReplacements(context.Background(), database.NewWordReplacementRepository(db))
	database.SeedDefaultActressAliases(context.Background(), database.NewActressAliasRepository(db))

	reg := scraperutil.NewScraperRegistry()
	var dumpLookup models.R18DevDumpLookup
	if os.Getenv("JAVINIZER_E2E_OFFLINE_EVIDENCE") == "true" {
		var cleanup func()
		dumpLookup, cleanup, err = prepareOfflineEvidenceFixture(context.Background(), tmpDir, cfg, reg)
		if err != nil {
			return fmt.Errorf("prepare offline source fixture: %w", err)
		}
		defer cleanup()
	} else {
		e2emock.Register(reg)
		e2emock.ApplyToConfig(cfg)
	}

	if err := cfg.Scrapers.Finalize(reg); err != nil {
		return fmt.Errorf("finalize scraper config: %w", err)
	}

	registry, err := scraper.NewDefaultScraperRegistryFrom(reg,
		scraper.ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()),
		database.NewContentIDMappingRepository(db),
		dumpLookup,
		database.NewActressDMMIDLookup(database.NewActressRepository(db)),
	)
	if err != nil {
		return fmt.Errorf("init scraper registry: %w", err)
	}

	authManager, err := apiauth.NewAuthManager("", apiauth.DefaultSessionTTL)
	if err != nil {
		return fmt.Errorf("init auth: %w", err)
	}
	authManager.SetDisableRateLimit(true)

	apiDeps, rt, err := apicore.BootstrapAPIWithOpts(cfg, "", authManager,
		&commandutil.DependenciesOptions{
			DB:              db,
			ScraperRegistry: registry,
		},
	)
	if err != nil {
		return fmt.Errorf("bootstrap API: %w", err)
	}
	authManager.SetApiTokenRepo(apiDeps.Repos.ApiTokenRepo)

	defer rt.Shutdown()

	router := apiserver.NewServer(rt)

	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	apiserver.LogServerInfo(cfg)

	srv := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()

	fmt.Printf("javinizer-e2e: listening on http://%s\n", addr)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server: %w", err)
		}
	case s := <-sig:
		logging.Infof("javinizer-e2e: received %s, shutting down", s)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	return nil
}

func loadConfig() (*config.Config, error) {
	cfg := config.DefaultConfig(nil, nil)

	port := 18080
	if envPort := os.Getenv("JAVINIZER_E2E_PORT"); envPort != "" {
		var p int
		if _, err := fmt.Sscanf(envPort, "%d", &p); err == nil && p > 0 {
			port = p
		}
	}
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = port
	cfg.Database.DSN = ":memory:"
	cfg.Logging = config.LoggingConfig{Level: "error"}

	cfg.Output.Template.FolderFormat = "<IF:ORIGINALTITLE><TITLE><ELSE><ID></IF>"
	cfg.Output.Template.FileFormat = "<ID>"
	cfg.Output.Operation.RenameFile = true
	cfg.Output.Operation.AllowRevert = true
	cfg.Output.MediaFormat.PosterFormat = "<ID>-poster.jpg"
	cfg.Output.MediaFormat.FanartFormat = "<ID>-fanart.jpg"
	cfg.Output.MediaFormat.ScreenshotFolder = "extrafanart"

	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = `(?i)([a-z]{2,10}-?\d{2,5}[a-z]?)`
	cfg.Matching.Extensions = []string{".mp4", ".mkv"}

	inputDir := os.Getenv("JAVINIZER_E2E_INPUT_DIR")
	if inputDir == "" {
		inputDir = "/tmp/javinizer-e2e-input"
	}
	if err := os.MkdirAll(inputDir, 0o750); err != nil {
		return nil, fmt.Errorf("create e2e input dir %q: %w", inputDir, err)
	}
	outputDir := os.Getenv("JAVINIZER_E2E_OUTPUT_DIR")
	if outputDir == "" {
		outputDir = "/tmp/javinizer-e2e-output"
	}
	if err := os.MkdirAll(outputDir, 0o750); err != nil {
		return nil, fmt.Errorf("create e2e output dir %q: %w", outputDir, err)
	}
	cfg.API.Security.AllowedDirectories = []string{inputDir, outputDir}
	cfg.API.Security.DeniedDirectories = nil
	cfg.API.Security.RateLimit.RequestsPerMinute = 0

	cfg.Performance.MaxWorkers = 4
	cfg.Performance.WorkerTimeout = 30

	if err := os.Setenv("JAVINIZER_E2E_AUTH", "true"); err != nil {
		return nil, fmt.Errorf("set JAVINIZER_E2E_AUTH: %w", err)
	}
	_ = os.Setenv("JAVINIZER_E2E_USERNAME", "admin")
	_ = os.Setenv("JAVINIZER_E2E_PASSWORD", "adminpassword123")

	if _, err := config.Prepare(cfg); err != nil {
		return nil, fmt.Errorf("prepare config: %w", err)
	}
	return cfg, nil
}
