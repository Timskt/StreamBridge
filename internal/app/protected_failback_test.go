//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

// One real SIP dialog spans a camera video outage, a smaller backup and an
// automatic return to the primary. Only the two RTSP cameras and GB peer are fake.
func TestGBFailbackProtectedResolution(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg required for protected GB playback")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	for _, camera := range []failbackFormat{
		{name: "H264", video: media.CodecH264, depth: 8},
		{name: "H265", video: media.CodecH265, depth: 8, profile: 1},
		{name: "H265-Main10-B", video: media.CodecH265, depth: 10, profile: 2, bframes: 2},
	} {
		t.Run(camera.name, func(t *testing.T) {
			if camera.video == media.CodecH265 {
				encoders, err := ffmpeginfo.VideoEncoders(ff)
				if err != nil {
					t.Fatal(err)
				}
				if !encoders.Has("libx265") {
					t.Skip("libx265 required to generate the HEVC cameras")
				}
			}
			primary := makeFailbackClip(t, ff, camera, "320x192", "red")
			backup := makeFailbackClip(t, ff, camera, "160x96", "lime")
			for _, x := range []int{16, 224} {
				t.Run(fmt.Sprintf("mask-at-%d", x), func(t *testing.T) {
					protectedFailback(t, ff, primary, backup, x)
				})
			}
		})
	}
}

type failbackFormat struct {
	name    string
	video   media.Codec
	depth   uint32
	profile uint8
	bframes int
}

type failbackClip struct {
	failbackFormat
	units []media.AccessUnit
}

const (
	failbackGOP   = 10
	failbackTicks = 90000 / 25
)

func makeFailbackClip(t *testing.T, ff string, camera failbackFormat, size, color string) failbackClip {
	t.Helper()
	// White beneath the mask makes any leak visible. The right-hand
	// swatch identifies the camera independently of the SIP/RTSP state.
	pattern := "testsrc2=s=" + size + ":r=25,drawbox=x=0:y=0:w=iw:h=ih/2:color=white:t=fill," +
		"drawbox=x=iw*7/8:y=0:w=iw/8:h=ih/2:color=" + color + ":t=fill," +
		"drawbox=x=0:y=ih*3/4:w=iw/2:h=ih/8:color=black:t=fill"
	// Burn the display index into four cells before encoding, so even a
	// smooth stream of different pictures in decode order fails the test.
	for bit := range 4 {
		pattern += fmt.Sprintf(",drawbox=x=iw*%d/8:y=ih*3/4:w=iw/8:h=ih/8:color=white:t=fill:enable='bitand(n,%d)'", bit, 1<<bit)
	}
	encoder, options, pixelFormat := "libx264", "-x264-params", "yuv420p"
	params := "aud=1:repeat-headers=1:scenecut=0"
	if camera.video == media.CodecH265 {
		encoder, options = "libx265", "-x265-params"
		params += ":open-gop=0:pools=none:frame-threads=1:log-level=error:b-adapt=0"
	}
	if camera.depth == 10 {
		pixelFormat = "yuv420p10le"
	}
	// Retain the encoder's reordering and timestamps in a short in-memory
	// transport stream. The fake cameras publish the elementary units over RTP.
	frames := fmt.Sprint(failbackGOP)
	cmd := exec.CommandContext(t.Context(), ff, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", pattern,
		"-frames:v", frames, "-pix_fmt", pixelFormat, "-c:v", encoder, "-threads", "1", "-preset", "ultrafast", "-g", frames, "-bf", fmt.Sprint(camera.bframes),
		options, params, "-f", "mpegts", "pipe:1")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("encode local %s camera %s: %v", camera.name, size, err)
	}
	units := readFailbackUnits(t, camera, raw)
	if camera.bframes != 0 {
		verifyFailbackBFrames(t, raw, units, size)
	}
	return failbackClip{failbackFormat: camera, units: units}
}

func readFailbackUnits(t *testing.T, camera failbackFormat, raw []byte) []media.AccessUnit {
	t.Helper()
	reader := mpegts.Reader{R: bytes.NewReader(raw)}
	if err := reader.Initialize(); err != nil {
		t.Fatal(err)
	}
	if len(reader.Tracks()) != 1 {
		t.Fatal("expected one synthetic video track")
	}
	reader.OnDecodeError(func(err error) { t.Fatal(err) })
	var units []media.AccessUnit
	read := func(pts, dts int64, nalus [][]byte) error {
		units = append(units, media.AccessUnit{Codec: camera.video, PTS90k: pts, DTS90k: dts, NALUs: nalus})
		return nil
	}
	random := h264.IsRandomAccess
	if camera.video == media.CodecH265 {
		random = h265.IsRandomAccess
		reader.OnDataH265(reader.Tracks()[0], read)
	} else {
		reader.OnDataH264(reader.Tracks()[0], read)
	}
	for err := reader.Read(); err != io.EOF; err = reader.Read() {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(units) != failbackGOP {
		t.Fatalf("incomplete %s camera GOP (%d pictures)", camera.name, len(units))
	}
	var seen [failbackGOP]bool
	for i := range units {
		unit := &units[i]
		unit.Random = random(unit.NALUs)
		if unit.Random != (i == 0) || i == 0 && !unit.DecodableKeyframe() || unit.DTS90k-units[0].DTS90k != int64(i)*failbackTicks {
			t.Fatalf("bad closed GOP or DTS at %s picture %d", camera.name, i)
		}
		delta := unit.PTS90k - units[0].PTS90k
		index := delta / failbackTicks
		if delta%failbackTicks != 0 || index < 0 || index >= failbackGOP || seen[index] {
			t.Fatalf("bad display order at %s picture %d", camera.name, i)
		}
		seen[index] = true
	}
	return units
}

func verifyFailbackBFrames(t *testing.T, raw []byte, units []media.AccessUnit, size string) {
	t.Helper()
	probe := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-threads", "1", "-f", "mpegts",
		"-show_entries", "frame=pict_type", "-of", "json", "pipe:0")
	probe.Stdin = bytes.NewReader(raw)
	data, err := probe.Output()
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Frames []struct {
			Picture string `json:"pict_type"`
		}
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	var bFrames, reordered int
	for _, frame := range result.Frames {
		if frame.Picture == "B" {
			bFrames++
		}
	}
	for i := 1; i < len(units); i++ {
		if units[i].PTS90k < units[i-1].PTS90k {
			reordered++
		}
	}
	if len(result.Frames) != failbackGOP || bFrames == 0 || reordered == 0 {
		t.Fatalf("invalid %s fixture: %d pictures, %d B, %d backward PTS", size, len(result.Frames), bFrames, reordered)
	}
	t.Logf("%s: %d pictures, %d B, %d backward PTS", size, len(result.Frames), bFrames, reordered)
}

// Keep sending PCMA while withholding pictures for longer than the primary
// read timeout. The same RTSP endpoint is healthy before the DESCRIBE probe.
func (clip failbackClip) start(t *testing.T, ctx context.Context, primary bool) (string, *gbSceneCamera) {
	t.Helper()
	var track format.Format
	var encode func([][]byte) ([]*rtp.Packet, error)
	params := clip.units[0].NALUs
	if clip.video == media.CodecH265 {
		hevc := &format.H265{PayloadTyp: 96, VPS: params[0], SPS: params[1], PPS: params[2]}
		encoder, err := hevc.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		track, encode = hevc, encoder.Encode
	} else {
		avc := &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: params[0], PPS: params[1]}
		encoder, err := avc.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		track, encode = avc, encoder.Encode
	}
	audio := byte(0x55)
	if primary {
		audio = 0xd5
	}
	return serveGBSceneCamera(t, ctx, track, audio, func(frame uint32) ([]*rtp.Packet, uint32, error) {
		if primary && frame >= 20 && frame < 60 {
			return nil, 0, nil
		}
		index := frame % failbackGOP
		unit := clip.units[index]
		pts := 180000 + (frame-index)*failbackTicks + uint32(unit.PTS90k-clip.units[0].PTS90k)
		packets, err := encode(unit.NALUs)
		return packets, pts, err
	})
}

func protectedFailback(t *testing.T, ff string, mainClip, backupClip failbackClip, x int) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mainURL, main := mainClip.start(t, ctx, true)
	backupURL, backup := backupClip.start(t, ctx, false)
	platform := assetTestPlatform{t: t, udp: virtualUDP(t), sipAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}}
	spec := config.Filter{ID: "private", Width: 160, Height: 96, Layers: []config.FilterLayer{{Type: "mask", X: x, Y: 16, Width: 32, Height: 32}}}
	incompatible := x+32 > 160
	if incompatible {
		spec.PlaceholderSeconds = 1
	}
	cfg := config.Config{LogLevel: "error", FilterMaxWorkers: 1,
		SIP:     config.SIPConfig{ListenAddress: platform.sipAddr.String(), RTPListenIP: "127.0.0.1"},
		Filters: []config.Filter{spec},
		Sources: []config.Source{{ID: "camera", URL: mainURL, BackupURL: backupURL, RTSPTransport: "tcp",
			OnDemand: true, IdleTimeoutSecs: 8, ReadTimeoutSecs: 1, PrimaryProbeSecs: 5,
			QueueSize: 16, QueueMaxKiB: 512, QueueMaxMS: 500,
			Targets: []config.Platform{{ID: "gb", Filter: spec.ID, Server: platform.udp.LocalAddr().String(), ServerID: "server",
				Domain: "test", DeviceID: "asset-device", ChannelID: "asset-video", Username: rand.Text(), Password: rand.Text()}},
		}},
	}.WithDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := g.configure(&cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.runManager(cancel) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	platform.register()
	receiver := virtualUDP(t)
	call := &privateGBCall{assetTestPlatform: platform, id: "protected", ssrc: 100000011}
	call.invite(receiver, 200)
	call.ack()
	if err := receiver.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	input := g.inputs["camera"]
	branch := input.variants[spec.ID]
	var keyframes []bool
	var sawPrimary, sawBackup bool
	var workload gbVideoWorkload
	var nextSample time.Time
	var restored int
	var audio [3]int
	var audioPhase int
	var previousDTS uint64
	var skew, maxGap, maxAudioGap time.Duration
	for restored < 15 {
		if call.program.Len() > 4<<20 || len(call.video) > 400 {
			t.Fatal("exceeded receiver capture budget")
		}
		offset, nv, na := call.program.Len(), len(call.video), len(call.audio)
		receivePrivateGB(t, receiver, call)
		if len(call.audio) > na {
			stamp := call.audio[na]
			sound := readGBSceneAudio(t, call.program.Bytes()[offset:], stamp.pts)
			if bytes.Count(sound, sound[:1]) != 160 {
				t.Fatal("modified PCMA payload")
			}
			if na > 0 {
				prev := call.audio[na-1]
				if int32(stamp.pts-prev.pts) <= 0 {
					t.Fatalf("PCMA PTS regressed at packet %d: %d to %d", na, prev.pts, stamp.pts)
				}
				maxAudioGap = max(maxAudioGap, stamp.at.Sub(prev.at))
			}
			switch sound[0] {
			case 0x55:
				if incompatible || audioPhase == 2 {
					t.Fatal("unexpected backup audio")
				}
				audioPhase = 1
			case 0xd5:
				if audioPhase == 1 || incompatible && main.plays.Load() == 2 {
					audioPhase = 2
				}
			default:
				t.Fatal("unexpected PCMA content")
			}
			if audio[audioPhase] != 0 {
				if delta := stamp.pts - call.audio[na-1].pts; delta != 1800 {
					t.Fatalf("20 ms PCMA timestamp advanced by %d ticks at packet %d", delta, na)
				}
			}
			audio[audioPhase]++
		}
		if len(call.video) == nv {
			continue
		}
		stamp := call.video[nv]
		if nv > 0 {
			prev := call.video[nv-1]
			if int32(stamp.pts-prev.pts) <= 0 {
				t.Fatalf("video PTS regressed at %d", nv)
			}
			maxGap = max(maxGap, stamp.at.Sub(prev.at))
		}
		ps := call.program.Bytes()
		pos := bytes.LastIndex(ps, []byte{0, 0, 1, 0xe0})
		if pos < 0 {
			t.Fatal("missing video PES")
		}
		var pes mpeg2.PesPacket
		if err := pes.Decode(codec.NewBitStream(ps[pos:])); err != nil {
			t.Fatal(err)
		}
		if delta := int32(uint32(pes.Pts) - stamp.pts); delta < 3510 || delta > 3600 || pes.Pts != pes.Dts || pes.Dts <= previousDTS {
			t.Fatalf("invalid video RTP/PTS/DTS at frame %d: %d/%d/%d, previous DTS %d", nv, stamp.pts, pes.Pts, pes.Dts, previousDTS)
		}
		previousDTS = pes.Dts
		var nalus h264.AnnexB
		if err := nalus.Unmarshal(pes.Pes_payload); err != nil {
			t.Fatal(err)
		}
		keyframes = append(keyframes, checkProtectedIDR(t, ps[:pos], nalus))
		if !stamp.at.Before(nextSample) {
			workload.observe(branch.processingStatus(), g.ResourceStatus())
			nextSample = stamp.at.Add(time.Second)
		}
		info := input.source.Snapshot()
		if info.Video.Codec != string(mainClip.video) || info.Depth != mainClip.depth || mainClip.profile != 0 && info.Profile != mainClip.profile {
			t.Fatalf("unexpected %s camera metadata: %+v", mainClip.video, info.Video)
		}
		if !sawBackup && !info.UsingBackup && info.Width == 320 && info.Height == 192 {
			sawPrimary = true
		}
		if info.UsingBackup && info.Width == 160 && info.Height == 96 {
			sawBackup = true
		}
		if sawBackup && !info.UsingBackup && info.Width == 320 && info.Height == 192 && branch.processing.Counts().State == "encoding" {
			restored++
		}
	}
	playbacks := g.manager.Snapshot().Playbacks
	if len(playbacks) != 1 || playbacks[0].ACKMS == nil || playbacks[0].ClosedMS != nil || playbacks[0].DTSRegressions != 0 {
		t.Fatal("failback did not retain a single acknowledged GB dialog with increasing DTS")
	}
	call.send(call.message(sip.BYE, 2))
	call.expectResponse(200, sip.BYE)
	closed := g.manager.Snapshot()
	if len(closed.Playbacks) != 1 || closed.Playbacks[0].ID != playbacks[0].ID || closed.Playbacks[0].Reason != "bye" ||
		closed.Playbacks[0].ClosedMS == nil || closed.Playbacks[0].Queue.QueuedFrames != 0 || closed.Sources[0].Sessions != 0 {
		t.Fatal("BYE did not close the original GB playback and release its queue")
	}
	info := input.source.Snapshot()
	primaryIDR := input.source.VideoContinuity()
	if !sawPrimary || !sawBackup || info.PrimaryProbeAttempts != 1 || info.PrimaryProbeFailures != 0 || main.plays.Load() != 2 || backup.plays.Load() != 1 {
		t.Fatalf("unexpected primary/backup sequence: plays %d/%d, probes %d, primary=%t backup=%t", main.plays.Load(), backup.plays.Load(), info.PrimaryProbeAttempts, sawPrimary, sawBackup)
	}
	if info.Retries != 1 || info.GOP != failbackGOP || info.LostPackets != 0 || info.Overflows != 0 || info.OversizedAccessUnits != 0 {
		t.Fatalf("failback: retries %d, GOP %d, packet loss %d, overflows %d, oversized units %d",
			info.Retries, info.GOP, info.LostPackets, info.Overflows, info.OversizedAccessUnits)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if !branch.output.Active() && !input.source.Fanout.Active() && branch.processing.Counts().State == "idle" && g.FilterLimitStatus().Active == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	final := branch.processingStatus()
	limit := g.FilterLimitStatus()
	if branch.output.Active() || input.source.Fanout.Active() || final.PID != 0 || final.State != "idle" || final.InputQueue.QueuedFrames != 0 || limit.Active != 0 || limit.Waiting != 0 {
		t.Fatal("filter or input subscription remained after BYE")
	}
	cancel()
	platform.register()
	for end := time.Now().Add(time.Second); (main.sessions.Load() != 0 || backup.sessions.Load() != 0) && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if main.sessions.Load() != 0 || backup.sessions.Load() != 0 {
		t.Fatal("RTSP sessions not released")
	}
	phases := protectedPictures(t, ff, call, keyframes, x)
	firstProtected := call.video[phases[0]+phases[1]].at
	fromPlay, fromIDR := firstProtected.Sub(info.Connection), firstProtected.Sub(primaryIDR)
	t.Logf("recovered primary PLAY to protected picture %s, input IDR to protected picture %s", fromPlay, fromIDR)
	// The camera repeats its IDR every 400 ms. A compatible input should
	// not have to wait out the incompatible backup's four-second backoff.
	if fromPlay < 0 || fromIDR < 0 || fromPlay > 1500*time.Millisecond || fromIDR > time.Second {
		t.Error("delayed or mistimed protected recovery")
	}
	if incompatible && final.Starts != 2 || !incompatible && final.Starts != 3 {
		t.Fatalf("unexpected encoder start count: %d", final.Starts)
	}
	// Compare only the matching camera's PCMA with each decoded picture.
	// The test deliberately leaves a gap without audio during black standby.
	sounds := [3][]gbSceneStamp{call.audio[:audio[0]], call.audio[audio[0] : audio[0]+audio[1]], call.audio[audio[0]+audio[1]:]}
	if incompatible {
		black, resumed := call.video[phases[0]], call.video[phases[0]+phases[1]]
		for _, packet := range call.audio {
			if int32(packet.pts-black.pts) >= 0 && int32(packet.pts-resumed.pts) < 0 {
				t.Fatal("audio inside silent standby interval")
			}
		}
	}
	var activeGap time.Duration
	for i, frame := range call.video {
		phase := 0
		if i >= phases[0]+phases[1] {
			phase = 2
		} else if i >= phases[0] {
			phase = 1
		}
		if incompatible && phase == 1 {
			continue
		}
		if i > 0 && i != phases[0] && i != phases[0]+phases[1] {
			prev := call.video[i-1]
			if delta := frame.pts - prev.pts; delta != failbackTicks {
				t.Fatalf("25 fps video PTS advanced by %d ticks at frame %d", delta, i)
			}
			activeGap = max(activeGap, frame.at.Sub(prev.at))
		}
		nearest := time.Second
		for _, packet := range sounds[phase] {
			nearest = min(nearest, gbSceneDuration(gbSceneAbs(int32(packet.pts-frame.pts))))
		}
		skew = max(skew, nearest)
	}
	first := call.video[0].at.Sub(call.acked)
	t.Logf("ACK to first picture %s, max gap within live phases %s, %s", first, activeGap, workload.String())
	if first < 0 || first > 2*time.Second || activeGap > 500*time.Millisecond {
		t.Error("slow startup or stall within a live phase")
	}
	t.Logf("decoded primary/backup or standby/restored %v, PCMA %v, max video/audio gap %s/%s, nearest A/V skew %s, encoder starts %d", phases, audio, maxGap, maxAudioGap, skew, final.Starts)
	if maxGap > 2*time.Second || skew > 80*time.Millisecond || audio[0] < 20 || audio[2] < 10 || !incompatible && (audio[1] < 150 || maxAudioGap > time.Second) {
		t.Fatal("insufficient continuity or audio")
	}
}

// A tolerant decoder may sniff H.264 even if the stream map still announces
// HEVC. Check each IDR's own pack, including the silent black placeholders.
func checkProtectedIDR(t *testing.T, prefix []byte, nalus h264.AnnexB) bool {
	t.Helper()
	if !h264.IsRandomAccess(nalus) {
		return false
	}
	if !(media.AccessUnit{Codec: media.CodecH264, NALUs: nalus, Random: true}).DecodableKeyframe() {
		t.Fatal("protected output lacks SPS or PPS before IDR")
	}
	for _, nalu := range nalus {
		if h264.NALUType(nalu[0]&31) != h264.NALUTypeSPS {
			continue
		}
		var sps h264.SPS
		if err := sps.Unmarshal(nalu); err != nil || sps.Width() != 160 || sps.Height() != 96 || sps.BitDepthLumaMinus8 != 0 {
			t.Fatalf("expected 160x96 8-bit H.264 output: %v", err)
		}
	}
	pack := bytes.LastIndex(prefix, []byte{0, 0, 1, 0xba})
	start := bytes.LastIndex(prefix, []byte{0, 0, 1, 0xbc})
	if pack < 0 || start < pack {
		t.Fatal("missing program stream map on IDR")
	}
	var psm mpeg2.Program_stream_map
	if err := psm.Decode(codec.NewBitStream(prefix[start:])); err != nil {
		t.Fatal(err)
	}
	var video, audio uint8
	for _, stream := range psm.Stream_map {
		switch stream.Elementary_stream_id {
		case 0xe0:
			video = stream.Stream_type
		case 0xc0:
			audio = stream.Stream_type
		}
	}
	if video != uint8(mpeg2.PS_STREAM_H264) || audio != uint8(mpeg2.PS_STREAM_G711A) {
		t.Fatalf("expected H.264 and PCMA in program stream map, got %#x and %#x", video, audio)
	}
	return true
}

func protectedPictures(t *testing.T, ff string, call *privateGBCall, keys []bool, x int) [3]int {
	t.Helper()
	decoder := exec.CommandContext(t.Context(), ff, "-v", "error", "-xerror", "-threads", "1", "-filter_threads", "1", "-f", "mpeg", "-i", "pipe:0",
		"-an", "-threads", "1", "-vsync", "0", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = bytes.NewReader(call.program.Bytes())
	raw, err := decoder.Output()
	const size = 160 * 96
	if err != nil || len(raw) != len(keys)*size {
		t.Fatalf("decode all %d PS frames in one session: bytes=%d err=%v", len(keys), len(raw), err)
	}
	var count [3]int
	phase := 0
	var previous []byte
	for i, key := range keys {
		pixels := raw[i*size : (i+1)*size]
		black := slices.Max(pixels) < 20
		marker := pixels[12*160+150]
		backup := marker > 120
		if black || backup {
			if phase == 2 || black != (x+32 > 160) {
				t.Fatalf("frame %d unexpected backup/standby, marker %d", i, marker)
			}
			phase = 1
		} else if phase == 1 {
			phase = 2
		}
		if (count[phase] == 0 || black) && !key {
			t.Fatalf("phase %d lacks SPS/PPS/IDR on first picture", phase)
		}
		count[phase]++
		if black {
			continue
		}
		if marker < 40 || marker > 200 || pixels[12*160+80] < 220 || bytes.Equal(previous, pixels) {
			t.Fatalf("frame %d frozen or missing camera marker %d", i, marker)
		}
		var displayed int
		for bit := range 4 {
			if pixels[78*160+10+bit*20] > 127 {
				displayed |= 1 << bit
			}
		}
		if expected := (count[phase] - 1) % failbackGOP; displayed != expected {
			t.Fatalf("frame %d in phase %d has display index %d, want %d", i, phase, displayed, expected)
		}
		previous = pixels
		scale := 2
		if backup {
			scale = 1
		}
		// Mask coordinates belong to the input, before scaling. Allow two
		// edge pixels for resampling and lossy H.264 ringing.
		for row := 16/scale + 2; row < 48/scale-2; row++ {
			if slices.Max(pixels[row*160+x/scale+2:row*160+(x+32)/scale-2]) > 20 {
				t.Fatalf("frame %d row %d private region exposed", i, row)
			}
		}
	}
	if count[0] < 10 || count[1] < 3 || count[2] < 10 {
		t.Fatalf("missing phase: %v", count)
	}
	return count
}
