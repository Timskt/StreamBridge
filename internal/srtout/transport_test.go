//go:build !lite && !liteweb

package srtout

import (
	"bytes"
	"errors"
	"testing"

	"streambridge/internal/media"
)

type transportPacketSink struct {
	data     bytes.Buffer
	writes   int
	maxWrite int
}

func (s *transportPacketSink) Write(data []byte) (int, error) {
	if len(data) == 0 || len(data)%188 != 0 || len(data) > 188*7 {
		return 0, errors.New("transport write split a TS packet or exceeded its bounded batch")
	}
	for offset := 0; offset < len(data); offset += 188 {
		if data[offset] != 0x47 {
			return 0, errors.New("transport write lost its TS synchronization")
		}
	}
	s.writes++
	s.maxWrite = max(s.maxWrite, len(data))
	return s.data.Write(data)
}

func TestTransportWriterBatchesCompletePacketsAndFlushesEveryAccessUnit(t *testing.T) {
	sink := &transportPacketSink{}
	writer, err := newTransportWriter(sink, media.CodecH264, media.CodecG711U)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeTables(); err != nil {
		t.Fatal(err)
	}
	if sink.writes == 0 {
		t.Fatal("low-rate tables waited for the batch to fill")
	}
	before := sink.data.Len()
	large := h264Keyframe(30)
	large.NALUs = append(large.NALUs, append([]byte{0x65}, bytes.Repeat([]byte{0x88}, 10000)...))
	if err := writer.writeVideo(large); err != nil {
		t.Fatal(err)
	}
	if sink.data.Len() == before || sink.maxWrite != 188*7 {
		t.Fatal("large video access unit did not use bounded TS batches")
	}
	before = sink.data.Len()
	if err := writer.writeAudio(media.AccessUnit{Codec: media.CodecG711U, Payload: []byte{0x11, 0x22, 0x33}, PTS90k: 91800}); err != nil {
		t.Fatal(err)
	}
	if sink.data.Len()-before != 188 {
		t.Fatal("low-rate audio waited for another access unit to flush")
	}
}
