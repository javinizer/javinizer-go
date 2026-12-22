package mediainfo

import (
	"context"
	"fmt"
	"io"

	"github.com/Eyevinn/mp4ff/mp4"
)

type mp4Prober struct{}

func newMP4Prober() *mp4Prober {
	return &mp4Prober{}
}

func (p *mp4Prober) Name() string {
	return mp4Format
}

func (p *mp4Prober) canProbe(header []byte) bool {
	if len(header) >= 8 {
		return header[4] == 'f' && header[5] == 't' && header[6] == 'y' && header[7] == 'p'
	}
	return false
}

func (p *mp4Prober) Probe(_ context.Context, f FileReader) (*VideoInfo, error) {
	return analyzeMP4(f)
}

func analyzeMP4(f FileReader) (*VideoInfo, error) {
	info := &VideoInfo{
		Container: mp4Format,
	}

	mp4File, err := mp4.DecodeFile(f, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		_, _ = f.Seek(0, io.SeekStart)
		return analyzeMP4Fallback(f)
	}

	var fileSize int64
	if stat, ok := f.(fileReaderStat); ok {
		if fi, err := stat.Stat(); err == nil {
			fileSize = fi.Size()
		}
	}

	var movieDuration uint64
	var movieTimescale uint64
	if mp4File.Moov != nil && mp4File.Moov.Mvhd != nil {
		movieDuration = mp4File.Moov.Mvhd.Duration
		movieTimescale = uint64(mp4File.Moov.Mvhd.Timescale)
	}

	if mp4File.Moov != nil {
		for _, trak := range mp4File.Moov.Traks {
			if trak.Mdia == nil || trak.Mdia.Hdlr == nil {
				continue
			}

			handlerType := trak.Mdia.Hdlr.HandlerType

			if handlerType == "vide" {
				if err := extractMP4VideoInfo(trak, info); err == nil {
					if trak.Mdia.Mdhd != nil && info.Duration == 0 {
						trackDuration := trak.Mdia.Mdhd.Duration
						trackTimescale := trak.Mdia.Mdhd.Timescale
						if trackTimescale > 0 {
							info.Duration = float64(trackDuration) / float64(trackTimescale)
						}
					}
					if trak.Mdia.Mdhd != nil && info.FrameRate == 0 {
						info.FrameRate = calcMP4FrameRate(trak)
					}
				}
			}

			if handlerType == "soun" {
				_ = extractMP4AudioInfo(trak, info)
			}
		}
	}

	if info.Duration == 0 && movieTimescale > 0 {
		info.Duration = float64(movieDuration) / float64(movieTimescale)
	}

	if info.Duration > 0 && fileSize > 0 {
		info.Bitrate = int((float64(fileSize) * 8) / info.Duration / 1000)
	}

	if info.Width > 0 && info.Height > 0 {
		info.AspectRatio = float64(info.Width) / float64(info.Height)
	}

	return info, nil
}

func calcMP4FrameRate(trak *mp4.TrakBox) float64 {
	if trak.Mdia == nil || trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil {
		return 0
	}
	stts := trak.Mdia.Minf.Stbl.Stts
	if stts == nil || len(stts.SampleCount) == 0 {
		return 0
	}

	var totalSamples uint32
	var totalDelta uint64
	for i := range stts.SampleCount {
		totalSamples += stts.SampleCount[i]
		totalDelta += uint64(stts.SampleCount[i]) * uint64(stts.SampleTimeDelta[i])
	}

	if totalDelta == 0 {
		return 0
	}

	timescale := trak.Mdia.Mdhd.Timescale
	if timescale == 0 {
		return 0
	}

	fps := float64(totalSamples) * float64(timescale) / float64(totalDelta)

	if isFieldBasedStream(stts, timescale) {
		fps /= 2
	}

	return fps
}

func isFieldBasedStream(stts *mp4.SttsBox, timescale uint32) bool {
	var totalSamples uint32
	for i := range stts.SampleCount {
		totalSamples += stts.SampleCount[i]
	}
	if totalSamples == 0 {
		return false
	}
	var totalDelta uint64
	for i := range stts.SampleCount {
		totalDelta += uint64(stts.SampleCount[i]) * uint64(stts.SampleTimeDelta[i])
	}
	avgDelta := float64(totalDelta) / float64(totalSamples)
	return isFieldBasedDelta(avgDelta, float64(timescale))
}

func extractMP4VideoInfo(trak *mp4.TrakBox, info *VideoInfo) error {
	if trak.Mdia == nil || trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
		return fmt.Errorf("missing sample description")
	}

	stsd := trak.Mdia.Minf.Stbl.Stsd

	for _, child := range stsd.Children {
		switch entry := child.(type) {
		case *mp4.VisualSampleEntryBox:
			info.VideoCodec = mapMP4VideoCodec(entry.Type())

			info.Width = int(entry.Width)
			info.Height = int(entry.Height)

			for _, avcChild := range entry.Children {
				switch avcChild.Type() {
				case "avcC":
					info.VideoCodec = "h264"
				case "hvcC":
					info.VideoCodec = "hevc"
				case "vpcC":
					info.VideoCodec = "vp9"
				}
			}

			return nil
		}
	}

	return fmt.Errorf("no visual sample entry found")
}

func extractMP4AudioInfo(trak *mp4.TrakBox, info *VideoInfo) error {
	if trak.Mdia == nil || trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
		return fmt.Errorf("missing sample description")
	}

	stsd := trak.Mdia.Minf.Stbl.Stsd

	for _, child := range stsd.Children {
		switch entry := child.(type) {
		case *mp4.AudioSampleEntryBox:
			info.AudioCodec = mapMP4AudioCodec(entry.Type())

			info.AudioChannels = int(entry.ChannelCount)
			info.SampleRate = int(entry.SampleRate)

			for _, audioChild := range entry.Children {
				if audioChild.Type() == "esds" {
					info.AudioCodec = "aac"
				}
			}

			return nil
		}
	}

	return fmt.Errorf("no audio sample entry found")
}

func mapMP4VideoCodec(fourcc string) string {
	switch fourcc {
	case "avc1", "avc3":
		return "h264"
	case "hvc1", "hev1":
		return "hevc"
	case "vp09":
		return "vp9"
	case "vp08":
		return "vp8"
	case "av01":
		return "av1"
	case "mp4v":
		return "mpeg4"
	default:
		return fourcc
	}
}

func mapMP4AudioCodec(fourcc string) string {
	switch fourcc {
	case "mp4a":
		return "aac"
	case ".mp3", "mp3 ":
		return "mp3"
	case "ac-3":
		return "ac3"
	case "ec-3":
		return "eac3"
	case "opus":
		return "opus"
	case "fLaC":
		return "flac"
	default:
		return fourcc
	}
}
