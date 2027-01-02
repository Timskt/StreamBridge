//go:build !lite && !liteweb

package virtualsource

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"

	"streambridge/internal/media"
)

// All timings belong to one occurrence, after speed adjustment. Reopening
// a clip in the middle of a transition must preserve its gain and luma.
type transition struct {
	length time.Duration
	offset time.Duration
	enter  time.Duration
	leave  time.Duration
}

func (item programItem) transition(offset time.Duration) transition {
	if item.item.FadeInMS == 0 && item.item.FadeOutMS == 0 {
		return transition{}
	}
	t := transition{length: item.length, offset: offset,
		enter: time.Duration(item.item.FadeInMS) * time.Millisecond,
		leave: time.Duration(item.item.FadeOutMS) * time.Millisecond}
	t.fit(item.length)
	return t
}

func (t *transition) fit(span time.Duration) {
	if sum := t.enter + t.leave; sum > span {
		t.enter = time.Duration(float64(t.enter) / float64(sum) * float64(span))
		t.leave = span - t.enter
	}
}

func (t transition) empty() bool { return t.enter == 0 && t.leave == 0 }

func (t transition) videoFilters(filters []string, fps int, frozen bool) []string {
	if t.empty() {
		return filters
	}
	// The last picture is one frame before the audio end. Make that
	// picture black for a fade-out, preserving at least one visible frame.
	last := frameCount(t.length, fps) - 1
	if last < 1 || last == 1 && t.enter > 0 && t.leave > 0 {
		return filters
	}
	span := frameTime(last, fps)
	t.fit(span)
	if t.enter > 0 && t.leave > 0 {
		// A very short item may have no sample between the two ramps.
		// Snap their common peak to the nearest interior picture in
		// that case, keeping the entry and exit samples black.
		firstFull := (int64(t.enter)*int64(fps) + int64(time.Second) - 1) / int64(time.Second)
		if frameTime(firstFull, fps) > span-t.leave {
			peak := (int64(t.enter)*int64(fps) + int64(time.Second/2)) / int64(time.Second)
			t.enter = frameTime(max(1, min(peak, last-1)), fps)
			t.leave = span - t.enter
		}
	}
	offset := min(last, frameCount(t.offset, fps))
	if frozen {
		filters = append(filters, fmt.Sprintf("setpts=%d", offset))
	} else if offset != 0 {
		filters = append(filters, fmt.Sprintf("setpts=PTS+%d", offset))
	}
	if t.enter > 0 {
		filters = append(filters, "fade=t=in:st=0:d="+seconds(t.enter))
	}
	if t.leave > 0 {
		filters = append(filters, "fade=t=out:st="+seconds(span-t.leave)+":d="+seconds(t.leave))
	}
	if frozen || offset != 0 {
		filters = append(filters, "setpts=N")
	}
	return filters
}

func (t transition) audioFilters(chain string) string {
	if t.empty() {
		return chain
	}
	if t.offset > 0 {
		chain += ",asetpts=PTS+" + seconds(t.offset) + "/TB"
	}
	if t.enter > 0 {
		chain += ",afade=t=in:st=0:d=" + seconds(t.enter)
	}
	if t.leave > 0 {
		chain += ",afade=t=out:st=" + seconds(t.length-t.leave) + ":d=" + seconds(t.leave)
	}
	if t.offset > 0 {
		chain += ",asetpts=N/SR/TB"
	}
	return chain
}

// Only the private G.711 packet from a live input is mutable. Bypass PCM
// conversion entirely outside the fade, including the steady-state path.
func (t transition) scaleG711(packet []byte, codec media.Codec, ticks int64) error {
	const step = time.Second / liveAudioRate
	at := t.offset + mediaDuration(ticks)
	if at >= t.enter && at+time.Duration(len(packet))*step <= t.length-t.leave {
		return nil
	}
	var samples []byte
	if codec == media.CodecG711A {
		var decoded g711.Alaw
		decoded.Unmarshal(packet)
		samples = decoded
	} else {
		var decoded g711.Mulaw
		decoded.Unmarshal(packet)
		samples = decoded
	}
	for i := range packet {
		p := samples[2*i:]
		v := time.Duration(int16(binary.BigEndian.Uint16(p)))
		switch {
		case at >= t.length:
			v = 0
		case at < t.enter:
			v = v * at / t.enter
		case at > t.length-t.leave:
			v = v * (t.length - at) / t.leave
		}
		binary.BigEndian.PutUint16(p, uint16(v))
		at += step
	}
	var encoded []byte
	var err error
	if codec == media.CodecG711A {
		encoded, err = g711.Alaw(samples).Marshal()
	} else {
		encoded, err = g711.Mulaw(samples).Marshal()
	}
	if err != nil {
		return err
	}
	copy(packet, encoded)
	return nil
}
