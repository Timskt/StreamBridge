package assets

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writePNG(t *testing.T, path string, width, height int) {
	t.Helper()
	data := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			data.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 127, A: 255})
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, data); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenListAndImageValidation(t *testing.T) {
	if !Enabled {
		if _, err := Open(t.TempDir()); !errors.Is(err, ErrDisabled) {
			t.Fatalf("lite catalog returned %v", err)
		}
		return
	}
	directory := t.TempDir()
	writePNG(t, filepath.Join(directory, "logo.png"), 12, 9)
	if err := os.WriteFile(filepath.Join(directory, "broken.jpg"), []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "large.png"), bytes.Repeat([]byte{1}, MaxImageBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	writePNG(t, filepath.Join(directory, "huge.png"), MaxDimension+1, 1)
	if err := os.WriteFile(filepath.Join(directory, "notes.txt"), []byte("not listed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "status.txt"), []byte("温度 21.4°C"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "empty.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "telemetry.json"), []byte(`{"temperature":21.4}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "invalid.json"), []byte(`[1,2,3]`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "font.ttf"), []byte("catalog checks font size only"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "large.txt"), bytes.Repeat([]byte{0x61}, MaxTextBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directory, "folder.png"), 0700); err != nil {
		t.Fatal(err)
	}
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	inventory, err := catalog.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Items) != 11 {
		t.Fatalf("got %d media entries, want 11: %#v", len(inventory.Items), inventory.Items)
	}
	items := make(map[string]Metadata)
	for _, item := range inventory.Items {
		items[item.File] = item
	}
	logo := items["logo.png"]
	if !logo.Validated || logo.Width != 12 || logo.Height != 9 || logo.MediaType != "image/png" {
		t.Fatalf("invalid image metadata: %#v", logo)
	}
	if items["broken.jpg"].Validated || items["broken.jpg"].Issue != "image_format" {
		t.Fatalf("bad image was accepted: %#v", items["broken.jpg"])
	}
	if items["large.png"].Validated || items["large.png"].Issue != "file_size" {
		t.Fatalf("oversized image was accepted: %#v", items["large.png"])
	}
	if items["huge.png"].Validated || items["huge.png"].Issue != "image_dimensions" {
		t.Fatalf("oversized image dimensions were accepted: %#v", items["huge.png"])
	}
	if !items["notes.txt"].Validated || !items["status.txt"].Validated || items["empty.txt"].Issue != "" || !items["empty.txt"].Validated {
		t.Fatalf("valid or empty UTF-8 text was rejected: %#v %#v %#v", items["notes.txt"], items["status.txt"], items["empty.txt"])
	}
	if !items["telemetry.json"].Validated || items["invalid.json"].Issue != "json_object" || items["large.txt"].Issue != "file_size" {
		t.Fatalf("JSON or text limits were not enforced: %#v %#v %#v", items["telemetry.json"], items["invalid.json"], items["large.txt"])
	}
	if !items["font.ttf"].Validated || items["font.ttf"].Kind != "font" {
		t.Fatalf("font size validation did not accept the bounded catalog entry: %#v", items["font.ttf"])
	}
	probed, err := catalog.Probe(context.Background(), "logo.png")
	if err != nil || !probed.Validated {
		t.Fatalf("image probe returned %#v, %v", probed, err)
	}
	data, snapshot, err := catalog.ReadImage(context.Background(), "logo.png")
	if err != nil || !snapshot.Validated || len(data) != int(snapshot.SizeBytes) || snapshot.Width != 12 || snapshot.Height != 9 {
		t.Fatalf("image snapshot returned %d bytes, %#v, %v", len(data), snapshot, err)
	}
	if _, _, err := catalog.ReadImage(context.Background(), "notes.txt"); !errors.Is(err, ErrType) {
		t.Fatalf("image reader accepted a text file: %v", err)
	}
	probed, err = catalog.Probe(context.Background(), "telemetry.json")
	if err != nil || !probed.Validated {
		t.Fatalf("JSON object validation returned %#v, %v", probed, err)
	}
	if _, err := catalog.Probe(context.Background(), "invalid.json"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("JSON array returned %v", err)
	}
}

func TestTraversalSymlinkAndNamesAreRejected(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	parent := t.TempDir()
	directory := filepath.Join(parent, "assets")
	outside := filepath.Join(parent, "outside.png")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	writePNG(t, outside, 2, 2)
	if err := os.Symlink(outside, filepath.Join(directory, "link.png")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink is not available: %v", err)
		}
		t.Fatal(err)
	}
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	if _, err := catalog.Probe(context.Background(), "link.png"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("outside symlink returned %v", err)
	}
	if _, _, err := catalog.ReadImage(context.Background(), "link.png"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("image reader followed an outside symlink: %v", err)
	}
	for _, name := range []string{"../outside.png", filepath.Join(parent, "outside.png"), "..", ".secret.png", "nested/image.png", "nested\\image.png", "https://example.invalid/logo.png", "C:outside.png", "nul\x00.png", strings.Repeat("a", MaxFilenameBytes+1) + ".png"} {
		if _, err := catalog.Probe(context.Background(), name); !errors.Is(err, ErrName) {
			t.Errorf("unsafe name %q returned %v", name, err)
		}
	}
	if _, err := Open(directory + string(os.PathSeparator) + "missing"); !errors.Is(err, ErrDirectory) {
		t.Fatalf("unavailable directory returned %v", err)
	}
	if err := os.Symlink(directory, filepath.Join(parent, "link-root")); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		return
	}
	if _, err := Open(filepath.Join(parent, "link-root")); !errors.Is(err, ErrDirectory) {
		t.Fatalf("symlink root returned %v", err)
	}
}

func TestVideoMetadataUsesLocalBoundedProbe(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("local ffmpeg is unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("local ffprobe is unavailable")
	}
	directory := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	generated := false
	for _, sample := range []struct {
		name string
		args []string
	}{
		{name: "motion.mp4", args: []string{"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10", "-t", "2", "-an", "-c:v", "mpeg4", "-q:v", "5"}},
		{name: "motion.mkv", args: []string{"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10", "-t", "2", "-an", "-c:v", "mpeg4", "-q:v", "5"}},
		{name: "motion.ts", args: []string{"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10", "-t", "2", "-an", "-c:v", "mpeg2video", "-f", "mpegts"}},
	} {
		args := append([]string{"-hide_banner", "-loglevel", "error"}, sample.args...)
		args = append(args, "-y", filepath.Join(directory, sample.name))
		command := exec.CommandContext(ctx, ffmpeg, args...)
		if err := command.Run(); err != nil {
			if !generated {
				t.Skipf("local ffmpeg cannot generate test media: %v", err)
			}
			t.Fatalf("local ffmpeg cannot generate %s: %v", sample.name, err)
		}
		generated = true
	}
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	inventory, err := catalog.List(context.Background())
	if err != nil || len(inventory.Items) != 3 {
		t.Fatalf("inventory did not list all three containers: %#v, %v", inventory, err)
	}
	for _, item := range inventory.Items {
		if !item.ProbeRequired || item.Validated {
			t.Fatalf("GET unexpectedly probed a video: %#v", item)
		}
	}
	video, err := catalog.OpenVideo(context.Background(), "motion.mp4")
	if err != nil {
		t.Fatalf("cold video open failed: %v", err)
	}
	var opened [8]byte
	if _, err := io.ReadFull(video.File, opened[:]); err != nil {
		video.Close()
		t.Fatal(err)
	}
	if err := video.Close(); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(directory, "motion.mp4"))
	if err != nil || len(first) < len(opened) || !bytes.Equal(opened[:], first[:len(opened)]) {
		t.Fatal("cold validated video handle did not start at offset zero")
	}
	for _, name := range []string{"motion.mp4", "motion.mkv", "motion.ts"} {
		item, err := catalog.Probe(context.Background(), name)
		if err != nil {
			t.Fatalf("probe failed for %s with local FFmpeg %s: %v, %#v", name, filepath.Base(ffmpeg), err, item)
		}
		if !item.Validated || item.Width != 160 || item.Height != 120 || item.FPS < 9 || item.FPS > 11 || item.DurationSeconds < 1.9 || item.DurationSeconds > 2.1 || item.Bitrate < 1 {
			t.Fatalf("unexpected metadata for %s: %#v", name, item)
		}
		if name == "motion.mp4" && item.VideoCodec != "mpeg4" {
			t.Fatalf("video metadata incomplete: %#v", item)
		}
	}
	bad := filepath.Join(directory, "bad.mkv")
	if err := os.WriteFile(bad, []byte("not a matroska video"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Probe(context.Background(), filepath.Base(bad)); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrProbeFailed) {
		t.Fatalf("invalid container returned %v", err)
	}
}

func TestCanceledVideoProbeDoesNotLaunchOrStage(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "clip.mp4"), []byte("video data"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := catalog.Probe(ctx, "clip.mp4"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe returned %v", err)
	}
}

func TestJPEGExtensionAndTextContentValidation(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	directory := t.TempDir()
	var jpegBytes bytes.Buffer
	if err := jpeg.Encode(&jpegBytes, image.NewGray(image.Rect(0, 0, 8, 6)), nil); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"photo.JPEG":     jpegBytes.Bytes(),
		"mismatch.png":   jpegBytes.Bytes(),
		"nul.txt":        []byte("text\x00secret"),
		"invalid.txt":    {0xff, 0xfe},
		"invalid.json":   []byte("null"),
		"trailing.json":  []byte("{}{}"),
		"empty-font.otf": nil,
		"ignored.exe":    []byte("not media"),
		".hidden.png":    jpegBytes.Bytes(),
		"font-large.ttc": bytes.Repeat([]byte{1}, MaxFontBytes+1),
	} {
		if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	item, err := catalog.Probe(context.Background(), "photo.JPEG")
	if err != nil || !item.Validated || item.Width != 8 || item.Height != 6 || item.MediaType != "image/jpeg" {
		t.Fatalf("valid JPEG failed inspection: %#v, %v", item, err)
	}
	for _, name := range []string{"mismatch.png", "nul.txt", "invalid.txt", "invalid.json", "trailing.json", "empty-font.otf", "font-large.ttc"} {
		if item, err := catalog.Probe(context.Background(), name); !errors.Is(err, ErrInvalid) || item.Validated {
			t.Errorf("invalid asset %s returned %#v, %v", name, item, err)
		}
	}
	if _, err := catalog.Probe(context.Background(), "ignored.exe"); !errors.Is(err, ErrType) {
		t.Fatalf("unsupported type returned %v", err)
	}
}

func TestInventoryIsBoundedAndCancellationPropagates(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	directory := t.TempDir()
	for i := 0; i < MaxEntries+1; i++ {
		if err := os.WriteFile(filepath.Join(directory, "asset-"+strconv.Itoa(i)+".txt"), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	inventory, err := catalog.List(context.Background())
	if err != nil || len(inventory.Items) != MaxEntries || !inventory.Truncated {
		t.Fatalf("unbounded asset inventory: %#v, %v", inventory, err)
	}
	if usage := catalog.Usage(context.Background()); !usage.Complete || usage.Entries != MaxEntries+1 || usage.Bytes != 2*(MaxEntries+1) {
		t.Fatalf("directory usage excludes files past the display limit: %#v", usage)
	}
	for i := 1; i < len(inventory.Items); i++ {
		if inventory.Items[i-1].File > inventory.Items[i].File {
			t.Fatal("inventory ordering changed between files")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := catalog.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled list returned %v", err)
	}
	if usage := catalog.Usage(ctx); usage.Complete {
		t.Fatal("canceled directory scan returned a complete result")
	}
}

func TestAssetUsageIncompleteBeyondScanBudget(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	directory := t.TempDir()
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	for index := 0; index <= MaxDirectoryEntries; index++ {
		name := filepath.Join(directory, strconv.Itoa(index)+".other")
		if err := os.WriteFile(name, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	usage := catalog.Usage(context.Background())
	if usage.Complete || usage.Entries != MaxDirectoryEntries || usage.Bytes != MaxDirectoryEntries {
		t.Fatalf("directory scan exceeded its budget or hid the truncation: %#v", usage)
	}
	if _, err := catalog.Import(context.Background(), "test.txt", strings.NewReader("test")); !errors.Is(err, ErrQuota) {
		t.Fatalf("import after an incomplete scan returned %v", err)
	}
}

type gatedAssetReader struct {
	entered chan struct{}
	release chan struct{}
	data    []byte
	done    bool
}

func (r *gatedAssetReader) Read(destination []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	close(r.entered)
	<-r.release
	r.done = true
	n := copy(destination, r.data)
	return n, io.EOF
}

type interruptedAssetReader struct {
	data []byte
	done bool
}

func (r *interruptedAssetReader) Read(destination []byte) (int, error) {
	if r.done {
		return 0, errors.New("request stream interrupted")
	}
	r.done = true
	return copy(destination, r.data), nil
}

func TestImportIsBoundedAtomicAndConcurrencyLimited(t *testing.T) {
	if !Enabled {
		t.Skip("the lite catalog is disabled")
	}
	directory := t.TempDir()
	catalog, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 10, 8))); err != nil {
		t.Fatal(err)
	}
	reader := &gatedAssetReader{
		entered: make(chan struct{}), release: make(chan struct{}), data: bytes.Clone(encoded.Bytes()),
	}
	completed := make(chan error, 1)
	go func() {
		item, err := catalog.Import(context.Background(), "first.png", reader)
		if err == nil && (!item.Validated || item.Width != 10 || item.Height != 8) {
			err = errors.New("imported image metadata was incomplete")
		}
		completed <- err
	}()
	<-reader.entered
	if _, err := catalog.Import(context.Background(), "second.png", bytes.NewReader(encoded.Bytes())); !errors.Is(err, ErrImportBusy) {
		t.Fatalf("parallel import returned %v", err)
	}
	close(reader.release)
	if err := <-completed; err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Import(context.Background(), "first.png", bytes.NewReader([]byte("replacement"))); !errors.Is(err, ErrExists) {
		t.Fatalf("existing asset returned %v", err)
	}
	if _, err := catalog.Import(context.Background(), "broken.png", &interruptedAssetReader{data: encoded.Bytes()}); !errors.Is(err, ErrImportRead) {
		t.Fatalf("broken request returned %v", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "first.png" {
		t.Fatalf("failed/concurrent import left temporary files: %#v", entries)
	}
}
