package workflow

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
)

const (
	artifactStageSecretName  = "artifact-stage-sweep.key"
	artifactStageSecretBytes = 32
)

var (
	artifactSweepSecretPath     = defaultArtifactSweepSecretPath
	artifactSweepSecretKey      = defaultArtifactSweepSecretKey
	artifactSweepUserCacheDir   = os.UserCacheDir
	artifactSweepUserHomeDir    = os.UserHomeDir
	artifactSweepMkdirAll       = os.MkdirAll
	artifactSweepCreateKey      = defaultArtifactSweepCreateKey
	artifactSweepPublishKey     = defaultArtifactSweepPublishKey
	artifactSweepUnlinkVerified = fsutil.UnlinkVerified
	artifactSweepStatKey        = func(f *os.File) (os.FileInfo, error) { return f.Stat() }
	artifactSweepReadKey        = func(r io.Reader) ([]byte, error) {
		return io.ReadAll(io.LimitReader(r, artifactStageSecretBytes+1))
	}
)

type artifactSweepKeyFile interface {
	Stat() (os.FileInfo, error)
	Write(p []byte) (int, error)
	Close() error
}

func defaultArtifactSweepCreateKey(path string) (artifactSweepKeyFile, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func defaultArtifactSweepPublishKey(src, dst string) error {
	return fsutil.PublishNoReplace(afero.NewOsFs(), src, dst)
}

func defaultArtifactSweepSecretPath() (string, error) {
	if home := strings.TrimSpace(os.Getenv("JAVINIZER_HOME")); home != "" {
		return filepath.Join(home, "cache", "Javinizer", artifactStageSecretName), nil
	}
	base, err := artifactSweepUserCacheDir()
	if err != nil || base == "" {
		home, herr := artifactSweepUserHomeDir()
		if herr != nil {
			return "", fmt.Errorf("locate artifact sweep key dir: %w (home fallback: %v)", err, herr)
		}
		base = filepath.Join(home, ".javinizer")
	}
	return filepath.Join(base, "Javinizer", artifactStageSecretName), nil
}

var defaultArtifactSweepKeyMu sync.Mutex

func defaultArtifactSweepSecretKey() ([]byte, error) {
	defaultArtifactSweepKeyMu.Lock()
	defer defaultArtifactSweepKeyMu.Unlock()
	path, err := artifactSweepSecretPath()
	if err != nil {
		return nil, err
	}
	key, err := readArtifactSweepSecret(path)
	if err == nil {
		return key, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if mkErr := artifactSweepMkdirAll(filepath.Dir(path), 0o700); mkErr != nil {
		return nil, fmt.Errorf("create artifact sweep key dir: %w", mkErr)
	}
	buf := make([]byte, artifactStageSecretBytes+16)
	if _, randErr := artifactSweepRand(buf); randErr != nil {
		return nil, fmt.Errorf("draw artifact sweep key: %w", randErr)
	}
	drawn := buf[:artifactStageSecretBytes]
	tmpPath := path + ".tmp." + hex.EncodeToString(buf[artifactStageSecretBytes:])
	handle, createErr := artifactSweepCreateKey(tmpPath)
	if createErr != nil {
		return nil, fmt.Errorf("create artifact sweep key %s: %w", tmpPath, createErr)
	}
	info, statErr := handle.Stat()
	if statErr != nil {
		_ = handle.Close()
		return nil, fmt.Errorf("stat artifact sweep key %s: %w", tmpPath, statErr)
	}
	if err := validateArtifactSweepSecret(tmpPath, info); err != nil {
		_ = handle.Close()
		discardUnpublishedArtifactSweepKey(tmpPath, info)
		return nil, err
	}
	if n, writeErr := handle.Write(drawn); writeErr != nil || n != len(drawn) {
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		if written, err := handle.Stat(); err == nil {
			info = written
		}
		_ = handle.Close()
		discardUnpublishedArtifactSweepKey(tmpPath, info)
		return nil, fmt.Errorf("write artifact sweep key %s: %w", tmpPath, writeErr)
	}
	if written, err := handle.Stat(); err == nil {
		info = written
	}
	if closeErr := handle.Close(); closeErr != nil {
		discardUnpublishedArtifactSweepKey(tmpPath, info)
		return nil, fmt.Errorf("close artifact sweep key %s: %w", tmpPath, closeErr)
	}
	if pubErr := artifactSweepPublishKey(tmpPath, path); pubErr != nil {
		discardUnpublishedArtifactSweepKey(tmpPath, info)
		if errors.Is(pubErr, fsutil.ErrPublishCollision) || os.IsExist(pubErr) {
			return readArtifactSweepSecret(path)
		}
		return nil, fmt.Errorf("publish artifact sweep key %s: %w", path, pubErr)
	}
	published, err := readArtifactSweepSecret(path)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(published, drawn) {
		return nil, fmt.Errorf("artifact sweep key %s changed during creation", path)
	}
	return published, nil
}

func discardUnpublishedArtifactSweepKey(path string, created os.FileInfo) {
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(created, current) {
		return
	}
	if err := artifactSweepUnlinkVerified(afero.NewOsFs(), path, created); err != nil {
		logging.Warnf("artifact sweep key %s: incomplete key not discarded: %v", path, err)
	}
}

func readArtifactSweepSecret(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|artifactSweepKeyReadFlags, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := artifactSweepStatKey(f)
	if err != nil {
		return nil, fmt.Errorf("stat artifact sweep key %s: %w", path, err)
	}
	if err := validateArtifactSweepSecret(path, info); err != nil {
		return nil, err
	}
	key, err := artifactSweepReadKey(f)
	if err != nil {
		return nil, fmt.Errorf("read artifact sweep key %s: %w", path, err)
	}
	if len(key) != artifactStageSecretBytes {
		return nil, fmt.Errorf("artifact sweep key %s corrupt (want %d bytes, got %d)", path, artifactStageSecretBytes, len(key))
	}
	return key, nil
}

func validateArtifactSweepSecret(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("artifact sweep key %s is not a regular file (mode %v)", path, info.Mode())
	}
	if secure := secureArtifactSweepSecret; secure != nil {
		return secure(path, info)
	}
	return nil
}

func computeArtifactStageSeal(manifest *artifactStageManifest) ([]byte, error) {
	key, err := artifactSweepSecretKey()
	if err != nil {
		return nil, err
	}
	unsigned := *manifest
	unsigned.Seal = ""
	body, err := artifactSweepMarshal(&unsigned)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(body)
	return mac.Sum(nil), nil
}

func sealArtifactStageManifest(manifest *artifactStageManifest) error {
	manifest.Seal = ""
	sum, err := computeArtifactStageSeal(manifest)
	if err != nil {
		return err
	}
	manifest.Seal = hex.EncodeToString(sum)
	return nil
}

func artifactStageSealed(manifest *artifactStageManifest) bool {
	if manifest.Seal == "" {
		return false
	}
	got, err := hex.DecodeString(manifest.Seal)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	sum, err := computeArtifactStageSeal(manifest)
	return err == nil && hmac.Equal(got, sum)
}

func sealArtifactStageManifestBestEffort(root string, manifest *artifactStageManifest) {
	if err := sealArtifactStageManifest(manifest); err != nil {
		logging.Warnf("artifact staging manifest seal unavailable for %s: %v — the unsealed tree is never auto-swept", root, err)
	}
}
