package media

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"
)

const (
	videoStream     = uint8(mpeg2.PES_STREAM_VIDEO)
	audioStream     = uint8(mpeg2.PES_STREAM_AUDIO)
	packHeaderSize  = 14
	pesMetadataSize = 3 + 10              // flags, header data length, PTS and DTS
	pesHeaderSize   = 6 + pesMetadataSize // start code, stream ID and length precede metadata
	maxPESPayload   = 0xffff - pesMetadataSize
)

// A shared monotonic origin keeps timestamps compact even on unpooled IDRs.
var psClockOrigin = time.Now()

// VideoTiming reports receive-to-PS and PS-to-writer durations for real video.
// Values are diagnostic only and do not affect the RTP clock or queue expiry.
func (f PSFrame) VideoTiming(writeStart time.Time) (time.Duration, time.Duration, bool) {
	if f.publishedAt == 0 {
		return 0, 0, false
	}
	queued := writeStart.Sub(psClockOrigin) - f.publishedAt
	if queued < 0 {
		return 0, 0, false
	}
	return f.processing, queued, true
}

type PSFrame struct {
	// Unit is populated only on the encoded, pre-mux branch. Its metadata
	// reference remains valid until Release. Its NALUs and audio payload are
	// shared read-only, just like the PS payload.
	Unit             *AccessUnit
	Codec            Codec
	Payload          []byte
	Timestamp90k     uint32
	DecodeTime90k    uint32
	Random           bool
	Marker           bool
	Discontinuity    bool
	RecoveryRequired bool
	publishedAt      time.Duration
	processing       time.Duration
	generation       uint32
	deadline         time.Time
	buffer           *psBuffer
}

type ProgramMuxer struct {
	mu           sync.Mutex
	headers      []byte
	scratch      *codec.BitStreamWriter
	started      bool
	videoCodec   Codec
	audioCodec   Codec
	lastVideoDTS uint64
	lastAudioDTS uint64
	muxRate      uint32
}

func NewProgramMuxer(videoCodec, audioCodec Codec) (*ProgramMuxer, error) {
	return NewProgramMuxerWithRate(videoCodec, audioCodec, 0)
}

// Both PS rate fields use 22 bits and units of 50 bytes/s. Keep the
// gomedia declarations for existing configurations, including their bound.
func NewProgramMuxerWithRate(videoCodec, audioCodec Codec, kbps int) (*ProgramMuxer, error) {
	if kbps < 0 || kbps > 1677721 {
		return nil, fmt.Errorf("PS mux rate out of range")
	}
	muxRate := uint32(6106)
	if kbps > 0 {
		muxRate = uint32((kbps*5 + 1) / 2)
	}
	var videoType, audioType mpeg2.PS_STREAM_TYPE
	switch videoCodec {
	case CodecH264:
		videoType = mpeg2.PS_STREAM_H264
	case CodecH265:
		videoType = mpeg2.PS_STREAM_H265
	default:
		return nil, fmt.Errorf("unsupported PS video codec %q", videoCodec)
	}
	switch audioCodec {
	case "":
	case CodecG711A:
		audioType = mpeg2.PS_STREAM_G711A
	case CodecG711U:
		audioType = mpeg2.PS_STREAM_G711U
	default:
		return nil, fmt.Errorf("unsupported PS audio codec %q", audioCodec)
	}
	return &ProgramMuxer{
		videoCodec: videoCodec,
		audioCodec: audioCodec,
		muxRate:    muxRate,
		headers:    programHeaders(videoType, audioType, max(26234, muxRate)),
		scratch:    codec.NewBitStreamWriter(pesHeaderSize),
	}, nil
}

// The stream set never changes. Encode the system header and program stream
// map once, retaining the map version used by gomedia's PSMuxer.
func programHeaders(video, audio mpeg2.PS_STREAM_TYPE, rateBound uint32) []byte {
	system := mpeg2.System_header{
		Rate_bound: rateBound, Video_bound: 1,
		Streams: []*mpeg2.Elementary_Stream{{
			Stream_id: videoStream, P_STD_buffer_bound_scale: 1, P_STD_buffer_size_bound: 400,
		}},
	}
	streamMap := mpeg2.Program_stream_map{
		Current_next_indicator: 1, Program_stream_map_version: 2,
		Stream_map: []*mpeg2.Elementary_stream_elem{mpeg2.NewElementary_stream_elem(uint8(video), videoStream)},
	}
	if audio != 0 {
		system.Audio_bound = 1
		system.Streams = append(system.Streams, &mpeg2.Elementary_Stream{Stream_id: audioStream, P_STD_buffer_size_bound: 32})
		streamMap.Program_stream_map_version++
		streamMap.Stream_map = append(streamMap.Stream_map, mpeg2.NewElementary_stream_elem(uint8(audio), audioStream))
	}
	buf := codec.NewBitStreamWriter(64)
	system.Encode(buf)
	streamMap.Encode(buf)
	return buf.Bits()
}

// gomedia stops at the first AUD or coded slice. Inspect the original NALUs
// directly so there is no need to split an assembled Annex B frame again.
func videoPrefix(unit AccessUnit) (aud []byte, keyframe bool) {
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 {
			continue
		}
		if unit.Codec == CodecH264 {
			typ := codec.H264NaluTypeWithoutStartCode(nalu)
			if typ == codec.H264_NAL_AUD {
				return nil, false
			}
			if codec.IsH264VCLNaluType(typ) {
				return mpeg2.H264_AUD_NALU, typ == codec.H264_NAL_I_SLICE
			}
		} else {
			typ := codec.H265NaluTypeWithoutStartCode(nalu)
			if typ == codec.H265_NAL_AUD {
				return nil, false
			}
			if codec.IsH265VCLNaluType(typ) {
				return mpeg2.H265_AUD_NALU, typ >= codec.H265_NAL_SLICE_BLA_W_LP && typ <= codec.H265_NAL_SLICE_CRA
			}
		}
	}
	return nil, false
}

// Mux returns independently owned payloads that can be retained indefinitely.
func (m *ProgramMuxer) Mux(unit AccessUnit) ([]PSFrame, error) {
	frame, err := m.mux(unit, nil)
	if err != nil || frame.Payload == nil {
		return nil, err
	}
	frame.Unit = &unit
	return []PSFrame{frame}, nil
}

// WriteUnit lends a pooled PS payload for the duration of a synchronous
// write. A pipe blocked by one encoder never holds the muxer lock.
func (m *ProgramMuxer) WriteUnit(w io.Writer, unit AccessUnit) error {
	frame, err := m.mux(unit, sharedPSBuffers)
	if err != nil || frame.Payload == nil {
		return err
	}
	defer frame.Release()
	n, err := w.Write(frame.Payload)
	if err == nil && n != len(frame.Payload) {
		return io.ErrShortWrite
	}
	return err
}

// MuxAndPublish shares one read-only PS buffer until all outputs finish.
func (m *ProgramMuxer) MuxAndPublish(unit AccessUnit, fanout *Fanout) error {
	frame, err := m.mux(unit, sharedPSBuffers)
	if err == ErrAccessUnitTooLarge {
		fanout.rejectOversized(&fanout.ps, unit.IsVideo())
	}
	if err != nil || frame.Payload == nil {
		return err
	}
	// A PS queue already owns the muxed bytes. Retaining the original AU as
	// well holds every NALU until the slowest reader releases its queue.
	if frame.Marker {
		if !unit.Received.IsZero() && !unit.Placeholder {
			now := time.Now()
			if elapsed := now.Sub(unit.Received); elapsed >= 0 {
				frame.processing = elapsed
				frame.publishedAt = now.Sub(psClockOrigin)
			}
		}
		fanout.latestPTS.Store(unit.PTS90k)
		fanout.hasPTS.Store(true)
	}
	if age := fanout.limits.MaxAge; age > 0 && !fanout.limits.QueueFromPublish && !unit.Received.IsZero() {
		frame.deadline = unit.Received.Add(age)
	}
	err = fanout.Publish(frame)
	frame.Release()
	return err
}

func (m *ProgramMuxer) mux(unit AccessUnit, pool *psBufferPool) (PSFrame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var size int
	switch unit.Codec {
	case m.videoCodec:
		size = unit.annexBSize()
	case m.audioCodec:
		if m.audioCodec == "" {
			return PSFrame{}, nil
		}
		size = len(unit.Payload)
	default:
		return PSFrame{}, nil
	}
	if unit.IsVideo() && (size > MaxAccessUnitSize || len(unit.Payload) > MaxAccessUnitSize-size) || unit.IsAudio() && size > MaxAccessUnitSize {
		return PSFrame{}, ErrAccessUnitTooLarge
	}
	if size == 0 {
		return PSFrame{}, nil
	}
	pts := MillisecondsFrom90k(unit.PTS90k) + 40
	dts := MillisecondsFrom90k(unit.DTS90k) + 40
	if unit.IsVideo() {
		if dts < m.lastVideoDTS {
			return PSFrame{}, fmt.Errorf("video DTS is not monotonic")
		}
		m.lastVideoDTS = dts
	} else {
		if dts < m.lastAudioDTS {
			return PSFrame{}, fmt.Errorf("audio DTS is not monotonic")
		}
		m.lastAudioDTS = dts
	}
	payload, buffer := m.encode(unit, size, pts*90, dts*90, pool)
	m.started = true
	return PSFrame{
		Codec: unit.Codec, Payload: payload, buffer: buffer, Timestamp90k: uint32(unit.PTS90k), DecodeTime90k: uint32(unit.DTS90k),
		Random: unit.Random, Marker: unit.IsVideo(), Discontinuity: unit.Discontinuity && unit.IsVideo(), RecoveryRequired: unit.Discontinuity && unit.IsVideo(),
	}, nil
}

func (m *ProgramMuxer) encode(unit AccessUnit, size int, pts, dts uint64, pool *psBufferPool) ([]byte, *psBuffer) {
	pes := mpeg2.PesPacket{
		Stream_id: audioStream, PTS_DTS_flags: 3, PES_header_data_length: 10,
		Pts: pts, Dts: dts,
	}
	var aud []byte
	var keyframe bool
	if unit.IsVideo() {
		pes.Stream_id = videoStream
		aud, keyframe = videoPrefix(unit)
		size += len(aud)
		if keyframe {
			pes.Data_alignment_indicator = 1
		}
	}
	var headers []byte
	if !m.started || keyframe {
		headers = m.headers
	}

	// Reset just the bit-packed header. The full payload is overwritten once.
	packets := 1 + (size-1)/maxPESPayload
	buf, owner := pool.acquire(packHeaderSize + len(headers) + packets*pesHeaderSize + size)
	pack := mpeg2.PSPackHeader{System_clock_reference_base: dts - 3600, Program_mux_rate: m.muxRate}
	m.scratch.Reset()
	pack.Encode(m.scratch)
	buf = append(buf, m.scratch.Bits()...)
	buf = append(buf, headers...)

	// Encode each PES header without a payload and stream the pieces straight
	// into its final position. A boundary can fall even inside a start code.
	available := 0
	write := func(part []byte) {
		for len(part) > 0 {
			if available == 0 {
				available = min(size, maxPESPayload)
				size -= available
				pes.PES_packet_length = uint16(pesMetadataSize + available)
				m.scratch.Reset()
				pes.Encode(m.scratch)
				buf = append(buf, m.scratch.Bits()...)
			}
			n := min(available, len(part))
			buf = append(buf, part[:n]...)
			available -= n
			part = part[n:]
		}
	}
	if unit.IsVideo() {
		write(aud)
		unit.writeAnnexB(write)
	} else {
		write(unit.Payload)
	}
	return buf, owner
}
