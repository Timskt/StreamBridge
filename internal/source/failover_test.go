package source

import (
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
	if err != nil { t.Fatal(err) }
	address := listener.Addr().(*net.TCPAddr)
	primaryURL := "rtsp://127.0.0.1:" + strconv.Itoa(address.Port) + "/primary"
	if err := listener.Close(); err != nil { t.Fatal(err) }

	fanout := media.NewFanout(8)
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	source := &RTSPSource{ID:"failover",URL:primaryURL,BackupURL:backupURL,Fanout:fanout,Transport:"tcp",MinDelay:time.Millisecond,MaxDelay:10*time.Millisecond}
	go func(){done<-source.Run(ctx)}()
	frame := assertFirstKeyframePS(t, sub)
	if !frame.Random || !source.stats.backup.Load() || camera.plays.Load()!=1 {
		t.Fatal("source did not start from the configured backup")
	}
	cancel()
	select {
	case err:=<-done:
		if err!=context.Canceled {t.Fatalf("source returned %v",err)}
	case <-time.After(time.Second): t.Fatal("failover source did not stop")
	}
}
