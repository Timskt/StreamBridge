//go:build !lite && !liteweb

package composite

import (
	"bufio"
	"context"
	"errors"
	"io"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"

	"streambridge/internal/filter"
	"streambridge/internal/media"
)

const (
	joinTimeout = 30 * time.Second
	liveTimeout = 3 * time.Second
	// Leave room for negative decode timestamps and the earlier TS PCR.
	startPTS = int64((joinTimeout/time.Second + 5) * 90000)
)

var errDiscontinuity = errors.New("composite camera discontinuity")

type preroll struct {
	units []media.AccessUnit
	bytes int
}

// Cameras rarely send IDRs together. Keep at most one bounded compressed
// GOP per camera, then trim the leading pictures before scaling. The first
// camera does not have to open a second connection or wait for another IDR.
func initialPictures(ctx context.Context, frames <-chan picture, tracks []viewTrack, inputs map[string]*media.Fanout, pending picture) ([]preroll, error) {
	var maxDelay time.Duration
	for _, track := range tracks {
		maxDelay = max(maxDelay, track.delay)
	}
	deadline := time.NewTimer(joinTimeout + maxDelay)
	defer deadline.Stop()
	first := make([]preroll, len(tracks))
	ready := 0
	if pending.unit.Random && pending.unit.IsVideo() {
		first[pending.index].append(pending.unit)
		ready++
	}
	for ready < len(first) {
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-deadline.C:
			return nil, errors.New("composite timed out waiting for keyframes")
		case f := <-frames:
			u := f.unit
			// Audio before all video IDRs are aligned is not stored in the
			// compressed GOP buffers. The selected source resumes after the
			// worker starts, so video startup remains independent of audio.
			if u.IsAudio() {
				continue
			}
			g := &first[f.index]
			if len(g.units) > 0 && (u.Random || u.Discontinuity || u.Codec != g.units[0].Codec) {
				*g = preroll{}
				ready--
			}
			if len(g.units) == 0 {
				if !u.IsVideo() || !u.Random {
					continue
				}
				ready++
			}
			g.append(u)
			if len(g.units) > 256 || g.bytes > h264.MaxAccessUnitSize {
				*g = preroll{}
				ready--
				inputs[tracks[f.index].source].RequestKeyframe()
			}
		}
	}
	return first, nil
}

func (g *preroll) append(u media.AccessUnit) {
	for _, nalu := range u.NALUs {
		g.bytes += len(nalu)
	}
	g.units = append(g.units, u)
}

type camera struct {
	codec            media.Codec
	width, height    int
	basePTS, lastDTS int64
	lastArrival      time.Time
}

type transport struct {
	packetizer mpegts.Writer
	pipe       *bufio.Writer
	joined     time.Time
	cameras    []camera
}

// A single anonymous stdin carries independent H.264 and HEVC tracks. No
// named pipe, loopback listener or temporary media file is needed on Windows.
func newTransport(in io.Writer, first []preroll, tracks []viewTrack) (*transport, error) {
	t := &transport{pipe: bufio.NewWriterSize(in, 32<<10), cameras: make([]camera, len(first))}
	t.packetizer.W = t.pipe
	for _, g := range first {
		if last := g.units[len(g.units)-1].Received; last.After(t.joined) {
			t.joined = last
		}
	}
	basePTS := make(map[string]int64, len(first))
	for i, g := range first {
		u := g.units[0]
		var codec codecs.Codec = &codecs.H264{}
		if u.Codec == media.CodecH265 {
			codec = &codecs.H265{}
		}
		t.packetizer.Tracks = append(t.packetizer.Tracks, &mpegts.Track{Codec: codec})
		// Translate independent RTP clocks to the first common capture
		// instant without destroying the source's PTS/DTS reordering.
		track := tracks[i]
		base, ok := basePTS[track.source]
		if !ok {
			base = u.PTS90k + t.joined.Sub(u.Received.Add(-track.delay)).Microseconds()*9/100
			basePTS[track.source] = base
		}
		t.cameras[i] = camera{codec: u.Codec, basePTS: base - track.delay.Milliseconds()*90}
	}
	if err := t.packetizer.Initialize(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *transport) write(i int, u media.AccessUnit) error {
	c := &t.cameras[i]
	if u.Codec != c.codec || c.width != 0 && (u.Discontinuity || u.DTS90k < c.lastDTS) {
		return errDiscontinuity
	}
	w, h, err := filter.VideoDimensions(u, c.width, c.height)
	if err != nil || w > 4096 || h > 4096 || w*h > 4096*2304 || len(u.NALUs) == 0 {
		return errors.New("invalid composite input or resolution above 4K")
	}
	if c.width != 0 && (c.width != w || c.height != h) {
		return errDiscontinuity
	}
	// A jump in a camera clock must not cause FFmpeg to queue unbounded
	// pictures or generate a burst of duplicates on the other tiles.
	skew := u.PTS90k - c.basePTS - u.Received.Sub(t.joined).Milliseconds()*90
	const maxSkew = int64(liveTimeout / time.Second * 90000)
	if skew < -maxSkew || skew > maxSkew {
		return errDiscontinuity
	}
	c.width, c.height = w, h
	c.lastDTS, c.lastArrival = u.DTS90k, u.Received
	pts, dts := startPTS+u.PTS90k-c.basePTS, startPTS+u.DTS90k-c.basePTS
	track := t.packetizer.Tracks[i]
	if u.Codec == media.CodecH265 {
		err = t.packetizer.WriteH265(track, pts, dts, u.NALUs)
	} else {
		err = t.packetizer.WriteH264(track, pts, dts, u.NALUs)
	}
	if err != nil {
		return err
	}
	return t.pipe.Flush()
}

// Bound the distance any decoder can get ahead of a stalled tile, even
// while older buffered pictures are still leaving the encoder.
func (t *transport) writeLive(frame picture) error {
	now := time.Now()
	if now.Sub(frame.unit.Received) > liveTimeout {
		return errStalled
	}
	for _, c := range t.cameras {
		if now.Sub(c.lastArrival) > liveTimeout {
			return errStalled
		}
	}
	return t.write(frame.index, frame.unit)
}
