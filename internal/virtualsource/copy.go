//go:build !lite && !liteweb

package virtualsource

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/media"
)

var (
	errCopyFormat = errors.New("video_mode copy requires matching constant-rate progressive 8-bit 4:2:0 H.264 or H.265 without B frames, starting with an IDR")
	errCopyAudio  = errors.New("video_mode copy requires the requested G.711 codec on the first input track, mono 8 kHz, aligned to the video loop")
)

// ValidateCopy is the metadata check used both at preflight and after staging.
// The remux pass also checks every timestamp, parameter set and access unit
// before the first picture becomes visible to a viewer.
func ValidateCopy(spec config.VirtualSource, info assets.Metadata) error {
	codec := "h264"
	if spec.VideoCodec == "h265" {
		codec = "hevc"
	}
	if spec.VideoMode != "copy" || !info.Validated || info.Kind != "video" || info.VideoCodec != codec || info.VideoRotation != 0 || info.HasBFrames != 0 ||
		info.Width <= 0 || info.Height <= 0 || info.FPS < 1 || info.FPS > 30 || math.Trunc(info.FPS) != info.FPS {
		return errCopyFormat
	}
	if spec.Width != 0 && spec.Width != info.Width || spec.Height != 0 && spec.Height != info.Height ||
		spec.FPS != 0 && spec.FPS != int(info.FPS) {
		return errors.New("video_mode copy requires width, height and fps to match the original or be omitted")
	}
	if audio := programAudio(spec.Audio); audio != "" {
		codec := "pcm_alaw"
		if audio == media.CodecG711U {
			codec = "pcm_mulaw"
		}
		if len(info.Audio) == 0 || info.Audio[0].Codec != codec || info.Audio[0].SampleRate != 8000 || info.Audio[0].Channels != 1 {
			return errCopyAudio
		}
	}
	spec.Width, spec.Height, spec.FPS = info.Width, info.Height, int(info.FPS)
	return spec.Validate()
}

func (s *Source) copyVideo(ctx context.Context, catalog *assets.Catalog, executable string, muxer *media.ProgramMuxer, revision uint64) error {
	dir, err := os.MkdirTemp("", "streambridge-live-asset-")
	if err != nil {
		return errors.New("cannot create private live asset staging directory")
	}
	defer os.RemoveAll(dir)
	name, info, err := catalog.StageLive(ctx, s.spec.File, dir)
	if err != nil {
		return err
	}
	if err := ValidateCopy(s.spec, info); err != nil {
		return err
	}
	// Keep a seekable, validated stream of compressed tags on disk. The
	// remuxer exits before playback and is never restarted on loop wraps.
	file, err := os.OpenFile(filepath.Join(dir, "video.copy"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create private stream copy")
	}
	defer file.Close()
	pictures, err := remuxCopy(ctx, executable, dir, name, s.spec, info, file)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		return errors.New("cannot clean up staged video after remux")
	}
	fps := int64(info.FPS)
	length := frameTime(pictures, int(fps))
	item := config.VirtualItem{File: s.spec.File, Repeat: 1}
	s.setProgram(program{items: []programItem{{item: item, length: length}}, cycle: length})
	s.copyStarts.Add(1)
	s.state.Store(waitingKeyframe)
	clock := liveClock{source: s, muxer: muxer, fps: int(fps)}
	defer clock.close()
	// Both demuxers reuse an existing reader of this size. Short loops
	// would otherwise allocate a fresh block on each turn.
	reader := bufio.NewReaderSize(file, 32<<10)
	var total int64
	for ctx.Err() == nil {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return errors.New("cannot rewind private stream copy")
		}
		var index, samples int64
		loopPTS := total * 90000 / fps
		reader.Reset(file)
		err := s.readEncoded(reader, s.audio, func(unit media.AccessUnit) error {
			// Anchor each track to the exact video grid. Repeating the
			// stored container's millisecond duration would drift.
			if unit.IsAudio() {
				unit.PTS90k = loopPTS + samples*90000/8000
				samples += int64(len(unit.Payload))
			} else {
				unit.PTS90k = total * 90000 / fps
			}
			unit.DTS90k = unit.PTS90k
			if err := clock.accept(ctx, unit, nil); err != nil {
				return err
			}
			if unit.IsVideo() {
				s.programPosition.Store(int64(frameTime(index, int(fps))))
				if total == 0 {
					s.acknowledgePlayback(revision)
				}
				index++
				total++
			}
			return nil
		})
		if !errors.Is(err, io.EOF) {
			if _, ok := errors.AsType[*os.PathError](err); ok {
				return errors.New("cannot read private stream copy")
			}
			return err
		}
		if index != pictures {
			return errors.New("incomplete private stream copy")
		}
	}
	return ctx.Err()
}

// ValidateCopyStream verifies every compressed access unit before a staged
// file is published for direct playback. No decoded frames are retained.
func ValidateCopyStream(ctx context.Context, executable, dir, name string, spec config.VirtualSource, info assets.Metadata) (int64, error) {
	if err := ValidateCopy(spec, info); err != nil {
		return 0, err
	}
	return remuxCopy(ctx, executable, dir, name, spec, info, io.Discard)
}

func remuxCopy(parent context.Context, executable, dir, name string, spec config.VirtualSource, info assets.Metadata, dst io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	_, input := assets.VideoInput(name)
	args := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-max_alloc", "67108864", "-noautorotate"}, input...)
	args = append(args, "-map", "0:V:0", "-sn", "-dn", "-map_metadata", "-1", "-c:v", "copy")
	audio := programAudio(spec.Audio)
	if audio == "" {
		args = append(args, "-an")
	} else {
		args = append(args, "-map", "0:a:0", "-c:a", "copy")
	}
	read := ffmpeginfo.ReadFLV
	if spec.VideoCodec == "h265" {
		read = readHEVC
		args = append(args, "-bsf:v", "hevc_mp4toannexb", "-live", "1", "-write_crc32", "0", "-cluster_time_limit", "0", "-cluster_size_limit", "0", "-f", "matroska")
	} else {
		args = append(args, "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "-f", "flv")
	}
	args = append(args, "-flush_packets", "1", "pipe:1")
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = dir, ffmpeginfo.ChildEnv(), io.Discard
	cmd.WaitDelay = 250 * time.Millisecond
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return 0, errors.New("cannot start video remuxer")
	}
	// The source can be large. Verify one AU at a time and keep only
	// compressed bytes, never the entire file or a map of decoded frames.
	limited := &io.LimitedReader{R: pipe, N: assets.MaxVideoBytes + (8 << 20)}
	fps := int64(info.FPS)
	var count, first, samples int64
	err = read(io.TeeReader(limited, dst), audio, func(u media.AccessUnit) error {
		if u.IsAudio() {
			if count == 0 || samples >= assets.MaxDurationSeconds*8000 {
				return errCopyAudio
			}
			if delta := u.PTS90k - first - samples*90000/8000; delta < -90 || delta > 90 {
				return errCopyAudio
			}
			samples += int64(len(u.Payload))
			return nil
		}
		if count == 0 {
			if !u.Random {
				return errCopyFormat
			}
			first = u.PTS90k
		}
		if count >= assets.MaxDurationSeconds*fps || u.Size() > media.MaxAccessUnitSize {
			return errCopyFormat
		}
		if delta := u.PTS90k - first - count*90000/fps; delta < -90 || delta > 90 {
			return errCopyFormat
		}
		if !validCopyPicture(u, info) {
			return errCopyFormat
		}
		count++
		return nil
	})
	if !errors.Is(err, io.EOF) || limited.N == 0 {
		cancel()
	}
	waitErr := cmd.Wait()
	if parent.Err() != nil {
		return 0, parent.Err()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 0, errors.New("video remux exceeded its time limit")
	}
	if limited.N == 0 {
		return 0, errors.New("private stream copy exceeds staging limit")
	}
	if errors.Is(err, errCopyAudio) {
		return 0, errCopyAudio
	}
	if errors.Is(err, ffmpeginfo.ErrFLV) || errors.Is(err, errHEVCStream) || errors.Is(err, errCopyFormat) || count == 0 {
		return 0, errCopyFormat
	}
	if waitErr != nil || !errors.Is(err, io.EOF) {
		return 0, errors.New("cannot validate or store private stream copy")
	}
	// A fractional frame duration can end between two samples. Keep the
	// nearest one; the next turn reanchors to the exact video clock.
	if audio != "" && (samples == 0 || samples < count*8000/fps || samples > (count*8000+fps-1)/fps) {
		return 0, errCopyAudio
	}
	return count, nil
}

func validCopyPicture(unit media.AccessUnit, info assets.Metadata) bool {
	if unit.Random && !unit.DecodableKeyframe() {
		return false
	}
	if unit.Codec == media.CodecH265 {
		for _, nalu := range unit.NALUs {
			if nalu[0]>>1&63 != 33 {
				continue
			}
			var sps h265.SPS
			if sps.Unmarshal(nalu) != nil || sps.ChromaFormatIdc != 1 || sps.BitDepthChromaMinus8 != 0 ||
				sps.BitDepthLumaMinus8 != 0 || sps.Width() != info.Width || sps.Height() != info.Height ||
				sps.ProfileTierLevel.GeneralInterlacedSourceFlag || sps.VUI != nil && sps.VUI.FieldSeqFlag ||
				slices.ContainsFunc(sps.MaxNumReorderPics, func(reorder uint32) bool { return reorder != 0 }) {
				return false
			}
		}
		return true
	}
	if !unit.Random {
		return true
	}
	var sps h264.SPS
	return sps.Unmarshal(unit.NALUs[0]) == nil && sps.ChromaFormatIdc == 1 && sps.FrameMbsOnlyFlag &&
		sps.BitDepthChromaMinus8 == 0 && sps.BitDepthLumaMinus8 == 0 && sps.Width() == info.Width && sps.Height() == info.Height
}
