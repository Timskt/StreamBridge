//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestEncoderArguments(t *testing.T) {
	t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", "")
	info := videoInfo{codec: media.CodecH265, width: 3840, height: 2160, fps: 25}
	for _, tc := range []struct {
		encoder, format string
		options         []string
	}{
		{"", "yuv420p", []string{"-c:v libx264", "-tune zerolatency", "-forced-idr 1"}},
		{"libx264", "yuv420p", []string{"-preset ultrafast", "-forced-idr 1"}},
		{"h264_nvenc", "yuv420p", []string{"-hwaccel cuda", "-delay 0", "-zerolatency 1", "-forced-idr 1"}},
		{"h264_vaapi", "nv12,hwupload", []string{"-vaapi_device /dev/dri/renderD128", "-idr_interval 0"}},
		{"h264_v4l2m2m", "yuv420p", []string{"-num_output_buffers 6", "-num_capture_buffers 4", "-g 20", "-bsf:v extract_extradata,h264_metadata=tick_rate=20/1"}},
		{"h264_videotoolbox", "nv12", []string{"-realtime 1", "-allow_sw 0"}},
		{"h264_qsv", "nv12", []string{"-preset veryfast", "-async_depth 1", "-look_ahead 0", "-forced_idr 1"}},
		{"h264_rkmpp", "nv12", []string{"-g 20", "-bsf:v extract_extradata,h264_metadata=tick_rate=20/1"}},
	} {
		t.Run(tc.encoder, func(t *testing.T) {
			spec := config.Filter{ID: "browser", Encoder: tc.encoder, FPS: 10, Width: 640, Height: 360, BitrateKbps: 500,
				Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 64}}}
			if err := config.ValidateFilter(spec); err != nil {
				t.Fatal(err)
			}
			chain, err := graph(spec, info, "")
			if err != nil || !strings.Contains(chain, "drawbox=") || !strings.HasSuffix(chain, ",scale=640:360:flags=fast_bilinear,setsar=1,format="+tc.format+"[out]") {
				t.Fatalf("unexpected processing order: %q (%v)", chain, err)
			}
			args, err := arguments(spec, info, chain)
			if err != nil {
				t.Fatal(err)
			}
			line := strings.Join(args, " ")
			if tc.encoder != "" && !strings.Contains(line, "-c:v "+tc.encoder+" ") {
				t.Fatal("encoder changed")
			}
			if strings.HasPrefix(tc.encoder, "h264_") && (slices.Contains(args, "libx264") || slices.Contains(args, "-forced-idr") && tc.encoder != "h264_nvenc") {
				t.Fatal("incompatible encoder options")
			}
			for _, want := range append(tc.options, "-c:v hevc", "-map [out]", "-b:v 500k", "-bf 0", "-enc_time_base 1:1000", "-flush_packets 1") {
				if !strings.Contains(line, want) {
					t.Errorf("missing %q in %s", want, line)
				}
			}
		})
	}
	if _, err := arguments(config.Filter{Encoder: "invalid"}, info, ""); err == nil {
		t.Fatal("unknown encoder accepted")
	}
}

func TestVAAPIDevice(t *testing.T) {
	spec := config.Filter{ID: "va", Encoder: "h264_vaapi"}
	t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", "/dev/dri/renderD129")
	args, err := arguments(spec, videoInfo{}, "graph")
	if err != nil || !strings.Contains(strings.Join(args, " "), "-vaapi_device /dev/dri/renderD129 ") {
		t.Fatalf("missing configured VAAPI device: %v", err)
	}
	for _, path := range []string{"/dev/dri/renderD", "/dev/dri/card0", "/dev/dri/renderD128/../../secret", "host:0", "renderD128", "/dev/dri/renderD1 -i secret"} {
		t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", path)
		if _, err := arguments(spec, videoInfo{}, "graph"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("invalid device diagnosis: %v", err)
		}
	}
	if _, err := arguments(config.Filter{}, videoInfo{}, "graph"); err != nil {
		t.Fatalf("unrelated device setting blocked software encoding: %v", err)
	}
}

func TestVAAPIQuantizer(t *testing.T) {
	t.Setenv("STREAMBRIDGE_VAAPI_DEVICE", "")
	spec := config.Filter{ID: "va", Encoder: "h264_vaapi", VAAPIQP: 23}
	if err := config.ValidateFilter(spec); err != nil {
		t.Fatal(err)
	}
	args, err := arguments(spec, videoInfo{}, "graph")
	if err != nil || !strings.Contains(strings.Join(args, " "), "-rc_mode CQP -qp 23 ") || slices.Contains(args, "-b:v") || slices.Contains(args, "-maxrate") {
		t.Fatalf("incompatible rate controls: %v (%v)", args, err)
	}
	for _, invalid := range []config.Filter{
		{ID: "va", Encoder: "h264_vaapi", VAAPIQP: 23, BitrateKbps: 2000},
		{ID: "va", Encoder: "h264_vaapi", VAAPIQP: -1},
		{ID: "va", Encoder: "h264_vaapi", VAAPIQP: 52},
		{ID: "cpu", VAAPIQP: 23},
	} {
		if config.ValidateFilter(invalid) == nil {
			t.Fatalf("accepted incompatible QP settings: %+v", invalid)
		}
	}
}

func TestInBandParameterSets(t *testing.T) {
	// Simulate a V4L2 driver providing Annex B parameter sets only in IDRs.
	// Exercise FFmpeg's real FLV muxer and bitstream filters using libx264.
	cmd := exec.CommandContext(t.Context(), ffmpeg(t), "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=s=96x64:r=10",
		"-frames:v", "3", "-an", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-bf", "0", "-g", "2",
		"-flags:v", "-global_header", "-x264-params", "repeat-headers=1", "-bsf:v", "extract_extradata,h264_metadata=tick_rate=20/1",
		"-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1")
	data := runCommand(t, cmd)
	count := 0
	err := readVideo(bytes.NewReader(data), func(u media.AccessUnit) error {
		if u.PTS90k != int64(count)*9000 || u.Random != (count%2 == 0) {
			t.Fatalf("unexpected frame %d: timestamp %d IDR %t", count, u.PTS90k, u.Random)
		}
		if u.Random {
			info, err := inspect(u, videoInfo{})
			if err != nil || info.width != 96 || info.height != 64 || info.fps != 10 || u.NALUs[1][0]&31 != 8 {
				t.Fatalf("bad SPS/PPS on picture %d: %+v (%v)", count, info, err)
			}
		}
		count++
		return nil
	})
	if !errors.Is(err, io.EOF) || count != 3 {
		t.Fatalf("got %d pictures: %v", count, err)
	}
	// Discard all valid config tags. Empty sequence headers alone cannot
	// authorize an IDR, even if it still carries in-band parameter sets.
	empty := []byte{9, 0, 0, 5, 0, 0, 0, 0, 0, 0, 0, 0x17, 0, 0, 0, 0, 0, 0, 0, 16}
	first := data[13:]
	for first[12] == 0 {
		length := int(first[1])<<16 | int(first[2])<<8 | int(first[3])
		first = first[15+length:]
	}
	err = readVideo(io.MultiReader(bytes.NewReader(data[:13]), bytes.NewReader(empty), bytes.NewReader(first)), func(media.AccessUnit) error {
		t.Fatal("picture published without valid configuration")
		return nil
	})
	if !errors.Is(err, errFLV) {
		t.Fatalf("missing config: %v", err)
	}
}
