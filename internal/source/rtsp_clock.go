package source

import (
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtp"
)

// PacketPTS unwraps and aligns timestamps by format. It cannot distinguish
// the arbitrary RTP clock origins of successive SSRCs on the same track.
// Present a continuous clock to that decoder without touching the other track.
type rtspTrackClock struct {
	ssrc         uint32
	offset       uint32
	previous     uint32
	udpSamples   uint32 // previous G.711 packet, in samples per channel
	previousTime time.Time
}

func (c *rtspTrackClock) pts(client *gortsplib.Client, track *description.Media, pkt *rtp.Packet, rate int, now time.Time) (int64, bool) {
	// G.711 arrives in decode order after UDP reordering. A clock reset
	// would otherwise make the PS muxer reject audio until it catches up.
	// Signed modular subtraction preserves a normal 32-bit wrap. Never
	// apply this rule to B pictures or late interleaved packets.
	rewound := c.udpSamples != 0 && int32(pkt.Timestamp+c.offset-c.previous) < 0
	if !c.previousTime.IsZero() && (pkt.SSRC != c.ssrc || rewound) {
		elapsed := now.Sub(c.previousTime)
		ticks := int64(elapsed/time.Second)*int64(rate) + int64(elapsed%time.Second)*int64(rate)/int64(time.Second)
		c.offset = c.previous + uint32(max(1, ticks, int64(c.udpSamples))) - pkt.Timestamp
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
