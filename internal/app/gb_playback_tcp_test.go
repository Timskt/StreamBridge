package app

import (
	"testing"

	"streambridge/internal/gb28181"
	"streambridge/internal/status"
)

func TestGatewayPlaybackTCPInactive(t *testing.T) {
	row := status.Playback{ID: 1, StartedUnixMS: 37, Transport: "tcp", ConnectedMS: new(int64)}
	for _, g := range []*Gateway{nil, {}, {manager: gb28181.NewLocalManager(nil)}} {
		got := g.SamplePlaybackTCP(&row)
		if got == nil || got.State != "inactive" || got.PlaybackID != row.ID || got.StartedUnixMS != row.StartedUnixMS || got.Socket != nil || got.SampledUnixMS != 0 {
			t.Fatalf("unexpected missing TCP call result: %+v", got)
		}
	}
}
