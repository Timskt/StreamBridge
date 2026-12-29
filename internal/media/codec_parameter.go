package media

import (
	"encoding/binary"
	"encoding/hex"
	"math/bits"
	"strconv"
)

// VideoCodecParameter returns the browser codec identifier from an SPS NALU
// (no start code). Callers validate the complete SPS before reporting it.
func VideoCodecParameter(codec Codec, sps []byte) string {
	if codec == CodecH264 && len(sps) >= 4 && sps[0]&31 == 7 {
		return "avc1." + hex.EncodeToString(sps[1:4])
	}
	if codec != CodecH265 || len(sps) < 15 || (sps[0]>>1)&63 != 33 {
		return ""
	}
	// Only the first 13 RBSP bytes are needed for general_profile_tier_level.
	var header [13]byte
	n, zeros := 0, 0
	for _, b := range sps[2:] {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		header[n] = b
		n++
		if n == len(header) {
			break
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	if n != len(header) {
		return ""
	}
	var buf [48]byte
	value := append(buf[:0], "hev1."...)
	profile := header[1]
	if space := profile >> 6; space != 0 {
		value = append(value, 'A'+space-1)
	}
	value = strconv.AppendUint(value, uint64(profile&31), 10)
	value = append(value, '.')
	flags := bits.Reverse32(binary.BigEndian.Uint32(header[2:6]))
	value = strconv.AppendUint(value, uint64(flags), 16)
	value = append(value, '.', "LH"[(profile>>5)&1])
	value = strconv.AppendUint(value, uint64(header[12]), 10)
	constraints := header[6:12]
	for len(constraints) > 0 && constraints[len(constraints)-1] == 0 {
		constraints = constraints[:len(constraints)-1]
	}
	const digits = "0123456789ABCDEF"
	for _, b := range constraints {
		value = append(value, '.', digits[b>>4], digits[b&15])
	}
	return string(value)
}
