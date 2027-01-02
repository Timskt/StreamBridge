//go:build !lite && !liteweb

package assets

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"streambridge/internal/ffmpeginfo"
)

const LoopVideoName = "loop.mkv"

// NormalizeVideoLoop prepares a validated video relative to its private
// staging directory. FFmpeg 4.x derives seek offsets from audio length, so
// the normalized container carries PCM padded or trimmed to the picture's
// duration. The compressed video is copied, with normalized timestamps.
// The original staged file is removed only after normalization succeeds.
func NormalizeVideoLoop(ctx context.Context, executable, directory, name string, info Metadata, withAudio bool) error {
	if !info.Validated || info.Kind != "video" || !validName(name) || name == LoopVideoName {
		return ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// The owning worker removes the directory on exit. Clean up partial
	// files immediately as well so a failed normalization leaves no copy.
	destination := filepath.Join(directory, LoopVideoName)
	completed := false
	defer func() {
		if !completed {
			_ = os.Remove(destination)
		}
	}()
	_, input := VideoInput(name)
	args := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-filter_threads", "1", "-copyts", "-noautorotate",
		"-itsoffset", fmt.Sprintf("%.9f", -info.VideoStartSeconds)}, input...)
	args = append(args, "-map", "0:V:0", "-sn", "-dn", "-map_metadata", "-1", "-c:v", "copy", "-avoid_negative_ts", "disabled")
	if withAudio {
		// Matroska uses a millisecond time base. Round up to that tick so
		// early audio EOF never advances the loop by less than one picture.
		// Packetize at 20 ms, allowing a shorter final packet in the file.
		ms := int64(math.Ceil(info.VideoDurationSeconds * 1000))
		chain := fmt.Sprintf("aresample=8000:async=1:first_pts=0,apad=whole_len=%d,atrim=end_sample=%d,asetnsamples=n=%d:p=0",
			ms*8, ms*8, 160)
		args = append(args, "-map", "0:a:0", "-af", chain, "-ar", "8000", "-ac", "1", "-c:a", "pcm_s16le")
	} else {
		args = append(args, "-an")
	}
	const limit = int64(MaxVideoBytes + (24 << 20)) // includes up to ten minutes of mono PCM and mux overhead
	args = append(args, "-fs", fmt.Sprint(limit), "-f", "matroska", LoopVideoName)
	// -copyts is needed for input-relative audio trim. Preserve the negative
	// video DTS of B frames so the muxer can align the picture's PTS at zero.
	command := exec.CommandContext(ctx, executable, args...)
	command.Dir, command.Env = directory, ffmpeginfo.ChildEnv()
	command.WaitDelay = 250 * time.Millisecond
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("video loop asset normalization failed")
	}
	file, err := os.Stat(destination)
	if err != nil || file.Size() < 1 || file.Size() >= limit {
		return errors.New("video loop asset exceeds staging limit or is empty")
	}
	// The worker only opens the normalized copy from here onward.
	if err := os.Remove(filepath.Join(directory, name)); err != nil {
		return errors.New("video loop staging cleanup failed")
	}
	completed = true
	return nil
}
