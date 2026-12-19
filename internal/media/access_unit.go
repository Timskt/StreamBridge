package media

import "time"

type Codec string

const (
	CodecH264  Codec = "H264"
	CodecH265  Codec = "H265"
	CodecG711A Codec = "G711A"
	CodecG711U Codec = "G711U"
)

type AccessUnit struct {
	Codec         Codec
	NALUs         [][]byte
	Payload       []byte
	PTS90k        int64
	DTS90k        int64
	Random        bool
	Discontinuity bool
	Received      time.Time
}

func (u AccessUnit) IsVideo() bool {
	return u.Codec == CodecH264 || u.Codec == CodecH265
}

func (u AccessUnit) IsAudio() bool {
	return u.Codec == CodecG711A || u.Codec == CodecG711U
}

func (u AccessUnit) AnnexB() []byte {
	var size int
	for _, nalu := range u.NALUs {
		size += 4 + len(nalu)
	}
	data := make([]byte, 0, size)
	for _, nalu := range u.NALUs {
		data = append(data, 0, 0, 0, 1)
		data = append(data, nalu...)
	}
	return data
}
