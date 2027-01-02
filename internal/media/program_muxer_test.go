package media

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestProgramMuxerMuxesVideoAndG711IntoPS(t *testing.T) {
	muxer, err := NewProgramMuxer(CodecH264, CodecG711A)
	if err != nil {
		t.Fatal(err)
	}
	video, err := muxer.Mux(AccessUnit{
		Codec:  CodecH264,
		NALUs:  [][]byte{{0x67, 0x42, 0x00, 0x1f}, {0x68, 0xce, 0x06, 0xe2}, {0x65, 0x88, 0x84, 0x00}},
		PTS90k: 90000, DTS90k: 90000, Random: true, Discontinuity: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(video) == 0 || string(video[0].Payload[:4]) != "\x00\x00\x01\xba" {
		t.Fatalf("video was not muxed into PS: %+v", video)
	}
	if !video[len(video)-1].Random || !video[len(video)-1].Marker || !video[len(video)-1].Discontinuity {
		t.Fatalf("video frame flags were not propagated: %+v", video[len(video)-1])
	}

	audio, err := muxer.Mux(AccessUnit{Codec: CodecG711A, Payload: []byte{0xD5, 0xD5, 0xD5}, PTS90k: 91000, DTS90k: 91000})
	if err != nil {
		t.Fatal(err)
	}
	if len(audio) == 0 || string(audio[0].Payload[:4]) != "\x00\x00\x01\xba" {
		t.Fatalf("audio was not muxed into PS: %+v", audio)
	}
	if audio[len(audio)-1].Marker || audio[len(audio)-1].Random {
		t.Fatalf("audio frame has video-only flags set: %+v", audio[len(audio)-1])
	}
}

func TestProgramMuxerSupportsH265(t *testing.T) {
	muxer, err := NewProgramMuxer(CodecH265, CodecG711U)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := muxer.Mux(AccessUnit{
		Codec:  CodecH265,
		NALUs:  [][]byte{{0x40, 0x01, 0x01}, {0x42, 0x01, 0x01}, {0x44, 0x01, 0x01}, {0x26, 0x01, 0x80}},
		PTS90k: 90000, DTS90k: 90000, Random: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) == 0 || string(frames[0].Payload[:4]) != "\x00\x00\x01\xba" {
		t.Fatalf("H265 was not muxed into PS: %+v", frames)
	}
}

func TestProgramMuxerRejectsAccessUnitAboveEightMiB(t *testing.T) {
	muxer, err := NewProgramMuxer(CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	large := make([]byte, MaxAccessUnitSize-3)
	large[0] = 0x41
	if _, err := muxer.Mux(AccessUnit{Codec: CodecH264, NALUs: [][]byte{large}}); !errors.Is(err, ErrAccessUnitTooLarge) {
		t.Fatalf("oversized access unit returned %v", err)
	}
}

func TestQueueDeadlineForProcessedMedia(t *testing.T) {
	const budget = 500 * time.Millisecond
	for _, tc := range []struct {
		name      string
		processed bool
	}{
		{"original", false},
		{"processed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fanout := NewLimitedFanout(Limits{QueueSize: 4, MaxAge: budget, QueueFromPublish: tc.processed})
			ps := fanout.Subscribe(t.Context())
			au, ok := fanout.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("access unit subscription unavailable")
			}
			defer ps.Stop()
			defer au.Stop()
			muxer, err := NewProgramMuxer(CodecH264, CodecG711A)
			if err != nil {
				t.Fatal(err)
			}
			captured := time.Now().Add(-time.Second)
			for _, unit := range []AccessUnit{
				{Codec: CodecH264, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}, Random: true, Received: captured},
				{Codec: CodecG711A, Payload: []byte{0xd5, 0xd5}, Received: captured},
			} {
				before := time.Now()
				if err := fanout.PublishUnit(unit); err != nil {
					t.Fatal(err)
				}
				if err := muxer.MuxAndPublish(unit, fanout); err != nil {
					t.Fatal(err)
				}
				after := time.Now()
				read := func(sub Subscriber) PSFrame {
					t.Helper()
					select {
					case f := <-sub.C:
						t.Cleanup(f.Release)
						return f
					default:
						t.Fatal("frame missing from target queue")
						return PSFrame{}
					}
				}
				accessUnit, programFrame := read(au), read(ps)
				if accessUnit.Unit == nil || !accessUnit.Unit.Received.Equal(captured) || programFrame.Unit != nil {
					t.Fatal("capture time or buffer ownership changed")
				}
				for _, frame := range []PSFrame{accessUnit, programFrame} {
					if tc.processed {
						if frame.deadline.Before(before.Add(budget)) || frame.deadline.After(after.Add(budget)) {
							t.Fatalf("%s queue deadline %v outside publish interval", frame.Codec, frame.deadline)
						}
					} else if !frame.deadline.Equal(captured.Add(budget)) {
						t.Fatalf("%s queue deadline %v does not reflect capture time", frame.Codec, frame.deadline)
					}
				}
			}
		})
	}
}

// Each iteration muxes one second of 25 fps video with one large keyframe
// and 20 ms G.711 packets. Inputs are prepared outside the timed loop.
func BenchmarkProgramMuxer(b *testing.B) {
	benchmarkProgramMuxer(b, 0, Limits{})
}

func BenchmarkProgramMuxerFanout(b *testing.B) {
	benchmarkProgramMuxer(b, 1, Limits{QueueSize: 4})
}

func BenchmarkProgramMuxerBoundedFanout(b *testing.B) {
	benchmarkProgramMuxer(b, 1, Limits{QueueSize: 64, QueueBytes: 2048 << 10, MaxAge: 500 * time.Millisecond})
}

// The first reader consumes immediately, the second drains five pictures and
// ten G.711 packets at a time (200 ms of media, within the normal queue limit).
func BenchmarkProgramMuxerBurstFanout(b *testing.B) {
	benchmarkProgramMuxer(b, 15, Limits{QueueSize: 64, QueueBytes: 2048 << 10, MaxAge: 500 * time.Millisecond})
}

func BenchmarkProgramMuxerByteLimitedFanout(b *testing.B) {
	benchmarkProgramMuxer(b, 1, Limits{QueueSize: 64, QueueBytes: 2048 << 10})
}

func BenchmarkProgramMuxerAgeLimitedFanout(b *testing.B) {
	benchmarkProgramMuxer(b, 1, Limits{QueueSize: 64, MaxAge: 500 * time.Millisecond})
}

func benchmarkProgramMuxer(b *testing.B, readBatch int, limits Limits) {
	for _, tc := range []struct {
		video, audio Codec
		key, delta   [][]byte
	}{
		{CodecH264, CodecG711A,
			[][]byte{{0x67, 0x42, 0x00, 0x1f}, {0x68, 0xce, 0x06, 0xe2}, bytes.Repeat([]byte{0x65, 0x88}, 80<<10)},
			[][]byte{bytes.Repeat([]byte{0x41, 0x9a}, 7<<10)}},
		{CodecH265, CodecG711U,
			[][]byte{{0x40, 1, 1}, {0x42, 1, 1}, {0x44, 1, 1}, bytes.Repeat([]byte{0x26, 1}, 48<<10)},
			[][]byte{bytes.Repeat([]byte{0x02, 1}, 3584)}},
	} {
		b.Run(string(tc.video)+"+"+string(tc.audio), func(b *testing.B) {
			muxer, err := NewProgramMuxer(tc.video, tc.audio)
			if err != nil {
				b.Fatal(err)
			}
			var fanout *Fanout
			var first, secondTarget Subscriber
			if readBatch > 0 {
				fanout = NewLimitedFanout(limits)
				first = fanout.Subscribe(b.Context())
				secondTarget = fanout.Subscribe(b.Context())
				defer first.Stop()
				defer secondTarget.Stop()
			}
			received := time.Now()
			audio := AccessUnit{Codec: tc.audio, Payload: bytes.Repeat([]byte{0xd5}, 160), Received: received}
			var second []AccessUnit
			var size int64
			for i := range 25 {
				video := AccessUnit{Codec: tc.video, NALUs: tc.delta, Received: received}
				if i == 0 {
					video.NALUs = tc.key
					video.Random = true
				}
				second = append(second, video, audio, audio)
				size += int64(len(video.AnnexB()) + 2*len(audio.Payload))
			}
			b.SetBytes(size)
			b.ReportAllocs()
			var pts int64
			for b.Loop() {
				received = time.Now()
				for i, unit := range second {
					unit.Received = received
					unit.PTS90k, unit.DTS90k = pts, pts
					if readBatch > 0 {
						if err := muxer.MuxAndPublish(unit, fanout); err != nil {
							b.Fatal(err)
						}
						(<-first.C).Release()
						if (i+1)%readBatch == 0 {
							if len(secondTarget.C) != readBatch {
								b.Fatal("unexpected queue loss")
							}
							for range readBatch {
								(<-secondTarget.C).Release()
							}
						}
					} else {
						frames, err := muxer.Mux(unit)
						if err != nil || len(frames) != 1 {
							b.Fatalf("muxed %d frames: %v", len(frames), err)
						}
					}
					if unit.IsAudio() {
						pts += 1800
					}
				}
			}
		})
	}
}
