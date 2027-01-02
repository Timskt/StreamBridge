package editor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/media"
)

func BenchmarkPreviewMJPEG(b *testing.B) {
	const frames = 32
	frame := bytes.Repeat([]byte{0x44}, 64<<10)
	var stream bytes.Buffer
	for range frames {
		fmt.Fprintf(&stream, "--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
		stream.Write(frame)
		stream.WriteString("\r\n")
	}
	stream.WriteString("--ffmpeg--\r\n")
	controller := http.NewResponseController(httptest.NewRecorder())
	b.ReportAllocs()
	b.SetBytes(frames * int64(len(frame)))
	for b.Loop() {
		writer := multipart.NewWriter(io.Discard)
		if err := forwardPreviewMJPEG(writer, controller, bytes.NewReader(stream.Bytes())); err != nil {
			b.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestForwardPreviewMJPEGRejectsMismatchedLengths(t *testing.T) {
	for _, declared := range []int{2, 20} {
		source := fmt.Sprintf("--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\nframe\r\n--ffmpeg--\r\n", declared)
		output := multipart.NewWriter(io.Discard)
		if err := forwardPreviewMJPEG(output, http.NewResponseController(httptest.NewRecorder()), strings.NewReader(source)); err == nil {
			t.Fatalf("accepted a five-byte frame with declared length %d", declared)
		}
	}
}

func TestForwardPreviewMJPEGForwardsBoundedFrames(t *testing.T) {
	frames := [][]byte{{0xff, 0xd8, 1, 2, 0xff, 0xd9}, {0xff, 0xd8, 9, 8, 7, 0xff, 0xd9}}
	var source bytes.Buffer
	writer := multipart.NewWriter(&source)
	if err := writer.SetBoundary("ffmpeg"); err != nil {
		t.Fatal(err)
	}
	for _, frame := range frames {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Type", "image/jpeg")
		header.Set("Content-Length", strconv.Itoa(len(frame)))
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	response := httptest.NewRecorder()
	output := multipart.NewWriter(response)
	if err := forwardPreviewMJPEG(output, http.NewResponseController(response), &source); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	forwarded := multipart.NewReader(bytes.NewReader(response.Body.Bytes()), output.Boundary())
	for i, want := range frames {
		part, err := forwarded.NextPart()
		if err != nil {
			t.Fatalf("read frame %d: %v", i, err)
		}
		for _, name := range []string{"X-Frame-Gap-Ms", "X-Previous-Write-Ms", "X-Previous-Read-Ms"} {
			value := part.Header.Get(name)
			if i == 0 {
				if value != "" {
					t.Fatalf("first frame had %s", name)
				}
			} else if _, err := strconv.ParseUint(value, 10, 64); err != nil {
				t.Fatalf("invalid timing header %s: %v", name, err)
			}
		}
		got, err := io.ReadAll(part)
		if err != nil || !bytes.Equal(got, want) || part.Header.Get("Content-Length") != strconv.Itoa(len(want)) {
			t.Fatalf("frame %d mismatch or missing bounded length: %v", i, err)
		}
	}
	if _, err := forwarded.NextPart(); !errors.Is(err, io.EOF) {
		t.Fatalf("extra output frame: %v", err)
	}
}

func TestMJPEGDelayedDecoderReadIsNotHTTPBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, sink := io.Pipe()
		defer source.Close()
		const header = "--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: 4\r\n\r\n"
		go func() {
			defer sink.Close()
			if _, err := io.WriteString(sink, header); err != nil {
				t.Error(err)
				return
			}
			time.Sleep(225 * time.Millisecond)
			if _, err := io.WriteString(sink, "abcd\r\n"+header+"efgh\r\n--ffmpeg--\r\n"); err != nil {
				t.Error(err)
			}
		}()
		response := httptest.NewRecorder()
		output := multipart.NewWriter(response)
		if err := forwardPreviewMJPEG(output, http.NewResponseController(response), source); err != nil {
			t.Fatal(err)
		}
		if err := output.Close(); err != nil {
			t.Fatal(err)
		}
		parts := multipart.NewReader(response.Body, output.Boundary())
		if _, err := parts.NextPart(); err != nil {
			t.Fatal(err)
		}
		second, err := parts.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		if second.Header.Get("X-Previous-Read-Ms") != "225" || second.Header.Get("X-Previous-Write-Ms") != "0" || second.Header.Get("X-Frame-Gap-Ms") != "225" {
			t.Fatalf("unexpected timing: %v", second.Header)
		}
	})
}

func TestForwardPreviewMJPEGRejectsOversizedPart(t *testing.T) {
	var source bytes.Buffer
	writer := multipart.NewWriter(&source)
	if err := writer.SetBoundary("ffmpeg"); err != nil {
		t.Fatal(err)
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Type", "image/jpeg")
	header.Set("Content-Length", strconv.Itoa(maxPreviewJPEGBytes+1))
	if _, err := writer.CreatePart(header); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	err := forwardPreviewMJPEG(multipart.NewWriter(response), http.NewResponseController(response), &source)
	if err == nil || !strings.Contains(err.Error(), "invalid FFmpeg preview frame") {
		t.Fatalf("oversized frame was not rejected: %v", err)
	}
}

func TestMJPEGRequestCancellationReleasesSubscriber(t *testing.T) {
	t.Setenv("STREAMBRIDGE_FFMPEG", os.Args[0])
	for _, preset := range []struct{ name, query, fps string }{
		{"regular", "", "8"}, {"compact", "&quality=compact", "4"},
	} {
		t.Run(preset.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			released := make(chan struct{})
			request := httptest.NewRequest("GET", "/api/preview?format=mjpeg"+preset.query, nil).WithContext(ctx)
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				(&Server{}).streamPreviewMJPEG(response, request, media.Subscriber{C: make(chan media.PSFrame), Stop: func() { close(released) }})
				close(done)
			}()
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("canceled preview handler did not return")
			}
			select {
			case <-released:
			default:
				t.Fatal("canceled preview did not release its subscriber")
			}
			result := response.Result()
			defer result.Body.Close()
			if got := result.Header.Get("X-Preview-Max-Fps"); !response.Flushed || got != preset.fps {
				t.Fatalf("initial response flushed %t, sampling cap %q, want %q", response.Flushed, got, preset.fps)
			}
		})
	}
}

func TestPreviewFrameSelection(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	for _, preset := range []struct {
		filter string
		limit  int
		size   string
	}{{previewVideoFilter, 8, "960x540"}, {compactPreviewFilter, 4, "480x270"}} {
		for _, rate := range []int{1, 5, 8, 25, 60} {
			input := fmt.Sprintf("testsrc2=size=1280x720:rate=%d:duration=2", rate)
			cmd := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-filter_threads", "1",
				"-f", "lavfi", "-i", input, "-vsync", "0", "-vf", preset.filter, "-threads", "1", "-f", "framemd5", "pipe:1")
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%d fps: %v: %s", rate, err, output)
			}
			var frames []string
			for line := range strings.SplitSeq(string(output), "\n") {
				if strings.HasPrefix(line, "0,") {
					frames = append(frames, strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:]))
				}
			}
			if len(frames) != min(rate, preset.limit)*2 || !bytes.Contains(output, []byte(preset.size)) {
				t.Fatalf("%d fps: unexpected frame count %d or dimensions", rate, len(frames))
			}
			for i := 1; i < len(frames); i++ {
				if frames[i] == frames[i-1] {
					t.Fatalf("%d fps: repeated frame %d", rate, i)
				}
			}
		}
	}
}

func TestPreviewQueueTimingExpiresWithWindow(t *testing.T) {
	input := media.NewFanout(8)
	sub := input.Subscribe(t.Context())
	defer sub.Stop()
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	err = mux.MuxAndPublish(media.AccessUnit{Codec: media.CodecH264, Random: true, Received: now.Add(-25 * time.Millisecond), NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}}, input)
	if err != nil {
		t.Fatal(err)
	}
	var timing previewPipeTiming
	select {
	case frame := <-sub.C:
		timing.begin(time.Now().Add(40*time.Millisecond), frame, len(frame.Payload))
		frame.Release()
	case <-time.After(time.Second):
		t.Fatal("no published PS frame")
	}
	h := make(textproto.MIMEHeader)
	timing.snapshot(time.Now().Add(time.Second), h)
	for name, minimum := range map[string]int{"X-Decoder-Processing-Ms": 25, "X-Decoder-Queue-Ms": 40} {
		value, err := strconv.Atoi(h.Get(name))
		if err != nil || value < minimum {
			t.Fatalf("%s: %v", name, h)
		}
	}
	timing.snapshot(time.Now().Add(2*time.Second), h)
	if h.Get("X-Decoder-Processing-Ms") != "" || h.Get("X-Decoder-Queue-Ms") != "" {
		t.Fatalf("stale timing: %v", h)
	}
}

func TestMJPEGDecoderDeadlineSpansFragments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var deadline previewWriteDeadline
		parts := [][]byte{bytes.Repeat([]byte{1}, 65522), bytes.Repeat([]byte{2}, 65522)}
		if err := deadline.write(io.Discard, parts, cancel); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		if ctx.Err() != nil {
			t.Fatal("idle decoder canceled between frames")
		}
		reader, writer := io.Pipe()
		defer writer.Close()
		go func() {
			time.Sleep(4 * time.Second)
			if _, err := io.CopyN(io.Discard, reader, int64(len(parts[0]))); err != nil {
				t.Error(err)
			}
			<-ctx.Done()
			reader.Close()
		}()
		start := time.Now()
		if err := deadline.write(writer, parts, cancel); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("blocked write: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 5*time.Second {
			t.Fatalf("deadline extended by PES fragment: %v", elapsed)
		}
	})
}

func TestPreviewPipeTiming(t *testing.T) {
	var timing previewPipeTiming
	h := make(textproto.MIMEHeader)
	start := time.Now()
	check := func(at int, count, gap, write, key string) {
		t.Helper()
		timing.snapshot(start.Add(time.Duration(at)*time.Millisecond), h)
		if h.Get("X-Decoder-Frames") != count || h.Get("X-Decoder-Gap-Ms") != gap || h.Get("X-Decoder-Write-Ms") != write || h.Get("X-Decoder-Key-Bytes") != key {
			t.Fatalf("at %d ms: %v", at, h)
		}
	}
	timing.begin(start, media.PSFrame{Random: true}, 1<<20)
	check(130, "1", "130", "130", "1048576")
	timing.end(start.Add(150 * time.Millisecond))
	timing.begin(start.Add(160*time.Millisecond), media.PSFrame{}, 64)
	timing.end(start.Add(162 * time.Millisecond))
	check(180, "1", "160", "150", "0")
	check(500, "0", "340", "0", "0")
}

func TestLivePreviewRateOwnership(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = "test-reader"
	req := httptest.NewRequest("GET", s.Address()+"/api/preview", nil)
	req.Header.Set("Authorization", "Bearer "+s.readOnlyCode)
	release, ok := s.previewSlots.acquire("")
	if !ok {
		t.Fatal("slot unavailable")
	}
	f := s.previewSlots.enableFeedback(req)
	check := func(owner, origin, id string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", s.Address()+"/api/preview/rate", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Preview-ID", id)
		if owner != "" {
			r.Header.Set("Authorization", "Bearer "+owner)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("rate feedback returned %d, want %d", w.Code, want)
		}
	}
	if f.minInterval != 240*time.Millisecond {
		t.Fatal("wrong regular rate")
	}
	check("", s.Address(), f.id, 401)
	check(s.code, s.Address(), f.id, 404)
	check(s.readOnlyCode, "", f.id, 403)
	check(s.readOnlyCode, s.Address(), "old", 404)
	if f.reduced.Load() {
		t.Fatal("unauthorized feedback applied")
	}
	check(s.readOnlyCode, s.Address(), f.id, 204)
	if !f.reduced.Load() {
		t.Fatal("feedback ignored")
	}
	release()
	check(s.readOnlyCode, s.Address(), f.id, 404)
	releaseCompact, ok := s.previewSlots.acquire("")
	if !ok {
		t.Fatal("compact slot unavailable")
	}
	defer releaseCompact()
	req.URL.RawQuery = "quality=compact"
	compact := s.previewSlots.enableFeedback(req)
	check(s.readOnlyCode, s.Address(), f.id, 404)
	check(s.readOnlyCode, s.Address(), compact.id, 204)
	if !compact.reduced.Load() || compact.minInterval != 480*time.Millisecond {
		t.Fatal("wrong compact rate")
	}
}

func TestReducedPreviewDropsWholeFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var timing previewPipeTiming
		timing.feedback = &previewFeedback{minInterval: 240 * time.Millisecond}
		timing.feedback.reduced.Store(true)
		var data bytes.Buffer
		for _, frame := range []string{"one", "two", "tri", "end"} {
			fmt.Fprintf(&data, "--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: 3\r\n\r\n%s\r\n", frame)
		}
		data.WriteString("--ffmpeg--\r\n")
		response := httptest.NewRecorder()
		writer := multipart.NewWriter(response)
		if err := forwardTimedPreview(writer, http.NewResponseController(response), &data, &timing); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		reader := multipart.NewReader(response.Body, writer.Boundary())
		part, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		frame, err := io.ReadAll(part)
		if err != nil || string(frame) != "one" || part.Header.Get("X-Preview-Rate") != "reduced" {
			t.Fatal("invalid rate or first frame")
		}
		if _, err := reader.NextPart(); err != io.EOF {
			t.Fatal("burst was forwarded")
		}
	})
}

// Exercise the production raw bitstream demuxer, not just the lavfi selector.
func TestPreviewEncodedCadence(t *testing.T) {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	encoders, err := exec.CommandContext(t.Context(), path, "-hide_banner", "-encoders").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		codec           media.Codec
		encoder, format string
	}{{media.CodecH264, "libx264", "h264"}, {media.CodecH265, "libx265", "hevc"}} {
		for _, rate := range []int{1, 25} {
			t.Run(fmt.Sprintf("%s-%dfps", tc.format, rate), func(t *testing.T) {
				if !bytes.Contains(encoders, []byte(" "+tc.encoder+" ")) {
					t.Skip("missing test encoder " + tc.encoder)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				args := []string{"-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=320x180:rate=%d:duration=4", rate), "-c:v", tc.encoder, "-threads", "1", "-preset", "ultrafast", "-bf", "2"}
				if tc.codec == media.CodecH265 {
					args = append(args, "-x265-params", "pools=none:frame-threads=1")
				}
				data, err := exec.CommandContext(ctx, path, append(args, "-f", tc.format, "pipe:1")...).Output()
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				var frames int
				var last [32]byte
				consume := func(src io.Reader) error {
					stream := multipart.NewReader(src, "ffmpeg")
					for {
						part, err := stream.NextPart()
						if errors.Is(err, io.EOF) {
							return nil
						}
						if err != nil {
							return err
						}
						img, err := jpeg.Decode(part)
						if err != nil {
							return err
						}
						if img.Bounds().Dx() != 320 || img.Bounds().Dy() != 180 {
							return fmt.Errorf("unexpected size %v", img.Bounds())
						}
						var luma []byte
						for y := 0; y < 180; y += 4 {
							for x := 0; x < 320; x += 4 {
								r, g, b, _ := img.At(x, y).RGBA()
								luma = append(luma, byte((r+g+b)/768))
							}
						}
						digest := sha256.Sum256(luma)
						if digest == last {
							return fmt.Errorf("duplicate image %d", frames)
						}
						last = digest
						frames++
					}
				}
				cmd, in, err := startPreviewDecoder(ctx, path, previewVideoFilter, tc.codec, func() {}, done, consume)
				if err != nil {
					t.Fatal(err)
				}
				_, writeErr := in.Write(data)
				closeErr := in.Close()
				readErr := <-done
				waitErr := cmd.Wait()
				if err := errors.Join(writeErr, closeErr, readErr, waitErr); err != nil {
					t.Fatal(err)
				}
				if want := 4 * min(rate, 8); frames != want {
					t.Fatalf("decoded %d changing images, want %d", frames, want)
				}
			})
		}
	}
}
