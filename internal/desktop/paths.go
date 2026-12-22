package desktop

import (
	"fmt"
	"os"
	"path/filepath"
)

var (
	userConfigDirFn = os.UserConfigDir
	userHomeDirFn   = os.UserHomeDir
)

const appDataDirName = "Javinizer"

// UserDataDir returns a portable, CWD-independent directory for the desktop app's config, database, and logs.
func UserDataDir() (string, error) {
	base, err := userConfigDirFn()
	if err != nil || base == "" {
		home, homeErr := userHomeDirFn()
		if homeErr != nil {
			return "", fmt.Errorf("desktop: cannot locate user data dir: %w", homeErr)
		}
		base = filepath.Join(home, ".javinizer")
	}
	dir := filepath.Join(base, appDataDirName)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("desktop: cannot create user data dir %s: %w", dir, err)
	}
	return dir, nil
}

// DefaultConfigPath returns the portable config path under UserDataDir.
func DefaultConfigPath() string {
	dir, err := UserDataDir()
	if err != nil {
		return "configs/config.yaml"
	}
	return filepath.Join(dir, "config.yaml")
}

// SetupPortableEnv points JAVINIZER_DB and JAVINIZER_LOG_DIR at absolute paths under UserDataDir when they are not already set.
func SetupPortableEnv() error {
	dir, err := UserDataDir()
	if err != nil {
		return err
	}
	dataDir := filepath.Join(dir, "data")
	logDir := filepath.Join(dataDir, "logs")
	tempDir := filepath.Join(dataDir, "temp")
	for _, sub := range []string{dataDir, logDir, tempDir} {
		if err := os.MkdirAll(sub, 0o750); err != nil {
			return fmt.Errorf("desktop: cannot create %s: %w", sub, err)
		}
	}
	if os.Getenv("JAVINIZER_DB") == "" {
		_ = os.Setenv("JAVINIZER_DB", filepath.Join(dataDir, "javinizer.db"))
	}
	if os.Getenv("JAVINIZER_LOG_DIR") == "" {
		_ = os.Setenv("JAVINIZER_LOG_DIR", logDir)
	}
	if os.Getenv("JAVINIZER_TEMP_DIR") == "" {
		_ = os.Setenv("JAVINIZER_TEMP_DIR", tempDir)
	}
	if os.Getenv("JAVINIZER_DATA_DIR") == "" {
		_ = os.Setenv("JAVINIZER_DATA_DIR", dataDir)
	}
	if os.Getenv("JAVINIZER_R18DEV_DUMP_PATH") == "" {
		_ = os.Setenv("JAVINIZER_R18DEV_DUMP_PATH", filepath.Join(dataDir, "r18dev", "r18dev_dump.db"))
	}
	return nil
}
