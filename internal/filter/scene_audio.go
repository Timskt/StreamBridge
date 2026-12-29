//go:build !lite && !liteweb

package filter

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"

	assetcatalog "streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

const (
	samplesPerPacket = 160 // 20 ms of mono 8 kHz G.711
	packetTicks      = 1800
	clipAudioGrace   = 4 * packetTicks // tolerate up to 80 ms of track arrival skew
	loopAssetName    = "loop.mkv"
)

func sceneAudio(spec config.Filter) string {
	if spec.DirectorAudio != "" {
		return spec.DirectorAudio
	}
	if spec.Mute {
		return "mute"
	}
	for _, layer := range spec.Layers {
		if layer.Type == "video" && !layer.Disabled && layer.Audio != "" {
			return layer.Audio
		}
	}
	return "camera"
}

// One bounded queue per shared asset rendition. Each FLV packet is owned by
// this queue until publication. Camera packets may also serve other outputs
// and must never be modified in place.
type clipAudio struct {
	codec         media.Codec
	start         float64
	samples, next int64
	loop          bool
	packets       [100][]byte
	mix           []byte
}

func (t *timeline) configureAudio(ctx context.Context, spec config.Filter, staged *assets, input *media.Fanout) error {
	t.audioCodec, t.rate, t.channels = input.AudioFormat()
	t.cameraAfter = t.firstPTS
	t.cameraMuted = spec.Mute
	mode := sceneAudio(spec)
	loop := false
	for i, layer := range spec.Layers {
		if layer.Type == "video" && !layer.Disabled && layer.VideoLoop {
			loop = true
			if err := stageLoop(ctx, staged, assetName(i, layer), mode == "asset" || mode == "mix"); err != nil {
				return err
			}
			break
		}
	}
	switch mode {
	case "camera":
		t.cameraMuted = false
		return nil
	case "mute":
		if spec.Mute || spec.DirectorAudio == "mute" || loop {
			t.cameraMuted = true
			t.audioCodec = ""
		} else {
			// A video layer can mute only its finite interval. Retain the
			// track in the output so camera audio can resume without a re-offer.
			t.cameraAfter += int64(math.Ceil(staged.video.VideoDurationSeconds * 90000))
		}
		return nil
	}
	if t.audioCodec == "" {
		t.audioCodec, t.rate, t.channels = media.CodecG711A, 8000, 1
		t.cameraMuted = true
	}
	if t.rate != 8000 || t.channels != 1 || t.audioCodec != media.CodecG711A && t.audioCodec != media.CodecG711U {
		return errors.New("scene audio requires G.711 mono 8 kHz camera audio or video-only input")
	}
	clip := &clipAudio{codec: t.audioCodec, start: staged.video.VideoStartSeconds,
		samples: int64(math.Ceil(staged.video.VideoDurationSeconds * 8000)), loop: loop}
	if mode == "mix" && input.AudioCodec() != "" {
		var err error
		if clip.codec == media.CodecG711A {
			clip.mix, err = mixAlaw()
		} else {
			clip.mix, err = mixMulaw()
		}
		if err != nil {
			return err
		}
	}
	if loop {
		t.cameraMuted = true
		clip.start = 0 // staged PCM shares the normalized picture origin
	} else {
		t.cameraAfter += (clip.samples*90 + 7) / 8
	}
	t.clip = clip
	return nil
}

// FFmpeg 4.x derives a loop's seek offset from audio length when an audio
// decoder is present. Normalize the input to a seekable local container with
// PCM padded to the picture duration. Keep the compressed video as-is. This
// also normalizes nonzero TS start times and provides reliable seeks for TS.
func stageLoop(ctx context.Context, staged *assets, name string, withAudio bool) error {
	if staged.video == nil {
		return errors.New("video loop requires validated asset metadata")
	}
	path, err := executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// The owning worker removes the directory on exit. Clean up partial
	// files immediately as well so a failed normalization leaves no copy.
	destination := filepath.Join(staged.dir, loopAssetName)
	completed := false
	defer func() {
		if !completed {
			_ = os.Remove(destination)
		}
	}()
	_, input := assetcatalog.VideoInput(name)
	args := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-filter_threads", "1", "-copyts", "-noautorotate",
		"-itsoffset", fmt.Sprintf("%.9f", -staged.video.VideoStartSeconds)}, input...)
	args = append(args, "-map", "0:V:0", "-sn", "-dn", "-map_metadata", "-1", "-c:v", "copy", "-avoid_negative_ts", "disabled")
	if withAudio {
		// Matroska uses a millisecond time base. Round up to that tick so
		// early audio EOF never advances the loop by less than one picture.
		// Packetize at 20 ms, allowing a shorter final packet in the file.
		ms := int64(math.Ceil(staged.video.VideoDurationSeconds * 1000))
		chain := fmt.Sprintf("aresample=8000:async=1:first_pts=0,apad=whole_len=%d,atrim=end_sample=%d,asetnsamples=n=%d:p=0",
			ms*8, ms*8, samplesPerPacket)
		args = append(args, "-map", "0:a:0", "-af", chain, "-ar", "8000", "-ac", "1", "-c:a", "pcm_s16le")
	} else {
		args = append(args, "-an")
	}
	const limit = int64(assetcatalog.MaxVideoBytes + (24 << 20)) // includes up to ten minutes of mono PCM and mux overhead
	args = append(args, "-fs", fmt.Sprint(limit), "-f", "matroska", loopAssetName)
	// -copyts is needed for input-relative audio trim. Preserve the negative
	// video DTS of B frames so the muxer can align the picture's PTS at zero.
	command := exec.CommandContext(ctx, path, args...)
	command.Dir, command.Env = staged.dir, childEnv()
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
	if err := os.Remove(filepath.Join(staged.dir, name)); err != nil {
		return errors.New("video loop staging cleanup failed")
	}
	completed = true
	return nil
}

// The asset's audio shares the live video worker's input and FLV pipe.
// Preserve offsets and bound the audio/video interleave queue at EOF.
func (c *clipAudio) arguments(input int) []string {
	codec := "pcm_alaw"
	if c.codec == media.CodecG711U {
		codec = "pcm_mulaw"
	}
	chain := fmt.Sprintf("asetpts=PTS-(%.9f)/TB,aresample=8000:async=1:first_pts=0", c.start)
	if !c.loop {
		chain += fmt.Sprintf(",atrim=end_sample=%d", c.samples)
	}
	chain += fmt.Sprintf(",asetnsamples=n=%d:p=0", samplesPerPacket)
	return []string{"-map", fmt.Sprintf("%d:a:0", input), "-af", chain, "-c:a", codec, "-ar", "8000", "-ac", "1", "-max_interleave_delta", "20000"}
}

func (t *timeline) clipSound(u media.AccessUnit) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.clip
	if c == nil {
		return nil
	}
	index := u.PTS90k / packetTicks
	if index < 0 || u.PTS90k%packetTicks != 0 || !c.loop && index*samplesPerPacket >= c.samples {
		return errors.New("invalid asset audio clock")
	}
	if index < c.next {
		return nil // already replaced with silence on a late packet
	}
	if index-c.next >= int64(len(c.packets)) {
		return errBehind
	}
	slot := index % int64(len(c.packets))
	if c.packets[slot] != nil {
		return errors.New("duplicate asset audio packet")
	}
	c.packets[slot] = u.Payload
	return nil
}

// Low-rate and video-only cameras cannot pace a 50 packet/s audio stream by
// themselves. Stop the clock at EOF or cancellation, and never advance more
// than the latency budget beyond the latest displayed picture.
func (t *timeline) paceClip(ctx context.Context) error {
	timer := time.NewTicker(20 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-timer.C:
			t.mu.Lock()
			err := t.drainAudio(now, t.playhead(now))
			done := t.clip == nil
			t.mu.Unlock()
			if done || err != nil {
				return err
			}
		}
	}
}

func (t *timeline) drainClip(now time.Time, through int64) error {
	c := t.clip
	// Jump over stale audio on source clock discontinuities. Bound work even
	// if a malformed input jumps forward several minutes in a single packet.
	if skip := (through - t.firstPTS - 18000) / packetTicks; skip > c.next {
		for i := c.next; i < min(skip, c.next+int64(len(c.packets))); i++ {
			c.packets[i%int64(len(c.packets))] = nil
		}
		c.next = skip
	}
	for c.loop || c.next*samplesPerPacket < c.samples {
		pts := t.firstPTS + c.next*packetTicks
		slot := c.next % int64(len(c.packets))
		payload := c.packets[slot]
		if pts > through {
			return nil
		}
		n := int64(samplesPerPacket)
		if !c.loop {
			n = min(n, c.samples-c.next*samplesPerPacket)
		}
		if through-pts < clipAudioGrace && (len(payload) == 0 || c.mix != nil && !t.cameraAudioReady(pts, n)) {
			return nil
		}
		c.packets[slot] = nil
		if int64(len(payload)) < n {
			// Silence covers a short/missing soundtrack until the picture
			// ends. Never substitute the camera in asset-only mode.
			silence := byte(0xd5)
			if c.codec == media.CodecG711U {
				silence = 0xff
			}
			padded := make([]byte, n)
			for i := copy(padded, payload); i < len(padded); i++ {
				padded[i] = silence
			}
			payload = padded
		}
		if c.mix != nil {
			t.mixCamera(pts, payload[:n], c.mix)
		}
		if err := t.publish(media.AccessUnit{Codec: c.codec, Payload: payload[:n], PTS90k: pts, DTS90k: pts, Received: now}); err != nil {
			return err
		}
		c.next++
	}
	t.clip = nil
	return nil
}

func (t *timeline) cameraAudioReady(pts, samples int64) bool {
	if len(t.audio) == 0 {
		return false
	}
	// Audio input arrives in playout order. Its last sample closes the
	// window even if an earlier packet was lost. If the stream stops before
	// then, drainClip proceeds at its usual playout deadline.
	last := t.audio[len(t.audio)-1]
	return cameraSampleOffset(last.PTS90k-pts)+int64(len(last.Payload)) >= samples
}

func cameraSampleOffset(delta int64) int64 {
	if delta < 0 {
		return (delta*8 - 45) / 90
	}
	return (delta*8 + 45) / 90
}

func (t *timeline) mixCamera(pts int64, payload, table []byte) {
	for len(t.audio) > 0 {
		a := t.audio[0]
		delta := a.PTS90k - pts
		if delta >= packetTicks {
			return
		}
		// Match sample positions, not packet numbers. An RTP packet may
		// straddle two FLV tags or be shorter than a tag.
		start := cameraSampleOffset(delta)
		end := start + int64(len(a.Payload))
		for i := max(0, start); i < min(int64(len(payload)), end); i++ {
			payload[i] = table[int(payload[i])<<8|int(a.Payload[i-start])]
		}
		if end > int64(len(payload)) {
			return
		}
		t.pop()
	}
}

// At most 64 KiB per active law for the process. The main loop performs
// just one lookup per sample, with no additional allocations per mix.
var mixAlaw = sync.OnceValues(func() ([]byte, error) { return mixTable(media.CodecG711A) })
var mixMulaw = sync.OnceValues(func() ([]byte, error) { return mixTable(media.CodecG711U) })

func mixTable(codec media.Codec) ([]byte, error) {
	var codes [256]byte
	for i := range codes {
		codes[i] = byte(i)
	}
	var pcm []byte
	if codec == media.CodecG711A {
		var a g711.Alaw
		a.Unmarshal(codes[:])
		pcm = a
	} else {
		var u g711.Mulaw
		u.Unmarshal(codes[:])
		pcm = u
	}
	mixed := make([]byte, 2*256*256)
	for i := range codes {
		x := int(int16(binary.BigEndian.Uint16(pcm[2*i:])))
		for j := range codes {
			y := int(int16(binary.BigEndian.Uint16(pcm[2*j:])))
			binary.BigEndian.PutUint16(mixed[2*(i*256+j):], uint16((x+y)/2))
		}
	}
	if codec == media.CodecG711A {
		return g711.Alaw(mixed).Marshal()
	}
	return g711.Mulaw(mixed).Marshal()
}
