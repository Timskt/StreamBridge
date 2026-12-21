package rtspout

import (
	"bytes"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtplpcm"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type tracks struct {
	video, audio   media.Codec
	rate, channels int
}

type parameters struct {
	tracks
	vps, sps, pps []byte
}

func sameParameters(a, b parameters) bool {
	return a.tracks == b.tracks && bytes.Equal(a.vps, b.vps) && bytes.Equal(a.sps, b.sps) && bytes.Equal(a.pps, b.pps)
}

func (p parameters) media(audio bool) *description.Media {
	for _, m := range p.description().Medias {
		if audio && m.Type == description.MediaTypeAudio || !audio && m.Type == description.MediaTypeVideo {
			return m
		}
	}
	return nil
}

// The source prepends the current parameter sets to every random access unit.
// Never make a stream available on parameter sets alone or a partial IDR.
func readParameters(input *media.Fanout, u *media.AccessUnit) (parameters, bool) {
	var p parameters
	p.video = u.Codec
	p.audio, p.rate, p.channels = input.AudioFormat()
	if p.audio != "" && (p.audio != media.CodecG711A && p.audio != media.CodecG711U || p.rate <= 0 || p.channels <= 0 || p.channels > 1450) {
		return parameters{}, false
	}
	picture := false
	for _, nalu := range u.NALUs {
		if len(nalu) == 0 {
			continue
		}
		if u.Codec == media.CodecH264 {
			switch nalu[0] & 31 {
			case 7:
				p.sps = nalu
			case 8:
				p.pps = nalu
			case 5:
				picture = true
			}
		} else {
			switch nalu[0] >> 1 & 63 {
			case 32:
				p.vps = nalu
			case 33:
				p.sps = nalu
			case 34:
				p.pps = nalu
			case 16, 17, 18, 19, 20, 21:
				picture = true
			}
		}
	}
	if !picture || p.sps == nil || p.pps == nil || (p.video == media.CodecH265 && p.vps == nil) {
		return parameters{}, false
	}
	// A small parameter NALU can otherwise retain a full camera packet or AU.
	p.vps, p.sps, p.pps = bytes.Clone(p.vps), bytes.Clone(p.sps), bytes.Clone(p.pps)
	return p, true
}

func (p parameters) videoFormat() format.Format {
	if p.video == media.CodecH265 {
		return &format.H265{PayloadTyp: 96, VPS: p.vps, SPS: p.sps, PPS: p.pps}
	}
	return &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: p.sps, PPS: p.pps}
}

func (p parameters) audioFormat() *format.G711 {
	pt := uint8(8)
	if p.audio == media.CodecG711U {
		pt = 0
	}
	if p.channels != 1 || p.rate != 8000 {
		pt = 97
	}
	return &format.G711{PayloadTyp: pt, MULaw: p.audio == media.CodecG711U, SampleRate: p.rate, ChannelCount: p.channels}
}

// ANNOUNCE mutates media control/profile fields, so each connection needs its
// own description even though codec parameters and RTP packets are shared.
func (p parameters) description() *description.Session {
	d := &description.Session{Medias: []*description.Media{{Type: description.MediaTypeVideo, Formats: []format.Format{p.videoFormat()}}}}
	if p.audio != "" {
		d.Medias = append(d.Medias, &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{p.audioFormat()}})
	}
	return d
}

type packetizer struct {
	video interface {
		Encode([][]byte) ([]*rtp.Packet, error)
	}
	audio *rtplpcm.Encoder
}

func (e *packetizer) init(p parameters) error {
	var err error
	switch f := p.videoFormat().(type) {
	case *format.H264:
		e.video, err = f.CreateEncoder()
	case *format.H265:
		e.video, err = f.CreateEncoder()
	}
	if err == nil && p.audio != "" {
		e.audio, err = p.audioFormat().CreateEncoder()
	}
	return err
}

type batch struct {
	packets []*rtp.Packet
	ntp     time.Time
	audio   bool
	key     bool
}

func (e *packetizer) encode(p parameters, u *media.AccessUnit) (batch, error) {
	b := batch{audio: u.IsAudio(), key: u.Random, ntp: u.Received}
	if b.ntp.IsZero() {
		b.ntp = time.Now()
	}
	ts := u.PTS90k
	var err error
	if b.audio {
		if p.audio != u.Codec || len(u.Payload) == 0 || len(u.Payload)%p.channels != 0 {
			return batch{}, nil
		}
		b.packets, err = e.audio.Encode(u.Payload)
		// Undo the 90 kHz conversion with rounding, including nonintegral ratios.
		rate := int64(p.rate)
		ts = ts/90000*rate + (ts%90000*rate+45000)/90000
	} else {
		b.packets, err = e.video.Encode(u.NALUs)
	}
	for _, pkt := range b.packets {
		pkt.Timestamp += uint32(ts)
	}
	return b, err
}

type writer interface {
	WritePacketRTPWithNTP(*description.Media, *rtp.Packet, time.Time) error
}

type target struct {
	writer       writer
	video, audio *description.Media
	fail         func()
	started      bool
}

func newTarget(w writer, medias []*description.Media, fail func()) *target {
	t := &target{writer: w, fail: fail}
	for _, m := range medias {
		if m.Type == description.MediaTypeVideo {
			t.video = m
		} else {
			t.audio = m
		}
	}
	return t
}

func (t *target) write(b batch) error {
	if !t.started && !b.key {
		return nil
	}
	t.started = true
	m := t.video
	if b.audio {
		m = t.audio
	}
	if m == nil {
		return nil
	}
	// gortsplib overwrites SSRC and marshals the packet into a private buffer
	// before enqueueing. Writes for all destinations are serialized by feed.mu.
	for _, pkt := range b.packets {
		if err := t.writer.WritePacketRTPWithNTP(m, pkt, b.ntp); err != nil {
			return err
		}
	}
	return nil
}
