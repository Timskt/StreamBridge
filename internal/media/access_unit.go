package media

import (
	"errors"
	"time"
)

const MaxAccessUnitSize = 8 << 20

var ErrAccessUnitTooLarge = errors.New("access unit exceeds 8 MiB")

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
	Placeholder   bool // offline slate, ineligible for event snapshots
	Received      time.Time
}

func (u AccessUnit) IsVideo() bool {
	return u.Codec == CodecH264 || u.Codec == CodecH265
}

func (u AccessUnit) IsAudio() bool {
	return u.Codec == CodecG711A || u.Codec == CodecG711U
}

// Size reports the elementary-stream byte size including Annex B start codes.
func (u AccessUnit) Size() int {
	size := len(u.Payload)
	if size > MaxAccessUnitSize {
		return MaxAccessUnitSize + 1
	}
	for _, nalu := range u.NALUs {
		if size > MaxAccessUnitSize-len(annexBStartCode) || len(nalu) > MaxAccessUnitSize-size-len(annexBStartCode) {
			return MaxAccessUnitSize + 1
		}
		size += len(nalu) + len(annexBStartCode)
	}
	return size
}

var annexBStartCode = []byte{0, 0, 0, 1}

func (u AccessUnit) annexBSize() int {
	size := 0
	for _, nalu := range u.NALUs {
		if size > MaxAccessUnitSize-len(annexBStartCode) || len(nalu) > MaxAccessUnitSize-size-len(annexBStartCode) {
			return MaxAccessUnitSize + 1
		}
		size += len(nalu) + len(annexBStartCode)
	}
	return size
}

func (u AccessUnit) writeAnnexB(write func([]byte)) {
	for _, nalu := range u.NALUs {
		write(annexBStartCode)
		write(nalu)
	}
}

func (u AccessUnit) AnnexB() []byte {
	data := make([]byte, 0, u.annexBSize())
	u.writeAnnexB(func(part []byte) {
		data = append(data, part...)
	})
	return data
}
