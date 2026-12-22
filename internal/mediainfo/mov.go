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

func mapMOVVideoCodec(codec string) string {
	switch codec {
	case "apch":
		return "prores_422_hq"
	case "apcn":
		return "prores_422"
	case "apcs":
		return "prores_422_lt"
	case "apco":
		return "prores_422_proxy"
	case "ap4h":
		return "prores_4444"
	case "ap4x":
		return "prores_4444_xq"
	case "dvcp", "dvpp":
		return "dvcpro"
	case "dvc ", "dvsd":
		return "dv"
	case "dvh5", "dvh6":
		return "dvcpro_hd"
	case "mjp2":
		return "jpeg2000"
	case "jpeg":
		return "mjpeg"
	case "png ":
		return "png"
	case "rle ":
		return "quicktime_rle"
	case "rpza":
		return "quicktime_rpza"
	case "smc ":
		return "quicktime_smc"
	case "SVQ1":
		return "sorenson_video_1"
	case "SVQ3":
		return "sorenson_video_3"
	case "mp4v":
		return codecMPEG4
	default:
		return codec
	}
}

func mapMOVAudioCodec(codec string) string {
	switch codec {
	case "sowt":
		return "pcm_s16le"
	case "twos":
		return "pcm_s16be"
	case "in24":
		return "pcm_s24le"
	case "in32":
		return "pcm_s32le"
	case "fl32":
		return "pcm_f32le"
	case "fl64":
		return "pcm_f64le"
	case "ulaw":
		return "pcm_mulaw"
	case "alaw":
		return "pcm_alaw"
	case "ima4":
		return "adpcm_ima_qt"
	case "MAC3":
		return "mace3"
	case "MAC6":
		return "mace6"
	case "Qclp":
		return "qcelp"
	case "QDM2":
		return "qdm2"
	case "QDMC":
		return "qdmc"
	case "alac":
		return "alac"
	default:
		return codec
	}
}
