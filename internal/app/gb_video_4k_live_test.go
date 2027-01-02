//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/pion/rtp"

	"streambridge/internal/filter"
	"streambridge/internal/media"
)

// This is a CPU- and timing-sensitive workload. Run it separately from CI
// and other transcoding jobs to compare the two canvas sizes on one machine.
func TestGB4KVideoInsertion(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_GB_4K") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_GB_4K=1 for the 4K camera workload")
	}
	clip := makeGBSyntheticClip(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", "testsrc2=s=3840x2160:r=25",
		"-vf", "drawbox=x=iw*3/4:y=0:w=iw/8:h=ih/8:c=magenta:t=fill,drawbox=x=iw*7/8:y=0:w=iw/8:h=ih/8:c=lime:t=fill",
		"-frames:v", "50", "-an", "-c:v", "libx264", "-threads", "4", "-preset", "veryfast", "-profile:v", "high", "-bf", "0", "-g", "50",
		"-b:v", "15M", "-maxrate", "15M", "-bufsize", "2M", "-x264-params", "aud=1:repeat-headers=1:scenecut=0:nal-hrd=cbr",
		"-f", "h264", "pipe:1")
	sample, err := cmd.Output()
	if err != nil {
		t.Fatalf("generate 4K camera fixture: %v", err)
	}
	mbps := float64(len(sample)) * 8 / 2e6
	if mbps < 14 || mbps > 16 || bytes.Count(sample, []byte{0, 0, 0, 1, 9}) != 50 {
		t.Fatalf("unexpected H.264 camera sample: %.2f Mbps", mbps)
	}
	t.Logf("synthetic camera: H.264 3840x2160/25 fps, GOP 50, %.2f Mbps, G.711 A-law 8 kHz", mbps)
	runGB4KVideoInsertionMatrix(t, gbVideoScene{path: clip, playback: "once", audio: "asset", cameraSample: sample, cameraGOP: 50})
}

func TestGB4KHEVCVideoInsertion(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_GB_4K") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_GB_4K=1 for the 4K camera workload")
	}
	clip := makeGBSyntheticClip(t)
	camera := makeGBHEVCCamera(t)
	runGB4KVideoInsertionMatrix(t, gbVideoScene{path: clip, playback: "once", audio: "asset", hevcCamera: &camera})
}

func runGB4KVideoInsertionMatrix(t *testing.T, scenario gbVideoScene) {
	t.Helper()
	for _, size := range []struct{ width, height int }{{1280, 720}, {1920, 1080}} {
		for _, fps := range []int{8, 25} {
			for _, scale := range []string{"final", "early"} {
				t.Run(fmt.Sprintf("%dp/%dfps/%s", size.height, fps, scale), func(t *testing.T) {
					workload := scenario
					workload.width, workload.height, workload.fps = size.width, size.height, fps
					workload.earlyScale = scale == "early"
					runGBVideoScene(t, workload)
				})
			}
		}
	}
}

const gbHEVCFrameTicks = 90000 / 25

type gbHEVCCameraFixture struct {
	units         []media.AccessUnit
	vps, sps, pps []byte
}

func makeGBHEVCCamera(t *testing.T) gbHEVCCameraFixture {
	t.Helper()
	const pictures = 50
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	path := filepath.Join(t.TempDir(), "camera.ts")
	encode := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", "testsrc2=s=3840x2160:r=25",
		"-vf", "drawbox=x=iw*3/4:y=0:w=iw/8:h=ih/8:c=magenta:t=fill,drawbox=x=iw*7/8:y=0:w=iw/8:h=ih/8:c=lime:t=fill",
		"-frames:v", fmt.Sprint(pictures), "-an", "-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-profile:v", "main10", "-preset", "ultrafast", "-crf", "23",
		"-x265-params", fmt.Sprintf("pools=2:frame-threads=1:log-level=error:aud=1:repeat-headers=1:scenecut=0:keyint=%d:min-keyint=%d:open-gop=0:bframes=2:b-adapt=0:vbv-maxrate=24000:vbv-bufsize=16000", pictures, pictures),
		"-f", "mpegts", path)
	if output, err := encode.CombinedOutput(); err != nil {
		t.Fatalf("encode 4K HEVC camera fixture: %s (%v)", bytes.TrimSpace(output), err)
	}
	probe, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-threads", "2", "-select_streams", "v:0", "-show_frames", "-show_entries", "frame=pict_type", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("probe 4K HEVC camera pictures: %v", err)
	}
	var probeFrames struct {
		Frames []struct {
			PictType string `json:"pict_type"`
		}
	}
	if err := json.Unmarshal(probe, &probeFrames); err != nil || len(probeFrames.Frames) != pictures {
		t.Fatalf("probe decoded %d of %d HEVC pictures (%v)", len(probeFrames.Frames), pictures, err)
	}
	var bFrames int
	for _, frame := range probeFrames.Frames {
		if frame.PictType == "B" {
			bFrames++
		}
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := mpegts.Reader{R: f}
	if err := reader.Initialize(); err != nil {
		t.Fatalf("read HEVC test stream: %v", err)
	}
	tracks := reader.Tracks()
	if len(tracks) != 1 {
		t.Fatalf("HEVC camera fixture has %d tracks", len(tracks))
	}
	if _, ok := tracks[0].Codec.(*mpegts.CodecH265); !ok {
		t.Fatal("camera fixture is not HEVC")
	}
	reader.OnDecodeError(func(err error) { t.Fatal(err) })
	var fixture gbHEVCCameraFixture
	reader.OnDataH265(tracks[0], func(pts, dts int64, nalus [][]byte) error {
		for _, nalu := range nalus {
			switch h265.NALUType(nalu[0] >> 1 & 63) {
			case h265.NALUType_VPS_NUT:
				fixture.vps = nalu
			case h265.NALUType_SPS_NUT:
				fixture.sps = nalu
			case h265.NALUType_PPS_NUT:
				fixture.pps = nalu
			}
		}
		fixture.units = append(fixture.units, media.AccessUnit{NALUs: nalus, PTS90k: pts, DTS90k: dts, Random: h265.IsRandomAccess(nalus)})
		return nil
	})
	for err := reader.Read(); err != io.EOF; err = reader.Read() {
		if err != nil {
			t.Fatal(err)
		}
	}
	var sps h265.SPS
	if len(fixture.units) != pictures || len(fixture.vps) == 0 || len(fixture.pps) == 0 || sps.Unmarshal(fixture.sps) != nil ||
		sps.ProfileTierLevel.GeneralProfileIdc != 2 || sps.BitDepthLumaMinus8 != 2 || sps.BitDepthChromaMinus8 != 2 || sps.Width() != 3840 || sps.Height() != 2160 {
		t.Fatalf("expected %d pictures of Main10 3840x2160 with parameter sets, got %d", pictures, len(fixture.units))
	}
	var seen [pictures]bool
	var backwards, total, largest, peak int
	var sizes [pictures]int
	const window = 5 // 200 ms at 25 fps
	for i, unit := range fixture.units {
		if unit.Random != (i == 0) || i > 0 && unit.DTS90k-fixture.units[i-1].DTS90k != gbHEVCFrameTicks {
			t.Fatalf("invalid decode order or closed GOP at HEVC unit %d", i)
		}
		delta := unit.PTS90k - fixture.units[0].PTS90k
		frame := delta / gbHEVCFrameTicks
		if delta%gbHEVCFrameTicks != 0 || frame < 0 || frame >= pictures || seen[frame] {
			t.Fatalf("invalid display time at HEVC unit %d (%d relative ticks)", i, delta)
		}
		seen[frame] = true
		if i > 0 && unit.PTS90k < fixture.units[i-1].PTS90k {
			backwards++
		}
		for _, nalu := range unit.NALUs {
			sizes[i] += 4 + len(nalu)
		}
		total += sizes[i]
		largest = max(largest, sizes[i])
		if i >= window-1 {
			var chunk int
			for _, size := range sizes[i+1-window : i+1] {
				chunk += size
			}
			peak = max(peak, chunk)
		}
	}
	averageMbps, peakMbps := float64(total)*8/2e6, float64(peak)*8/0.2e6
	if bFrames == 0 || backwards == 0 || averageMbps < 20 || peakMbps < 1.15*averageMbps || largest > 8<<20 {
		t.Fatalf("invalid HEVC VBR fixture: %d B pictures, %d reordered PTS, %.2f/%.2f Mbps average/200 ms peak, %d-byte AU", bFrames, backwards, averageMbps, peakMbps, largest)
	}
	t.Logf("synthetic camera: HEVC Main10 3840x2160/25 fps, GOP %d, %d B pictures, %d reordered PTS, %.2f Mbps average / %.2f Mbps peak over 200 ms, max AU %.1f KiB, G.711 A-law 8 kHz", pictures, bFrames, backwards, averageMbps, peakMbps, float64(largest)/1024)
	return fixture
}

func (f *gbHEVCCameraFixture) start(t *testing.T, ctx context.Context, cameraAudio byte) (string, *gbSceneCamera) {
	t.Helper()
	video := &format.H265{PayloadTyp: 96, VPS: f.vps, SPS: f.sps, PPS: f.pps}
	encoder, err := video.CreateEncoder()
	if err != nil {
		t.Fatal(err)
	}
	return serveGBSceneCamera(t, ctx, video, cameraAudio, func(frame uint32) ([]*rtp.Packet, uint32, error) {
		gop := uint32(len(f.units))
		unit := f.units[frame%gop]
		// Send the closed GOP in DTS order. RTP carries the real display
		// timestamp, including backward steps on the wire from B pictures.
		cycle := frame / gop
		pts := 180000 + cycle*gop*gbHEVCFrameTicks + uint32(unit.PTS90k-f.units[0].PTS90k)
		packets, err := encoder.Encode(unit.NALUs)
		return packets, pts, err
	})
}

type gbVideoWorkload struct {
	peakRSS, peakCPU, totalCPU float64
	testPeakRSS, testPeakCPU   float64
	latencyMS                  int64
	startup                    filter.StartupStatus
	samples, cpuSamples        int
}

func (w *gbVideoWorkload) observe(child filter.ProcessingStatus, process ResourceStatus) {
	w.samples++
	w.peakRSS = max(w.peakRSS, child.RSSMiB)
	w.latencyMS = max(w.latencyMS, child.LatencyMS)
	if child.Startup != nil && child.Startup.TotalMS != nil {
		w.startup = *child.Startup
	}
	if child.CPUPercent != nil {
		w.cpuSamples++
		w.totalCPU += *child.CPUPercent
		w.peakCPU = max(w.peakCPU, *child.CPUPercent)
	}
	w.testPeakRSS = max(w.testPeakRSS, process.RSSMiB)
	if process.CPUPercent != nil {
		w.testPeakCPU = max(w.testPeakCPU, *process.CPUPercent)
	}
}

func (w gbVideoWorkload) String() string {
	cpu := "unavailable"
	if w.cpuSamples != 0 {
		cpu = fmt.Sprintf("%.1f%% avg / %.1f%% peak (%d samples)", w.totalCPU/float64(w.cpuSamples), w.peakCPU, w.cpuSamples)
	}
	startup := "startup pending"
	if w.startup.TotalMS != nil && w.startup.KeyframeMS != nil && w.startup.LaunchMS != nil && w.startup.OutputMS != nil {
		startup = fmt.Sprintf("startup %d ms (IDR %d, launch %d, first encoded %d)", *w.startup.TotalMS, *w.startup.KeyframeMS, *w.startup.LaunchMS, *w.startup.OutputMS)
	}
	return fmt.Sprintf("samples %d, FFmpeg CPU %s, RSS peak %.2f MiB, sampled latency peak %d ms, %s, test process peak CPU %.1f%% RSS %.2f MiB",
		w.samples, cpu, w.peakRSS, w.latencyMS, startup, w.testPeakCPU, w.testPeakRSS)
}
