package editor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"streambridge/internal/media"
)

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
		got, err := io.ReadAll(part)
		if err != nil || !bytes.Equal(got, want) || part.Header.Get("Content-Length") != strconv.Itoa(len(want)) {
			t.Fatalf("frame %d mismatch or missing bounded length: %v", i, err)
		}
	}
	if _, err := forwarded.NextPart(); !errors.Is(err, io.EOF) {
		t.Fatalf("extra output frame: %v", err)
	}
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	released := make(chan struct{})
	request := httptest.NewRequest("GET", "/api/preview?format=mjpeg", nil).WithContext(ctx)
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
	case <-time.After(time.Second):
		t.Fatal("canceled preview did not release its subscriber")
	}
}
