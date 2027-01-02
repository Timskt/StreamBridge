package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"streambridge/internal/media"
)

func TestHistorySnapshotRoutePermissionsAndParameters(t *testing.T) {
	s := historyEditor(t)
	s.readOnlyCode = rand.Text()
	history, live, observer := rand.Text(), rand.Text(), rand.Text()
	accounts, err := json.Marshal([]monitorAccount{
		{ID: "history", Role: "viewer", Code: history, HistoryRead: []string{"history"}},
		{ID: "live", Role: "viewer", Code: live, Streams: []string{"history", "history/mask"}},
		{ID: "diagnostics", Role: "observer", Code: observer, Streams: []string{"history"}},
	})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("could not configure fixture accounts")
	}
	const query = "source=history&offset_seconds=0"
	check := func(code, method, query, origin string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, s.Address()+sourceHistorySnapshotPath+"?"+query, nil)
		if code != "" {
			r.Header.Set("Authorization", "Bearer "+code)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s got %d, want %d: %s", query, w.Code, want, w.Body.String())
		}
	}
	check("", http.MethodGet, query, "", http.StatusUnauthorized)
	for _, code := range []string{live, observer} {
		check(code, http.MethodGet, query, "", http.StatusForbidden)
	}
	for _, code := range []string{s.Code(), s.readOnlyCode, history} {
		check(code, http.MethodGet, query, "", http.StatusNoContent)
		check(code, http.MethodGet, query, "http://unrelated.example", http.StatusForbidden)
	}
	check(s.Code(), http.MethodPost, query, "", http.StatusMethodNotAllowed)
	check(history, http.MethodPost, query, "", http.StatusForbidden)
	check(history, http.MethodGet, "source=history%2Fmask&offset_seconds=0", "", http.StatusForbidden)
	check(history, http.MethodGet, "source=history%23view&offset_seconds=0", "", http.StatusForbidden)
	check(history, http.MethodGet, "source=plain&offset_seconds=0", "", http.StatusForbidden)
	check(history, http.MethodGet, query+"&source=plain", "", http.StatusForbidden)
	check(s.Code(), http.MethodGet, "source=plain&offset_seconds=0", "", http.StatusNotFound)
	for _, input := range []string{
		"source=history", query + "&at_unix_ms=1", query + "&offset_seconds=1", query + "&filter=mask",
		query + "&region=-1,0,10,10", query + "&region=0,0,1000,1001", query + "&region=99,0,1000,1000",
		query + "&region=0,0,0,1000", query + "&region=0,0,1000", query + "&region=", "source=history&at_unix_ms=1",
		"source=history&offset_seconds=3601", "source=history&offset_seconds=",
	} {
		check(s.Code(), http.MethodGet, input, "", http.StatusBadRequest)
	}
	check(history, http.MethodGet, query+"&region=1,1,999,999", "", http.StatusNoContent)
	check(history, http.MethodGet, "source=history&at_unix_ms="+strconv.FormatInt(time.Now().UnixMilli(), 10), "", http.StatusNoContent)
	s.replayMu.Lock()
	check(history, http.MethodGet, query, "", http.StatusTooManyRequests)
	s.replayMu.Unlock()
	s.snapshotMu.Lock()
	check(history, http.MethodGet, query, "", http.StatusTooManyRequests)
	s.snapshotMu.Unlock()
	check(history, http.MethodGet, query, "", http.StatusNoContent)
}

func TestHistorySnapshotDecodesExactPresentationFrameAndRegion(t *testing.T) {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	encoders, err := exec.CommandContext(t.Context(), path, "-hide_banner", "-encoders").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		codec            media.Codec
		encoder, demuxer string
		params           []string
	}{
		{media.CodecH264, "libx264", "h264", []string{"-x264-params", "aud=1:keyint=8:min-keyint=8:scenecut=0:b-adapt=0"}},
		{media.CodecH265, "libx265", "hevc", []string{"-x265-params", "aud=1:keyint=8:min-keyint=8:scenecut=0:b-adapt=0:b-pyramid=0:pools=none:frame-threads=1"}},
	} {
		t.Run(tc.demuxer, func(t *testing.T) {
			if !bytes.Contains(encoders, []byte(" "+tc.encoder+" ")) {
				t.Skip("missing fixture encoder " + tc.encoder)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=0.8", "-c:v", tc.encoder,
				"-threads", "1", "-preset", "ultrafast", "-bf", "2", "-an"}
			args = append(args, tc.params...)
			raw, err := exec.CommandContext(ctx, path, append(args, "-f", tc.demuxer, "pipe:1")...).Output()
			if err != nil {
				t.Fatal(err)
			}
			units := historySnapshotFixture(t, raw, tc.codec)
			if len(units) != 8 {
				t.Fatalf("generated %d access units", len(units))
			}
			// Fixed B-frame order. Wire decode order is 0,3,1,2,6,4,5,7.
			for i, display := range []int64{0, 3, 1, 2, 6, 4, 5, 7} {
				units[i].PTS90k = (1 << 33) + (display+2)*9000
				units[i].DTS90k = (1 << 33) + int64(i)*9000
			}
			ref := exec.CommandContext(ctx, path, "-v", "error", "-threads", "1", "-f", tc.demuxer, "-i", "pipe:0",
				"-vsync", "0", "-pix_fmt", "gray", "-threads", "1", "-f", "rawvideo", "pipe:1")
			ref.Stdin = bytes.NewReader(raw)
			pixels, err := ref.Output()
			if err != nil || len(pixels) != 8*160*96 {
				t.Fatalf("reference decoder returned %d bytes: %v", len(pixels), err)
			}
			s := &Server{}
			for _, sample := range []struct {
				units, sourceFrame int
				region             historySnapshotRegion
				bounds             image.Rectangle
			}{
				{1, 0, historySnapshotRegion{}, image.Rect(0, 0, 160, 96)},
				{2, 3, historySnapshotRegion{}, image.Rect(0, 0, 160, 96)},
				{3, 1, historySnapshotRegion{x: 250, y: 125, width: 500, height: 500}, image.Rect(40, 12, 120, 60)},
				{6, 4, historySnapshotRegion{}, image.Rect(0, 0, 160, 96)},
			} {
				payload, err := s.decodeHistorySnapshot(ctx, path, units[:sample.units], sample.region)
				if err != nil {
					t.Fatalf("select presentation frame %d: %v", sample.sourceFrame, err)
				}
				image, err := jpeg.Decode(bytes.NewReader(payload))
				if err != nil || image.Bounds().Dx() != sample.bounds.Dx() || image.Bounds().Dy() != sample.bounds.Dy() {
					t.Fatalf("bad jpeg for frame %d: %v", sample.sourceFrame, err)
				}
				var wantDiff int
				var closest int
				best := 255 * 160 * 96
				for i := range 8 {
					diff := historySnapshotPixelDiff(image, sample.bounds, pixels[i*160*96:(i+1)*160*96])
					if diff < best {
						best, closest = diff, i
					}
					if i == sample.sourceFrame {
						wantDiff = diff
					}
				}
				if closest != sample.sourceFrame || wantDiff > 7*sample.bounds.Dx()*sample.bounds.Dy() {
					t.Fatalf("wrong decoded pixels for frame %d: closest frame %d, error %d", sample.sourceFrame, closest, wantDiff)
				}
			}
			if current := s.previewSlots.snapshot(); current.Active != 0 {
				t.Fatalf("history screenshot left a child process: %+v", current)
			}
		})
	}
}

func historySnapshotFixture(t *testing.T, raw []byte, codec media.Codec) []media.AccessUnit {
	t.Helper()
	var stream h264.AnnexB
	if err := stream.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	var result []media.AccessUnit
	var unit media.AccessUnit
	unit.Codec = codec
	for _, nalu := range stream {
		var aud, random bool
		if codec == media.CodecH264 {
			aud, random = nalu[0]&31 == byte(h264.NALUTypeAccessUnitDelimiter), nalu[0]&31 == byte(h264.NALUTypeIDR)
		} else {
			typ := h265.NALUType((nalu[0] >> 1) & 63)
			aud, random = typ == h265.NALUType_AUD_NUT, typ == h265.NALUType_IDR_W_RADL || typ == h265.NALUType_IDR_N_LP
		}
		if aud && len(unit.NALUs) != 0 {
			result = append(result, unit)
			unit = media.AccessUnit{Codec: codec}
		}
		unit.NALUs = append(unit.NALUs, nalu)
		unit.Random = unit.Random || random
	}
	if len(unit.NALUs) == 0 {
		t.Fatal(fmt.Errorf("fixture produced no %s units", codec))
	}
	return append(result, unit)
}

func historySnapshotPixelDiff(img image.Image, bounds image.Rectangle, reference []byte) int {
	diff := 0
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			r, g, b, _ := img.At(x, y).RGBA()
			luma := int((19595*r + 38470*g + 7471*b + 1<<15) >> 24)
			delta := luma - int(reference[(bounds.Min.Y+y)*160+bounds.Min.X+x])
			diff += max(delta, -delta)
		}
	}
	return diff
}
