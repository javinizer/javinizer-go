package config

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"gopkg.in/yaml.v3"
)

// ConfigStorage provides file-system–backed config I/O with injectable\n// dependencies. Production code uses the package-level functions (Load,\n// Save, LoadOrCreate) which delegate to defaultStorage(). Tests can\n// construct ConfigStorage directly with afero.NewMemMapFs() for\n// filesystem-free operation.
type ConfigStorage struct {
	fs          afero.Fs
	lockFactory func(string) (func(), error) // nil = use real flock
}

// NewConfigStorage creates a ConfigStorage with the given filesystem.\n// If fs is nil, afero.NewOsFs() is used.\n// If lockFactory is nil, the default file-based lock is used.
func NewConfigStorage(fs afero.Fs, lockFactory func(string) (func(), error)) *ConfigStorage {
	if fs == nil {
		fs = afero.NewOsFs()
	}
	return &ConfigStorage{fs: fs, lockFactory: lockFactory}
}

// defaultStorage returns a ConfigStorage backed by the real OS filesystem.
func defaultStorage() *ConfigStorage {
	return &ConfigStorage{fs: afero.NewOsFs()}
}

// Load reads configuration from a YAML file.
func Load(path string) (*Config, error) {
	return defaultStorage().Load(path)
}

// Load reads configuration from a YAML file using the configured filesystem.
func (cs *ConfigStorage) Load(path string) (*Config, error) {
	data, err := afero.ReadFile(cs.fs, path)
	if err != nil {
		if isNotExist(err) {
			return DefaultConfig(nil, nil), nil
		}
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	cfg, err := decodeConfig(data)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadForMigration reads configuration from a YAML file, allowing legacy schema versions
// to bypass strict v3 scraper validation so they can reach migration.
func LoadForMigration(path string) (*Config, error) {
	return defaultStorage().LoadForMigration(path)
}

// LoadForMigration reads configuration from a YAML file using the configured filesystem,
// allowing legacy schema versions to bypass strict v3 validation.
func (cs *ConfigStorage) LoadForMigration(path string) (*Config, error) {
	data, err := afero.ReadFile(cs.fs, path)
	if err != nil {
		if isNotExist(err) {
			return DefaultConfig(nil, nil), nil
		}
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	return decodeConfigForMigrationBytes(data)
}

// Save writes the configuration to a YAML file.
func Save(cfg *Config, path string) error {
	return defaultStorage().Save(cfg, path)
}

// SaveFresh writes the configuration to a YAML file without merging into any existing file on disk.
func SaveFresh(cfg *Config, path string) error {
	return defaultStorage().SaveFresh(cfg, path)
}

// SaveSparse saves a config using sparse diff + reconciliation via the default OS storage.
func SaveSparse(cfg *Config, path string, ctx SparseSaveContext) error {
	return defaultStorage().SaveSparse(cfg, path, ctx)
}

// BuildSparseSaveContext constructs a SparseSaveContext from compiled defaults.
func BuildSparseSaveContext() SparseSaveContext {
	return mustSparseSaveContext(BuildSparseSaveContextWithNames(nil))
}

func mustSparseSaveContext(ctx SparseSaveContext, err error) SparseSaveContext {
	if err != nil {
		panic(err)
	}
	return ctx
}

var staticScraperKeys = map[string]bool{
	"user_agent":              true,
	"referer":                 true,
	"timeout_seconds":         true,
	"request_timeout_seconds": true,
	priorityKey:               true,
	"flaresolverr":            true,
	"scrape_actress":          true,
	"browser":                 true,
	"proxy":                   true,
}

// BuildSparseSaveContextWithNames constructs a SparseSaveContext seeded with the
// registered scraper names so reconcileMappings can recognise (and therefore
// delete) registered scraper blocks under the `scrapers` mapping. Registered
// scraper defaults are not supplied, so default-only scraper blocks are
// preserved as explicit overrides. Callers with a scraper registry should prefer
// BuildSparseSaveContextWithScrapers to also prune default-only scraper blocks.
func BuildSparseSaveContextWithNames(names []string) (SparseSaveContext, error) {
	return buildSparseSaveContextWithScrapers(names, nil, configToYAMLDocument)
}

// BuildSparseSaveContextWithScrapers constructs a SparseSaveContext seeded with
// the registered scraper names and their registered default settings. Seeding
// the defaults lets the sparse diff prune scraper blocks that merely repeat
// registered defaults (e.g. r18dev: {enabled: true}) while preserving explicit
// overrides that differ, so unrelated saves remain minimal and future
// module-default changes are inherited.
func BuildSparseSaveContextWithScrapers(names []string, scraperDefaults map[string]models.ScraperSettings) (SparseSaveContext, error) {
	return buildSparseSaveContextWithScrapers(names, scraperDefaults, configToYAMLDocument)
}

func buildSparseSaveContextWithScrapers(names []string, scraperDefaults map[string]models.ScraperSettings, toDocument configDocumentFunc) (SparseSaveContext, error) {
	defaults := DefaultConfig(nil, nil)
	schema, err := toDocument(defaults)
	if err != nil {
		return SparseSaveContext{}, fmt.Errorf("failed to build schema: %w", err)
	}
	known := make(map[string]bool, len(names))
	for _, n := range names {
		if staticScraperKeys[n] {
			return SparseSaveContext{}, fmt.Errorf("scraper name %q collides with static config key", n)
		}
		known[n] = true
	}
	return SparseSaveContext{Defaults: defaults, Schema: schema, KnownScraperNames: known, ScraperDefaults: scraperDefaults}, nil
}

// Save writes the configuration to a YAML file using the configured filesystem.
func (cs *ConfigStorage) Save(cfg *Config, path string) error {
	dir := filepath.Dir(path)
	if err := cs.fs.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	unlock, err := cs.acquireLock(path)
	if err != nil {
		return err
	}
	defer unlock()

	return cs.writeConfigLocked(cfg, path, func(path string) ([]byte, error) {
		return afero.ReadFile(cs.fs, path)
	}, configToYAMLDocument, defaultYAMLEncoderFactory)
}

// writeConfigLocked owns the full-save merge/encode/publication protocol. The
// caller owns directory creation and the lock. readFile preserves the caller's
// filesystem reader; factory is per-call so encoding failures need no global hook.
func (cs *ConfigStorage) writeConfigLocked(cfg *Config, path string, readFile func(string) ([]byte, error), toYAMLDoc func(*Config) (*yaml.Node, error), factory func(io.Writer) yamlEncoder) error {
	targetDoc, err := toYAMLDoc(cfg)
	if err != nil {
		return err
	}

	// Convert before reading, and preserve comments and unknown keys when the
	// existing document is valid. Malformed YAML falls back to canonical output.
	doc := targetDoc
	existingData, readErr := readFile(path)
	if readErr == nil {
		if existingDoc, parseErr := parseYAMLDocument(existingData); parseErr == nil {
			doc = cloneYAMLNode(existingDoc)
			mergeYAMLNode(doc, targetDoc)
		}
	}
	// Missing and unreadable files both use canonical output. For an unreadable
	// destination, let the write path return the final error, as before.
	var buf bytes.Buffer
	if err := encodeYAMLDocumentWith(&buf, doc, factory); err != nil {
		return err
	}
	data := buf.Bytes()
	if readErr == nil && bytes.Equal(existingData, data) {
		return nil
	}
	if err := cs.atomicReplace(path, data, FilePerm); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

// SaveFresh writes the configuration to a YAML file using the configured filesystem
// without merging into any existing file on disk.
func (cs *ConfigStorage) SaveFresh(cfg *Config, path string) error {
	dir := filepath.Dir(path)
	if err := cs.fs.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	unlock, err := cs.acquireLock(path)
	if err != nil {
		return err
	}
	defer unlock()

	return cs.writeConfigFreshLocked(cfg, path, configToYAMLDocument, defaultYAMLEncoderFactory)
}

func (cs *ConfigStorage) writeConfigFreshLocked(cfg *Config, path string, toYAMLDoc func(*Config) (*yaml.Node, error), factory func(io.Writer) yamlEncoder) error {
	doc, err := toYAMLDoc(cfg)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := encodeYAMLDocumentWith(&buf, doc, factory); err != nil {
		return err
	}
	if err := cs.atomicReplace(path, buf.Bytes(), FilePerm); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

// LoadOrCreate loads config from file or creates it with defaults.
func LoadOrCreate(path string) (*Config, error) {
	return defaultStorage().LoadOrCreate(path)
}

// LoadOrCreate loads config from file or creates it with defaults using the configured filesystem.
func (cs *ConfigStorage) LoadOrCreate(path string) (*Config, error) {
	_, statErr := cs.fs.Stat(path)
	fileMissing := isNotExist(statErr)
	if statErr != nil && !fileMissing {
		return nil, fmt.Errorf("failed to stat config file: %w", statErr)
	}

	if fileMissing {
		return cs.createFromEmbedded(path)
	}

	return cs.loadExisting(path)
}

// loadExisting applies migrations and runtime preparation to an existing config.
func (cs *ConfigStorage) loadExisting(path string) (*Config, error) {
	cfg, err := cs.LoadForMigration(path)
	if err != nil {
		return nil, err
	}

	if cfg.ConfigVersion < CurrentConfigVersion {
		migrated, err := cs.migrateExistingConfig(path)
		if err != nil {
			return nil, err
		}
		cfg = migrated
	}

	diskCfg := cfg.Clone()
	ApplyEnvironmentOverrides(cfg)
	changed, err := Prepare(cfg)
	if err != nil {
		return nil, err
	}

	diskChanged := normalize(diskCfg)
	if changed || diskChanged {
		ctx := BuildSparseSaveContext()
		if err := cs.SaveSparse(diskCfg, path, ctx); err != nil {
			return nil, fmt.Errorf("failed to save migrated config: %w", err)
		}
	}

	return cfg, nil
}

func (cs *ConfigStorage) migrateExistingConfig(path string) (*Config, error) {
	unlock, err := cs.acquireLock(path)
	if err != nil {
		return nil, fmt.Errorf("migration failed: %w", err)
	}
	defer unlock()

	cfg, err := cs.LoadForMigration(path)
	if err != nil {
		return nil, err
	}
	if cfg.ConfigVersion >= CurrentConfigVersion {
		return cfg, nil
	}

	if cfg.ConfigVersion <= 2 {
		fmt.Fprintf(os.Stderr, "\n⚠️  WARNING: Your config (version %d) is outdated.\n", cfg.ConfigVersion)
		fmt.Fprintf(os.Stderr, "   A backup will be created at: %s.bak-<timestamp>\n", path)
		fmt.Fprintf(os.Stderr, "   A fresh configuration will be generated from defaults.\n")
		fmt.Fprintf(os.Stderr, "   Your previous settings will NOT be preserved.\n\n")
		fmt.Fprintf(os.Stderr, "[Proceeding with migration...]\n")
	}

	ctx := MigrationContext{
		ConfigPath: path,
		DryRun:     false,
		fs:         cs.fs,
	}
	if err := migrateToCurrentWithContext(cfg, &ctx); err != nil {
		return nil, fmt.Errorf("migration failed: %w", err)
	}

	if ctx.BackupPath != "" {
		fmt.Fprintf(os.Stderr, "✓ Backup created: %s\n", ctx.BackupPath)
	}
	fmt.Fprintf(os.Stderr, "✓ Config migrated to version %d\n\n", cfg.ConfigVersion)

	if err := cs.writeConfigFreshLocked(cfg, path, configToYAMLDocument, defaultYAMLEncoderFactory); err != nil {
		return nil, fmt.Errorf("failed to save migrated config: %w", err)
	}

	reloaded, err := cs.Load(path)
	if err != nil {
		return nil, fmt.Errorf("failed to re-load migrated config: %w", err)
	}
	return reloaded, nil
}

// createFromEmbedded creates a new config file from the embedded example.
func (cs *ConfigStorage) createFromEmbedded(path string) (*Config, error) {
	dir := filepath.Dir(path)
	if err := cs.fs.MkdirAll(dir, DirPerm); err != nil {
		return nil, fmt.Errorf("failed to create config directory: %w", err)
	}

	unlock, err := cs.acquireLock(path)
	if err != nil {
		return nil, fmt.Errorf("failed to save default config: %w", err)
	}
	cfg, err := cs.createFromEmbeddedLocked(path)
	unlock()
	if err != nil || cfg != nil {
		return cfg, err
	}
	return cs.loadExisting(path)
}

// createFromEmbeddedLocked holds the config lock through init-only defaults and
// their sparse save. A nil config means another writer already created the file;
// the caller must release the lock before loading/migrating that existing config.
func (cs *ConfigStorage) createFromEmbeddedLocked(path string) (*Config, error) {
	if _, err := cs.fs.Stat(path); err == nil {
		return nil, nil
	} else if !isNotExist(err) {
		return nil, fmt.Errorf("failed to stat config file: %w", err)
	}

	// Reserve a private sibling so readers cannot observe the initial stub before
	// init-only defaults have been saved. TempFile exclusively owns this name.
	stage, err := afero.TempFile(cs.fs, filepath.Dir(path), ".javinizer-init-")
	if err != nil {
		return nil, fmt.Errorf("failed to save default config: %w", err)
	}
	// Keep the path in the configured filesystem namespace (for BasePathFs).
	stagePath := filepath.Join(filepath.Dir(path), filepath.Base(stage.Name()))
	cleanup := true
	defer func() {
		if cleanup {
			_ = cs.fs.Remove(stagePath)
		}
	}()
	if err := stage.Close(); err != nil {
		return nil, fmt.Errorf("failed to save default config: %w", err)
	}

	embeddedData := minimalInitStub()

	if err := cs.atomicReplace(stagePath, embeddedData, FilePerm); err != nil {
		return nil, fmt.Errorf("failed to save default config: %w", err)
	}

	cfg, err := cs.Load(stagePath)
	if err != nil {
		return nil, fmt.Errorf("failed to load newly created config: %w", err)
	}

	if applyInitDefaultsFromEnv(cfg) {
		ctx := BuildSparseSaveContext()
		if err := cs.saveSparseLockedWith(cfg, stagePath, ctx, configToYAMLDocument, encodeYAMLDocument); err != nil {
			return nil, fmt.Errorf("failed to save config with environment overrides: %w", err)
		}
		reloaded, err := cs.Load(stagePath)
		if err != nil {
			return nil, fmt.Errorf("failed to re-load config: %w", err)
		}
		cfg = reloaded
	}

	ApplyEnvironmentOverrides(cfg)
	if _, err := Prepare(cfg); err != nil {
		return nil, err
	}

	if err := cs.replaceFile(path, stagePath); err != nil {
		return nil, fmt.Errorf("failed to save default config: %w", err)
	}
	cleanup = false
	// The final canonical-name publication needs its own directory sync.
	_ = syncDir(filepath.Dir(path))
	return cfg, nil
}

func minimalInitStub() []byte {
	return []byte(fmt.Sprintf("# Javinizer configuration. Missing keys use compiled defaults; see\n# docs/02-configuration.md for all options. Edit freely.\nconfig_version: %d\n", CurrentConfigVersion))
}

// SaveSparse saves a config using sparse diff + reconciliation.
func (cs *ConfigStorage) SaveSparse(cfg *Config, path string, ctx SparseSaveContext) error {
	return cs.saveSparseWith(cfg, path, ctx, configToYAMLDocument, encodeYAMLDocument)
}

// encodeYAMLDocFunc mirrors encodeYAMLDocument for dependency injection.
type encodeYAMLDocFunc func(*yaml.Node) ([]byte, error)

func (cs *ConfigStorage) saveSparseWith(cfg *Config, path string, ctx SparseSaveContext, toDocument configDocumentFunc, encode encodeYAMLDocFunc) error {
	dir := filepath.Dir(path)
	if err := cs.fs.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	unlock, err := cs.acquireLock(path)
	if err != nil {
		return err
	}
	defer unlock()
	return cs.saveSparseLockedWith(cfg, path, ctx, toDocument, encode)
}

// saveSparseLockedWith persists a sparse config while the caller holds the
// canonical config lock, including when writing its private initialization stage.
func (cs *ConfigStorage) saveSparseLockedWith(cfg *Config, path string, ctx SparseSaveContext, toDocument configDocumentFunc, encode encodeYAMLDocFunc) error {
	diffCfg, diffDefaults := resolveScraperOverridesForDiff(cfg, ctx.Defaults, ctx.ScraperDefaults)
	sparseTarget, err := diffYAMLDocumentsWith(diffCfg, diffDefaults, toDocument)
	if err != nil {
		return fmt.Errorf("failed to diff config: %w", err)
	}
	existingData, readErr := afero.ReadFile(cs.fs, path)
	var existingDoc *yaml.Node
	if readErr == nil {
		existingDoc, err = parseYAMLDocument(existingData)
		if err != nil {
			return fmt.Errorf("failed to parse existing config: %w", err)
		}
		root := mappingRoot(existingDoc)
		if root == nil || root.Kind != yaml.MappingNode {
			return fmt.Errorf("existing config is not a YAML mapping")
		}
	} else if !isNotExist(readErr) {
		return fmt.Errorf("failed to read config: %w", readErr)
	}
	if existingDoc == nil {
		existingDoc = &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	reconcileSparse(existingDoc, sparseTarget, ctx.Schema, ctx.KnownScraperNames)
	pruneMetadataPriorityFields(existingDoc, sparseTarget)
	data, err := encode(existingDoc)
	if err != nil {
		return fmt.Errorf("failed to encode config: %w", err)
	}
	if readErr == nil && bytes.Equal(existingData, data) {
		return nil
	}
	if err := cs.atomicReplace(path, data, FilePerm); err != nil {
		return fmt.Errorf("failed to write sparse config: %w", err)
	}
	return nil
}

// acquireLock acquires a config file lock using the configured lockFactory,
// falling back to the real flock-based implementation when lockFactory is nil.
func (cs *ConfigStorage) acquireLock(path string) (func(), error) {
	if cs.lockFactory != nil {
		return cs.lockFactory(path)
	}
	return acquireConfigFileLock(path)
}

// atomicReplace stages and syncs data before publishing it with Rename.
// Replacement is atomic where the configured filesystem supports atomic Rename.
func (cs *ConfigStorage) atomicReplace(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%d-%d", filepath.Base(path), time.Now().UnixNano(), os.Getpid()))
	tmpFile, err := cs.fs.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return fmt.Errorf("failed to create temp config file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = cs.fs.Remove(tmpPath)
		}
	}()

	if err := writeSyncClose(tmpFile, data, "temp config file"); err != nil {
		return err
	}

	if err := cs.replaceFile(path, tmpPath); err != nil {
		return err
	}

	// fsync the directory after the atomic rename so the rename itself is
	// durable. The interface{ Sync(name string) error } assertion never matched
	// afero.NewOsFs() (Sync is a File method, not an Fs method), so this fsync
	// was silently skipped for normal writes. syncDir performs the real OS
	// directory sync; ignore the error since a failed dir sync does not
	// invalidate the already-durable file rename.
	_ = syncDir(dir)

	cleanup = false
	return nil
}

// replaceFile publishes the staged file without moving the destination aside.
// Go's Windows Rename already uses MoveFileExW with REPLACE_EXISTING. If it fails
// (for example, because of a sharing violation), return that error and leave the
// committed destination in place. A backup/rollback fallback creates a missing-
// name window and can lose the destination if rollback also fails. Atomicity is
// still subject to the filesystem and OS guarantees of Rename.
func (cs *ConfigStorage) replaceFile(path string, tmpPath string) error {
	if err := cs.fs.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("failed to atomically replace config file: %w", err)
	}
	return nil
}

// isNotExist checks if an error indicates a missing file, handling both
// os and afero error types.
func isNotExist(err error) bool {
	if err == nil {
		return false
	}
	if os.IsNotExist(err) {
		return true
	}
	// afero MemMapFs may wrap errors differently
	return strings.Contains(err.Error(), "file does not exist")
}

// Update atomically reads, mutates, and writes the config under an exclusive
// file lock. Use this instead of Load+Save when persisting a single setting
// to avoid a TOCTOU race where a concurrent writer's changes (e.g. from
// `javinizer web`) between the read and write are silently reverted.
func Update(path string, mutate func(*Config)) error {
	if mutate == nil {
		return fmt.Errorf("config.Update: mutate callback must not be nil")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	unlock, err := acquireConfigFileLock(path)
	if err != nil {
		return err
	}
	defer unlock()

	cfg, err := loadLocked(path)
	if err != nil {
		return err
	}
	mutate(cfg)
	return writeLocked(path, cfg)
}

// loadLocked reads and decodes the config from path. Caller must hold the file lock.
func loadLocked(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultConfig(nil, nil), nil
		}
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	return decodeConfig(data)
}

// writeLocked merges cfg into the existing on-disk config (preserving comments)
// and atomically writes it. Caller must hold the file lock.
func writeLocked(path string, cfg *Config) error {
	return defaultStorage().writeConfigLocked(cfg, path, os.ReadFile, configToYAMLDocument, defaultYAMLEncoderFactory)
}

func detectConfigVersionFromBytes(data []byte) (int, error) {
	var probe struct {
		ConfigVersion int `yaml:"config_version"`
	}
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return 0, fmt.Errorf("failed to parse config file: %w", err)
	}
	return probe.ConfigVersion, nil
}

func decodeConfigForMigrationBytes(data []byte) (*Config, error) {
	version, err := detectConfigVersionFromBytes(data)
	if err != nil {
		return nil, err
	}
	if version < CurrentConfigVersion {
		if cfg, err := decodeConfig(data); err == nil {
			return cfg, nil
		}
		cfg := DefaultConfig(nil, nil)
		cfg.ConfigVersion = version
		return cfg, nil
	}
	return decodeConfig(data)
}

func decodeConfig(data []byte) (*Config, error) {
	cfg := DefaultConfig(nil, nil)
	// Deprecated: Legacy config schema v0 detection. Remove after v1.0 migration period.
	// Treat existing files without config_version as legacy schema (v0) so
	// LoadOrCreate can apply migrations and persist newly introduced fields.
	cfg.ConfigVersion = 0

	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	if cfg.Metadata.R18DevDump.LookupStrategy == "" {
		cfg.Metadata.R18DevDump.LookupStrategy = "balanced"
	}

	// CONF-02: Populate Overrides and validateFns maps from scraper registry.
	// No Finalize call here — resolver is not available during Load.
	// The caller (NewDependencies) calls Finalize after Load.

	return cfg, nil
}

func applyInitDefaultsFromEnv(cfg *Config, envLookup ...func(key string) string) bool {
	lookup := os.Getenv
	if len(envLookup) > 0 && envLookup[0] != nil {
		lookup = envLookup[0]
	}

	if cfg == nil {
		return false
	}

	changed := false

	if initHost := strings.TrimSpace(lookup("JAVINIZER_INIT_SERVER_HOST")); initHost != "" {
		cfg.Server.Host = initHost
		changed = true
	}

	if rawDirs := strings.TrimSpace(lookup("JAVINIZER_INIT_ALLOWED_DIRECTORIES")); rawDirs != "" {
		parts := strings.Split(rawDirs, ",")
		dirs := make([]string, 0, len(parts))
		for _, part := range parts {
			dir := strings.TrimSpace(part)
			if dir != "" {
				dirs = append(dirs, dir)
			}
		}
		if len(dirs) > 0 {
			cfg.API.Security.AllowedDirectories = dirs
			changed = true
		}
	}

	if rawOrigins := strings.TrimSpace(lookup("JAVINIZER_INIT_ALLOWED_ORIGINS")); rawOrigins != "" {
		parts := strings.Split(rawOrigins, ",")
		origins := make([]string, 0, len(parts))
		for _, part := range parts {
			origin := strings.TrimSpace(part)
			if origin != "" {
				origins = append(origins, origin)
			}
		}
		if len(origins) > 0 {
			cfg.API.Security.AllowedOrigins = origins
			changed = true
		}
	}

	return changed
}

// createConfigFromEmbedded creates a new config file from the embedded example.
// Package-level convenience for backward compatibility.
//
//nolint:unused // used by same-package tests
func createConfigFromEmbedded(path string) (*Config, error) {
	return defaultStorage().createFromEmbedded(path)
}

// syncDir syncs a directory to disk for durability.
//
//nolint:unused // used by same-package tests
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("failed to open directory for sync: %w", err)
	}
	defer func() { _ = f.Close() }()

	if err := f.Sync(); err != nil {
		if runtime.GOOS == "windows" {
			return nil
		}
		return fmt.Errorf("failed to sync directory: %w", err)
	}

	return nil
}

// atomicReplaceFile stages and replaces data using the real OS filesystem.
//
//nolint:unused // used by same-package tests
func atomicReplaceFile(path string, data []byte, perm os.FileMode) error {
	return defaultStorage().atomicReplace(path, data, perm)
}

// replaceFile publishes a staged file using the real OS filesystem.
//
//nolint:unused // used by same-package tests
func replaceFile(path string, tmpPath string) error {
	return defaultStorage().replaceFile(path, tmpPath)
}
