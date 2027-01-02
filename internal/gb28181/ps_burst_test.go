package gb28181

import (
	"bytes"
	"os/exec"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/media"
)

// Both RTP writers consume one MuxAndPublish. Use a third read-only reference
// to compare bytes without creating a second muxer or retaining a whole GOP.
func TestPooledPSBlockedPeerDecodedRecovery(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	const gop = 16
	for _, codecs := range []struct{ video, audio media.Codec }{
		{media.CodecH264, media.CodecG711A},
		{media.CodecH265, media.CodecG711U},
	} {
		t.Run(string(codecs.video)+"+"+string(codecs.audio), func(t *testing.T) {
			units, reference := playbackSampleBFrames(t, ff, codecs.video, 2*gop, 0, gop)
			// Cross the 512 KiB pooling boundary with valid filler NALUs.
			for i, size := range []int{360 << 10, 600 << 10} {
				filler := bytes.Repeat([]byte{0xff}, size)
				filler[0], filler[size-1] = 12, 0x80
				if codecs.video == media.CodecH265 {
					filler[0], filler[1] = 38<<1, 1
				}
				units[i*gop].NALUs = append(units[i*gop].NALUs, filler)
			}
			var continuous, recovered []byte
			synctest.Test(t, func(t *testing.T) {
				const budget = 32 << 10
				fanout := media.NewLimitedFanout(media.Limits{QueueSize: 8, QueueBytes: budget, MaxAge: 200 * time.Millisecond})
				fast := startPipeHistoryReceiver(t, fanout, "fast", new(playbackHistory), 3*time.Second)
				slow := startPipeHistoryReceiver(t, fanout, "slow", new(playbackHistory), 3*time.Second)
				observer := fanout.Subscribe(t.Context())
				defer observer.Stop()
				mux, err := media.NewProgramMuxer(codecs.video, codecs.audio)
				if err != nil {
					t.Fatal(err)
				}
				publish := func(unit media.AccessUnit) media.PSFrame {
					t.Helper()
					if err := mux.MuxAndPublish(unit, fanout); err != nil || len(observer.C) != 1 {
						t.Fatalf("missing %s PS at %d: %v", unit.Codec, unit.PTS90k, err)
					}
					frame := <-observer.C
					if frame.Timestamp90k != uint32(unit.PTS90k) || frame.DecodeTime90k != uint32(unit.DTS90k) ||
						!unit.IsVideo() && !bytes.HasSuffix(frame.Payload, unit.Payload) {
						t.Fatalf("incorrect %s PS payload or clock at %d", unit.Codec, unit.PTS90k)
					}
					return frame
				}
				checkAudio := func(peer *pipeReceiver, frame media.PSFrame) []byte {
					t.Helper()
					pkt := readPlaybackPacket(t, peer.stream, true)
					if pkt.SequenceNumber != peer.seq || pkt.Marker || pkt.Timestamp != frame.Timestamp90k || !bytes.Equal(pkt.Payload, frame.Payload) {
						t.Fatalf("%s: incorrect audio RTP at %d", peer.session.callID, frame.Timestamp90k)
					}
					peer.seq++
					return pkt.Payload
				}
				var first media.PSFrame
				for i, unit := range units {
					pts := int64(1<<33) + int64(i-10)*playbackTicks
					unit.PTS90k, unit.DTS90k = pts, pts
					frame := publish(unit)
					if i == 0 && (len(frame.Payload) <= budget || len(frame.Payload) > 512<<10) ||
						i == gop && len(frame.Payload) <= 512<<10 {
						t.Fatalf("unexpected keyframe size %d at %d", len(frame.Payload), i)
					}
					continuous = append(continuous, fast.expectFrame(t, frame)...)
					if i == 0 {
						first = media.PSFrame{Timestamp90k: frame.Timestamp90k, Payload: bytes.Clone(frame.Payload)}
						if _, err := slow.stream.Peek(2); err != nil {
							t.Fatal(err)
						}
					}
					if i >= gop {
						recovered = append(recovered, slow.expectFrame(t, frame)...)
					}
					frame.Release()
					for j := range 2 {
						audioPTS := pts + int64(j)*1800
						audio := publish(media.AccessUnit{Codec: codecs.audio, PTS90k: audioPTS, DTS90k: audioPTS,
							Payload: bytes.Repeat([]byte{byte(2*i + j)}, 160)})
						continuous = append(continuous, checkAudio(fast, audio)...)
						if i >= gop {
							recovered = append(recovered, checkAudio(slow, audio)...)
						}
						audio.Release()
					}
					time.Sleep(playbackStep)
					if i == 7 {
						slow.expectFrame(t, first)
						synctest.Wait()
					}
				}
				synctest.Wait()
				fastQueue, slowQueue := fast.session.currentInput().QueueStats(), slow.session.currentInput().QueueStats()
				if fastQueue.DroppedFrames != 0 || slowQueue.DroppedVideo == 0 || slowQueue.RecoveryEvents == 0 {
					t.Fatalf("blocked receiver not isolated: fast=%+v slow=%+v", fastQueue, slowQueue)
				}
				for _, receiver := range []struct {
					peer         *pipeReceiver
					video, audio uint64
					maxGapMS     int64
				}{{fast, 2 * gop, 4 * gop, 40}, {slow, 1 + gop, 2 * gop, 320}} {
					stats := receiver.peer.session.playback.snapshot(time.Now(), new(int64))
					if stats.VideoFrames != receiver.video || stats.AudioPackets != receiver.audio || stats.MaxVideoGapMS != receiver.maxGapMS ||
						stats.ReorderedPTS != 0 || stats.DTSRegressions != 0 || stats.AudioLeadMS != 20 {
						t.Fatalf("%s: unexpected playback timeline: %+v", receiver.peer.session.callID, stats)
					}
					t.Logf("%s: %d video, %d audio, virtual max gap %d ms, final audio lead %d ms", receiver.peer.session.callID,
						stats.VideoFrames, stats.AudioPackets, stats.MaxVideoGapMS, stats.AudioLeadMS)
				}
				fast.session.close()
				slow.session.close()
				observer.Stop()
				synctest.Wait()
				if fanout.Active() || fanout.PSQueueStats().QueuedFrames != 0 {
					t.Fatal("shutdown retained a reader or a PS frame")
				}
			})
			for _, stream := range []struct {
				ps   []byte
				want []string
			}{{continuous, reference}, {recovered, reference[gop:]}} {
				got := playbackPictures(t, ff, "mpeg", stream.ps)
				if !slices.Equal(got, stream.want) || len(slices.Compact(got)) != len(stream.want) {
					t.Fatalf("decoded %d pictures, expected %d moving reference pictures", len(got), len(stream.want))
				}
			}
		})
	}
}
