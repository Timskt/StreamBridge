//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"streambridge/internal/media"
)

func TestLiveAudioRetainsOwnershipAcrossRingAndRTPWrap(t *testing.T) {
	// This stream begins just before the point where a video RTP sender
	// would wrap the low 32 bits. The full PTS remains in the media path.
	const origin = 1<<32 - 900
	audio := newLiveAudio(origin, media.CodecG711A, 8000, 1, media.CodecG711A, nil)
	input := bytes.Repeat([]byte{0x23}, liveAudioPacket)
	add := func(pts int64, payload []byte) {
		audio.add(media.AccessUnit{Codec: media.CodecG711A, PTS90k: pts, Payload: payload})
	}
	add(origin-900, input) // discard the 80 samples before the video origin
	input[80] = 0x34       // producer owns its input and can reuse it
	first := audio.packet()
	if !bytes.Equal(first[:80], bytes.Repeat([]byte{0x23}, 80)) || !bytes.Equal(first[80:], bytes.Repeat([]byte{0xd5}, 80)) {
		t.Fatal("trimmed packet did not contain copied audio and silence")
	}
	for range liveAudioCapacity/liveAudioPacket - 2 {
		if silence := audio.packet(); silence[0] != 0xd5 || !allBytesEqual(silence) {
			t.Fatal("missing samples did not remain silent")
		}
	}
	clear(input)
	add(origin+179100, input) // placement straddles the end of the ring
	compare := func(before, after byte) {
		t.Helper()
		p := audio.packet()
		if !allBytesEqual(p[:80]) || !allBytesEqual(p[80:]) || p[0] != before || p[80] != after {
			t.Fatalf("wrong samples across the wrap: got %02x/%02x, want %02x/%02x", p[0], p[80], before, after)
		}
	}
	compare(0xd5, 0)
	input[0] = 0x9a
	add(origin+178200, input) // already played, must not clobber wrapped data
	add(origin+360000, input) // too far ahead of the cursor, must not alias
	audio.add(media.AccessUnit{Codec: media.CodecG711U, PTS90k: origin + 180000, Payload: input})
	compare(0, 0xd5)
	compare(0xd5, 0xd5)
	if first[0] != 0x23 || first[80] != 0xd5 {
		t.Fatal("consuming or clearing the ring changed a published packet")
	}
}

func TestLiveAudioConvertsG711AndRejectsIncompatibleFormats(t *testing.T) {
	for _, tc := range []struct {
		input, output media.Codec
		silence       byte
	}{
		{media.CodecG711A, media.CodecG711U, 0xff},
		{media.CodecG711U, media.CodecG711A, 0xd5},
	} {
		t.Run(string(tc.input), func(t *testing.T) {
			var codes [liveAudioPacket]byte
			for i := range codes {
				codes[i] = byte(i)
			}
			var want []byte
			var err error
			if tc.input == media.CodecG711A {
				var pcm g711.Alaw
				pcm.Unmarshal(codes[:])
				want, err = g711.Mulaw(pcm).Marshal()
			} else {
				var pcm g711.Mulaw
				pcm.Unmarshal(codes[:])
				want, err = g711.Alaw(pcm).Marshal()
			}
			if err != nil {
				t.Fatal(err)
			}
			audio := newLiveAudio(0, tc.input, 8000, 1, tc.output, nil)
			if quiet := audio.packet(); quiet[0] != tc.silence || !allBytesEqual(quiet) {
				t.Fatal("wrong silence code for missing output packet")
			}
			audio.add(media.AccessUnit{Codec: tc.input, PTS90k: 1800, Payload: codes[:]})
			if got := audio.packet(); !bytes.Equal(got, want) {
				t.Fatal("G.711 conversion did not match decoded PCM")
			}
		})
	}
	muted := 0
	if newLiveAudio(0, media.CodecG711A, 16000, 1, media.CodecG711A, nil) != nil ||
		newLiveAudio(0, media.CodecG711A, 8000, 2, media.CodecG711A, nil) != nil ||
		newLiveAudio(0, media.CodecH264, 8000, 1, media.CodecG711A, nil) != nil ||
		newLiveAudio(0, media.CodecG711A, 8000, 1, "", nil) != nil ||
		newLiveAudio(0, media.CodecG711A, 8000, 1, media.CodecG711A, &muted) != nil {
		t.Fatal("unsupported or muted audio unexpectedly reserved a buffer")
	}
}

func BenchmarkLiveAudioPackets(b *testing.B) {
	for _, output := range []media.Codec{media.CodecG711A, media.CodecG711U} {
		b.Run(string(output), func(b *testing.B) {
			audio := newLiveAudio(0, media.CodecG711A, 8000, 1, output, nil)
			u := media.AccessUnit{Codec: media.CodecG711A, Payload: make([]byte, liveAudioPacket)}
			b.ReportAllocs()
			b.SetBytes(liveAudioPacket)
			for b.Loop() {
				audio.add(u)
				_ = audio.packet()
				u.PTS90k += 1800
			}
		})
	}
}
