package mediainfo

import (
	"context"
)

type movProber struct {
	mp4Prober *mp4Prober
}

func newMOVProber() *movProber {
	return &movProber{
		mp4Prober: newMP4Prober(),
	}
}

func (p *movProber) Name() string {
	return "mov"
}

func (p *movProber) canProbe(header []byte) bool {
	if len(header) < 12 {
		return false
	}

	if header[4] != 'f' || header[5] != 't' || header[6] != 'y' || header[7] != 'p' {
		return false
	}

	brand := string(header[8:12])

	if brand == "qt  " {
		return true
	}

	if brand == "M4V " || brand == "M4A " || brand == "M4B " || brand == "M4P " {
		return true
	}

	if brand == "F4V " || brand == "F4A " || brand == "F4B " {
		return true
	}

	return false
}

func (p *movProber) Probe(_ context.Context, f FileReader) (*VideoInfo, error) {
	info, err := analyzeMP4(f)
	if err != nil {
		return nil, err
	}

	info.Container = "mov"

	info.VideoCodec = mapMOVVideoCodec(info.VideoCodec)
	info.AudioCodec = mapMOVAudioCodec(info.AudioCodec)

	return info, nil
}

var movVideoCodecs = map[string]string{
	"apch": "prores_422_hq", "apcn": "prores_422", "apcs": "prores_422_lt",
	"apco": "prores_422_proxy", "ap4h": "prores_4444", "ap4x": "prores_4444_xq",
	"dvcp": "dvcpro", "dvpp": "dvcpro", "dvc ": "dv", "dvsd": "dv",
	"dvh5": "dvcpro_hd", "dvh6": "dvcpro_hd", "mjp2": "jpeg2000", "jpeg": codecMJPEG,
	"png ": "png", "rle ": "quicktime_rle", "rpza": "quicktime_rpza", "smc ": "quicktime_smc",
	"SVQ1": "sorenson_video_1", "SVQ3": "sorenson_video_3", "mp4v": codecMPEG4,
}

var movAudioCodecs = map[string]string{
	"sowt": "pcm_s16le", "twos": "pcm_s16be", "in24": "pcm_s24le", "in32": "pcm_s32le",
	"fl32": "pcm_f32le", "fl64": "pcm_f64le", "ulaw": "pcm_mulaw", "alaw": "pcm_alaw",
	"ima4": "adpcm_ima_qt", "MAC3": "mace3", "MAC6": "mace6",
	"Qclp": "qcelp", "QDM2": "qdm2", "QDMC": "qdmc", "alac": "alac",
}

func mapMOVVideoCodec(codec string) string {
	if mapped, ok := movVideoCodecs[codec]; ok {
		return mapped
	}
	return codec
}

func mapMOVAudioCodec(codec string) string {
	if mapped, ok := movAudioCodecs[codec]; ok {
		return mapped
	}
	return codec
}
