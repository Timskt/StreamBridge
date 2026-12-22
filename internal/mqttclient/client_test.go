//go:build !lite && !liteweb

package mqttclient

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/recording"
)

// Exercise the actual Paho router, SUBACK and ordered callbacks on loopback.
func TestRecordingTopics(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		dir := t.TempDir()
		input := media.NewFanout(4)
		recorder, err := recording.Start(t.Context(), input, recording.Config{
			Directory: dir, PreEventDuration: 5 * time.Second, EventPostDuration: 250 * time.Millisecond,
			RingBytes: 1 << 20, MaxBytes: 2 << 20, MaxFiles: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer recorder.Close()
		input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}})
		events := make(chan string, 12)
		cfg := config.MQTTConfig{Broker: "tcp://" + listener.Addr().String(), TopicPrefix: "site/gate", ClientID: "fixture", RecordingTriggers: enabled, KeepAliveSeconds: 30}
		client, err := StartWithRecording(t.Context(), cfg, func(id, file string, data []byte) error {
			events <- id + "/" + file + ":" + string(data)
			return nil
		}, func(source string) error {
			if err := recorder.Trigger(); err != nil {
				return err
			}
			events <- "record:" + source
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		conn, err := listener.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		receive := func() packets.ControlPacket {
			t.Helper()
			pkt, err := packets.ReadPacket(conn)
			if err != nil {
				t.Fatal(err)
			}
			return pkt
		}
		send := func(pkt packets.ControlPacket) {
			t.Helper()
			if err := pkt.Write(conn); err != nil {
				t.Fatal(err)
			}
		}
		if _, ok := receive().(*packets.ConnectPacket); !ok {
			t.Fatal("missing CONNECT")
		}
		send(packets.NewControlPacket(packets.Connack))
		sub := receive().(*packets.SubscribePacket)
		if !slices.Contains(sub.Topics, "site/gate/+/+") || slices.Contains(sub.Topics, "site/gate/recording/+/trigger") != enabled {
			t.Fatalf("unexpected MQTT topics: %v", sub.Topics)
		}
		ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
		ack.MessageID = sub.MessageID
		ack.ReturnCodes = make([]byte, len(sub.Topics))
		send(ack)
		publish := func(topic, value string, retained bool) {
			pkt := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
			pkt.TopicName, pkt.Payload, pkt.Retain = "site/gate/"+topic, []byte(value), retained
			send(pkt)
		}
		publish("overlay/sensor.json", `{"reading":10}`, true)
		publish("recording/cam/trigger", "1", true)
		publish("recording/cam/trigger", "on", false)
		publish("recording/cam/trigger", "1", false)
		publish("overlay/ignored.txt", strings.Repeat("a", 1025), false)
		publish("recording/ordinary.txt", "ok", false)
		want := []string{`overlay/sensor.json:{"reading":10}`}
		if enabled {
			want = append(want, "record:cam")
		}
		want = append(want, "recording/ordinary.txt:ok")
		for _, expected := range want {
			select {
			case got := <-events:
				if got != expected {
					t.Fatalf("trigger=%t, got %q, want %q", enabled, got, expected)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("trigger=%t missing %q", enabled, expected)
			}
		}
		client.Close()
		if _, ok := receive().(*packets.DisconnectPacket); !ok {
			t.Fatal("missing DISCONNECT")
		}
		if enabled {
			input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, PTS90k: 3600, DTS90k: 3600, NALUs: [][]byte{{0x41, 0x9a}}})
			deadline := time.Now().Add(2 * time.Second)
			for recorder.Stats().EventFiles < 1 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		}
		recorder.Close()
		files, err := filepath.Glob(filepath.Join(dir, "event-*.ps"))
		if err != nil || enabled && len(files) != 1 || !enabled && len(files) != 0 || recorder.Stats().ErrorCount > 0 {
			t.Fatalf("trigger=%t recorded %d files: %v", enabled, len(files), err)
		}
		if enabled {
			data, err := os.ReadFile(files[0])
			if err != nil || bytes.Count(data, []byte{0, 0, 1, 0xe0}) != 2 {
				t.Fatalf("missing event pre-roll or post-roll: %v", err)
			}
		}
	}
}
