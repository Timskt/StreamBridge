// editor-camera serves a synthetic H.264 stream on loopback for the editor smoke test.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	codec "github.com/yapingcat/gomedia/go-codec"
)

type camera struct {
	stream *gortsplib.ServerStream
}

func (c *camera) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *camera) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *camera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func run(ctx context.Context) error {
	const fps = 20
	gop := fmt.Sprint(fps)
	data, err := exec.CommandContext(ctx, "ffmpeg", "-loglevel", "error", "-f", "lavfi",
		"-i", "testsrc2=size=320x240:rate="+gop, "-t", "4", "-threads", "1", "-c:v", "libx264",
		"-tune", "zerolatency", "-g", gop, "-x264-params", "aud=1:scenecut=0:repeat-headers=1",
		"-f", "h264", "pipe:1").Output()
	if err != nil {
		return fmt.Errorf("encode synthetic video: %w", err)
	}
	track := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	var frames [][][]byte
	var unit [][]byte
	codec.SplitFrame(data, func(nalu []byte) bool {
		switch h264.NALUType(nalu[0] & 31) {
		case h264.NALUTypeAccessUnitDelimiter:
			if len(unit) != 0 {
				frames = append(frames, unit)
			}
			unit = nil
		case h264.NALUTypeSPS:
			track.SPS = nalu
		case h264.NALUTypePPS:
			track.PPS = nalu
		}
		unit = append(unit, nalu)
		return true
	})
	if len(unit) != 0 {
		frames = append(frames, unit)
	}
	if len(frames) != 4*fps || len(track.SPS) == 0 || len(track.PPS) == 0 {
		return errors.New("synthetic video is missing frames or H.264 parameters")
	}

	fixture := &camera{}
	server := &gortsplib.Server{Handler: fixture, RTSPAddress: "127.0.0.1:0"}
	if err := server.Start(); err != nil {
		return err
	}
	defer server.Close()
	medi := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{track}}
	stream := &gortsplib.ServerStream{Server: server, Desc: &description.Session{Medias: []*description.Media{medi}}}
	if err := stream.Initialize(); err != nil {
		return err
	}
	defer stream.Close()
	fixture.stream = stream
	encoder, err := track.CreateEncoder()
	if err != nil {
		return err
	}
	fmt.Printf("rtsp://%s/camera\n", server.NetListener().Addr())
	ticker := time.NewTicker(time.Second / fps)
	defer ticker.Stop()
	var timestamp uint32
	for i := 0; ; i = (i + 1) % len(frames) {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		packets, err := encoder.Encode(frames[i])
		if err != nil {
			return err
		}
		for _, packet := range packets {
			packet.Timestamp = timestamp
			if err := stream.WritePacketRTP(medi, packet); err != nil {
				return err
			}
		}
		timestamp += 90000 / fps
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}
