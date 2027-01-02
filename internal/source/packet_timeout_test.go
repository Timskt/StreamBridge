package source

import (
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestRTSPPacketTimeoutDoesNotRoundActivityToSeconds(t *testing.T) {
	// gortsplib checks the last packet once a second. Keep publishing at
	// 20 ms past that first check, with a shorter watchdog than a second.
	tracker := new(trialSessions)
	url, _ := startTrialCamera(t, tracker, 0x62, false)
	source := &RTSPSource{URL: url, Transport: "tcp", Fanout: media.NewFanout(16),
		ReadTimeout: 150 * time.Millisecond, MinDelay: time.Millisecond, MaxDelay: 10 * time.Millisecond}
	sub := source.Fanout.Subscribe(t.Context())
	defer sub.Stop()
	startTrialSource(t, source, tracker)
	for frames := 0; frames < 60; {
		if readPSFrame(t, sub).Marker {
			frames++
		}
	}
	if retries := source.Snapshot().Retries; retries != 0 {
		t.Fatalf("healthy camera reconnected %d times while sending 50 fps", retries)
	}
}
