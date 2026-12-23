//go:build !lite && !liteweb

package srtout

import (
	"bufio"
	"context"
	"errors"
	"io"

	"github.com/asticode/go-astits"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"streambridge/internal/media"
)

const (
	videoPID = 0x100
	audioPID = 0x101

	// G711 is the registration identifier for StreamBridge's private MPEG-TS
	// G.711 elementary stream. The additional bytes encode version, law,
	// sample rate and channel count in the order described below.
	g711Registration = 'G'<<24 | '7'<<16 | '1'<<8 | '1'
	g711PrivateV1    = 1
	g711ALaw         = 1
	g711MuLaw        = 2
)

// transportWriter emits MPEG-TS using the ISO/IEC 13818-1 private-data
// stream type for G.711. The PMT registration descriptor's additional
// identification bytes are version(1), law(1=PCMA, 2=PCMU), sample rate
// (uint16 big-endian), and channel count(1). This is a private mapping and
// requires a receiver that understands the G711 registration identifier.
type transportWriter struct {
	mux        *astits.Muxer
	output     *bufio.Writer
	video      media.Codec
	audioCodec media.Codec
	hasAudio   bool
}

func newTransportWriter(output io.Writer, videoCodec, audioCodec media.Codec) (*transportWriter, error) {
	if videoCodec != media.CodecH264 && videoCodec != media.CodecH265 {
		return nil, errors.New("unsupported MPEG-TS video codec")
	}
	// astits writes TS headers and stuffing a few bytes at a time. Each SRT
	// Write becomes a timed transport packet, so forwarding those fragments
	// separately amplifies queue pressure and a dropped fragment loses byte
	// alignment. Batch exactly seven TS packets, then flush each access unit
	// to keep both low-frame-rate latency and packet loss recovery bounded.
	buffered := bufio.NewWriterSize(output, 188*7)
	w := &transportWriter{mux: astits.NewMuxer(context.Background(), buffered), output: buffered, video: videoCodec}
	videoType := astits.StreamTypeH264Video
	if videoCodec == media.CodecH265 {
		videoType = astits.StreamTypeH265Video
	}
	if err := w.mux.AddElementaryStream(astits.PMTElementaryStream{ElementaryPID: videoPID, StreamType: videoType}); err != nil {
		return nil, err
	}
	if audioCodec != "" {
		law := byte(g711ALaw)
		switch audioCodec {
		case media.CodecG711A:
		case media.CodecG711U:
			law = g711MuLaw
		default:
			return nil, errors.New("unsupported MPEG-TS audio codec")
		}
		identification := []byte{g711PrivateV1, law, 0x1f, 0x40, 1}
		if err := w.mux.AddElementaryStream(astits.PMTElementaryStream{
			ElementaryPID: audioPID,
			StreamType:    astits.StreamTypePrivateData,
			ElementaryStreamDescriptors: []*astits.Descriptor{{
				Length: 9,
				Tag:    astits.DescriptorTagRegistration,
				Registration: &astits.DescriptorRegistration{
					FormatIdentifier:             g711Registration,
					AdditionalIdentificationInfo: identification,
				},
			}},
		}); err != nil {
			return nil, err
		}
		w.audioCodec = audioCodec
		w.hasAudio = true
	}
	w.mux.SetPCRPID(videoPID)
	return w, nil
}

func (w *transportWriter) writeTables() error {
	_, err := w.mux.WriteTables()
	if err != nil {
		return err
	}
	return w.output.Flush()
}

func (w *transportWriter) writeVideo(unit media.AccessUnit) error {
	if unit.Codec != w.video || unit.PTS90k < 0 || unit.DTS90k < 0 || len(unit.NALUs) == 0 {
		return errors.New("invalid MPEG-TS video access unit")
	}
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 {
			return errors.New("video access unit contains an empty NAL unit")
		}
	}
	nalus := unit.NALUs
	if unit.Codec == media.CodecH264 && nalus[0][0]&0x1f != byte(h264.NALUTypeAccessUnitDelimiter) {
		nalus = append([][]byte{{byte(h264.NALUTypeAccessUnitDelimiter), 0xf0}}, nalus...)
	}
	if unit.Codec == media.CodecH265 && nalus[0][0]>>1 != byte(h265.NALUType_AUD_NUT) {
		nalus = append([][]byte{{byte(h265.NALUType_AUD_NUT << 1), 1, 0x50}}, nalus...)
	}
	data, err := h264.AnnexB(nalus).Marshal()
	if err != nil {
		return err
	}
	optional := &astits.PESOptionalHeader{
		MarkerBits:             2,
		DataAlignmentIndicator: true,
	}
	if unit.PTS90k == unit.DTS90k {
		optional.PTSDTSIndicator = astits.PTSDTSIndicatorOnlyPTS
		optional.PTS = &astits.ClockReference{Base: unit.PTS90k}
	} else {
		optional.PTSDTSIndicator = astits.PTSDTSIndicatorBothPresent
		optional.PTS = &astits.ClockReference{Base: unit.PTS90k}
		optional.DTS = &astits.ClockReference{Base: unit.DTS90k}
	}
	_, err = w.mux.WriteData(&astits.MuxerData{
		PID: videoPID,
		AdaptationField: &astits.PacketAdaptationField{
			HasPCR:                true,
			PCR:                   &astits.ClockReference{Base: unit.DTS90k},
			RandomAccessIndicator: unit.Random,
		},
		PES: &astits.PESData{Header: &astits.PESHeader{StreamID: 0xe0, OptionalHeader: optional}, Data: data},
	})
	if err != nil {
		return err
	}
	return w.output.Flush()
}

func (w *transportWriter) writeAudio(unit media.AccessUnit) error {
	if !w.hasAudio || unit.Codec != w.audioCodec || unit.PTS90k < 0 || len(unit.Payload) == 0 {
		return errors.New("invalid MPEG-TS G.711 access unit")
	}
	_, err := w.mux.WriteData(&astits.MuxerData{
		PID: audioPID,
		PES: &astits.PESData{
			Header: &astits.PESHeader{
				StreamID: astits.StreamIDPrivateStream1,
				OptionalHeader: &astits.PESOptionalHeader{
					MarkerBits:             2,
					DataAlignmentIndicator: true,
					PTSDTSIndicator:        astits.PTSDTSIndicatorOnlyPTS,
					PTS:                    &astits.ClockReference{Base: unit.PTS90k},
				},
			},
			Data: unit.Payload,
		},
	})
	if err != nil {
		return err
	}
	return w.output.Flush()
}
