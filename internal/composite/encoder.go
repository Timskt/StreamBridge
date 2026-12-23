//go:build !lite && !liteweb

package composite

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func arguments(cfg config.Composite) []string {
	count := len(cfg.Sources)
	sources := uniqueSources(cfg.Sources)
	sourceIndexes := make(map[string]int, len(sources))
	for i, id := range sources {
		sourceIndexes[id] = i
	}
	rows := (count + cfg.Columns - 1) / cfg.Columns
	w, h := (cfg.Width/cfg.Columns)&^1, (cfg.Height/rows)&^1
	// Keep one real picture per time slot. Align tile timestamps before
	// xstack so independent cameras cannot multiply the output frame rate.
	var graph strings.Builder
	positions := make([]string, count)
	tilesBySource := make([][]int, len(sources))
	for tile, id := range cfg.Sources {
		source := sourceIndexes[id]
		tilesBySource[source] = append(tilesBySource[source], tile)
	}
	// Decode each unique TS track once, then branch decoded frames for each
	// independently transformed tile. Repeated source IDs never create
	// duplicate transport tracks or decoder instances.
	for source, tiles := range tilesBySource {
		fmt.Fprintf(&graph, "[0:v:%d]split=%d", source, len(tiles))
		for _, tile := range tiles {
			fmt.Fprintf(&graph, "[raw%d]", tile)
		}
		graph.WriteByte(';')
	}
	for i := range cfg.Sources {
		transform := config.CompositeTile{}.WithDefaults()
		if i < len(cfg.TileTransforms) {
			transform = cfg.TileTransforms[i].WithDefaults()
		}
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
		scaledW := max(2, w*transform.ScalePercent/100) &^ 1
		scaledH := max(2, h*transform.ScalePercent/100) &^ 1
		fmt.Fprintf(&graph, "scale=%d:%d:flags=fast_bilinear:force_original_aspect_ratio=decrease:force_divisible_by=2,", scaledW, scaledH)
		fmt.Fprintf(&graph, "format=yuv420p,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1[v%d];", w, h, i)
		positions[i] = fmt.Sprintf("%d_%d", (i%cfg.Columns)*w, (i/cfg.Columns)*h)
	}
	for i := range cfg.Sources {
		fmt.Fprintf(&graph, "[v%d]", i)
	}
	fmt.Fprintf(&graph, "xstack=inputs=%d:layout=%s:shortest=1:fill=black,pad=%d:%d[out]", count, strings.Join(positions, "|"), cfg.Width, cfg.Height)
	rate := strconv.Itoa(cfg.BitrateKbps) + "k"
	return []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-copyts", "-vsync", "0",
		"-filter_complex_threads", "2", "-protocol_whitelist", "pipe", "-probesize", "2097152", "-fpsprobesize", "0", "-analyzeduration", "1",
		"-threads", "1", "-noautorotate", "-f", "mpegts", "-i", "pipe:0", "-filter_complex", graph.String(),
		"-map", "[out]", "-an", "-sn", "-dn", "-map_metadata", "-1", "-c:v", "libx264", "-threads", "2",
		"-preset", "ultrafast", "-tune", "zerolatency", "-sc_threshold", "0", "-b:v", rate, "-maxrate", rate, "-bufsize", rate,
		"-bf", "0", "-g", strconv.Itoa(cfg.FPS * 2), "-force_key_frames", "expr:gte(t,n_forced*2)", "-forced-idr", "1", "-enc_time_base", "1:1000",
		"-bsf:v", fmt.Sprintf("h264_metadata=tick_rate=%d/1", 2*cfg.FPS), "-flush_packets", "1",
		"-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1"}
}

var errStalled = errors.New("composite input or encoder stalled")

func (s *Source) encode(parent context.Context, cfg config.Composite, first []preroll, frames <-chan picture, pending *picture) error {
	path, err := filter.Executable()
	if err != nil {
		return err
	}
	mux, err := media.NewProgramMuxerWithRate(media.CodecH264, "", cfg.BitrateKbps*11/10+128)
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
	ts, err := newTransport(in, first)
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return errors.New("cannot start composite FFmpeg worker")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Kill a stalled child even when an input write is blocked. A
		// tile stopped mid-GOP must never produce an indefinite freeze.
		watchdog := time.AfterFunc(5*time.Second, func() { cancel(errStalled) })
		defer watchdog.Stop()
		timeline := outputClock{joined: ts.joined, mux: mux, source: s, cfg: cfg}
		err := filter.ReadVideo(out, func(u media.AccessUnit) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			watchdog.Reset(liveTimeout)
			return timeline.publish(u)
		})
		cancel(fmt.Errorf("composite AVC output failed, check FFmpeg xstack and libx264: %w", err))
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
			if err := ts.writeLive(frame); err != nil {
				*pending = frame
				return err
			}
		}
	}
}

type outputClock struct {
	joined          time.Time
	mux             *media.ProgramMuxer
	source          *Source
	cfg             config.Composite
	started         bool
	offset, lastPTS int64
	lastRandom      uint64
}

func (t *outputClock) publish(u media.AccessUnit) error {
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
		s.stats.Video = status.Video{Codec: string(media.CodecH264), Width: sps.Width(), Height: sps.Height(),
			Profile: sps.ProfileIdc, Level: sps.LevelIdc, Depth: sps.BitDepthLumaMinus8 + 8}
		if last, ok := s.output.LastPTS(); ok {
			step := max(int64(1), min(1000, now.Sub(s.lastFrame).Milliseconds()))
			t.offset = last + step*90 - u.PTS90k
		}
		s.output.Flush()
		s.output.SetAudioFormat("", 0, 0)
		u.Discontinuity = true
		t.started = true
	} else if u.PTS90k <= t.lastPTS {
		return errors.New("non-increasing composite timestamp")
	}
	t.lastPTS = u.PTS90k
	u.PTS90k += t.offset
	u.DTS90k = u.PTS90k
	u.Received = captured
	s.output.PublishUnit(u)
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
