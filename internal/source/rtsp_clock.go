package source

import (
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// PacketPTS unwraps and aligns timestamps by format. It cannot distinguish
// the arbitrary RTP clock origins of successive SSRCs on the same track.
// Present a continuous clock to that decoder without touching the other track.
type rtspTrackClock struct {
	ssrc         uint32
	offset       uint32
	previous     uint32
	audioSamples uint32 // previous G.711 packet, in samples per channel
	previousTime time.Time
}

// Signed modular subtraction preserves a normal 32-bit wrap. This rule
// applies only to audio. Video PTS can legitimately go back for B pictures.
func (c *rtspTrackClock) audioRewound(pkt *rtp.Packet) bool {
	return c.audioSamples != 0 && pkt.SSRC == c.ssrc && int32(pkt.Timestamp+c.offset-c.previous) < 0
}

// Only a backwards TCP timestamp needs a second observation. Keep one
// packet's existing buffer until the next accepted packet or a video
// boundary. A lone bad timestamp must not shift all subsequent audio.
type tcpAudioProbe struct {
	packet *rtp.Packet
	at     time.Time
}

func (p *tcpAudioProbe) confirms(pkt *rtp.Packet, now time.Time, f *format.G711, timeout time.Duration) bool {
	if p.packet == nil || now.Sub(p.at) > timeout || p.packet.SSRC != pkt.SSRC || pkt.SequenceNumber != p.packet.SequenceNumber+1 {
		return false
	}
	// A G.711 timestamp advances by at least the sample count. Allow
	// suppressed silence, but reject an implausible clock jump.
	samples := uint32(len(p.packet.Payload) / f.ChannelCount)
	step := pkt.Timestamp - p.packet.Timestamp
	return samples != 0 && step >= samples && int32(step) > 0 &&
		time.Duration(step)*time.Second/time.Duration(f.SampleRate) <= timeout
}

func (c *rtspTrackClock) pts(client *gortsplib.Client, track *description.Media, pkt *rtp.Packet, rate int, now time.Time) (int64, bool) {
	if !c.previousTime.IsZero() && (pkt.SSRC != c.ssrc || c.audioRewound(pkt)) {
		elapsed := now.Sub(c.previousTime)
		ticks := int64(elapsed/time.Second)*int64(rate) + int64(elapsed%time.Second)*int64(rate)/int64(time.Second)
		c.offset = c.previous + uint32(max(1, ticks, int64(c.audioSamples))) - pkt.Timestamp
	}
	raw := pkt.Timestamp
	pkt.Timestamp += c.offset
	pts, ok := client.PacketPTS(track, pkt)
	// Anchor on the most recent RTP timestamp rather than a high-water mark:
	// reordered B pictures need their real PTS, and the source clock already
	// moves a recovered video DTS beyond the last published picture.
	if ok && (c.previousTime.IsZero() || pkt.Timestamp != c.previous) {
		c.previous = pkt.Timestamp
		c.previousTime = now
	}
	c.ssrc = pkt.SSRC
	pkt.Timestamp = raw
	return pts, ok
}
