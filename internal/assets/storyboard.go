//go:build !lite && !liteweb

package assets

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/ffmpeginfo"
)

const (
	StoryboardWidth      = 160
	StoryboardHeight     = 90
	storyboardSamples    = 5
	storyboardIndexBytes = 2 << 20
	storyboardMaxKeys    = MaxFPS * MaxDurationSeconds
)

var ErrStoryboardUnavailable = errors.New("local ffmpeg is unavailable")

// StoryboardKey binds picture generation settings to the exact container
// bytes. A rename within the same format can reuse a previously generated strip.
type StoryboardKey struct {
	digest   [sha256.Size]byte
	format   string
	width    int
	height   int
	revision int
}

type StoryboardFrame struct {
	AtMS int    `json:"at_ms"`
	JPEG []byte `json:"jpeg"`
}

type Storyboard struct {
	Kind        string            `json:"kind"`
	DurationMS  int               `json:"duration_ms,omitempty"`
	KeyframesMS []int             `json:"keyframes_ms,omitempty"`
	Frames      []StoryboardFrame `json:"frames"`
}

func (c *Catalog) StoryboardFingerprint(ctx context.Context, file string) (StoryboardKey, FileRevision, error) {
	digest, revision, err := c.mediaFingerprint(ctx, file, MaxVideoBytes)
	if err != nil {
		return StoryboardKey{}, FileRevision{}, err
	}
	format := strings.ToLower(filepath.Ext(file))
	if format == ".jpeg" {
		format = ".jpg"
	}
	return StoryboardKey{digest: digest, format: format, width: StoryboardWidth, height: StoryboardHeight, revision: 1}, revision, nil
}

// BuildStoryboard runs only for cache misses. FFmpeg receives a private,
// validated local file. The caller owns the background encoding reservation.
func (c *Catalog) BuildStoryboard(ctx context.Context, key StoryboardKey, rev FileRevision) (Storyboard, error) {
	var strip Storyboard
	executable, err := ffmpeginfo.Executable()
	if err != nil {
		return strip, ErrStoryboardUnavailable
	}
	work, err := os.MkdirTemp("", "streambridge-storyboard-")
	if err != nil {
		return strip, ErrImportWrite
	}
	defer os.RemoveAll(work)
	hash := sha256.New()
	input, meta, before, err := c.stageLiveRevision(ctx, rev.name, work, hash, nil)
	if err != nil {
		return strip, err
	}
	if rev.info == nil || !sameRevision(rev.info, before.info) || !bytes.Equal(key.digest[:], hash.Sum(nil)) {
		return strip, ErrChanged
	}
	strip.Kind = meta.Kind
	positions := []int{0}
	if meta.Kind == "video" {
		strip.DurationMS = max(1, int(math.Round(meta.VideoDurationSeconds*1000)))
		strip.KeyframesMS, err = storyboardKeyframes(ctx, work, input, meta, strip.DurationMS)
		if err != nil {
			return Storyboard{}, err
		}
		// Leave at least one frame at the end when possible. The final
		// duration describes the boundary, which need not contain a frame.
		span := max(0, strip.DurationMS-int(math.Ceil(1000/meta.FPS)))
		for i := 1; i < storyboardSamples; i++ {
			if at := span * i / (storyboardSamples - 1); at > positions[len(positions)-1] {
				positions = append(positions, at)
			}
		}
	}
	for _, at := range positions {
		frame, err := storyboardJPEG(ctx, executable, work, input, meta, strip.KeyframesMS, at)
		if err != nil {
			// VFR assets may have a longer final display interval. The first
			// frame remains mandatory and missing optional samples are skipped.
			if at != 0 && errors.Is(err, errStoryboardNoFrame) {
				continue
			}
			return Storyboard{}, err
		}
		strip.Frames = append(strip.Frames, StoryboardFrame{AtMS: at, JPEG: frame})
	}
	return strip, c.CheckRevision(rev)
}

func storyboardKeyframes(ctx context.Context, work, input string, meta Metadata, duration int) ([]int, error) {
	executable, err := probeExecutable()
	if err != nil {
		return nil, err
	}
	select {
	case probeSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-probeSlots }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, source := VideoInput(input)
	args := append([]string{"-v", "error", "-max_alloc", "16777216"}, source...)
	args = append(args, "-select_streams", "V:0", "-show_entries", "packet=pts_time,flags", "-of", "compact=p=0:nk=0")
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir, cmd.Env, cmd.Stderr, cmd.WaitDelay = work, ffmpeginfo.ChildEnv(), io.Discard, 250*time.Millisecond
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, ErrProbeFailed
	}
	stopRead := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stopRead()
	limited := &io.LimitedReader{R: stdout, N: storyboardIndexBytes + 1}
	keys, parseErr := parseStoryboardKeys(limited, meta.VideoStartSeconds, duration)
	if parseErr != nil || limited.N == 0 {
		cancel()
	}
	if err := cmd.Wait(); err != nil || parseErr != nil || limited.N == 0 {
		return nil, ErrProbeFailed
	}
	return keys, nil
}

func parseStoryboardKeys(stdout io.Reader, start float64, duration int) ([]int, error) {
	var keys []int
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 256), 1024)
	for scanner.Scan() {
		var pts, flags []byte
		for field := range bytes.SplitSeq(scanner.Bytes(), []byte{'|'}) {
			name, value, _ := bytes.Cut(field, []byte{'='})
			switch string(name) {
			case "pts_time":
				pts = value
			case "flags":
				flags = value
			}
		}
		if !bytes.ContainsRune(flags, 'K') || bytes.ContainsRune(flags, 'D') || bytes.ContainsRune(flags, 'C') {
			continue
		}
		seconds, err := strconv.ParseFloat(string(pts), 64)
		ms := math.Round((seconds - start) * 1000)
		if err != nil || math.IsNaN(ms) || ms < 0 || ms >= float64(duration) {
			continue
		}
		if len(keys) == storyboardMaxKeys {
			return nil, ErrProbeFailed
		}
		keys = append(keys, int(ms))
	}
	if scanner.Err() != nil {
		return nil, ErrProbeFailed
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

var errStoryboardNoFrame = errors.New("no frame at sample point")

func storyboardJPEG(ctx context.Context, executable, work, input string, meta Metadata, keys []int, at int) ([]byte, error) {
	args := []string{"-hide_banner", "-v", "error", "-nostdin", "-max_alloc", "33554432", "-filter_threads", "1"}
	trim := ""
	if at != 0 {
		// A transport stream seek can land past the keyframe's decode
		// timestamp. Start a GOP earlier and trim on the presentation clock.
		args = append(args, "-copyts")
		index, _ := slices.BinarySearch(keys, at+1)
		if strings.HasSuffix(input, ".ts") {
			index--
		}
		if index > 0 && keys[index-1] > 0 {
			seek := meta.VideoStartSeconds + float64(keys[index-1]-1)/1000
			args = append(args, "-noaccurate_seek", "-seek_timestamp", "1", "-ss", strconv.FormatFloat(seek, 'f', 6, 64))
		}
		point := meta.VideoStartSeconds + float64(at)/1000 - 0.0005
		trim = "trim=start=" + strconv.FormatFloat(point, 'f', 6, 64) + ","
	}
	if meta.Kind == "video" {
		_, source := VideoInput(input)
		args = append(args, source...)
	} else {
		demuxer := "png_pipe"
		if strings.HasSuffix(input, ".jpg") || strings.HasSuffix(input, ".jpeg") {
			demuxer = "jpeg_pipe"
		}
		args = append(args, "-protocol_whitelist", "file", "-format_whitelist", demuxer, "-f", demuxer,
			"-threads", "1", "-i", input)
	}
	// FFmpeg autorotates display matrices. Account for sample aspect ratio in
	// the same scale operation, then pad the square-pixel display image.
	w, h := strconv.Itoa(StoryboardWidth), strconv.Itoa(StoryboardHeight)
	graph := trim + "scale=w='max(1,min(" + w + ",round(" + h + "*dar)))':h='max(1,min(" + h + ",round(" + w + "/dar)))',setsar=1,format=rgba," +
		"pad=" + w + ":" + h + ":(ow-iw)/2:(oh-ih)/2"
	args = append(args, "-map", "0:V:0", "-an", "-sn", "-dn", "-frames:v", "1", "-vf", graph,
		"-threads", "1", "-f", "rawvideo", "pipe:1")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, args...)
	// Read a single exact frame, with one extra byte to reject excess output.
	const size = StoryboardWidth * StoryboardHeight * 4
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ErrProbeFailed
	}
	cmd.Dir, cmd.Env, cmd.Stderr, cmd.WaitDelay = work, ffmpeginfo.ChildEnv(), io.Discard, 250*time.Millisecond
	if cmd.Start() != nil {
		return nil, ErrProbeFailed
	}
	stopRead := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stopRead()
	raw := make([]byte, size+1)
	n, readErr := io.ReadFull(stdout, raw)
	if n > size {
		cancel()
	}
	if err := cmd.Wait(); err != nil {
		return nil, ErrProbeFailed
	}
	if n == 0 && readErr == io.EOF {
		return nil, errStoryboardNoFrame
	}
	if n != size || readErr != io.ErrUnexpectedEOF {
		return nil, ErrProbeFailed
	}
	// Composite against black so transparent PNG pixels never appear as
	// hidden RGB content when the thumbnail is converted to JPEG.
	for pos := 0; pos < size; pos += 4 {
		if alpha := raw[pos+3]; alpha < 255 {
			for channel := range 3 {
				raw[pos+channel] = byte(uint16(raw[pos+channel]) * uint16(alpha) / 255)
			}
			raw[pos+3] = 255
		}
	}
	imageRGB := &image.RGBA{Pix: raw[:size], Stride: StoryboardWidth * 4, Rect: image.Rect(0, 0, StoryboardWidth, StoryboardHeight)}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, imageRGB, &jpeg.Options{Quality: 72}); err != nil {
		return nil, ErrProbeFailed
	}
	return output.Bytes(), nil
}
