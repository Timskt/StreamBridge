//go:build !lite && !liteweb

package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	assetcatalog "streambridge/internal/assets"
	"streambridge/internal/config"
	streamfilter "streambridge/internal/filter"
	"streambridge/internal/media"
)

func TestGBFiniteVideoInsertionKeepsDecodableTCPDialog(t *testing.T) {
	runGBVideoScene(t, gbVideoScene{width: 320, height: 180, playback: "once", audio: "camera"})
}

func TestGBFiniteVideoInsertionResumesAfterLiveEdit(t *testing.T) {
	runGBVideoScene(t, gbVideoScene{width: 320, height: 180, playback: "once", audio: "asset", liveEdit: true})
}

func TestGBTimedDirectorVideoResumesAndLeavesSceneActive(t *testing.T) {
	runGBVideoScene(t, gbVideoScene{width: 320, height: 180, playback: "once", audio: "asset", liveEdit: true, timedDirector: true})
}

func TestGBLocalVideoInsertion(t *testing.T) {
	path := os.Getenv("STREAMBRIDGE_TEST_VIDEO")
	if path == "" {
		t.Skip("set STREAMBRIDGE_TEST_VIDEO to a private local MP4")
	}
	runGBVideoInsertionMatrix(t, path)
}

func TestGBSyntheticVideoInsertion(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_SYNTHETIC_VIDEO") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_SYNTHETIC_VIDEO=1 for the 720p/1080p matrix")
	}
	runGBVideoInsertionMatrix(t, makeGBSyntheticClip(t))
}

func makeGBSyntheticClip(t *testing.T) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal("FFmpeg is required to generate the synthetic clip")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal("ffprobe is required to check the synthetic clip")
	}
	path := filepath.Join(t.TempDir(), "synthetic.mp4")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=1280x720:r=25:d=9.12",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=9.12",
		"-map", "0:v:0", "-map", "1:a:0", "-c:v", "libx264", "-threads", "1", "-preset", "veryfast",
		"-profile:v", "high", "-pix_fmt", "yuv420p", "-g", "100", "-bf", "2", "-x264-params", "scenecut=0:b-adapt=0",
		"-b:v", "4M", "-maxrate", "6M", "-bufsize", "8M", "-c:a", "aac", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate synthetic H.264/AAC fixture: %s (%v)", bytes.TrimSpace(output), err)
	}
	checkGBSyntheticGOP(t, ctx, ffprobe, path)
	return path
}

func checkGBSyntheticGOP(t *testing.T, ctx context.Context, ffprobe, path string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_frames",
		"-show_entries", "frame=key_frame,pict_type", "-of", "json", path)
	var probe struct {
		Frames []struct {
			Key  int    `json:"key_frame"`
			Type string `json:"pict_type"`
		}
	}
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe synthetic GOP: %v", err)
	}
	if err := json.Unmarshal(data, &probe); err != nil || len(probe.Frames) != 228 {
		t.Fatalf("invalid synthetic GOP: got %d frames (%v)", len(probe.Frames), err)
	}
	var bFrames int
	for i, frame := range probe.Frames {
		if (frame.Key == 1) != (i%100 == 0) {
			t.Fatalf("unexpected keyframe flag %d for synthetic frame %d", frame.Key, i)
		}
		if frame.Type == "B" {
			bFrames++
		}
	}
	if bFrames == 0 {
		t.Fatal("synthetic long GOP contains no B frames")
	}
	t.Logf("synthetic H.264 fixture: %d frames, 100-frame GOP, %d B frames", len(probe.Frames), bFrames)
}

func runGBVideoInsertionMatrix(t *testing.T, path string) {
	t.Helper()
	for _, size := range []struct{ width, height int }{{1280, 720}, {1920, 1080}} {
		for _, mode := range []struct{ playback, audio string }{{"once", "asset"}, {"loop", "mix"}} {
			t.Run(fmt.Sprintf("%dp/%s_%s", size.height, mode.playback, mode.audio), func(t *testing.T) {
				runGBVideoScene(t, gbVideoScene{width: size.width, height: size.height, path: path, playback: mode.playback, audio: mode.audio})
			})
		}
	}
}

type gbVideoScene struct {
	width, height   int
	fps             int
	path            string
	playback, audio string
	cameraSample    []byte
	cameraGOP       int
	hevcCamera      *gbHEVCCameraFixture
	earlyScale      bool
	liveEdit        bool
	timedDirector   bool
	liveSequence    bool
	liveSoak        *gbLiveSoak
}

func runGBVideoScene(t *testing.T, scenario gbVideoScene) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	assets := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", assets)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	timeout := 95 * time.Second
	if scenario.liveSoak != nil {
		timeout = scenario.liveSoak.timeout()
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	fixture := func(luma string, options ...string) *exec.Cmd {
		args := []string{"-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", "color=gray:s=320x180:r=25",
			"-vf", "geq=lum='" + luma + "':cb=128:cr=128", "-an", "-c:v", "libx264", "-threads", "1", "-g", "25"}
		return exec.CommandContext(ctx, ffmpeg, append(args, options...)...)
	}
	const videoFile = "insert.mp4"
	clipFrames := 40
	var clipDuration time.Duration
	bitrate, maskSize := 512, 24
	cameraFixture := fixture("42+3*mod(N,25)")
	if scenario.timedDirector {
		// Render a black corner in the synthetic input before the temporary
		// scene starts. The asset does not have that mark, so only the scene's
		// mask can protect both the inserted clip and the wider area after EOF.
		cameraFixture = fixture("if(lt(X,24)*lt(Y,24),16,42+3*mod(N,25))")
	}
	if scenario.path != "" {
		clipDuration = stageGBLocalVideo(t, ctx, assets, videoFile, scenario.path)
		bitrate, maskSize = 5000, 96
		cameraFixture = exec.CommandContext(ctx, ffmpeg, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i",
			fmt.Sprintf("testsrc2=s=%dx%d:r=25", scenario.width, scenario.height),
			"-vf", "drawbox=x=iw*3/4:y=0:w=iw/8:h=ih/8:c=magenta:t=fill,drawbox=x=iw*7/8:y=0:w=iw/8:h=ih/8:c=lime:t=fill",
			"-an", "-c:v", "libx264", "-threads", "2", "-g", "25")
	} else if scenario.liveEdit {
		clipFrames = 95
		cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=gray:s=320x180:r=25:d=3.8",
			"-f", "lavfi", "-i", "aevalsrc='0.5*sin(2*PI*t*if(lt(t,1.3),400,1000))':s=48000:d=3.8",
			"-vf", "geq=lum='135+N':cb=128:cr=128", "-c:v", "libx264", "-threads", "1", "-g", "25", "-bf", "2",
			"-x264-params", "scenecut=0", "-c:a", "aac", filepath.Join(assets, videoFile))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generate insertion picture and distinct tones: %s (%v)", bytes.TrimSpace(output), err)
		}
	} else if output, err := fixture("155+2*N", "-frames:v", strconv.Itoa(clipFrames), "-bf", "2", "-y", filepath.Join(assets, videoFile)).CombinedOutput(); err != nil {
		t.Fatalf("generate video fixture: %s (%v)", bytes.TrimSpace(output), err)
	}
	cameraSample := scenario.cameraSample
	if len(cameraSample) == 0 && scenario.hevcCamera == nil {
		cameraFixture.Args = append(cameraFixture.Args, "-frames:v", "25", "-preset", "ultrafast", "-bf", "0",
			"-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1")
		cameraSample, err = cameraFixture.Output()
		if err != nil {
			t.Fatalf("generate camera fixture: %v", err)
		}
	}
	cameraAudio := byte(0xd5)
	if scenario.path != "" || scenario.liveEdit {
		// Distinguish the camera samples even when the clip track is silent.
		cameraAudio = 0xba
	}
	cameraGOP := scenario.cameraGOP
	if cameraGOP == 0 {
		cameraGOP = 25
	}
	var cameraURL string
	var camera *gbSceneCamera
	if scenario.hevcCamera != nil {
		cameraURL, camera = scenario.hevcCamera.start(t, ctx, cameraAudio)
	} else {
		cameraURL, camera = startGBSceneCamera(t, ctx, cameraSample, cameraAudio, cameraGOP)
	}
	platform := virtualUDP(t)
	sipAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}
	mediaListener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: sipAddr.IP})
	if err != nil {
		t.Fatal(err)
	}
	defer mediaListener.Close()
	const source, filter, rule, device = "camera", "main", "insert", "camera-device"
	fps, width, height := 25, 0, 0
	if scenario.fps > 0 {
		fps, width, height = scenario.fps, scenario.width, scenario.height
	}
	if scenario.fps != 0 && !scenario.earlyScale {
		maskSize = maskSize * 3840 / scenario.width
	}
	layers := []config.FilterLayer{
		{Type: "video", File: videoFile, FullFrame: true, Audio: scenario.audio, Appearance: &config.AppearanceRule{ID: rule, Mode: "manual", Playback: scenario.playback}},
		{Type: "mask", X: 0, Y: 0, Width: maskSize, Height: maskSize},
	}
	if scenario.liveSequence {
		layers = makeGBLiveSequence(t, assets, layers, scenario.liveSoak)
	}
	if scenario.earlyScale {
		layers = append([]config.FilterLayer{{Type: "resize", Width: width, Height: height}}, layers...)
	}
	filterSpec := config.Filter{ID: filter, Width: width, Height: height, FPS: fps, GOP: fps, BitrateKbps: bitrate, Layers: layers}
	if scenario.timedDirector {
		layers[0].Appearance, layers[0].Audio = nil, ""
		filterSpec.Layers = nil
		filterSpec.DirectorScenes = []config.DirectorScene{{ID: rule, Audio: scenario.audio, Layers: layers}}
	}
	cfg := config.Config{
		SIP: config.SIPConfig{ListenAddress: sipAddr.String(), RTPListenIP: "127.0.0.1"}, LogLevel: "error", FilterMaxWorkers: 1,
		Filters: []config.Filter{filterSpec},
		Sources: []config.Source{{ID: source, URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			Targets: []config.Platform{{ID: "gb", Server: platform.LocalAddr().String(), ServerID: "server", Domain: "test",
				DeviceID: device, ChannelID: device, Username: "fixture", Password: "fixture-only", Filter: filter}},
		}},
	}.WithDefaults()
	if scenario.liveSoak != nil {
		cfg.Sources[0].Targets[0].RegisterExpires = 120
		cfg.Sources[0].Targets[0].KeepaliveSeconds = 5
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(&cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- gateway.runManager(cancel) }()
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
	readSIP := func() sip.Message {
		t.Helper()
		if err := platform.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var buf [8192]byte
		n, peer, err := platform.ReadFromUDP(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		if peer.String() != sipAddr.String() {
			t.Fatal("SIP used an unexpected socket")
		}
		msg, err := sip.ParseMessage(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	sendSIP := func(msg sip.Message) {
		t.Helper()
		if _, err := platform.WriteToUDP([]byte(msg.String()), sipAddr); err != nil {
			t.Fatal(err)
		}
	}
	var registrar *gbSoakRegistrar
	if scenario.liveSoak != nil {
		registrar = startGBSoakRegistrar(t, platform, sipAddr, device, scenario.liveSoak.grant)
		readSIP = func() sip.Message { return registrar.response(t) }
	}
	expectResponse := func(method sip.RequestMethod, code int) *sip.Response {
		t.Helper()
		msg, ok := readSIP().(*sip.Response)
		if !ok || msg.StatusCode != code || msg.CSeq().MethodName != method {
			t.Fatalf("missing %s response %d", method, code)
		}
		return msg
	}
	if registrar == nil {
		register, ok := readSIP().(*sip.Request)
		if !ok || register.Method != sip.REGISTER || register.From().Address.User != device {
			t.Fatal("missing camera registration")
		}
		sendSIP(sip.NewResponseFromRequest(register, 200, "OK", nil))
	}
	request := func(method sip.RequestMethod, seq uint32, tag string) *sip.Request {
		req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: device, Host: "127.0.0.1", Port: sipAddr.Port})
		req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP "+platform.LocalAddr().String()+";branch="+sip.GenerateBranch()+";rport"))
		req.AppendHeader(sip.NewHeader("From", "<sip:server@test>;tag=remote"))
		to := "<sip:" + device + "@test>"
		if tag != "" {
			to += ";tag=" + tag
		}
		req.AppendHeader(sip.NewHeader("To", to))
		req.AppendHeader(sip.NewHeader("Call-ID", "finite-video-scene-wire"))
		req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
		req.SetBody(nil)
		return req
	}
	invite := request(sip.INVITE, 1, "")
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\na=connection:new\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=0100000011\r\n", mediaListener.Addr().(*net.TCPAddr).Port)))
	sendSIP(invite)
	expectResponse(sip.INVITE, 100)
	answer := expectResponse(sip.INVITE, 200)
	tag, ok := answer.To().Params.Get("tag")
	if !ok || tag == "" {
		t.Fatal("missing established To tag")
	}
	ackAt := time.Now()
	sendSIP(request(sip.ACK, 1, tag))
	if err := mediaListener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	receiver, err := mediaListener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	if err := receiver.SetReadDeadline(time.Now().Add(75 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var triggerAt, insertAt, editAt, cancelAt, restoreAt time.Time
	var insertionPID int
	branch := gateway.inputs[source].variants[filter]
	var program bytes.Buffer
	var video, audio []gbSceneStamp
	reader := bufio.NewReader(receiver)
	var length [2]byte
	var wire [2048]byte
	var seq uint16
	readRTP := func(n int) rtp.Packet {
		t.Helper()
		if _, err := io.ReadFull(reader, length[:]); err != nil {
			t.Fatalf("read RTP packet %d: %v", n, err)
		}
		size := int(binary.BigEndian.Uint16(length[:]))
		if size > len(wire) || size < 12 {
			t.Fatalf("invalid RTP record size %d", size)
		}
		if _, err := io.ReadFull(reader, wire[:size]); err != nil {
			t.Fatal(err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(wire[:size]); err != nil {
			t.Fatal(err)
		}
		if packet.Version != 2 || packet.PayloadType != 96 || packet.SSRC != 100000011 || (n > 0 && packet.SequenceNumber != seq+1) {
			t.Fatalf("RTP identity or sequence changed at packet %d", n)
		}
		seq = packet.SequenceNumber
		return packet
	}
	if scenario.liveSoak != nil {
		scenario.liveSoak.collect(t, ctx, ffmpeg, gateway, branch, receiver, readRTP, registrar, cameraAudio, clipFrames)
	}
	const baselineFrames = 14
	collectedFrames := baselineFrames + clipFrames + 24
	var restoredFrames int
	var savedStats, collectedStats streamfilter.ProcessingStatus
	var statAt time.Time
	var peakRSS, peakCPU float64
	var peakLatency int64
	var workload [3]gbVideoWorkload
	var directorEpoch uint64
	var directorExpires time.Time
	action := func(action string) {
		t.Helper()
		if scenario.timedDirector {
			state, err := gateway.DirectScene(DirectorCommand{Source: source, Filter: filter, Scene: rule, ID: "timed", Action: "trigger", Mode: "insert", TTLSeconds: 30})
			if err != nil || len(state.Active) != 1 || state.Active[0].ExpiresAt == nil {
				t.Fatalf("timed insertion did not start: %+v (%v)", state, err)
			}
			directorExpires = *state.Active[0].ExpiresAt
			gateway.mu.Lock()
			directorEpoch = branch.applied.Layers[0].PlaybackEpoch
			gateway.mu.Unlock()
			if directorEpoch == 0 {
				t.Fatal("timed insertion has no media epoch")
			}
			return
		}
		if _, err := gateway.Appearance(AppearanceCommand{Source: source, Filter: filter, Rule: rule, Action: action}); err != nil {
			t.Fatal(err)
		}
	}
	for n := 0; scenario.liveSoak == nil; n++ {
		packet := readRTP(n)
		program.Write(packet.Payload)
		stamp := gbSceneStamp{pts: packet.Timestamp, at: time.Now()}
		if packet.Marker {
			video = append(video, stamp)
			if scenario.liveSequence {
				if stamp.at.Sub(video[0].at) >= 13*time.Second {
					break
				}
				continue
			}
			if len(video) == baselineFrames {
				triggerAt = time.Now()
				action("trigger")
			}
			if scenario.liveEdit {
				if triggerAt.IsZero() {
					continue
				}
				var playing, ended bool
				if scenario.timedDirector {
					playing, ended = branch.processing.VideoProgress(directorEpoch)
				} else {
					appearance, err := gateway.AppearanceStatus(source, filter)
					if err != nil || len(appearance.Appearances) != 1 {
						t.Fatalf("missing appearance after live edit: %+v (%v)", appearance, err)
					}
					current := appearance.Appearances[0]
					playing, ended = current.Output == "running", current.Reason == "playback_ended"
				}
				if insertAt.IsZero() && playing {
					insertAt, insertionPID = stamp.at, branch.processingStatus().PID
				}
				if !insertAt.IsZero() && editAt.IsZero() && stamp.at.Sub(insertAt) >= 1450*time.Millisecond {
					editAt = stamp.at
					updated := cfg.Filters[0]
					if scenario.timedDirector {
						updated.DirectorScenes = append([]config.DirectorScene(nil), updated.DirectorScenes...)
						scene := &updated.DirectorScenes[0]
						scene.Layers = append([]config.FilterLayer(nil), scene.Layers...)
						scene.Layers[1].Width = 64
					} else {
						updated.Layers = append([]config.FilterLayer(nil), updated.Layers...)
						updated.Layers[1].Width = 64
					}
					gateway.mu.Lock()
					err := branch.apply(gateway, gateway.inputs[source], updated)
					gateway.mu.Unlock()
					if err != nil {
						t.Fatal(err)
					}
				}
				if ended {
					restoredFrames++
				}
				if restoredFrames >= 20 {
					break
				}
				continue
			}
			if scenario.path != "" {
				if !triggerAt.IsZero() {
					state, err := gateway.AppearanceStatus(source, filter)
					if err != nil || len(state.Appearances) != 1 {
						t.Fatal("missing appearance state")
					}
					appearance := state.Appearances[0]
					if insertAt.IsZero() && appearance.Output == "running" {
						insertAt = stamp.at
						insertionPID = branch.processingStatus().PID
					}
					if scenario.playback == "loop" && !insertAt.IsZero() && cancelAt.IsZero() && stamp.at.Sub(insertAt) >= 2*clipDuration+1200*time.Millisecond {
						cancelAt = stamp.at
						collectedStats = branch.processingStatus()
						action("cancel")
					}
					if appearance.Reason == "playback_ended" || appearance.Reason == "cancelled" {
						if restoreAt.IsZero() {
							restoreAt = stamp.at
							if scenario.playback == "once" {
								collectedStats = branch.processingStatus()
							}
						}
						restoredFrames++
					}
				}
				if stamp.at.Sub(statAt) >= time.Second {
					statAt = stamp.at
					savedStats = branch.processingStatus()
					if scenario.fps != 0 {
						phase := 0
						if !restoreAt.IsZero() {
							phase = 2
						} else if !insertAt.IsZero() {
							phase = 1
						}
						workload[phase].observe(savedStats, gateway.ResourceStatus())
					}
					if savedStats.Starts == 2 {
						peakLatency = max(peakLatency, savedStats.LatencyMS)
						peakRSS = max(peakRSS, savedStats.RSSMiB)
						if savedStats.CPUPercent != nil {
							peakCPU = max(peakCPU, *savedStats.CPUPercent)
						}
					}
				}
				if restoredFrames >= 28 {
					break
				}
				continue
			}
			if len(video) == baselineFrames+clipFrames/2 {
				encoding := branch.processingStatus()
				if encoding.PID == 0 || encoding.Starts != 2 {
					t.Fatalf("unexpected encoder activity during insertion: %+v", encoding)
				}
				insertionPID = encoding.PID
			}
			if len(video) >= collectedFrames {
				break
			}
		} else if payload := readGBSceneAudio(t, packet.Payload, packet.Timestamp); payload != nil {
			stamp.camera = bytes.Count(payload, []byte{cameraAudio}) == len(payload)
			if scenario.liveEdit && !stamp.camera {
				stamp.tone = gbSceneTone(payload)
			}
			if scenario.audio == "camera" && !stamp.camera {
				t.Fatal("G.711 A-law payload did not pass through the full-screen insertion")
			}
			audio = append(audio, stamp)
		}
	}

	playbacks := gateway.manager.Snapshot().Playbacks
	if len(playbacks) != 1 || playbacks[0].ClosedMS != nil || playbacks[0].ACKMS == nil || camera.plays.Load() != 1 {
		t.Fatal("the insertion did not retain both the original RTSP pull and ACKed GB dialog")
	}
	if scenario.hevcCamera != nil {
		input := gateway.inputs[source].source.Snapshot()
		if input.Video.Codec != string(media.CodecH265) || input.Width != 3840 || input.Height != 2160 || input.Depth != 10 || input.Profile != 2 ||
			input.GOP != uint64(len(scenario.hevcCamera.units)) || input.LostPackets != 0 || input.OversizedAccessUnits != 0 || input.Retries != 0 {
			t.Fatalf("unexpected HEVC input while the GB dialog was active: %+v", input)
		}
		t.Logf("HEVC input from RTSP: %d accepted frames, longest arrival gap %d ms, no loss, oversized units or reconnects", input.VideoFrames, input.MaxInputGapMS)
	}
	wantReason := "playback_ended"
	wantStarts := uint64(2)
	if scenario.playback == "loop" {
		wantReason, wantStarts = "cancelled", 3
	}
	if scenario.liveSequence {
		verifyGBLiveSequenceIdle(t, gateway, branch, rule)
	} else if scenario.timedDirector {
		// Check the reference before requesting status, which could itself
		// refresh the rule. EOF notification must release it independently.
		waitPreviewCondition(t, "timed insertion asset reference release", func() bool { return len(gateway.ActiveAssetFiles()) == 0 })
		state, err := gateway.DirectScene(DirectorCommand{Source: source, Filter: filter, Action: "status"})
		if err != nil || state.Scene != rule || len(state.Active) != 1 || state.Active[0].ExpiresAt == nil || !state.Active[0].ExpiresAt.Equal(directorExpires) {
			t.Fatalf("EOF changed the director lifetime: %+v (%v)", state, err)
		}
	} else {
		state, err := gateway.AppearanceStatus(source, filter)
		if err != nil || len(state.Appearances) != 1 || state.Appearances[0].Reason != wantReason || state.Appearances[0].State == "active" {
			t.Fatalf("appearance did not reach %s: %+v (%v)", wantReason, state.Appearances, err)
		}
	}
	if scenario.liveEdit {
		wantStarts++
	}
	if encoding := branch.processingStatus(); !scenario.liveSequence && (insertionPID == 0 || encoding.Starts != wantStarts || (encoding.PID == insertionPID) != (scenario.playback == "once" && !scenario.liveEdit)) {
		t.Fatalf("unexpected encoder reuse on restore: %+v", encoding)
	}
	sendSIP(request(sip.BYE, 2, tag))
	expectResponse(sip.BYE, 200)
	if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatalf("BYE did not close the RTP connection: %v", err)
	}
	waitPreviewCondition(t, "GB media and camera idle", func() bool {
		in := gateway.inputs[source]
		encoding := branch.processingStatus()
		return camera.sessions.Load() == 0 && !in.source.Fanout.UnitsActive() && !branch.output.Active() &&
			encoding.State == "idle" && encoding.PID == 0 && encoding.InputQueue.QueuedFrames == 0
	})
	if scenario.liveSoak != nil {
		scenario.liveSoak.logResources(t, gateway, branch, "after BYE")
	} else if scenario.liveSequence {
		verifyGBLiveSequence(t, ctx, ffmpeg, program.Bytes(), video, audio, clipFrames)
	} else if scenario.liveEdit {
		verifyGBResumedPictures(t, ctx, ffmpeg, program.Bytes(), video, audio, editAt)
	} else if scenario.path == "" {
		verifyGBScenePictures(t, ctx, ffmpeg, program.Bytes(), video, audio, ackAt, triggerAt, clipFrames)
	} else {
		t.Logf("filter insertion: child peak RSS %.2f MiB, peak CPU %.1f%% of one core, peak sampled picture latency %d ms, skipped %d, input queue %+v",
			peakRSS, peakCPU, peakLatency, collectedStats.SkippedFrames, collectedStats.InputQueue)
		if scenario.fps != 0 {
			verifyGBVideoFormat(t, ctx, ffprobe, program.Bytes(), scenario.width, scenario.height)
			queue := collectedStats.InputQueue
			if queue.Overflows != 0 || queue.ExpiredFrames != 0 || queue.DroppedFrames != 0 {
				t.Errorf("encoder input did not keep up with the 4K camera: %+v", queue)
			}
		}
		verifyGBLocalPictures(t, ctx, ffmpeg, program.Bytes(), video, audio, scenario, clipDuration, ackAt, triggerAt, cancelAt)
		if scenario.fps != 0 {
			for i, name := range [...]string{"camera", "insert", "restored"} {
				t.Logf("%s resources: %s", name, workload[i])
			}
			idle := gateway.ResourceStatus()
			t.Logf("after BYE: camera sessions=%d, child PID=%d, test process RSS=%.2f MiB, heap=%.2f MiB, goroutines=%d, sockets=%d",
				camera.sessions.Load(), branch.processingStatus().PID, idle.RSSMiB, idle.LiveHeapMiB, idle.Goroutines, idle.OpenSockets)
		}
	}
	cancel()
	if registrar != nil {
		registrar.finish(t, scenario.liveSoak.minimumRenewals())
		return
	}
	unregister, ok := readSIP().(*sip.Request)
	if !ok || unregister.Method != sip.REGISTER || unregister.GetHeader("Expires") == nil || unregister.GetHeader("Expires").Value() != "0" {
		t.Fatal("missing camera unregister")
	}
	sendSIP(sip.NewResponseFromRequest(unregister, 200, "OK", nil))
}

func verifyGBVideoFormat(t *testing.T, ctx context.Context, ffprobe string, program []byte, width, height int) {
	t.Helper()
	cmd := exec.CommandContext(ctx, ffprobe, "-v", "error", "-f", "mpeg", "-i", "pipe:0", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height", "-of", "json")
	cmd.Stdin = bytes.NewReader(program)
	var probe struct {
		Streams []struct {
			Codec         string `json:"codec_name"`
			Width, Height int
		}
	}
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe output video inside PS: %v", err)
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Fatalf("parse output video stream: %v", err)
	}
	if len(probe.Streams) != 1 || probe.Streams[0].Codec != "h264" || probe.Streams[0].Width != width || probe.Streams[0].Height != height {
		t.Fatalf("output video format %+v, want H.264 %dx%d", probe.Streams, width, height)
	}
}

type gbSceneStamp struct {
	pts    uint32
	at     time.Time
	camera bool // exact test-pattern G.711 payload
	tone   int
}

func stageGBLocalVideo(t *testing.T, ctx context.Context, root, name, path string) time.Duration {
	t.Helper()
	source, err := os.Open(path)
	if err != nil {
		t.Fatal("cannot open local test video")
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > assetcatalog.MaxVideoBytes {
		t.Fatal("local test video is not a regular file within the asset size limit")
	}
	destination, err := os.OpenFile(filepath.Join(root, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("cannot stage local test video")
	}
	size, copyErr := io.Copy(destination, io.LimitReader(source, info.Size()+1))
	if destination.Close() != nil || copyErr != nil || size != info.Size() {
		t.Fatal("cannot copy local test video")
	}
	catalog, err := assetcatalog.Open(root)
	if err != nil {
		t.Fatal("cannot open test asset directory")
	}
	defer catalog.Close()
	metadata, err := catalog.Probe(ctx, name)
	if err != nil || metadata.VideoDurationSeconds < 1 || metadata.VideoDurationSeconds > 25 || len(metadata.Audio) == 0 {
		t.Fatal("local test video must contain valid video from 1 to 25 seconds and an audio track")
	}
	return time.Duration(metadata.VideoDurationSeconds * float64(time.Second))
}

func verifyGBLocalPictures(t *testing.T, ctx context.Context, ffmpeg string, program []byte, video, audio []gbSceneStamp, scenario gbVideoScene, duration time.Duration, ackAt, triggerAt, cancelAt time.Time) {
	t.Helper()
	const width, height = 160, 90
	const lumaSize = width * height
	const frameSize = lumaSize * 3 / 2
	decoder := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-threads", "2", "-f", "mpeg", "-i", "pipe:0",
		"-map", "0:v:0", "-filter_threads", "1", "-vf", "scale=160:90:flags=area", "-vsync", "0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = bytes.NewReader(program)
	pictures, err := decoder.Output()
	if err != nil || len(pictures) != len(video)*frameSize {
		t.Fatalf("PS decoder yielded %d pictures for %d RTP video markers (%v)", len(pictures)/frameSize, len(video), err)
	}
	type span struct {
		frames, changed int
		first, last     time.Time
		gap, ptsGap     time.Duration
	}
	var spans [3]span
	firstClip, firstRestored := -1, -1
	for i, stamp := range video {
		frame := pictures[i*frameSize : (i+1)*frameSize]
		if frame[3*width+3] > 24 {
			t.Fatalf("privacy mask missing from decoded frame %d", i)
		}
		const purple, green = 2*width/2 + 65, 2*width/2 + 75
		const chromaU, chromaV = lumaSize, lumaSize + lumaSize/4
		camera := frame[chromaU+purple] > 185 && frame[chromaV+purple] > 185 && frame[chromaU+green] < 85 && frame[chromaV+green] < 85
		phase := 0
		if !camera {
			phase = 1
			if firstRestored >= 0 {
				t.Fatalf("clip or unexpected image appeared after restore at frame %d", i)
			}
			if firstClip < 0 {
				firstClip = i
			}
		} else if firstClip >= 0 {
			phase = 2
			if firstRestored < 0 {
				firstRestored = i
			}
		}
		current := &spans[phase]
		if current.frames == 0 {
			current.first = stamp.at
		} else {
			current.gap = max(current.gap, stamp.at.Sub(current.last))
			current.ptsGap = max(current.ptsGap, gbSceneDuration(int32(stamp.pts-video[i-1].pts)))
			if !bytes.Equal(frame, pictures[(i-1)*frameSize:i*frameSize]) {
				current.changed++
			}
		}
		if i > 0 && int32(stamp.pts-video[i-1].pts) <= 0 {
			t.Fatalf("video RTP timestamp regressed at frame %d", i)
		}
		current.frames++
		current.last = stamp.at
	}
	if firstClip < 10 || firstRestored < firstClip || spans[2].frames < 10 {
		t.Fatalf("missing camera/insert/restore sequence at frames %d, %d of %d", firstClip, firstRestored, len(video))
	}
	restoreGap := video[firstRestored].at.Sub(video[firstRestored-1].at)
	restorePTS := gbSceneDuration(int32(video[firstRestored].pts - video[firstRestored-1].pts))
	target := scenario.fps
	if target == 0 {
		target = 25
	}
	// This source runs at 25 fps. The 8 fps selection can have a 160 ms
	// interval. Allow two quantized intervals at the EOF boundary.
	frameInterval := time.Duration((25+target-1)/target) * 40 * time.Millisecond
	restoreBudget := max(250*time.Millisecond, 2*frameInterval)
	for i, label := range []string{"camera", "clip", "restored"} {
		phase := spans[i]
		fps := float64(phase.frames-1) / phase.last.Sub(phase.first).Seconds()
		t.Logf("%s: %d decoded frames, %d changes, %.2f fps, max arrival gap %s, max PTS gap %s", label, phase.frames, phase.changed, fps, phase.gap, phase.ptsGap)
		if fps < float64(target)*0.8 || phase.changed < (phase.frames-1)*3/4 || phase.gap > 300*time.Millisecond {
			t.Errorf("%s delivery fell below the local %d fps workload budget", label, target)
		}
	}
	clipClock := gbSceneDuration(int32(video[firstRestored].pts - video[firstClip].pts))
	if scenario.playback == "once" && (clipClock < duration-80*time.Millisecond || clipClock > duration+180*time.Millisecond) || scenario.playback == "loop" && (clipClock < 2*duration || cancelAt.IsZero()) {
		t.Errorf("clip presentation interval %s does not match %s duration %s", clipClock, scenario.playback, duration)
	}
	if scenario.playback == "once" && (restoreGap > restoreBudget || scenario.fps != 0 && restorePTS > frameInterval) || scenario.playback == "loop" && video[firstRestored].at.Sub(cancelAt) > 2500*time.Millisecond {
		t.Errorf("camera restoration exceeded the local transition budget: arrival %s (budget %s), PTS %s", restoreGap, restoreBudget, restorePTS)
	}
	var inClip, changedAudio, restoredCamera int
	var audioGap, skew time.Duration
	for i, stamp := range audio {
		if i > 0 && int32(stamp.pts-audio[i-1].pts) <= 0 {
			t.Fatalf("audio RTP timestamp regressed at packet %d", i)
		}
		if int32(stamp.pts-video[firstRestored].pts) >= 0 {
			if stamp.camera {
				restoredCamera++
			}
			continue
		}
		if int32(stamp.pts-video[firstClip].pts) < 0 {
			continue
		}
		inClip++
		if !stamp.camera {
			changedAudio++
		}
		if inClip > 1 {
			audioGap = max(audioGap, gbSceneDuration(int32(stamp.pts-audio[i-1].pts)))
		}
	}
	for i, j := firstClip+2, 0; i < firstRestored-2 && j+1 < len(audio); i++ {
		for j+1 < len(audio) && int32(audio[j+1].pts-video[i].pts) < 0 {
			j++
		}
		distance := gbSceneAbs(int32(audio[j].pts - video[i].pts))
		if j+1 < len(audio) {
			distance = min(distance, gbSceneAbs(int32(audio[j+1].pts-video[i].pts)))
		}
		skew = max(skew, gbSceneDuration(distance))
	}
	if changedAudio < inClip/2 || inClip < int(clipClock.Seconds()*40) || restoredCamera < 14 || audioGap > 100*time.Millisecond || skew > 100*time.Millisecond {
		t.Errorf("clip and restored camera audio did not sustain playback: clip %d packets, different from camera %d, camera after restore %d, clip max gap %s, A/V skew %s", inClip, changedAudio, restoredCamera, audioGap, skew)
	}
	t.Logf("one TCP dialog, one RTSP PLAY, ACK to picture %s, clip starts in %s, restore gap %s (PTS %s), clip timeline %s, packets distinct from camera %d/%d, restored camera packets %d, clip max audio PTS gap %s, nearest A/V RTP skew %s",
		video[0].at.Sub(ackAt), video[firstClip].at.Sub(triggerAt), restoreGap, restorePTS, clipClock, changedAudio, inClip, restoredCamera, audioGap, skew)
	if scenario.playback == "loop" {
		t.Logf("manual cancel to first restored camera picture: %s", video[firstRestored].at.Sub(cancelAt))
	}
}

func readGBSceneAudio(t *testing.T, payload []byte, timestamp uint32) []byte {
	t.Helper()
	if !bytes.HasPrefix(payload, []byte{0, 0, 1, 0xba}) {
		return nil // an RTP continuation, without a PS pack header
	}
	var pack mpeg2.PSPackHeader
	if err := pack.Decode(codec.NewBitStream(payload)); err != nil {
		t.Fatal(err)
	}
	for offset := 14 + int(pack.Pack_stuffing_length); offset+6 <= len(payload); {
		packet := payload[offset:]
		size := 6 + int(binary.BigEndian.Uint16(packet[4:6]))
		if packet[3] == 0xe0 || size > len(packet) {
			return nil // video PES can span multiple RTP packets
		}
		if packet[3] == 0xc0 {
			var audio mpeg2.PesPacket
			if err := audio.Decode(codec.NewBitStream(packet[:size])); err != nil {
				t.Fatal(err)
			}
			if len(audio.Pes_payload) != 160 {
				t.Fatal("unexpected G.711 A-law packet length")
			}
			if offset := int32(uint32(audio.Pts) - timestamp); offset < 3510 || offset > 3600 || audio.Dts != audio.Pts {
				t.Fatalf("G.711 PES/RTP timing diverged, delta %d ticks", offset)
			}
			return audio.Pes_payload
		}
		offset += size
	}
	return nil
}

func verifyGBScenePictures(t *testing.T, ctx context.Context, ffmpeg string, program []byte, video, audio []gbSceneStamp, ackAt, triggerAt time.Time, wantClip int) {
	t.Helper()
	const width, height = 320, 180
	const frameSize = width * height * 3 / 2
	pictures := decodeGBScenePictures(t, ctx, ffmpeg, program, len(video), frameSize)
	firstClip, firstRestored := -1, -1
	changed := [3]int{}
	var gaps [3]time.Duration
	var previous byte
	for i, stamp := range video {
		frame := pictures[i*frameSize : (i+1)*frameSize]
		if frame[8*width+8] > 24 {
			t.Fatalf("privacy mask missing from decoded frame %d", i)
		}
		luma := frame[90*width+160]
		inClip := luma >= 130
		if inClip && firstRestored >= 0 {
			t.Fatalf("insertion restarted after natural EOF at decoded frame %d", i)
		}
		if inClip && firstClip < 0 {
			firstClip = i
		} else if !inClip && firstClip >= 0 && firstRestored < 0 {
			firstRestored = i
		}
		if i == 0 {
			previous = luma
			continue
		}
		step := int32(stamp.pts - video[i-1].pts)
		if inClip {
			want := 155 + 2*(i-firstClip)
			if diff := int(luma) - want; diff < -4 || diff > 4 || i > firstClip && int(luma)+1 < int(previous) {
				t.Fatalf("inserted frame %d is out of order: Y=%d previous=%d want=%d", i-firstClip, luma, previous, want)
			}
		}
		if step <= 0 {
			t.Fatalf("video RTP time regressed at decoded frame %d (%d ticks)", i, step)
		}
		if i != firstClip && i != firstRestored {
			phase := 0
			if inClip {
				phase = 1
			} else if firstRestored >= 0 {
				phase = 2
			}
			if luma != previous {
				changed[phase]++
			}
			gaps[phase] = max(gaps[phase], stamp.at.Sub(video[i-1].at))
			if step > 10800 {
				t.Errorf("video RTP clock skipped %d ticks in phase %d, frame %d", step, phase, i)
			}
		}
		previous = luma
	}
	if firstClip < 12 || firstRestored-firstClip != wantClip || len(video)-firstRestored < 10 {
		t.Fatalf("unexpected camera / insertion / restore frames: starts %d, %d; total %d, expected %d insertion frames", firstClip, firstRestored, len(video), wantClip)
	}
	startGap := video[firstClip].at.Sub(triggerAt)
	restoreGap := video[firstRestored].at.Sub(video[firstRestored-1].at)
	if startGap <= 0 || startGap > 2*time.Second || restoreGap > 300*time.Millisecond {
		t.Fatalf("unexpected clip start or restore: %s, %s", startGap, restoreGap)
	}
	for phase, gap := range gaps {
		if gap > 300*time.Millisecond || changed[phase] < 8 {
			t.Errorf("phase %d did not stay fluid: longest frame gap %s, decoded changes %d", phase, gap, changed[phase])
		}
	}
	var audioGap, postStartAudioGap, postStartAudioWall time.Duration
	for i := 1; i < len(audio); i++ {
		delta := int32(audio[i].pts - audio[i-1].pts)
		if delta <= 0 {
			t.Fatalf("G.711 RTP clock regressed near packet %d", i)
		}
		audioGap = max(audioGap, gbSceneDuration(delta))
		if int32(audio[i-1].pts-video[firstClip].pts) >= 0 {
			postStartAudioGap = max(postStartAudioGap, gbSceneDuration(delta))
			postStartAudioWall = max(postStartAudioWall, audio[i].at.Sub(audio[i-1].at))
		}
	}
	if postStartAudioGap > 60*time.Millisecond || postStartAudioWall > 300*time.Millisecond {
		t.Fatalf("G.711 stalled during insertion or restoration: RTP %s, arrival %s", postStartAudioGap, postStartAudioWall)
	}
	if len(audio) < len(video) || audioGap > 2*time.Second {
		t.Fatalf("G.711 did not continue across the insertion: %d packets, max RTP gap %s", len(audio), audioGap)
	}
	var skew time.Duration
	for i, j := 1, 0; i < len(video)-1; i++ {
		if i == firstClip || i == firstRestored {
			continue // transitions have separate gap measurements
		}
		for j+1 < len(audio) && int32(audio[j+1].pts-video[i].pts) <= 0 {
			j++
		}
		distance := gbSceneAbs(int32(audio[j].pts - video[i].pts))
		if j+1 < len(audio) {
			distance = min(distance, gbSceneAbs(int32(audio[j+1].pts-video[i].pts)))
		}
		skew = max(skew, gbSceneDuration(distance))
	}
	if skew > 120*time.Millisecond {
		t.Fatalf("G.711/video RTP clocks diverged in continuous playback by %s", skew)
	}
	t.Logf("one TCP dialog, one RTSP PLAY, %d decoded camera / %d clip / %d restored frames, changed frames %v, per-phase gaps %v, ACK to first picture %s, clip starts in %s, restore gap %s, G.711 packets %d, largest G.711 RTP gap %s, nearest A/V RTP skew %s",
		firstClip, firstRestored-firstClip, len(video)-firstRestored, changed, gaps, video[0].at.Sub(ackAt), startGap, restoreGap, len(audio), audioGap, skew)
	t.Logf("after clip start including EOF: max G.711 RTP gap %s, arrival gap %s", postStartAudioGap, postStartAudioWall)
}

func gbSceneDuration(ticks int32) time.Duration { return time.Duration(ticks) * time.Second / 90000 }

func gbSceneTone(payload []byte) int {
	var pcm g711.Alaw
	pcm.Unmarshal(payload)
	strength := func(hz float64) float64 {
		var cosine, sine float64
		for i := range len(pcm) / 2 {
			sample := float64(int16(binary.BigEndian.Uint16(pcm[2*i:])))
			phase := float64(i) * 2 * math.Pi * hz / 8000
			cosine += sample * math.Cos(phase)
			sine += sample * math.Sin(phase)
		}
		return math.Hypot(cosine, sine) / float64(len(pcm)/2)
	}
	early, late := strength(400), strength(1000)
	switch {
	case early > 1000 && early > late*2:
		return 400
	case late > 1000 && late > early*2:
		return 1000
	default:
		return 0
	}
}

func verifyGBResumedPictures(t *testing.T, ctx context.Context, ffmpeg string, program []byte, video, audio []gbSceneStamp, editAt time.Time) {
	t.Helper()
	const width, height = 320, 180
	const frameSize = width * height * 3 / 2
	decoder := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0", "-map", "0:v:0",
		"-vsync", "0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	decoder.Stdin = bytes.NewReader(program)
	pictures, err := decoder.Output()
	if err != nil || len(pictures) != len(video)*frameSize {
		t.Fatalf("decode GB output after edit: %d pictures for %d markers (%v)", len(pictures)/frameSize, len(video), err)
	}
	first, resumed, restored := -1, -1, -1
	for i, stamp := range video {
		if i > 0 && int32(stamp.pts-video[i-1].pts) <= 0 {
			t.Fatalf("video went backward at picture %d", i)
		}
		pixels := pictures[i*frameSize : (i+1)*frameSize]
		if pixels[8*width+8] > 24 {
			t.Fatalf("privacy mask missing at picture %d", i)
		}
		if pixels[8*width+46] < 25 && resumed < 0 {
			resumed = i
		}
		if resumed >= 0 && pixels[8*width+46] > 24 {
			t.Fatalf("expanded mask regressed at picture %d", i)
		}
		luma := int(pixels[90*width+160])
		if luma < 125 {
			if first >= 0 && restored < 0 {
				restored = i
			}
			continue
		}
		if restored >= 0 {
			t.Fatalf("insertion restarted after EOF at picture %d", i)
		}
		if first < 0 {
			first = i
		}
		elapsed := int32(stamp.pts - video[first].pts)
		want := 135 + int(elapsed/3600)
		if diff := luma - want; diff < -4 || diff > 4 {
			t.Fatalf("insert picture %d at %s: luma=%d expected %d", i, gbSceneDuration(elapsed), luma, want)
		}
	}
	if first < 12 || resumed <= first || restored-resumed < 12 || len(video)-restored < 12 {
		t.Fatalf("camera / insert / edited / restored positions %d/%d/%d of %d", first, resumed, restored, len(video))
	}
	clipElapsed := gbSceneDuration(int32(video[restored].pts - video[first].pts))
	if clipElapsed < 3760*time.Millisecond || clipElapsed > 3880*time.Millisecond {
		t.Fatalf("original clip EOF moved to %s after editing", clipElapsed)
	}
	var early, late, restoredAudio int
	var skew time.Duration
	for i, packet := range audio {
		if i > 0 && int32(packet.pts-audio[i-1].pts) <= 0 {
			t.Fatalf("audio went backward at packet %d", i)
		}
		delta := gbSceneDuration(int32(packet.pts - video[resumed].pts))
		switch {
		case packet.tone == 400 && delta < 0:
			early++
		case packet.tone == 400 && delta >= 0:
			t.Fatalf("early soundtrack replayed after edit at %s", delta)
		case packet.tone == 1000 && delta >= 0:
			if late == 0 {
				skew = delta
			}
			late++
		case packet.camera && int32(packet.pts-video[restored].pts) >= 0:
			restoredAudio++
		}
	}
	if early < 20 || late < 20 || restoredAudio < 20 || skew > 100*time.Millisecond {
		t.Fatalf("audio early=%d resumed=%d restored=%d first resumed skew=%s", early, late, restoredAudio, skew)
	}
	gap := video[resumed].at.Sub(video[resumed-1].at)
	restoreGap := video[restored].at.Sub(video[restored-1].at)
	if gap > 1800*time.Millisecond || restoreGap > 250*time.Millisecond {
		t.Fatalf("video stopped for %s after edit or %s at EOF", gap, restoreGap)
	}
	t.Logf("one TCP dialog and camera PLAY: insertion resumed at %s, edit to masked picture %s, largest edit gap %s, natural EOF %s (gap %s), resumed tone skew %s, %d/%d/%d early/resumed/restored G.711 packets",
		gbSceneDuration(int32(video[resumed].pts-video[first].pts)), video[resumed].at.Sub(editAt), gap, clipElapsed, restoreGap, skew, early, late, restoredAudio)
}

func gbSceneAbs(delta int32) int32 {
	if delta < 0 {
		return -delta
	}
	return delta
}

type gbSceneCamera struct {
	stream   *gortsplib.ServerStream
	first    chan struct{}
	plays    atomic.Int32
	sessions atomic.Int32
}

func (c *gbSceneCamera) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *gbSceneCamera) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *gbSceneCamera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	if c.plays.Add(1) == 1 {
		close(c.first)
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *gbSceneCamera) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx)   { c.sessions.Add(1) }
func (c *gbSceneCamera) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) { c.sessions.Add(-1) }

func startGBSceneCamera(t *testing.T, ctx context.Context, sample []byte, cameraAudio byte, gop int) (string, *gbSceneCamera) {
	t.Helper()
	videoFormat := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	var units []h264.AnnexB
	for len(sample) > 0 {
		end := bytes.Index(sample[4:], []byte{0, 0, 0, 1, 9})
		if end < 0 {
			end = len(sample)
		} else {
			end += 4
		}
		var au h264.AnnexB
		if err := au.Unmarshal(sample[:end]); err != nil {
			t.Fatal(err)
		}
		for _, nal := range au {
			switch nal[0] & 31 {
			case 7:
				videoFormat.SPS = nal
			case 8:
				videoFormat.PPS = nal
			}
		}
		units = append(units, au[1:])
		sample = sample[end:]
	}
	if len(units) != gop || len(videoFormat.SPS) == 0 || len(videoFormat.PPS) == 0 {
		t.Fatal("bad H.264 camera fixture")
	}
	encoder, err := videoFormat.CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	return serveGBSceneCamera(t, ctx, videoFormat, cameraAudio, func(frame uint32) ([]*rtp.Packet, uint32, error) {
		packets, err := encoder.Encode(units[frame%uint32(len(units))])
		return packets, 180000 + 3600*frame, err
	})
}

func serveGBSceneCamera(t *testing.T, ctx context.Context, videoFormat format.Format, cameraAudio byte, encode func(uint32) ([]*rtp.Packet, uint32, error)) (string, *gbSceneCamera) {
	t.Helper()
	camera := &gbSceneCamera{first: make(chan struct{})}
	server := &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: camera}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{videoFormat}}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}}}
	camera.stream = &gortsplib.ServerStream{Server: server, Desc: &description.Session{Medias: []*description.Media{video, audio}}}
	if err := camera.stream.Initialize(); err != nil {
		server.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(func() {
		cancel()
		<-done
		camera.stream.Close()
		server.Close()
	})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			return
		case <-camera.first:
		}
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		alaw := bytes.Repeat([]byte{cameraAudio}, 160)
		for tick := uint32(0); ; tick++ {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if tick%2 == 0 {
				packets, pts, err := encode(tick / 2)
				if err != nil {
					t.Errorf("encode synthetic camera RTP: %v", err)
					return
				}
				for _, packet := range packets {
					packet.Timestamp = pts
					if err := camera.stream.WritePacketRTP(video, packet); err != nil {
						return
					}
				}
			}
			packet := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SSRC: 42, SequenceNumber: uint16(tick), Timestamp: 16000 + 160*tick}, Payload: alaw}
			if err := camera.stream.WritePacketRTP(audio, packet); err != nil {
				return
			}
		}
	}()
	return "rtsp://" + server.NetListener().Addr().String() + "/camera", camera
}
