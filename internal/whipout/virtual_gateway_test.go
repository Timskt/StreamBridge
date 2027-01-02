//go:build !lite && !liteweb

package whipout_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asticode/go-astits"
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	gosrt "github.com/datarhei/gosrt"
	"github.com/pion/rtp"
	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
	"streambridge/internal/virtualsource"
	"streambridge/internal/whipout"
)

// A single gateway publishes the same program over three transports. Capture
// the receiver clocks and decoded media independently of the gateway counters.
func TestVirtualSourcePublishesRTSPSRTAndWHIP(t *testing.T) {
	ffmpeg, err := ffmpeginfo.Executable()
	if err != nil {
		t.Skip(err)
	}
	if os.Getenv("STREAMBRIDGE_FFPROBE") == "" {
		if _, err := exec.LookPath("ffprobe"); err != nil {
			t.Skip("ffprobe unavailable")
		}
	}
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	for _, args := range [][]string{
		{"-i", "nullsrc=s=160x96:r=10:d=8,geq=lum=40+2*N:cb=128:cr=128", "-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=8",
			"-c:v", "libx264", "-threads", "1", "-g", "10", "-bf", "2", "-crf", "12", "-c:a", "aac", filepath.Join(root, "moving.mp4")},
		{"-i", "color=c=white:s=160x96", "-frames:v", "1", "-threads", "1", filepath.Join(root, "standby.png")},
	} {
		command := exec.CommandContext(t.Context(), ffmpeg, append([]string{"-v", "error", "-filter_threads", "1", "-f", "lavfi"}, args...)...)
		command.Env = ffmpeginfo.ChildEnv()
		if err := command.Run(); err != nil {
			t.Fatalf("generate program fixture: %v", err)
		}
	}
	for _, video := range []string{"h264", "h265"} {
		for _, audio := range []string{"g711a", "g711u"} {
			t.Run(video+"/"+audio, func(t *testing.T) {
				if video == "h265" {
					if err := virtualsource.CheckHEVC(); err != nil {
						t.Skip(err)
					}
				}
				runVirtualPublish(t, ffmpeg, video, audio)
			})
		}
	}
}

func runVirtualPublish(t *testing.T, ffmpeg, videoCodec, codec string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	whipURL, video, audio, counts := whipout.NewGatewayAVReceiver(t)
	receiver := &programRecorder{packets: make(chan *rtp.Packet, 256)}
	server := &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: receiver}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	listener, err := gosrt.Listen("srt", "127.0.0.1:0", gosrt.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	transport := make(chan *astits.DemuxerData, 64)
	closed := make(chan error, 1)
	go func() { closed <- receiveProgramTransport(ctx, listener, transport) }()
	fixture := config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "program", IdleTimeoutSecs: 1,
		VirtualSource: &config.VirtualSource{
			Width: whipFixtureWidth, Height: whipFixtureHeight, FPS: 10, BitrateKbps: 210, Audio: codec, VideoCodec: videoCodec,
			Playlist: []config.VirtualItem{{File: "moving.mp4", DurationMS: 7500}}, BackupFile: "standby.png",
		},
		RTSPOutputs: []config.RTSPOutput{{PublishURL: "rtsp://" + server.NetListener().Addr().String() + "/record"}},
		SRTOutputs:  []config.SRTOutput{{URL: "srt://" + listener.Addr().String()}},
		WHIPOutputs: []config.WHIPOutput{{URL: whipURL}},
	}}}
	encode := func() []byte {
		t.Helper()
		data, err := yaml.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	cfg, err := config.Parse(encode())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	ready, done := make(chan *app.Gateway, 1), make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, cfg, "virtual-publish-test", app.Options{Serve: func(ctx context.Context, gateway *app.Gateway) error {
			ready <- gateway
			<-ctx.Done()
			return nil
		}})
	}()
	var gateway *app.Gateway
	select {
	case gateway = <-ready:
	case err := <-done:
		t.Fatalf("gateway startup failed: %v", err)
	case <-ctx.Done():
		t.Fatal("gateway startup timed out")
	}
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("publishers did not stop")
		}
	}()
	newCapture := func(name string) *programCapture {
		capture := &programCapture{name: name, alaw: codec == "g711a", codec: media.CodecH264, decoder: &rtph264.Decoder{PacketizationMode: 1}}
		if videoCodec == "h265" {
			capture.codec, capture.decoder = media.CodecH265, &rtph265.Decoder{}
		}
		if err := capture.decoder.Init(); err != nil {
			t.Fatal(err)
		}
		return capture
	}
	rtsp, srt, whip := newCapture("RTSP"), newCapture("SRT"), newCapture("WHIP")
	// A retry before the first restored picture can leave the source back
	// in streaming state with a small source gap. Retain the earlier samples
	// and receiver gaps, without dumping control revisions or encoder paths.
	defer func() {
		if !t.Failed() {
			return
		}
		for _, sample := range gateway.Monitor.Diagnostics().Samples {
			for _, source := range sample.Sources {
				if p := source.VirtualProgram; p != nil {
					t.Logf("sample at %d ms: phase=%s pending=%t starts=%d active=%t retries=%d frames=%d overflows=%d max_gap_ms=%d",
						sample.Time.Sub(started).Milliseconds(), source.State, p.Pending, p.EncoderStarts, p.EncoderPID != 0,
						source.Retries, source.VideoFrames, source.Overflows, source.MaxInputGapMS)
				}
			}
		}
	}()
	receive := func(n int, active ...*programCapture) {
		t.Helper()
		for _, stream := range active {
			stream.target = len(stream.video) + n
		}
		for slices.ContainsFunc(active, func(s *programCapture) bool { return len(s.video) < s.target }) {
			select {
			case <-ctx.Done():
				t.Fatalf("capture timed out: RTSP %d, SRT %d, WHIP %d frames", len(rtsp.video), len(srt.video), len(whip.video))
			case err := <-closed:
				t.Fatalf("SRT ended during playback: %v", err)
			case data := <-transport:
				srt.transport(t, data)
			case packet := <-receiver.packets:
				rtsp.packet(t, packet, packet.PayloadType != 96)
			case packet := <-video:
				whip.packet(t, packet, false)
			case packet := <-audio:
				whip.packet(t, packet, true)
			}
		}
	}
	checkSource := func(stage string, starts uint64) int {
		t.Helper()
		phase, program := gateway.ProgramStatus("program")
		if program == nil {
			t.Fatalf("%s: missing virtual program", stage)
		}
		t.Logf("%s at %d ms: phase=%s pending=%t starts=%d position_ms=%d RTSP/SRT/WHIP frames=%d/%d/%d max_gap_ms=%d/%d/%d",
			stage, time.Since(started).Milliseconds(), phase, program.Pending, program.EncoderStarts, program.PositionMS,
			len(rtsp.video), len(srt.video), len(whip.video), rtsp.gap.Milliseconds(), srt.gap.Milliseconds(), whip.gap.Milliseconds())
		if phase != "streaming" || program.Pending || program.EncoderStarts != starts || program.VideoCodec != videoCodec {
			t.Fatalf("%s: wanted %d shared %s encoder starts in streaming state, found %d for %s", stage, starts, videoCodec, program.EncoderStarts, program.VideoCodec)
		}
		return program.EncoderPID
	}
	receive(8, rtsp, srt, whip)
	if checkSource("initial", 1) == 0 {
		t.Fatal("shared moving program has no encoder")
	}
	for _, action := range []string{"backup", "restore"} {
		if _, err := gateway.ControlEditorProgram(cfg, "program", virtualsource.ProgramCommand{Action: action}); err != nil {
			t.Fatal(err)
		}
		receive(8, rtsp, srt, whip)
		if action == "backup" && checkSource(action, 2) != 0 {
			t.Fatal("still image retained an encoder")
		}
	}
	before := checkSource("restore", 3)
	fixture.Sources[0].WHIPOutputs[0].Disabled = true
	if err := gateway.Reload(encode()); err != nil {
		t.Fatal(err)
	}
	receive(4, rtsp, srt)
	if created, deleted := counts(); created != 1 || deleted != 1 || receiver.records.Load() != 1 || before == 0 || checkSource("disable WHIP", 3) != before {
		t.Fatalf("session replaced or retained: WHIP posts/deletes %d/%d, RTSP records %d", created, deleted, receiver.records.Load())
	}
	fixture.Sources[0].RTSPOutputs[0].Disabled = true
	fixture.Sources[0].SRTOutputs[0].Disabled = true
	if err := gateway.Reload(encode()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(4 * time.Second):
		t.Fatal("SRT receiver remained open")
	}
	baseline := rtsp.verify(t, ctx, ffmpeg, started)
	for _, capture := range []*programCapture{srt, whip} {
		pixels := capture.verify(t, ctx, ffmpeg, started)
		// A different join instant or a transport buffer can shift the capture
		// endpoints. All overlapping pictures must share the same PTS and pixels.
		const size = whipFixtureWidth * whipFixtureHeight
		compared := 0
		for i, pts := range capture.video {
			if pts < rtsp.video[0] || pts > rtsp.video[len(rtsp.video)-1] {
				continue
			}
			j, found := slices.BinarySearch(rtsp.video, pts)
			if !found || !bytes.Equal(pixels[i*size:(i+1)*size], baseline[j*size:(j+1)*size]) {
				t.Fatalf("%s did not share the RTSP picture at PTS %d", capture.name, pts)
			}
			compared++
		}
		if compared < 18 {
			t.Fatalf("%s has only %d overlapping pictures", capture.name, compared)
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		state, program := gateway.ProgramStatus("program")
		if state == "idle" && program != nil && program.EncoderPID == 0 && receiver.sessions.Load() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("encoder or RTSP recording session retained after disabling all outputs")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type programRecorder struct {
	packets           chan *rtp.Packet
	records, sessions atomic.Int32
}

func (r *programRecorder) OnAnnounce(c *gortsplib.ServerHandlerOnAnnounceCtx) (*base.Response, error) {
	if c.Path != "/record" || len(c.Description.Medias) != 2 {
		return &base.Response{StatusCode: base.StatusBadRequest}, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (r *programRecorder) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil, nil
}

func (r *programRecorder) OnRecord(c *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	r.records.Add(1)
	c.Session.OnPacketRTPAny(func(_ *description.Media, _ format.Format, packet *rtp.Packet) {
		select {
		case r.packets <- packet.Clone():
		default:
		}
	})
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (r *programRecorder) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx) { r.sessions.Add(1) }
func (r *programRecorder) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {
	r.sessions.Add(-1)
}

func receiveProgramTransport(ctx context.Context, listener gosrt.Listener, messages chan<- *astits.DemuxerData) error {
	request, err := listener.Accept2()
	if err != nil {
		return err
	}
	conn, err := request.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	demux := astits.NewDemuxer(ctx, conn, astits.DemuxerOptPacketSize(188))
	for {
		message, err := demux.NextData()
		if err != nil {
			return err
		}
		select {
		case messages <- message:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type programCapture struct {
	name    string
	alaw    bool
	codec   media.Codec
	decoder interface {
		Init() error
		Decode(*rtp.Packet) ([][]byte, error)
	}
	lastAudio, lastVideo *rtp.Packet
	videoPID, audioPID   uint16
	annexB               bytes.Buffer
	video, audio         []int64
	randomAccess         []bool
	energy               []int
	first, last          time.Time
	gap                  time.Duration
	target               int
}

func (s *programCapture) transport(t *testing.T, data *astits.DemuxerData) {
	t.Helper()
	if data.PMT != nil {
		for _, stream := range data.PMT.ElementaryStreams {
			if stream.StreamType == astits.StreamTypeH264Video && s.codec == media.CodecH264 ||
				stream.StreamType == astits.StreamTypeH265Video && s.codec == media.CodecH265 {
				s.videoPID = stream.ElementaryPID
			}
			for _, descriptor := range stream.ElementaryStreamDescriptors {
				registration := descriptor.Registration
				if registration == nil || registration.FormatIdentifier != 0x47373131 { // G711
					continue
				}
				law := byte(2)
				if s.alaw {
					law = 1
				}
				if stream.StreamType != astits.StreamTypePrivateData || !bytes.Equal(registration.AdditionalIdentificationInfo, []byte{1, law, 0x1f, 0x40, 1}) {
					t.Fatal("missing negotiated mono G.711 private registration")
				}
				s.audioPID = stream.ElementaryPID
			}
		}
	}
	if data.PES == nil {
		return
	}
	header := data.PES.Header.OptionalHeader
	if header == nil || header.PTS == nil || header.DTS != nil && header.DTS.Base != header.PTS.Base {
		t.Fatal("missing or reordered MPEG-TS clock")
	}
	switch data.PID {
	case s.videoPID:
		var au h264.AnnexB
		if err := au.Unmarshal(data.PES.Data); err != nil {
			t.Fatal(err)
		}
		s.picture(t, header.PTS.Base, au)
	case s.audioPID:
		s.sound(t, header.PTS.Base, data.PES.Data)
	default:
		t.Fatal("unannounced MPEG-TS elementary stream")
	}
}

func (s *programCapture) packet(t *testing.T, p *rtp.Packet, audio bool) {
	t.Helper()
	previous := s.lastVideo
	if audio {
		previous = s.lastAudio
	}
	if previous != nil && (previous.SSRC != p.SSRC || p.SequenceNumber != previous.SequenceNumber+1) {
		t.Fatalf("%s RTP track audio=%t restarted or lost packets", s.name, audio)
	}
	if audio {
		if s.alaw && p.PayloadType != 8 || !s.alaw && p.PayloadType != 0 {
			t.Fatalf("%s negotiated an unexpected audio codec", s.name)
		}
		s.lastAudio = p
		s.sound(t, int64(p.Timestamp)*90/8, p.Payload)
		return
	}
	s.lastVideo = p
	au, err := s.decoder.Decode(p)
	if errors.Is(err, rtph264.ErrMorePacketsNeeded) || errors.Is(err, rtph265.ErrMorePacketsNeeded) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	s.picture(t, int64(p.Timestamp), au)
}

func (s *programCapture) picture(t *testing.T, pts int64, au [][]byte) {
	t.Helper()
	now := time.Now()
	if len(s.video) == 0 {
		s.first = now
	} else {
		s.gap = max(s.gap, now.Sub(s.last))
		if delta := pts - s.video[len(s.video)-1]; delta <= 0 || delta > 27000 {
			t.Fatalf("%s video timestamp gap %d ticks", s.name, delta)
		}
	}
	s.last = now
	s.video = append(s.video, pts)
	unit := media.AccessUnit{Codec: s.codec, NALUs: au}
	if s.codec == media.CodecH265 {
		unit.Random = h265.IsRandomAccess(au)
	} else {
		unit.Random = h264.IsRandomAccess(au)
	}
	s.randomAccess = append(s.randomAccess, unit.DecodableKeyframe())
	for _, nalu := range au {
		s.annexB.Write([]byte{0, 0, 0, 1})
		s.annexB.Write(nalu)
	}
}

func (s *programCapture) sound(t *testing.T, pts int64, packet []byte) {
	t.Helper()
	if len(packet) != 160 || len(s.audio) > 0 && pts <= s.audio[len(s.audio)-1] {
		t.Fatalf("invalid %s 20 ms G.711 timing or length", s.name)
	}
	var samples []byte
	if s.alaw {
		var out g711.Alaw
		out.Unmarshal(packet)
		samples = out
	} else {
		var out g711.Mulaw
		out.Unmarshal(packet)
		samples = out
	}
	peak := 0
	for i := 0; i < len(samples); i += 2 {
		sample := int(int16(binary.BigEndian.Uint16(samples[i:])))
		peak = max(peak, sample, -sample)
	}
	s.audio = append(s.audio, pts)
	s.energy = append(s.energy, peak)
}

func (s *programCapture) verify(t *testing.T, ctx context.Context, ffmpeg string, started time.Time) []byte {
	t.Helper()
	format := "h264"
	if s.codec == media.CodecH265 {
		format = "hevc"
	}
	pixels := decodePublishedProgram(t, ctx, ffmpeg, format, &s.annexB, len(s.video))
	const size = whipFixtureWidth * whipFixtureHeight
	var frames [3]int
	var loud [3]int
	var maxSkew int64
	phase := 0
	for index, pts := range s.video {
		level := pixels[index*size+size/2]
		if (level > 230) != (phase == 1) {
			phase++
		}
		if phase >= len(frames) {
			t.Fatalf("%s returned unexpectedly to standby", s.name)
		}
		if frames[phase] == 0 && !s.randomAccess[index] {
			t.Fatalf("%s transition %d lacked parameter sets and IDR", s.name, phase)
		}
		if phase != 1 && frames[phase] > 0 && level <= pixels[(index-1)*size+size/2] {
			t.Fatalf("%s picture froze or moved backwards at frame %d", s.name, index)
		}
		frames[phase]++
		if index == 0 || index+1 == len(s.video) {
			continue
		}
		i, _ := slices.BinarySearch(s.audio, pts)
		if i > 0 && (i == len(s.audio) || pts-s.audio[i-1] < s.audio[i]-pts) {
			i--
		}
		if i >= len(s.audio) {
			t.Fatalf("%s missing G.711 stream", s.name)
		}
		maxSkew = max(maxSkew, s.audio[i]-pts, pts-s.audio[i])
		if s.energy[i] > 256 {
			loud[phase]++
		}
	}
	t.Logf("%s decoded %v frames (before/still/restored), %d G.711 packets, tone %v, first %v, max gap %v, max nearest audio %.2f ms",
		s.name, frames, len(s.audio), loud, s.first.Sub(started), s.gap, float64(maxSkew)/90)
	if frames[0] < 6 || frames[1] < 4 || frames[2] < 4 || loud[0] < 3 || loud[1] > 1 || loud[2] < 2 || s.gap > time.Second || maxSkew > 9000 {
		t.Fatalf("%s failed continuity, picture or audio checks", s.name)
	}
	return pixels
}
