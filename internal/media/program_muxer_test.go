package media

import "testing"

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
