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

func TestRTSPSourceReturnsToRecoveredPrimaryWithoutResettingTimeline(t *testing.T) {
	primaryURL, primary := startRTSPFixture(t)
	backupURL, backup := startRTSPFixture(t)
	primaryMarker := []byte{0x65, 0x88, 0x84, 0, 0x44, 0x11}
	backupMarker := []byte{0x65, 0x88, 0x84, 0, 0x44, 0x22}
	primary.units[0][2] = primaryMarker
	backup.units[0][2] = backupMarker

	fanout := media.NewFanout(16)
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	source := &RTSPSource{ID: "failback", URL: primaryURL, BackupURL: backupURL, Fanout: fanout, Transport: "tcp",
		MinDelay: time.Millisecond, MaxDelay: 10 * time.Millisecond, PrimaryProbeInterval: 50 * time.Millisecond}
	go func() { done <- source.Run(ctx) }()

	firstPrimary := assertFirstKeyframePS(t, sub)
	if !bytes.Contains(firstPrimary.Payload, primaryMarker) {
		t.Fatal("initial random-access frame did not come from the primary fixture")
	}
	toBackup := fanout.WatchInputPath()
	primarySession := <-primary.sessions
	primary.describes.Store(false)
	primarySession.Close()

	var backupKeyframe media.PSFrame
	for {
		backupKeyframe = readPSFrame(t, sub)
		if backupKeyframe.Marker && backupKeyframe.Random && bytes.Contains(backupKeyframe.Payload, backupMarker) {
			break
		}
	}
	if !source.Snapshot().UsingBackup {
		t.Fatal("source did not enter backup mode after the primary connection closed")
	}
	select {
	case <-toBackup:
	default:
		t.Fatal("missing primary to backup notification")
	}
	toPrimary := fanout.WatchInputPath()
	time.Sleep(125 * time.Millisecond)
	failedProbe := source.Snapshot()
	if !failedProbe.UsingBackup || primary.plays.Load() != 1 || backup.plays.Load() != 1 {
		t.Fatal("failed primary DESCRIBE probe interrupted the active backup")
	}
	if failedProbe.PrimaryProbeAttempts == 0 || failedProbe.PrimaryProbeFailures == 0 || failedProbe.PrimaryProbeLastAttemptUnixMS == 0 {
		t.Fatalf("failed probe was not visible in source status: %+v", failedProbe)
	}
	select {
	case <-toPrimary:
		t.Fatal("DESCRIBE probe triggered a media retry")
	default:
	}
	primary.describes.Store(true)

	var recoveredPrimary media.PSFrame
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("source did not return to the recovered primary")
		default:
		}
		recoveredPrimary = readPSFrame(t, sub)
		if recoveredPrimary.Marker && recoveredPrimary.Random && bytes.Contains(recoveredPrimary.Payload, primaryMarker) {
			break
		}
	}
	if source.Snapshot().UsingBackup {
		t.Fatal("source still reports backup after publishing the recovered primary")
	}
	select {
	case <-toPrimary:
	default:
		t.Fatal("missing backup to primary notification")
	}
	recoveredStatus := source.Snapshot()
	if recoveredStatus.PrimaryProbeAttempts <= recoveredStatus.PrimaryProbeFailures || recoveredStatus.PrimaryProbeLastSuccessUnixMS == 0 {
		t.Fatalf("successful recovery probe was not visible in source status: %+v", recoveredStatus)
	}
	if !recoveredPrimary.Discontinuity {
		t.Fatal("returned primary did not begin with a discontinuity/keyframe boundary")
	}
	if recoveredPrimary.Timestamp90k <= backupKeyframe.Timestamp90k || videoPTS(t, recoveredPrimary) <= videoPTS(t, backupKeyframe) {
		t.Fatalf("PTS moved backwards on primary recovery: backup=%d/%d primary=%d/%d", backupKeyframe.Timestamp90k, videoPTS(t, backupKeyframe), recoveredPrimary.Timestamp90k, videoPTS(t, recoveredPrimary))
	}
	if primary.plays.Load() != 2 || backup.plays.Load() != 1 {
		t.Fatalf("unexpected PLAY counts after recovery: primary=%d backup=%d", primary.plays.Load(), backup.plays.Load())
	}

	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("source returned %v on shutdown", err)
		}
	case <-time.After(time.Second):
		t.Fatal("failback source did not stop")
	}
}
