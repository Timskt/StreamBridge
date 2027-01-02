//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// Use a deterministic pointwise transform to verify data flow through the
// native model backend without requiring trained weights or a download.
func nativeBiasModel(channels int) []byte {
	model := []byte("FFMPEGDNNNATIVE")
	write := func(values ...int32) {
		for _, value := range values {
			model = binary.LittleEndian.AppendUint32(model, uint32(value))
		}
	}
	write(1, 0)                                               // format version
	write(1, 1, 1, 3, int32(channels), int32(channels), 1, 1) // CONV2D, dilation, padding, activation, channels, kernel, bias
	for i := range channels {
		for j := range channels {
			var value float32
			if i == j {
				value = 1
			}
			write(int32(math.Float32bits(value)))
		}
	}
	for range channels {
		write(int32(math.Float32bits(0.1)))
	}
	write(0, 1) // input and output operand indices
	for i, name := range []byte{'x', 'y'} {
		write(int32(i), 2)
		model = append(model, name, 0)
		write(int32(i+1), 1, 1, -1, -1, int32(channels)) // operand role, type FLOAT, NHWC shape
	}
	write(1, 2) // number of layers and operands
	return model
}

func TestEnhancementNativeModelsDecodedOutput(t *testing.T) {
	path := ffmpeg(t)
	const width, height, count = 192, 128, 14
	const size = width * height * 3 / 2
	models := t.TempDir()
	t.Setenv("STREAMBRIDGE_MODELS", models)
	scratch := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, scratch)
	}
	for _, item := range []struct {
		name, filter string
		channels     int
		codec        media.Codec
	}{{"lowlight", "dnn_processing", 3, media.CodecH264}, {"sr2x", "sr", 1, media.CodecH265}} {
		t.Run(item.name, func(t *testing.T) {
			help, err := exec.CommandContext(t.Context(), path, "-hide_banner", "-h", "filter="+item.filter).CombinedOutput()
			if err != nil || !bytes.Contains(help, []byte("native backend")) {
				t.Skipf("FFmpeg lacks the native %s backend", item.filter)
			}
			if err := os.WriteFile(filepath.Join(models, item.name+".model"), nativeBiasModel(item.channels), 0600); err != nil {
				t.Fatal(err)
			}
			spec := config.Filter{ID: "native", Enhancement: &config.Enhancement{Mode: "manual", SampleSeconds: 1}}
			input := sample(t, item.codec, "192x128", count, 2, 10)
			control, _ := renderEnhanced(t, spec, input, -1, nil)
			spec.Enhancement.Model = item.name
			if err := Check(spec); err != nil {
				t.Fatalf("64×64 preflight failed: %v", err)
			}
			out, stats := renderEnhanced(t, spec, input, -1, nil)
			if len(out) != count || len(control) != count || stats.Samples != 2 {
				t.Fatalf("unexpected frame or sample count: %d output, %d control, %d samples", len(out), len(control), stats.Samples)
			}
			base, adjusted := decodePictures(t, control, width, height), decodePictures(t, out, width, height)
			minDelta, maxDelta := 255., 0.
			for i, frame := range out {
				picture := adjusted[i*size : (i+1)*size]
				if frame.PTS90k != int64(i)*9000 || frame.DTS90k != frame.PTS90k || i > 0 && bytes.Equal(adjusted[(i-1)*size:i*size], picture) {
					t.Fatalf("timing or motion failed at output frame %d", i)
				}
				var total int
				for j, y := range picture[:width*height] {
					total += int(y) - int(base[i*size+j])
				}
				delta := float64(total) / (width * height)
				minDelta, maxDelta = min(minDelta, delta), max(maxDelta, delta)
				if delta < 12 || delta > 32 {
					t.Fatalf("unexpected luminance change at frame %d: %.1f", i, delta)
				}
			}
			t.Logf("decoded %d moving frames, ΔY %.2f–%.2f, PTS/DTS step 100 ms", len(out), minDelta, maxDelta)
			spec.Layers = []config.FilterLayer{{Type: "mask", Width: 24, Height: 24}}
			if err := Check(spec); err == nil {
				t.Fatal("accepted model with an output privacy mask")
			}
			if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
				t.Fatalf("private model files were not released: %d entries, %v", len(files), err)
			}
		})
	}
}
