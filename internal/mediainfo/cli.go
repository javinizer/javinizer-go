package mediainfo

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type execRunner interface {
	output(ctx context.Context, name string, args ...string) ([]byte, error)
}

type realExecRunner struct{}

func (realExecRunner) output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

//nolint:unused // used by same-package tests
type mockExecRunner struct {
	outputFn func(ctx context.Context, name string, args ...string) ([]byte, error)
}

//nolint:unused // used by same-package tests
func (m *mockExecRunner) output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return m.outputFn(ctx, name, args...)
}

type cliProber struct {
	enabled    bool
	path       string
	timeout    int
	execRunner execRunner
}

func newCLIProber(cfg *mediaInfoConfig) *cliProber {
	if cfg == nil {
		cfg = defaultMediaInfoConfig()
	}
	return &cliProber{
		enabled:    cfg.CLIEnabled,
		path:       cfg.CLIPath,
		timeout:    cfg.CLITimeout,
		execRunner: realExecRunner{},
	}
}

func (p *cliProber) Name() string {
	return "mediainfo-cli"
}

func (p *cliProber) canProbe(_ []byte) bool {
	return p.enabled
}

func (p *cliProber) Probe(ctx context.Context, f FileReader) (*VideoInfo, error) {
	if !p.enabled {
		return nil, fmt.Errorf("MediaInfo CLI is disabled")
	}

	var filePath string
	if stat, ok := f.(fileReaderStat); ok {
		filePath = stat.Name()
	}
	if filePath == "" {
		return nil, fmt.Errorf("MediaInfo CLI requires a file path but FileReader does not expose Name")
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.timeout)*time.Second)
	defer cancel()

	output, err := p.execRunner.output(ctx, p.path, "--Output=JSON", filePath)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("mediainfo command timed out after %d seconds", p.timeout)
		}
		return nil, fmt.Errorf("mediainfo command failed: %w", err)
	}

	return parseMediaInfoJSON(output)
}

type mediaInfoJSON struct {
	Media struct {
		Track []struct {
			Type string `json:"@type"`

			Format         string `json:"Format"`
			Duration       string `json:"Duration"`
			OverallBitRate string `json:"OverallBitRate"`
			FileSize       string `json:"FileSize"`

			Width              string `json:"Width"`
			Height             string `json:"Height"`
			FrameRate          string `json:"FrameRate"`
			Format_Profile     string `json:"Format_Profile"`
			CodecID            string `json:"CodecID"`
			BitRate            string `json:"BitRate"`
			DisplayAspectRatio string `json:"DisplayAspectRatio"`

			Channels       string `json:"Channels"`
			SamplingRate   string `json:"SamplingRate"`
			BitRate_Mode   string `json:"BitRate_Mode"`
			Format_Version string `json:"Format_Version"`
		} `json:"track"`
	} `json:"media"`
}

func parseMediaInfoJSON(data []byte) (*VideoInfo, error) {
	var miJSON mediaInfoJSON
	if err := json.Unmarshal(data, &miJSON); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	info := &VideoInfo{}

	for _, track := range miJSON.Media.Track {
		switch track.Type {
		case "General":
			info.Container = strings.ToLower(track.Format)

			if track.Duration != "" {
				if duration, err := parseFloat(track.Duration); err == nil {
					info.Duration = duration / 1000.0
				}
			}

			if track.OverallBitRate != "" {
				if bitrate, err := parseInt(track.OverallBitRate); err == nil {
					info.Bitrate = bitrate / 1000
				}
			}

		case "Video":
			codec := strings.ToLower(track.Format)
			if track.Format_Profile != "" {
				codec = fmt.Sprintf("%s_%s", codec, strings.ToLower(track.Format_Profile))
			}
			info.VideoCodec = normalizeCodecName(codec)

			if track.Width != "" {
				if width, err := parseInt(track.Width); err == nil {
					info.Width = width
				}
			}
			if track.Height != "" {
				if height, err := parseInt(track.Height); err == nil {
					info.Height = height
				}
			}

			if track.FrameRate != "" {
				if frameRate, err := parseFloat(track.FrameRate); err == nil {
					info.FrameRate = frameRate
				}
			}

		case "Audio":
			info.AudioCodec = strings.ToLower(track.Format)

			if track.Channels != "" {
				if channels, err := parseInt(track.Channels); err == nil {
					info.AudioChannels = channels
				}
			}

			if track.SamplingRate != "" {
				if sampleRate, err := parseInt(track.SamplingRate); err == nil {
					info.SampleRate = sampleRate
				}
			}
		}
	}

	return info, nil
}

func parseInt(s string) (int, error) {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "pixels", "")
	s = strings.ReplaceAll(s, "Hz", "")

	if strings.Contains(s, ".") {
		f, err := strconv.ParseFloat(s, 64)
		return int(f), err
	}

	return strconv.Atoi(s)
}

func parseFloat(s string) (float64, error) {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, " ", "")
	return strconv.ParseFloat(s, 64)
}

func normalizeCodecName(codec string) string {
	codec = strings.ToLower(codec)
	codec = strings.ReplaceAll(codec, " ", "_")
	codec = strings.ReplaceAll(codec, "/", "_")

	switch {
	case strings.Contains(codec, "avc"):
		return codecH264
	case strings.Contains(codec, "hevc"):
		return codecH265
	case strings.Contains(codec, "mpeg-4_visual"):
		return codecMPEG4
	case strings.Contains(codec, "mpeg_video"):
		return "mpeg"
	}

	return codec
}
