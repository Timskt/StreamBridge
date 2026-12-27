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
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/media"
	"streambridge/internal/source"
)

type h265RTSPFrame struct {
	nalus          [][]byte
	videoTimestamp uint32
	audioTimestamp uint32
	noAudio        bool
	completed      chan error
}

type h265RTSPCamera struct {
	server      *gortsplib.Server
	stream      *gortsplib.ServerStream
	video       *description.Media
	audio       *description.Media
	videoFormat *format.H265
	frames      chan h265RTSPFrame
	playStarted chan struct{}
	stop        chan struct{}
	once        sync.Once
}

func (c *h265RTSPCamera) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *h265RTSPCamera) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *h265RTSPCamera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	encoder, err := c.videoFormat.CreateEncoder()
	if err != nil {
		return nil, err
	}
	c.once.Do(func() {
		close(c.playStarted)
		go c.write(encoder)
	})
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *h265RTSPCamera) write(encoder interface {
	Encode([][]byte) ([]*rtp.Packet, error)
}) {
	var audioSequence uint16
	for {
		select {
		case <-c.stop:
			return
		case frame := <-c.frames:
			packets, err := encoder.Encode(frame.nalus)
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
					Header:  rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: audioSequence, Timestamp: frame.audioTimestamp + uint32(index*160)},
					Payload: bytesOfMuLawSilence,
				}
				audioSequence++
				err = c.stream.WritePacketRTP(c.audio, packet)
			}
			frame.completed <- err
		}
	}
}

var bytesOfMuLawSilence = bytes.Repeat([]byte{0xff}, 160)

func startH265RTSPCamera(t *testing.T, accessUnit media.AccessUnit) (*h265RTSPCamera, string) {
	t.Helper()
	var vps, sps, pps []byte
	for _, nalu := range accessUnit.NALUs {
		typ := nalu[0] >> 1 & 0x3f
		switch typ {
		case 32:
			vps = nalu
		case 33:
			sps = nalu
		case 34:
			pps = nalu
		}
	}
	videoFormat := &format.H265{PayloadTyp: 96, VPS: vps, SPS: sps, PPS: pps}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{videoFormat}}
	audioFormat := &format.G711{PayloadTyp: 0, MULaw: true, SampleRate: 8000, ChannelCount: 1}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{audioFormat}}
	camera := &h265RTSPCamera{
		video:       video,
		audio:       audio,
		videoFormat: videoFormat,
		frames:      make(chan h265RTSPFrame),
		playStarted: make(chan struct{}),
		stop:        make(chan struct{}),
	}
	camera.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: camera}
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

func (c *h265RTSPCamera) publish(t *testing.T, frame h265RTSPFrame) {
	t.Helper()
	frame.completed = make(chan error, 1)
	select {
	case c.frames <- frame:
	case <-time.After(2 * time.Second):
		t.Fatal("fake RTSP camera did not accept a frame")
	}
	select {
	case err := <-frame.completed:
		if err != nil {
			t.Fatalf("fake RTSP camera write failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fake RTSP camera did not finish writing a frame")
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

func playbackSampleH265BFrames(t *testing.T, ff, size string, frames, bFrames, gop int) ([]media.AccessUnit, []string) {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	transport := playbackFFmpeg(t, ff, nil, "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=25",
		"-frames:v", strconv.Itoa(frames), "-pix_fmt", "yuv420p", "-c:v", "libx265", "-profile:v", "main",
		"-threads", "2", "-preset", "ultrafast", "-g", strconv.Itoa(gop), "-bf", strconv.Itoa(bFrames),
		"-x265-params", fmt.Sprintf("aud=1:repeat-headers=1:scenecut=0:open-gop=0:keyint=%d:min-keyint=%d:pools=1:frame-threads=1:log-level=error", gop, gop),
		"-f", "mpegts", "pipe:1")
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
	raw := playbackFFmpeg(t, ff, transport, "-f", "mpegts", "-i", "pipe:0", "-map", "0:v:0", "-c:v", "copy", "-f", "hevc", "pipe:1")
	hashes := playbackPictures(t, ff, "hevc", raw)
	if len(metadata.Packets) != frames || len(hashes) != frames {
		t.Fatalf("generated %d packet timestamps and %d decoded pictures, want %d", len(metadata.Packets), len(hashes), frames)
	}
	accessUnits := make([][][]byte, 0, frames)
	current := make([][]byte, 0, 8)
	for _, nalu := range playbackAnnexBNALUs(t, raw) {
		if len(nalu) < 2 {
			t.Fatal("generated H.265 sample has a truncated NAL unit")
		}
		typ := (nalu[0] >> 1) & 0x3f
		if typ == 35 {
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
		t.Fatalf("split HEVC stream into %d access units, want %d", len(accessUnits), frames)
	}
	base := int64(1 << 33)
	units := make([]media.AccessUnit, frames)
	for index, nalus := range accessUnits {
		packet := metadata.Packets[index]
		units[index] = media.AccessUnit{Codec: media.CodecH265, NALUs: nalus, Random: h265.IsRandomAccess(nalus), PTS90k: base + packet.PTS, DTS90k: base + packet.DTS}
	}
	if bFrames > 0 && !hasReorderedTimestamps(units) {
		t.Fatal("generated H.265 sample did not contain B-frame PTS/DTS reordering")
	}
	return units, hashes
}

func hasReorderedTimestamps(units []media.AccessUnit) bool {
	lastDTS := units[0].DTS90k
	for _, unit := range units[1:] {
		if unit.DTS90k <= lastDTS {
			return true
		}
		lastDTS = unit.DTS90k
	}
	for index := 1; index < len(units); index++ {
		if units[index].PTS90k < units[index-1].PTS90k {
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
	camera, address := startH265RTSPCamera(t, units[0])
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
		camera.publish(t, h265RTSPFrame{nalus: units[sampleIndex].NALUs, videoTimestamp: timestamp, audioTimestamp: uint32(index * 320)})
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

func TestRTSPH265BFramesSourceToGBDecodedPlayback(t *testing.T) {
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
	const bFrames = 2
	const displayFrames = 26 // Include the next IDR to drain the previous GOP's B frames.
	units, reference := playbackSampleH265BFrames(t, ff, "320x240", 53, bFrames, gop)
	if !hasReorderedTimestamps(units) {
		t.Fatal("source fixture does not contain decode/display reordering")
	}
	camera, address := startH265RTSPCamera(t, units[0])
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 128, MaxSessions: 1})
	sourceContext, stopSource := context.WithCancel(t.Context())
	defer stopSource()
	input := &source.RTSPSource{ID: "h265-b-frame-camera", URL: address, Transport: "tcp", Fanout: fanout, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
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
		camera.publish(t, h265RTSPFrame{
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
	p.invite(t, "h265-bframes", sip.GenerateBranch(), udp)
	local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	for index := 8; index < 11; index++ {
		publish(index)
	}
	p.send(t, p.request(sip.ACK, "h265-bframes", local, sip.GenerateBranch(), 42))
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
	p.send(t, p.request(sip.BYE, "h265-bframes", local, sip.GenerateBranch(), 43))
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
	t.Logf("H.265 Main B-frames=%d → RTSP source PTS/DTS → PS → GB RTP: %d display-ordered frames matched across a mid-GOP join", bFrames, len(hashes))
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
