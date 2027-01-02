package source

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

const (
	trialHealthy uint32 = iota
	trialRejectPlay
	trialAudioOnly
	trialPredictiveOnly
	trialLongGOP
)

type trialSessions struct {
	mu      sync.Mutex
	playing int
	peak    int
	conns   atomic.Int32
	open    atomic.Int32
}

type trialPlay struct {
	transport gortsplib.Protocol
	mode      uint32
	at        time.Time
}

type trialCamera struct {
	*rtspFixture
	tracker    *trialSessions
	mode       atomic.Uint32
	tcpOnly    bool
	marker     byte
	playEvents chan trialPlay
	// Session values are set by OnPlay and read by OnSessionClose.
	sendStops sync.Map
}

func startTrialCamera(t *testing.T, tracker *trialSessions, marker byte, tcpOnly bool) (string, *trialCamera) {
	t.Helper()
	camera := &trialCamera{tracker: tracker, marker: marker, tcpOnly: tcpOnly, playEvents: make(chan trialPlay, 16)}
	url, _ := startRTSPFixture(t, func(t *testing.T, server *gortsplib.Server) {
		camera.rtspFixture = server.Handler.(*rtspFixture)
		server.Handler = camera
		if tcpOnly {
			enableFixtureUDP(t, server)
		}
	})
	return url, camera
}

func (c *trialCamera) OnConnOpen(*gortsplib.ServerHandlerOnConnOpenCtx) {
	c.tracker.conns.Add(1)
}

func (c *trialCamera) OnConnClose(*gortsplib.ServerHandlerOnConnCloseCtx) {
	c.tracker.conns.Add(-1)
}

func (c *trialCamera) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx) {
	c.tracker.open.Add(1)
}

func (c *trialCamera) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	c.tracker.open.Add(-1)
	if stop, played := c.sendStops.LoadAndDelete(ctx.Session); played {
		close(stop.(chan struct{}))
		c.tracker.mu.Lock()
		c.tracker.playing--
		c.tracker.mu.Unlock()
	}
}

func (c *trialCamera) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	if _, played := c.sendStops.Load(ctx.Session); played {
		return &base.Response{StatusCode: base.StatusOK}, nil
	}
	mode, transport := c.mode.Load(), ctx.Session.Transport().Protocol
	c.playEvents <- trialPlay{transport: transport, mode: mode, at: time.Now()}
	if mode == trialRejectPlay {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil
	}
	stop := make(chan struct{})
	c.sendStops.Store(ctx.Session, stop)
	c.tracker.mu.Lock()
	c.tracker.playing++
	c.tracker.peak = max(c.tracker.peak, c.tracker.playing)
	c.tracker.mu.Unlock()
	if !c.tcpOnly || transport == gortsplib.ProtocolTCP {
		go c.sendTrialFrames(stop, mode)
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *trialCamera) sendTrialFrames(stop <-chan struct{}, mode uint32) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for i := uint32(0); ; i++ {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		if mode != trialAudioOnly {
			picture := []byte{0x41, 0x9a, 0x21, 0x6c, 0x45, 0xff, c.marker, byte(i)}
			if mode == trialHealthy && i%10 == 0 || mode == trialLongGOP && i == 23 {
				// Send only the picture. The source must restore SPS/PPS from SDP.
				picture = []byte{0x65, 0x88, 0x84, 0, 0x33, 0xff, c.marker, byte(i)}
			}
			if err := c.stream.WritePacketRTP(c.media, &rtp.Packet{
				Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: uint16(i), Timestamp: 90000 + i*1800, Marker: true},
				Payload: picture,
			}); err != nil {
				return
			}
		}
		if err := c.stream.WritePacketRTP(c.audio, &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: uint16(i), Timestamp: 8000 + i*160},
			Payload: bytes.Repeat([]byte{0xd5}, 160),
		}); err != nil {
			return
		}
	}
}

func awaitTrialPlay(t *testing.T, camera *trialCamera) trialPlay {
	t.Helper()
	select {
	case event := <-camera.playEvents:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PLAY")
		return trialPlay{}
	}
}

func startTrialSource(t *testing.T, source *RTSPSource, tracker *trialSessions) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Errorf("source stopped with %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("source did not stop")
		}
		deadline := time.Now().Add(time.Second)
		for (tracker.conns.Load() != 0 || tracker.open.Load() != 0) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		tracker.mu.Lock()
		defer tracker.mu.Unlock()
		if tracker.playing != 0 || tracker.peak != 1 || tracker.conns.Load() != 0 || tracker.open.Load() != 0 {
			t.Errorf("playing=%d peak=%d connections=%d sessions=%d", tracker.playing, tracker.peak, tracker.conns.Load(), tracker.open.Load())
		}
	})
}

func TestRTSPPrimaryTrialBacksOffAfterUnusablePlayback(t *testing.T) {
	const (
		probeInterval = 50 * time.Millisecond
		readTimeout   = 180 * time.Millisecond
	)
	tracker := new(trialSessions)
	primaryURL, primary := startTrialCamera(t, tracker, 0x61, false)
	backupURL, backup := startTrialCamera(t, tracker, 0x62, false)
	primary.mode.Store(trialRejectPlay)
	// Let the backup survive longer than one probe interval after each
	// failed trial so the observed delay is measured from its resume time.
	source := &RTSPSource{URL: primaryURL, BackupURL: backupURL, Transport: "tcp", Fanout: media.NewFanout(512),
		ReadTimeout: readTimeout, PrimaryProbeInterval: probeInterval, MinDelay: time.Millisecond, MaxDelay: 10 * time.Millisecond}
	sub := source.Fanout.Subscribe(t.Context())
	defer sub.Stop()
	startTrialSource(t, source, tracker)

	initial := awaitTrialPlay(t, primary)
	if initial.mode != trialRejectPlay {
		t.Fatal("initial primary did not reject PLAY")
	}
	lastBackup := awaitTrialPlay(t, backup)
	for attempt, mode := range []uint32{trialRejectPlay, trialAudioOnly, trialPredictiveOnly, trialHealthy} {
		primary.mode.Store(mode)
		trial := awaitTrialPlay(t, primary)
		wantDelay := probeInterval << attempt
		if trial.mode != mode || trial.at.Sub(lastBackup.at) < wantDelay {
			t.Fatalf("trial %d: mode=%d delay=%v, want mode=%d and delay >= %v", attempt, trial.mode, trial.at.Sub(lastBackup.at), mode, wantDelay)
		}
		if mode != trialHealthy {
			lastBackup = awaitTrialPlay(t, backup)
			t.Logf("trial mode %d resumed backup PLAY after %v", mode, lastBackup.at.Sub(trial.at))
			if gap := lastBackup.at.Sub(trial.at); gap > 3*readTimeout+250*time.Millisecond {
				t.Fatalf("trial mode %d interrupted backup for %v", mode, gap)
			}
		}
	}

	var lastPTS, lastDTS uint32
	var videoFrames, discontinuities int
	var lastNAL byte
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			t.Fatal("primary did not deliver a keyframe followed by changing video")
		case frame := <-sub.C:
			if !frame.Marker {
				frame.Release()
				continue
			}
			isPrimary := bytes.Contains(frame.Payload, []byte{0xff, primary.marker})
			if videoFrames > 0 && (frame.Timestamp90k <= lastPTS || frame.DecodeTime90k <= lastDTS) {
				frame.Release()
				t.Fatalf("video timeline moved backward at frame %d", videoFrames)
			}
			videoFrames++
			if frame.Discontinuity {
				discontinuities++
				if !frame.Random || !bytes.Contains(frame.Payload, primary.format.SPS) || !bytes.Contains(frame.Payload, primary.format.PPS) {
					frame.Release()
					t.Fatal("restarted video lacks SPS, PPS or random access")
				}
			}
			naluEnd := frame.Payload[len(frame.Payload)-1]
			lastPTS, lastDTS = frame.Timestamp90k, frame.DecodeTime90k
			frame.Release()
			if isPrimary && !frame.Discontinuity {
				if discontinuities != 5 || videoFrames < 25 || lastNAL == naluEnd || source.Snapshot().UsingBackup {
					t.Fatalf("expected four backup restarts and healthy primary video, breaks=%d video=%d status=%+v", discontinuities, videoFrames, source.Snapshot())
				}
				return
			}
			lastNAL = naluEnd
		}
	}
}

func TestRTSPAutoTransportFallsBackBeforeVideoWatchdogExpires(t *testing.T) {
	tracker := new(trialSessions)
	url, camera := startTrialCamera(t, tracker, 0x61, true)
	source := &RTSPSource{URL: url, Transport: "auto", ReadTimeout: 800 * time.Millisecond, Fanout: media.NewFanout(8)}
	sub := source.Fanout.Subscribe(t.Context())
	defer sub.Stop()
	startTrialSource(t, source, tracker)
	if play := awaitTrialPlay(t, camera); play.transport != gortsplib.ProtocolUDP {
		t.Fatalf("first transport = %v, want UDP", play.transport)
	}
	if play := awaitTrialPlay(t, camera); play.transport != gortsplib.ProtocolTCP {
		t.Fatalf("second transport = %v, want TCP", play.transport)
	}
	assertFirstKeyframePS(t, sub)
	if stats := source.Snapshot(); stats.Retries != 0 {
		t.Fatalf("media watchdog restarted auto transport: retries=%d", stats.Retries)
	}
}

func TestRTSPStartupWithUnusablePrimary(t *testing.T) {
	const readTimeout = 120 * time.Millisecond
	for _, tc := range []struct {
		name      string
		mode      uint32
		wantDelay time.Duration
	}{
		{"audio only", trialAudioOnly, readTimeout},
		{"predictive only", trialPredictiveOnly, 5 * readTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := new(trialSessions)
			primaryURL, primary := startTrialCamera(t, tracker, 0x61, false)
			backupURL, backup := startTrialCamera(t, tracker, 0x62, false)
			primary.mode.Store(tc.mode)
			source := &RTSPSource{URL: primaryURL, BackupURL: backupURL, Transport: "tcp", Fanout: media.NewFanout(16),
				ReadTimeout: readTimeout, PrimaryProbeInterval: time.Second}
			first := source.Fanout.Subscribe(t.Context())
			defer first.Stop()
			second := source.Fanout.Subscribe(t.Context())
			defer second.Stop()
			startTrialSource(t, source, tracker)
			started := awaitTrialPlay(t, primary)
			select {
			case next := <-backup.playEvents:
				if gap := next.at.Sub(started.at); gap < tc.wantDelay || gap > tc.wantDelay+250*time.Millisecond {
					t.Fatalf("backup PLAY after %v, expected %v plus setup", gap, tc.wantDelay)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("initial primary never supplied an IDR but blocked backup: %+v", source.Snapshot())
			}
			key := assertFirstKeyframePS(t, first)
			shared := assertFirstKeyframePS(t, second)
			if &key.Payload[0] != &shared.Payload[0] || !bytes.Contains(key.Payload, []byte{0xff, backup.marker}) ||
				!bytes.Contains(key.Payload, backup.format.SPS) || !bytes.Contains(key.Payload, backup.format.PPS) {
				t.Fatal("subscribers did not share the complete backup random access frame")
			}
			if stats := source.Snapshot(); stats.Retries != 1 || !stats.UsingBackup || stats.PrimaryProbeAttempts != 0 {
				t.Fatalf("expected a single failover, got %+v", stats)
			}
		})
	}
}

func TestRTSPLongGOPBeforeFirstFrameDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		dual    bool
	}{
		{"single source keeps waiting", 80 * time.Millisecond, false},
		{"configured backup", 120 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := new(trialSessions)
			primaryURL, primary := startTrialCamera(t, tracker, 0x61, false)
			primary.mode.Store(trialLongGOP) // first IDR at 480 ms
			source := &RTSPSource{URL: primaryURL, Transport: "tcp", Fanout: media.NewFanout(8), ReadTimeout: tc.timeout}
			if tc.dual {
				source.BackupURL, _ = startTrialCamera(t, tracker, 0x62, false)
			}
			sub := source.Fanout.Subscribe(t.Context())
			defer sub.Stop()
			startTrialSource(t, source, tracker)
			first := assertFirstKeyframePS(t, sub)
			if source.Snapshot().Retries != 0 || !bytes.Contains(first.Payload, []byte{0xff, primary.marker, 23}) {
				t.Fatal("primary GOP cut short")
			}
		})
	}
}

func TestRTSPBackupMustPublishBeforeProbingPrimary(t *testing.T) {
	tracker := new(trialSessions)
	primaryURL, primary := startTrialCamera(t, tracker, 0x61, false)
	backupURL, backup := startTrialCamera(t, tracker, 0x62, false)
	primary.mode.Store(trialRejectPlay)
	backup.mode.Store(trialPredictiveOnly)
	source := &RTSPSource{URL: primaryURL, BackupURL: backupURL, Transport: "tcp", Fanout: media.NewFanout(8),
		ReadTimeout: 120 * time.Millisecond, PrimaryProbeInterval: 30 * time.Millisecond,
		MinDelay: 5 * time.Millisecond, MaxDelay: 10 * time.Millisecond}
	startTrialSource(t, source, tracker)
	awaitTrialPlay(t, primary)
	failed := awaitTrialPlay(t, backup)
	primary.mode.Store(trialHealthy)
	// The candidate's absolute deadline must not apply to a slow starting
	// backup (or to a normal first connection on a long GOP camera).
	time.Sleep(450 * time.Millisecond)
	if stats := source.Snapshot(); stats.PrimaryProbeAttempts != 0 || stats.Retries != 1 || !stats.UsingBackup || stats.VideoFrames != 0 || stats.Bytes == 0 {
		t.Fatalf("backup preempted before it published an IDR: %+v", stats)
	}
	// An unusable backup must eventually yield even if it sends RTP forever.
	// This is a failover, not a DESCRIBE-triggered trial of a healthy backup.
	sub := source.Fanout.Subscribe(t.Context())
	defer sub.Stop()
	if delay := awaitTrialPlay(t, primary).at.Sub(failed.at); delay < 5*source.ReadTimeout || delay > 5*source.ReadTimeout+250*time.Millisecond {
		t.Fatalf("unexpected backup startup delay %v", delay)
	}
	key := assertFirstKeyframePS(t, sub)
	if stats := source.Snapshot(); stats.PrimaryProbeAttempts != 0 || stats.Retries != 2 || stats.UsingBackup || !bytes.Contains(key.Payload, []byte{0xff, primary.marker}) {
		t.Fatalf("unusable backup prevented recovery to primary: %+v", stats)
	}
}

func TestRTSPHistoryIncludesG711WithoutLiveReaders(t *testing.T) {
	tracker := new(trialSessions)
	url, camera := startTrialCamera(t, tracker, 0x61, false)
	source := &RTSPSource{URL: url, Transport: "tcp", Fanout: media.NewFanout(8),
		History: media.NewHistoryRing(media.HistoryLimits{MaxAge: time.Second, MaxBytes: 64 << 10, MaxFrames: 64})}
	startTrialSource(t, source, tracker)
	awaitTrialPlay(t, camera)
	deadline := time.Now().Add(2 * time.Second)
	for source.History.Stats().Audio < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if stats := source.Snapshot(); stats.HistoryAudio < 4 || stats.HistoryVideo < 4 || stats.HistoryKeyframes == 0 || source.Fanout.Active() {
		t.Fatalf("missing audio or video history with no live reader: %+v", stats)
	}
	var audioFrames int
	var videoPTS, audioPTS int64
	for _, unit := range source.History.SnapshotAll() {
		if unit.IsVideo() {
			videoPTS = unit.PTS90k
			continue
		}
		if unit.Codec != media.CodecG711A || !bytes.Equal(unit.Payload, bytes.Repeat([]byte{0xd5}, 160)) {
			t.Fatal("history audio was missing or corrupted")
		}
		if audioFrames > 0 && unit.PTS90k-audioPTS != 1800 {
			t.Fatalf("unexpected 20 ms G.711 interval: %d", unit.PTS90k-audioPTS)
		}
		if delta := unit.PTS90k - videoPTS; delta < -1800 || delta > 1800 {
			t.Fatalf("audio and video differ by more than one packet: %d", delta)
		}
		audioPTS = unit.PTS90k
		audioFrames++
	}
}

func TestPrimaryProbeDelaySaturatesWithoutShorteningUserInterval(t *testing.T) {
	for _, tc := range []struct {
		base     time.Duration
		failures int
		want     time.Duration
	}{
		{30 * time.Second, 0, 30 * time.Second},
		{30 * time.Second, 1, time.Minute},
		{30 * time.Second, 3, 4 * time.Minute},
		{30 * time.Second, 4, 5 * time.Minute},
		{30 * time.Second, 100, 5 * time.Minute},
		{time.Hour, 100, time.Hour},
	} {
		if got := primaryProbeDelay(tc.base, tc.failures); got != tc.want {
			t.Errorf("primaryProbeDelay(%v, %d) = %v, want %v", tc.base, tc.failures, got, tc.want)
		}
	}
}
