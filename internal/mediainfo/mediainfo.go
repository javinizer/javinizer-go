package mediainfo

import (
	"context"
	"fmt"
	"os"
)

const codecUnknown = "unknown"

// VideoInfo contains metadata extracted from a video file
type VideoInfo struct {
	VideoCodec  string
	Width       int
	Height      int
	Duration    float64
	Bitrate     int
	AspectRatio float64
	FrameRate   float64

	AudioCodec    string
	AudioChannels int
	SampleRate    int

	Container string
}

// Analyze extracts metadata from a video file using the proberRegistry
func Analyze(ctx context.Context, filePath string) (*VideoInfo, error) {
	return analyzeWithConfig(ctx, filePath, nil)
}

func analyzeWithConfig(ctx context.Context, filePath string, cfg *mediaInfoConfig) (*VideoInfo, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context cannot be nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("media analysis canceled before opening file: %w", err)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer func() { _ = f.Close() }()

	if cfg == nil {
		cfg = defaultMediaInfoConfig()
	}
	registry := newProberRegistry(cfg)

	info, err := registry.probeWithFallback(ctx, f)
	if err != nil {
		return nil, err
	}

	if info.Width > 0 && info.Height > 0 {
		info.AspectRatio = float64(info.Width) / float64(info.Height)
	}

	return info, nil
}

func detectContainer(header []byte) string {
	if len(header) >= 8 {
		if header[4] == 'f' && header[5] == 't' && header[6] == 'y' && header[7] == 'p' {
			return mp4Format
		}
	}

	if len(header) >= 4 {
		if header[0] == 0x1A && header[1] == 0x45 && header[2] == 0xDF && header[3] == 0xA3 {
			return "mkv"
		}
	}

	if len(header) >= 12 {
		if header[0] == 'R' && header[1] == 'I' && header[2] == 'F' && header[3] == 'F' &&
			header[8] == 'A' && header[9] == 'V' && header[10] == 'I' {
			return "avi"
		}
	}

	return codecUnknown
}

// GetResolution returns human-readable resolution string
func (v *VideoInfo) GetResolution() string {
	if v.Height >= 2160 {
		return "4K"
	} else if v.Height >= 1080 {
		return "1080p"
	} else if v.Height >= 720 {
		return "720p"
	} else if v.Height >= 480 {
		return "480p"
	}
	return "SD"
}
