//go:build !lite && !liteweb

package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/ffmpeginfo"
)

var probeSlots = make(chan struct{}, MaxConcurrentProbes)

// ProbeAvailable resolves a local executable without launching it. Operators
// may provide an absolute STREAMBRIDGE_FFPROBE, or install ffprobe beside the
// configured STREAMBRIDGE_FFMPEG or on PATH.
func ProbeAvailable() bool {
	_, err := probeExecutable()
	return err == nil
}

func probeExecutable() (string, error) {
	name := os.Getenv("STREAMBRIDGE_FFPROBE")
	if name != "" {
		if !filepath.IsAbs(name) {
			return "", ErrProbeUnavailable
		}
	} else if os.Getenv("STREAMBRIDGE_FFMPEG") != "" {
		ffmpeg, err := ffmpeginfo.Executable()
		if err != nil {
			return "", ErrProbeUnavailable
		}
		name = "ffprobe"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		name = filepath.Join(filepath.Dir(ffmpeg), name)
	} else {
		name = "ffprobe"
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", ErrProbeUnavailable
	}
	return path, nil
}

func inspectVideo(ctx context.Context, item *Metadata, source *os.File) error {
	path, err := probeExecutable()
	if err != nil {
		return err
	}
	select {
	case probeSlots <- struct{}{}:
		defer func() { <-probeSlots }()
	default:
		return ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeoutSeconds*time.Second)
	defer cancel()
	// A private seekable copy supports MP4 files with trailing indexes and TS
	// duration probes on Windows as well as Unix. The root file descriptor was
	// opened through os.Root before copying and never becomes a child path.
	directory, err := os.MkdirTemp("", "streambridge-asset-probe-")
	if err != nil {
		return ErrProbeFailed
	}
	defer os.RemoveAll(directory)
	name := "asset" + strings.ToLower(filepath.Ext(item.File))
	if err := stageVideo(ctx, source, filepath.Join(directory, name), item.SizeBytes); err != nil {
		return probeContextError(ctx, err)
	}
	demuxer, input := VideoInput(name)
	args := append([]string{"-v", "error", "-hide_banner", "-max_alloc", "16777216"}, input...)
	args = append(args, "-show_entries",
		"format=format_name,duration,bit_rate:stream=index,codec_type,codec_name,width,height,avg_frame_rate,r_frame_rate,start_time,duration,bit_rate,sample_rate,channels:stream_disposition=attached_pic",
		"-of", "json")
	command := exec.CommandContext(ctx, path, args...)
	command.Dir, command.Env = directory, ffmpeginfo.ChildEnv()
	command.WaitDelay = 250 * time.Millisecond
	output := &probeOutput{cancel: cancel}
	command.Stdout, command.Stderr = output, io.Discard
	if err := command.Run(); err != nil {
		if output.exceeded {
			item.Issue = "probe_output_limit"
			return ErrProbeFailed
		}
		return probeContextError(ctx, ErrProbeFailed)
	}
	var media probeDocument
	decoder := json.NewDecoder(bytes.NewReader(output.buffer.Bytes()))
	if decoder.Decode(&media) != nil || decoder.Decode(new(any)) != io.EOF {
		item.Issue = "probe_metadata"
		return ErrProbeFailed
	}
	return applyVideoMetadata(item, media, demuxer)
}

func stageVideo(ctx context.Context, source *os.File, name string, size int64) error {
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return ErrProbeFailed
	}
	defer out.Close()
	buffer := make([]byte, 32<<10)
	var copied int64
	for copied < size {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := source.Read(buffer[:min(int64(len(buffer)), size-copied)])
		if n > 0 {
			if _, err := out.Write(buffer[:n]); err != nil {
				return ErrProbeFailed
			}
			copied += int64(n)
		}
		if copied == size {
			break
		}
		if readErr != nil || n == 0 {
			return ErrChanged
		}
	}
	return out.Close()
}

func probeContextError(ctx context.Context, fallback error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrProbeTimeout
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}

type probeOutput struct {
	buffer   bytes.Buffer
	cancel   context.CancelFunc
	exceeded bool
}

func (b *probeOutput) Write(data []byte) (int, error) {
	if len(data) > MaxProbeOutputBytes-b.buffer.Len() {
		b.exceeded = true
		b.cancel()
		return 0, ErrProbeFailed
	}
	return b.buffer.Write(data)
}

type probeStream struct {
	Index       int    `json:"index"`
	CodecType   string `json:"codec_type"`
	CodecName   string `json:"codec_name"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	AverageRate string `json:"avg_frame_rate"`
	FrameRate   string `json:"r_frame_rate"`
	Start       string `json:"start_time"`
	Duration    string `json:"duration"`
	Bitrate     string `json:"bit_rate"`
	SampleRate  string `json:"sample_rate"`
	Channels    int    `json:"channels"`
	Disposition struct {
		AttachedPicture int `json:"attached_pic"`
	} `json:"disposition"`
}

type probeDocument struct {
	Streams []probeStream `json:"streams"`
	Format  struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
		Bitrate  string `json:"bit_rate"`
	} `json:"format"`
}

func applyVideoMetadata(item *Metadata, media probeDocument, demuxer string) error {
	item.ProbeRequired = false
	if len(media.Streams) == 0 || len(media.Streams) > 8 || !slices.Contains(strings.Split(media.Format.Name, ","), demuxer) {
		item.Issue = "video_format"
		return ErrInvalid
	}
	item.DurationSeconds = positiveFloat(media.Format.Duration)
	item.Bitrate = positiveInteger(media.Format.Bitrate)
	var videoCount int
	for _, stream := range media.Streams {
		switch stream.CodecType {
		case "video":
			if stream.Disposition.AttachedPicture != 0 {
				continue
			}
			videoCount++
			item.Width, item.Height, item.VideoCodec = stream.Width, stream.Height, safeCodec(stream.CodecName)
			if stream.Start != "" && stream.Start != "N/A" {
				start, err := strconv.ParseFloat(stream.Start, 64)
				// Include the full MPEG-TS timestamp range, but reject absurd
				// offsets before using them to normalize the asset audio clock.
				if err != nil || math.IsNaN(start) || math.Abs(start) > 1<<17 {
					item.Issue = "video_start"
					return ErrInvalid
				}
				item.VideoStartSeconds = start
			}
			item.VideoDurationSeconds = positiveFloat(stream.Duration)
			if item.DurationSeconds == 0 {
				item.DurationSeconds = item.VideoDurationSeconds
			}
			item.FPS = frameRate(stream.AverageRate)
			if item.FPS == 0 {
				item.FPS = frameRate(stream.FrameRate)
			}
			item.Bitrate = max(item.Bitrate, positiveInteger(stream.Bitrate))
		case "audio":
			sampleRate := positiveInteger(stream.SampleRate)
			codec := safeCodec(stream.CodecName)
			if codec == "" || sampleRate < 1 || sampleRate > 192000 || stream.Channels < 1 || stream.Channels > 8 {
				item.Issue = "audio_metadata"
				return ErrInvalid
			}
			item.Audio = append(item.Audio, AudioTrack{Index: stream.Index, Codec: codec, SampleRate: int(sampleRate), Channels: stream.Channels})
		}
	}
	if videoCount != 1 || item.VideoCodec == "" {
		item.Issue = "video_streams"
		return ErrInvalid
	}
	if item.Width < 1 || item.Height < 1 || item.Width > MaxDimension || item.Height > MaxDimension {
		item.Issue = "video_dimensions"
		return ErrInvalid
	}
	if item.DurationSeconds <= 0 || item.DurationSeconds > MaxDurationSeconds || item.VideoDurationSeconds > MaxDurationSeconds {
		item.Issue = "video_duration"
		return ErrInvalid
	}
	if item.VideoDurationSeconds == 0 {
		item.VideoDurationSeconds = item.DurationSeconds // Matroska often has only a container duration.
	}
	if item.FPS <= 0 || item.FPS > MaxFPS {
		item.Issue = "video_fps"
		return ErrInvalid
	}
	estimatedBitrate := math.Ceil(float64(item.SizeBytes) * 8 / item.DurationSeconds)
	if estimatedBitrate > MaxBitrate {
		item.Issue = "video_bitrate"
		return ErrInvalid
	}
	item.Bitrate = max(item.Bitrate, int64(estimatedBitrate))
	if item.Bitrate < 1 || item.Bitrate > MaxBitrate {
		item.Issue = "video_bitrate"
		return ErrInvalid
	}
	item.Validated = true
	return nil
}

func positiveFloat(value string) float64 {
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsInf(n, 0) || math.IsNaN(n) || n <= 0 {
		return 0
	}
	return n
}

func positiveInteger(value string) int64 {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

func frameRate(value string) float64 {
	parts := strings.Split(value, "/")
	if len(parts) != 2 {
		return positiveFloat(value)
	}
	numerator, denominator := positiveFloat(parts[0]), positiveFloat(parts[1])
	if numerator == 0 || denominator == 0 {
		return 0
	}
	rate := numerator / denominator
	if math.IsInf(rate, 0) || math.IsNaN(rate) {
		return 0
	}
	return rate
}

func safeCodec(value string) string {
	if len(value) == 0 || len(value) > 32 {
		return ""
	}
	for _, c := range []byte(value) {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return ""
		}
	}
	return value
}
