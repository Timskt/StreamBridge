package media

import (
	"fmt"
	"sync"

	"github.com/yapingcat/gomedia/go-mpeg2"
)

type PSFrame struct {
	Payload          []byte
	Timestamp90k     uint32
	Random           bool
	Marker           bool
	Discontinuity    bool
	RecoveryRequired bool
}

type ProgramMuxer struct {
	mu           sync.Mutex
	muxer        *mpeg2.PSMuxer
	videoCodec   Codec
	videoStream  uint8
	audioCodec   Codec
	audioStream  uint8
	lastVideoDTS uint64
	lastAudioDTS uint64
}

func NewProgramMuxer(videoCodec, audioCodec Codec) (*ProgramMuxer, error) {
	muxer := mpeg2.NewPsMuxer()
	var videoType mpeg2.PS_STREAM_TYPE
	switch videoCodec {
	case CodecH264:
		videoType = mpeg2.PS_STREAM_H264
	case CodecH265:
		videoType = mpeg2.PS_STREAM_H265
	default:
		return nil, fmt.Errorf("unsupported PS video codec %q", videoCodec)
	}
	program := &ProgramMuxer{muxer: muxer, videoCodec: videoCodec}
	program.videoStream = muxer.AddStream(videoType)
	switch audioCodec {
	case "":
	case CodecG711A:
		program.audioCodec = audioCodec
		program.audioStream = muxer.AddStream(mpeg2.PS_STREAM_G711A)
	case CodecG711U:
		program.audioCodec = audioCodec
		program.audioStream = muxer.AddStream(mpeg2.PS_STREAM_G711U)
	default:
		return nil, fmt.Errorf("unsupported PS audio codec %q", audioCodec)
	}
	return program, nil
}

func (m *ProgramMuxer) Mux(unit AccessUnit) ([]PSFrame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var stream uint8
	var data []byte
	switch unit.Codec {
	case m.videoCodec:
		stream = m.videoStream
		data = unit.AnnexB()
	case m.audioCodec:
		if m.audioCodec == "" {
			return nil, nil
		}
		stream = m.audioStream
		data = unit.Payload
	default:
		return nil, nil
	}
	if len(data) == 0 {
		return nil, nil
	}
	var payload []byte
	m.muxer.OnPacket = func(packet []byte) {
		payload = append(payload, packet...)
	}
	pts := MillisecondsFrom90k(unit.PTS90k) + 40
	dts := MillisecondsFrom90k(unit.DTS90k) + 40
	if unit.IsVideo() {
		if dts < m.lastVideoDTS {
			return nil, fmt.Errorf("video DTS is not monotonic")
		}
		m.lastVideoDTS = dts
	} else {
		if dts < m.lastAudioDTS {
			return nil, fmt.Errorf("audio DTS is not monotonic")
		}
		m.lastAudioDTS = dts
	}
	if err := m.muxer.Write(stream, data, pts, dts); err != nil {
		return nil, err
	}
	if len(payload) == 0 {
		return nil, nil
	}
	return []PSFrame{{
		Payload: payload, Timestamp90k: uint32(unit.PTS90k),
		Random: unit.Random, Marker: unit.IsVideo(), Discontinuity: unit.Discontinuity, RecoveryRequired: unit.Discontinuity,
	}}, nil
}
