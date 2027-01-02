//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

// The parser transfers immutable picture slices. Keep at most one
// second, with the same byte ceiling as a single input access unit.
type stillGOP struct {
	pictures []media.AccessUnit
	bytes    int
}

func (g *stillGOP) add(unit media.AccessUnit) error {
	g.bytes += unit.Size()
	if g.bytes > media.MaxAccessUnitSize || len(g.pictures) == cap(g.pictures) {
		return media.ErrAccessUnitTooLarge
	}
	g.pictures = append(g.pictures, unit)
	return nil
}

func (g *stillGOP) complete() bool {
	return len(g.pictures) > 0 && len(g.pictures) == cap(g.pictures) && g.pictures[0].DecodableKeyframe()
}

// Compile a still or paused sample into a single closed GOP. Release both
// the child and staged asset before pacing the immutable encoded pictures.
func (s *Source) repeatStill(ctx context.Context, path, directory, name string, info assets.Metadata, muxer *media.ProgramMuxer, part encodingPart) error {
	sample := part
	sample.length = time.Second
	sample.nativeLoop = false
	sample.frozen = true
	sample.hold = false
	args := arguments(s.spec, name, info, "", false, sample)
	pictures, err := s.compileSignal(ctx, path, directory, args)
	part.layers.Close()
	if directory != "" {
		if cleanupErr := os.RemoveAll(directory); cleanupErr != nil {
			return errors.New("cannot release staged still picture")
		}
	}
	if err != nil {
		return err
	}
	if err := s.paceStill(ctx, muxer, part, pictures); err != nil || !part.hold {
		return err
	}
	return s.paceEndingStill(ctx, muxer, part, pictures)
}

func (s *Source) paceEndingStill(ctx context.Context, muxer *media.ProgramMuxer, part encodingPart, pictures []media.AccessUnit) error {
	part.airtime = nil // a held final picture is not another scheduled opening
	part.programAt += part.length
	part.length, part.hold, part.frozen, part.continuation = 0, false, true, true
	s.programPosition.Store(int64(part.programAt))
	if s.spec.Clock == "resume" {
		s.progress.Store(int64(part.programAt))
	}
	return s.paceStill(ctx, muxer, part, pictures)
}

func (s *Source) paceStill(ctx context.Context, muxer *media.ProgramMuxer, part encodingPart, pictures []media.AccessUnit) error {
	l := liveProgram{source: s, muxer: muxer, part: part, total: frameCount(part.length, s.spec.FPS)}
	output := l.newOutput(nil)
	defer output.clock.close()
	for {
		for _, picture := range pictures {
			if err := output.write(ctx, picture); err != nil {
				if errors.Is(err, errLiveItemComplete) {
					return nil
				}
				return err
			}
		}
	}
}

func silentPacket(codec media.Codec) media.AccessUnit {
	if codec == "" {
		return media.AccessUnit{}
	}
	value := byte(0xd5)
	if codec == media.CodecG711U {
		value = 0xff
	}
	return media.AccessUnit{Codec: codec, Payload: bytes.Repeat([]byte{value}, 160)}
}

func (s *Source) compileSignal(ctx context.Context, path, directory string, args []string) ([]media.AccessUnit, error) {
	ctx, cancel := context.WithTimeout(ctx, mediaTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = directory, ffmpeginfo.ChildEnv(), io.Discard
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.New("cannot open test signal pipe")
	}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("cannot start test signal encoder")
	}
	s.pid.Store(int64(cmd.Process.Pid))
	defer s.pid.Store(0)
	s.starts.Add(1)
	s.state.Store(waitingKeyframe)
	gop := stillGOP{pictures: make([]media.AccessUnit, 0, s.spec.FPS)}
	err = s.readEncoded(out, "", gop.add)
	if !errors.Is(err, io.EOF) {
		cancel()
		_ = cmd.Wait()
		return nil, err
	}
	if err := cmd.Wait(); err != nil || !gop.complete() {
		return nil, errors.New("test signal encoder returned an incomplete GOP")
	}
	return gop.pictures, nil
}
