package mediainfo

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// FileReader combines io.Reader, io.ReaderAt and io.Seeker to abstract file access for native probers.
type FileReader interface {
	io.Reader
	io.ReaderAt
	io.Seeker
}

type fileReaderStat interface {
	FileReader
	Stat() (os.FileInfo, error)
	Name() string
}

type prober interface {
	Name() string

	canProbe(header []byte) bool

	Probe(ctx context.Context, f FileReader) (*VideoInfo, error)
}

type proberRegistry struct {
	probers    []prober
	cliProber  *cliProber
	cliEnabled bool
}

func newProberRegistry(cfg *mediaInfoConfig) *proberRegistry {
	registry := &proberRegistry{
		probers:    make([]prober, 0),
		cliEnabled: cfg != nil && cfg.CLIEnabled,
	}

	registry.Register(newMOVProber())
	registry.Register(newMP4Prober())
	registry.Register(newMKVProber())
	registry.Register(newAVIProber())

	if registry.cliEnabled && cfg != nil {
		registry.cliProber = newCLIProber(cfg)
	}

	return registry
}

func (r *proberRegistry) Register(p prober) {
	r.probers = append(r.probers, p)
}

func (r *proberRegistry) findProber(header []byte) prober {
	for _, prober := range r.probers {
		if prober.canProbe(header) {
			return prober
		}
	}
	return nil
}

func (r *proberRegistry) probeWithFallback(ctx context.Context, f FileReader) (*VideoInfo, error) {
	header := make([]byte, 16)
	n, err := f.ReadAt(header, 0)
	if err != nil || n < 16 {
		return nil, fmt.Errorf("failed to read file header: %w", err)
	}

	_, err = f.Seek(0, io.SeekStart)
	if err != nil {
		return nil, fmt.Errorf("failed to reset file pointer: %w", err)
	}

	prober := r.findProber(header)
	var nativeErr error
	if prober != nil {
		info, err := prober.Probe(ctx, f)
		if err == nil {
			return info, nil
		}
		nativeErr = fmt.Errorf("%s parser failed: %w", prober.Name(), err)
		logging.Debugf("mediainfo: %s native parser failed: %v", prober.Name(), err)
	}

	if r.cliProber != nil {
		_, _ = f.Seek(0, io.SeekStart)
		return r.cliProber.Probe(ctx, f)
	}

	if nativeErr != nil {
		return nil, nativeErr
	}

	container := detectContainer(header)
	return nil, fmt.Errorf("unsupported container format: %s (no native parser or CLI fallback)", container)
}

type mediaInfoConfig struct {
	CLIEnabled bool
	CLIPath    string
	CLITimeout int
}

func defaultMediaInfoConfig() *mediaInfoConfig {
	return &mediaInfoConfig{
		CLIEnabled: false,
		CLIPath:    "mediainfo",
		CLITimeout: 30,
	}
}
