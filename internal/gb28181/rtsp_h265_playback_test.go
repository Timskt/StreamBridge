package gb28181

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/media"
	"streambridge/internal/source"
)

type playbackRTSPFrame struct {
	nalus          [][]byte
	videoTimestamp uint32
	audioTimestamp uint32
	noAudio        bool
	completed      chan error
}

type playbackRTSPCamera struct {
	server      *gortsplib.Server
	stream      *gortsplib.ServerStream
	video       *description.Media
	audio       *description.Media
	encodeVideo func([][]byte) ([]*rtp.Packet, error)
	frames      chan playbackRTSPFrame
	playStarted chan struct{}
	stop        chan struct{}
	once        sync.Once
	plays       atomic.Int32
	sessions    atomic.Int32
}

func (c *playbackRTSPCamera) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *playbackRTSPCamera) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *playbackRTSPCamera) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx) {
	c.sessions.Add(1)
}

func (c *playbackRTSPCamera) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {
	c.sessions.Add(-1)
}

func (c *playbackRTSPCamera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	c.plays.Add(1)
	c.once.Do(func() {
		close(c.playStarted)
		go c.write()
	})
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *playbackRTSPCamera) write() {
	var audioSequence uint16
	payloadType := c.audio.Formats[0].PayloadType()
	silence := bytesOfMuLawSilence
	if payloadType == 8 {
		silence = bytesOfALawSilence
	}
	for {
		select {
		case <-c.stop:
			return
		case frame := <-c.frames:
			var packets []*rtp.Packet
			var err error
			// Audio can advance between low-frame-rate pictures.
			if len(frame.nalus) != 0 {
				packets, err = c.encodeVideo(frame.nalus)
			}
			if err == nil {
				for _, packet := range packets {
					packet.Timestamp = frame.videoTimestamp
					if err = c.stream.WritePacketRTP(c.video, packet); err != nil {
						break
					}
				}
			}
			for index := range 2 {
				if frame.noAudio {
					break
				}
				if err != nil {
					break
				}
				packet := &rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: payloadType, SequenceNumber: audioSequence, Timestamp: frame.audioTimestamp + uint32(index*160)},
					Payload: silence,
				}
				audioSequence++
				err = c.stream.WritePacketRTP(c.audio, packet)
			}
			frame.completed <- err
		}
	}
}

var bytesOfMuLawSilence = bytes.Repeat([]byte{0xff}, 160)
var bytesOfALawSilence = bytes.Repeat([]byte{0xd5}, 160)

func startPlaybackRTSPCamera(t *testing.T, accessUnit media.AccessUnit) (*playbackRTSPCamera, string) {
	t.Helper()
	return startPlaybackRTSPCameraWithAudio(t, accessUnit, 0, media.CodecG711U)
}

func startPlaybackRTSPCameraWithAudio(t *testing.T, accessUnit media.AccessUnit, queueSize int, audioCodec media.Codec) (*playbackRTSPCamera, string) {
	t.Helper()
	var videoFormat format.Format
	var encodeVideo func([][]byte) ([]*rtp.Packet, error)
	switch accessUnit.Codec {
	case media.CodecH264:
		avc := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		for _, nalu := range accessUnit.NALUs {
			switch h264.NALUType(nalu[0] & 31) {
			case h264.NALUTypeSPS:
				avc.SPS = nalu
			case h264.NALUTypePPS:
				avc.PPS = nalu
			}
		}
		encoder, err := avc.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		videoFormat, encodeVideo = avc, encoder.Encode
	case media.CodecH265:
		hevc := &format.H265{PayloadTyp: 96}
		for _, nalu := range accessUnit.NALUs {
			switch h265.NALUType(nalu[0] >> 1 & 0x3f) {
			case h265.NALUType_VPS_NUT:
				hevc.VPS = nalu
			case h265.NALUType_SPS_NUT:
				hevc.SPS = nalu
			case h265.NALUType_PPS_NUT:
				hevc.PPS = nalu
			}
		}
		encoder, err := hevc.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		videoFormat, encodeVideo = hevc, encoder.Encode
	default:
		t.Fatalf("unexpected camera codec %q", accessUnit.Codec)
	}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{videoFormat}}
	audioFormat := &format.G711{PayloadTyp: 0, MULaw: true, SampleRate: 8000, ChannelCount: 1}
	if audioCodec == media.CodecG711A {
		audioFormat.PayloadTyp, audioFormat.MULaw = 8, false
	}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{audioFormat}}
	camera := &playbackRTSPCamera{
		video:       video,
		audio:       audio,
		encodeVideo: encodeVideo,
		frames:      make(chan playbackRTSPFrame),
		playStarted: make(chan struct{}),
		stop:        make(chan struct{}),
	}
	camera.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: camera, WriteQueueSize: queueSize}
	if err := camera.server.Start(); err != nil {
		t.Fatal(err)
	}
	description := &description.Session{Medias: []*description.Media{video, audio}}
	camera.stream = &gortsplib.ServerStream{Server: camera.server, Desc: description}
	if err := camera.stream.Initialize(); err != nil {
		camera.server.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(camera.stop)
		camera.stream.Close()
		camera.server.Close()
	})
	port := camera.server.NetListener().Addr().(*net.TCPAddr).Port
	return camera, fmt.Sprintf("rtsp://127.0.0.1:%d/stream", port)
}

func (c *playbackRTSPCamera) publish(t *testing.T, frame playbackRTSPFrame) {
	t.Helper()
	if err := c.publishFrame(frame); err != nil {
		t.Fatal(err)
	}
}

func (c *playbackRTSPCamera) publishFrame(frame playbackRTSPFrame) error {
	frame.completed = make(chan error, 1)
	select {
	case c.frames <- frame:
	case <-time.After(2 * time.Second):
		return fmt.Errorf("fake RTSP camera did not accept a frame")
	}
	select {
	case err := <-frame.completed:
		if err != nil {
			return fmt.Errorf("fake RTSP camera write failed: %w", err)
		}
		return nil
	case <-time.After(2 * time.Second):
		return fmt.Errorf("fake RTSP camera did not finish writing a frame")
	}
}

func (c *playbackCapture) receiveNextVideo(t *testing.T) uint32 {
	t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		pkt := readPlaybackPacket(t, c.conn, c.tcp)
		if pkt.SSRC != 100000011 || pkt.PayloadType != 96 || pkt.SequenceNumber != c.seq {
			t.Fatalf("unexpected PS/RTP packet: seq want %d, got %+v", c.seq, pkt.Header)
		}
		c.seq++
		c.ps = append(c.ps, pkt.Payload...)
		if pkt.Marker {
			return pkt.Timestamp
		}
	}
}

func playbackSampleBFrames(t *testing.T, ff string, videoCodec media.Codec, frames, bFrames, gop int) ([]media.AccessUnit, []string) {
	t.Helper()
	return playbackSampleBFramesSize(t, ff, videoCodec, "320x240", 25, frames, bFrames, gop)
}

func playbackSampleBFramesSize(t *testing.T, ff string, videoCodec media.Codec, size string, fps, frames, bFrames, gop int) ([]media.AccessUnit, []string) {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var encoder, elementaryFormat, preset, paramsFlag, params string
	var isAUD func([]byte) bool
	var isRandom func([][]byte) bool
	switch videoCodec {
	case media.CodecH264:
		encoder, elementaryFormat, preset, paramsFlag = "libx264", "h264", "veryfast", "-x264-params"
		params = "aud=1:repeat-headers=1:scenecut=0:open-gop=0"
		isAUD = func(nalu []byte) bool { return h264.NALUType(nalu[0]&31) == h264.NALUTypeAccessUnitDelimiter }
		isRandom = h264.IsRandomAccess
	case media.CodecH265:
		encoder, elementaryFormat, preset, paramsFlag = "libx265", "hevc", "ultrafast", "-x265-params"
		params = fmt.Sprintf("aud=1:repeat-headers=1:scenecut=0:open-gop=0:keyint=%d:min-keyint=%d:pools=1:frame-threads=1:log-level=error", gop, gop)
		isAUD = func(nalu []byte) bool { return h265.NALUType(nalu[0]>>1&0x3f) == h265.NALUType_AUD_NUT }
		isRandom = h265.IsRandomAccess
	default:
		t.Fatalf("unexpected B-frame fixture codec %q", videoCodec)
	}
	encoders := exec.CommandContext(ctx, ff, "-hide_banner", "-encoders")
	if out, err := encoders.CombinedOutput(); err != nil || !bytes.Contains(out, []byte(encoder)) {
		t.Skipf("FFmpeg %s encoder unavailable", encoder)
	}
	if size == "3840x2160" {
		// Exercise sustained high bitrate in addition to discrete IDR spikes.
		params += ":crf=12"
	}
	signal := fmt.Sprintf("testsrc2=size=%s:rate=%d", size, fps)
	transport := playbackFFmpeg(t, ff, nil, "-f", "lavfi", "-i", signal,
		"-frames:v", strconv.Itoa(frames), "-pix_fmt", "yuv420p", "-c:v", encoder, "-profile:v", "main",
		"-threads", "2", "-preset", preset, "-g", strconv.Itoa(gop), "-bf", strconv.Itoa(bFrames),
		paramsFlag, params, "-f", "mpegts", "pipe:1")
	var metadata struct {
		Packets []struct {
			PTS int64
			DTS int64
		} `json:"packets"`
	}
	probe := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts,dts", "-of", "json", "pipe:0")
	probe.Stdin = bytes.NewReader(transport)
	probeData, err := probe.Output()
	if err != nil {
		t.Fatalf("ffprobe packet timeline failed: %v", err)
	}
	if err := json.Unmarshal(probeData, &metadata); err != nil {
		t.Fatalf("ffprobe returned invalid packet timestamps: %v", err)
	}
	raw := playbackFFmpeg(t, ff, transport, "-f", "mpegts", "-i", "pipe:0", "-map", "0:v:0", "-c:v", "copy", "-f", elementaryFormat, "pipe:1")
	hashes := playbackPicturesAtRate(t, ff, elementaryFormat, raw, fps)
	if len(metadata.Packets) != frames || len(hashes) != frames {
		t.Fatalf("generated %d packet timestamps and %d decoded pictures, want %d", len(metadata.Packets), len(hashes), frames)
	}
	accessUnits := make([][][]byte, 0, frames)
	current := make([][]byte, 0, 8)
	for _, nalu := range playbackAnnexBNALUs(t, raw) {
		if len(nalu) == 0 || videoCodec == media.CodecH265 && len(nalu) < 2 {
			t.Fatalf("generated %s sample has a truncated NAL unit", videoCodec)
		}
		if isAUD(nalu) {
			if len(current) > 0 {
				accessUnits = append(accessUnits, current)
			}
			current = make([][]byte, 0, 8)
			continue
		}
		current = append(current, nalu)
	}
	if len(current) > 0 {
		accessUnits = append(accessUnits, current)
	}
	if len(accessUnits) != frames {
		t.Fatalf("split %s stream into %d access units, want %d", videoCodec, len(accessUnits), frames)
	}
	base := int64(1 << 33)
	units := make([]media.AccessUnit, frames)
	for index, nalus := range accessUnits {
		packet := metadata.Packets[index]
		if index > 0 && base+packet.DTS <= units[index-1].DTS90k {
			t.Fatalf("invalid sample decode timestamps at frame %d", index)
		}
		units[index] = media.AccessUnit{Codec: videoCodec, NALUs: nalus, Random: isRandom(nalus), PTS90k: base + packet.PTS, DTS90k: base + packet.DTS}
	}
	return units, hashes
}

func hasReorderedTimestamps(units []media.AccessUnit) bool {
	for index, unit := range units[1:] {
		if unit.PTS90k < units[index].PTS90k {
			return true
		}
	}
	return false
}

func waitForSourceFrames(t *testing.T, input *source.RTSPSource, expected uint64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := input.Snapshot()
		if snapshot.VideoFrames >= expected && snapshot.State == "streaming" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("RTSP source processed %d video frames, want at least %d", input.Snapshot().VideoFrames, expected)
}

func TestRTSPH265SourceToGBDecodedPlayback(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	encoders := exec.Command(ff, "-hide_banner", "-encoders")
	var encoderList bytes.Buffer
	encoders.Stdout, encoders.Stderr = &encoderList, &encoderList
	if err := encoders.Run(); err != nil || !bytes.Contains(encoderList.Bytes(), []byte("libx265")) {
		t.Skip("FFmpeg libx265 encoder unavailable")
	}
	const gop = 25
	const framesPerCall = 16
	units, reference := playbackSampleH265(t, ff, "320x240", gop)
	camera, address := startPlaybackRTSPCamera(t, units[0])
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 96, MaxSessions: 1})
	sourceContext, stopSource := context.WithCancel(t.Context())
	defer stopSource()
	input := &source.RTSPSource{ID: "h265-fake-camera", URL: address, Transport: "tcp", Fanout: fanout, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
	sourceResult := make(chan error, 1)
	go func() { sourceResult <- input.Run(sourceContext) }()
	select {
	case <-camera.playStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("RTSP source did not issue PLAY")
	}

	p := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	registered := sip.NewResponseFromRequest(p.read(t).(*sip.Request), 200, "OK", nil)
	registered.AppendHeader(sip.NewHeader("Expires", "600"))
	p.send(t, registered)

	var inputFrames uint64
	var videoFrame uint64
	emit := func() uint64 {
		index := videoFrame
		sampleIndex := int(index % gop)
		timestamp := uint32(index * 3600)
		camera.publish(t, playbackRTSPFrame{nalus: units[sampleIndex].NALUs, videoTimestamp: timestamp, audioTimestamp: uint32(index * 320)})
		videoFrame++
		inputFrames++
		waitForSourceFrames(t, input, inputFrames)
		return index
	}

	type join struct{ offset, delay int }
	joins := []join{{1, 2}, {23, 3}, {4, 1}, {22, 1}}
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	for call, joined := range joins {
		for range joined.offset {
			emit()
		}
		tag := "rtsp-h265-" + strconv.Itoa(call)
		p.invite(t, tag, sip.GenerateBranch(), udp)
		local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
		for range joined.delay {
			emit()
		}
		p.send(t, p.request(sip.ACK, tag, local, sip.GenerateBranch(), 42))
		first := (videoFrame + gop - 1) / gop * gop
		capture := playbackCapture{conn: udp, first: int(first), inferTimestampOffset: true}
		want := make([]string, 0, framesPerCall)
		for videoFrame < first+framesPerCall {
			index := emit()
			if index < first {
				continue
			}
			capture.receive(t, uint32(index*3600))
			want = append(want, reference[index%gop])
		}
		p.send(t, p.request(sip.BYE, tag, local, sip.GenerateBranch(), 43))
		p.expect(t, sip.BYE, 200)
		if fanout.Active() || p.manager.Snapshot().Sources[0].Sessions != 0 {
			t.Fatalf("RTSP-to-GB call %d remained active after BYE", call)
		}
		hashes := playbackPictures(t, ff, "mpeg", capture.ps)
		if !slices.Equal(hashes, want) {
			t.Fatalf("RTSP-to-GB call %d decoded %d/%d pictures different from the source", call, len(hashes), len(want))
		}
		for index := 1; index < len(hashes); index++ {
			if hashes[index] == hashes[index-1] {
				t.Fatalf("RTSP-to-GB call %d froze at decoded frame %d", call, index)
			}
		}
	}
	p.cancel()
	p.register(t)
	stopSource()
	if err := <-sourceResult; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("RTSP source stopped with %v", err)
	}
	if sourceState := input.Snapshot(); sourceState.Flow.VideoFrames != videoFrame {
		t.Fatalf("RTSP source counted %d frames, sent %d", sourceState.Flow.VideoFrames, videoFrame)
	}
	t.Logf("fake RTSP H.265 Main + G.711 μ-law → source PS → GB SIP/RTP: %d moving frames decoded over %d repeated calls; frame queue and sessions released", len(joins)*framesPerCall, len(joins))
}

func TestRTSPH264BFramesSourceToGBDecodedPlayback(t *testing.T) {
	testRTSPBFramesSourceToGBDecodedPlayback(t, media.CodecH264)
}

func TestRTSPH265BFramesSourceToGBDecodedPlayback(t *testing.T) {
	testRTSPBFramesSourceToGBDecodedPlayback(t, media.CodecH265)
}

func testRTSPBFramesSourceToGBDecodedPlayback(t *testing.T, videoCodec media.Codec) {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	const gop = 25
	const bFrames = 2
	const displayFrames = 26 // Include the next IDR to drain the previous GOP's B frames.
	units, reference := playbackSampleBFrames(t, ff, videoCodec, 53, bFrames, gop)
	if !hasReorderedTimestamps(units) {
		t.Fatal("source fixture does not contain decode/display reordering")
	}
	camera, address := startPlaybackRTSPCamera(t, units[0])
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 128, MaxSessions: 1})
	sourceContext, stopSource := context.WithCancel(t.Context())
	defer stopSource()
	input := &source.RTSPSource{ID: "b-frame-camera", URL: address, Transport: "tcp", Fanout: fanout, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
	sourceResult := make(chan error, 1)
	go func() { sourceResult <- input.Run(sourceContext) }()
	select {
	case <-camera.playStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("RTSP source did not issue PLAY")
	}
	p := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	registered := sip.NewResponseFromRequest(p.read(t).(*sip.Request), 200, "OK", nil)
	registered.AppendHeader(sip.NewHeader("Expires", "600"))
	p.send(t, registered)

	publish := func(index int) {
		t.Helper()
		unit := units[index]
		camera.publish(t, playbackRTSPFrame{
			nalus:          unit.NALUs,
			videoTimestamp: uint32(unit.PTS90k),
			noAudio:        true,
		})
		waitForSourceFrames(t, input, uint64(index+1))
	}
	for index := 0; index < 8; index++ {
		publish(index)
	}
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	if err := udp.SetReadBuffer(1 << 20); err != nil {
		t.Fatal(err)
	}
	const callID = "bframes"
	p.invite(t, callID, sip.GenerateBranch(), udp)
	local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	for index := 8; index < 11; index++ {
		publish(index)
	}
	p.send(t, p.request(sip.ACK, callID, local, sip.GenerateBranch(), 42))
	first := 11
	for first < len(units) && !units[first].Random {
		first++
	}
	if first >= len(units) || first != gop {
		t.Fatalf("next random access frame is %d, want %d", first, gop)
	}
	last := first + displayFrames - 1
	if last >= len(units) {
		t.Fatalf("B-frame fixture ended before frame %d", last)
	}
	for index := 11; index <= last; index++ {
		publish(index)
	}

	framesInDisplayOrder := make([]int, 0, displayFrames)
	for index := first; index <= last; index++ {
		framesInDisplayOrder = append(framesInDisplayOrder, index)
	}
	sort.Slice(framesInDisplayOrder, func(left, right int) bool {
		return units[framesInDisplayOrder[left]].PTS90k < units[framesInDisplayOrder[right]].PTS90k
	})
	wanted := make([]string, 0, len(framesInDisplayOrder))
	displayOrder := make([]int, len(units))
	for rank, index := range sortedIndicesByPTS(units) {
		displayOrder[index] = rank
	}
	for _, index := range framesInDisplayOrder {
		wanted = append(wanted, reference[displayOrder[index]])
	}
	capture := playbackCapture{conn: udp}
	var receivedTimestamps []uint32
	for range displayFrames {
		receivedTimestamps = append(receivedTimestamps, capture.receiveNextVideo(t))
	}
	for index := range displayFrames {
		inputIndex := first + index
		expectedDelta := int32(uint32(units[inputIndex].PTS90k - units[first].PTS90k))
		actualDelta := int32(receivedTimestamps[index] - receivedTimestamps[0])
		difference := int64(actualDelta - expectedDelta)
		if difference < 0 {
			difference = -difference
		}
		if difference > 180 {
			t.Fatalf("B-frame RTP PTS delta diverged from input at frame %d: got %d, want %d", inputIndex, actualDelta, expectedDelta)
		}
	}
	hashes := playbackPictures(t, ff, "mpeg", capture.ps)
	if !slices.Equal(hashes, wanted) {
		t.Fatalf("B-frame GB output decoded %d/%d frames in wrong display order", len(hashes), len(wanted))
	}
	for index := 1; index < len(hashes); index++ {
		if hashes[index] == hashes[index-1] {
			t.Fatalf("B-frame GB output froze at display frame %d", index)
		}
	}
	if len(receivedTimestamps) != displayFrames {
		t.Fatalf("received %d RTP frames, want %d", len(receivedTimestamps), displayFrames)
	}
	p.send(t, p.request(sip.BYE, callID, local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	if fanout.Active() || p.manager.Snapshot().Sources[0].Targets[0].Sessions != 0 {
		t.Fatal("B-frame GB dialog or media subscription remained after BYE")
	}
	p.cancel()
	p.register(t)
	stopSource()
	if err := <-sourceResult; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("B-frame RTSP source stopped with %v", err)
	}
	t.Logf("%s Main B-frames=%d → RTSP source PTS/DTS → PS → GB RTP: %d display-ordered frames matched across a mid-GOP join", videoCodec, bFrames, len(hashes))
}

func sortedIndicesByPTS(units []media.AccessUnit) []int {
	indices := make([]int, len(units))
	for index := range indices {
		indices[index] = index
	}
	sort.Slice(indices, func(left, right int) bool {
		return units[indices[left]].PTS90k < units[indices[right]].PTS90k
	})
	return indices
}
