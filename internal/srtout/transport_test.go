//go:build !lite && !liteweb

package srtout

import (
	"bytes"
	"errors"
	"testing"
	"time"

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

type switchingTransportSink struct {
	transportPacketSink
	beforeWrite func()
}

func (s *switchingTransportSink) SetWriteDeadline(time.Time) error { return nil }

func (s *switchingTransportSink) Write(data []byte) (int, error) {
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	return s.transportPacketSink.Write(data)
}

func TestTransportDropsSupersededBatchesAndKeepsTSSynchronized(t *testing.T) {
	input := media.NewFanout(2)
	sub, ok := input.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe to test rendition")
	}
	defer sub.Stop()
	sink := &switchingTransportSink{}
	output := &connectionWriter{conn: sink}
	writer, err := newTransportWriter(output, media.CodecH264, media.CodecG711U)
	if err != nil {
		t.Fatal(err)
	}
	session := &session{writer: writer, output: output}
	if err := writer.writeTables(); err != nil {
		t.Fatal(err)
	}
	old := h264Keyframe(1)
	old.NALUs = append(old.NALUs, append([]byte{0x65}, bytes.Repeat([]byte{0x11}, 10000)...))
	input.PublishUnit(old)
	frame := <-sub.C
	defer frame.Release()
	before := sink.writes
	// The first batch has been claimed by the transport. Advance the
	// rendition while that write is in progress and reject all later batches.
	sink.beforeWrite = input.Flush
	if err := session.Send(*frame.Unit, sub.PublicationGuard(t.Context(), frame)); !errors.Is(err, media.ErrPublicationSuperseded) {
		t.Fatalf("expected the stale MP2T frame to stop after its first batch, got %v", err)
	}
	if sink.writes != before+1 {
		t.Fatalf("sent %d extra batches, want 1", sink.writes-before)
	}
	sink.beforeWrite = nil
	boundary := sink.data.Len()
	key := h264Keyframe(2)
	key.NALUs[len(key.NALUs)-1] = []byte{0x65, 0x88, 0xca, 0x84}
	input.PublishUnit(key)
	keyFrame := <-sub.C
	defer keyFrame.Release()
	if err := session.Send(*keyFrame.Unit, sub.PublicationGuard(t.Context(), keyFrame)); err != nil {
		t.Fatalf("superseded write broke the live MPEG-TS writer: %v", err)
	}
	replacement := sink.data.Bytes()[boundary:]
	if !bytes.Contains(replacement, []byte{0, 0, 0, 1, 0x65, 0x88, 0xca, 0x84}) || bytes.Contains(replacement, bytes.Repeat([]byte{0x11}, 16)) {
		t.Fatal("recovery did not start with the replacement IDR or retained bytes from the old batch")
	}
	if err := session.Send(media.AccessUnit{Codec: media.CodecG711U, Payload: []byte{0xcc}, PTS90k: 93000}, sub.PublicationGuard(t.Context(), keyFrame)); err != nil {
		t.Fatalf("MPEG-TS audio did not resume after the IDR: %v", err)
	}
}
