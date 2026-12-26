//go:build !lite && !liteweb

package srtout

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/asticode/go-astits"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	gosrt "github.com/datarhei/gosrt"

	"streambridge/internal/media"
)

func TestOutputPublishesAndReconnectsToFakeSRT(t *testing.T) {
	listener, err := gosrt.Listen("srt", "127.0.0.1:0", gosrt.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connections := make(chan gosrt.Conn, 4)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			request, acceptErr := listener.Accept2()
			if acceptErr != nil {
				return
			}
			conn, acceptErr := request.Accept()
			if acceptErr != nil {
				continue
			}
			connections <- conn
		}
	}()
	defer func() {
		listener.Close()
		<-acceptDone
	}()

	address := listener.Addr().String()
	input := media.NewFanout(64)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	output, err := Start(ctx, input, "srt://"+address)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	waitFor(t, 2*time.Second, input.UnitsActive)
	input.PublishUnit(h264Delta(1))
	input.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0xd5, 0xd5}, PTS90k: 90})
	select {
	case conn := <-connections:
		conn.Close()
		t.Fatal("publisher connected before a parameterized random access frame")
	case <-time.After(150 * time.Millisecond):
	}

	input.PublishUnit(h264Keyframe(2))
	first, ok := receiveConnection(t, connections)
	if !ok {
		t.Fatal("publisher did not connect after a parameterized H.264 random access frame")
	}
	firstData := readTransportPackets(t, first)
	checkVideoOnlyH264(t, firstData)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// Keep the source active and provide fresh random access frames so a retry
	// can recover without depending on an old frame buffered before disconnect.
	stopPublishing := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		sequence := 3
		for {
			select {
			case <-stopPublishing:
				return
			case <-ticker.C:
				if sequence%8 == 0 {
					input.PublishUnit(h264Keyframe(sequence))
				} else {
					input.PublishUnit(h264Delta(sequence))
				}
				sequence++
			}
		}
	}()
	defer close(stopPublishing)

	second, ok := receiveConnection(t, connections)
	if !ok {
		t.Fatal("publisher did not reconnect after the fake peer closed the stream")
	}
	secondData := readTransportPackets(t, second)
	checkVideoOnlyH264(t, secondData)
	second.Close()

	output.Close()
	waitFor(t, time.Second, func() bool { return !input.UnitsActive() })
}

func TestTwoOutputsAreIndependentWhenOneCloses(t *testing.T) {
	firstListener, firstConnections, stopFirst := fakeSRTListener(t)
	defer stopFirst()
	secondListener, secondConnections, stopSecond := fakeSRTListener(t)
	defer stopSecond()

	input := media.NewFanout(16)
	first, err := Start(context.Background(), input, "srt://"+firstListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Start(context.Background(), input, "srt://"+secondListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	waitFor(t, 2*time.Second, input.UnitsActive)
	stopPublishing := make(chan struct{})
	publishingDone := make(chan struct{})
	go func() {
		defer close(publishingDone)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		sequence := 10
		for {
			select {
			case <-stopPublishing:
				return
			case <-ticker.C:
				input.PublishUnit(h264Keyframe(sequence))
				sequence++
			}
		}
	}()
	stopPublisher := sync.OnceFunc(func() {
		close(stopPublishing)
		<-publishingDone
	})
	defer stopPublisher()
	firstConn, ok := receiveConnection(t, firstConnections)
	if !ok {
		t.Fatal("first SRT target did not connect")
	}
	defer firstConn.Close()
	secondConn, ok := receiveConnection(t, secondConnections)
	if !ok {
		t.Fatal("second SRT target did not connect")
	}
	defer secondConn.Close()
	checkVideoOnlyH264(t, readTransportPackets(t, firstConn))
	checkVideoOnlyH264(t, readTransportPackets(t, secondConn))
	stopPublisher()

	first.Close()
	waitFor(t, time.Second, input.UnitsActive)
	input.PublishUnit(h264Delta(11))
	readCtx, stopReadTimeout := srtReadTimeout(secondConn, 3*time.Second)
	defer stopReadTimeout()
	packet := make([]byte, 188)
	if _, err := io.ReadFull(secondConn, packet); err != nil {
		t.Fatalf("closing the first target interrupted the second target: %v", err)
	}
	if readCtx.Err() != nil {
		t.Fatal("second target media only arrived after its read deadline")
	}
	if packet[0] != 0x47 {
		t.Fatal("second target did not receive an MPEG-TS packet after the first closed")
	}
}

func fakeSRTListener(t *testing.T) (gosrt.Listener, <-chan gosrt.Conn, func()) {
	t.Helper()
	listener, err := gosrt.Listen("srt", "127.0.0.1:0", gosrt.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	connections := make(chan gosrt.Conn, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			request, acceptErr := listener.Accept2()
			if acceptErr != nil {
				return
			}
			conn, acceptErr := request.Accept()
			if acceptErr != nil {
				continue
			}
			connections <- conn
		}
	}()
	stop := func() {
		listener.Close()
		<-done
	}
	return listener, connections, stop
}

func TestValidateSRTURLDoesNotExposeDetails(t *testing.T) {
	for _, address := range []string{
		"",
		"rtsp://127.0.0.1:554/live",
		"srt://127.0.0.1/live",
		"srt://user@127.0.0.1:9000",
		"srt://127.0.0.1:9000?passphrase=bad",
		"srt://127.0.0.1:9000?payloadsize=32",
	} {
		if err := ValidateURL(address); err == nil {
			t.Fatalf("accepted invalid URL %q", address)
		} else if address != "" && bytes.Contains([]byte(err.Error()), []byte(address)) {
			t.Fatalf("validation error exposes URL %q", address)
		}
	}
}

func TestH265OutputEmitsHEVCTS(t *testing.T) {
	unit := media.AccessUnit{
		Codec: media.CodecH265,
		NALUs: [][]byte{
			{0x40, 0x01, 0x01},
			{0x42, 0x01, 0x01},
			{0x44, 0x01, 0x01},
			{0x26, 0x01, 0x80},
		},
		PTS90k: 90000,
		DTS90k: 90000,
		Random: true,
	}
	if !unit.DecodableKeyframe() {
		t.Fatal("HEVC random access unit with VPS/SPS/PPS was rejected")
	}
	var data bytes.Buffer
	writer, err := newTransportWriter(&data, media.CodecH265, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.writeTables(); err != nil {
		t.Fatal(err)
	}
	if err := writer.writeVideo(unit); err != nil {
		t.Fatal(err)
	}
	reader, err := mpegts.NewReader(bytes.NewReader(data.Bytes()))
	if err != nil {
		t.Fatalf("parse HEVC MPEG-TS: %v", err)
	}
	tracks := reader.Tracks()
	if len(tracks) != 1 {
		t.Fatalf("expected one HEVC track, got %d", len(tracks))
	}
	if _, ok := tracks[0].Codec.(*codecs.H265); !ok {
		t.Fatalf("expected HEVC track, got %T", tracks[0].Codec)
	}
}

func TestOutputPublishesRegisteredG711AndRecoversAfterVideoDiscontinuity(t *testing.T) {
	for _, test := range []struct {
		name  string
		codec media.Codec
		law   byte
	}{
		{name: "PCMA", codec: media.CodecG711A, law: g711ALaw},
		{name: "PCMU", codec: media.CodecG711U, law: g711MuLaw},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, connections, stopListener := fakeSRTListener(t)
			defer stopListener()
			input := media.NewFanout(32)
			input.SetAudioFormat(test.codec, 8000, 1)
			output, err := Start(context.Background(), input, "srt://"+listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			waitFor(t, 2*time.Second, input.UnitsActive)
			input.PublishUnit(h264Keyframe(30))
			conn, ok := receiveConnection(t, connections)
			if !ok {
				t.Fatal("publisher did not connect for the first parameterized keyframe")
			}
			defer conn.Close()

			firstAudio := []byte{0x11, 0x22, 0x33}
			staleAudio := []byte{0x44, 0x55}
			lastAudio := []byte{0x66, 0x77, 0x88}
			input.PublishUnit(media.AccessUnit{Codec: test.codec, Payload: firstAudio, PTS90k: 91800})
			broken := h264Delta(31)
			broken.Discontinuity = true
			input.PublishUnit(broken)
			input.PublishUnit(media.AccessUnit{Codec: test.codec, Payload: staleAudio, PTS90k: 95400})
			input.PublishUnit(h264Delta(32))
			recovered := h264Keyframe(34)
			recovered.Discontinuity = true
			input.PublishUnit(recovered)
			input.PublishUnit(media.AccessUnit{Codec: test.codec, Payload: lastAudio, PTS90k: 103800})
			// A subsequent video PES start delimits the previous unbounded video
			// PES for demuxers that only emit it after seeing the next start.
			input.PublishUnit(h264Keyframe(36))

			readCtx, stopReadTimeout := srtReadTimeout(conn, 4*time.Second)
			defer stopReadTimeout()
			demuxer := astits.NewDemuxer(readCtx, conn, astits.DemuxerOptPacketSize(188))
			var audioPID uint16
			var audioPayloads [][]byte
			var audioPTS []int64
			var videoPTS []int64
			for len(audioPayloads) < 2 || !containsPTS(videoPTS, 102000) {
				data, readErr := demuxer.NextData()
				if readCtx.Err() != nil {
					t.Fatalf("fake SRT read exceeded its deadline before recovered media arrived: audio=%d videoPTS=%v", len(audioPayloads), videoPTS)
				}
				if readErr != nil {
					if readCtx.Err() == context.DeadlineExceeded {
						t.Fatal("timed out waiting for G.711 and recovered video PES data")
					}
					t.Fatalf("read fake SRT MPEG-TS: %v", readErr)
				}
				if data.PMT != nil {
					for _, stream := range data.PMT.ElementaryStreams {
						for _, descriptor := range stream.ElementaryStreamDescriptors {
							if descriptor.Registration != nil && descriptor.Registration.FormatIdentifier == g711Registration {
								if stream.StreamType != astits.StreamTypePrivateData || len(descriptor.Registration.AdditionalIdentificationInfo) != 5 {
									t.Fatalf("invalid private G.711 registration in PMT: %#v", stream)
								}
								info := descriptor.Registration.AdditionalIdentificationInfo
								if info[0] != g711PrivateV1 || info[1] != test.law || info[2] != 0x1f || info[3] != 0x40 || info[4] != 1 {
									t.Fatalf("unexpected G.711 PMT identification bytes %v", info)
								}
								audioPID = stream.ElementaryPID
							}
						}
					}
				}
				if data.PES == nil || data.PES.Header.OptionalHeader == nil || data.PES.Header.OptionalHeader.PTS == nil {
					continue
				}
				if data.PID == audioPID && audioPID != 0 {
					audioPayloads = append(audioPayloads, append([]byte(nil), data.PES.Data...))
					audioPTS = append(audioPTS, data.PES.Header.OptionalHeader.PTS.Base)
				} else if data.PID == videoPID {
					videoPTS = append(videoPTS, data.PES.Header.OptionalHeader.PTS.Base)
				}
			}
			if len(audioPayloads) < 2 || !bytes.Equal(audioPayloads[0], firstAudio) || !bytes.Equal(audioPayloads[1], lastAudio) {
				t.Fatalf("G.711 continuity/recovery mismatch: payloads %v", audioPayloads)
			}
			if len(audioPTS) < 2 || audioPTS[0] != 91800 || audioPTS[1] != 103800 {
				t.Fatalf("G.711 PTS mismatch: %v", audioPTS)
			}
			if len(videoPTS) < 2 || videoPTS[0] != 90000 || !containsPTS(videoPTS, 102000) {
				t.Fatalf("video did not resume on the parameterized recovery keyframe: %v", videoPTS)
			}
			for _, pts := range videoPTS[1 : len(videoPTS)-1] {
				if pts == 93000 || pts == 96000 {
					t.Fatalf("video delta passed while waiting for recovery keyframe: %v", videoPTS)
				}
			}
		})
	}
}

func TestSRTRebindPreservesConnectionAndMPEGTimeline(t *testing.T) {
	listener, connections, stop := fakeSRTListener(t)
	defer stop()
	first, masked, hevc := media.NewFanout(32), media.NewFanout(32), media.NewFanout(32)
	first.SetAudioFormat(media.CodecG711U, 8000, 1)
	masked.SetAudioFormat(media.CodecG711U, 8000, 1)
	output, err := Start(t.Context(), first, "srt://"+listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	waitFor(t, 2*time.Second, first.UnitsActive)
	first.PublishUnit(h264Keyframe(30))
	conn, ok := receiveConnection(t, connections)
	if !ok {
		t.Fatal("initial SRT connection missing")
	}
	defer conn.Close()
	initial := readTransportPackets(t, conn)
	output.ReplaceInput(masked)
	waitFor(t, 2*time.Second, masked.UnitsActive)
	if first.Active() {
		t.Fatal("SRT retained the old subscription")
	}
	first.PublishUnit(h264Keyframe(31))
	masked.PublishUnit(h264Delta(1))
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecG711U, Payload: []byte{0x12}, PTS90k: 1500})
	partial := h264Keyframe(2)
	partial.NALUs = partial.NALUs[:2]
	masked.PublishUnit(partial)
	key := h264Keyframe(0)
	key.NALUs[2][2] = 0xca
	masked.PublishUnit(key)
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecG711U, Payload: []byte{0x69}, PTS90k: 1800})
	forward := h264Delta(1)
	forward.PTS90k = 9000
	masked.PublishUnit(forward)
	masked.PublishUnit(h264Delta(2))
	masked.PublishUnit(h264Keyframe(4))
	ctx, stopRead := srtReadTimeout(conn, 4*time.Second)
	defer stopRead()
	demux := astits.NewDemuxer(ctx, io.MultiReader(bytes.NewReader(initial), conn), astits.DemuxerOptPacketSize(188))
	var pts, dts []int64
	var gotAudio bool
	for len(pts) < 4 || !gotAudio {
		data, err := demux.NextData()
		if err != nil {
			t.Fatalf("SRT receiver lost its stream on compatible replacement: %v", err)
		}
		if data.PES == nil {
			continue
		}
		header := data.PES.Header.OptionalHeader
		if header == nil || header.PTS == nil {
			t.Fatal("missing PES timestamp")
		}
		if data.PID == audioPID {
			if !bytes.Equal(data.PES.Data, []byte{0x69}) || header.PTS.Base != 91890 {
				t.Fatalf("stale or misaligned SRT audio %d %x", header.PTS.Base, data.PES.Data)
			}
			gotAudio = true
		} else if data.PID == videoPID {
			if len(pts) == 1 && !bytes.Contains(data.PES.Data, []byte{0x65, 0x88, 0xca, 0x84}) {
				t.Fatal("SRT did not resume on the replacement IDR")
			}
			pts = append(pts, header.PTS.Base)
			decode := header.PTS.Base
			if header.DTS != nil {
				decode = header.DTS.Base
			}
			dts = append(dts, decode)
		}
	}
	for i, want := range []int64{90000, 90090, 99090, 96090} {
		if pts[i] != want || i > 0 && dts[i] <= dts[i-1] {
			t.Fatalf("SRT reordered or lost video timestamps, PTS %v DTS %v", pts, dts)
		}
	}
	if len(connections) != 0 {
		t.Fatal("compatible switch started a second SRT connection")
	}
	output.ReplaceInput(hevc)
	waitFor(t, 2*time.Second, hevc.UnitsActive)
	hevc.PublishUnit(media.AccessUnit{Codec: media.CodecH265, Random: true,
		NALUs: [][]byte{{0x40, 0x01, 0x01}, {0x42, 0x01, 0x01}, {0x44, 0x01, 0x01}, {0x26, 0x01, 0x80}}})
	second, ok := receiveConnection(t, connections)
	if !ok {
		t.Fatal("SRT track change failed to open a new MPEG-TS connection")
	}
	defer second.Close()
	reader, err := mpegts.NewReader(bytes.NewReader(readTransportPackets(t, second)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reader.Tracks()[0].Codec.(*codecs.H265); !ok || len(reader.Tracks()) != 1 {
		t.Fatal("replacement MPEG-TS announced the wrong tracks")
	}
	output.Close()
	if masked.Active() || hevc.Active() {
		t.Fatal("SRT output leaked subscriptions")
	}
}

func containsPTS(values []int64, target int64) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func receiveConnection(t *testing.T, connections <-chan gosrt.Conn) (gosrt.Conn, bool) {
	t.Helper()
	select {
	case conn := <-connections:
		return conn, true
	case <-time.After(12 * time.Second):
		return nil, false
	}
}

func TestSRTReadTimeoutClosesBlockedConnection(t *testing.T) {
	listener, connections, stopListener := fakeSRTListener(t)
	defer stopListener()

	client, err := gosrt.DialWithContext(context.Background(), "srt", listener.Addr().String(), gosrt.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	server, ok := receiveConnection(t, connections)
	if !ok {
		t.Fatal("fake SRT listener did not accept the connection")
	}

	readCtx, stopReadTimeout := srtReadTimeout(server, 50*time.Millisecond)
	defer stopReadTimeout()
	readDone := make(chan error, 1)
	go func() {
		_, readErr := server.Read(make([]byte, 188))
		readDone <- readErr
	}()

	select {
	case readErr := <-readDone:
		if readErr == nil {
			t.Fatal("timed-out SRT read unexpectedly succeeded")
		}
		if readCtx.Err() != context.DeadlineExceeded {
			t.Fatalf("SRT read returned before its timeout: %v", readErr)
		}
	case <-time.After(time.Second):
		t.Fatal("SRT read remained blocked after the timeout closed the connection")
	}
}

func readTransportPackets(t *testing.T, conn gosrt.Conn) []byte {
	t.Helper()
	readCtx, stopReadTimeout := srtReadTimeout(conn, 5*time.Second)
	defer stopReadTimeout()
	data := make([]byte, 188*3)
	if _, err := io.ReadFull(conn, data); err != nil {
		if readCtx.Err() == context.DeadlineExceeded {
			t.Fatal("timed out waiting for MPEG-TS packets from fake SRT receiver")
		}
		t.Fatalf("read MPEG-TS from fake SRT receiver: %v", err)
	}
	for i := 0; i < len(data); i += 188 {
		if data[i] != 0x47 {
			t.Fatalf("invalid MPEG-TS sync byte at packet %d", i/188)
		}
	}
	return data
}

// SRT Conn currently implements deadline methods as no-ops. Closing the conn
// when the context expires is required to interrupt a blocked Read.
func srtReadTimeout(conn gosrt.Conn, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	return ctx, func() {
		stopClose()
		cancel()
	}
}

func checkVideoOnlyH264(t *testing.T, data []byte) {
	t.Helper()
	reader, err := mpegts.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parse MPEG-TS tables: %v", err)
	}
	tracks := reader.Tracks()
	if len(tracks) != 1 {
		t.Fatalf("expected one video track with G.711 omitted, got %d tracks", len(tracks))
	}
	if _, ok := tracks[0].Codec.(*codecs.H264); !ok {
		t.Fatalf("expected H.264 track, got %T", tracks[0].Codec)
	}
}

func h264Keyframe(sequence int) media.AccessUnit {
	return media.AccessUnit{
		Codec: media.CodecH264,
		NALUs: [][]byte{
			{0x67, 0x42, 0x00, 0x1f},
			{0x68, 0xce, 0x06, 0xe2},
			{0x65, 0x88, byte(sequence), 0x84},
		},
		PTS90k: int64(sequence * 3000),
		DTS90k: int64(sequence * 3000),
		Random: true,
	}
}

func h264Delta(sequence int) media.AccessUnit {
	return media.AccessUnit{
		Codec:  media.CodecH264,
		NALUs:  [][]byte{{0x41, 0x88, byte(sequence), 0x84}},
		PTS90k: int64(sequence * 3000),
		DTS90k: int64(sequence * 3000),
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not become true before timeout")
}

func TestConnectionWriterCompletesShortWrites(t *testing.T) {
	conn := &shortWriter{}
	writer := connectionWriter{conn: conn}
	n, err := writer.Write([]byte("mpeg transport stream"))
	if err != nil {
		t.Fatal(err)
	}
	if n != len(conn.data) || n != len("mpeg transport stream") {
		t.Fatalf("writer returned %d bytes and wrote %d", n, len(conn.data))
	}
}

type shortWriter struct {
	data []byte
}

func (w *shortWriter) Write(data []byte) (int, error) {
	n := min(3, len(data))
	w.data = append(w.data, data[:n]...)
	return n, nil
}

func (w *shortWriter) SetWriteDeadline(time.Time) error { return nil }
