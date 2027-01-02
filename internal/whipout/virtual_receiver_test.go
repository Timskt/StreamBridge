//go:build !lite && !liteweb

package whipout

import (
	"testing"

	"github.com/pion/rtp"
)

// NewGatewayAVReceiver exposes both tracks of the local WHIP receiver to
// external tests that run the gateway and therefore cannot import its internals.
func NewGatewayAVReceiver(t *testing.T) (string, <-chan *rtp.Packet, <-chan *rtp.Packet, func() (int32, int32)) {
	peer := newFakeWHIP(t)
	return peer.server.URL + "/whip", peer.packets, peer.audio, func() (int32, int32) {
		return peer.posts.Load(), peer.deletes.Load()
	}
}
