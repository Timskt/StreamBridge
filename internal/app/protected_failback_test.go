//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/config"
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
	makeClip := func(size, color string) []byte {
		// White beneath the mask makes any leak visible. The right-hand
		// swatch identifies the camera independently of the SIP/RTSP state.
		pattern := "testsrc2=s=" + size + ":r=25,drawbox=x=0:y=0:w=iw:h=ih/2:color=white:t=fill," +
			"drawbox=x=iw*7/8:y=0:w=iw/8:h=ih/2:color=" + color + ":t=fill"
		cmd := exec.CommandContext(t.Context(), ff, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", pattern,
			"-frames:v", "10", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-g", "10", "-bf", "0",
			"-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1")
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("encode local camera %s: %v", size, err)
		}
		return raw
	}
	primary := makeClip("320x192", "red")
	backup := makeClip("160x96", "lime")
	for _, x := range []int{16, 224} {
		t.Run(fmt.Sprintf("mask-at-%d", x), func(t *testing.T) {
			protectedFailback(t, ff, primary, backup, x)
		})
	}
}

// Keep sending PCMA while withholding pictures for longer than the primary
// read timeout. The same RTSP endpoint is healthy before the DESCRIBE probe.
func interruptedPrimary(t *testing.T, ctx context.Context, data []byte) (string, *gbSceneCamera) {
	t.Helper()
	var pictures [][][]byte
	track := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	for len(data) > 0 {
		end := bytes.Index(data[4:], []byte{0, 0, 0, 1, 9})
		if end < 0 {
			end = len(data)
		} else {
			end += 4
		}
		var au h264.AnnexB
		if err := au.Unmarshal(data[:end]); err != nil {
			t.Fatal(err)
		}
		pictures = append(pictures, au[1:])
		data = data[end:]
	}
	if len(pictures) != 10 || !(media.AccessUnit{Codec: media.CodecH264, NALUs: pictures[0], Random: true}).DecodableKeyframe() {
		t.Fatal("incomplete primary camera fixture")
	}
	track.SPS, track.PPS = pictures[0][0], pictures[0][1]
	encoder, err := track.CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	return serveGBSceneCamera(t, ctx, track, 0xd5, func(frame uint32) ([]*rtp.Packet, uint32, error) {
		if frame >= 20 && frame < 60 {
			return nil, 0, nil
		}
		packets, err := encoder.Encode(pictures[frame%uint32(len(pictures))])
		return packets, 180000 + 3600*frame, err
	})
}

func protectedFailback(t *testing.T, ff string, mainClip, backupClip []byte, x int) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mainURL, main := interruptedPrimary(t, ctx, mainClip)
	backupURL, backup := startGBSceneCamera(t, ctx, backupClip, 0x55, 10)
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
	var sawBackup bool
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
			t.Fatalf("invalid video RTP/PTS/DTS at frame %d: %d/%d/%d", nv, stamp.pts, pes.Pts, pes.Dts)
		}
		previousDTS = pes.Dts
		var nalus h264.AnnexB
		if err := nalus.Unmarshal(pes.Pes_payload); err != nil {
			t.Fatal(err)
		}
		keyframes = append(keyframes, (media.AccessUnit{Codec: media.CodecH264, NALUs: nalus, Random: true}).DecodableKeyframe())
		info := input.source.Snapshot()
		if info.UsingBackup && info.Video.Width == 160 && info.Video.Height == 96 {
			sawBackup = true
		}
		if sawBackup && !info.UsingBackup && info.Video.Width == 320 && info.Video.Height == 192 && branch.processing.Counts().State == "encoding" {
			restored++
		}
	}
	call.send(call.message(sip.BYE, 2))
	call.expectResponse(200, sip.BYE)
	info := input.source.Snapshot()
	primaryIDR := input.source.VideoContinuity()
	if !sawBackup || info.PrimaryProbeAttempts != 1 || info.PrimaryProbeFailures != 0 || main.plays.Load() != 2 || backup.plays.Load() != 1 {
		t.Fatalf("unexpected primary/backup sequence: plays %d/%d, probes %d, backup=%t", main.plays.Load(), backup.plays.Load(), info.PrimaryProbeAttempts, sawBackup)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if !branch.output.Active() && !input.source.Fanout.Active() && branch.processing.Counts().State == "idle" && g.FilterLimitStatus().Active == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	final := branch.processingStatus()
	if branch.output.Active() || input.source.Fanout.Active() || final.PID != 0 || final.State != "idle" || g.FilterLimitStatus().Active != 0 {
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
		nearest := time.Second
		for _, packet := range sounds[phase] {
			nearest = min(nearest, gbSceneDuration(gbSceneAbs(int32(packet.pts-frame.pts))))
		}
		skew = max(skew, nearest)
	}
	t.Logf("decoded primary/backup or standby/restored %v, PCMA %v, max video/audio gap %s/%s, nearest A/V skew %s, encoder starts %d", phases, audio, maxGap, maxAudioGap, skew, final.Starts)
	if maxGap > 2*time.Second || skew > 80*time.Millisecond || audio[0] < 20 || audio[2] < 10 || !incompatible && (audio[1] < 150 || maxAudioGap > time.Second) {
		t.Fatal("insufficient continuity or audio")
	}
}

func protectedPictures(t *testing.T, ff string, call *privateGBCall, keys []bool, x int) [3]int {
	t.Helper()
	decoder := exec.CommandContext(t.Context(), ff, "-v", "error", "-xerror", "-threads", "1", "-f", "mpeg", "-i", "pipe:0",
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
