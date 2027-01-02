//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

const mediaTimeout = 5 * time.Second

type encodingPart struct {
	file         string
	item         config.VirtualItem
	itemIndex    int // One-based playlist slot, zero for non-playlist assets.
	asset        *assets.ProgramAsset
	airtime      *airtime
	start        time.Duration
	length       time.Duration
	available    time.Duration
	sample       time.Duration
	nativeLoop   bool
	continuation bool
	programAt    time.Duration
	frozen       bool
	hold         bool
	revision     uint64
	deadline     time.Time
	window       *config.VirtualWindow
	waiting      <-chan struct{} // automatic backup until a selection changes
	black        bool
	signal       string
	liveCodec    media.Codec
	insert       *insertion
	transition   transition
	occurrence   programOccurrence
	layers       *filter.ProgramLayers
}

func (s *Source) runOnce(ctx context.Context, request *playbackRequest) error {
	path, err := ffmpeginfo.Executable()
	if err != nil {
		return err
	}
	var catalog *assets.Catalog
	if len(s.spec.AssetFiles()) != 0 {
		catalog, err = assets.FromEnvironment()
		if err != nil {
			// A lost mount cannot make a mixed channel lose its cameras.
			if s.spec.EndSource == "" && !slices.ContainsFunc(s.spec.Playlist, func(item config.VirtualItem) bool {
				return item.Source != "" && !item.Disabled
			}) {
				return err
			}
		} else {
			defer catalog.Close()
		}
	}
	muxer, err := media.NewProgramMuxerWithRate(s.videoCodec(), s.audio, s.config.PSMuxRateKbps)
	if err != nil {
		return err
	}
	if s.spec.VideoMode == "copy" {
		return s.copyVideo(ctx, catalog, path, muxer, request.revision)
	}
	if s.spec.Signal != "" {
		part := encodingPart{signal: s.spec.Signal, frozen: true, revision: request.revision}
		if part.signal == "test" {
			return s.encodeAsset(ctx, nil, path, muxer, part)
		}
		return s.repeatStill(ctx, path, "", "", assets.Metadata{}, muxer, part)
	}
	// The unmodified single-file loop needs neither an initial metadata
	// pass nor child restarts at every wrap. FFmpeg loops one decoder.
	if s.spec.EndAction == "loop" && s.spec.File != "" && s.spec.StartMS == 0 && s.spec.DurationMS == 0 &&
		(s.spec.Clock == "shared" || imageFile(s.spec.File)) && !request.pending && !request.held() {
		return s.encodeAsset(ctx, catalog, path, muxer, encodingPart{file: s.spec.File, nativeLoop: true, revision: request.revision})
	}
	return s.runProgram(ctx, catalog, path, muxer, request)
}

func (s *Source) encodeAsset(ctx context.Context, catalog *assets.Catalog, path string, muxer *media.ProgramMuxer, part encodingPart) error {
	if part.item.Source != "" || part.itemIndex == 0 || len(s.spec.Playlist) == 0 {
		return s.encodeWindow(ctx, catalog, path, muxer, part, nil)
	}
	run, spec, release, err := s.programFilters.bind(ctx, &part)
	if err != nil {
		return err
	}
	before := s.frames.Load()
	err = s.encodeWindow(run, catalog, path, muxer, part, spec)
	release()
	if errors.Is(context.Cause(run), errProgramFilterChanged) && ctx.Err() == nil {
		s.restartProgramLayers(part, int64(s.frames.Load()-before))
		return errProgramSuperseded
	}
	return err
}

func (s *Source) encodeWindow(ctx context.Context, catalog *assets.Catalog, path string, muxer *media.ProgramMuxer, part encodingPart, layers *config.Filter) error {
	if part.item.Condition == nil && part.waiting == nil {
		return s.encodeUntil(ctx, catalog, path, muxer, part, layers)
	}
	run, release, err := s.conditions.bind(ctx, part)
	if err != nil {
		return err
	}
	err = s.encodeUntil(run, catalog, path, muxer, part, layers)
	release()
	if errors.Is(context.Cause(run), errProgramWindowChanged) {
		return errProgramWindowChanged
	}
	return err
}

func (s *Source) encodeUntil(ctx context.Context, catalog *assets.Catalog, path string, muxer *media.ProgramMuxer, part encodingPart, layers *config.Filter) error {
	if !part.deadline.IsZero() {
		window, cancel := context.WithDeadline(ctx, part.deadline)
		defer cancel()
		err := s.encodePart(window, catalog, path, muxer, part, layers)
		if ctx.Err() == nil && (errors.Is(window.Err(), context.DeadlineExceeded) || !time.Now().Before(part.deadline)) {
			return errProgramWindowChanged
		}
		return err
	}
	return s.encodePart(ctx, catalog, path, muxer, part, layers)
}

func (s *Source) encodePart(ctx context.Context, catalog *assets.Catalog, path string, muxer *media.ProgramMuxer, part encodingPart, layers *config.Filter) error {
	if part.item.Source != "" {
		live := liveProgram{source: s, catalog: catalog, path: path, muxer: muxer, part: part}
		return live.play(ctx)
	}
	var directory, name string
	var info assets.Metadata
	var err error
	if !part.black && part.signal == "" {
		if catalog == nil {
			return errors.New("local live asset directory unavailable")
		}
		directory, err = os.MkdirTemp("", "streambridge-live-asset-")
		if err != nil {
			return errors.New("cannot create private live asset staging directory")
		}
		defer func() {
			if directory != "" {
				_ = os.RemoveAll(directory)
			}
		}()
		name, info, err = catalog.StageProgramAsset(ctx, part.file, directory, part.asset)
		if err != nil {
			return err
		}
		if err := checkClipCrop(part.item, info); err != nil {
			return err
		}
		if part.airtime != nil {
			part.airtime.staged = time.Now()
		}
		if layers != nil {
			phase := (part.start - time.Duration(part.item.StartMS)*time.Millisecond) * 100 / time.Duration(speedPct(part.item))
			part.layers, err = filter.PrepareProgramLayers(ctx, directory, *layers, s.spec, phase)
			if err != nil {
				return err
			}
			defer part.layers.Close()
		}
	}
	if part.nativeLoop {
		item := config.VirtualItem{File: part.file, Repeat: 1}
		length := time.Second
		if info.Kind == "video" {
			length, err = itemLength(item, info, s.spec.FPS)
			if err != nil {
				return err
			}
		}
		s.setProgram(program{items: []programItem{{item: item, length: length}}, cycle: length, permanent: info.Kind == "image"})
	}
	assetAudio := s.audio != "" && len(info.Audio) > 0 && !part.frozen && !part.layers.MutesAudio()
	if part.item.VolumePct != nil && *part.item.VolumePct == 0 {
		assetAudio = false
	}
	// An unindexed TS seek can start beyond the preceding IDR. For a TS
	// clip that needs seeking, reuse the bounded lossless loop remux to
	// obtain an indexed file. Always read a TS clip at offset zero directly.
	if info.Kind == "video" && (part.nativeLoop || part.start > 0 && strings.HasSuffix(name, ".ts")) {
		if err := assets.NormalizeVideoLoop(ctx, path, directory, name, info, assetAudio); err != nil {
			return err
		}
		name = assets.LoopVideoName
		info.VideoStartSeconds = 0
	}
	if info.Kind == "video" && !part.nativeLoop {
		clip, err := clipSpan(part.item, info, s.spec.FPS)
		if err != nil {
			return err
		}
		// Validate on every start so a smaller replacement cannot turn a
		// seek into playback of a different segment. Round at the output
		// frame grid, allowing its last sample to be at most one tick long.
		step := time.Second / time.Duration(s.spec.FPS)
		inputStep := step * time.Duration(speedPct(part.item)) / 100
		part.available = clip + time.Duration(part.item.StartMS)*time.Millisecond - part.start
		if part.available <= 0 || part.length*time.Duration(speedPct(part.item))/100 > part.available+inputStep {
			return errors.New("virtual video segment changed or exceeds the picture duration")
		}
		part.sample = part.length
		if part.frozen && part.length == 0 {
			// Compile a closed GOP from one paused or ending picture.
			part.sample = step
		}
	}
	if part.signal == "" && part.frozen && part.length == 0 || info.Kind == "image" && part.transition.empty() && !part.layers.Animated() {
		// repeatStill owns the staging directory during compilation and
		// removes it before starting the long-running clock.
		staged := directory
		directory = ""
		return s.repeatStill(ctx, path, staged, name, info, muxer, part)
	}
	args := arguments(s.spec, name, info, s.audio, assetAudio, part)
	var held stillGOP
	if part.hold {
		held.pictures = make([]media.AccessUnit, 0, s.spec.FPS)
	}
	if err := s.streamAsset(ctx, path, directory, args, muxer, part, &held); err != nil || !part.hold {
		return err
	}
	if !held.complete() {
		return errors.New("live asset encoder returned an incomplete ending GOP")
	}
	part.layers.Close()
	if err := os.RemoveAll(directory); err != nil {
		return errors.New("cannot release staged live asset")
	}
	directory = ""
	return s.paceEndingStill(ctx, muxer, part, held.pictures)
}

func (s *Source) streamAsset(ctx context.Context, path, directory string, args []string, muxer *media.ProgramMuxer, part encodingPart, held *stillGOP) error {
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(childCtx, path, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = directory, ffmpeginfo.ChildEnv(), io.Discard
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("cannot open live asset encoder pipe")
	}
	if err := cmd.Start(); err != nil {
		return errors.New("cannot start live asset encoder")
	}
	s.pid.Store(int64(cmd.Process.Pid))
	s.starts.Add(1)
	if !part.continuation {
		s.state.Store(waitingKeyframe)
	}
	waited := false
	defer s.pid.Store(0)
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()
	watchdog := time.AfterFunc(mediaTimeout, cancel)
	defer watchdog.Stop()
	clock := liveClock{source: s, muxer: muxer, continuation: part.continuation, fps: s.spec.FPS, deadline: part.deadline, window: part.window}
	defer clock.close()
	var pictures int64
	lastPicture := frameCount(part.length, s.spec.FPS)
	err = s.readEncoded(out, s.audio, func(unit media.AccessUnit) error {
		if part.hold && unit.IsVideo() && pictures == lastPicture {
			return held.add(unit)
		}
		if err := clock.accept(childCtx, unit, &part); err != nil {
			return err
		}
		if unit.IsVideo() && !clock.wallOrigin.IsZero() {
			s.recordProgramPicture(part, pictures, pictures == 0, part.black)
			if err := part.layers.Refresh(); err != nil {
				return err
			}
			pictures++
			watchdog.Reset(mediaTimeout)
		}
		return nil
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if childCtx.Err() != nil {
		return errMediaClock
	}
	if errors.Is(err, io.EOF) && part.length > 0 {
		waitErr := cmd.Wait()
		waited = true
		if waitErr == nil && pictures > 0 && frameTime(pictures, s.spec.FPS)+time.Microsecond >= part.length {
			return nil
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("live asset encoder stopped unexpectedly")
	}
	return err
}

func arguments(spec config.VirtualSource, name string, info assets.Metadata, audio media.Codec, assetAudio bool, part encodingPart) []string {
	fps := strconv.Itoa(spec.FPS)
	bitrate := strconv.Itoa(spec.BitrateKbps) + "k"
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-max_alloc", "67108864", "-filter_threads", "1"}
	speed := speedPct(part.item)
	var filters []string
	if part.liveCodec != "" {
		args = append(args, "-protocol_whitelist", "pipe", "-format_whitelist", "matroska,webm",
			"-probesize", "32", "-fpsprobesize", "0", "-analyzeduration", "1", "-threads", "1", "-thread_type", "slice",
			"-f", "matroska", "-i", "pipe:0")
		filters = append(filters, "setpts=PTS-STARTPTS", "fps=fps="+fps+":start_time=0")
	} else if part.black || part.signal != "" {
		source := "color=c=black:"
		switch part.signal {
		case "solid":
			source = "color=c=0x" + strings.TrimPrefix(spec.Background, "#") + ":"
		case "bars":
			source = "smptebars="
		case "test":
			source = "testsrc2="
		}
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("%ss=%dx%d:r=%s", source, spec.Width, spec.Height, fps))
	} else if info.Kind == "image" {
		// Read and decode the picture only once. The loop filter repeats its
		// reference, with explicit timestamps even for a one-frame input.
		if part.item.Crop != nil {
			// Older FFmpeg releases ignore EXIF orientation. Use the stored
			// pixel order for cropped stills on every supported release.
			args = append(args, "-noautorotate")
		}
		args = append(args, "-protocol_whitelist", "file", "-format_whitelist", "image2", "-f", "image2",
			"-pattern_type", "none", "-framerate", fps, "-threads", "1", "-i", name)
	} else {
		_, input := assets.VideoInput(name)
		if part.nativeLoop {
			args = append(args, "-stream_loop", "-1")
			filters = append(filters, "fps="+fps)
		} else {
			// Seek to a preceding random-access point, retaining pre-roll.
			// A fractional in-point (e.g. resuming the second copy of a
			// half-speed frame) still needs the picture BEFORE the seek time.
			// Use the same in-point for audio and video, even with a nonzero
			// container start timestamp or a short audio track.
			origin := time.Duration(math.Round(info.VideoStartSeconds*float64(time.Second))) + part.start
			args = append(args, "-copyts", "-itsoffset", seconds(-origin))
			preroll := time.Duration(float64(time.Second) / max(info.FPS, 1))
			if part.start > preroll {
				args = append(args, "-noaccurate_seek", "-seek_timestamp", "1", "-ss", seconds(origin-preroll))
			}
			// At each output tick use the most recent input frame. Allow
			// for one time-base conversion and one microsecond of seek rounding.
			filters = append(filters, "settb=AVTB", fmt.Sprintf("setpts=(PTS-2)*100/%d", speed),
				"fps=fps="+fps+":start_time=0:round=up:eof_action=pass", "trim=duration="+seconds(part.sample))
		}
		args = append(args, "-noautorotate")
		args = append(args, input...)
		switch info.VideoRotation {
		case 90, -270:
			filters = append(filters, "transpose=cclock")
		case -90, 270:
			filters = append(filters, "transpose=clock")
		case 180, -180:
			filters = append(filters, "hflip", "vflip")
		}
	}
	if crop := part.item.Crop; crop != nil {
		// crop silently clamps offsets when a stream changes resolution. A
		// fixed numeric bounds check at filter initialization rejects that
		// rendition instead of sending content outside the selected area.
		filters = append(filters, fmt.Sprintf("crop=w='if(gte(iw,%d)*gte(ih,%d),%d,0)':h=%d:x=%d:y=%d:exact=1",
			crop.X+crop.Width, crop.Y+crop.Height, crop.Width, crop.Height, crop.X, crop.Y))
	}
	switch part.item.Rotate {
	case 90:
		filters = append(filters, "transpose=clock")
	case 180:
		filters = append(filters, "hflip", "vflip")
	case 270:
		filters = append(filters, "transpose=cclock")
	}
	if part.item.Mirror == "horizontal" || part.item.Mirror == "both" {
		filters = append(filters, "hflip")
	}
	if part.item.Mirror == "vertical" || part.item.Mirror == "both" {
		filters = append(filters, "vflip")
	}
	args, nextInput := part.layers.AppendInputs(args)
	if audio != "" && !assetAudio {
		args = append(args, "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono")
	}
	if spec.Fit == "cover" {
		filters = append(filters, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase:force_divisible_by=2:flags=fast_bilinear", spec.Width, spec.Height),
			fmt.Sprintf("crop=%d:%d", spec.Width, spec.Height))
	} else {
		filters = append(filters, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=fast_bilinear", spec.Width, spec.Height),
			fmt.Sprintf("pad=%d:%d:(ow-iw)/2:(oh-ih)/2", spec.Width, spec.Height))
	}
	filters = append(filters, "setsar=1", "format=yuv420p")
	if info.Kind == "image" {
		// Cache the already resized picture, so each repeated frame skips the
		// decode, scale and color conversion work.
		filters = append(filters, "loop=loop=-1:size=1:start=0", "setpts=N/("+fps+"*TB)")
	} else if !part.nativeLoop && !part.black && part.signal == "" && part.liveCodec == "" {
		// Pad up to one missing final sample on an input that ends between
		// output ticks. The output clip still stops at its configured length.
		pad := "tpad=stop_mode=clone:stop=1"
		if part.frozen && part.sample > 0 {
			pad = "tpad=stop_mode=clone:stop=" + fps
		}
		filters = append(filters, pad)
	}
	var before []string
	if part.layers != nil {
		before, filters = filters, nil
		if part.frozen && part.layers.Animated() {
			filters = append(filters, "trim=end_frame=1", "tpad=stop_mode=clone:stop="+fps)
		}
	}
	filters = part.transition.videoFilters(filters, spec.FPS, part.frozen)
	if part.hold {
		// Encode one extra GOP, cloning the already transformed last frame.
		// Playback can pace those packets after releasing the staged asset.
		filters = append(filters, "trim=end_frame="+strconv.FormatInt(frameCount(part.length, spec.FPS), 10),
			"tpad=stop_mode=clone:stop="+fps)
	}
	if part.layers == nil {
		args = append(args, "-map", "0:V:0", "-vf", strings.Join(filters, ","))
	} else {
		args = append(args, "-filter_complex_threads", "1", "-filter_complex", part.layers.Graph(before, filters), "-map", "[final]")
	}
	args = append(args, "-sn", "-dn", "-map_metadata", "-1", "-vsync", "0")
	gop, forceKeyframe := fps, ""
	if part.hold {
		forceKeyframe = "expr:eq(n," + strconv.FormatInt(frameCount(part.length, spec.FPS), 10) + ")"
	}
	if spec.VideoCodec == "h265" {
		// x265 maintains its own pools. Limit both pools and frame threads
		// and keep every random access point independent of the previous GOP.
		params := "pools=none:frame-threads=1:log-level=error:repeat-headers=1:open-gop=0:scenecut=0:info=0"
		if min(spec.Width, spec.Height) < 32 {
			params += ":ctu=16"
		}
		if spec.FPS == 1 {
			// keyint=1 signals a Range Extensions intra-only profile in
			// x265. Force each frame to IDR while retaining Main signaling.
			gop, forceKeyframe = "2", "expr:1"
		}
		args = append(args, "-c:v", "libx265", "-profile:v", "main", "-x265-params", params)
	} else {
		args = append(args, "-c:v", "libx264", "-profile:v", "baseline", "-sc_threshold", "0")
	}
	args = append(args, "-threads:v", "1", "-preset", "ultrafast", "-tune", "zerolatency",
		"-g", gop, "-keyint_min", fps, "-bf", "0", "-b:v", bitrate, "-maxrate", bitrate,
		"-bufsize", bitrate, "-pix_fmt", "yuv420p")
	if forceKeyframe != "" {
		args = append(args, "-force_key_frames", forceKeyframe, "-forced-idr", "1")
	}
	if audio == "" {
		args = append(args, "-an")
	} else {
		track, codec := "0:a:0", "pcm_alaw"
		if !assetAudio {
			track = strconv.Itoa(nextInput) + ":a:0"
		}
		if audio == media.CodecG711U {
			codec = "pcm_mulaw"
		}
		// Both inputs deliver continuous tracks. Give FFmpeg's input
		// scheduler time to deliver reordered pictures before forcing it
		// to flush audio, with a finite cap on the interleave window. The
		// pipe reader paces the stream and watches for video stalls.
		chain := "aresample=8000:async=1:first_pts=0"
		if !part.nativeLoop && assetAudio {
			// Trim before atempo's look-ahead so a fractional final tick
			// never borrows audio from beyond the selected source segment.
			chain += ",atrim=duration=" + seconds(part.available)
			if speed != 100 {
				chain += fmt.Sprintf(",atempo=%.2f", float64(speed)/100)
			}
			if part.item.VolumePct != nil && *part.item.VolumePct != 100 {
				chain += fmt.Sprintf(",volume=%.2f", float64(*part.item.VolumePct)/100)
			}
			chain += ",apad"
			chain = part.transition.audioFilters(chain)
		}
		pack := ",asetnsamples=n=160:p=0"
		if part.hold {
			chain += ",atrim=duration=" + seconds(part.length)
			// The picture grid need not end on a 20 ms audio boundary.
			// Pad the last packet before handing off to the silent GOP.
			pack = ",asetnsamples=n=160:p=1"
		}
		args = append(args, "-map", track, "-af", chain+pack,
			"-ac", "1", "-ar", "8000", "-c:a", codec, "-max_interleave_delta", "4000000")
	}
	if part.length > 0 {
		length := part.length
		if part.hold {
			length += time.Second
		}
		args = append(args, "-t", seconds(length))
	}
	if spec.VideoCodec == "h265" {
		return append(args, "-live", "1", "-write_crc32", "0", "-cluster_time_limit", "0", "-cluster_size_limit", "0",
			"-flush_packets", "1", "-f", "matroska", "pipe:1")
	}
	return append(args, "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "-flush_packets", "1", "-f", "flv", "pipe:1")
}
