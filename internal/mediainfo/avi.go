package mediainfo

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
)

type aviProber struct{}

func newAVIProber() *aviProber {
	return &aviProber{}
}

func (p *aviProber) Name() string {
	return "avi"
}

func (p *aviProber) canProbe(header []byte) bool {
	if len(header) >= 12 {
		return header[0] == 'R' && header[1] == 'I' && header[2] == 'F' && header[3] == 'F' &&
			header[8] == 'A' && header[9] == 'V' && header[10] == 'I'
	}
	return false
}

func (p *aviProber) Probe(_ context.Context, f FileReader) (*VideoInfo, error) {
	return analyzeAVI(f)
}

type riffChunk struct {
	FourCC [4]byte
	Size   uint32
}

type aviMainHeader struct {
	MicroSecPerFrame    uint32
	MaxBytesPerSec      uint32
	PaddingGranularity  uint32
	Flags               uint32
	TotalFrames         uint32
	InitialFrames       uint32
	Streams             uint32
	SuggestedBufferSize uint32
	Width               uint32
	Height              uint32
	Reserved            [4]uint32
}

type aviStreamHeader struct {
	Type                [4]byte
	Handler             [4]byte
	Flags               uint32
	Priority            uint16
	Language            uint16
	InitialFrames       uint32
	Scale               uint32
	Rate                uint32
	Start               uint32
	Length              uint32
	SuggestedBufferSize uint32
	Quality             uint32
	SampleSize          uint32
	Frame               [4]uint16
}

func readAVIMainHeader(f io.ReadSeeker, info *VideoInfo) (int64, error) {
	var mainHeader aviMainHeader
	if err := binary.Read(f, binary.LittleEndian, &mainHeader); err != nil {
		return 0, fmt.Errorf("failed to read avih: %w", err)
	}
	info.Width = int(mainHeader.Width)
	info.Height = int(mainHeader.Height)
	info.Duration = float64(uint64(mainHeader.TotalFrames)*uint64(mainHeader.MicroSecPerFrame)) / 1000000.0
	if mainHeader.MicroSecPerFrame > 0 {
		info.FrameRate = 1000000.0 / float64(mainHeader.MicroSecPerFrame)
	}
	return int64(binary.Size(mainHeader)), nil
}

func applyAVIStreamInfo(info *VideoInfo, s *streamInfo, videoFound, audioFound *bool) {
	if s.isVideo && !*videoFound {
		info.VideoCodec = s.codec
		info.Width = s.width
		info.Height = s.height
		info.FrameRate = s.frameRate
		*videoFound = true
	} else if s.isAudio && !*audioFound {
		info.AudioCodec = s.codec
		info.AudioChannels = s.audioChannels
		info.SampleRate = s.audioSampleRate
		*audioFound = true
	}
}

func analyzeAVI(f FileReader) (*VideoInfo, error) {
	_, err := f.Seek(0, io.SeekStart)
	if err != nil {
		return nil, fmt.Errorf("seek failed: %w", err)
	}

	info := &VideoInfo{
		Container: "avi",
	}

	var riffHeader riffChunk
	if err := binary.Read(f, binary.LittleEndian, &riffHeader); err != nil {
		return nil, fmt.Errorf("failed to read RIFF header: %w", err)
	}
	if string(riffHeader.FourCC[:]) != "RIFF" {
		return nil, fmt.Errorf("invalid RIFF signature")
	}

	var formType [4]byte
	if err := binary.Read(f, binary.LittleEndian, &formType); err != nil {
		return nil, fmt.Errorf("failed to read form type: %w", err)
	}
	if string(formType[:]) != "AVI " {
		return nil, fmt.Errorf("not an AVI file")
	}

	videoStreamFound := false
	audioStreamFound := false

	for {
		var chunk riffChunk
		if err := binary.Read(f, binary.LittleEndian, &chunk); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("failed to read chunk: %w", err)
		}

		fourCC := string(chunk.FourCC[:])
		currentPos, _ := f.Seek(0, io.SeekCurrent)

		switch fourCC {
		case "LIST":
			if chunk.Size < 4 {
				return nil, fmt.Errorf("invalid LIST chunk size %d", chunk.Size)
			}
			var listType [4]byte
			if err := binary.Read(f, binary.LittleEndian, &listType); err != nil {
				return nil, fmt.Errorf("failed to read list type: %w", err)
			}
			listTypeStr := string(listType[:])

			switch listTypeStr {
			case "hdrl":
				if err := parseHdrlList(f, info, currentPos+4, chunk.Size-4, &videoStreamFound, &audioStreamFound); err != nil {
					return nil, err
				}
				if _, err := f.Seek(currentPos+int64(chunk.Size), io.SeekStart); err != nil {
					return nil, fmt.Errorf("failed to seek to end of hdrl list: %w", err)
				}
			case "strl":
				s, err := parseStrlList(f, currentPos+4, chunk.Size-4)
				if err != nil {
					return nil, err
				}
				applyAVIStreamInfo(info, s, &videoStreamFound, &audioStreamFound)
				if _, err := f.Seek(currentPos+int64(chunk.Size), io.SeekStart); err != nil {
					return nil, fmt.Errorf("failed to seek to end of stream list: %w", err)
				}
			default:
				if _, err := f.Seek(currentPos+int64(chunk.Size), io.SeekStart); err != nil {
					return nil, fmt.Errorf("failed to seek over list chunk: %w", err)
				}
			}

		case "avih":
			if _, err := readAVIMainHeader(f, info); err != nil {
				return nil, err
			}

		default:
			if _, err := f.Seek(currentPos+int64(chunk.Size), io.SeekStart); err != nil {
				return nil, fmt.Errorf("failed to seek over unknown chunk: %w", err)
			}
		}

		if chunk.Size%2 != 0 {
			if _, err := f.Seek(1, io.SeekCurrent); err != nil {
				return nil, fmt.Errorf("failed to align to word boundary: %w", err)
			}
		}
	}

	if fileSize := fileSizeFromReader(f); fileSize > 0 && info.Duration > 0 {
		info.Bitrate = int(float64(fileSize*8) / info.Duration / 1000)
	}

	return info, nil
}

type streamInfo struct {
	isVideo         bool
	isAudio         bool
	codec           string
	width           int
	height          int
	frameRate       float64
	audioChannels   int
	audioSampleRate int
	audioBitrate    int
}

func parseHdrlList(f io.ReadSeeker, info *VideoInfo, startPos int64, size uint32, videoStreamFound, audioStreamFound *bool) error {
	endPos := startPos + int64(size)

	for {
		currentPos, _ := f.Seek(0, io.SeekCurrent)
		if currentPos >= endPos {
			break
		}

		var chunk riffChunk
		if err := binary.Read(f, binary.LittleEndian, &chunk); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("failed to read chunk in hdrl: %w", err)
		}

		fourCC := string(chunk.FourCC[:])
		chunkDataPos, _ := f.Seek(0, io.SeekCurrent)

		switch fourCC {
		case "avih":
			headerSize, err := readAVIMainHeader(f, info)
			if err != nil {
				return err
			}
			if int64(chunk.Size) > headerSize {
				if _, err := f.Seek(chunkDataPos+int64(chunk.Size), io.SeekStart); err != nil {
					return fmt.Errorf("failed to seek to end of avih: %w", err)
				}
			}

		case "LIST":
			if chunk.Size < 4 {
				return fmt.Errorf("invalid LIST chunk size %d", chunk.Size)
			}
			var listType [4]byte
			if err := binary.Read(f, binary.LittleEndian, &listType); err != nil {
				return fmt.Errorf("failed to read strl list type: %w", err)
			}
			if string(listType[:]) == "strl" {
				s, err := parseStrlList(f, chunkDataPos+4, chunk.Size-4)
				if err != nil {
					return err
				}
				applyAVIStreamInfo(info, s, videoStreamFound, audioStreamFound)
			}
			if _, err := f.Seek(chunkDataPos+int64(chunk.Size), io.SeekStart); err != nil {
				return fmt.Errorf("failed to seek to end of list: %w", err)
			}

		default:
			_, _ = f.Seek(chunkDataPos+int64(chunk.Size), io.SeekStart)
		}

		if chunk.Size%2 != 0 {
			_, _ = f.Seek(1, io.SeekCurrent)
		}
	}

	return nil
}

func parseStrlList(f io.ReadSeeker, startPos int64, size uint32) (*streamInfo, error) {
	endPos := startPos + int64(size)
	stream := &streamInfo{}

	for {
		currentPos, _ := f.Seek(0, io.SeekCurrent)
		if currentPos >= endPos {
			break
		}

		var chunk riffChunk
		if err := binary.Read(f, binary.LittleEndian, &chunk); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("failed to read chunk in strl: %w", err)
		}

		fourCC := string(chunk.FourCC[:])
		chunkDataPos, _ := f.Seek(0, io.SeekCurrent)

		switch fourCC {
		case "strh":
			var streamHeader aviStreamHeader
			if err := binary.Read(f, binary.LittleEndian, &streamHeader); err != nil {
				return nil, fmt.Errorf("failed to read strh: %w", err)
			}

			streamType := string(streamHeader.Type[:])
			switch streamType {
			case "vids":
				stream.isVideo = true
				stream.codec = mapAVIVideoCodec(string(streamHeader.Handler[:]))

				if streamHeader.Scale > 0 {
					stream.frameRate = float64(streamHeader.Rate) / float64(streamHeader.Scale)
				}
			case "auds":
				stream.isAudio = true
			}
			if int64(chunk.Size) > int64(binary.Size(streamHeader)) {
				if _, err := f.Seek(chunkDataPos+int64(chunk.Size), io.SeekStart); err != nil {
					return nil, fmt.Errorf("failed to seek to end of strh: %w", err)
				}
			}

		case "strf":
			if stream.isVideo {
				var bitmapHeader struct {
					Size          uint32
					Width         int32
					Height        int32
					Planes        uint16
					BitCount      uint16
					Compression   [4]byte
					SizeImage     uint32
					XPelsPerMeter int32
					YPelsPerMeter int32
					ClrUsed       uint32
					ClrImportant  uint32
				}

				if err := binary.Read(f, binary.LittleEndian, &bitmapHeader); err != nil {
					return nil, fmt.Errorf("failed to read BITMAPINFOHEADER: %w", err)
				}

				stream.width = int(bitmapHeader.Width)
				if bitmapHeader.Height < 0 {
					stream.height = int(-bitmapHeader.Height)
				} else {
					stream.height = int(bitmapHeader.Height)
				}

				compressionCodec := mapAVIVideoCodec(string(bitmapHeader.Compression[:]))
				if compressionCodec != codecUnknown {
					stream.codec = compressionCodec
				}

			} else if stream.isAudio {
				var waveFormat struct {
					FormatTag      uint16
					Channels       uint16
					SamplesPerSec  uint32
					AvgBytesPerSec uint32
					BlockAlign     uint16
					BitsPerSample  uint16
				}

				if err := binary.Read(f, binary.LittleEndian, &waveFormat); err != nil {
					return nil, fmt.Errorf("failed to read WAVEFORMATEX: %w", err)
				}

				stream.audioChannels = int(waveFormat.Channels)
				stream.audioSampleRate = int(waveFormat.SamplesPerSec)
				stream.audioBitrate = int(waveFormat.AvgBytesPerSec * 8 / 1000)
				stream.codec = mapAVIAudioCodec(waveFormat.FormatTag)
			}

			if _, err := f.Seek(chunkDataPos+int64(chunk.Size), io.SeekStart); err != nil {
				return nil, fmt.Errorf("failed to seek to end of strl chunk: %w", err)
			}

		default:
			_, _ = f.Seek(chunkDataPos+int64(chunk.Size), io.SeekStart)
		}

		if chunk.Size%2 != 0 {
			_, _ = f.Seek(1, io.SeekCurrent)
		}
	}

	return stream, nil
}

var aviVideoCodecs = map[string]string{
	"H264": codecH264, "h264": codecH264, "X264": codecH264, "x264": codecH264, "AVC1": codecH264, "avc1": codecH264,
	"H265": codecH265, "h265": codecH265, "HEVC": codecH265, "hevc": codecH265, "HVC1": codecH265, "hvc1": codecH265,
	"XVID": "xvid", "xvid": "xvid", "DIVX": "divx", "divx": "divx", "DX50": "divx",
	"MP42": codecMPEG4, "mp42": codecMPEG4, "MPG4": codecMPEG4, "mpg4": codecMPEG4,
	"MP43": "mpeg4_v3", "mp43": "mpeg4_v3",
	"WMV1": "wmv1", "wmv1": "wmv1", "WMV2": "wmv2", "wmv2": "wmv2", "WMV3": "wmv3", "wmv3": "wmv3",
	"VP80": codecVP8, "vp80": codecVP8, "VP8 ": codecVP8, "vp8 ": codecVP8,
	"VP90": codecVP9, "vp90": codecVP9, "VP9 ": codecVP9, "vp9 ": codecVP9,
	"MJPG": codecMJPEG, "mjpg": codecMJPEG, "JPEG": codecMJPEG, "jpeg": codecMJPEG,
	"dvsd": "dv", "DVSD": "dv", "FFV1": "ffv1", "ffv1": "ffv1",
}

var aviAudioCodecs = map[uint16]string{
	0x0001: "pcm", 0x0002: "adpcm", 0x0003: "pcm_float",
	0x0050: "mp2", 0x0055: "mp3",
	0x0161: "wmav1", 0x0162: "wmav2", 0x0163: "wmav3",
	0x2000: "ac3", 0x2001: "dts", 0x00FF: "aac", 0xFFFE: "aac",
	0x0674: "vorbis", 0x6750: "opus", 0xF1AC: "flac",
}

func mapAVIVideoCodec(fourCC string) string {
	codec := ""
	for i := 0; i < len(fourCC) && fourCC[i] != 0; i++ {
		codec += string(fourCC[i])
	}
	if mapped, ok := aviVideoCodecs[codec]; ok {
		return mapped
	}
	if codec == "" {
		return codecUnknown
	}
	return codec
}

func mapAVIAudioCodec(formatTag uint16) string {
	if mapped, ok := aviAudioCodecs[formatTag]; ok {
		return mapped
	}
	return codecUnknown
}
