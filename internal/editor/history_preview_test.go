package editor

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestWriteHistoryPreviewRecordUsesWebCodecsFrameFormat(t *testing.T) {
	unit := media.AccessUnit{
		Codec:  media.CodecH265,
		NALUs:  [][]byte{{0x40, 1, 2}, {0x26, 3, 4, 5}},
		PTS90k: 1<<32 + 90000,
		Random: true,
	}
	var output bytes.Buffer
	if err := writeHistoryPreviewRecord(&output, unit); err != nil {
		t.Fatal(err)
	}
	data := output.Bytes()
	wantSize := historyAccessUnitSize(unit)
	if len(data) != 10+wantSize || int(binary.BigEndian.Uint32(data[:4])) != wantSize || data[4] != 2 || data[5] != 1 || binary.BigEndian.Uint32(data[6:10]) != 90000 {
		t.Fatalf("invalid history frame header: %x", data[:10])
	}
	want := []byte{0, 0, 0, 1, 0x40, 1, 2, 0, 0, 0, 1, 0x26, 3, 4, 5}
	if !bytes.Equal(data[10:], want) {
		t.Fatalf("history frame payload mismatch: got %x, want %x", data[10:], want)
	}
}

func TestWriteHistoryPreviewRecordSkipsAudioAndRejectsOversizedVideo(t *testing.T) {
	var output bytes.Buffer
	if err := writeHistoryPreviewRecord(&output, media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{1}}); err != nil || output.Len() != 0 {
		t.Fatalf("audio produced a browser video record: bytes=%d err=%v", output.Len(), err)
	}
	unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{make([]byte, maxHistoryAccessUnitBytes)}}
	if err := writeHistoryPreviewRecord(&output, unit); err == nil {
		t.Fatal("oversized historical access unit was accepted")
	}
}

func TestStreamHistoryPreviewWritesPacedVideoRecords(t *testing.T) {
	base := time.Now()
	units := []media.AccessUnit{
		{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, PTS90k: 1<<32 + 90000, Random: true, Received: base},
		{Codec: media.CodecG711A, Payload: []byte{0x55}, Received: base.Add(2 * time.Millisecond)},
		{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 2}}, PTS90k: 180000, Received: base.Add(4 * time.Millisecond)},
	}
	request := httptest.NewRequest("GET", "/api/source-history/replay?format=preview", nil)
	response := httptest.NewRecorder()
	(&Server{}).streamHistoryPreview(response, request, units)
	if response.Code != 200 || response.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("history preview returned %d and %v", response.Code, response.Header())
	}
	data := response.Body.Bytes()
	firstRecordEnd := 10 + int(binary.BigEndian.Uint32(data[:4]))
	if len(data) < firstRecordEnd+10 || binary.BigEndian.Uint32(data[:4]) != 6 || binary.BigEndian.Uint32(data[firstRecordEnd:firstRecordEnd+4]) != 6 {
		t.Fatalf("history preview did not return two bounded video records: %x", data)
	}
}

func TestStreamHistoryPreviewReturnsNoContentWithoutVideo(t *testing.T) {
	request := httptest.NewRequest("GET", "/api/source-history/replay?format=preview", nil)
	response := httptest.NewRecorder()
	(&Server{}).streamHistoryPreview(response, request, []media.AccessUnit{{Codec: media.CodecG711A, Payload: []byte{1}}})
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("audio-only history preview returned %d with %d bytes", response.Code, response.Body.Len())
	}
}

func TestStreamHistoryPreviewPacesAWindowCapturedInThePast(t *testing.T) {
	base := time.Now().Add(-time.Minute)
	units := []media.AccessUnit{
		{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 1}}, PTS90k: 90000, Random: true, Received: base},
		{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 2}}, PTS90k: 180000, Received: base.Add(40 * time.Millisecond)},
	}
	request := httptest.NewRequest("GET", "/api/source-history/replay?format=preview", nil)
	response := httptest.NewRecorder()
	started := time.Now()
	(&Server{}).streamHistoryPreview(response, request, units)
	if elapsed := time.Since(started); elapsed < 30*time.Millisecond {
		t.Fatalf("historical frames were emitted at capture age instead of playback rate: %s", elapsed)
	}
}
