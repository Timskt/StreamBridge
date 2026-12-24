package source

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestRTSPSourceSwitchesToConfiguredBackup(t *testing.T) {
	backupURL, camera := startRTSPFixture(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr)
	primaryURL := "rtsp://127.0.0.1:" + strconv.Itoa(address.Port) + "/primary"
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	fanout := media.NewFanout(8)
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	source := &RTSPSource{ID: "failover", URL: primaryURL, BackupURL: backupURL, Fanout: fanout, Transport: "tcp", MinDelay: time.Millisecond, MaxDelay: 10 * time.Millisecond}
	go func() { done <- source.Run(ctx) }()
	frame := assertFirstKeyframePS(t, sub)
	if !frame.Random || !source.stats.backup.Load() || camera.plays.Load() != 1 {
		t.Fatal("source did not start from the configured backup")
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("source returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("failover source did not stop")
	}
}

func TestRTSPSourceFailsOverDuringPlaybackWithoutResettingTimeline(t *testing.T) {
	primaryURL, primary := startRTSPFixture(t)
	backupURL, backup := startRTSPFixture(t)
	primaryMarker := []byte{0x65, 0x88, 0x84, 0, 0x33, 0x11}
	backupMarker := []byte{0x65, 0x88, 0x84, 0, 0x33, 0x22}
	primary.units[0][2] = primaryMarker
	backup.units[0][2] = backupMarker

	fanout := media.NewFanout(8)
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	source := &RTSPSource{ID: "failover-live", URL: primaryURL, BackupURL: backupURL, Fanout: fanout, Transport: "tcp", MinDelay: time.Millisecond, MaxDelay: 10 * time.Millisecond}
	go func() { done <- source.Run(ctx) }()

	primaryKeyframe := assertFirstKeyframePS(t, sub)
	if !bytes.Contains(primaryKeyframe.Payload, primaryMarker) {
		t.Fatal("initial random-access frame did not come from the primary fixture")
	}
	if source.Snapshot().UsingBackup {
		t.Fatal("source reported backup while the primary was streaming")
	}
	primaryPredictive := readPSFrame(t, sub)
	for !primaryPredictive.Marker {
		primaryPredictive = readPSFrame(t, sub)
	}
	if !primaryPredictive.Marker || primaryPredictive.Random || primaryPredictive.Timestamp90k <= primaryKeyframe.Timestamp90k {
		t.Fatalf("primary video timeline did not advance: first=%d next=%d marker=%v random=%v", primaryKeyframe.Timestamp90k, primaryPredictive.Timestamp90k, primaryPredictive.Marker, primaryPredictive.Random)
	}
	if primary.plays.Load() != 1 {
		t.Fatalf("primary PLAY count=%d, want 1", primary.plays.Load())
	}
	primaryStatusPTS := source.Snapshot().Flow.PTS90k

	primarySession := <-primary.sessions
	primarySession.Close()

	var backupKeyframe media.PSFrame
	for {
		backupKeyframe = readPSFrame(t, sub)
		if backupKeyframe.Marker && backupKeyframe.Random && bytes.Contains(backupKeyframe.Payload, backupMarker) {
			break
		}
	}
	if !source.Snapshot().UsingBackup {
		t.Fatal("source did not report that the backup is active")
	}
	if !backupKeyframe.Random || !backupKeyframe.Discontinuity {
		t.Fatalf("backup did not restart from a random-access discontinuity: %+v", backupKeyframe)
	}
	if backupKeyframe.Timestamp90k <= primaryPredictive.Timestamp90k || videoPTS(t, backupKeyframe) <= videoPTS(t, primaryPredictive) {
		t.Fatalf("PTS timeline moved backwards at failover: primary=%d/%d backup=%d/%d", primaryPredictive.Timestamp90k, videoPTS(t, primaryPredictive), backupKeyframe.Timestamp90k, videoPTS(t, backupKeyframe))
	}
	if statusPTS := source.Snapshot().Flow.PTS90k; statusPTS <= primaryStatusPTS {
		t.Fatalf("source status PTS did not continue after switching to backup: primary=%d backup=%d", primaryStatusPTS, statusPTS)
	}

	var backupPredictive media.PSFrame
	for {
		backupPredictive = readPSFrame(t, sub)
		if backupPredictive.Marker {
			break
		}
	}
	if backupPredictive.Random || backupPredictive.Timestamp90k <= backupKeyframe.Timestamp90k || videoPTS(t, backupPredictive) <= videoPTS(t, backupKeyframe) {
		t.Fatalf("backup video did not continue after recovery: keyframe=%d/%d next=%d/%d", backupKeyframe.Timestamp90k, videoPTS(t, backupKeyframe), backupPredictive.Timestamp90k, videoPTS(t, backupPredictive))
	}
	if backup.plays.Load() != 1 {
		t.Fatalf("backup PLAY count=%d, want 1", backup.plays.Load())
	}

	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("failover source returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("failover source did not stop")
	}
}
