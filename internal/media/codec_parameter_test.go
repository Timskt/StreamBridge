package media

import "testing"

func TestVideoCodecParameter(t *testing.T) {
	for _, tc := range []struct {
		codec Codec
		sps   []byte
		want  string
	}{
		{CodecH264, []byte{0x67, 0x64, 0x0c, 0x29}, "avc1.640c29"},
		{CodecH264, []byte{0x67, 0x64, 0x00}, ""},
		{CodecH264, []byte{0x68, 0x64, 0x00, 0x1f}, ""},
		{CodecH265, []byte{0x42, 1, 1, 1, 0x60, 0, 0, 3, 0, 0xb0, 0, 0, 3, 0, 0, 3, 0, 120}, "hev1.1.6.L120.B0"},
		{CodecH265, []byte{0x42, 1, 1, 0x62, 0x20, 0, 0, 3, 0, 0x90, 0, 1, 0, 0, 3, 0, 153}, "hev1.A2.4.H153.90.00.01"},
		{CodecH265, []byte{0x42, 1, 1, 1, 0x60, 0, 0, 3, 0, 0xb0, 0, 0, 3, 0, 0, 3, 0}, ""},
		{CodecH265, nil, ""},
	} {
		if got := VideoCodecParameter(tc.codec, tc.sps); got != tc.want {
			t.Errorf("%s %x = %q, want %q", tc.codec, tc.sps, got, tc.want)
		}
	}
}
