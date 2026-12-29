//go:build !lite && !liteweb

package composite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

type tilePosition struct {
	x, y, width, height int
}

func evenPercent(pixels, percent int) int { return (pixels * percent / 100) &^ 1 }

func arguments(cfg config.Composite) []string {
	count := len(cfg.Sources)
	_, tilesByTrack := compositeTracks(cfg)
	rows := (count + cfg.Columns - 1) / cfg.Columns
	w, h := (cfg.Width/cfg.Columns)&^1, (cfg.Height/rows)&^1
	// Keep one real picture per time slot. Align tile timestamps before
	// xstack so independent cameras cannot multiply the output frame rate.
	var graph strings.Builder
	positions := make([]tilePosition, count)
	// Each distinct camera and offset shares its decoder and source-space
	// masks across tiles. Mask before cropping or any desired color change.
	for track, tiles := range tilesByTrack {
		fmt.Fprintf(&graph, "[0:v:%d]", track)
		for _, mask := range cfg.Tile(tiles[0]).PrivacyMasks {
			x, y := mask.XPercent, mask.YPercent
			// Round outwards to include all chroma samples at the boundaries.
			fmt.Fprintf(&graph, "drawbox=x='floor(iw*%d/200)*2':y='floor(ih*%d/200)*2':w='max(2,ceil(iw*%d/200)*2-x)':h='max(2,ceil(ih*%d/200)*2-y)':color=black:t=fill,", x, y, x+mask.WidthPercent, y+mask.HeightPercent)
		}
		fmt.Fprintf(&graph, "split=%d", len(tiles))
		for _, tile := range tiles {
			fmt.Fprintf(&graph, "[raw%d]", tile)
		}
		graph.WriteByte(';')
	}
	for i := range cfg.Sources {
		transform := cfg.Tile(i)
		position := tilePosition{x: (i % cfg.Columns) * w, y: (i / cfg.Columns) * h, width: w, height: h}
		if cfg.Layout == "free" {
			position = tilePosition{
				x: evenPercent(cfg.Width, transform.XPercent), y: evenPercent(cfg.Height, transform.YPercent),
				width: evenPercent(cfg.Width, transform.WidthPercent), height: evenPercent(cfg.Height, transform.HeightPercent),
			}
		}
		positions[i] = position
		fmt.Fprintf(&graph, "[raw%d]settb=1/90000,trim=start_pts=%d,setpts=PTS-%d,", i, startPTS, startPTS)
		fmt.Fprintf(&graph, "select='isnan(prev_selected_t)+gt(floor((t+0.001)*%d),floor((prev_selected_t+0.001)*%d))',", cfg.FPS, cfg.FPS)
		fmt.Fprintf(&graph, "setpts=floor((T+0.001)*%d)/(%d*TB),", cfg.FPS, cfg.FPS)
		if transform.CropXPercent != 0 || transform.CropYPercent != 0 || transform.CropWidthPercent != 100 || transform.CropHeightPercent != 100 {
			x, y := float64(transform.CropXPercent)/100, float64(transform.CropYPercent)/100
			cropW, cropH := float64(transform.CropWidthPercent)/100, float64(transform.CropHeightPercent)/100
			fmt.Fprintf(&graph, "crop=w='max(2,trunc(iw*%.2f/2)*2)':h='max(2,trunc(ih*%.2f/2)*2)':x='trunc(iw*%.2f/2)*2':y='trunc(ih*%.2f/2)*2',", cropW, cropH, x, y)
		}
		switch transform.Rotation {
		case 90:
			graph.WriteString("transpose=clock,")
		case 180:
			graph.WriteString("hflip,vflip,")
		case 270:
			graph.WriteString("transpose=cclock,")
		}
		if transform.MirrorHorizontal {
			graph.WriteString("hflip,")
		}
		if transform.MirrorVertical {
			graph.WriteString("vflip,")
		}
		if transform.Brightness != 0 || transform.Contrast != 0 || transform.Saturation != 0 {
			fmt.Fprintf(&graph, "eq=brightness=%.6f:contrast=%.6f:saturation=%.6f,", transform.Brightness, 1+transform.Contrast, 1+transform.Saturation)
		}
		scaledW := max(2, evenPercent(position.width, transform.ScalePercent))
		scaledH := max(2, evenPercent(position.height, transform.ScalePercent))
		fmt.Fprintf(&graph, "scale=%d:%d:flags=fast_bilinear:force_original_aspect_ratio=decrease:force_divisible_by=2,", scaledW, scaledH)
		fmt.Fprintf(&graph, "format=yuv420p,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1[v%d];", position.width, position.height, i)
	}
	if cfg.Layout == "free" {
		fmt.Fprintf(&graph, "[v0]pad=%d:%d:%d:%d:black[canvas0];", cfg.Width, cfg.Height, positions[0].x, positions[0].y)
		for i, position := range positions[1:] {
			index := i + 1
			label := fmt.Sprintf("[canvas%d];", index)
			if index == count-1 {
				label = "[out]"
			}
			fmt.Fprintf(&graph, "[canvas%d][v%d]overlay=x=%d:y=%d:shortest=1%s", i, index, position.x, position.y, label)
		}
	} else {
		layout := make([]string, count)
		for i, position := range positions {
			fmt.Fprintf(&graph, "[v%d]", i)
			layout[i] = fmt.Sprintf("%d_%d", position.x, position.y)
		}
		fmt.Fprintf(&graph, "xstack=inputs=%d:layout=%s:shortest=1:fill=black,pad=%d:%d[out]", count, strings.Join(layout, "|"), cfg.Width, cfg.Height)
	}
	rate := strconv.Itoa(cfg.BitrateKbps) + "k"
	// The graph selects timestamped pictures and can leave empty time slots.
	// Give x264 the nominal rate for VBV without asking FFmpeg to fill gaps.
	// Otherwise newer FFmpeg versions use the encoder time base to guess the rate.
	encoderFPS := fmt.Sprintf("fps=%d/1", cfg.FPS)
	return []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-copyts", "-vsync", "0",
		"-filter_complex_threads", "2", "-protocol_whitelist", "pipe", "-probesize", "2097152", "-fpsprobesize", "0", "-analyzeduration", "1",
		"-threads", "1", "-noautorotate", "-f", "mpegts", "-i", "pipe:0", "-filter_complex", graph.String(),
		"-map", "[out]", "-an", "-sn", "-dn", "-map_metadata", "-1", "-c:v", "libx264", "-threads", "2",
		"-preset", "ultrafast", "-tune", "zerolatency", "-sc_threshold", "0", "-b:v", rate, "-maxrate", rate, "-bufsize", rate,
		"-x264-params", encoderFPS, "-bf", "0", "-g", strconv.Itoa(cfg.FPS * 2), "-force_key_frames", "expr:gte(t,n_forced*2)", "-forced-idr", "1", "-enc_time_base", "1:1000",
		"-bsf:v", fmt.Sprintf("h264_metadata=tick_rate=%d/1", 2*cfg.FPS), "-flush_packets", "1",
		"-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1"}
}

var errStalled = errors.New("composite input or encoder stalled")

func (s *Source) encode(parent context.Context, cfg config.Composite, first []preroll, frames <-chan picture, audioIndex int, audioCodec media.Codec, pending *picture) error {
	path, err := filter.Executable()
	if err != nil {
		return err
	}
	mux, err := media.NewProgramMuxerWithRate(media.CodecH264, audioCodec, cfg.BitrateKbps*11/10+128)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	cmd := exec.CommandContext(ctx, path, arguments(cfg)...)
	cmd.Env = filter.ChildEnv()
	in, err := cmd.StdinPipe()
	if err != nil {
		return errors.New("composite input pipe unavailable")
	}
	defer in.Close()
	tracks, _ := compositeTracks(cfg)
	ts, err := newTransport(in, first, tracks)
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return errors.New("cannot start composite FFmpeg worker")
	}
	timeline := &outputClock{joined: ts.joined, mux: mux, source: s, cfg: cfg, audioCodec: audioCodec}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Kill a stalled child even when an input write is blocked. A
		// tile stopped mid-GOP must never produce an indefinite freeze.
		watchdog := time.AfterFunc(5*time.Second, func() { cancel(errStalled) })
		defer watchdog.Stop()
		err := filter.ReadVideo(out, func(u media.AccessUnit) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			watchdog.Reset(liveTimeout)
			return timeline.publish(u)
		})
		cancel(fmt.Errorf("composite AVC output failed, check FFmpeg layout filters and libx264: %w", err))
	}()
	defer func() {
		cancel(nil)
		<-done
		cmd.Wait()
	}()
	// Start every decoder before supplying the remainder of its GOP.
	for i, g := range first {
		if err := ts.write(i, g.units[0]); err != nil {
			return err
		}
	}
	for i, g := range first {
		for _, u := range g.units[1:] {
			if err := ts.write(i, u); err != nil {
				return err
			}
		}
		first[i] = preroll{}
	}
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case frame := <-frames:
			if frame.unit.IsAudio() {
				if audioIndex < 0 || frame.index != audioIndex {
					continue
				}
				if frame.unit.Codec != audioCodec {
					*pending = frame
					return fmt.Errorf("%w: selected audio changed codec from %s to %s", errDiscontinuity, audioCodec, frame.unit.Codec)
				}
				if err := timeline.publishAudio(frame.unit); err != nil {
					return err
				}
				continue
			}
			if err := ts.writeLive(frame); err != nil {
				*pending = frame
				return fmt.Errorf("composite video input write: %w", err)
			}
		}
	}
}

type outputClock struct {
	mu              sync.Mutex
	joined          time.Time
	mux             *media.ProgramMuxer
	source          *Source
	cfg             config.Composite
	audioCodec      media.Codec
	audioBasePTS    int64
	audioBaseSet    bool
	lastAudioPTS    int64
	hasAudioPTS     bool
	started         bool
	offset, lastPTS int64
	lastRandom      uint64
}

func (t *outputClock) publish(u media.AccessUnit) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	captured := t.joined.Add(time.Duration(u.PTS90k/90) * time.Millisecond)
	if time.Since(captured) > liveTimeout {
		return errStalled
	}
	s := t.source
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !t.started {
		var sps h264.SPS
		if !u.Random || len(u.NALUs) < 3 || sps.Unmarshal(u.NALUs[0]) != nil || sps.Width() != t.cfg.Width || sps.Height() != t.cfg.Height {
			return errors.New("invalid initial composite keyframe")
		}
		s.stats.Video = status.Video{Codec: string(media.CodecH264), CodecParameter: media.VideoCodecParameter(media.CodecH264, u.NALUs[0]), Width: sps.Width(), Height: sps.Height(),
			Profile: sps.ProfileIdc, Level: sps.LevelIdc, Depth: sps.BitDepthLumaMinus8 + 8}
		if last, ok := s.output.LastPTS(); ok {
			step := max(int64(1), min(1000, now.Sub(s.lastFrame).Milliseconds()))
			t.offset = last + step*90 - u.PTS90k
		}
		s.output.Flush()
		s.output.SetAudioFormat(t.audioCodec, 8000, 1)
		u.Discontinuity = true
		t.started = true
	} else if u.PTS90k <= t.lastPTS {
		return errors.New("non-increasing composite timestamp")
	}
	t.lastPTS = u.PTS90k
	u.PTS90k += t.offset
	u.DTS90k = u.PTS90k
	u.Received = captured
	if err := s.output.PublishUnit(u); err != nil {
		return err
	}
	if s.output.PSActive() {
		if err := t.mux.MuxAndPublish(u, s.output); err != nil {
			return err
		}
	}
	s.stats.State = "streaming"
	s.stats.VideoFrames++
	if u.Random {
		if t.lastRandom > 0 {
			s.stats.GOP = s.stats.VideoFrames - t.lastRandom
		}
		t.lastRandom = s.stats.VideoFrames
	}
	s.stats.PTS90k = u.PTS90k
	for _, nalu := range u.NALUs {
		s.stats.Bytes += uint64(len(nalu))
	}
	if !s.lastFrame.IsZero() && !u.Discontinuity {
		s.stats.MaxInputGapMS = max(s.stats.MaxInputGapMS, now.Sub(s.lastFrame).Milliseconds())
	}
	s.lastFrame = now
	return nil
}

// publishAudio keeps one selected camera's G.711 access units on the shared
// output timeline. They bypass FFmpeg because the composite worker transforms
// video only. A delayed encoder never sends negative pre-roll or audio older
// than the bounded video timeline window. Audio recovery drops only audio.
func (t *outputClock) publishAudio(unit media.AccessUnit) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started || t.audioCodec == "" || unit.Codec != t.audioCodec || len(unit.Payload) == 0 {
		return nil
	}
	if unit.Received.IsZero() {
		unit.Received = time.Now()
	}
	if !t.audioBaseSet {
		// Establish the audio RTP clock against the same common capture instant
		// used to align the independent video clocks. The first available packet
		// may arrive after or before the joined IDR.
		t.audioBasePTS = unit.PTS90k + t.joined.Sub(unit.Received).Milliseconds()*90
		t.audioBaseSet = true
	}
	pts := unit.PTS90k - t.audioBasePTS + t.offset
	if pts < 0 {
		return nil
	}
	s := t.source
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.output.LastPTS(); ok && pts+9000 < last {
		return nil
	}
	if t.hasAudioPTS && pts <= t.lastAudioPTS {
		return nil // audio loss/reordering must not tear down the video worker
	}
	unit.PTS90k = pts
	unit.DTS90k = pts
	unit.Discontinuity = false
	unit.Payload = bytes.Clone(unit.Payload) // the input subscriber releases its unit after forwarding
	if err := s.output.PublishUnit(unit); err != nil {
		return nil // an invalid audio unit cannot stop the composite video worker
	}
	if s.output.PSActive() {
		if err := t.mux.MuxAndPublish(unit, s.output); err != nil {
			return nil // audio-only failure cannot stop the composite video
		}
	}
	t.lastAudioPTS, t.hasAudioPTS = pts, true
	return nil
}
