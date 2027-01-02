//go:build !lite && !liteweb

package virtualsource

import (
	"encoding/binary"
	"sync"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"streambridge/internal/media"
)

const (
	liveAudioRate     = 8000
	liveAudioPacket   = 160
	liveAudioCapacity = liveAudioRate * 2
)

// A timestamp-indexed jitter buffer shared by the input writer and the
// output clock. The output never waits for audio and holes stay silent.
type liveAudio struct {
	mu        sync.Mutex
	origin    int64
	next      int64
	input     media.Codec
	silence   byte
	translate []byte
	samples   [liveAudioCapacity]byte
}

func newLiveAudio(origin int64, input media.Codec, rate, channels int, output media.Codec, volume *int) *liveAudio {
	if rate != liveAudioRate || channels != 1 || !isG711(input) || !isG711(output) {
		return nil
	}
	gain := 100
	if volume != nil {
		gain = *volume
	}
	if gain <= 0 {
		return nil
	}
	a := &liveAudio{origin: origin, input: input, silence: 0xd5}
	if output == media.CodecG711U {
		a.silence = 0xff
	}
	if input != output || gain != 100 {
		table, err := liveAudioTable(input, output, gain)
		if err != nil { // A failed conversion must mute, never pass mismatched codes through.
			return nil
		}
		a.translate = table
	}
	for i := range a.samples {
		a.samples[i] = a.silence
	}
	return a
}

func isG711(codec media.Codec) bool {
	return codec == media.CodecG711A || codec == media.CodecG711U
}

func liveAudioTable(input, output media.Codec, gain int) ([]byte, error) {
	var codes [256]byte
	for i := range codes {
		codes[i] = byte(i)
	}
	var pcm []byte
	if input == media.CodecG711A {
		var decoded g711.Alaw
		decoded.Unmarshal(codes[:])
		pcm = decoded
	} else {
		var decoded g711.Mulaw
		decoded.Unmarshal(codes[:])
		pcm = decoded
	}
	for i := range codes {
		at := pcm[2*i:]
		sample := int(int16(binary.BigEndian.Uint16(at))) * gain / 100
		binary.BigEndian.PutUint16(at, uint16(clampSample(sample)))
	}
	if output == media.CodecG711A {
		return g711.Alaw(pcm).Marshal()
	}
	return g711.Mulaw(pcm).Marshal()
}

func clampSample(sample int) int16 {
	return int16(max(-32768, min(sample, 32767)))
}

func (a *liveAudio) add(u media.AccessUnit) {
	if u.Codec != a.input {
		return
	}
	delta := u.PTS90k - a.origin
	if (u.PTS90k < a.origin) != (delta < 0) {
		return // signed subtraction overflow
	}
	// 8 kHz samples per 90 kHz tick simplify to 4/45. Scale whole
	// groups separately and round residual ticks to the nearest sample.
	sample := delta / 45 * 4
	if delta >= 0 {
		sample += (delta%45*4 + 22) / 45
	} else {
		sample += (delta%45*4 - 22) / 45
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	start := max(sample, a.next)
	end := min(sample+int64(len(u.Payload)), a.next+liveAudioCapacity)
	if start >= end {
		return
	}
	input := u.Payload[start-sample : end-sample]
	index := int(start % liveAudioCapacity)
	split := min(len(input), liveAudioCapacity-index)
	a.write(a.samples[index:index+split], input[:split])
	a.write(a.samples[:len(input)-split], input[split:])
}

func (a *liveAudio) write(destination, input []byte) {
	if a.translate == nil {
		copy(destination, input)
		return
	}
	for i, b := range input {
		destination[i] = a.translate[b]
	}
}

func (a *liveAudio) packet() []byte {
	p := make([]byte, liveAudioPacket)
	a.mu.Lock()
	defer a.mu.Unlock()
	// Each read is aligned to a packet boundary and does not wrap.
	start := int(a.next % liveAudioCapacity)
	samples := a.samples[start : start+liveAudioPacket]
	copy(p, samples)
	for i := range samples {
		samples[i] = a.silence
	}
	a.next += liveAudioPacket
	return p
}
