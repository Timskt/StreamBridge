package source

import (
	"bytes"
	"errors"
	"strconv"
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type videoDecoderFunc func(*rtp.Packet) ([][]byte, error)

func (decode videoDecoderFunc) Decode(packet *rtp.Packet) ([][]byte, error) {
	return decode(packet)
}

type fixedDTSTracker struct{}

func (fixedDTSTracker) Initialize() {}

func (fixedDTSTracker) Extract(_ [][]byte, pts int64) (int64, error) {
	return pts, nil
}

func TestVideoTrackRejectsFragmentedAccessUnitAboveBound(t *testing.T) {
	track := &videoTrack{}
	first := media.MaxAccessUnitSize/2 + 33_000
	second := media.MaxAccessUnitSize/2 + 33_000
	if err := track.accountPacket(90_000, first); err != nil {
		t.Fatalf("first fragment rejected: %v", err)
	}
	if err := track.accountPacket(90_000, second); !errors.Is(err, errAccessUnitTooLarge) {
		t.Fatalf("oversized fragmented access unit returned %v", err)
	}
	if !track.discardOversizedTimestamp(90_000) {
		t.Fatal("packets from the oversized timestamp were not discarded")
	}
	if track.discardOversizedTimestamp(93_000) {
		t.Fatal("discard state continued after the next video timestamp")
	}
}

func TestVideoTrackRejectsDecodedAccessUnitAboveEightMiB(t *testing.T) {
	large := make([]byte, media.MaxAccessUnitSize-3)
	large[0] = 0x67
	previousSPS := []byte{0x67, 0x64, 0, 0x28}
	track := &videoTrack{
		codec:        media.CodecH264,
		randomAccess: func([][]byte) bool { return false },
		params:       [][]byte{previousSPS, {0x68, 1}},
		decoder: videoDecoderFunc(func(*rtp.Packet) ([][]byte, error) {
			return [][]byte{large}, nil
		}),
	}
	unit, err := track.decode(&rtp.Packet{Header: rtp.Header{Marker: true}, Payload: []byte{1}}, 90_000, false)
	if !errors.Is(err, errAccessUnitTooLarge) || len(unit.NALUs) != 0 {
		t.Fatalf("decoded access unit exceeded the hard limit: size=%d error=%v", unit.Size(), err)
	}
	if !bytes.Equal(track.params[0], previousSPS) {
		t.Fatal("oversized SPS was copied into the parameter cache before the AU limit check")
	}
}

func TestVideoTrackAcceptsAccessUnitExactlyAtEightMiB(t *testing.T) {
	exact := make([]byte, media.MaxAccessUnitSize-4)
	exact[0] = 0x41
	track := &videoTrack{
		codec:        media.CodecH264,
		randomAccess: func([][]byte) bool { return false },
		dts:          fixedDTSTracker{},
		decoder: videoDecoderFunc(func(*rtp.Packet) ([][]byte, error) {
			return [][]byte{exact}, nil
		}),
	}
	unit, err := track.decode(&rtp.Packet{Header: rtp.Header{Marker: true}, Payload: []byte{1}}, 90_000, false)
	if err != nil || unit.Size() != media.MaxAccessUnitSize {
		t.Fatalf("exactly budget-sized AU was rejected: size=%d error=%v", unit.Size(), err)
	}
}

func fragmentTestTrack(t testing.TB, codec media.Codec) (*videoTrack, func([][]byte) ([]*rtp.Packet, error), []byte) {
	t.Helper()
	track := &videoTrack{codec: codec, randomAccess: func([][]byte) bool { return false }}
	var encode func([][]byte) ([]*rtp.Packet, error)
	var header []byte
	switch codec {
	case media.CodecH264:
		avc := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		encoder, err := avc.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		track.format, encode, header = avc, encoder.Encode, []byte{0x41}
	case media.CodecH265:
		hevc := &format.H265{PayloadTyp: 96}
		encoder, err := hevc.CreateEncoder()
		if err != nil {
			t.Fatal(err)
		}
		track.format, encode, header = hevc, encoder.Encode, []byte{0x02, 0x01}
	}
	if err := track.reset(); err != nil {
		t.Fatal(err)
	}
	track.dts = &fixedDTSTracker{}
	return track, encode, header
}

func TestVideoTrackFragmentedRTPBudget(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			const limit = media.MaxAccessUnitSize
			for _, tc := range []struct {
				name   string
				sizes  []int
				accept bool
			}{
				{"exact_annex_b", []int{limit - 4}, true},
				{"annex_b_over", []int{limit - 3}, false},
				{"fragment_over", []int{limit + 1}, false},
				{"combined_over", []int{limit / 2, limit/2 + 1}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					track, encode, header := fragmentTestTrack(t, codec)
					depacketizer, dts := track.decoder, track.dts
					var nalus [][]byte
					for _, size := range tc.sizes {
						nalu := bytes.Repeat([]byte{0xff}, size)
						copy(nalu, header)
						nalus = append(nalus, nalu)
					}
					packets, err := encode(nalus)
					if err != nil {
						t.Fatal(err)
					}
					var unit media.AccessUnit
					for _, pkt := range packets {
						pkt.Timestamp = 90_000
						unit, err = track.decode(pkt, 90_000, false)
						if err != nil {
							break
						}
					}
					if tc.accept {
						if err != nil || unit.Size() != limit || track.discardOversizedTimestamp(90_000) {
							t.Fatalf("exactly 8 MiB: size=%d err=%v", unit.Size(), err)
						}
						if track.decoder == nil || track.decoder == depacketizer || track.dts != dts {
							t.Fatal("completed large AU retained fragment storage or reset the DTS extractor")
						}
						burstDecoder := track.decoder
						for _, pkt := range packets {
							pkt.Timestamp = 93_600
							unit, err = track.decode(pkt, 93_600, false)
							if err != nil {
								t.Fatal(err)
							}
						}
						if track.decoder != burstDecoder || unit.Size() != limit {
							t.Fatal("repeated large AU did not reuse the depacketizer")
						}
						small := &rtp.Packet{Header: rtp.Header{Timestamp: 97_200, Marker: true}, Payload: nalus[0][:5]}
						if _, err := track.decode(small, 97_200, false); err != nil || track.decoder == burstDecoder || track.dts != dts {
							t.Fatalf("burst ending did not retire only the oversized depacketizer: %v", err)
						}
						packets[1].Timestamp = 100_800
						if _, err := track.decode(packets[1], 100_800, false); err == nil || errors.Is(err, errAccessUnitTooLarge) {
							t.Fatalf("missing FU start after a burst: %v", err)
						}
						return
					}
					if !errors.Is(err, errAccessUnitTooLarge) || len(unit.NALUs) != 0 || track.decoder != nil {
						t.Fatalf("oversized AU after %d RTP fragments: size=%d err=%v", len(packets), unit.Size(), err)
					}
					if !track.discardOversizedTimestamp(90_000) || track.discardOversizedTimestamp(93_600) {
						t.Fatal("oversized AU did not quarantine exactly its own RTP timestamp")
					}
				})
			}
		})
	}
}

func TestVideoTrackShortUDPFragmentsReleaseStorage(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			track, encode, prefix := fragmentTestTrack(t, codec)
			nalu := bytes.Repeat([]byte{0x55}, 640<<10)
			copy(nalu, prefix)
			packets, err := encode([][]byte{nalu})
			if err != nil {
				t.Fatal(err)
			}
			before, dts := track.decoder, track.dts
			var unit media.AccessUnit
			for _, pkt := range packets {
				// UDP uses a separate MTU-sized receive buffer per fragment,
				// even if the sender uses far less than the path MTU.
				payload := make([]byte, min(128, len(pkt.Payload)), 1461)
				copy(payload, pkt.Payload)
				pkt.Payload = payload
				unit, err = track.decode(pkt, 0, false)
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(unit.NALUs) != 1 || unit.Size() >= maxRetainedRTPBytes || !bytes.HasPrefix(unit.NALUs[0], prefix) {
				t.Fatal("short fragments corrupted the picture")
			}
			if track.decoder == nil || track.decoder == before || track.dts != dts {
				t.Fatalf("%d-byte AU retained %d UDP buffers or reset DTS", unit.Size(), len(packets))
			}
		})
	}
}

func TestVideoTrackLargeBufferedAUSurvivesMissingMarker(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		for _, missing := range []string{"first", "large", "all"} {
			t.Run(string(codec)+"/"+missing, func(t *testing.T) {
				track, encode, header := fragmentTestTrack(t, codec)
				var boundary videoBoundary
				const pictures = 32
				var nalus [pictures][]byte
				for i := range nalus {
					size := 4000
					switch i {
					case 0, 2:
						// A single marked packet can also finish its unmarked predecessor.
						size = 4
					case 1:
						size = media.MaxAccessUnitSize - 4
					}
					nalus[i] = bytes.Repeat([]byte{byte(i + 1)}, size)
					copy(nalus[i], header)
				}
				decoder, dts := track.decoder, track.dts
				delivered := 0
				consume := func(packet *rtp.Packet, pts int64) {
					unit, err := track.decode(packet, pts, false)
					if err != nil {
						t.Fatal(err)
					}
					if len(unit.NALUs) == 0 {
						return
					}
					if delivered >= pictures || len(unit.NALUs) != 1 || !bytes.Equal(unit.NALUs[0], nalus[delivered]) ||
						unit.PTS90k != int64(delivered+1)*3600 || unit.DTS90k != unit.PTS90k {
						t.Fatalf("wrong picture %d: PTS/DTS %d/%d, bytes %d", delivered, unit.PTS90k, unit.DTS90k, unit.Size())
					}
					delivered++
					if delivered == 2 && (track.decoder == decoder || track.dts != dts) {
						t.Fatal("the large AU retained its fragments or reset the DTS clock")
					}
				}
				for i, nalu := range nalus {
					packets, err := encode([][]byte{nalu})
					if err != nil {
						t.Fatal(err)
					}
					omit := missing == "all" || missing == "first" && i == 0 || missing == "large" && i == 1
					for _, packet := range packets {
						packet.Timestamp = uint32(i+1) * 3600
						packet.Marker = packet.Marker && !omit
						start, end := nalBounds(codec, packet.Payload)
						if boundary.interrupted(packet, start) {
							t.Fatal("missing marker classified as an incomplete fragment")
						}
						boundary.push(packet, int64(packet.Timestamp), end, consume)
					}
					want := i + 1
					if omit {
						want--
					}
					if delivered != want || (boundary.pending.Payload != nil) != omit {
						t.Fatalf("group %d: delivered %d, want %d; pending=%v", i, delivered, want, boundary.pending.Payload != nil)
					}
				}
			})
		}
	}
}

func TestVideoTrackMissingMarkerKeepsRTPReadOnly(t *testing.T) {
	first := &rtp.Packet{Header: rtp.Header{SequenceNumber: 17, Timestamp: 90000}, Payload: []byte{0x41, 1}}
	second := &rtp.Packet{Header: rtp.Header{SequenceNumber: 18, Timestamp: 93600, Marker: true}, Payload: []byte{0x41, 2}}
	var boundary videoBoundary
	count := 0
	consume := func(packet *rtp.Packet, pts int64) {
		count++
		if !packet.Marker || pts != int64(packet.Timestamp) {
			t.Fatal("timestamp boundary did not produce a complete packet")
		}
		if packet.SequenceNumber == 17 && (packet == first || &packet.Payload[0] != &first.Payload[0]) {
			t.Fatal("expected a private header and shared payload")
		}
	}
	allocs := testing.AllocsPerRun(100, func() {
		count = 0
		boundary.push(first, 90000, true, consume)
		boundary.push(second, 93600, true, consume)
	})
	if allocs != 0 || count != 2 || first.Marker || boundary.pending.Payload != nil {
		t.Fatalf("boundary retained or mutated input: allocs=%v count=%d marker=%v", allocs, count, first.Marker)
	}
}

func TestVideoTrackInvalidFragmentReleasesDecoder(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		for _, failure := range []string{"short", "early_marker", "gap", "missing_start"} {
			t.Run(string(codec)+"/"+failure, func(t *testing.T) {
				track, encode, header := fragmentTestTrack(t, codec)
				nalu := bytes.Repeat([]byte{0xff}, 2*maxRetainedRTPBytes)
				copy(nalu, header)
				packets, err := encode([][]byte{nalu})
				if err != nil {
					t.Fatal(err)
				}
				last := packets[len(packets)-1]
				switch failure {
				case "short":
					last.Payload = nil
				case "early_marker":
					last.Payload = packets[len(packets)-2].Payload
				case "gap":
					last.SequenceNumber++
				case "missing_start":
					if _, err := track.decode(last, 90000, true); err != nil {
						t.Fatalf("mid-stream join returned %v", err)
					}
					packets = packets[len(packets)-1:]
				}
				for _, packet := range packets {
					unit, err := track.decode(packet, 90000, false)
					if len(unit.NALUs) != 0 || (err != nil) != (packet == last) {
						t.Fatalf("packet %d: bytes=%d error=%v", packet.SequenceNumber, unit.Size(), err)
					}
				}
				if track.decoder != nil || track.dropping {
					t.Fatal("retained invalid fragments or counted malformed RTP as oversized")
				}
			})
		}
	}
}

func TestVideoTrackH264ReorderAfterReset(t *testing.T) {
	// Parameter sets and slice headers from the second closed GOP of the
	// 320x180, 5 fps testsrc2 fixture. The first P picture precedes a B.
	track := videoTrack{
		codec: media.CodecH264, format: &format.H264{PacketizationMode: 1},
		randomAccess: func(au [][]byte) bool { return au[0][0]&31 == 5 },
		params: [][]byte{
			{0x67, 0x4d, 0x40, 0x0c, 0xec, 0xa0, 0xa0, 0xcf, 0xcf, 0x80, 0x88, 0, 0, 3, 0, 8, 0, 0, 3, 0, 0x50, 0x78, 0xa1, 0x4c, 0xb0},
			{0x68, 0xef, 0x8f, 0xc8},
		},
	}
	for _, sample := range []struct {
		start    int64
		bOffset  int64
		tooEarly bool
	}{
		{0, 18_000, false},
		{720_000, 18_000, false},
		{0, 17_999, false},
		{720_089, 17_911, false},
		{720_042, 17_910, false},
		{720_067, 17_909, true},
	} {
		if err := track.reset(); err != nil {
			t.Fatal(err)
		}
		last := sample.start - 90
		for i, frame := range []struct {
			offset int64
			nalu   []byte
		}{
			{0, []byte{0x65, 0x88, 0x82, 0, 0x3f, 0xb7, 0xfa, 0x75}},
			{36_000, []byte{0x41, 0x9a, 0x22, 0x18, 0x97, 0xff, 0x51, 0xf6}},
			{sample.bOffset, []byte{1, 0x9e, 0x41, 0x44, 0x57, 0xe9, 0xfc, 0xe4}},
		} {
			pts := sample.start + frame.offset
			packet := &rtp.Packet{Header: rtp.Header{Timestamp: uint32(pts), Marker: true}, Payload: frame.nalu}
			unit, err := track.decode(packet, pts, i == 0)
			if sample.tooEarly && i == 2 {
				if err == nil || len(unit.NALUs) != 0 {
					t.Fatal("ambiguous B picture reached the PS millisecond clock")
				}
				continue
			}
			if err != nil || unit.PTS90k != pts || unit.DTS90k < last+90 || unit.DTS90k > pts {
				t.Fatalf("picture %d at %d: PTS/DTS=%d/%d after DTS=%d, error=%v", i, pts, unit.PTS90k, unit.DTS90k, last, err)
			}
			last = unit.DTS90k
		}
	}
}

func BenchmarkVideoTrackFragments(b *testing.B) {
	for _, size := range []int{64 << 10, 2 << 20} {
		b.Run(strconv.Itoa(size>>10)+"KiB", func(b *testing.B) {
			track, encode, _ := fragmentTestTrack(b, media.CodecH264)
			nalu := bytes.Repeat([]byte{0xff}, size)
			nalu[0] = 0x41
			packets, err := encode([][]byte{nalu})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(size))
			var boundary videoBoundary
			consume := func(packet *rtp.Packet, pts int64) {
				unit, err := track.decode(packet, pts, false)
				if err != nil || packet.Marker && unit.Size() != size+4 {
					b.Fatalf("fragmented RTP returned %d bytes, error %v", unit.Size(), err)
				}
			}
			var pts int64
			for b.Loop() {
				pts += 3600
				for _, packet := range packets {
					packet.Timestamp = uint32(pts)
					start, end := nalBounds(track.codec, packet.Payload)
					if boundary.interrupted(packet, start) {
						b.Fatal("unexpected incomplete fragment")
					}
					boundary.push(packet, pts, end, consume)
				}
			}
		})
	}
}

func TestRepeatedParameterSetOwnership(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			params := [][]byte{{0x67, 1}, {0x68, 2}}
			picture := []byte{0x65, 3}
			if codec == media.CodecH265 {
				params = [][]byte{{0x40, 1}, {0x42, 1}, {0x44, 1}}
				picture = []byte{0x26, 1}
			}
			track := videoTrack{codec: codec, params: make([][]byte, len(params))}
			input := make([][]byte, len(params)+1)
			copy(input, params)
			input[len(params)] = picture
			first := track.parameterSets(input, true)
			repeated := make([][]byte, len(input))
			allocs := testing.AllocsPerRun(100, func() {
				copy(repeated, params)
				repeated[len(params)] = picture
				track.parameterSets(repeated, true)
			})
			if allocs != 0 {
				t.Fatalf("repeated sets allocated %.1f objects", allocs)
			}
			params[0][1] = 7
			changed := track.parameterSets([][]byte{params[0], picture}, true)
			params[0][1] = 9
			if first[0][1] != 1 || changed[0][1] != 7 || !bytes.Equal(changed[len(params)], picture) {
				t.Fatal("a queued parameter set was overwritten or the picture was lost")
			}
		})
	}
}
