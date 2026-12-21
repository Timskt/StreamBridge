package source

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/sdpunmarshaler"
	"github.com/pion/rtcp"
)

const keyframeRequestInterval = time.Second

// One requester per RTSP connection, used only by the video callback.
type keyframeRequester struct {
	mode     string
	epoch    uint64
	pending  bool
	lastSent time.Time
	sequence uint8
}

func newKeyframeRequester(mode string, body []byte, desc *description.Session, video *description.Media, pt uint8) *keyframeRequester {
	if mode == "auto" {
		mode = advertisedFeedback(body, slices.Index(desc.Medias, video), pt)
	}
	if mode != "pli" && mode != "fir" {
		return nil
	}
	return &keyframeRequester{mode: mode}
}

// description.Media discards rtcp-fb. Use the same parser as DESCRIBE and
// inspect only the selected m= section and payload type (RFC 4585 §4).
func advertisedFeedback(body []byte, index int, pt uint8) string {
	sdp, err := sdpunmarshaler.Unmarshal(body)
	if err != nil || index < 0 || index >= len(sdp.MediaDescriptions) {
		return ""
	}
	payloadType := strconv.Itoa(int(pt))
	mode := ""
	for _, attr := range sdp.MediaDescriptions[index].Attributes {
		if !strings.EqualFold(attr.Key, "rtcp-fb") {
			continue
		}
		fields := strings.Fields(strings.ToLower(attr.Value))
		if len(fields) != 3 || (fields[0] != "*" && fields[0] != payloadType) {
			continue
		}
		if fields[1] == "nack" && fields[2] == "pli" {
			return "pli"
		}
		if fields[1] == "ccm" && fields[2] == "fir" {
			mode = "fir"
		}
	}
	return mode
}

// Coalesce joins, output recovery and decoder resets. Keep the pending request
// through the quiet period unless a random access frame arrives first.
func (r *keyframeRequester) due(epoch uint64, reset bool) bool {
	if epoch != r.epoch || reset {
		r.epoch = epoch
		r.pending = true
	}
	return r.pending && time.Since(r.lastSent) >= keyframeRequestInterval
}

func (r *keyframeRequester) send(s *RTSPSource, client *gortsplib.Client, video *description.Media, f format.Format, remote uint32) {
	if !r.pending || !s.Fanout.Active() {
		return
	}
	// The receiver's local SSRC can change on transport fallback. Use the
	// current RTP packet for the camera SSRC, even after an encoder restart.
	sender := client.Stats().Session.Medias[video].Formats[f].LocalSSRC
	var packet rtcp.Packet
	if r.mode == "fir" {
		r.sequence++
		// RFC 5104 puts the requested SSRC in the FCI, leaving MediaSSRC zero.
		packet = &rtcp.FullIntraRequest{
			SenderSSRC: sender,
			FIR:        []rtcp.FIREntry{{SSRC: remote, SequenceNumber: r.sequence}},
		}
	} else {
		packet = &rtcp.PictureLossIndication{SenderSSRC: sender, MediaSSRC: remote}
	}
	r.lastSent = time.Now()
	if err := client.WritePacketRTCP(video, packet); err != nil {
		if s.Logger != nil {
			s.Logger.Debug("RTCP keyframe request failed", "source", s.ID, "mode", r.mode)
		}
		return
	}
	s.stats.keyframeRequests.Add(1)
	r.pending = false
}
